package notice

import (
	"context"
	"html"
	"net/url"
	"strings"
	"testing"
)

func baseNotice() Notice {
	return Notice{
		SiteID: 42, Name: "张三博客", Link: "https://example.com", Email: "owner@example.com",
		Refail: 3, Status: "LOST", Reason: "no entry after render", Node: "香港初七云",
	}
}

// 连续失败次数必须是数据库里的动态值：3/6/9 都要正确出现在标题和正文中。
func TestBuildUsesDynamicRefailAndNode(t *testing.T) {
	for _, n := range []int{3, 6, 9, 12} {
		notice := baseNotice()
		notice.Refail = n
		msg := BuildEmail(notice)
		want := "已连续 " + itoa(n) + " 次"
		if !strings.Contains(msg.Subject, want) {
			t.Errorf("subject 缺动态次数 %q: %s", want, msg.Subject)
		}
		if !strings.Contains(msg.Text, want) {
			t.Errorf("text 缺动态次数 %q", want)
		}
		if !strings.Contains(msg.HTML, "<strong>"+itoa(n)+"</strong>") {
			t.Errorf("html 缺动态次数 %d", n)
		}
		if !strings.Contains(msg.Text, "香港初七云") || !strings.Contains(msg.HTML, "香港初七云") {
			t.Error("邮件应写明触发巡查节点")
		}
		if !strings.Contains(msg.Text, ContactAddress) || !strings.Contains(msg.HTML, ContactAddress) {
			t.Error("邮件应包含维护组联系地址")
		}
		if strings.Contains(msg.Text, "3 次") && n != 3 {
			// 规则句里本来就有「连续 3 次」「连续 20 次」，不能误判；这里只确认事实句用的是动态 N。
			if !strings.Contains(msg.Text, "已连续 "+itoa(n)+" 次") {
				t.Errorf("n=%d 的事实句错误", n)
			}
		}
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}

// 检查建议要按真实失败类型匹配，而不是所有邮件都贴同一段话。
func TestBuildAdviceMatchesFailureType(t *testing.T) {
	cases := []struct {
		name, status, reason string
		want                 []string
		avoid                string
	}{
		{"lost", "LOST", "no entry after render", []string{"JavaScript", "主题"}, "检查源站应用日志"},
		{"timeout", "TIMEOUT", "context deadline exceeded", []string{"LCP", "CDN"}, "DNS 的 A/AAAA/CNAME"},
		{"dns", "ERROR", "dial tcp: lookup example.com: no such host", []string{"DNS", "域名"}, "HTTPS 证书是否过期"},
		{"tls", "ERROR", "tls: failed to verify certificate: x509: certificate has expired", []string{"证书", "TLS"}, "DNS 的 A/AAAA/CNAME"},
		{"conn", "ERROR", "dial tcp 1.2.3.4:443: connect: connection refused", []string{"源站服务", "防火墙"}, "DNS 的 A/AAAA/CNAME"},
		{"404", "404", "HTTP 404", []string{"首页地址", "迁移"}, "HTTPS 证书是否过期"},
		{"403", "403", "HTTP 403", []string{"WAF", "防盗链"}, "首页地址是否变更"},
		{"503", "503", "HTTP 503", []string{"源站应用日志", "CDN"}, "DNS 的 A/AAAA/CNAME"},
	}
	for _, c := range cases {
		n := baseNotice()
		n.Status, n.Reason = c.status, c.reason
		msg := BuildEmail(n)
		for _, w := range c.want {
			if !strings.Contains(msg.Text, w) {
				t.Errorf("%s: text 缺建议关键词 %q", c.name, w)
			}
			if !strings.Contains(msg.HTML, w) {
				t.Errorf("%s: html 缺建议关键词 %q", c.name, w)
			}
		}
		if c.avoid != "" && strings.Contains(msg.Text, c.avoid) {
			t.Errorf("%s: 不应出现无关建议 %q", c.name, c.avoid)
		}
	}
}

func TestBuildEscapesHTMLAndRejectsUnsafeLink(t *testing.T) {
	n := baseNotice()
	n.Name = "<script>alert(1)</script>"
	n.Link = "javascript:alert(1)"
	n.Reason = "<img src=x onerror=alert(1)>"
	msg := BuildEmail(n)
	if strings.Contains(msg.HTML, "<script>alert(1)</script>") {
		t.Error("站点名未做 HTML 转义")
	}
	if strings.Contains(msg.HTML, "<img src=x") {
		t.Error("失败原因未做 HTML 转义")
	}
	if strings.Contains(msg.HTML, "href=\"javascript:") {
		t.Error("非 http/https 链接不应生成 href")
	}
	if !strings.Contains(msg.HTML, "&lt;script&gt;alert(1)&lt;/script&gt;") {
		t.Error("转义后的站点名缺失")
	}
	n.Name = "张三\r\nBcc: evil@example.com"
	msg = BuildEmail(n)
	if strings.ContainsAny(msg.Subject, "\r\n") {
		t.Error("主题不应包含换行")
	}
}

func TestNotifySkipsWithoutSMTPHost(t *testing.T) {
	t.Setenv("SMTP_HOST", "")
	sent, err := SendEmail(context.Background(), baseNotice())
	if err != nil || sent {
		t.Fatalf("未配置 SMTP_HOST 应静默跳过: sent=%v err=%v", sent, err)
	}
}

func TestNotifyRejectsHeaderInjection(t *testing.T) {
	t.Setenv("SMTP_HOST", "smtp.example.com")
	called := false
	old := sendMail
	sendMail = func(context.Context, smtpConfig, string, string, []byte) error {
		called = true
		return nil
	}
	defer func() { sendMail = old }()
	n := baseNotice()
	n.Email = "owner@example.com\r\nBcc: evil@example.com"
	sent, err := SendEmail(context.Background(), n)
	if err == nil || sent || called {
		t.Fatalf("非法收件人必须拒绝且不能发送: sent=%v err=%v called=%v", sent, err, called)
	}
}

func TestNotifySendsToOwnerWithExpectedHeaders(t *testing.T) {
	t.Setenv("SMTP_HOST", "smtp.example.com")
	t.Setenv("SMTP_PORT", "587")
	t.Setenv("SMTP_FROM", "")
	var gotFrom, gotTo string
	var gotRaw []byte
	old := sendMail
	sendMail = func(_ context.Context, _ smtpConfig, from, to string, msg []byte) error {
		gotFrom, gotTo, gotRaw = from, to, msg
		return nil
	}
	defer func() { sendMail = old }()
	sent, err := SendEmail(context.Background(), baseNotice())
	if err != nil || !sent {
		t.Fatalf("Notify: sent=%v err=%v", sent, err)
	}
	if gotFrom != DefaultFrom {
		t.Errorf("发件人应为 %s，得到 %s", DefaultFrom, gotFrom)
	}
	if gotTo != "owner@example.com" {
		t.Errorf("收件人应为站长邮箱，得到 %s", gotTo)
	}
	raw := string(gotRaw)
	for _, want := range []string{
		"To: <owner@example.com>",
		"Reply-To: <" + ContactAddress + ">",
		" <" + DefaultFrom + ">",
		"MIME-Version: 1.0",
		"multipart/alternative",
	} {
		if !strings.Contains(raw, want) {
			t.Errorf("邮件原文缺 %q", want)
		}
	}
}

func TestRecoveryEmailBuildsClosureMessage(t *testing.T) {
	n := baseNotice()
	msg := RecoveryEmail(n)
	for _, want := range []string{"站点恢复正常", "重新通过了检查", "连续未通过次数已清零", "本次巡查异常提醒已关闭"} {
		if !strings.Contains(msg.Subject+msg.Text, want) || !strings.Contains(msg.HTML, want) {
			t.Errorf("恢复邮件缺少 %q", want)
		}
	}
	if !strings.Contains(msg.Text, "判定为 RUN") || !strings.Contains(msg.HTML, "RUN") {
		t.Error("恢复邮件应明确标出 RUN")
	}
	if !strings.Contains(msg.Text, n.Link) || !strings.Contains(msg.HTML, html.EscapeString(n.Link)) {
		t.Error("恢复邮件应包含站点链接")
	}
}

func TestSendRecoveryEmailUsesRecoveryTemplate(t *testing.T) {
	t.Setenv("SMTP_HOST", "smtp.example.com")
	old := sendMail
	t.Cleanup(func() { sendMail = old })
	var to string
	sendMail = func(_ context.Context, _ smtpConfig, _, recipient string, _ []byte) error {
		to = recipient
		return nil
	}
	n := baseNotice()
	sent, err := SendRecoveryEmail(context.Background(), n)
	if err != nil || !sent {
		t.Fatalf("recovery email send: sent=%v err=%v", sent, err)
	}
	if to != n.Email {
		t.Fatalf("应发送恢复模板到站长邮箱，to=%q", to)
	}
}

// Issue 评论与邮件同源：动态次数、节点、排查建议、原始记录都在，联系指引改为在本 Issue 回复。
func TestIssueCommentWrapsEntryURLInBackticks(t *testing.T) {
	cases := []Notice{
		{SiteID: 1, Name: "测试站", Link: "https://example.com", Refail: 3, Status: "LOST", Reason: "no entry after render", Node: "node1"},
		{SiteID: 2, Name: "默认分支站", Link: "https://example.com", Refail: 3, Status: "HTTP", Reason: "unexpected status", Node: "node1"},
	}
	for _, n := range cases {
		got := IssueComment(n)
		if !strings.Contains(got, "`https://www.travellings.cn/go.html`；") {
			t.Fatalf("IssueComment should wrap entry URL in backticks, status=%s:\n%s", n.Status, got)
		}
		m := BuildEmail(n)
		if strings.Contains(m.HTML, "`https://") || strings.Contains(m.Text, "`https://") {
			t.Fatalf("email body should keep bare URL without backticks, status=%s", n.Status)
		}
	}
}

func TestIssueCommentDynamicAndActionable(t *testing.T) {
	n := baseNotice()
	n.Refail = 9
	n.Node = "南京电信家宽"
	n.Reason = "no entry after render\nsecond <line>"
	body := IssueComment(n)
	for _, want := range []string{
		"开往自动巡查提醒",
		"已连续 **9** 次",
		"南京电信家宽",
		"JavaScript",
		"在本 Issue 下回复",
		ContactAddress,
		"原始巡查记录：\n\n    no entry after render\n    second <line>",
		"如果这是误报",
		"[申请变更信息](" + changeRequestURL(n) + ")",
		"原巡查工单会自动收尾关闭",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("Issue 评论缺 %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "本邮件") || strings.Contains(body, "请勿直接回复") {
		t.Errorf("Issue 评论不应出现邮件措辞:\n%s", body)
	}
}

func TestBuildEmailFeedbackChannelsAndFriendlyRule(t *testing.T) {
	msg := BuildEmail(baseNotice())
	for _, want := range []string{"如果这是误报", ContactAddress, falsePositiveIssueURL} {
		if !strings.Contains(msg.Text, want) || !strings.Contains(msg.HTML, want) {
			t.Errorf("邮件应包含误报反馈渠道 %q", want)
		}
	}
	if strings.Contains(msg.Text, "警告") || strings.Contains(msg.Text, "限期整改") || strings.Contains(msg.HTML, "警告") || strings.Contains(msg.HTML, "限期整改") {
		t.Error("邮件措辞不应再使用警告/限期整改通知")
	}
	if !strings.Contains(msg.Text, "先别着急") {
		t.Error("规则说明应保持平易近人的语气")
	}
}

// 邮件要告诉站长怎么不再收邮件：预填「申请变更信息」表单，取不到的字段不带。
func TestBuildEmailUnsubscribeGuide(t *testing.T) {
	n := baseNotice()
	n.Name = "A&B 博客"
	n.Issue = 2221
	msg := BuildEmail(n)
	for _, want := range []string{"不想再通过邮件接收巡查提醒", "只通过 Issue 回复", "维护组审核后生效"} {
		if !strings.Contains(msg.Text, want) || !strings.Contains(msg.HTML, want) {
			t.Errorf("邮件两版都应包含 %q", want)
		}
	}

	raw := changeRequestURL(n)
	if !strings.Contains(msg.Text, raw) {
		t.Errorf("纯文本应给出完整链接 %s", raw)
	}
	if !strings.Contains(msg.HTML, html.EscapeString(raw)) {
		t.Error("HTML 中链接应做转义")
	}
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	want := map[string]string{
		"template": "update.yml", "title": "申请变更：A&B 博客",
		"oldwebsite": "https://example.com", "siteid": "42", "oldissue": "#2221",
	}
	for k, v := range want {
		if q.Get(k) != v {
			t.Errorf("参数 %s = %q, want %q", k, q.Get(k), v)
		}
	}

	// 没留 Issue、ID 缺失、网址非法：对应参数不带，链接仍可用。
	n.Issue, n.SiteID, n.Link = 0, 0, "javascript:alert(1)"
	q2, _ := url.ParseQuery(strings.SplitN(changeRequestURL(n), "?", 2)[1])
	for _, k := range []string{"oldissue", "siteid", "oldwebsite"} {
		if q2.Has(k) {
			t.Errorf("取不到值时不应带 %s：%q", k, q2.Get(k))
		}
	}
	if q2.Get("template") != "update.yml" {
		t.Error("缺字段时仍应指向变更表单")
	}
}

// 误报链接只预填巡查给出的事实，「实际情况」留给站长自己写；超长记录截断防止链接打不开。
func TestBuildEmailFalsePositiveLink(t *testing.T) {
	n := baseNotice()
	n.Status = "TIMEOUT"
	n.Reason = "nav timeout: <page never reached load>"
	msg := BuildEmail(n)
	raw := falsePositiveURL(n)
	if !strings.Contains(msg.Text, raw) {
		t.Errorf("纯文本应给出完整误报链接 %s", raw)
	}
	if !strings.Contains(msg.HTML, html.EscapeString(raw)) || !strings.Contains(msg.HTML, "提交误报反馈") {
		t.Error("HTML 应给出转义后的误报链接")
	}
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	if u.Host != "github.com" || u.Path != "/travellings-link/travellings-autocheck/issues/new" {
		t.Errorf("误报链接应指向 autocheck 仓的新建 Issue：%s", raw)
	}
	q := u.Query()
	for k, v := range map[string]string{
		"template": "site-false-positive.yml", "title": "[误报] 张三博客", "site": "https://example.com",
		"siteid": "42", "reported": "TIMEOUT", "node": "香港初七云", "evidence": "nav timeout: <page never reached load>",
	} {
		if q.Get(k) != v {
			t.Errorf("参数 %s = %q, want %q", k, q.Get(k), v)
		}
	}
	if q.Has("expected") {
		t.Error("「实际情况」必须由站长填写，不应预填")
	}

	n.Reason = strings.Repeat("错", maxEvidenceRunes+50)
	ev := mustQuery(t, falsePositiveURL(n)).Get("evidence")
	if r := []rune(ev); len(r) > maxEvidenceRunes+10 || !strings.HasSuffix(ev, "（已截断）") {
		t.Errorf("超长巡查记录应截断，实际 %d 字", len(r))
	}

	n.SiteID, n.Link, n.Node, n.Reason = 0, "javascript:alert(1)", "", ""
	q2 := mustQuery(t, falsePositiveURL(n))
	for _, k := range []string{"siteid", "site", "node", "evidence"} {
		if q2.Has(k) {
			t.Errorf("取不到值时不应带 %s：%q", k, q2.Get(k))
		}
	}
}

func mustQuery(t *testing.T, raw string) url.Values {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return u.Query()
}
