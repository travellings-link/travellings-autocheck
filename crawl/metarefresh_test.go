package crawl

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"travellings-bot-go/check"
)

func TestMetaRefreshURLParse(t *testing.T) {
	base := "https://example.com/"
	cases := []struct{ name, html, want string }{
		{"标准双引号", `<meta http-equiv="refresh" content="0; url=https://blog.kfdzcoffee.cn/zh/">`, "https://blog.kfdzcoffee.cn/zh/"},
		{"属性反序单引号大小写混合且相对路径", `<META CONTENT='2;URL="/zh/' HTTP-EQUIV='REFRESH'>`, "https://example.com/zh/"},
		{"纯秒数自刷新不跟", `<meta http-equiv="refresh" content="5">`, ""},
		{"name 而非 http-equiv 不跟", `<meta name="refresh" content="0; url=/x">`, ""},
		{"非 http scheme 拒绝", `<meta http-equiv="refresh" content="0; url=javascript:alert(1)">`, ""},
		{"普通页面", `<html><body>hi</body></html>`, ""},
	}
	for _, tc := range cases {
		if got := metaRefreshURL(base, tc.html); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestRawFollowsMetaRefreshToEntry(t *testing.T) {
	var hitsA, hitsB atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/zh/" {
			hitsB.Add(1)
			_, _ = w.Write([]byte(`<html><a href="https://www.travellings.cn/go.html">开往</a></html>`))
			return
		}
		hitsA.Add(1)
		_, _ = w.Write([]byte(`<html><head><meta http-equiv="refresh" content="0; url=/zh/"></head><body></body></html>`))
	}))
	defer srv.Close()
	p := Raw(context.Background(), srv.URL, 5*time.Second)
	if p.Status != 200 || hitsA.Load() != 1 || hitsB.Load() != 1 {
		t.Fatalf("expected 1 hit each, got A=%d B=%d status=%d err=%s", hitsA.Load(), hitsB.Load(), p.Status, p.FetchErr)
	}
	if ev, ok := check.MatchTravellings(p); !ok {
		t.Fatalf("expected entry found after meta refresh, links=%v html=%q", p.Links, p.HTML)
	} else {
		_ = ev
	}
}

func TestRawMetaRefreshLoopAndNon2xxSafe(t *testing.T) {
	var selfHits, loopHits, code404Hits, targetHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/self":
			selfHits.Add(1)
			_, _ = w.Write([]byte(`<meta http-equiv="refresh" content="0; url=/self">`))
		case "/a", "/b":
			loopHits.Add(1)
			next := "/a"
			if r.URL.Path == "/a" {
				next = "/b"
			}
			_, _ = w.Write([]byte(`<meta content="0; url=` + next + `" http-equiv="refresh">`))
		case "/404":
			code404Hits.Add(1)
			w.WriteHeader(404)
			_, _ = w.Write([]byte(`<meta http-equiv="refresh" content="0; url=/target">`))
		default:
			targetHits.Add(1)
		}
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	Raw(ctx, srv.URL+"/self", 5*time.Second)
	if selfHits.Load() != 1 {
		t.Fatalf("self redirect should stop after 1 hit, got %d", selfHits.Load())
	}
	Raw(ctx, srv.URL+"/a", 5*time.Second)
	if loopHits.Load() < 2 || loopHits.Load() > 4 {
		t.Fatalf("mutual loop should stop within maxMetaHops(3)+1 requests, got %d", loopHits.Load())
	}
	p := Raw(ctx, srv.URL+"/404", 5*time.Second)
	if p.Status != 404 || code404Hits.Load() != 1 || targetHits.Load() != 0 {
		t.Fatalf("non-2xx must not follow meta refresh: status=%d hits404=%d targetHits=%d", p.Status, code404Hits.Load(), targetHits.Load())
	}
}
