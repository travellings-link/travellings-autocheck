package pipeline

// 单个网址的两阶段判定（抓取 → 存疑才升级渲染）。
//
// 这段流程原先被抄在 check 子命令和 ci 子命令里各一份，加上管线与 worker 的
// 分腿版本共四处；口径稍有出入，同一个站换个命令就可能给出不同结论。
// 收敛到这里，所有「给我一个网址、告诉我有没入口」的调用方共用一份实现。
//
// 注意它与 Run 的关系：Run 是批量流水线，为了吞吐把抓取/判定/渲染拆成三段
// 并发；这里是单网址的顺序版本，两者共用 check.Evaluate 与 crawl 的原语，
// 判定口径（含渲染失败归类）完全一致。

import (
	"context"
	"time"

	"travellings-bot-go/check"
	"travellings-bot-go/crawl"
)

// EvalResult 是一次两阶段判定的完整产物。
type EvalResult struct {
	// Verdict 是最终结论（进入渲染时取 js 结论，否则取 raw 结论）。
	Verdict Verdict
	// Raw 保留 raw 腿的独立结论。CI 那套 results.json 要把两腿分开展示
	// （axiosCheck 对应 raw、browserCheck 对应最终），少了它就只能把最终
	// 结论抄两遍——js 腿报错时 axiosCheck 也会跟着显示 js 的错误，与事实不符。
	Raw   check.Result
	Stage check.Stage
	// RawMS / JSMS 两阶段各自耗时；未进入渲染阶段时 JSMS 为 0。
	RawMS time.Duration
	JSMS  time.Duration
}

// EvaluateURL 对单个网址做判定，不读也不写数据库。
func EvaluateURL(ctx context.Context, cdpURL, urlstr string, timeout, jsSettle time.Duration) EvalResult {
	rawStart := time.Now()
	rawCtx, cancelRaw := context.WithTimeout(ctx, timeout)
	p := crawl.Raw(rawCtx, urlstr, timeout)
	cancelRaw()
	res := check.Evaluate(p, check.Raw)
	out := EvalResult{Stage: check.Raw, Raw: res, RawMS: time.Since(rawStart)}
	if !res.Escalate {
		out.Verdict = Verdict{SiteID: 0, URL: urlstr, Status: res.Verdict, Stage: check.Raw, Evidence: res.Evidence}
		return out
	}

	// 升级渲染：raw 只说明「页面原文里没找到」，SPA 的内容要浏览器挂载后才可见。
	jsStart := time.Now()
	p2, err := crawl.Rendered(ctx, cdpURL, urlstr, jsSettle,
		func(pp check.Page) bool { _, ok := check.MatchTravellings(pp); return ok })
	out.JSMS = time.Since(jsStart)
	out.Stage = check.JS
	if err != nil {
		f := check.ClassifyRenderError(err.Error())
		out.Verdict = Verdict{URL: urlstr, Status: f.Verdict, Stage: check.JS,
			Evidence: f.Evidence, NavTimeout: f.NavTimeout, InfraErr: f.InfraErr}
		return out
	}
	res2 := check.Evaluate(p2, check.JS)
	out.Verdict = Verdict{URL: urlstr, Status: res2.Verdict, Stage: check.JS, Evidence: res2.Evidence}
	return out
}
