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
		"tag TEXT, failedReason TEXT, lastManualCheck DATETIME)").Error; err != nil {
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

// 判 RUN = 抓到开往入口，就该补 go；已有其他标签时追加，不覆盖。
func TestWriteVerdictsAddsGoTagOnRun(t *testing.T) {
	d := newWebs(t)
	seed(t, d, 1, "LOST", "blog,tech") // 原无 go

	if err := WriteVerdicts(d, []VerdictUpdate{{SiteID: 1, Status: "RUN", Reason: "https://www.travellings.cn/go.html"}}); err != nil {
		t.Fatalf("write: %v", err)
	}
	if got := tagOf(t, d, 1); got != "blog,tech,go" {
		t.Errorf("判 RUN 应追加 go，得到 %q", got)
	}
}

// 已有 go 不能重复追加（否则每轮巡查都会让 tag 越写越长）。
func TestWriteVerdictsDoesNotDuplicateGoTag(t *testing.T) {
	d := newWebs(t)
	seed(t, d, 1, "RUN", "go,blog")

	if err := WriteVerdicts(d, []VerdictUpdate{{SiteID: 1, Status: "RUN"}}); err != nil {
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

	if err := WriteVerdicts(d, []VerdictUpdate{{SiteID: 1, Status: "LOST", Reason: "no entry"}}); err != nil {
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

	if err := WriteVerdicts(d, []VerdictUpdate{{SiteID: 1, Status: "LOST"}}); err != nil {
		t.Fatalf("write: %v", err)
	}
	var st string
	d.Raw("SELECT status FROM webs WHERE id=1").Row().Scan(&st)
	if st != "WAIT" {
		t.Errorf("WAIT 站判 LOST 应保持 WAIT，得到 %q", st)
	}
}
