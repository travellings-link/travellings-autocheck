// Package master 是主从架构的 master 侧：内存四结构 + gRPC CheckServer + 路由核。
//
// 铁律（用户 2026-11-04 补充）：worker 绝不原地重试、绝不原地升级；一切回主节点重分配。
// master 收到每条 Report 后，按「腿 + 判定」决定：终结 / 转 Browser 队列(升级) /
// 回原队列(重试)。收口 = 每个站都拿到终判（responded==total）。
package master

import (
	"context"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"

	"travellings-bot-go/check"
	"travellings-bot-go/pipeline"
	mspb "travellings-bot-go/proto/mspb"
)

// 重试预算：单站单腿最多派发 1 + 重试次数 次（--http-retries / --render-retries）。
// 重试时优先未拉过该站的节点，已拉过该站的任务挪到待派队列末尾；达到上限后
// 继承最后一次异常落库，不要求所有节点都返回异常。只有 1+重试次数 >= 节点数
// 时，未试节点优先的调度才可能让每个节点都各试一次。
const (
	defaultHTTPRetries   = 1
	defaultRenderRetries = 2
	// 节点既没有挂起 Pull、也没有在途租约、且超过这个时间没再出现过，视为离线。
	// 动态发现模式下用它给「等某个节点来试」的任务兜底，避免节点中途下线卡死收口。
	defaultNodeIdleGrace = 10 * time.Second
)

func laneIdx(l mspb.Lane) int {
	switch l {
	case mspb.Lane_LANE_HTTP:
		return 0
	case mspb.Lane_LANE_BROWSER:
		return 1
	}
	return -1
}

// siteState 记一个站在两条腿上被派发过几次，用于重试预算与租约回收。
type siteState struct {
	id             int32
	httpDisp       int            // 被派进 HTTP 队列并领走的次数
	brDisp         int            // 被派进 Browser 队列并领走的次数
	escalated      bool           // 是否已因 Escalate 转过一次 Browser（HTTP 初判→渲染复核）
	attempts       int            // 当前腿已派发次数（含首次）；达到 1+重试预算 后失败即终判
	attemptedNodes map[string]int // 本站曾被哪些节点拉走过（拉取时优先避开这些节点）
	lastFailure    *mspb.Verdict  // 最近一次异常判定；重试次数用尽后继承它写入数据库
	finalized      bool           // 已产生终判（防重复收口）

	// 租约（§3 已派发未响应哈希表）。leased=0 表示该站当前不在途。
	url        string
	name       string
	leased     int8      // 当前在途腿：0=无、1=HTTP、2=Browser
	leaseAt    time.Time // 该腿被领走的时刻
	nonce      uint64    // 当前派发凭据（per-dispatch token），随 Pull 下发
	leasedNode string    // 当前租约由哪个节点持有
	waitLane   int8      // 0=不在待派队列、1=HTTP、2=Browser
}

// Round 是一次巡查轮 master 的全部状态（MS_TASK §3 四结构），纯内存、轮末即焚（D4）。
type Round struct {
	mspb.UnimplementedCheckServer

	token         string
	batch         int           // >0 封顶单次派发（测试用）；0 由 worker want 决定（D10）
	httpRetries   int           // HTTP 腿最大重试次数（不含首次）；默认 1
	renderRetries int           // Browser 腿最大重试次数（不含首次）；默认 2
	nodeIdleGrace time.Duration // 无活跃 Pull/租约且超过该时长未出现 → 视为节点离线

	// 租约时长（D11，按腿）。<=0 = 该腿不回收（不调 SetLease 时的安全默认，
	// 确保未接线的运行/测试行为零变化）。
	leaseHTTP, leaseBrowser time.Duration
	now                     func() time.Time // 时钟，测试可注入假时钟
	dispatchSeq             uint64           // per-dispatch 计数器（持锁递增）

	// 惊群治理的唤醒原语：按腿的广播通道。每次状态变化 close 并换新通道，
	// 所有等待者都会被唤醒重查（节点过滤下可能只有部分等待者能领到任务，
	// 单信号通道会唤醒错人后丢信号，所以必须广播）。
	wake            [2]chan struct{}
	closedCh        chan struct{} // 收口瞬间关闭，唤醒全部挂起 Pull
	closedAnnounced bool          // closedCh 只关一次

	pulls atomic.Int64 // 累计 Pull RPC 次数：对照回归里量化「轮询风暴是否消掉」

	mu           sync.Mutex
	queue        [2][]*mspb.Task // 0=HTTP 待派发、1=Browser 待派发
	sites        map[int32]*siteState
	nodes        [2]map[string]bool // 本轮在各腿 Pull 过的节点（动态发现）
	activePulls  map[string]int     // 当前挂起中的 Pull RPC 数：节点在线信号之一
	activeLeases map[string]int     // 当前在途租约数：节点在线信号之一
	lastSeen     map[string]time.Time
	responded    int             // 已终结的站数
	reports      int             // 累计有效回传次数（进度「所有任务」分子，含重试各计一次）
	httpDone     int             // 爬取腿已响应（认账即了结，其后转升级/重试算新任务）
	brDone       int             // 渲染腿已响应（同口径）
	total        int             // 本轮站点总数
	final        []*mspb.Verdict // 已响应队列：本轮终判集（MS_TASK §3），收口后供轮末写库
	// 存指针不存值：protoimpl.MessageState 含 mutex，按值拷贝会踩 vet copylocks

	onClose    func() // 收口回调（见 OnClose）
	closeFired bool   // 回调只触发一次

	// onVerdict 在**每个终判产生时**同步回调（见 SetOnVerdict）。不可信结果的
	// Issue 推送靠它做流式：不等整轮收口、不攒批，判一条推一条。
	// 走同步回调而不是另起协程：钩子只是把值塞进推送队列（可能阻塞等待），
	// 由背压自然限速，避免全站崩掉时开出一堆 goroutine。调用方须不持 r.mu 做慢活。
	onVerdict func(*mspb.Verdict)
}

// NewRound 建一轮：seed 灌入 HTTP 待派发队列（本轮清单，D13 只走 DB / M1 支持 --from-api）。
func NewRound(token string, seed []*mspb.Task, batch int) *Round {
	q := make([]*mspb.Task, 0, len(seed)) // cap 预分配；用 len 会塞进 nil 任务（测试实测踩过）
	r := &Round{
		token: token, batch: batch,
		httpRetries: defaultHTTPRetries, renderRetries: defaultRenderRetries,
		nodeIdleGrace: defaultNodeIdleGrace,
		sites:         make(map[int32]*siteState),
		nodes:         [2]map[string]bool{make(map[string]bool), make(map[string]bool)},
		activePulls:   make(map[string]int),
		activeLeases:  make(map[string]int),
		lastSeen:      make(map[string]time.Time),
		final:         make([]*mspb.Verdict, 0, len(seed)),
		now:           time.Now,
		wake:          [2]chan struct{}{make(chan struct{}), make(chan struct{})},
		closedCh:      make(chan struct{}),
	}
	for _, t := range seed {
		if t == nil {
			continue
		}
		q = append(q, t)
		r.sites[t.GetId()] = &siteState{id: t.GetId(), url: t.GetUrl(), name: t.GetName(), waitLane: 1}
	}
	r.total = len(q)
	r.queue[0] = q
	return r
}

// OnClose 在收口瞬间触发一次（M2 在此接闸门→写库→通知；须 NewRound 后、Serve 前设置；
// 回调在独立 goroutine 执行，不持 r.mu）。
func (r *Round) OnClose(f func()) { r.onClose = f }

// emitLocked 把刚产生的终判交给 onVerdict；调用方须持锁。
// 回调只许投递到队列（见 SetOnVerdict），所以这里不会拖住锁。
func (r *Round) emitLocked(v *mspb.Verdict) {
	if r.onVerdict != nil {
		r.onVerdict(v)
	}
}

// SetOnVerdict 注册「每产生一个终判」的回调（M2 的流式通知接点）。
// 须 NewRound 后、Serve 前设置。回调在持锁路径里被调用，实现方必须快速返回：
// 只许投递到有背压的队列，不许在回调里做网络 IO。
func (r *Round) SetOnVerdict(f func(*mspb.Verdict)) { r.onVerdict = f }

// SetHTTPRetries 设 HTTP 腿最大重试次数（不含首次，--http-retries；0=每站只派发一次）。
// 负数忽略；须在 Serve 前调用（与 SetLease 同族配置 setter，初始化期无并发）。
func (r *Round) SetHTTPRetries(n int) {
	if n >= 0 {
		r.httpRetries = n
	}
}

// SetRenderRetries 设 Browser 腿最大重试次数（不含首次，--render-retries）。
func (r *Round) SetRenderRetries(n int) {
	if n >= 0 {
		r.renderRetries = n
	}
}

// SetNodeIdleGrace 设节点离线判定宽限（测试可注入短值）。
func (r *Round) SetNodeIdleGrace(d time.Duration) {
	if d > 0 {
		r.nodeIdleGrace = d
	}
}

// SetLease 设定两腿租约时长与可选时钟（mscmd 在 Serve 前调用；测试注入假时钟）。
// d<=0 的腿不参与回收。未调用则两腿都=0、永不回收（默认安全）。
func (r *Round) SetLease(httpLease, browserLease time.Duration, now func() time.Time) {
	r.leaseHTTP, r.leaseBrowser = httpLease, browserLease
	if now != nil {
		r.now = now
	}
}

// PullCount 返回累计 Pull RPC 次数。对照回归用它量化惊群：轮询时代次数≈站数×轮询频率，
// 长挂时代只随「真正有活可派/收口」增长。
func (r *Round) PullCount() int64 { return r.pulls.Load() }

func (r *Round) checkToken(ctx context.Context) error {
	md, ok := metadata.FromIncomingContext(ctx)
	if !ok {
		return status.Error(codes.Unauthenticated, "missing metadata")
	}
	v := md.Get("authorization")
	if len(v) != 1 || v[0] != r.token {
		return status.Error(codes.Unauthenticated, "token mismatch")
	}
	return nil
}

func (r *Round) closedLocked() bool { return r.responded >= r.total }

// signalLocked 非阻塞给第 lane 腿递一颗唤醒信号。调用方须持锁。
// 容量 1 + default：多次入队合并成一次唤醒；被唤醒的 Pull 若见队列仍有多余任务，
// 会在 assign 后再补一颗（接力），保证同腿多个挂起 Pull 不漏。
func (r *Round) signalLocked(lane int) {
	close(r.wake[lane])
	r.wake[lane] = make(chan struct{})
}

// announceClosedLocked：首次观察到收口时关闭 closedCh 唤醒全部挂起 Pull（GracefulStop
// 要等在途 RPC 结束，不唤醒就会死锁）。调用方须持锁。
func (r *Round) announceClosedLocked() {
	if !r.closedLocked() {
		return
	}
	if !r.closedAnnounced {
		r.closedAnnounced = true
		close(r.closedCh)
	}
	if r.onClose != nil && !r.closeFired {
		f := r.onClose
		r.closeFired = true
		go f()
	}
}

// nodeFromPull 取本次 Pull 的节点身份：优先 worker 自报的 Node；旧 worker 未带时
// 退回对端 IP（同一台机器的不同连接归并），最后兜底 unknown。
func nodeFromPull(ctx context.Context, req *mspb.PullRequest) string {
	if n := strings.TrimSpace(req.GetNode()); n != "" {
		return n
	}
	if p, ok := peer.FromContext(ctx); ok && p.Addr != nil {
		if host, _, err := net.SplitHostPort(p.Addr.String()); err == nil && host != "" {
			return host
		}
		if a := strings.TrimSpace(p.Addr.String()); a != "" {
			return a
		}
	}
	return "unknown"
}

// enqueueSiteLocked 把某站放回指定腿的待派队列（同一站同一时刻只在一条队列里）。
// 调用方须持锁。
func (r *Round) enqueueSiteLocked(s *siteState, lane int) {
	if s.waitLane == int8(lane+1) {
		r.signalLocked(lane) // 已在目标队列：只需唤醒等待者
		return
	}
	if s.waitLane != 0 {
		r.removeQueuedLocked(int(s.waitLane)-1, s.id)
	}
	s.waitLane = int8(lane + 1)
	r.queue[lane] = append(r.queue[lane], &mspb.Task{Id: s.id, Url: s.url, Name: s.name})
	r.signalLocked(lane)
}

// removeQueuedLocked 从指定腿队列里移除某站（收口/换腿时清理，避免进度分母虚增）。
func (r *Round) removeQueuedLocked(lane int, id int32) {
	if lane < 0 || lane > 1 {
		return
	}
	q := r.queue[lane]
	kept := q[:0]
	for _, t := range q {
		if t.GetId() != id {
			kept = append(kept, t)
		}
	}
	r.queue[lane] = kept
}

// Pull：worker 按腿领一批。
//   - 已收口 → ROUND_DONE（D7，唯一退出信号）
//   - 该腿暂无可派给本节点的任务 → **无限挂起**本次 Pull，直到状态可确定才响应：
//     有新任务回灌（本腿信号→重查领活）、或本轮真的结束（收口→哨兵）。
//     不响应、也不主动断开回空批—— worker 侧因此零轮询计时器、零空转 RPC。
//     连接半死的探活交给传输层 keepalive（worker.Dial），不拿业务层超时冒充探活。
//   - 绝不把「队列空」当收口——那会丢在途站（M1 冒烟实测过）。
//   - 每次 Pull 上报的 Node 记入 nodes[lane]（动态发现），并记录活跃 Pull 用于离线判定。
func (r *Round) Pull(ctx context.Context, req *mspb.PullRequest) (*mspb.PullResponse, error) {
	r.pulls.Add(1)
	if err := r.checkToken(ctx); err != nil {
		return nil, err
	}
	i := laneIdx(req.GetLane())
	if i < 0 {
		return nil, status.Error(codes.InvalidArgument, "lane 未指定")
	}
	node := nodeFromPull(ctx, req)

	r.mu.Lock()
	r.nodes[i][node] = true
	r.lastSeen[node] = r.now()
	r.activePulls[node]++
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		r.activePulls[node]--
		r.signalLocked(i) // 本 Pull 退出（可能断开）：唤醒其他等待者重查
		r.mu.Unlock()
	}()

	for {
		r.mu.Lock()
		if r.closedLocked() {
			r.mu.Unlock()
			return &mspb.PullResponse{Action: mspb.Action_ROUND_DONE}, nil
		}
		out := r.assignLocked(i, int(req.GetWant()), node)
		if len(out.GetTasks()) > 0 {
			if len(r.queue[i]) > 0 {
				r.signalLocked(i) // 队列仍有多余：接力唤醒下一个挂起 Pull
			}
			r.mu.Unlock()
			return out, nil
		}
		ch := r.wake[i]
		r.mu.Unlock() // 挂起期间绝不持锁，否则 Report/Reclaim 全部堵死

		select {
		case <-ch: // 本腿有状态变化：回循环重查并领活
		case <-r.closedCh: // 本轮结束：回循环立即返回哨兵
		case <-ctx.Done(): // worker 断开/进程退出/keepalive 判死：让 RPC 收尾
			return nil, status.FromContextError(ctx.Err()).Err()
		}
	}
}

// retryBudget 返回该腿的最大重试次数（不含首次派发）。
func (r *Round) retryBudget(lane int) int {
	if lane == 0 {
		return r.httpRetries
	}
	return r.renderRetries
}

// maxAttempts 返回该腿单站最多派发次数 = 首次 + 最大重试次数。
// 只有这个上限 >= 节点数时，未试节点优先的调度才可能让每个节点都各试一次。
func (r *Round) maxAttempts(lane int) int { return 1 + r.retryBudget(lane) }

// assignLocked 从第 i 腿队列里挑至多 want 条派给 node，登记租约与 per-dispatch nonce。
// 优先派给没拉过该站的节点；本节点已拉过的任务挪到队尾，尽量不再审一遍。
// 只有本节点已无未试过的任务、且没有在线未试节点可接手时，才允许它按剩余重试预算重试。
// 调用方须持锁。
func (r *Round) assignLocked(i, want int, node string) *mspb.PullResponse {
	q := r.queue[i]
	n := want
	if n <= 0 {
		n = 1
	}
	if r.batch > 0 && n > r.batch {
		n = r.batch
	}
	out := &mspb.PullResponse{Action: mspb.Action_ASSIGN}
	if len(q) == 0 || n <= 0 {
		return out
	}
	picked := make([]*mspb.Task, 0, n)
	kept := make([]*mspb.Task, 0, len(q))
	deferred := make([]*mspb.Task, 0) // 本节点已拉过该站：挪到队尾
	now := r.now()
	for _, t := range q {
		s := r.sites[t.GetId()]
		if s == nil || s.finalized || s.leased != 0 || s.waitLane != int8(i+1) {
			continue // 过期/已终结条目：顺手清理
		}
		if s.attempts >= r.maxAttempts(i) {
			r.finalizeFailureLocked(s, i, s.lastFailure)
			continue
		}
		if s.attemptedNodes[node] > 0 {
			deferred = append(deferred, t)
			continue
		}
		if len(picked) < n {
			picked = append(picked, t)
		} else {
			kept = append(kept, t)
		}
	}
	// 本节点没有未试过的任务：仅当没有在线未试节点时，才允许在剩余预算内重试。
	if len(picked) == 0 {
		remaining := deferred[:0]
		for _, t := range deferred {
			s := r.sites[t.GetId()]
			if s == nil || s.finalized || s.leased != 0 || s.waitLane != int8(i+1) {
				continue
			}
			if s.attempts >= r.maxAttempts(i) {
				r.finalizeFailureLocked(s, i, s.lastFailure)
				continue
			}
			if len(picked) < n && !r.anyAliveUntriedNodeLocked(s, i, now) {
				picked = append(picked, t)
			} else {
				remaining = append(remaining, t)
			}
		}
		deferred = remaining
	}
	r.queue[i] = append(kept, deferred...)
	if len(picked) == 0 {
		return out
	}
	out.Tasks = picked
	at := r.now()
	for _, t := range out.Tasks {
		r.dispatchSeq++
		t.Nonce = r.dispatchSeq
		if s := r.sites[t.GetId()]; s != nil {
			if i == 0 {
				s.httpDisp++
			} else {
				s.brDisp++
			}
			s.attempts++
			if s.attemptedNodes == nil {
				s.attemptedNodes = make(map[string]int)
			}
			s.attemptedNodes[node]++
			s.leased = int8(i + 1) // 登记租约：该站在途，超时由 Reclaim 回收
			s.leaseAt = at
			s.nonce = t.Nonce // 本次派发凭据；重派会覆盖，老 worker 的迟到因此失效
			s.leasedNode = node
			s.waitLane = 0
			r.activeLeases[node]++
		}
	}
	return out
}

// finalizeLocked 把一条终判落账（responded/final/流式回调）。
func (r *Round) finalizeLocked(s *siteState, v *mspb.Verdict) {
	if s.finalized {
		return
	}
	s.finalized = true
	s.waitLane = 0
	r.responded++
	r.final = append(r.final, v)
	r.emitLocked(v)
}

// nodeAliveLocked 判定节点是否仍在线：有挂起 Pull、有在途租约、或最近出现过。
// 节点中途下线时，它的 Pull 会随连接断开退出、租约最终被回收，超过宽限后即判离线。
func (r *Round) nodeAliveLocked(node string, now time.Time) bool {
	if r.activePulls[node] > 0 || r.activeLeases[node] > 0 {
		return true
	}
	t := r.lastSeen[node]
	return !t.IsZero() && now.Sub(t) < r.nodeIdleGrace
}

// anyAliveUntriedNodeLocked 是否还有在线且从未拉过该站的节点。
func (r *Round) anyAliveUntriedNodeLocked(s *siteState, lane int, now time.Time) bool {
	for n := range r.nodes[lane] {
		if s.attemptedNodes[n] == 0 && r.nodeAliveLocked(n, now) {
			return true
		}
	}
	return false
}

// finalizeFailureLocked 在最大重试次数用尽后继承最后一次异常落终判。
// 按用户口径：达到上限即确定不可用，写库——清掉 InfraErr/NavTimeout，
// 否则 report.Updates 会按 IGNORE 跳过；status/evidence/node 保留最后一次异常的原貌。
func (r *Round) finalizeFailureLocked(s *siteState, lane int, v *mspb.Verdict) {
	if s.finalized {
		return
	}
	if v == nil {
		st := check.Raw
		if lane == 1 {
			st = check.JS
		}
		v = &mspb.Verdict{SiteId: s.id, Name: s.name, Url: s.url,
			Status: string(check.Error), Stage: string(st), Evidence: "retry budget exhausted"}
	}
	out := &mspb.Verdict{
		SiteId: v.GetSiteId(), Name: v.GetName(), Url: v.GetUrl(),
		Status: v.GetStatus(), Stage: v.GetStage(), Evidence: v.GetEvidence(),
		Node: v.GetNode(),
	}
	if out.SiteId == 0 {
		out.SiteId = s.id
	}
	if out.Name == "" {
		out.Name = s.name
	}
	if out.Url == "" {
		out.Url = s.url
	}
	if out.Status == "" {
		out.Status = string(check.Error)
	}
	r.finalizeLocked(s, out)
}

// Report：worker 逐条回传。master 记录节点失败并按节点轮转重试；
// RUN 立即成功；升级/重试都由 master 回灌队列，worker 不自己处理。
func (r *Round) Report(ctx context.Context, req *mspb.ReportRequest) (*mspb.ReportResponse, error) {
	if err := r.checkToken(ctx); err != nil {
		return nil, err
	}
	v := req.GetVerdict()
	if v == nil {
		return nil, status.Error(codes.InvalidArgument, "verdict 为空")
	}
	i := laneIdx(req.GetLane())
	if i < 0 {
		return nil, status.Error(codes.InvalidArgument, "lane 未指定")
	}
	r.mu.Lock()
	defer r.mu.Unlock()

	s := r.sites[v.GetSiteId()]
	if s == nil {
		return &mspb.ReportResponse{Action: r.assignOrDoneLocked()}, nil
	}
	// per-dispatch token：回传必须带当前派发的 nonce 且腿号匹配才认账。
	if s.leased != int8(i+1) || v.GetNonce() == 0 || v.GetNonce() != s.nonce {
		return &mspb.ReportResponse{Action: r.assignOrDoneLocked()}, nil
	}
	node := s.leasedNode
	if node == "" {
		node = strings.TrimSpace(v.GetNode())
		if node == "" {
			node = "unknown"
		}
	}
	s.leased = 0 // 认账即撤销在途租约
	s.nonce = 0
	s.leasedNode = ""
	r.activeLeases[node]--
	r.lastSeen[node] = r.now()
	r.reports++
	if i == 0 {
		r.httpDone++
	} else {
		r.brDone++
	}

	// RUN 是唯一立即成功终态。
	if v.GetStatus() == string(check.Run) {
		r.finalizeLocked(s, v)
		return &mspb.ReportResponse{Action: r.assignOrDoneLocked()}, nil
	}

	// 升级：HTTP 初判（SPA 或瞬态错误）转 Browser 队列。
	if v.GetEscalate() && !s.escalated {
		s.escalated = true
		s.attempts = 0 // 渲染腿从首次派发重新计；attemptedNodes 保留用于优先避开已拉过的机器
		s.lastFailure = nil
		r.enqueueSiteLocked(s, 1)
		return &mspb.ReportResponse{Action: r.assignOrDoneLocked()}, nil
	}

	// 其余非 RUN 判定（LOST/ERROR/TIMEOUT/裸 HTTP 码/IGNORE）均视为异常：
	// 未到最大重试次数 → 回队尾，优先等未拉过该站的节点；达到上限 → 继承最后一次异常落库。
	s.lastFailure = v
	if s.attempts >= r.maxAttempts(i) {
		r.finalizeFailureLocked(s, i, v)
	} else {
		r.enqueueSiteLocked(s, i)
	}
	return &mspb.ReportResponse{Action: r.assignOrDoneLocked()}, nil
}

// Reclaim 扫描在途租约：
//   - 租约超时：继承租约超时异常；未达最大重试次数则回队尾换节点，达到上限则落库；
//   - 等待中的任务若已无在线未试节点，唤醒本腿挂起 Pull，让已试节点按剩余预算接手。
//
// 由 masterCmd 的后台 ticker 驱动。返回本轮处理数（回收 + 终结）。
func (r *Round) Reclaim(now time.Time) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	reclaimed := 0
	for id, s := range r.sites {
		if s.finalized {
			continue
		}
		if s.leased != 0 {
			lane := int(s.leased) - 1
			lease := r.leaseHTTP
			if lane == 1 {
				lease = r.leaseBrowser
			}
			if lease <= 0 || now.Sub(s.leaseAt) < lease {
				continue
			}
			node := s.leasedNode
			s.leased = 0
			s.nonce = 0 // 作废本次派发凭据：老 worker 之后回传一律不认
			s.leasedNode = ""
			if node != "" {
				r.activeLeases[node]--
			}
			st := check.Raw
			if lane == 1 {
				st = check.JS
			}
			v := &mspb.Verdict{
				SiteId: id, Name: s.name, Url: s.url,
				Status: string(check.Error), Stage: string(st),
				Evidence: "lease timeout: worker 领走后未响应",
				InfraErr: "lease timeout: worker 领走后未响应", Node: node,
			}
			s.lastFailure = v
			if s.attempts >= r.maxAttempts(lane) {
				r.finalizeFailureLocked(s, lane, v)
			} else {
				r.enqueueSiteLocked(s, lane)
			}
			reclaimed++
			continue
		}
		// 等待未试节点的任务：若该腿已无在线未试节点，唤醒挂起 Pull，
		// 让已试节点按剩余重试预算接手（避免节点中途下线卡死收口）。
		if s.waitLane == 0 || s.attempts == 0 {
			continue
		}
		lane := int(s.waitLane) - 1
		if s.attempts >= r.maxAttempts(lane) {
			r.removeQueuedLocked(lane, id)
			r.finalizeFailureLocked(s, lane, s.lastFailure)
			reclaimed++
			continue
		}
		if len(r.nodes[lane]) > 0 && !r.anyAliveUntriedNodeLocked(s, lane, now) {
			r.signalLocked(lane)
		}
	}
	if reclaimed > 0 {
		r.announceClosedLocked() // 若因回收/终结凑齐收口，唤醒挂起 Pull + 轮末退出
	}
	return reclaimed
}

// Verdicts 返回本轮终判快照（已响应队列）。收口后由轮末逻辑读取转写库。
// 拷贝返回：调用方拿到的是不可变视图，不受后续 Report 影响。
func (r *Round) Verdicts() []*mspb.Verdict {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]*mspb.Verdict, len(r.final))
	copy(out, r.final)
	return out
}

// assignOrDoneLocked：收口了就发哨兵（并唤醒全部挂起 Pull），否则让 worker 继续拉。
// 调用方须持锁。
func (r *Round) assignOrDoneLocked() mspb.Action {
	if r.closedLocked() {
		r.announceClosedLocked()
		return mspb.Action_ROUND_DONE
	}
	return mspb.Action_ASSIGN
}

// Progress 是主从进度条五行的一致快照（爬取派发/爬取响应/渲染派发/渲染响应/所有任务）。
type Progress struct {
	HTTPDisp, HTTPTotal                    int // 派发：分子=该腿累计已派发；分母=已派发+队列剩余（用户口径）
	HTTPDone                               int // 响应：该腿已认账数；派发-响应=该腿在途（哈希表规模）
	BrowserDisp, BrowserTotal, BrowserDone int
	Reports                                int // 总响应 = HTTPDone + BrowserDone（「所有任务」分子）
}

// Snapshot 供进度条读。重试/升级回灌让分母随新增派发增长（一次派发算一个任务），
// 所以「所有任务」分母可能大于首轮清单——这是设计口径。
func (r *Round) Snapshot() Progress {
	r.mu.Lock()
	defer r.mu.Unlock()
	var p Progress
	for _, s := range r.sites {
		p.HTTPDisp += s.httpDisp
		p.BrowserDisp += s.brDisp
	}
	p.HTTPTotal = p.HTTPDisp + len(r.queue[0])
	p.BrowserTotal = p.BrowserDisp + len(r.queue[1])
	p.HTTPDone = r.httpDone
	p.BrowserDone = r.brDone
	p.Reports = r.reports
	return p
}

// Register 把一轮挂到 grpc 服务上，命令与测试共用同一份实现（D1 复用）。
func Register(s grpc.ServiceRegistrar, r *Round) { mspb.RegisterCheckServer(s, r) }

// Completed 报告本轮是否已收口（每个站都拿到终判）。masterCmd 据此决定写库/丢弃。
func (r *Round) Completed() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.closedLocked()
}

// ToVerdicts 把终判集转成 []pipeline.Verdict——轮末 report.Finalize/Write/Print 与
// feishu 的既有契约都按 pipeline.Verdict 定义，这里只做字段搬运，判定语汇不复制。
func (r *Round) ToVerdicts() []pipeline.Verdict {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]pipeline.Verdict, 0, len(r.final))
	for _, v := range r.final {
		out = append(out, ToPipelineVerdict(v))
	}
	return out
}

// ToPipelineVerdict 单条搬运 proto→pipeline.Verdict。流式通知（SetOnVerdict）
// 与轮末快照共用同一份字段映射，避免两边各写一份、日后字段漂移。
func ToPipelineVerdict(v *mspb.Verdict) pipeline.Verdict {
	return pipeline.Verdict{
		SiteID:     int(v.GetSiteId()),
		Name:       v.GetName(),
		URL:        v.GetUrl(),
		Status:     check.Verdict(v.GetStatus()),
		Stage:      check.Stage(v.GetStage()),
		Evidence:   v.GetEvidence(),
		Node:       v.GetNode(),
		InfraErr:   v.GetInfraErr(),
		NavTimeout: v.GetNavTimeout(),
	}
}
