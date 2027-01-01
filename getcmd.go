package main

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"travellings-bot-go/check"
	"travellings-bot-go/pipeline"

	"github.com/spf13/cobra"
)

// getLeg 是某一腿（raw 或 js）实际拿到的原始响应与独立判定。
type getLeg struct {
	Status   int    `json:"status"`
	FinalURL string `json:"final_url"`
	Verdict  string `json:"verdict"`
	Evidence string `json:"evidence"`
	FetchErr string `json:"fetch_err,omitempty"`
	HTML     string `json:"html"`
}

// getResult 是 get 子命令的产物：HTML 为最终判定所用那一腿的响应体原文。
type getResult struct {
	URL      string  `json:"url"`
	Stage    string  `json:"stage"`
	Verdict  string  `json:"verdict"`
	Evidence string  `json:"evidence"`
	Status   int     `json:"status"`
	FinalURL string  `json:"final_url"`
	FetchErr string  `json:"fetch_err,omitempty"`
	HTML     string  `json:"html"`
	Raw      getLeg  `json:"raw"`
	JS       *getLeg `json:"js,omitempty"`
}

func legOf(p check.Page, verdict check.Verdict, evidence string) getLeg {
	return getLeg{Status: p.Status, FinalURL: p.FinalURL, Verdict: string(verdict), Evidence: evidence, FetchErr: p.FetchErr, HTML: p.HTML}
}

// runGet 复用与 check/生产单站判定完全相同的 pipeline.EvaluateURL 流程，
// 只把内部原本丢弃的两腿 Page（含 HTML 原文）带出来。
func runGet(ctx context.Context, cdpURL, urlstr string, timeout, jsSettle time.Duration, forceJS bool) getResult {
	res := pipeline.EvaluateURL(ctx, cdpURL, urlstr, timeout, jsSettle, pipeline.EvalOptions{ForceRender: forceJS, DOM: true})
	out := getResult{
		URL: urlstr, Stage: string(res.Stage), Verdict: string(res.Verdict.Status), Evidence: res.Verdict.Evidence,
		Raw: legOf(res.RawPage, res.Raw.Verdict, res.Raw.Evidence),
	}
	out.Status, out.FinalURL, out.FetchErr, out.HTML = res.RawPage.Status, res.RawPage.FinalURL, res.RawPage.FetchErr, res.RawPage.HTML
	if res.Stage == check.JS {
		out.Status, out.FinalURL, out.FetchErr, out.HTML = res.JSPage.Status, res.JSPage.FinalURL, res.JSPage.FetchErr, res.JSPage.HTML
		js := legOf(res.JSPage, res.Verdict.Status, res.Verdict.Evidence)
		out.JS = &js
	}
	return out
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
		Short: "按正常巡查流程返回站点实际返回的 HTML 原文（不写库）；--js 强制用浏览器渲染后的 DOM",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			out := runGet(cmd.Context(), cdpURL, args[0], timeout, jsSettle, forceJS)
			if asJSON {
				enc := json.NewEncoder(cmd.OutOrStdout())
				enc.SetIndent("", "  ")
				return enc.Encode(out)
			}
			er := cmd.ErrOrStderr()
			fmt.Fprintf(er, "raw: status=%d verdict=%s evidence=%s html_bytes=%d\n", out.Raw.Status, out.Raw.Verdict, out.Raw.Evidence, len(out.Raw.HTML))
			if out.JS != nil {
				fmt.Fprintf(er, "js:  status=%d verdict=%s evidence=%s html_bytes=%d\n", out.JS.Status, out.JS.Verdict, out.JS.Evidence, len(out.JS.HTML))
			}
			fmt.Fprintf(er, "result: stage=%s status=%d final_url=%s verdict=%s evidence=%s html_bytes=%d\n", out.Stage, out.Status, out.FinalURL, out.Verdict, out.Evidence, len(out.HTML))
			_, err := fmt.Fprint(cmd.OutOrStdout(), out.HTML)
			return err
		},
	}
	cmd.Flags().BoolVar(&forceJS, "js", false, "强制走浏览器渲染腿，返回渲染后的 DOM（默认按正常巡查流程：raw 未命中才升级浏览器）")
	cmd.Flags().BoolVar(&asJSON, "json", false, "以 JSON 输出（含 raw/js 两腿各自的 HTML 与判定）")
	cmd.Flags().StringVar(&cdpURL, "cdp-url", "ws://127.0.0.1:9222/devtools/browser", "已运行的浏览器调试端点（连不上自动回退本地无头 Chrome）")
	cmd.Flags().DurationVar(&timeout, "timeout", 15*time.Second, "单请求超时时间（抓取阶段）")
	cmd.Flags().DurationVar(&jsSettle, "js-settle", 8*time.Second, "等待 SPA 挂载上限（渲染阶段）")
	return cmd
}
