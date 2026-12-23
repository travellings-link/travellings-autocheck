// Package maintainer 把「结果不可信」（IGNORE）的站点推送给主要维护者：
// 在仓库里开 Issue，已存在则追加评论——不重复开启、只往后留言。
//
// 三条与 internal/feishu 一致的出口口径：
//   - 环境变量未配置 = 静默跳过，巡查照常（跳过不是失败）
//   - 发送失败只记日志，不推翻本轮结论
//   - 流式推送、无条数上限：master 每产生一个终判就推一条，一条都不许丢
//
// 认证走 GitHub App：进程内用内置 RSA 私钥签 RS256 JWT 换 installation token
// （一小时过期，按需续签）。不用长期 PAT：PAT 会过期、要人工换、权限还过宽。
package maintainer

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"travellings-bot-go/pipeline"

	"github.com/rs/zerolog"
)

// pkglog 由 SetLogger 注入；未注入时静默（与 pipeline/feishu 同款约定）。
var pkglog = zerolog.Nop()

// SetLogger 让调用方把配置好的 logger 传进来，跳过与失败的日志才能落对出口。
func SetLogger(l zerolog.Logger) { pkglog = l }

// apiBase 是 GitHub REST 根。测试替换成 httptest 地址；
// 不额外暴露环境变量——运维没有理由把 Issue 开到 GitHub 之外。
var apiBase = "https://api.github.com"

const (
	// defaultRepo：不可信结果天然归属本仓库（.github/ISSUE_TEMPLATE 就在这儿）。
	defaultRepo = "travellings-link/travellings-autocheck"
	// defaultSiteRepo：站长申请/变更 Issue 所在的仓库（成员收录申请开在这里）。
	defaultSiteRepo = "travellings-link/travellings"

	// 搜索分页上限：100/页 × 10 页，覆盖本仓库 open 巡查 Issue 的规模绰绰有余。
	maxPages = 10

	// titlePrefix 是去重锚点：标题带站点 ID，人肉翻 Issue 列表也能一眼对上。
	titlePrefix = "[巡查]"

	// labelLowConfidence 是仓库里已有的标签（描述：「巡查时被系统标记为低置信度结果，
	// 巡查无法完成」），正好对上 IGNORE 的语义，直接复用而不是另建一个。
	labelLowConfidence = "低置信度"

	// labelSystemError 是「本轮整体不可信」的标签（仓库已有），与逐站的「低置信度」区分：
	// 前者是我们自己的管线出了问题，后者是某个站点结果存疑。
	labelSystemError = "系统异常"

	// ignorePerRoundLimit 是一轮内逐站开单的条数上限。
	//
	// 超过这个数就不再是「个别站点存疑」，而是系统性故障——CDP 断连、浏览器批量崩溃、
	// 站点集体超时，都会让整轮判成 IGNORE。这时逐站开单只会把仓库刷成一片，
	// 真正要看的那个信号（本轮整体坏了）反而被淹没。所以改为：前 limit 条照常开单，
	// 从第 limit+1 条起停手，轮末汇总开一张「系统异常」。
	ignorePerRoundLimit = 20
)

// Config 是运行所需的环境变量；缺任何一项都视为未配置。
type Config struct {
	AppID          string // GITHUB_APP_ID
	PrivateKey     string // GITHUB_APP_PRIVATE_KEY：PEM 内容，或指向 PEM 的文件路径
	InstallationID string // GITHUB_APP_INSTALLATION_ID
	Repo           string // GITHUB_REPO：owner/repo，留空用 defaultRepo
	Maintainer     string // GITHUB_MAINTAINER：主要维护者的 GitHub 登录名
}

// FromEnv 按约定读环境变量；不在这里做校验，Enabled 说了算。
func FromEnv() Config {
	return Config{
		AppID:          os.Getenv("GITHUB_APP_ID"),
		PrivateKey:     os.Getenv("GITHUB_APP_PRIVATE_KEY"),
		InstallationID: os.Getenv("GITHUB_APP_INSTALLATION_ID"),
		Repo:           os.Getenv("GITHUB_REPO"),
		Maintainer:     os.Getenv("GITHUB_MAINTAINER"),
	}
}

// Enabled 只在「要不要推给人」和「用什么身份推」都齐了时为真。
func (c Config) Enabled() bool {
	return c.Maintainer != "" && c.AppID != "" && c.PrivateKey != "" && c.InstallationID != ""
}

func (c Config) repo() string {
	if c.Repo == "" {
		return defaultRepo
	}
	return c.Repo
}

// Pusher 收集本轮全部不可信结果，**轮末**统一推送。
//
// 为什么不在产生时就推：一轮 IGNORE 的**条数本身就是信号**。个别站点存疑，逐站开单
// 让人去核对站点；而整轮大面积判 IGNORE（CDP 断连、浏览器集体崩溃、清单来源坏掉）
// 时，逐站开单只会把仓库刷成一片，真正要看的那条（本轮整体坏了）反而被淹没。
// 所以先收着，轮末按条数决定推什么：
//   - 不超过 ignorePerRoundLimit：逐站开单，人去核对站点；
//   - 超过：一张「系统异常」，说的是管线坏了，附几条例样点。
//
// Push 会被 master 持 r.mu 的终结路径调用，所以它只做 append，永不阻塞、不发起 IO。
type Pusher struct {
	cfg Config

	mu       sync.Mutex
	verdicts []pipeline.Verdict

	// ctx 供轮末推送用：那时调用方的 ctx 多半已被取消。
	ctx  context.Context
	once sync.Once
}

// NewPusher 起后台推送协程。未配置时返回 nil，Push/Close 对 nil 安全——
// 于是调用方可以无条件接线，跳过逻辑只活在这一个地方。
func NewPusher(ctx context.Context, cfg Config) *Pusher {
	if !cfg.Enabled() {
		pkglog.Debug().Msg("未配置 GITHUB_MAINTAINER / GITHUB_APP_*，跳过不可信结果的 Issue 推送")
		return nil
	}
	// 摘掉取消：轮末 ctx 会被取消，而推送要活到 Close 冲刷完。
	return &Pusher{cfg: cfg, ctx: context.WithoutCancel(ctx)}
}

// Push 入队一条终判，立即返回。非 IGNORE 的直接丢弃——滚动式过滤，调用方不必自己判。
func (p *Pusher) Push(v pipeline.Verdict) {
	if p == nil || !v.Ignored() {
		return
	}
	p.mu.Lock()
	p.verdicts = append(p.verdicts, v)
	p.mu.Unlock()
}

// Close 在轮末把攒下的结果一次性送出去。
func (p *Pusher) Close() {
	if p == nil {
		return
	}
	p.once.Do(func() {
		p.mu.Lock()
		vs := p.verdicts
		p.verdicts = nil
		p.mu.Unlock()
		if len(vs) == 0 {
			return
		}
		if err := p.report(vs); err != nil {
			pkglog.Error().Err(err).Int("ignored", len(vs)).Msg("不可信结果推送失败")
		}
	})
}

// report 按条数决定推什么：少量就逐站开单，爆量就只发一张系统异常。
func (p *Pusher) report(vs []pipeline.Verdict) error {
	if len(vs) > ignorePerRoundLimit {
		sample := vs
		if len(sample) > 5 {
			sample = sample[:5]
		}
		return Alert(p.ctx, p.cfg, SystemAlert{
			Kind:  "ignore-flood",
			Title: "不可信结果过多",
			Summary: fmt.Sprintf("本轮不可信结果 %d 条，超过阈值 %d 条",
				len(vs), ignorePerRoundLimit),
			Sample: sample,
		})
	}

	c, err := newClient(p.cfg)
	if err != nil {
		return err
	}
	open, err := c.openIssues(p.ctx)
	if err != nil {
		return err
	}
	var created, commented int
	for _, v := range vs {
		num := open[siteMarker(v.SiteID)]
		if err := c.pushOne(p.ctx, p.cfg, v, num, open); err != nil {
			pkglog.Error().Err(err).Int("site", v.SiteID).Msg("不可信结果推送失败")
			continue
		}
		if num > 0 {
			commented++
		} else {
			created++
		}
	}
	pkglog.Info().Int("created", created).Int("commented", commented).
		Str("maintainer", p.cfg.Maintainer).Msg("不可信结果已推送主要维护者")
	return nil
}

// AlertRate 在本轮合格率低于阈值时开「系统异常」单。
//
// 低合格率与低置信度是不同的问题：低置信度是「某些站点判不准」，合格率不足是
// 「本轮整体不可信、按契约整轮丢弃不写库」——后者说明管线和站点群同时出了问题，
// 光看逐站单子是看不出这个的，必须有一条独立的告警。
// sites 只用于正文里说明规模。
func (p *Pusher) AlertRate(pct, minPct float64, sites int) {
	if p == nil {
		return
	}
	if err := Alert(p.ctx, p.cfg, SystemAlert{
		Kind:  "low-pass-rate",
		Title: "本轮合格率过低",
		Summary: fmt.Sprintf("本轮 RUN 占比 **%.1f%%**，低于阈值 **%.1f%%**（共 %d 站）。",
			pct, minPct, sites),
	}); err != nil {
		pkglog.Error().Err(err).Float64("run_pct", pct).Msg("低合格率告警发送失败")
	}
}

// pushOne 落一条：num>0 往该 Issue 留言（不重复开启），否则新建并把新号写回 open。
func (c *client) pushOne(ctx context.Context, cfg Config, v pipeline.Verdict, num int, open map[string]int) error {
	if num > 0 {
		if err := c.post(ctx, "/repos/"+cfg.repo()+"/issues/"+strconv.Itoa(num)+"/comments",
			map[string]any{"body": issueBody(v, false)}, nil); err != nil {
			return fmt.Errorf("站点 %d 留言到 #%d: %w", v.SiteID, num, err)
		}
		return nil
	}
	var res struct {
		Number int `json:"number"`
	}
	// assignees 走 API 字段而不是正文 @人：正文提及是噪声，指派才是能追踪的归属。
	// labels 直接用仓库里已有的「低置信度」，不新建标签——标签体系是人的，程序只借用。
	body := map[string]any{
		"title":     issueTitle(v),
		"body":      issueBody(v, true),
		"assignees": []string{cfg.Maintainer},
		"labels":    []string{labelLowConfidence},
	}
	err := c.post(ctx, "/repos/"+cfg.repo()+"/issues", body, &res)
	if err != nil && isAssignFailure(err) {
		// 维护者不是仓库协作者、或换到别的仓库时该仓库没有「低置信度」标签，
		// GitHub 都回 422 拒整单。丢单比丢指派/丢标签更糟：降级重开，原因记日志。
		pkglog.Warn().Int("site", v.SiteID).Err(err).Str("maintainer", cfg.Maintainer).
			Msg("指派或标签被拒，改为不带 assignees/labels 开单")
		delete(body, "assignees")
		delete(body, "labels")
		err = c.post(ctx, "/repos/"+cfg.repo()+"/issues", body, &res)
	}
	if err != nil {
		return fmt.Errorf("站点 %d 开 Issue: %w", v.SiteID, err)
	}
	open[siteMarker(v.SiteID)] = res.Number
	return nil
}

// siteMarker 是去重锚点：带 ID 后的空格，否则 #1 会把 #12 认成自己。
func siteMarker(id int) string {
	return titlePrefix + " #" + strconv.Itoa(id) + " "
}

func issueTitle(v pipeline.Verdict) string {
	return siteMarker(v.SiteID) + displayName(v) + " 结果不可信"
}

// issueBody 生成正文。新建与留言共用同一份事实表——排查时两处看到的东西必须一致。
func issueBody(v pipeline.Verdict, created bool) string {
	var b strings.Builder
	if created {
		b.WriteString("本轮巡查判为 **IGNORE**：该站结果不可信，已跳过写库。\n\n")
	} else {
		b.WriteString("本轮巡查**再次**判为 **IGNORE**（结果不可信，未写库）。\n\n")
	}
	b.WriteString("| 项 | 值 |\n| --- | --- |\n")
	fmt.Fprintf(&b, "| 站点 | %s |\n", cell(displayName(v)))
	fmt.Fprintf(&b, "| 站点 ID | %d |\n", v.SiteID)
	fmt.Fprintf(&b, "| 地址 | %s |\n", cell(v.URL))
	fmt.Fprintf(&b, "| 判定 | %s |\n", cell(string(v.Status)))
	fmt.Fprintf(&b, "| 阶段 | %s |\n", cell(string(v.Stage)))
	fmt.Fprintf(&b, "| 不可信原因 | **%s** |\n", cell(reasonText(v)))
	fmt.Fprintf(&b, "| 证据 | %s |\n", cell(v.Evidence))
	fmt.Fprintf(&b, "| 时间 | %s |\n", time.Now().Format("2006-01-02 15:04 MST"))
	return b.String()
}

// reasonText 用一眼能分流的话说人话，正文里不再裸露 InfraErr/NavTimeout 这两个内部词。
func reasonText(v pipeline.Verdict) string {
	switch {
	case v.InfraErr != "":
		return "工具链故障：" + v.InfraErr
	case v.NavTimeout != "":
		return "站点导航超时：" + v.NavTimeout
	}
	return "结果不可信"
}

func displayName(v pipeline.Verdict) string {
	if n := strings.TrimSpace(v.Name); n != "" {
		return n
	}
	if n := strings.TrimSpace(v.URL); n != "" {
		return n
	}
	return strconv.Itoa(v.SiteID)
}

// cell 让任意文本在表格里安全落位：竖线会切断单元格，换行会切断表格。
func cell(s string) string {
	s = strings.ReplaceAll(s, "|", "\\|")
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.TrimSpace(s)
	if s == "" {
		return "—"
	}
	return s
}

// —— 以下是与 GitHub 打交道的那一层 ——

type client struct {
	cfg  Config
	key  *rsa.PrivateKey
	http *http.Client

	mu    sync.Mutex
	token string
	exp   time.Time
}

func newClient(cfg Config) (*client, error) {
	key, err := loadKey(cfg.PrivateKey)
	if err != nil {
		return nil, err
	}
	// 轮末不是热路径：15s 够 GitHub 慢一回，又不至于把已经结束的轮次拖住。
	return &client{cfg: cfg, key: key, http: &http.Client{Timeout: 15 * time.Second}}, nil
}

// loadKey 接受 PEM 内容或 PEM 文件路径——服务器上放文件比往 env 里塞多行更常见。
func loadKey(s string) (*rsa.PrivateKey, error) {
	if !strings.Contains(s, "-----BEGIN") {
		raw, err := os.ReadFile(s)
		if err != nil {
			return nil, fmt.Errorf("读取 GITHUB_APP_PRIVATE_KEY 文件: %w", err)
		}
		s = string(raw)
	}
	block, _ := pem.Decode([]byte(s))
	if block == nil {
		return nil, errors.New("GITHUB_APP_PRIVATE_KEY 不是合法 PEM")
	}
	if k, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		return k, nil
	}
	// GitHub 下发的是 PKCS#8，openssl 手工转出来的常是 PKCS#1，两种都收。
	anyKey, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("解析 GITHUB_APP_PRIVATE_KEY: %w", err)
	}
	k, ok := anyKey.(*rsa.PrivateKey)
	if !ok {
		return nil, errors.New("GITHUB_APP_PRIVATE_KEY 不是 RSA 私钥")
	}
	return k, nil
}

// SiteNotifier 在站长的申请/变更 Issue 下追加自动巡查提醒评论。
// 凭据复用 GITHUB_APP_*（不要求 GITHUB_MAINTAINER）；目标仓库默认 travellings-link/travellings，
// 可用 GITHUB_SITE_REPO 覆盖。未配置 App 凭据时返回 nil，调用方跳过即可。
type SiteNotifier struct {
	c *client
}

// NewSiteNotifierFromEnv 从环境变量构造站长 Issue 评论器；凭据不全返回 (nil, nil)。
func NewSiteNotifierFromEnv() (*SiteNotifier, error) {
	appID := os.Getenv("GITHUB_APP_ID")
	key := os.Getenv("GITHUB_APP_PRIVATE_KEY")
	inst := os.Getenv("GITHUB_APP_INSTALLATION_ID")
	if appID == "" || key == "" || inst == "" {
		pkglog.Debug().Msg("未配置 GITHUB_APP_*，跳过站长 Issue 回复")
		return nil, nil
	}
	repo := strings.TrimSpace(os.Getenv("GITHUB_SITE_REPO"))
	if repo == "" {
		repo = defaultSiteRepo
	}
	c, err := newClient(Config{AppID: appID, PrivateKey: key, InstallationID: inst, Repo: repo})
	if err != nil {
		return nil, err
	}
	return &SiteNotifier{c: c}, nil
}

// Comment 给指定 Issue 追加一条评论。n 为 nil 时静默跳过。
func (n *SiteNotifier) Comment(ctx context.Context, issue int, body string) error {
	if n == nil || n.c == nil {
		return nil
	}
	if issue <= 0 {
		return fmt.Errorf("无效的站点 Issue 编号: %d", issue)
	}
	if strings.TrimSpace(body) == "" {
		return errors.New("Issue 评论内容为空")
	}
	return n.c.post(ctx, "/repos/"+n.c.cfg.repo()+"/issues/"+strconv.Itoa(issue)+"/comments",
		map[string]any{"body": body}, nil)
}

// Reopen 把站长 Issue 重新打开。autocheck 追加巡查提醒后调用，让 Issue
// 回到 Open 列表并触发现有 issue-reopen.yml 的「待回应」标记；幂等。
func (n *SiteNotifier) Reopen(ctx context.Context, issue int) error {
	if n == nil || n.c == nil {
		return nil
	}
	if issue <= 0 {
		return fmt.Errorf("无效的站点 Issue 编号: %d", issue)
	}
	return n.c.patch(ctx, "/repos/"+n.c.cfg.repo()+"/issues/"+strconv.Itoa(issue),
		map[string]any{"state": "open"}, nil)
}

// PatrolAlertLabel 是 autocheck 发出巡查提醒时给站长 Issue 追加的标签（travellings 仓已有）。
const PatrolAlertLabel = "巡查异常"

// AutoPatrolLabel 标记「本 Issue 由自动巡查程序控制」。open 且不带它的 Issue 视为人工接管，
// 程序不再评论、重开或关闭；程序接手时打上，恢复关单时去掉。
const AutoPatrolLabel = "自动巡查"

// issueState 读取 Issue 当前状态与标签集合。
func (n *SiteNotifier) issueState(ctx context.Context, issue int) (string, map[string]bool, error) {
	var cur struct {
		State  string `json:"state"`
		Labels []struct {
			Name string `json:"name"`
		} `json:"labels"`
	}
	if err := n.c.get(ctx, "/repos/"+n.c.cfg.repo()+"/issues/"+strconv.Itoa(issue), &cur); err != nil {
		return "", nil, err
	}
	labels := make(map[string]bool, len(cur.Labels))
	for _, l := range cur.Labels {
		labels[l.Name] = true
	}
	return cur.State, labels, nil
}

// AutoControlled 判断巡查提醒能否由程序处理这个 Issue：已关闭的单由程序接手；
// open 的单只有带 AutoPatrolLabel 才归程序，否则是人工接管，返回 false。
func (n *SiteNotifier) AutoControlled(ctx context.Context, issue int) (bool, error) {
	if n == nil || n.c == nil {
		return false, nil
	}
	if issue <= 0 {
		return false, fmt.Errorf("无效的站点 Issue 编号: %d", issue)
	}
	state, labels, err := n.issueState(ctx, issue)
	if err != nil {
		return false, err
	}
	return state != "open" || labels[AutoPatrolLabel], nil
}

// AddLabel 给站长 Issue 追加标签。POST /labels 是追加语义，不会覆盖已有标签；
// 已带该标签时 GitHub 原样返回，天然幂等。
func (n *SiteNotifier) AddLabel(ctx context.Context, issue int, labels ...string) error {
	if n == nil || n.c == nil {
		return nil
	}
	if issue <= 0 {
		return fmt.Errorf("无效的站点 Issue 编号: %d", issue)
	}
	if len(labels) == 0 {
		return errors.New("标签为空")
	}
	for _, l := range labels {
		if strings.TrimSpace(l) == "" {
			return errors.New("标签为空")
		}
	}
	return n.c.post(ctx, "/repos/"+n.c.cfg.repo()+"/issues/"+strconv.Itoa(issue)+"/labels",
		map[string]any{"labels": labels}, nil)
}

// CloseRecovered 在站点恢复 RUN 后给巡查异常单收尾：仅当 Issue 仍处于 open 且
// 带 AutoPatrolLabel（程序控制）时，追加恢复评论、关闭 Issue，再移除巡查异常与自动巡查标签。
// 人工接管（open 但无 AutoPatrolLabel）或已关闭的 Issue 不动；返回是否真的执行了收尾。
func (n *SiteNotifier) CloseRecovered(ctx context.Context, issue int, body string) (bool, error) {
	if n == nil || n.c == nil {
		return false, nil
	}
	if issue <= 0 {
		return false, fmt.Errorf("无效的站点 Issue 编号: %d", issue)
	}
	path := "/repos/" + n.c.cfg.repo() + "/issues/" + strconv.Itoa(issue)
	state, labels, err := n.issueState(ctx, issue)
	if err != nil {
		return false, err
	}
	if state != "open" || !labels[AutoPatrolLabel] {
		return false, nil
	}
	if err := n.Comment(ctx, issue, body); err != nil {
		return false, err
	}
	if err := n.c.patch(ctx, path, map[string]any{"state": "closed"}, nil); err != nil {
		return false, err
	}
	// 标签清理放在关单之后尽力而为：Issue 已关，标签残留只影响观感，不该回滚结果。
	for _, l := range []string{PatrolAlertLabel, AutoPatrolLabel} {
		if labels[l] {
			_ = n.c.do(ctx, http.MethodDelete, path+"/labels/"+url.PathEscape(l), nil, nil)
		}
	}
	return true, nil
}

// accessToken 按需自签自换 installation token；提前 5 分钟过期，避免边界上被拒。
func (c *client) accessToken(ctx context.Context) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.token != "" && time.Now().Before(c.exp) {
		return c.token, nil
	}
	appJWT, err := signJWT(c.cfg.AppID, c.key, time.Now())
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		apiBase+"/app/installations/"+c.cfg.InstallationID+"/access_tokens", nil)
	if err != nil {
		return "", err
	}
	c.setHeaders(req, "Bearer "+appJWT)
	resp, err := c.http.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := readBody(resp)
	if err != nil {
		return "", err
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return "", fmt.Errorf("换 installation token: http %d: %s", resp.StatusCode, clip(string(raw)))
	}
	var out struct {
		Token     string `json:"token"`
		ExpiresAt string `json:"expires_at"`
	}
	if err := json.Unmarshal(raw, &out); err != nil || out.Token == "" {
		return "", fmt.Errorf("换 installation token 失败: %s", clip(string(raw)))
	}
	c.token = out.Token
	// 解析不了就保守当作 55 分钟有效——总比每站都重新换一次好。
	c.exp = time.Now().Add(55 * time.Minute)
	if t, err := time.Parse(time.RFC3339, out.ExpiresAt); err == nil {
		c.exp = t.Add(-5 * time.Minute)
	}
	return c.token, nil
}

// signJWT 签 GitHub App 要求的 RS256 JWT（iat 回拨 60s 容忍时钟漂移，exp ≤ 10min）。
func signJWT(appID string, key *rsa.PrivateKey, now time.Time) (string, error) {
	claims, err := json.Marshal(map[string]any{
		"iat": now.Add(-60 * time.Second).Unix(),
		"exp": now.Add(9 * time.Minute).Unix(),
		"iss": appID,
	})
	if err != nil {
		return "", err
	}
	signing := b64(`{"alg":"RS256","typ":"JWT"}`) + "." + b64(string(claims))
	sum := sha256.Sum256([]byte(signing))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
	if err != nil {
		return "", err
	}
	return signing + "." + base64.RawURLEncoding.EncodeToString(sig), nil
}

func b64(s string) string { return base64.RawURLEncoding.EncodeToString([]byte(s)) }

// openIssues 一次搜全 open 的巡查 Issue，返回「去重锚点 → Issue 号」。
//
// 用搜索而不是逐站查：一轮几十个不可信站，逐站查会撞 30 次/分的搜索限流。
// 代价是搜索索引有秒级延迟——但一轮只判一次站，下一次是隔天的新进程，
// 同轮重复开单由 Report 里的 open[key] = num 兜住。
func (c *client) openIssues(ctx context.Context) (map[string]int, error) {
	q := "repo:" + c.cfg.repo() + " is:issue is:open in:title 巡查"
	out := map[string]int{}
	for page := 1; page <= maxPages; page++ {
		v := url.Values{}
		v.Set("q", q)
		v.Set("per_page", "100")
		v.Set("page", strconv.Itoa(page))
		var res struct {
			Items []struct {
				Number      int             `json:"number"`
				Title       string          `json:"title"`
				PullRequest json.RawMessage `json:"pull_request"`
			} `json:"items"`
		}
		if err := c.get(ctx, "/search/issues?"+v.Encode(), &res); err != nil {
			return nil, err
		}
		for _, it := range res.Items {
			if len(it.PullRequest) > 0 {
				continue // 搜索会把 PR 混进来，标题锚点不该被 PR 占位
			}
			// 只认「前缀是锚点」：标题里出现 #12 不等于它就是 12 号站的单。
			key := markerOf(it.Title)
			if key == "" {
				continue
			}
			if _, dup := out[key]; !dup {
				out[key] = it.Number
			}
		}
		if len(res.Items) < 100 {
			return out, nil
		}
	}
	pkglog.Warn().Int("pages", maxPages).Msg("open Issue 超过搜索分页上限，更早的单可能没被识别")
	return out, nil
}

// markerOf 从标题里切出「[巡查] #<id> 」这一段；切不出来返回空。
func markerOf(title string) string {
	rest, ok := strings.CutPrefix(title, titlePrefix+" #")
	if !ok {
		return ""
	}
	id, _, ok := strings.Cut(rest, " ")
	if !ok || id == "" {
		return ""
	}
	if _, err := strconv.Atoi(id); err != nil {
		return ""
	}
	return titlePrefix + " #" + id + " "
}

// isAssignFailure 认 422：GitHub 对「assignee 不是协作者」用 422 拒绝整单请求。
func isAssignFailure(err error) bool {
	return err != nil && strings.Contains(err.Error(), "http 422")
}

func (c *client) get(ctx context.Context, path string, out any) error {
	return c.do(ctx, http.MethodGet, path, nil, out)
}

func (c *client) post(ctx context.Context, path string, body, out any) error {
	return c.do(ctx, http.MethodPost, path, body, out)
}

func (c *client) patch(ctx context.Context, path string, body, out any) error {
	return c.do(ctx, http.MethodPatch, path, body, out)
}

func (c *client) do(ctx context.Context, method, path string, body, out any) error {
	token, err := c.accessToken(ctx)
	if err != nil {
		return err
	}
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rdr = strings.NewReader(string(b))
	}
	req, err := http.NewRequestWithContext(ctx, method, apiBase+path, rdr)
	if err != nil {
		return err
	}
	c.setHeaders(req, "Bearer "+token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := readBody(resp)
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("%s %s: http %d: %s", method, path, resp.StatusCode, clip(string(raw)))
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("解析 GitHub 响应: %s", clip(string(raw)))
	}
	return nil
}

func (c *client) setHeaders(req *http.Request, auth string) {
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("Authorization", auth)
}

func readBody(resp *http.Response) ([]byte, error) {
	return io.ReadAll(io.LimitReader(resp.Body, 1<<20))
}

func clip(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 300 {
		return s[:300] + "…"
	}
	return s
}
