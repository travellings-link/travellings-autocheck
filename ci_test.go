package main

import (
	"encoding/json"
	"testing"

	"travellings-bot-go/check"
	"travellings-bot-go/crawl"
	"travellings-bot-go/pipeline"
)

// ci 子命令的输出是 travellings 仓 issue-open.yml 的输入契约：形状一旦变了，
// CI 那边的评论模板就会读到 undefined。这里把字段名和语义钉住。
func TestCIItemFrom(t *testing.T) {
	// raw 直接命中、没起浏览器：browserCheck 必须如实写 SKIP。
	// 拿 raw 的 RUN 顶上去会让人以为浏览器验过一遍，实际没跑。
	rawHit := pipeline.EvalResult{
		Stage:   check.Raw,
		Raw:     check.Result{Verdict: check.Run, Evidence: "https://travellings.link"},
		Verdict: pipeline.Verdict{Status: check.Run},
	}
	item := ciItemFrom(rawHit)
	if item.AxiosCheck.Status != "RUN" {
		t.Errorf("axiosCheck 应为 RUN，实际 %q", item.AxiosCheck.Status)
	}
	if item.BrowserCheck.Status != "SKIP" {
		t.Errorf("未渲染时 browserCheck 应为 SKIP，实际 %q", item.BrowserCheck.Status)
	}
	// bot 的口径：RUN 时 failedReason 必须是 null，不是空串。
	if item.AxiosCheck.FailedReason != nil {
		t.Errorf("RUN 时 failedReason 应为 null，实际 %q", *item.AxiosCheck.FailedReason)
	}

	// raw 判 LOST、渲染后命中：两腿各说各的结论——这正是拆开 Raw 的理由。
	upgraded := pipeline.EvalResult{
		Stage:   check.JS,
		Raw:     check.Result{Verdict: check.Lost, Evidence: "no entry in raw html", Escalate: true},
		Verdict: pipeline.Verdict{Status: check.Run, Evidence: "https://travellings.link"},
	}
	item = ciItemFrom(upgraded)
	if item.AxiosCheck.Status != "LOST" {
		t.Errorf("axiosCheck 应反映 raw 结论 LOST，实际 %q", item.AxiosCheck.Status)
	}
	if item.BrowserCheck.Status != "RUN" {
		t.Errorf("browserCheck 应反映渲染结论 RUN，实际 %q", item.BrowserCheck.Status)
	}
	if item.AxiosCheck.FailedReason == nil {
		t.Error("LOST 时应带 failedReason")
	}

	// 非 2xx 由 raw 终判不升级：两腿语义仍然是「一腿有结论、一腿没跑」。
	forbidden := pipeline.EvalResult{
		Stage:   check.Raw,
		Raw:     check.Result{Verdict: "403", Evidence: "HTTP 403"},
		Verdict: pipeline.Verdict{Status: "403"},
	}
	item = ciItemFrom(forbidden)
	if item.AxiosCheck.Status != "403" {
		t.Errorf("axiosCheck 应为 403，实际 %q", item.AxiosCheck.Status)
	}
	if item.BrowserCheck.Status != "SKIP" {
		t.Errorf("403 不升级渲染，browserCheck 应为 SKIP，实际 %q", item.BrowserCheck.Status)
	}
	if item.AxiosCheck.FailedReason == nil || *item.AxiosCheck.FailedReason != "HTTP 403" {
		t.Errorf("403 的 failedReason 应为 HTTP 403，实际 %v", item.AxiosCheck.FailedReason)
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

// 性能字段：只有采集到才出现（omitempty），键名与 CI 评论端约定一致。
func TestCIItemFromPerf(t *testing.T) {
	ev := pipeline.EvalResult{
		Stage:    check.JS,
		Raw:      check.Result{Verdict: check.Run, Evidence: "https://travellings.link"},
		Verdict:  pipeline.Verdict{Status: check.Run},
		Perf:     &crawl.Perf{GetMS: 120, FCPMS: 300, EntryMS: 410, LCPMS: 900, LoadMS: 1200},
		PerfRuns: 3,
	}
	item := ciItemFrom(ev)
	if item.Perf == nil {
		t.Fatal("采集到性能时 perf 不应为 nil")
	}
	if item.Perf.GetMS != 120 || item.Perf.FCPMS != 300 || item.Perf.EntryMS != 410 ||
		item.Perf.LCPMS != 900 || item.Perf.LoadMS != 1200 {
		t.Errorf("perf 字段映射错误：%+v", *item.Perf)
	}
	if item.Perf.Runs != 3 {
		t.Errorf("采样轮数应透传，实际 %d", item.Perf.Runs)
	}

	// 未采集：整个 perf 字段不出现，老结构逐字不变。
	plain := ciItemFrom(pipeline.EvalResult{
		Stage:   check.Raw,
		Raw:     check.Result{Verdict: check.Run},
		Verdict: pipeline.Verdict{Status: check.Run},
	})
	b, err := json.Marshal(ciOutput{Results: map[string]ciItem{"https://example.com/": plain}})
	if err != nil {
		t.Fatal(err)
	}
	want := `{"results":{"https://example.com/":{"browserCheck":{"status":"SKIP"},"axiosCheck":{"status":"RUN","failedReason":null}}}}`
	if string(b) != want {
		t.Fatalf("未采集性能时形状必须不变：\n got %s\nwant %s", b, want)
	}
}

// TIMEOUT 站只采到入口耗时时，perf 仍要输出那一个指标（#4162）：
// 主线程卡死导致 get/fcp/load 读不到，不等于这一轮没有性能数据。
func TestCIItemFromPerfEntryOnly(t *testing.T) {
	ev := pipeline.EvalResult{
		Stage:    check.JS,
		Raw:      check.Result{Verdict: check.Run},
		Verdict:  pipeline.Verdict{Status: check.Timeout},
		Perf:     &crawl.Perf{EntryMS: 1317},
		PerfRuns: 1,
	}
	item := ciItemFrom(ev)
	if item.Perf == nil {
		t.Fatal("只采到入口耗时时 perf 不应为 nil")
	}
	if item.Perf.EntryMS != 1317 || item.Perf.GetMS != 0 || item.Perf.LoadMS != 0 {
		t.Errorf("perf 应只带入已采到的指标：%+v", *item.Perf)
	}
	b, err := json.Marshal(item)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"browserCheck":{"status":"TIMEOUT"},"axiosCheck":{"status":"RUN","failedReason":null},"perf":{"getMs":0,"entryMs":1317,"runs":1}}`
	if string(b) != want {
		t.Fatalf("entry-only perf 形状不符：\n got %s\nwant %s", b, want)
	}

	// 一个指标都没有的空 Perf 仍然不出 perf。
	empty := ciItemFrom(pipeline.EvalResult{
		Stage:   check.JS,
		Raw:     check.Result{Verdict: check.Run},
		Verdict: pipeline.Verdict{Status: check.Timeout},
		Perf:    &crawl.Perf{},
	})
	if empty.Perf != nil {
		t.Errorf("空 Perf 不应输出 perf：%+v", *empty.Perf)
	}
}
