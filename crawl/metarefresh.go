package crawl

import (
	"net/url"
	"regexp"
	"strings"
)

var (
	metaTagRe  = regexp.MustCompile(`(?is)<meta\b[^>]*>`)
	metaHEqRe  = regexp.MustCompile(`(?i)(?:^|\s)http-equiv\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s>]+))`)
	metaContRe = regexp.MustCompile(`(?i)(?:^|\s)content\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s>]+))`)
)

func metaAttr(re *regexp.Regexp, tag string) string {
	m := re.FindStringSubmatch(tag)
	if m == nil {
		return ""
	}
	for _, v := range m[1:] {
		if v != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// metaRefreshURL 提取 HTML 中 <meta http-equiv="refresh" content="0; url=..."> 的目标 URL。
// 只解析带 url= 的跳转（忽略纯秒数自刷新），且只接受 http/https 目标；无则返回 ""。
func metaRefreshURL(baseURL, html string) string {
	for _, tag := range metaTagRe.FindAllString(html, -1) {
		if !strings.EqualFold(metaAttr(metaHEqRe, tag), "refresh") {
			continue
		}
		content := metaAttr(metaContRe, tag)
		parts := strings.Split(content, ";")
		for _, p := range parts[1:] {
			p = strings.TrimSpace(p)
			if len(p) < 4 || !strings.EqualFold(p[:4], "url=") {
				continue
			}
			raw := strings.Trim(strings.TrimSpace(p[4:]), "\"'")
			if raw == "" {
				continue
			}
			bu, err := url.Parse(baseURL)
			if err != nil {
				return ""
			}
			u, err := url.Parse(raw)
			if err != nil {
				return ""
			}
			u = bu.ResolveReference(u)
			if (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" {
				return u.String()
			}
		}
	}
	return ""
}
