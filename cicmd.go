package main

// ci 子命令：把「一个网址是否仍挂有开往入口」的检查结果，输出成 travellings 仓
// CI 直接消费的 results.json 结构，用来替换 .github/workflows/issue-open.yml 里
// 那次 `pnpm run cli`（travellings-link/travellings-bot）。
//
// 为什么要有单独一个子命令而不是让 CI 解析 check --json：CI 的评论模板写死读
// axiosCheck / browserCheck / perf 三个字段，那份 JSON 原由 bot 的 app.ts 生成。
// 换实现就得守住同一份契约，否则要改 workflow 里的评论渲染——那是另一个仓。
//
// 判定本身不在这里实现：两阶段（抓取 → 存疑才升级渲染 → 归类）走
// pipeline.EvaluateURL，与 check 子命令、全量巡查共用同一份代码。

import (
	"encoding/json"
	"os"
	"time"

	"travellings-bot-go/check"
	"travellings-bot-go/pipeline"

	"github.com/spf13/cobra"
)

// 与 bot 的 results.json 逐字段对齐。axiosCheck 带 failedReason（RUN 时为 null），
// browserCheck 只有 status——照抄它的形状，别自作主张改这两个字段。
type ciAxiosCheck struct {
	Status       string  `json:"status"`
	FailedReason *string `json:"failedReason"`
}

type ciBrowserCheck struct {
	Status string `json:"status"`
}

// ciPerf 是浏览器侧性能指标，单位毫秒，相对导航开始。
//
// 除 getMs 外一律 omitempty：采不到就是采不到，缺字段比给个假 0 更诚实。
// entryMs 只在真的检索到开往入口时才有意义，所以也 omitempty。
type ciPerf struct {
	GetMS   int64 `json:"getMs"`
	FCPMS   int64 `json:"fcpMs,omitempty"`
	EntryMS int64 `json:"entryMs,omitempty"`
	LCPMS   int64 `json:"lcpMs,omitempty"`
	LoadMS  int64 `json:"loadMs,omitempty"`
	// Runs 是纳入归并的采样轮数，上面的数字是这些轮次的中位数。
	// 单次采样波动能到 3~4 倍，写成中位数才可比；轮数一并给出，好判断可信度。
	Runs int `json:"runs,omitempty"`
	// 各指标在采样轮次中的 [最小,最大]，说明中位数有多稳。
	// 只在多变观测到差异（最小!=最大）时才带，稳定站不刷屏。
	GetRange   *[2]int64 `json:"getRange,omitempty"`
	FCPRange   *[2]int64 `json:"fcpRange,omitempty"`
	EntryRange *[2]int64 `json:"entryRange,omitempty"`
	LCPRange   *[2]int64 `json:"lcpRange,omitempty"`
	LoadRange  *[2]int64 `json:"loadRange,omitempty"`
}

type ciItem struct {
	BrowserCheck ciBrowserCheck `json:"browserCheck"`
	AxiosCheck   ciAxiosCheck   `json:"axiosCheck"`
	Perf         *ciPerf        `json:"perf,omitempty"`
}

type ciOutput struct {
	Results map[string]ciItem `json:"results"`
}

// ciBrowserSkipped 是**没有启动浏览器**时 browserCheck 的取值。
//
// ci 子命令现在一律强制渲染（评论里要给出真实性能数据），正常不会出现这个值；
// 保留它是为了让 ciItemFrom 仍是纯函数——将来若有调用方只跑 raw 腿，也不会
// 把 raw 的结论冒充成浏览器结论。没跑就写 SKIP，一眼能看出这一腿是「未执行」。
const ciBrowserSkipped = "SKIP"

// ciItemFrom 把一次判定映射成 CI 的单项结构。纯函数，便于单测。
//
// bot 的口径：只有非 RUN 才给 failedReason，RUN 时该字段是 null。
// 它那两个字段本来是「axios 腿」和「浏览器腿」各跑一次的产物，这里照同一语义：
//   - axiosCheck   = HTTP 抓取腿的结论（raw），总是有值；
//   - browserCheck = 浏览器腿的结论，只有真的升级渲染过才有值，否则 SKIP。
func ciItemFrom(ev pipeline.EvalResult) ciItem {
	item := ciItem{
		AxiosCheck:   ciAxiosCheck{Status: string(ev.Raw.Verdict)},
		BrowserCheck: ciBrowserCheck{Status: string(ev.Verdict.Status)},
	}
	if ev.Stage != check.JS {
		item.BrowserCheck.Status = ciBrowserSkipped
	}
	if ev.Raw.Verdict != check.Run && ev.Raw.Evidence != "" {
		reason := ev.Raw.Evidence
		item.AxiosCheck.FailedReason = &reason
	}
	// 只要采到任意一个指标就出 perf：TIMEOUT 站常见只采到入口耗时，其余字段在
	// 评论里显示「未采集」，比整块不显示有用。一个指标都没采到（渲染腿直接失败）
	// 时不出 perf：评论里显示一串「未采集」不如不显示，缺字段比假 0 更诚实。
	if ev.Perf.HasAny() {
		item.Perf = &ciPerf{
			GetMS:   ev.Perf.GetMS,
			FCPMS:   ev.Perf.FCPMS,
			EntryMS: ev.Perf.EntryMS,
			LCPMS:   ev.Perf.LCPMS,
			LoadMS:  ev.Perf.LoadMS,
			Runs:    ev.PerfRuns,
		}
		if sp := ev.PerfSpread; sp != nil {
			item.Perf.GetRange = spreadPtr(sp.GetMS)
			item.Perf.FCPRange = spreadPtr(sp.FCPMS)
			item.Perf.EntryRange = spreadPtr(sp.EntryMS)
			item.Perf.LCPRange = spreadPtr(sp.LCPMS)
			item.Perf.LoadRange = spreadPtr(sp.LoadMS)
		}
	}
	return item
}

// spreadPtr 把极差转成可选字段：最小==最大说明各轮一致，不带出去——
// 稳定站不该因为一条无信息量的区间把评论撑长。
func spreadPtr(r [2]int64) *[2]int64 {
	if r[0] <= 0 || r[0] == r[1] {
		return nil
	}
	return &r
}

func ciCmd() *cobra.Command {
	var (
		cdpURL   string
		timeout  time.Duration
		jsSettle time.Duration
	)
	cmd := &cobra.Command{
		Use:   "ci <url> [url...]",
		Short: "按 travellings CI 的 results.json 格式输出检查结果（不写库）",
		Long: "对每个网址做一次「是否仍挂有开往入口」检查，按 travellings 仓\n" +
			"issue-open.yml 消费的 results.json 结构输出到 stdout，供 GitHub Actions 解析。\n" +
			"浏览器腿一律强制执行，并附带性能指标（GET/FCP/入口/LCP/load）。",
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			out := ciOutput{Results: make(map[string]ciItem, len(args))}
			for _, urlstr := range args {
				// 强制渲染：评论里的浏览器检查不能是 SKIP，性能指标也只有
				// 真起过浏览器才采得到。单站 CI 场景，多一腿渲染可以接受。
				out.Results[urlstr] = ciItemFrom(pipeline.EvaluateURL(
					cmd.Context(), cdpURL, urlstr, timeout, jsSettle,
					pipeline.EvalOptions{Perf: true, ForceRender: true}))
			}
			return json.NewEncoder(os.Stdout).Encode(out)
		},
	}
	cmd.Flags().StringVar(&cdpURL, "cdp-url", "ws://127.0.0.1:9222/devtools/browser", "已运行的浏览器调试端点")
	cmd.Flags().DurationVar(&timeout, "timeout", 15*time.Second, "单请求超时时间（抓取阶段）")
	cmd.Flags().DurationVar(&jsSettle, "js-settle", 8*time.Second, "等待 SPA 挂载上限（渲染阶段）")
	return cmd
}
