package notice

import (
	"strings"
	"testing"
)

func TestWAFAdviceInMessages(t *testing.T) {
	cases := []struct {
		reason string
		want   string
	}{
		{"WAF challenge: edgeone", "EdgeOne"},
		{"WAF challenge: safeline (雷池)", "雷池"},
		{"WAF challenge: vercel security checkpoint", "Vercel"},
		{"WAF challenge: cloudflare", "Cloudflare"},
		{"WAF challenge: anubis", "Anubis"},
		{"WAF challenge: esa/aliyun", "ESA"},
	}
	for _, c := range cases {
		n := Notice{SiteID: 1, Name: "测试站", Link: "https://example.com", Refail: 3, Status: "ERROR", Reason: c.reason, Node: "node1"}
		m := BuildEmail(n)
		comment := IssueComment(n)
		for _, text := range []string{m.Text, m.HTML, comment} {
			if !strings.Contains(text, c.want) || !strings.Contains(text, "白名单") {
				t.Errorf("reason %q: output missing WAF advice %q/白名单", c.reason, c.want)
			}
		}
	}
}
