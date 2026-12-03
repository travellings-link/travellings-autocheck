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
	"strconv"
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
	// Perf 是浏览器侧性能指标；只有开了性能采集且真的起过浏览器才有值。
	Perf *crawl.Perf
}

// EvalOptions 是 EvaluateURL 的可选行为，零值即原有语义。
type EvalOptions struct {
	// Perf 打开浏览器侧性能采集（GET/FCP/入口/LCP/load），导航预算放宽到 PerfBudget。
	Perf bool
	// ForceRender 无条件升级渲染——即使 raw 已命中或已给出终判。
	//
	// CI 用它换掉原来的「浏览器腿 SKIP」：issue 评论里的浏览器检查必须每站都真的
	// 跑一遍，才能同时给出真实性能指标。代价是每站多一次渲染，单站 CI 场景可接受。
	ForceRender bool
}

// EvaluateURL 对单个网址做判定，不读也不写数据库。
func EvaluateURL(ctx context.Context, cdpURL, urlstr string, timeout, jsSettle time.Duration, opts ...EvalOptions) EvalResult {
	var o EvalOptions
	if len(opts) > 0 {
		o = opts[0]
	}
	rawStart := time.Now()
	rawCtx, cancelRaw := context.WithTimeout(ctx, timeout)
	p := crawl.Raw(rawCtx, urlstr, timeout)
	cancelRaw()
	res := check.Evaluate(p, check.Raw)
	out := EvalResult{Stage: check.Raw, Raw: res, RawMS: time.Since(rawStart)}
	if !res.Escalate && !o.ForceRender {
		out.Verdict = Verdict{SiteID: 0, URL: urlstr, Status: res.Verdict, Stage: check.Raw, Evidence: res.Evidence}
		return out
	}

	// 升级渲染：raw 只说明「页面原文里没找到」，SPA 的内容要浏览器挂载后才可见。
	jsStart := time.Now()
	var pf *crawl.Perf
	var ropts []crawl.RenderOption
	if o.Perf {
		pf = &crawl.Perf{}
		ropts = append(ropts, crawl.WithPerf(pf, 0))
	}
	p2, err := crawl.Rendered(ctx, cdpURL, urlstr, jsSettle,
		func(pp check.Page) bool { _, ok := check.MatchTravellings(pp); return ok }, ropts...)
	out.JSMS = time.Since(jsStart)
	out.Stage = check.JS
	if o.Perf {
		out.Perf = pf
	}
	if err != nil {
		// 强制渲染会走到 raw 本来终判的站。浏览器对**空 body 的非 2xx** 直接报
		// net::ERR_HTTP_RESPONSE_CODE_FAILURE（实测 httpbin/status/403），这不是
		// 工具链故障，而是服务端状态码在浏览器里的另一种表达。raw 已经拿到真实
		// 状态码，以它为准，别让同一次检查给出「axiosCheck=403 / browserCheck=ERROR」。
		if o.ForceRender && p.Status != 0 && (p.Status < 200 || p.Status >= 300) {
			code := strconv.Itoa(p.Status)
			out.Verdict = Verdict{URL: urlstr, Status: check.Verdict(code),
				Stage: check.JS, Evidence: "HTTP " + code}
			return out
		}
		f := check.ClassifyRenderError(err.Error())
		out.Verdict = Verdict{URL: urlstr, Status: f.Verdict, Stage: check.JS,
			Evidence: f.Evidence, NavTimeout: f.NavTimeout, InfraErr: f.InfraErr}
		return out
	}
	// 强制渲染时，浏览器若报不出文档状态码（旧内核没有 responseStatus），
	// Page.Status 会停在导航时写的 200，把 raw 已经拿到的 403/404 抹掉。
	// raw 的状态码是服务端给的事实，这里以它为准，避免同一次检查自相矛盾。
	if p2.Status >= 200 && p2.Status < 300 && p.Status != 0 && (p.Status < 200 || p.Status >= 300) {
		p2.Status = p.Status
	}
	res2 := check.Evaluate(p2, check.JS)
	out.Verdict = Verdict{URL: urlstr, Status: res2.Verdict, Stage: check.JS, Evidence: res2.Evidence}
	return out
}
