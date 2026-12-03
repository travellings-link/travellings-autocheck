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

// renderConfig 是 Rendered 的可选行为。零值即现有行为（不采集性能）。
type renderConfig struct {
	perf   *Perf
	budget time.Duration
}

// RenderOption 给 Rendered 追加可选行为，避免为了一个开关改动既有调用点签名。
type RenderOption func(*renderConfig)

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
