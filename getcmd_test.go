package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// meta refresh 空壳（无入口）默认也必须原样返回，且绝不因 Escalate 去连浏览器。
func TestRunGetDefaultNeverUpgradesBrowser(t *testing.T) {
	const shell = `<html><head><meta http-equiv="refresh" content="0; url=/zh/"></head><body></body></html>`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(shell))
	}))
	defer srv.Close()
	out := runGet(context.Background(), "ws://127.0.0.1:1/devtools/browser", srv.URL, 5*time.Second, time.Second, false)
	if out.Stage != "raw" || out.Verdict != "LOST" || out.Status != 200 || out.HTML != shell {
		t.Fatalf("unexpected raw get result: stage=%s verdict=%s status=%d htmlMatch=%v", out.Stage, out.Verdict, out.Status, out.HTML == shell)
	}
}
