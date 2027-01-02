package db

import (
	"path/filepath"
	"testing"

	"gorm.io/gorm"
)

// newWebs 建一个与线上列名一致的临时库（同 run_test.go / finalize_test.go 约定）。
func newWebs(t *testing.T) *gorm.DB {
	t.Helper()
	d, err := Open("sqlite", filepath.Join(t.TempDir(), "webs.db"), "")
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if err := d.Exec("CREATE TABLE webs (id INTEGER PRIMARY KEY, status TEXT, name TEXT, link TEXT, " +
		"email TEXT, issue INTEGER, tag TEXT, failedReason TEXT, lastManualCheck DATETIME, refail INT NOT NULL DEFAULT 0)").Error; err != nil {
		t.Fatalf("create: %v", err)
	}
	t.Cleanup(func() {
		if sql, e := d.DB(); e == nil {
			_ = sql.Close()
		}
	})
	return d
}

func seed(t *testing.T, d *gorm.DB, id int, status, tag string) {
	t.Helper()
	var tagArg interface{}
	if tag != "" {
		tagArg = tag
	}
	if err := d.Exec("INSERT INTO webs (id, status, name, link, tag) VALUES (?, ?, ?, ?, ?)",
		id, status, "n", "l", tagArg).Error; err != nil {
		t.Fatalf("seed %d: %v", id, err)
	}
}

func tagOf(t *testing.T, d *gorm.DB, id int) string {
	t.Helper()
	var tag *string
	d.Raw("SELECT tag FROM webs WHERE id=?", id).Row().Scan(&tag)
	if tag == nil {
		return ""
	}
	return *tag
}

func TestAppendTag(t *testing.T) {
	cases := []struct {
		in      *string
		want    string
		changed bool
	}{
		{nil, "go", true},
		{ptr(""), "go", true},
		{ptr("go"), "go", false},
		{ptr("blog"), "blog,go", true},
		{ptr("go,blog"), "go,blog", false},
		{ptr("blog,tech"), "blog,tech,go", true},
		// 前后空格也要认得出「已存在」，否则会写出 "go, go"
		{ptr("blog, go"), "blog, go", false},
	}
	for _, c := range cases {
		got, changed := AppendTag(c.in, "go")
		if got != c.want || changed != c.changed {
			t.Errorf("AppendTag(%v) = (%q, %v), 期望 (%q, %v)", c.in, got, changed, c.want, c.changed)
		}
	}
}

func ptr(s string) *string { return &s }

// 命中默认跳转页 go.html 才补 go；已有其他标签时追加，不覆盖。
func TestWriteVerdictsAddsGoTagOnDefaultEntry(t *testing.T) {
	d := newWebs(t)
	seed(t, d, 1, "LOST", "blog,tech") // 原无 go

	ups := []VerdictUpdate{{
		SiteID: 1, Status: "RUN", Reason: "https://www.travellings.cn/go.html",
		DefaultGoEntry: true,
	}}
	if _, _, err := WriteVerdicts(d, ups); err != nil {
		t.Fatalf("write: %v", err)
	}
	if got := tagOf(t, d, 1); got != "blog,tech,go" {
		t.Errorf("命中 go.html 应追加 go，得到 %q", got)
	}
}

// 判 RUN 但用的是 train / go-by-clouds 等自定义入口：入口合法，但不是默认跳转页，
// 不能打 go 标签——否则随机巡查的 tag=go 会把这些站也算进去。
func TestWriteVerdictsSkipsGoTagForCustomEntry(t *testing.T) {
	d := newWebs(t)
	seed(t, d, 1, "LOST", "blog,tech")

	ups := []VerdictUpdate{{
		SiteID: 1, Status: "RUN", Reason: "https://www.travellings.cn/train.html",
		DefaultGoEntry: false,
	}}
	if _, _, err := WriteVerdicts(d, ups); err != nil {
		t.Fatalf("write: %v", err)
	}
	if got := tagOf(t, d, 1); got != "blog,tech" {
		t.Errorf("非默认跳转页不该补 go，得到 %q", got)
	}
}

// 已有 go 不能重复追加（否则每轮巡查都会让 tag 越写越长）。
func TestWriteVerdictsDoesNotDuplicateGoTag(t *testing.T) {
	d := newWebs(t)
	seed(t, d, 1, "RUN", "go,blog")

	ups := []VerdictUpdate{{SiteID: 1, Status: "RUN", DefaultGoEntry: true}}
	if _, _, err := WriteVerdicts(d, ups); err != nil {
		t.Fatalf("write: %v", err)
	}
	if got := tagOf(t, d, 1); got != "go,blog" {
		t.Errorf("已含 go 时不得重复追加，得到 %q", got)
	}
}

// 非 RUN 判定不碰 tag：LOST/ERROR/TIMEOUT 推不出「挂了默认跳转页」这个事实。
func TestWriteVerdictsLeavesTagOnNonRun(t *testing.T) {
	d := newWebs(t)
	seed(t, d, 1, "RUN", "blog")

	if _, _, err := WriteVerdicts(d, []VerdictUpdate{{SiteID: 1, Status: "LOST", Reason: "no entry"}}); err != nil {
		t.Fatalf("write: %v", err)
	}
	if got := tagOf(t, d, 1); got != "blog" {
		t.Errorf("非 RUN 判定不该改 tag，得到 %q", got)
	}
}

// 原有契约不能破：WAIT 站判非 RUN 时 status 保持 WAIT。
func TestWriteVerdictsKeepsWaitInvariant(t *testing.T) {
	d := newWebs(t)
	seed(t, d, 1, "WAIT", "blog")

	if _, _, err := WriteVerdicts(d, []VerdictUpdate{{SiteID: 1, Status: "LOST"}}); err != nil {
		t.Fatalf("write: %v", err)
	}
	var st string
	d.Raw("SELECT status FROM webs WHERE id=1").Row().Scan(&st)
	if st != "WAIT" {
		t.Errorf("WAIT 站判 LOST 应保持 WAIT，得到 %q", st)
	}
}

func refailOf(t *testing.T, d *gorm.DB, id int) int {
	t.Helper()
	var n int
	if err := d.Raw("SELECT refail FROM webs WHERE id=?", id).Row().Scan(&n); err != nil {
		t.Fatalf("读 refail: %v", err)
	}
	return n
}

// refail 口径：RUN 归零；非 RUN 一律 +1（与理由是否变化无关）；
// 原本 WAIT 或判 IGNORE 时保持原值。
func TestWriteVerdictsMaintainsRefail(t *testing.T) {
	d := newWebs(t)
	seed(t, d, 1, "LOST", "blog")  // 失败计数从 0 开始
	seed(t, d, 2, "WAIT", "blog")  // 人工挂起，不该被记失败
	seed(t, d, 3, "ERROR", "blog") // 已有计数

	if err := d.Exec("UPDATE webs SET refail=? WHERE id=1", 0).Error; err != nil {
		t.Fatalf("seed refail: %v", err)
	}
	if err := d.Exec("UPDATE webs SET refail=? WHERE id=2", 0).Error; err != nil {
		t.Fatalf("seed refail: %v", err)
	}
	if err := d.Exec("UPDATE webs SET refail=? WHERE id=3", 4).Error; err != nil {
		t.Fatalf("seed refail: %v", err)
	}

	write := func(u ...VerdictUpdate) {
		t.Helper()
		if _, _, err := WriteVerdicts(d, u); err != nil {
			t.Fatalf("write: %v", err)
		}
	}

	// 非 RUN 且非 WAIT → +1，理由变化与否不影响
	write(VerdictUpdate{SiteID: 1, Status: "LOST", Reason: "no entry"})
	if got := refailOf(t, d, 1); got != 1 {
		t.Errorf("首次失败 refail 应为 1，得到 %d", got)
	}
	write(VerdictUpdate{SiteID: 1, Status: "TIMEOUT", Reason: "另一条理由"})
	if got := refailOf(t, d, 1); got != 2 {
		t.Errorf("理由变化仍应 +1，得到 %d", got)
	}

	// 原本 WAIT → 忽略
	write(VerdictUpdate{SiteID: 2, Status: "LOST", Reason: "no entry"})
	if got := refailOf(t, d, 2); got != 0 {
		t.Errorf("原本 WAIT 应保持 refail=0，得到 %d", got)
	}

	// IGNORE → 忽略
	write(VerdictUpdate{SiteID: 3, Status: "IGNORE"})
	if got := refailOf(t, d, 3); got != 4 {
		t.Errorf("IGNORE 应保持 refail=4，得到 %d", got)
	}

	// RUN → 归零
	write(VerdictUpdate{SiteID: 1, Status: "RUN"})
	if got := refailOf(t, d, 1); got != 0 {
		t.Errorf("RUN 应归零，得到 %d", got)
	}
}

// 写库返回的通知目标：只包含本轮 refail 实际递增到 3 的正倍数、且至少选了一个联系渠道的站点；
// issue/email 分别对应站长选择；两者都为空、RUN 归零、原 WAIT 保持原值、未到倍数的都不通知。
func TestWriteVerdictsReturnsNotifyTargetsAtRefailMultiples(t *testing.T) {
	d := newWebs(t)
	for _, c := range []struct {
		id, refail int
		status     string
		email      interface{}
		issue      interface{}
	}{
		{1, 2, "LOST", "a@example.com", nil},
		{2, 5, "ERROR", "b@example.com", nil},
		{3, 8, "TIMEOUT", nil, 777},
		{4, 4, "LOST", "d@example.com", 888},
		{5, 3, "WAIT", "e@example.com", nil},
		{6, 2, "LOST", nil, 999},
		{7, 2, "LOST", "g@example.com", 1234},
		{8, 2, "LOST", nil, nil},
	} {
		seed(t, d, c.id, c.status, "")
		if err := d.Exec("UPDATE webs SET refail=?, email=?, issue=?, name=?, link=? WHERE id=?",
			c.refail, c.email, c.issue, "站点"+string(rune('A'+c.id-1)), "https://example.com/"+string(rune('a'+c.id-1)), c.id).Error; err != nil {
			t.Fatalf("seed more %d: %v", c.id, err)
		}
	}
	targets, _, err := WriteVerdicts(d, []VerdictUpdate{
		{SiteID: 1, Status: "LOST", Reason: "no entry after render", Node: "香港初七云"},
		{SiteID: 2, Status: "ERROR", Reason: "x509: certificate expired", Node: "温州电信家宽"},
		{SiteID: 3, Status: "TIMEOUT", Reason: "timeout", Node: "南京电信家宽"},
		{SiteID: 4, Status: "LOST", Reason: "no entry", Node: "香港初七云"},
		{SiteID: 5, Status: "LOST", Reason: "no entry", Node: "香港初七云"},
		{SiteID: 6, Status: "RUN", Reason: "https://www.travellings.cn/go.html", Node: "香港初七云"},
		{SiteID: 7, Status: "LOST", Reason: "no entry after render", Node: "香港初七云"},
		{SiteID: 8, Status: "LOST", Reason: "no entry", Node: "香港初七云"},
	})
	if err != nil {
		t.Fatalf("write: %v", err)
	}
	if len(targets) != 4 {
		t.Fatalf("应返回 4 个通知目标（id1/2 仅邮箱、id3 仅 Issue、id7 双通道），得到 %d: %+v", len(targets), targets)
	}
	if targets[0].SiteID != 1 || targets[0].Refail != 3 || targets[0].Email != "a@example.com" ||
		targets[0].Name != "站点A" || targets[0].Link != "https://example.com/a" ||
		targets[0].Status != "LOST" || targets[0].Reason != "no entry after render" ||
		targets[0].Node != "香港初七云" || targets[0].Issue != 0 {
		t.Errorf("id1 通知目标字段不对: %+v", targets[0])
	}
	if targets[1].SiteID != 2 || targets[1].Refail != 6 || targets[1].Email != "b@example.com" ||
		targets[1].Node != "温州电信家宽" || targets[1].Status != "ERROR" {
		t.Errorf("id2 通知目标字段不对: %+v", targets[1])
	}
	if targets[2].SiteID != 3 || targets[2].Refail != 9 || targets[2].Email != "" || targets[2].Issue != 777 {
		t.Errorf("id3 应仅返回 Issue 渠道目标: %+v", targets[2])
	}
	if targets[3].SiteID != 7 || targets[3].Refail != 3 || targets[3].Email != "g@example.com" || targets[3].Issue != 1234 {
		t.Errorf("id7 应返回双通道目标: %+v", targets[3])
	}
	// 同站再失败一次：refail 3→4 不在倍数上，不再重复通知。
	again, _, err := WriteVerdicts(d, []VerdictUpdate{{SiteID: 1, Status: "LOST", Reason: "no entry", Node: "香港初七云"}})
	if err != nil {
		t.Fatalf("write again: %v", err)
	}
	if len(again) != 0 {
		t.Errorf("refail 3→4 不应再次触发通知，得到 %+v", again)
	}
}

// 只有从连续失败（refail>=3、非 WAIT，即已触发过异常提醒）恢复到 RUN 且登记了邮件或 Issue 渠道的站点才进入收尾列表。
func TestWriteVerdictsReturnsRecoveredTargets(t *testing.T) {
	d := newWebs(t)
	for _, c := range []struct {
		id, refail int
		status     string
		email      interface{}
		issue      interface{}
	}{
		{1, 3, "TIMEOUT", "owner@example.com", 111},      // 双渠道
		{2, 0, "RUN", "email-only@example.com", 222},     // 持续 RUN，不恢复
		{3, 3, "WAIT", "wait@example.com", 333},          // WAIT 不参与
		{4, 3, "TIMEOUT", nil, nil},                      // 无通知渠道
		{5, 6, "LOST", nil, 555},                         // Issue-only
		{6, 3, "TIMEOUT", "email-only@example.com", nil}, // email-only
		{7, 1, "TIMEOUT", "brief1@example.com", nil},    // 仅失败 1 次未达告警门槛，恢复不发通知
		{8, 2, "TIMEOUT", nil, 888},                    // 仅失败 2 次未达告警门槛，恢复不发通知
	} {
		seed(t, d, c.id, c.status, "")
		if err := d.Exec("UPDATE webs SET refail=?, email=?, issue=?, name=?, link=? WHERE id=?", c.refail, c.email, c.issue, "n", "https://example.com", c.id).Error; err != nil {
			t.Fatal(err)
		}
	}
	targets, recovered, err := WriteVerdicts(d, []VerdictUpdate{
		{SiteID: 1, Status: "RUN"},
		{SiteID: 2, Status: "RUN"},
		{SiteID: 3, Status: "RUN"},
		{SiteID: 4, Status: "RUN"},
		{SiteID: 5, Status: "RUN"},
		{SiteID: 6, Status: "RUN"},
		{SiteID: 7, Status: "RUN"},
		{SiteID: 8, Status: "RUN"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(targets) != 0 {
		t.Errorf("本轮无到倍数失败，不应有提醒目标: %+v", targets)
	}
	if len(recovered) != 3 || recovered[0].SiteID != 1 || recovered[0].Issue != 111 || recovered[1].SiteID != 5 || recovered[1].Email != "" || recovered[2].SiteID != 6 || recovered[2].Issue != 0 || recovered[2].Email != "email-only@example.com" {
		t.Fatalf("应收集双渠道、Issue-only、email-only 三种恢复目标，不收集持续RUN/WAIT/无渠道：%+v", recovered)
	}
	for _, id := range []int{1, 7, 8} {
		if got := refailOf(t, d, id); got != 0 {
			t.Errorf("站点 %d 恢复后 refail 应归零，得到 %d", id, got)
		}
	}
}
