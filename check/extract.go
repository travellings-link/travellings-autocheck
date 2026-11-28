package check

import (
	"net/url"
	"regexp"
	"strings"
)

var hrefRe = regexp.MustCompile(`(?i)\bhref\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s"'<>]+))`)

// ExtractLinks 从 HTML 原文提 href 并按 base 绝对化。
// ponytail: 正则级提取，不处理 HTML 实体与注释内假 href；渲染阶段以 a.href 集合为准，
// 此函数只是抓取阶段的近似。需要树级精确时换 golang.org/x/net/html，接口不变。
func ExtractLinks(base string, html string) []string {
	bu, err := url.Parse(base)
	if err != nil {
		return nil
	}
	var out []string
	for _, m := range hrefRe.FindAllStringSubmatch(html, -1) {
		sel := m[1]
		if sel == "" {
			sel = m[2]
		}
		if sel == "" {
			sel = m[3]
		}
		raw := cleanURL(htmlUnescapeMinimal(sel))
		if raw == "" || strings.HasPrefix(raw, "#") || strings.HasPrefix(raw, "javascript:") {
			continue
		}
		ru, err := url.Parse(raw)
		if err != nil {
			continue
		}
		if ru.Scheme == "" && strings.HasPrefix(raw, "//") {
			ru.Scheme = bu.Scheme
		}
		out = append(out, bu.ResolveReference(ru).String())
	}
	return out
}

// cleanURL 按 WHATWG URL 解析器的预处理规则归一化 HTML 里取到的 URL 文本：
// 去掉首尾的 C0 控制符与空格，并删除任意位置的 TAB/LF/CR。
//
// 为什么要对齐浏览器而不是「更严格」：这些串是站长写在页面里的，访客点它
// 时浏览器就是这么解析的。线上 #281(blog.nosecurity.cn) 写的是
// href="https://travellings.link "，url.Parse 报 invalid character " " in
// host name 把整条丢掉，raw 阶段于是每轮稳定误判 LOST 并升级到 js——
// 而访客点下去一切正常。判 LOST 的语义是「入口已不存在」，不能因为我们的
// 解析器比浏览器挑剔就把好站判死。
//
// 注意不能用 strings.TrimSpace：它把 NBSP 等 Unicode 空白也剥掉，而浏览器
// 对 NBSP 直接判非法（实测 new URL 传入带 U+00A0 的串抛 Invalid URL）。
// 严格对齐的边界才既不过严也不过松。
func cleanURL(s string) string {
	s = strings.TrimFunc(s, func(r rune) bool { return r <= ' ' }) // C0 控制符 + 空格
	// 用码点而非字符字面量：0x09/0x0a/0x0d 就是 TAB/LF/CR。
	s = strings.Map(func(r rune) rune {
		if r == 0x09 || r == 0x0a || r == 0x0d {
			return -1
		}
		return r
	}, s)
	return s
}

func htmlUnescapeMinimal(s string) string {
	r := strings.NewReplacer("&amp;", "&", "&#38;", "&", "&quot;", "\"", "&#34;", "\"")
	return r.Replace(s)
}
