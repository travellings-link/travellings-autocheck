package main

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"travellings-bot-go/check"
	"travellings-bot-go/crawl"
	"travellings-bot-go/internal/ui"

	"github.com/charmbracelet/bubbles/table"
	"github.com/spf13/cobra"
)

// getResult 是 get 调试子命令的产物：只跑一条腿，原样带回它实际拿到的内容。
type getResult struct {
	URL      string `json:"url"`
	Stage    string `json:"stage"`
	Status   int    `json:"status"`
	FinalURL string `json:"final_url"`
	Verdict  string `json:"verdict"`
	Evidence string `json:"evidence"`
	FetchErr string `json:"fetch_err,omitempty"`
	HTML     string `json:"html"`
}

// runGet 默认只执行巡查抓取腿（crawl.Raw），不升级浏览器；
// forceJS 为 true 时直接调浏览器渲染（crawl.Rendered）返回渲染后的 DOM。
func runGet(ctx context.Context, cdpURL, urlstr string, timeout, jsSettle time.Duration, forceJS bool) getResult {
	if !forceJS {
		rawCtx, cancel := context.WithTimeout(ctx, timeout)
		p := crawl.Raw(rawCtx, urlstr, timeout)
		cancel()
		res := check.Evaluate(p, check.Raw)
		return getResult{
			URL: urlstr, Stage: string(check.Raw), Status: p.Status, FinalURL: p.FinalURL,
			Verdict: string(res.Verdict), Evidence: res.Evidence, FetchErr: p.FetchErr, HTML: p.HTML,
		}
	}
	hit := func(pp check.Page) bool { _, ok := check.MatchTravellings(pp); return ok }
	p, err := crawl.Rendered(ctx, cdpURL, urlstr, jsSettle, hit, crawl.WithDOM())
	if err != nil {
		f := check.ClassifyRenderError(err.Error())
		return getResult{
			URL: urlstr, Stage: string(check.JS), Status: p.Status, FinalURL: p.FinalURL,
			Verdict: string(f.Verdict), Evidence: f.Evidence, FetchErr: err.Error(), HTML: p.HTML,
		}
	}
	res := check.Evaluate(p, check.JS)
	return getResult{
		URL: urlstr, Stage: string(check.JS), Status: p.Status, FinalURL: p.FinalURL,
		Verdict: string(res.Verdict), Evidence: res.Evidence, HTML: p.HTML,
	}
}

func getCmd() *cobra.Command {
	var (
		cdpURL   string
		timeout  time.Duration
		jsSettle time.Duration
		forceJS  bool
		asJSON   bool
	)
	cmd := &cobra.Command{
		Use:   "get <url>",
		Short: "调试：只抓取并原样返回巡查 HTTP 腿收到的 HTML（不升级浏览器）；--js 改为返回浏览器渲染后的 DOM",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			out := runGet(cmd.Context(), cdpURL, args[0], timeout, jsSettle, forceJS)
			if asJSON {
				enc := json.NewEncoder(cmd.OutOrStdout())
				enc.SetEscapeHTML(false)
				enc.SetIndent("", "  ")
				return enc.Encode(out)
			}
			// 与 check 子命令同款表格；写 stderr 以保 stdout 为纯 HTML 原文。
			r := ui.NewReporter(cmd.ErrOrStderr())
			r.Block(ui.NewTable([]table.Column{
				{Title: "字段", Width: 14},
				{Title: "值", Width: 70},
			}, []table.Row{
				{"url", out.URL},
				{"verdict", out.Verdict},
				{"stage", out.Stage},
				{"status", fmt.Sprint(out.Status)},
				{"html_bytes", fmt.Sprint(len(out.HTML))},
			}).View())
			r.Blank()
			r.Text(ui.LabelStyle.Render("evidence"))
			for _, ln := range ui.WrapText(out.Evidence, ui.TerminalWidth()-2) {
				r.Text("  " + ln)
			}
			r.Blank()
			r.Text(ui.LabelStyle.Render("HTML 原文见下方 stdout"))
			_, err := fmt.Fprint(cmd.OutOrStdout(), out.HTML)
			return err
		},
	}
	cmd.Flags().BoolVar(&forceJS, "js", false, "直接调浏览器渲染并返回渲染后的 DOM（默认只跑 HTTP 抓取腿）")
	cmd.Flags().BoolVar(&asJSON, "json", false, "以 JSON 输出状态、判定与 HTML 原文")
	cmd.Flags().StringVar(&cdpURL, "cdp-url", "ws://127.0.0.1:9222/devtools/browser", "已运行的浏览器调试端点（连不上自动回退本地无头 Chrome，仅 --js 使用）")
	cmd.Flags().DurationVar(&timeout, "timeout", 15*time.Second, "单请求超时时间（抓取阶段）")
	cmd.Flags().DurationVar(&jsSettle, "js-settle", 8*time.Second, "等待 SPA 挂载上限（仅 --js 渲染阶段）")
	return cmd
}
