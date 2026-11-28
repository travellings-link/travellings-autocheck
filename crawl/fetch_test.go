package crawl

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// 非 2xx 必须原样记下状态码，不能被当成传输错误。
//
// 这条曾经是 bug：requests 库在没显式 validator 时会套 DefaultValidator
// = CheckStatus(200,201,202,203,204)，而 Handle() 设的是 handler 不是
// validator。于是 403/404/429 以 ErrValidator 失败，被记成 FetchErr、
// Status 停在 0，最终判 ERROR——线上 API 展示与 WAIT 过滤依赖真实状态码，
// 这个错会让 403 挑战页看起来像网络故障。
func TestRawKeepsNon2xxStatus(t *testing.T) {
	for _, code := range []int{403, 404, 429, 500, 526} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(code)
			_, _ = w.Write([]byte("<html><body>blocked</body></html>"))
		}))
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		p := Raw(ctx, srv.URL, 5*time.Second)
		cancel()
		srv.Close()
		if p.Status != code {
			t.Errorf("HTTP %d 应原样记下状态码，实际 Status=%d FetchErr=%q", code, p.Status, p.FetchErr)
		}
		if p.FetchErr != "" {
			t.Errorf("HTTP %d 不应记 FetchErr，实际 %q", code, p.FetchErr)
		}
	}
}

// 200 要能提出链接（回归保护：别为了改上面的问题把正文弄丢）。
func TestRawKeepsBodyAndLinks(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`<a href="https://travellings.link">t</a>`))
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	p := Raw(ctx, srv.URL, 5*time.Second)
	if p.Status != 200 {
		t.Fatalf("status = %d, want 200 (err=%q)", p.Status, p.FetchErr)
	}
	if len(p.Links) != 1 {
		t.Fatalf("links = %v, want 1 条", p.Links)
	}
}
