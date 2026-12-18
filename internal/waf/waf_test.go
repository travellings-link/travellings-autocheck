package waf

import (
	"net/http"
	"testing"
)

func TestDetectCommonChallenges(t *testing.T) {
	cases := []struct {
		name   string
		status int
		header http.Header
		body   string
		want   Kind
	}{
		{"vercel", 429, http.Header{"Server": []string{"Vercel"}}, "<title>Vercel Security Checkpoint</title>", KindVercel},
		{"cloudflare header", 403, http.Header{"Cf-Mitigated": []string{"challenge"}}, "<title>Just a moment...</title>", KindCloudflare},
		{"cloudflare block", 403, http.Header{"Server": []string{"cloudflare"}}, "<title>Attention Required! | Cloudflare</title>", KindCloudflare},
		{"safeline", 468, nil, "<link href=\"/.safeline/static/favicon.png\"><div>雷池 WAF</div>", KindSafeLine},
		{"edgeone", 200, nil, "<script>document.cookie='EO_Bot_Ssid=...'</script>Protected by Tencent Cloud EdgeOne", KindEdgeOne},
		{"anubis", 200, nil, "<title>Making sure you're not a bot!</title><p>Anubis proof-of-work</p>", KindAnubis},
		{"esa", 403, nil, "<script>var arg1='xxx';document.cookie='acw_sc__v2=...'</script>", KindESA},
		{"guard", 200, nil, "<script src=\"/_guard/auto.js\"></script>", KindGuard},
	}
	for _, c := range cases {
		ch, ok := Detect(c.status, c.header, c.body)
		if !ok || ch.Kind != c.want || ch.ExtraWait <= 0 {
			t.Errorf("%s: got ok=%v kind=%q wait=%v, want %q", c.name, ok, ch.Kind, ch.ExtraWait, c.want)
		}
	}
}

func TestDetectIgnoresNormalPages(t *testing.T) {
	if ch, ok := Detect(200, http.Header{"Server": []string{"nginx"}}, "<html><title>My blog</title><body>hello 开往</body></html>"); ok {
		t.Fatalf("普通页面误报为 WAF: %+v", ch)
	}
	if _, ok := Detect(403, nil, ""); ok {
		t.Fatal("空 403 不应识别为 WAF 挑战页")
	}
}
