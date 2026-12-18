package waf

import (
	"net/http"
	"strings"
	"time"
)

// Kind 是已识别的 WAF/挑战页类型。
type Kind string

const (
	KindCloudflare Kind = "cloudflare"
	KindVercel     Kind = "vercel"
	KindSafeLine   Kind = "safeline"
	KindEdgeOne    Kind = "edgeone"
	KindESA        Kind = "esa"
	KindAnubis     Kind = "anubis"
	KindGuard      Kind = "guard"
)

// Challenge 描述一次被 WAF 拦截/挑战的响应。
type Challenge struct {
	Kind      Kind
	Evidence  string
	ExtraWait time.Duration // 浏览器渲染阶段检测到挑战时额外等待的时长
}

// Detect 根据 HTTP 状态码、响应头和页面内容识别常见 WAF 挑战页。
// 纯函数，不做网络请求；普通站点误报必须尽量低。
func Detect(status int, header http.Header, body string) (Challenge, bool) {
	l := strings.ToLower(body)
	h := func(k string) string {
		if header == nil {
			return ""
		}
		return strings.ToLower(strings.TrimSpace(header.Get(k)))
	}
	// Vercel Security Checkpoint（通常 429）。
	if strings.Contains(l, "vercel security checkpoint") {
		return Challenge{Kind: KindVercel, Evidence: "WAF challenge: vercel security checkpoint", ExtraWait: 20 * time.Second}, true
	}
	// Cloudflare Challenge / Managed Challenge。
	if h("cf-mitigated") == "challenge" || strings.Contains(l, "just a moment...") || strings.Contains(l, "attention required! | cloudflare") || strings.Contains(l, "cf-browser-verification") || (strings.Contains(l, "challenge-platform") && (strings.Contains(l, "ray id") || strings.Contains(l, "cf-chl") || strings.Contains(l, "安全验证") || strings.Contains(l, "security verification"))) {
		return Challenge{Kind: KindCloudflare, Evidence: "WAF challenge: cloudflare", ExtraWait: 20 * time.Second}, true
	}
	// 长亭雷池 SafeLine（常见 468，页面含 .safeline 静态资源或「雷池 WAF」）。
	if status == 468 || strings.Contains(l, "/.safeline/") || strings.Contains(l, "雷池 waf") || strings.Contains(l, "slg-title") {
		return Challenge{Kind: KindSafeLine, Evidence: "WAF challenge: safeline (雷池)", ExtraWait: 20 * time.Second}, true
	}
	// 腾讯云 EdgeOne Bot 挑战（EO_Bot_Ssid cookie / Security Verification）。
	if strings.Contains(l, "eo_bot_ssid") || strings.Contains(l, "tencent cloud edgeone") || strings.Contains(l, "正在验证连接安全性") {
		return Challenge{Kind: KindEdgeOne, Evidence: "WAF challenge: edgeone", ExtraWait: 20 * time.Second}, true
	}
	// Anubis proof-of-work 挑战。
	if strings.Contains(l, "making sure you're not a bot") || (strings.Contains(l, "anubis") && (strings.Contains(l, "proof-of-work") || strings.Contains(l, "not a bot"))) {
		return Challenge{Kind: KindAnubis, Evidence: "WAF challenge: anubis", ExtraWait: 25 * time.Second}, true
	}
	// 阿里云 WAF / ESA JS 挑战（acw_sc__v2 cookie / arg1 参数）。
	if strings.Contains(l, "acw_sc__v2") || strings.Contains(l, "aliyun_waf") || (strings.Contains(l, "arg1=") && strings.Contains(l, "acw")) {
		return Challenge{Kind: KindESA, Evidence: "WAF challenge: esa/aliyun", ExtraWait: 20 * time.Second}, true
	}
	// 自定义 _guard 挑战页（如 chaicc.cn）。只在 raw 阶段识别（status!=0），
	// 避免渲染后的正常 DOM 仍带 script 标签被误判为挑战页。
	if status != 0 && strings.Contains(l, "/_guard/auto.js") {
		return Challenge{Kind: KindGuard, Evidence: "WAF challenge: _guard", ExtraWait: 20 * time.Second}, true
	}
	return Challenge{}, false
}

// DetectHTML 用于浏览器渲染阶段：状态码不可靠，只根据页面内容识别挑战页。
func DetectHTML(html string) (Challenge, bool) {
	// _guard 挑战桩页面通常只有一个 script 标签；正常页面加载完成后即使还带该 script，
	// 也不再按挑战页处理。
	if len(html) < 2000 && strings.Contains(strings.ToLower(html), "/_guard/auto.js") {
		return Challenge{Kind: KindGuard, Evidence: "WAF challenge: _guard", ExtraWait: 20 * time.Second}, true
	}
	return Detect(0, nil, html)
}

// AdviceFor 根据 check 产生的 WAF 证据返回站长可执行的简短建议。
// 重点是把 WAF 拦截与真实 4xx/ERROR/LOST 区分开；具体 WAF 类型仍保留在证据里。
func AdviceFor(evidence string) (summary string, tips []string, ok bool) {
	l := strings.ToLower(strings.TrimSpace(evidence))
	if !strings.Contains(l, "waf challenge:") {
		return "", nil, false
	}
	return "站点被 WAF / 反爬验证页拦截，并非页面内容真的缺失或服务端返回普通 4xx/ERROR。", []string{
		"检查站点 CDN / WAF 的 Bot 管理、人机验证或挑战规则；",
		"将巡查节点 IP 或 UA 加入白名单后重试。",
	}, true
}
