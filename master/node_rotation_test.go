package master

import (
	"context"
	"testing"
	"time"

	"google.golang.org/grpc/metadata"

	"travellings-bot-go/internal/report"
	mspb "travellings-bot-go/proto/mspb"
)

func pullNode(t *testing.T, r *Round, lane mspb.Lane, node string) *mspb.Task {
	t.Helper()
	pr, err := r.Pull(tok("t"), &mspb.PullRequest{Lane: lane, Want: 1, Node: node})
	if err != nil {
		t.Fatalf("pull %s: %v", node, err)
	}
	if pr.GetAction() != mspb.Action_ASSIGN || len(pr.GetTasks()) != 1 {
		t.Fatalf("pull %s: want 1 ASSIGN task, got action=%v n=%d", node, pr.GetAction(), len(pr.GetTasks()))
	}
	return pr.GetTasks()[0]
}

func tokCtx(parent context.Context) context.Context {
	return metadata.NewIncomingContext(parent, metadata.Pairs("authorization", "t"))
}

// A 失败后，只要未试过的 B 还活着，A 再拉也不能把同一站派回 A。
func TestFailedSiteNotRedispatchedToSameNodeWhileOtherNodeAlive(t *testing.T) {
	r := NewRound("t", []*mspb.Task{{Id: 1, Url: "u1"}, {Id: 2, Url: "u2"}}, 0)
	a := pullNode(t, r, mspb.Lane_LANE_HTTP, "A")
	b := pullNode(t, r, mspb.Lane_LANE_HTTP, "B")
	if a.GetId() == b.GetId() {
		t.Fatalf("两节点应领到不同站, got %d/%d", a.GetId(), b.GetId())
	}
	if _, err := rep(t, r, a, mspb.Lane_LANE_HTTP, &mspb.Verdict{Status: "ERROR", Stage: "raw", Node: "A"}); err != nil {
		t.Fatal(err)
	}

	// A 再拉：队列里只剩它刚失败的站，B 还持有另一站租约（在线未试），A 必须挂起。
	ctx, cancel := context.WithTimeout(tokCtx(context.Background()), 150*time.Millisecond)
	defer cancel()
	if pr, err := r.Pull(ctx, &mspb.PullRequest{Lane: mspb.Lane_LANE_HTTP, Want: 1, Node: "A"}); err == nil {
		t.Fatalf("A 不应重新领到已失败的站: tasks=%v", pr.GetTasks())
	}

	// B 完成自己的站后，应能领到 A 失败的站并判 RUN。
	if _, err := rep(t, r, b, mspb.Lane_LANE_HTTP, &mspb.Verdict{Status: "RUN", Stage: "raw"}); err != nil {
		t.Fatal(err)
	}
	b2 := pullNode(t, r, mspb.Lane_LANE_HTTP, "B")
	if b2.GetId() != a.GetId() {
		t.Fatalf("B 应接手 A 失败的站 %d, got %d", a.GetId(), b2.GetId())
	}
	rr, err := rep(t, r, b2, mspb.Lane_LANE_HTTP, &mspb.Verdict{Status: "RUN", Stage: "raw"})
	if err != nil {
		t.Fatal(err)
	}
	if rr.GetAction() != mspb.Action_ROUND_DONE {
		t.Fatalf("两站都 RUN 应 ROUND_DONE, got %v", rr.GetAction())
	}
}

// 最大重试次数是硬上限：上限小于节点数时，次数用完即继承最后一次异常，不要求所有节点都试。
func TestRetryCapAuthoritativeBelowNodeCount(t *testing.T) {
	t.Run("retries=0 只试一个节点", func(t *testing.T) {
		r := NewRound("t", oneTask(), 0)
		r.SetHTTPRetries(0)
		a := pullNode(t, r, mspb.Lane_LANE_HTTP, "A")
		rr, err := rep(t, r, a, mspb.Lane_LANE_HTTP, &mspb.Verdict{Status: "ERROR", Stage: "raw", Node: "A"})
		if err != nil {
			t.Fatal(err)
		}
		if rr.GetAction() != mspb.Action_ROUND_DONE || !r.Completed() {
			t.Fatalf("达到上限应立即收口: action=%v completed=%v", rr.GetAction(), r.Completed())
		}
		fs := r.Verdicts()
		if len(fs) != 1 || fs[0].GetStatus() != "ERROR" || fs[0].GetNode() != "A" || fs[0].GetInfraErr() != "" {
			t.Fatalf("应继承 A 的 ERROR 终判, got %v", fs)
		}
		if p := r.Snapshot(); p.HTTPDisp != 1 {
			t.Fatalf("retries=0 只应派发 1 次, got %d", p.HTTPDisp)
		}
	})

	t.Run("retries=1 三个节点只试前两个", func(t *testing.T) {
		r := NewRound("t", oneTask(), 0)
		r.SetHTTPRetries(1)
		a := pullNode(t, r, mspb.Lane_LANE_HTTP, "A")
		if rr, _ := rep(t, r, a, mspb.Lane_LANE_HTTP, &mspb.Verdict{Status: "ERROR", Stage: "raw", Node: "A"}); rr.GetAction() != mspb.Action_ASSIGN {
			t.Fatalf("首次失败未到上限应回队列, got %v", rr.GetAction())
		}
		b := pullNode(t, r, mspb.Lane_LANE_HTTP, "B")
		rr, _ := rep(t, r, b, mspb.Lane_LANE_HTTP, &mspb.Verdict{Status: "ERROR", Stage: "raw", Node: "B"})
		if rr.GetAction() != mspb.Action_ROUND_DONE || !r.Completed() {
			t.Fatalf("达到最大重试次数应收口: action=%v completed=%v", rr.GetAction(), r.Completed())
		}
		fs := r.Verdicts()
		if len(fs) != 1 || fs[0].GetNode() != "B" || fs[0].GetStatus() != "ERROR" {
			t.Fatalf("应继承最后一次异常 B, got %v", fs)
		}
		if p := r.Snapshot(); p.HTTPDisp != 2 {
			t.Fatalf("应派发 2 次, got %d", p.HTTPDisp)
		}
		// C 再来拉只能拿到哨兵，不会再试该站。
		pr, err := r.Pull(tok("t"), &mspb.PullRequest{Lane: mspb.Lane_LANE_HTTP, Want: 1, Node: "C"})
		if err != nil || pr.GetAction() != mspb.Action_ROUND_DONE {
			t.Fatalf("收口后 C 应收到 ROUND_DONE, got action=%v err=%v", pr.GetAction(), err)
		}
	})
}

// 重试次数足够时，未试节点优先：3 个节点各试一次，每个节点恰好 1 次。
func TestMaxAttemptsAllowsEachNodeOnce(t *testing.T) {
	r := NewRound("t", oneTask(), 0)
	r.SetHTTPRetries(2) // 1 次首次 + 2 次重试 = 3 个节点各一次
	a := pullNode(t, r, mspb.Lane_LANE_HTTP, "A")
	if rr, _ := rep(t, r, a, mspb.Lane_LANE_HTTP, &mspb.Verdict{Status: "ERROR", Stage: "raw", Node: "A"}); rr.GetAction() != mspb.Action_ASSIGN {
		t.Fatalf("A 失败后应继续, got %v", rr.GetAction())
	}
	b := pullNode(t, r, mspb.Lane_LANE_HTTP, "B")
	if b.GetId() != 1 {
		t.Fatalf("B 应接手站 1, got %d", b.GetId())
	}
	if rr, _ := rep(t, r, b, mspb.Lane_LANE_HTTP, &mspb.Verdict{Status: "ERROR", Stage: "raw", Node: "B"}); rr.GetAction() != mspb.Action_ASSIGN {
		t.Fatalf("B 失败后应继续, got %v", rr.GetAction())
	}
	c := pullNode(t, r, mspb.Lane_LANE_HTTP, "C")
	if c.GetId() != 1 {
		t.Fatalf("C 应接手站 1, got %d", c.GetId())
	}
	rr, _ := rep(t, r, c, mspb.Lane_LANE_HTTP, &mspb.Verdict{Status: "ERROR", Stage: "raw", Node: "C"})
	if rr.GetAction() != mspb.Action_ROUND_DONE || !r.Completed() {
		t.Fatalf("3 次上限用尽应收口: action=%v completed=%v", rr.GetAction(), r.Completed())
	}
	fs := r.Verdicts()
	if len(fs) != 1 || fs[0].GetNode() != "C" {
		t.Fatalf("应继承最后一次异常 C, got %v", fs)
	}
	s := r.sites[1]
	if s.attempts != 3 || s.attemptedNodes["A"] != 1 || s.attemptedNodes["B"] != 1 || s.attemptedNodes["C"] != 1 {
		t.Fatalf("每个节点应恰好各试一次: attempts=%d nodes=%v", s.attempts, s.attemptedNodes)
	}
}

// 最大重试次数超过节点数时，所有节点试过一轮后才会复用已试节点。
func TestRetryBeyondNodeCountReusesNodes(t *testing.T) {
	r := NewRound("t", oneTask(), 0)
	r.SetHTTPRetries(2) // maxAttempts=3，节点只有 A/B 两个
	a := pullNode(t, r, mspb.Lane_LANE_HTTP, "A")
	if rr, _ := rep(t, r, a, mspb.Lane_LANE_HTTP, &mspb.Verdict{Status: "ERROR", Stage: "raw", Node: "A"}); rr.GetAction() != mspb.Action_ASSIGN {
		t.Fatalf("A 失败后应继续, got %v", rr.GetAction())
	}
	b := pullNode(t, r, mspb.Lane_LANE_HTTP, "B")
	if b.GetId() != 1 {
		t.Fatalf("B 应接手站 1, got %d", b.GetId())
	}
	if rr, _ := rep(t, r, b, mspb.Lane_LANE_HTTP, &mspb.Verdict{Status: "ERROR", Stage: "raw", Node: "B"}); rr.GetAction() != mspb.Action_ASSIGN {
		t.Fatalf("B 失败后应继续, got %v", rr.GetAction())
	}
	// 两个节点都试过且仍无未试在线节点 → 允许已试节点复用剩余预算。
	a2 := pullNode(t, r, mspb.Lane_LANE_HTTP, "A")
	if a2.GetId() != 1 {
		t.Fatalf("A 应复用最后一次重试机会, got %d", a2.GetId())
	}
	rr, _ := rep(t, r, a2, mspb.Lane_LANE_HTTP, &mspb.Verdict{Status: "ERROR", Stage: "raw", Node: "A"})
	if rr.GetAction() != mspb.Action_ROUND_DONE || !r.Completed() {
		t.Fatalf("第 3 次失败达到上限应收口: action=%v completed=%v", rr.GetAction(), r.Completed())
	}
	if p := r.Snapshot(); p.HTTPDisp != 3 {
		t.Fatalf("应派发 3 次, got %d", p.HTTPDisp)
	}
}

// 本节点已拉过的站要挪到队尾：先给本节点没拉过的站，队列里未试任务排在已试任务前面。
func TestAlreadyTriedSiteMovedToTail(t *testing.T) {
	r := NewRound("t", []*mspb.Task{{Id: 1, Url: "u1"}, {Id: 2, Url: "u2"}, {Id: 3, Url: "u3"}}, 0)
	a := pullNode(t, r, mspb.Lane_LANE_HTTP, "A") // 站1
	if a.GetId() != 1 {
		t.Fatalf("A 首拉应为站1, got %d", a.GetId())
	}
	if _, err := rep(t, r, a, mspb.Lane_LANE_HTTP, &mspb.Verdict{Status: "ERROR", Stage: "raw", Node: "A"}); err != nil {
		t.Fatal(err)
	}
	b := pullNode(t, r, mspb.Lane_LANE_HTTP, "B") // 站2
	if b.GetId() != 2 {
		t.Fatalf("B 首拉应为站2, got %d", b.GetId())
	}
	if _, err := rep(t, r, b, mspb.Lane_LANE_HTTP, &mspb.Verdict{Status: "ERROR", Stage: "raw", Node: "B"}); err != nil {
		t.Fatal(err)
	}
	// 此刻队列 [3,1,2]：A 已拉过站1，应跳过它拿站3，并把站1挪到队尾。
	a2 := pullNode(t, r, mspb.Lane_LANE_HTTP, "A")
	if a2.GetId() != 3 {
		t.Fatalf("A 应优先领没试过的站3, got %d", a2.GetId())
	}
	r.mu.Lock()
	q := append([]*mspb.Task(nil), r.queue[0]...)
	r.mu.Unlock()
	if len(q) != 2 || q[0].GetId() != 2 || q[1].GetId() != 1 {
		t.Fatalf("队列应把 A 已试过的站1挪到站2之后, got [%d,%d]", q[0].GetId(), q[1].GetId())
	}
}

// LOST 也优先换未试节点复验；中间 IGNORE 不写库，达到上限后清掉 IGNORE 标记并落终判。
func TestLostAndIgnoreRetriedAcrossBrowserNodesAndWritten(t *testing.T) {
	r := NewRound("t", oneTask(), 0)
	r.SetRenderRetries(1) // maxAttempts=2
	h := pullNode(t, r, mspb.Lane_LANE_HTTP, "A")
	if _, err := rep(t, r, h, mspb.Lane_LANE_HTTP, &mspb.Verdict{Status: "LOST", Stage: "raw", Escalate: true}); err != nil {
		t.Fatal(err)
	}
	ba := pullNode(t, r, mspb.Lane_LANE_BROWSER, "A")
	if rr, _ := rep(t, r, ba, mspb.Lane_LANE_BROWSER, &mspb.Verdict{Status: "LOST", Stage: "js", Node: "A"}); rr.GetAction() != mspb.Action_ASSIGN {
		t.Fatalf("LOST 未到上限应回队列换节点, got %v", rr.GetAction())
	}
	bb := pullNode(t, r, mspb.Lane_LANE_BROWSER, "B")
	if bb.GetId() != 1 {
		t.Fatalf("B 应接手站 1, got %d", bb.GetId())
	}
	rr, err := rep(t, r, bb, mspb.Lane_LANE_BROWSER, &mspb.Verdict{Status: "TIMEOUT", Stage: "js", NavTimeout: "nav timeout: x", Node: "B"})
	if err != nil {
		t.Fatal(err)
	}
	if rr.GetAction() != mspb.Action_ROUND_DONE || !r.Completed() {
		t.Fatalf("达到上限应继承最后一次异常收口: action=%v completed=%v", rr.GetAction(), r.Completed())
	}
	fs := r.Verdicts()
	if len(fs) != 1 || fs[0].GetStatus() != "TIMEOUT" || fs[0].GetNode() != "B" || fs[0].GetInfraErr() != "" || fs[0].GetNavTimeout() != "" {
		t.Fatalf("应清理 IGNORE 标记并继承 B 的 TIMEOUT, got %v", fs)
	}
	if ups := report.Updates(r.ToVerdicts()); len(ups) != 1 {
		t.Fatalf("清理后的终判必须进入写库集合, got %d", len(ups))
	}
}

// 所有节点都只报 IGNORE 时，达到上限后也要清理 Ignored 标记并进入写库集合。
func TestFinalIgnoreVerdictWritten(t *testing.T) {
	r := NewRound("t", oneTask(), 0)
	r.SetRenderRetries(0)
	h := pullNode(t, r, mspb.Lane_LANE_HTTP, "A")
	if _, err := rep(t, r, h, mspb.Lane_LANE_HTTP, &mspb.Verdict{Status: "LOST", Stage: "raw", Escalate: true}); err != nil {
		t.Fatal(err)
	}
	b := pullNode(t, r, mspb.Lane_LANE_BROWSER, "A")
	rr, err := rep(t, r, b, mspb.Lane_LANE_BROWSER, &mspb.Verdict{Status: "TIMEOUT", Stage: "js", NavTimeout: "nav timeout: x", Node: "A"})
	if err != nil {
		t.Fatal(err)
	}
	if rr.GetAction() != mspb.Action_ROUND_DONE || !r.Completed() {
		t.Fatalf("唯一节点 IGNORE 且无重试次数应收口: action=%v completed=%v", rr.GetAction(), r.Completed())
	}
	fs := r.Verdicts()
	if len(fs) != 1 || fs[0].GetStatus() != "TIMEOUT" || fs[0].GetInfraErr() != "" || fs[0].GetNavTimeout() != "" {
		t.Fatalf("达到上限后应清理 NavTimeout 并保留 TIMEOUT 状态, got %v", fs)
	}
	if ups := report.Updates(r.ToVerdicts()); len(ups) != 1 {
		t.Fatalf("达到上限后的 IGNORE 必须进入写库集合, got %d", len(ups))
	}
}

// 租约超时：记该节点已拉过该站并回队尾，优先换其他节点。
func TestReclaimRotatesAwayFromTimedOutNode(t *testing.T) {
	now, cur := fixedClock()
	r := NewRound("t", []*mspb.Task{{Id: 1, Url: "u1"}, {Id: 2, Url: "u2"}}, 0)
	r.SetLease(10*time.Second, 10*time.Second, now)
	r.SetNodeIdleGrace(time.Hour)
	a := pullNode(t, r, mspb.Lane_LANE_HTTP, "A")
	b := pullNode(t, r, mspb.Lane_LANE_HTTP, "B")
	*cur = cur.Add(11 * time.Second)
	if n := r.Reclaim(*cur); n != 2 {
		t.Fatalf("两站租约都应超时回收, got %d", n)
	}
	// A 不能领回自己超时的站，只能领 B 超时的站；反之亦然。
	a2 := pullNode(t, r, mspb.Lane_LANE_HTTP, "A")
	b2 := pullNode(t, r, mspb.Lane_LANE_HTTP, "B")
	if a2.GetId() == a.GetId() || b2.GetId() == b.GetId() {
		t.Fatalf("超时站不应派回原节点: A %d->%d, B %d->%d", a.GetId(), a2.GetId(), b.GetId(), b2.GetId())
	}
}

// 未试过的已知节点中途离线：已试节点按剩余重试预算接手，不因等待离线节点卡死。
func TestOfflineUntriedNodeDoesNotBlockRetry(t *testing.T) {
	now, cur := fixedClock()
	r := NewRound("t", oneTask(), 0)
	r.SetLease(30*time.Second, 30*time.Second, now)
	r.SetHTTPRetries(1) // maxAttempts=2
	r.SetNodeIdleGrace(10 * time.Second)
	a := pullNode(t, r, mspb.Lane_LANE_HTTP, "A") // 队列已空
	// B 来拉过一次但空队列挂起 → 被记入已知节点；随后断开连接（模拟中途下线）。
	ctx, cancel := context.WithCancel(tokCtx(context.Background()))
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = r.Pull(ctx, &mspb.PullRequest{Lane: mspb.Lane_LANE_HTTP, Want: 1, Node: "B"})
	}()
	deadline := time.Now().Add(time.Second)
	for {
		r.mu.Lock()
		alive := r.activePulls["B"] > 0
		r.mu.Unlock()
		if alive {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("B 的 Pull 未挂起")
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	<-done

	rr, err := rep(t, r, a, mspb.Lane_LANE_HTTP, &mspb.Verdict{Status: "ERROR", Stage: "raw", Node: "A"})
	if err != nil {
		t.Fatal(err)
	}
	if rr.GetAction() != mspb.Action_ASSIGN || r.Completed() {
		t.Fatalf("未到最大重试次数不应收口: action=%v completed=%v", rr.GetAction(), r.Completed())
	}
	// 宽限期内 B 仍算在线未试，A 立即拉应挂起；宽限到期后 A 可接手重试。
	*cur = cur.Add(15 * time.Second)
	if n := r.Reclaim(*cur); n != 0 {
		t.Fatalf("离线未试节点不应直接终结任务，只应唤醒重试, got %d", n)
	}
	a2 := pullNode(t, r, mspb.Lane_LANE_HTTP, "A")
	if a2.GetId() != 1 {
		t.Fatalf("A 应接手重试站 1, got %d", a2.GetId())
	}
	rr, err = rep(t, r, a2, mspb.Lane_LANE_HTTP, &mspb.Verdict{Status: "ERROR", Stage: "raw", Node: "A"})
	if err != nil {
		t.Fatal(err)
	}
	if rr.GetAction() != mspb.Action_ROUND_DONE || !r.Completed() {
		t.Fatalf("重试达到上限应继承异常收口: action=%v completed=%v", rr.GetAction(), r.Completed())
	}
	fs := r.Verdicts()
	if len(fs) != 1 || fs[0].GetStatus() != "ERROR" || fs[0].GetInfraErr() != "" || fs[0].GetNode() != "A" {
		t.Fatalf("应按 A 的最后一次异常终判落库, got %v", fs)
	}
}
