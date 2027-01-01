package crawl

// 浏览器侧性能采集。
//
// 归属：这块只服务「CI 自动检查」与 check --perf，两条命令共用同一份实现——
// 注入脚本、读取口径、字段名都在这里，命令层只做映射，不各自写一遍。
//
// 全部时间都相对**导航开始**（毫秒），与浏览器 DevTools 的 Performance 面板同口径。
// 不引入新依赖：数据直接来自页面自己的 Performance API。
import (
	"context"
	"encoding/json"
	"sort"
	"time"

	"github.com/chromedp/chromedp"
)

// PerfBudget 是性能采集模式下单个站点的导航总预算。
//
// 取 60s：性能极差的站点也要尽量采到 load 再下结论，否则半路中断就只能拿到
// 一堆 0。这是「每个指标最长等 1 分钟」这一取舍的落地值——FCP/LCP/load 都是
// 页面加载过程中自然发生的，统一用同一个导航窗口兜住即可。
const PerfBudget = 60 * time.Second

// Perf 是浏览器侧一次渲染的性能指标，单位毫秒，相对导航开始。
type Perf struct {
	// GetMS 是文档 GET 的响应耗时（Navigation Timing 的 responseEnd）：
	// 「浏览器发出请求 → 收到文档响应」这一段，不含后续渲染。
	GetMS int64 `json:"getMs"`
	// FCPMS 是首次内容绘制（First Contentful Paint）。
	FCPMS int64 `json:"fcpMs"`
	// EntryMS 是从导航开始到首次检索到开往入口的耗时；未命中为 0。
	EntryMS int64 `json:"entryMs"`
	// LCPMS 是最大内容绘制（Largest Contentful Paint，取 load 时的最终值）。
	LCPMS int64 `json:"lcpMs"`
	// LoadMS 是完全加载完成（load 事件，Navigation Timing 的 loadEventEnd）。
	LoadMS int64 `json:"loadMs"`

	// DocStatus 是浏览器实际拿到的文档状态码（Navigation Timing responseStatus）。
	// 仅用于回填 Page.Status，不参与对外 JSON。0 表示内核不提供该字段。
	DocStatus int `json:"-"`
}

// HasAny 报告这一轮是否采到了至少一个指标。
//
// 判断「有没有值得带出去的数据」用它，而不是只看 GetMS：页面主线程卡住时
// GET 可能读不到，但入口耗时早已记下（#4162 的 TIMEOUT 站只剩 entry_ms）。
func (p *Perf) HasAny() bool {
	return p != nil && (p.GetMS > 0 || p.FCPMS > 0 || p.EntryMS > 0 || p.LCPMS > 0 || p.LoadMS > 0)
}

// renderConfig 是 Rendered 的可选行为。零值即现有行为（不采集性能）。
type renderConfig struct {
	perf   *Perf
	budget time.Duration
	dom    bool
}

// RenderOption 给 Rendered 追加可选行为，避免为了一个开关改动既有调用点签名。
type RenderOption func(*renderConfig)

// WithDOM 让渲染阶段在命中即返时也抓一次完整 outerHTML 写回 Page.HTML。
// 默认关闭（命中即返是巡查的热路径，不为不需要 HTML 的调用方多花一次往返）；
// 供 get 子命令这类需要查看页面原文的工具开启。
func WithDOM() RenderOption {
	return func(c *renderConfig) { c.dom = true }
}

// WithPerf 打开性能采集：注入早于页面脚本的观测器，并把导航预算放宽到 budget
// （<=0 取 PerfBudget）。采集结果写入 pf——即使渲染出错，调用方也能拿到部分值。
func WithPerf(pf *Perf, budget time.Duration) RenderOption {
	return func(c *renderConfig) {
		c.perf = pf
		if budget <= 0 {
			budget = PerfBudget
		}
		c.budget = budget
	}
}

// perfInstallJS 在文档创建前注入：用一个全局对象承接 paint / LCP 观测。
//
// 为什么必须提前注入：LCP 的 PerformanceObserver 必须早于页面脚本注册，
// 事后再观察会丢掉先前发生的大图/大段文本。paint 条目虽可回查，也一并兜住。
const perfInstallJS = `(() => {
  const p = (window.__tvPerf = window.__tvPerf || {fcp: 0, lcp: 0});
  try {
    const paints = performance.getEntriesByType('paint') || [];
    for (const e of paints) if (e.name === 'first-contentful-paint') p.fcp = e.startTime;
    new PerformanceObserver(l => {
      for (const e of l.getEntries()) if (e.name === 'first-contentful-paint') p.fcp = e.startTime;
    }).observe({type: 'paint', buffered: true});
    new PerformanceObserver(l => {
      for (const e of l.getEntries()) p.lcp = e.startTime;
    }).observe({type: 'largest-contentful-paint', buffered: true});
  } catch (_) {}
})();`

// perfReadJS 读取注入脚本收集的指标 + 导航计时。
//
// responseStatus 需要较新的内核；缺失时返回 0，调用方按「未知」处理、不回填状态。
const perfReadJS = `JSON.stringify((() => {
  const p = window.__tvPerf || {};
  const n = (performance.getEntriesByType('navigation') || [])[0] || {};
  return {
    fcp: p.fcp || 0,
    lcp: p.lcp || 0,
    load: n.loadEventEnd || 0,
    responseStart: n.responseStart || 0,
    responseEnd: n.responseEnd || 0,
    status: n.responseStatus || 0
  };
})())`

// perfSnapshot 对应 perfReadJS 的返回；全部用 float64——Performance API 的
// 毫秒值带小数，直接反序列化成 int64 会解析失败。
type perfSnapshot struct {
	FCP           float64 `json:"fcp"`
	LCP           float64 `json:"lcp"`
	Load          float64 `json:"load"`
	ResponseStart float64 `json:"responseStart"`
	ResponseEnd   float64 `json:"responseEnd"`
	Status        float64 `json:"status"`
}

// readPerf 在给定上下文里读一次指标。失败只记 debug 并保留已有值——
// 采集失败不该把整条判定带崩（与 grabOuterHTML 同一条原则）。
func readPerf(ctx context.Context, pf *Perf) {
	var s perfSnapshot
	raw, err := chromedp.Run(ctx, chromedp.Evaluate[string](perfReadJS))
	if err != nil {
		log.Debug().Err(err).Msg("读取性能指标失败")
		return
	}
	if err := json.Unmarshal([]byte(raw), &s); err != nil {
		log.Debug().Str("raw", raw).Err(err).Msg("解析性能指标失败")
		return
	}
	pf.FCPMS = int64(s.FCP)
	pf.LCPMS = int64(s.LCP)
	pf.LoadMS = int64(s.Load)
	if s.ResponseEnd > 0 {
		pf.GetMS = int64(s.ResponseEnd)
	} else {
		pf.GetMS = int64(s.ResponseStart)
	}
	pf.DocStatus = int(s.Status)
	log.Debug().Int64("get", pf.GetMS).Int64("fcp", pf.FCPMS).Int64("lcp", pf.LCPMS).
		Int64("load", pf.LoadMS).Msg("性能指标")
}

// 单站点性能采样轮数：至少跑 PerfRunsMin 轮取中位数，波动过大再补到 PerfRunsMax 轮。
//
// 为什么不是 1 轮：实测同一站点连测 5 次，load_ms 的极差能到 3.6x、
// get_ms 到 4.3x（CDN 命中与否、浏览器启动抖动、对端瞬时负载都在变）。
// 单次采样只是一个随机点，中位数才是「这个站大概多快」的可比数字。
const (
	PerfRunsMin = 3
	PerfRunsMax = 5
)

// 判定「这一轮采样够不够稳」的两个条件，两个都超才算不稳。
//
//   - PerfTolerance：相对极差 (max-min)/median > 0.5，即中位数上下各 25% 以外；
//   - PerfNoiseMS：绝对极差 (max-min) > 100ms。
//
// 为什么要有绝对下限：快站的 load 可能只有 20~60ms，绝对差 40ms 也能凑出 2x
// 的相对极差，把纯噪声判成「不稳」进而每站都补测到 5 轮，白白多花几十秒。
// 只有绝对差真正可观时才值得再测。
const (
	PerfTolerance = 0.5
	PerfNoiseMS   = 100
)

// perfField 是一个参与归并的指标：怎么取、怎么写回。集中在这里，
// 新增指标只改这一处，MedianPerf / PerfUnstable 都不用动。
type perfField struct {
	get       func(Perf) int64
	set       func(*Perf, int64)
	setSpread func(*PerfSpread, [2]int64)
}

func perfFields() []perfField {
	f := func(get func(Perf) int64, set func(*Perf, int64), spread func(*PerfSpread, [2]int64)) perfField {
		return perfField{get: get, set: set, setSpread: spread}
	}
	return []perfField{
		f(func(p Perf) int64 { return p.GetMS },
			func(p *Perf, v int64) { p.GetMS = v },
			func(s *PerfSpread, v [2]int64) { s.GetMS = v }),
		f(func(p Perf) int64 { return p.FCPMS },
			func(p *Perf, v int64) { p.FCPMS = v },
			func(s *PerfSpread, v [2]int64) { s.FCPMS = v }),
		f(func(p Perf) int64 { return p.EntryMS },
			func(p *Perf, v int64) { p.EntryMS = v },
			func(s *PerfSpread, v [2]int64) { s.EntryMS = v }),
		f(func(p Perf) int64 { return p.LCPMS },
			func(p *Perf, v int64) { p.LCPMS = v },
			func(s *PerfSpread, v [2]int64) { s.LCPMS = v }),
		f(func(p Perf) int64 { return p.LoadMS },
			func(p *Perf, v int64) { p.LoadMS = v },
			func(s *PerfSpread, v [2]int64) { s.LoadMS = v }),
	}
}

// positives 取某字段在全部轮次里的有效值（>0）并升序排好。
//
// 0 表示这一轮没采到，是缺失而不是「0 毫秒」，不参与中位数与极差。
func positives(runs []Perf, get func(Perf) int64) []int64 {
	vals := make([]int64, 0, len(runs))
	for _, r := range runs {
		if v := get(r); v > 0 {
			vals = append(vals, v)
		}
	}
	sort.Slice(vals, func(i, j int) bool { return vals[i] < vals[j] })
	return vals
}

// median 取中位数；偶数个取上中位（偏保守，不挑偏快的下中位）。
func median(sorted []int64) int64 {
	if len(sorted) == 0 {
		return 0
	}
	return sorted[len(sorted)/2]
}

// MedianPerf 把多轮采样归并成一条：逐字段取中位数。
//
// 中位数天然抗离群，不做剔除——两个点时的剔除去掉哪个都能自圆其说，
// 反而把判断权交给了随意选的规则。补测才是处理不稳的手段。
func MedianPerf(runs []Perf) Perf {
	switch len(runs) {
	case 0:
		return Perf{}
	case 1:
		return runs[0]
	}
	out := Perf{}
	for _, f := range perfFields() {
		f.set(&out, median(positives(runs, f.get)))
	}
	// DocStatus 不参与归并：取任一轮的确定值即可（同一个站各轮应当一致）。
	for _, r := range runs {
		if r.DocStatus > 0 {
			out.DocStatus = r.DocStatus
			break
		}
	}
	return out
}

// PerfUnstable 判断多轮采样是否波动过大、值得补测。
//
// 任一字段 (max-min)/median > PerfTolerance 就算不稳。某字段有效值不足 2 个时
// 无从比较，跳过——否则某一轮缺这个指标就会触发无限补测。
func PerfUnstable(runs []Perf) bool {
	for _, f := range perfFields() {
		vals := positives(runs, f.get)
		if len(vals) < 2 {
			continue
		}
		mn, mx := vals[0], vals[len(vals)-1]
		delta := mx - mn
		if mid := median(vals); mid > 0 && delta > PerfNoiseMS && float64(delta)/float64(mid) > PerfTolerance {
			return true
		}
	}
	return false
}

// PerfSpread 是各指标在采样轮次中的 [最小值, 最大值]。
//
// 为什么必须给：实测同一站点 10 轮 load 从 803ms 到 2757ms，5 轮中位数相对
// 真值的 90% 带宽约 ±31%。只报中位数会让人以为那是精确毫秒数；带上极差才能
// 区分「这个站大概多快」与「这次测得多准」。没有有效值的字段保持 [0,0]。
type PerfSpread struct {
	GetMS   [2]int64 `json:"getMs"`
	FCPMS   [2]int64 `json:"fcpMs"`
	EntryMS [2]int64 `json:"entryMs"`
	LCPMS   [2]int64 `json:"lcpMs"`
	LoadMS  [2]int64 `json:"loadMs"`
}

// SpreadPerf 统计各字段在采样轮次里的极差。
func SpreadPerf(runs []Perf) PerfSpread {
	var out PerfSpread
	for _, f := range perfFields() {
		vals := positives(runs, f.get)
		if len(vals) == 0 {
			continue
		}
		f.setSpread(&out, [2]int64{vals[0], vals[len(vals)-1]})
	}
	return out
}
