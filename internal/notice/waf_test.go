package notice

import (
	"strings"
	"testing"
)

func TestWAFAdviceInMessages(t *testing.T) {
	for _, reason := range []string{
		"WAF challenge: edgeone",
		"WAF challenge: safeline (雷池)",
		"WAF challenge: vercel security checkpoint",
		"WAF challenge: cloudflare",
		"WAF challenge: anubis",
		"WAF challenge: esa/aliyun",
	} {
		n := Notice{SiteID: 1, Name: "测试站", Link: "https://example.com", Refail: 3, Status: "ERROR", Reason: reason, Node: "node1"}
		m := BuildEmail(n)
		comment := IssueComment(n)
		for _, text := range []string{m.Text, m.HTML, comment} {
			if !strings.Contains(text, "WAF") || !strings.Contains(text, "拦截") || !strings.Contains(text, "白名单") {
				t.Errorf("reason %q: output missing WAF interception classification/advice", reason)
			}
		}
	}
}
