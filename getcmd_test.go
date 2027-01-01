package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestRunGetRawReturnsExactHTML(t *testing.T) {
	const body = `<html><body><a href="https://www.travellings.cn/go.html">开往</a></body></html>`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()
	out := runGet(context.Background(), "ws://127.0.0.1:1/devtools/browser", srv.URL, 5*time.Second, time.Second, false)
	if out.Stage != "raw" || out.Verdict != "RUN" || out.Status != 200 || out.HTML != body || out.JS != nil {
		t.Fatalf("unexpected get result: stage=%s verdict=%s status=%d htmlMatch=%v jsNil=%v", out.Stage, out.Verdict, out.Status, out.HTML == body, out.JS == nil)
	}
	if !strings.Contains(out.Raw.HTML, "go.html") {
		t.Fatalf("raw html not preserved: %q", out.Raw.HTML)
	}
}
