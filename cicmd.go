package main

// ci 子命令：把「一个网址是否仍挂有开往入口」的检查结果，输出成 travellings 仓
// CI 直接消费的 results.json 结构，用来替换 .github/workflows/issue-open.yml 里
// 那次 `pnpm run cli`（travellings-link/travellings-bot）。
//
// 为什么要有单独一个子命令而不是让 CI 解析 check --json：CI 的评论模板写死读
// axiosCheck / browserCheck 两个字段，那份 JSON 由 bot 的 app.ts 生成。换实现
// 就得守住同一份契约，否则要改 workflow 里的评论渲染——那是另一个仓。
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
// browserCheck 只有 status——照抄它的形状，别自作主张加字段。
type ciAxiosCheck struct {
	Status       string  `json:"status"`
	FailedReason *string `json:"failedReason"`
}

type ciBrowserCheck struct {
	Status string `json:"status"`
}

type ciItem struct {
	BrowserCheck ciBrowserCheck `json:"browserCheck"`
	AxiosCheck   ciAxiosCheck   `json:"axiosCheck"`
}

type ciOutput struct {
	Results map[string]ciItem `json:"results"`
}

// ciBrowserSkipped 是没有启动浏览器时 browserCheck 的取值。
//
// 为什么不拿 raw 的结论顶上：那会让评论里出现"浏览器模拟检查：403"，
// 读者会以为浏览器真的验过一遍。实际根本没起浏览器——非 2xx 由 raw 终判
// 不升级（同一台服务器同一份证书，换客户端结论不会变，白烧一腿而已）。
// 没跑就写 SKIP，让人一眼看出这一腿的结论是"未执行"而不是"已通过/已失败"。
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
	return item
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
			"issue-open.yml 消费的 results.json 结构输出到 stdout，供 GitHub Actions 解析。",
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			out := ciOutput{Results: make(map[string]ciItem, len(args))}
			for _, urlstr := range args {
				out.Results[urlstr] = ciItemFrom(
					pipeline.EvaluateURL(cmd.Context(), cdpURL, urlstr, timeout, jsSettle))
			}
			return json.NewEncoder(os.Stdout).Encode(out)
		},
	}
	cmd.Flags().StringVar(&cdpURL, "cdp-url", "ws://127.0.0.1:9222/devtools/browser", "已运行的浏览器调试端点")
	cmd.Flags().DurationVar(&timeout, "timeout", 15*time.Second, "单请求超时时间（抓取阶段）")
	cmd.Flags().DurationVar(&jsSettle, "js-settle", 8*time.Second, "等待 SPA 挂载上限（渲染阶段）")
	return cmd
}
