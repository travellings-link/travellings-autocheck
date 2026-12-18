package master

import (
	"testing"
	"time"

	mspb "travellings-bot-go/proto/mspb"
)

var base = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

// 流式通知接点：每产生一个终判就回调一次，且只回调终判、不回调中间态。
func TestOnVerdictFiresPerTerminalVerdict(t *testing.T) {
	tasks := []*mspb.Task{{Id: 1, Url: "u1"}, {Id: 2, Url: "u2"}}
	r := NewRound("t", tasks, 0)
	var got []int32
	r.SetOnVerdict(func(v *mspb.Verdict) { got = append(got, v.GetSiteId()) })

	// 1 号站：HTTP 腿判 RUN → 直接终结，应立刻回调。
	t1 := pull1(t, r, mspb.Lane_LANE_HTTP)
	if _, err := rep(t, r, t1, mspb.Lane_LANE_HTTP, &mspb.Verdict{Status: "RUN"}); err != nil {
		t.Fatalf("report 1: %v", err)
	}
	if len(got) != 1 || got[0] != 1 {
		t.Fatalf("首个终判应回调站 1，得到 %v", got)
	}

	// 2 号站：HTTP 判 ERROR → 回队列重试（中间态，不该回调）；重试耗尽才终结。
	t2 := pull1(t, r, mspb.Lane_LANE_HTTP)
	if _, err := rep(t, r, t2, mspb.Lane_LANE_HTTP, &mspb.Verdict{Status: "ERROR"}); err != nil {
		t.Fatalf("report 2: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("重试是中间态，不该触发回调，得到 %v", got)
	}

	// 重试耗尽：再领再回 ERROR，此时终结并回调。
	t2b := pull1(t, r, mspb.Lane_LANE_HTTP)
	if _, err := rep(t, r, t2b, mspb.Lane_LANE_HTTP, &mspb.Verdict{Status: "ERROR"}); err != nil {
		t.Fatalf("report 2b: %v", err)
	}
	if len(got) != 2 || got[1] != 2 {
		t.Fatalf("预算耗尽终结应回调站 2，得到 %v", got)
	}
}

// 租约回收超预算终结的那条同样要进流：它是「结果不可信」的典型来源，
// 漏掉它就等于把最该排查的一类（worker 反复死）藏起来。
func TestOnVerdictFiresForReclaimTermination(t *testing.T) {
	r := NewRound("t", []*mspb.Task{{Id: 7, Url: "u7", Name: "n7"}}, 0)
	r.SetHTTPRetries(0)
	r.SetLease(time.Second, 0, func() time.Time { return base.Add(10 * time.Second) })
	var got []*mspb.Verdict
	r.SetOnVerdict(func(v *mspb.Verdict) { got = append(got, v) })

	if _, err := r.Pull(tok("t"), &mspb.PullRequest{Lane: mspb.Lane_LANE_HTTP, Want: 1}); err != nil {
		t.Fatalf("pull: %v", err)
	}
	// 领走后不回传，等到期回收：recycles=1 > budget=0 → 直接按 InfraErr 终结。
	if n := r.Reclaim(base.Add(20 * time.Second)); n != 1 {
		t.Fatalf("应回收 1 个站，得到 %d", n)
	}
	if len(got) != 1 {
		t.Fatalf("回收终结必须回调一次，得到 %d 次", len(got))
	}
	if got[0].GetSiteId() != 7 || got[0].GetStatus() != "ERROR" || got[0].GetInfraErr() != "" {
		t.Fatalf("回调内容应是站 7 清理后待落库的 ERROR 终判，得到 %v", got[0])
	}
}
