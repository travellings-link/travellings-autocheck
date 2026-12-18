package crawl

import (
	"context"
	"net/url"
	"strings"
	"time"

	"travellings-bot-go/check"

	"github.com/chromedp/chromedp"
)

// siteAction 是一个站点的显式交互适配：在页面里执行脚本，返回本次交互
// 实际打开/跳转的 URL 列表。脚本与超时都在注册表里按站点单独配置。
type siteAction struct {
	script  string
	timeout time.Duration
}

func siteActionFor(pageURL string) (siteAction, bool) {
	u, err := url.Parse(pageURL)
	if err != nil {
		return siteAction{}, false
	}
	act, ok := siteActions[strings.ToLower(u.Hostname())]
	return act, ok
}

// runSiteAction 在页面上下文执行站点显式交互。失败只记日志、返回空：
// 适配失败不能把整条渲染判定带崩。
func runSiteAction(ctx context.Context, pageURL string, act siteAction) []string {
	return runActionScript(ctx, pageURL, act.script, act.timeout)
}

// runActionScript 在页面上下文执行一个异步脚本，返回捕获到的 URL 列表。
func runActionScript(ctx context.Context, pageURL, script string, timeout time.Duration) []string {
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	actCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	urls, err := chromedp.Run(actCtx, chromedp.Evaluate[[]string](script, chromedp.EvalAwaitPromise))
	if err != nil {
		log.Debug().Err(err).Str("url", pageURL).Msg("站点交互适配执行失败")
		return nil
	}
	return urls
}

// applySiteActions 是渲染核心唯一需要知道的入口：常规链接扫描未命中时，
// 按 host 查显式适配并执行；站点差异全部留在 siteactions*.go 里。
func applySiteActions(ctx context.Context, p *check.Page) {
	var extra []string
	if act, ok := siteActionFor(p.FinalURL); ok {
		extra = runSiteAction(ctx, p.FinalURL, act)
	} else {
		extra = runGenericWindowOpenAction(ctx, p.FinalURL)
	}
	if len(extra) == 0 {
		extra = runGenericScriptScanAction(ctx, p.FinalURL)
	}
	if len(extra) == 0 {
		return
	}
	p.Links = appendUniqueLinks(p.Links, extra...)
	log.Info().Str("url", p.FinalURL).Strs("found", extra).Msg("渲染：站点交互适配命中链接")
}

// appendUniqueLinks 把交互捕获到的 URL 并入 links，去重、忽略空串。
func appendUniqueLinks(dst []string, extra ...string) []string {
	seen := make(map[string]bool, len(dst)+len(extra))
	for _, s := range dst {
		seen[s] = true
	}
	for _, s := range extra {
		s = strings.TrimSpace(s)
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		dst = append(dst, s)
	}
	return dst
}
