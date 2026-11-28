package main

import (
	"encoding/json"
	"testing"

	"travellings-bot-go/check"
	"travellings-bot-go/pipeline"
)

// ci 子命令的输出是 travellings 仓 issue-open.yml 的输入契约：形状一旦变了，
// CI 那边的评论模板就会读到 undefined。这里把字段名和语义钉住。
func TestCIItemFrom(t *testing.T) {
	run := pipeline.EvalResult{
		Raw:     check.Result{Verdict: check.Run, Evidence: "https://travellings.link"},
		Verdict: pipeline.Verdict{Status: check.Run},
	}
	item := ciItemFrom(run)
	if item.AxiosCheck.Status != "RUN" || item.BrowserCheck.Status != "RUN" {
		t.Fatalf("RUN 站点两腿都应为 RUN，实际 %+v", item)
	}
	// bot 的口径：RUN 时 failedReason 必须是 null，不是空串。
	if item.AxiosCheck.FailedReason != nil {
		t.Errorf("RUN 时 failedReason 应为 null，实际 %q", *item.AxiosCheck.FailedReason)
	}

	// raw 判 LOST、渲染后命中：两腿各说各的结论——这正是拆开 Raw 的理由。
	upgraded := pipeline.EvalResult{
		Raw:     check.Result{Verdict: check.Lost, Evidence: "no entry in raw html", Escalate: true},
		Verdict: pipeline.Verdict{Status: check.Run, Evidence: "https://travellings.link"},
	}
	item = ciItemFrom(upgraded)
	if item.AxiosCheck.Status != "LOST" {
		t.Errorf("axiosCheck 应反映 raw 结论 LOST，实际 %q", item.AxiosCheck.Status)
	}
	if item.BrowserCheck.Status != "RUN" {
		t.Errorf("browserCheck 应反映最终结论 RUN，实际 %q", item.BrowserCheck.Status)
	}
	if item.AxiosCheck.FailedReason == nil {
		t.Error("LOST 时应带 failedReason")
	}
}

// 序列化后的键名必须与 bot 的 results.json 逐字一致。
func TestCIOutputShape(t *testing.T) {
	out := ciOutput{Results: map[string]ciItem{
		"https://example.com/": {
			BrowserCheck: ciBrowserCheck{Status: "RUN"},
			AxiosCheck:   ciAxiosCheck{Status: "RUN"},
		},
	}}
	b, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"results":{"https://example.com/":{"browserCheck":{"status":"RUN"},"axiosCheck":{"status":"RUN","failedReason":null}}}}`
	if string(b) != want {
		t.Fatalf("JSON 形状变了：\n got %s\nwant %s", b, want)
	}
}
