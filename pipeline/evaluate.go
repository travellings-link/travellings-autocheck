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
	"strings"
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
	// RawPage / JSPage 保留两腿拿到的原始页面（含 HTML 原文），供 get 子命令
	// 原样展示巡查实际收到的内容；JSPage 仅在本轮进入渲染阶段时填充。
	RawPage check.Page
	JSPage  check.Page
	// Perf 是浏览器侧性能指标；只有开了性能采集且真的起过浏览器才有值。
	// 多轮采样时为各轮中位数，见 crawl.MedianPerf。
	Perf *crawl.Perf
	// PerfSpread 是各指标在采样轮次里的极差，用来说明 Perf 那份中位数有多稳。
	PerfSpread *crawl.PerfSpread
	// PerfRuns 是实际纳入归并的采样轮数（0 表示一轮都没采到）。
	PerfRuns int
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
	// DOM 开启时，渲染腿命中即返也会把完整 outerHTML 带回 JSPage.HTML。
	DOM bool
}

// EvaluateURL 对单个网址做判定，不读也不写数据库。
func EvaluateURL(ctx context.Context, cdpURL, urlstr string, timeout, jsSettle time.Duration, opts ...EvalOptions) EvalResult {
	var o EvalOptions
	if len(opts) > 0 {
		o = opts[0]
	}
	// 过程日志走 Info 级（默认可见）：一条网址在性能模式下要串行跑 3~5 轮、
	// 每轮最长 60s，没有阶段日志就无法区分「在重试」和「卡住了」。
	// 出口统一是 pkglog（stderr），stdout 仍只留判定结果，--json 可管道。
	pkglog.Info().Str("url", urlstr).Int64("timeout_ms", timeout.Milliseconds()).
		Msg("抓取：发起 HTTP 初审")
	rawStart := time.Now()
	rawCtx, cancelRaw := context.WithTimeout(ctx, timeout)
	p := crawl.Raw(rawCtx, urlstr, timeout)
	cancelRaw()
	res := check.Evaluate(p, check.Raw)
	wafEscalated := res.Escalate && strings.HasPrefix(res.Evidence, "WAF challenge:")
	out := EvalResult{Stage: check.Raw, Raw: res, RawMS: time.Since(rawStart), RawPage: p}
	if !res.Escalate && !o.ForceRender {
		out.Verdict = Verdict{SiteID: 0, URL: urlstr, Status: res.Verdict, Stage: check.Raw, Evidence: res.Evidence}
		pkglog.Info().Str("url", urlstr).Str("verdict", string(res.Verdict)).
			Int64("ms", out.RawMS.Milliseconds()).Msg("抓取：已终判，不再起浏览器")
		return out
	}

	// 升级渲染：raw 只说明「页面原文里没找到」，SPA 的内容要浏览器挂载后才可见。
	//
	// 性能模式下同一站点要跑多轮取中位数：单次采样只是随机点（实测 load_ms 极差
	// 能到 3.6x）。判定结论取第一轮（各轮口径一致），性能指标取全部轮次的中位数，
	// 波动过大时补测到 PerfRunsMax 轮。
	jsStart := time.Now()
	hit := func(pp check.Page) bool { _, ok := check.MatchTravellings(pp); return ok }
	var (
		p2   check.Page
		err  error
		runs []crawl.Perf
	)
	rounds := 1
	if o.Perf {
		rounds = crawl.PerfRunsMin
	}
	pkglog.Info().Str("url", urlstr).Int("rounds", rounds).Bool("perf", o.Perf).
		Msg("渲染：升级浏览器")
	for i := 0; i < rounds || (o.Perf && i < crawl.PerfRunsMax && crawl.PerfUnstable(runs)); i++ {
		var pf *crawl.Perf
		var ropts []crawl.RenderOption
		if o.Perf {
			pf = &crawl.Perf{}
			ropts = append(ropts, crawl.WithPerf(pf, 0))
			pkglog.Info().Str("url", urlstr).Int("round", i+1).
				Int64("budget_ms", crawl.PerfBudget.Milliseconds()).
				Msg("渲染：本轮开始（导航预算已放宽）")
		}
		if o.DOM {
			ropts = append(ropts, crawl.WithDOM())
		}
		rp, rerr := crawl.Rendered(ctx, cdpURL, urlstr, jsSettle, hit, ropts...)
		if i == 0 {
			// 结论以第一轮为准：多轮只为了让性能数字更稳，不是为了让判定更宽松。
			p2, err = rp, rerr
			out.JSPage = rp
		}
		if o.Perf {
			// 失败轮次也收：半程指标（可能只有 get/fcp，或只有已检索到入口的时刻）
			// 仍有价值，MedianPerf 会忽略没采到的字段。整轮一个都没采到时不入列，
			// 免得拉低样本数。
			if pf.HasAny() {
				runs = append(runs, *pf)
			}
		}
		if o.Perf {
			ev := pkglog.Info().Str("url", urlstr).Int("round", i+1)
			if pf != nil {
				ev = ev.Int64("get_ms", pf.GetMS).Int64("fcp_ms", pf.FCPMS).
					Int64("entry_ms", pf.EntryMS).Int64("lcp_ms", pf.LCPMS).
					Int64("load_ms", pf.LoadMS)
			}
			if rerr != nil {
				ev.AnErr("err", rerr).Msg("渲染：本轮失败（半程指标已收）")
			} else {
				ev.Msg("渲染：本轮完成")
			}
		}
		// 第一轮就失败（超时/CDP 故障）时不再补测：站点本身没跑起来，
		// 后面几轮大概率同样失败，白等 N×60s。性能数据取这一轮的半程值。
		if rerr != nil {
			break
		}
		// 补测判定也说出来：否则「为什么跑了 5 轮」只能靠猜。
		if o.Perf && i+1 >= rounds && i+1 < crawl.PerfRunsMax {
			if crawl.PerfUnstable(runs) {
				pkglog.Info().Str("url", urlstr).Int("rounds", len(runs)).
					Msg("渲染：各轮波动过大，补测")
			} else {
				pkglog.Info().Str("url", urlstr).Int("rounds", len(runs)).
					Msg("渲染：已稳定，停止补测")
			}
		}
	}
	out.JSMS = time.Since(jsStart)
	out.Stage = check.JS
	if o.Perf {
		if len(runs) > 0 {
			merged := crawl.MedianPerf(runs)
			spread := crawl.SpreadPerf(runs)
			out.Perf = &merged
			out.PerfSpread = &spread
		} else {
			out.Perf = &crawl.Perf{}
		}
		out.PerfRuns = len(runs)
	}
	if o.Perf {
		pkglog.Info().Str("url", urlstr).Int("runs", out.PerfRuns).
			Int64("js_ms", out.JSMS.Milliseconds()).Msg("渲染：性能采样结束")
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
	// WAF 挑战升级渲染时，raw 的 403/429 只是挑战响应；浏览器通过挑战后不能再用旧状态覆盖。
	if !wafEscalated && p2.Status >= 200 && p2.Status < 300 && p.Status != 0 && (p.Status < 200 || p.Status >= 300) {
		p2.Status = p.Status
	}
	res2 := check.Evaluate(p2, check.JS)
	out.Verdict = Verdict{URL: urlstr, Status: res2.Verdict, Stage: check.JS, Evidence: res2.Evidence}
	return out
}
