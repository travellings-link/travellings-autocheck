package db

import (
	"testing"
	"time"
)

func TestListSitesSkipsWaitAndRecentManual(t *testing.T) {
	d := newWebs(t)
	seed(t, d, 1, "RUN", "")
	seed(t, d, 2, "WAIT", "")
	seed(t, d, 3, "LOST", "")
	seed(t, d, 4, "", "")
	now := time.Now()
	if err := d.Exec("UPDATE webs SET lastManualCheck=? WHERE id=1", now.Add(-time.Hour)).Error; err != nil {
		t.Fatal(err)
	}
	if err := d.Exec("UPDATE webs SET lastManualCheck=? WHERE id=3", now.Add(-40*24*time.Hour)).Error; err != nil {
		t.Fatal(err)
	}
	ws, err := ListSites(d, now)
	if err != nil {
		t.Fatal(err)
	}
	got := map[int]bool{}
	for _, w := range ws {
		got[w.ID] = true
	}
	if got[2] {
		t.Error("WAIT 站点不应进入巡查清单")
	}
	if got[1] {
		t.Error("30 天内人工检查过的站点不应进入巡查清单")
	}
	if !got[3] || !got[4] {
		t.Errorf("LOST/空状态且不在豁免期的站点应入清单，got=%v", got)
	}
}

func TestWriteVerdictsWaitAlwaysUnchanged(t *testing.T) {
	d := newWebs(t)
	seed(t, d, 1, "WAIT", "blog")
	if err := d.Exec("UPDATE webs SET refail=2, failedReason='old', lastManualCheck='2026-01-01 00:00:00' WHERE id=1").Error; err != nil {
		t.Fatal(err)
	}
	targets, _, err := WriteVerdicts(d, []VerdictUpdate{{SiteID: 1, Status: "RUN", Reason: "fresh reason", DefaultGoEntry: true, Node: "n1"}})
	if err != nil {
		t.Fatal(err)
	}
	var st, reason, tag string
	var refail int
	var manual any
	d.Raw("SELECT status, refail, failedReason, tag, lastManualCheck FROM webs WHERE id=1").Row().Scan(&st, &refail, &reason, &tag, &manual)
	if st != "WAIT" || refail != 2 || reason != "old" || tag != "blog" {
		t.Fatalf("WAIT 行不应被自动巡查修改: status=%q refail=%d reason=%q tag=%q", st, refail, reason, tag)
	}
	if manual == nil {
		t.Fatalf("WAIT 行 lastManualCheck 不应被清空")
	}
	if len(targets) != 0 {
		t.Fatalf("WAIT 行不应触发通知: %+v", targets)
	}
}
