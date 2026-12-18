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

// AdviceFor 根据 check 产生的 WAF 证据返回站长可执行的排查建议。
// 只处理以 "WAF challenge:" 开头的证据；其他错误返回 ok=false。
func AdviceFor(evidence string) (summary string, tips []string, ok bool) {
	l := strings.ToLower(strings.TrimSpace(evidence))
	if !strings.Contains(l, "waf challenge:") {
		return "", nil, false
	}
	switch {
	case strings.Contains(l, "edgeone"):
		return "站点被腾讯云 EdgeOne 的 Bot 管理验证码页（Security Verification）拦截，自动巡查无法完成交互式验证。", []string{
			"在 EdgeOne 控制台的 Bot 管理 / 安全防护中检查该站点的验证码或挑战规则；",
			"将巡查节点 IP 或 Travellings Check Bot 的 UA 加入白名单，或关闭首页的强制验证码；",
			"EdgeOne 的交互式验证码无法由自动巡查稳定通过，放行后请确认首页能直接返回开往入口。",
		}, true
	case strings.Contains(l, "safeline") || strings.Contains(l, "雷池"):
		return "站点被雷池 WAF 的人机验证/拦截页拦住（常见 HTTP 468），巡查没有拿到正常页面。", []string{
			"检查雷池控制台的人机验证、频率限制与自定义规则，确认是否命中巡查节点；",
			"将巡查节点 IP 加入白名单，或对首页与开往入口路径放行；",
			"放行后确认首页返回正常 200 且包含开往入口。",
		}, true
	case strings.Contains(l, "vercel"):
		return "站点触发了 Vercel Security Checkpoint，巡查请求被要求先通过浏览器安全验证。", []string{
			"检查 Vercel 项目的 Security / Firewall 设置，确认是否开启 Attack Challenge Mode 或自定义 Challenge 规则；",
			"为巡查节点 IP / UA 配置白名单放行，或临时关闭该站点的 Security Checkpoint；",
			"放行后确认首页仍能直接访问并保留开往入口。",
		}, true
	case strings.Contains(l, "cloudflare"):
		return "站点被 Cloudflare 的 Bot 管理/挑战页拦截，巡查节点收到的是验证页而不是站点内容。", []string{
			"检查 Cloudflare 控制台的 Security → Bots / WAF，确认是否启用了 Bot Fight Mode、Managed Challenge 或首页挑战规则；",
			"将巡查节点 IP 或请求 UA 加入 WAF 白名单（Allowlist），或对开往入口所在路径降低挑战等级；",
			"放行后确认首页仍能直接看到开往入口。",
		}, true
	case strings.Contains(l, "anubis"):
		return "站点启用了 Anubis 的 proof-of-work 反爬挑战，巡查节点未通过挑战。", []string{
			"检查站点 Anubis 的 allowlist / 规则配置；",
			"将巡查节点 IP 或 Travellings Check Bot 的 UA 加入白名单/允许列表，或对开往入口路径放行；",
			"如果无法放行，请提供一个无需挑战即可访问的静态入口页。",
		}, true
	case strings.Contains(l, "esa") || strings.Contains(l, "aliyun"):
		return "站点被阿里云 WAF / ESA 的 JS 挑战或人机验证拦截。", []string{
			"检查 ESA / WAF 的 Bot 管理、JS 挑战与频率限制规则；",
			"将巡查节点 IP / UA 加入白名单，或放行首页路径；",
			"确认放行后首页直接返回正常内容。",
		}, true
	case strings.Contains(l, "guard"):
		return "站点被自定义 _guard 挑战脚本拦截，巡查没有拿到正常页面。", []string{
			"检查站点 _guard / 自定义反爬脚本的放行规则；",
			"将巡查节点 IP / UA 加入白名单，或对首页与开往入口路径放行。",
		}, true
	default:
		return "站点被 WAF/反爬挑战页拦截，巡查未拿到正常页面。", []string{
			"检查站点的 WAF / CDN Bot 管理或人机验证规则；",
			"将巡查节点 IP / UA 加入白名单，并确认首页可直接访问且包含开往入口。",
		}, true
	}
}
