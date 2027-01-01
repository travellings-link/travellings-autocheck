package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// 普通无入口页面默认只跑 HTTP 腿返回原文，绝不因 LOST/Escalate 去连浏览器。
func TestRunGetDefaultNeverUpgradesBrowser(t *testing.T) {
	const body = `<html><body><p>普通页面，无入口，无 meta 跳转</p></body></html>`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()
	out := runGet(context.Background(), "ws://127.0.0.1:1/devtools/browser", srv.URL, 5*time.Second, time.Second, false)
	if out.Stage != "raw" || out.Verdict != "LOST" || out.Status != 200 || out.HTML != body {
		t.Fatalf("unexpected raw get result: stage=%s verdict=%s status=%d htmlMatch=%v", out.Stage, out.Verdict, out.Status, out.HTML == body)
	}
}
