package crawl

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"travellings-bot-go/check"
)

// 性能采集必须真的从浏览器拿到非零指标，否则 CI 里的「性能数据」就是一堆 0。
// 用本地服务器造一个最小页面，断言五个指标都落在合理区间。
// 起不了浏览器时跳过——与同目录其它渲染测试的约定一致。
func TestRenderedPerfMetrics(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(`<!doctype html><html><head><title>perf</title></head><body>` +
			`<h1>hello perf</h1><a href="https://travellings.link">开往</a></body></html>`))
	}))
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	defer CloseBrowser()

	pf := &Perf{}
	p, err := Rendered(ctx, "", srv.URL, time.Second, func(pp check.Page) bool {
		_, ok := check.MatchTravellings(pp)
		return ok
	}, WithPerf(pf, 30*time.Second))
	if err != nil {
		t.Skipf("无法建立浏览器，跳过: %v", err)
	}
	if p.Status < 200 || p.Status >= 300 {
		t.Fatalf("浏览器回填的状态码异常: %d", p.Status)
	}
	if pf.GetMS <= 0 {
		t.Errorf("getMs 应大于 0，实际 %d", pf.GetMS)
	}
	if pf.FCPMS <= 0 {
		t.Errorf("fcpMs 应大于 0，实际 %d", pf.FCPMS)
	}
	if pf.LCPMS <= 0 {
		t.Errorf("lcpMs 应大于 0，实际 %d", pf.LCPMS)
	}
	if pf.LoadMS <= 0 {
		t.Errorf("loadMs 应大于 0，实际 %d", pf.LoadMS)
	}
	if pf.EntryMS <= 0 {
		t.Errorf("entryMs 应大于 0（页面含开往入口），实际 %d", pf.EntryMS)
	}

	t.Logf("perf: get=%dms fcp=%dms entry=%dms lcp=%dms load=%dms",
		pf.GetMS, pf.FCPMS, pf.EntryMS, pf.LCPMS, pf.LoadMS)
}

func TestPerfHasAny(t *testing.T) {
	var nilPerf *Perf
	cases := []struct {
		name string
		pf   *Perf
		want bool
	}{
		{"nil", nilPerf, false},
		{"empty", &Perf{}, false},
		{"get only", &Perf{GetMS: 1}, true},
		{"fcp only", &Perf{FCPMS: 1}, true},
		{"entry only", &Perf{EntryMS: 1317}, true},
		{"lcp only", &Perf{LCPMS: 1}, true},
		{"load only", &Perf{LoadMS: 1}, true},
	}
	for _, c := range cases {
		if got := c.pf.HasAny(); got != c.want {
			t.Errorf("%s: HasAny() = %v, want %v", c.name, got, c.want)
		}
	}
}
