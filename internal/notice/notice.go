// Package notice 生成站长的巡查提醒内容（邮件 + GitHub Issue 评论两种渠道）。
// 渠道按 webs.issue / webs.email 是否为空决定：只 Issue、只邮箱或两者都发。
package notice

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"html"
	"mime"
	"mime/multipart"
	"net"
	netmail "net/mail"
	"net/smtp"
	"net/textproto"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/rs/zerolog"
	"travellings-bot-go/internal/waf"
)

const (
	DefaultFrom    = "noreply@travellings.cn"
	ContactAddress = "contact@travellings.cn"
	// falsePositiveIssueURL 是本仓的误报反馈表单（.github/ISSUE_TEMPLATE/site-false-positive.yml）。
	falsePositiveIssueURL = "https://github.com/travellings-link/travellings-autocheck/issues/new"
	// 原始巡查记录进 URL 前截断：浏览器与 GitHub 对 URL 长度有上限，过长链接会直接打不开。
	// 300 字全是中文时编码后约 2.7K，加上其余参数仍在 4K 内。
	maxEvidenceRunes = 300
	// changeIssueURL 是「申请变更信息」表单（travellings 仓 .github/ISSUE_TEMPLATE/update.yml）。
	changeIssueURL  = "https://github.com/travellings-link/travellings/issues/new"
	unsubscribeText = "在「新联系方式」中选择「只通过 Issue 回复」，之后的提醒会改为发在 GitHub Issue 中；如果只是想换一个收件邮箱，在「新邮箱」中填写新地址即可。变更在维护组审核后生效。"
	ruleText        = "按照开往的加入规则，网站连续 3 次未通过自动巡查后会暂停跳转，直到问题修复；如果连续 20 次未通过、期间也没有联系我们或完成整改，站点可能会被删除。先别着急，可以对照下面的建议检查一下，通常很快就能定位问题。"
)

var pkglog = zerolog.Nop()

// SetLogger 让调用方把配置好的 logger 传进来，跳过/发送日志走同一出口。
func SetLogger(l zerolog.Logger) { pkglog = l }

// Notice 是发给一个站长的提醒快照。
type Notice struct {
	SiteID int
	Name   string
	Link   string
	Email  string
	Issue  int // webs.issue：站长登记的 Issue 编号，0 表示未留
	Refail int
	Status string
	Reason string
	Node   string
}

// Message 是一封已渲染好的多部分邮件内容。
type Message struct {
	Subject string
	Text    string
	HTML    string
}

func cleanOneLine(s string) string {
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	return strings.TrimSpace(s)
}

func hasAny(s string, subs ...string) bool {
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

func safeURL(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return ""
	}
	return u.String()
}

// changeRequestURL 生成预填好的「申请变更信息」链接，字段 key 对应 update.yml 的 id。
// 取不到的值不带：站长自己补，链接照样能用。
func changeRequestURL(n Notice) string {
	q := url.Values{}
	q.Set("template", "update.yml")
	if name := cleanOneLine(n.Name); name != "" {
		q.Set("title", "申请变更："+name)
	}
	if u := safeURL(cleanOneLine(n.Link)); u != "" {
		q.Set("oldwebsite", u)
	}
	if n.SiteID > 0 {
		q.Set("siteid", strconv.Itoa(n.SiteID))
	}
	if n.Issue > 0 {
		q.Set("oldissue", "#"+strconv.Itoa(n.Issue))
	}
	return changeIssueURL + "?" + q.Encode()
}

// falsePositiveURL 生成预填好的误报反馈链接，字段 key 对应 site-false-positive.yml 的 id。
// 只预填巡查给出的事实；「实际情况」必须由站长自己写，不替他填。
func falsePositiveURL(n Notice) string {
	q := url.Values{}
	q.Set("template", "site-false-positive.yml")
	title := "[误报] "
	if name := cleanOneLine(n.Name); name != "" {
		title += name
	}
	q.Set("title", title)
	if u := safeURL(cleanOneLine(n.Link)); u != "" {
		q.Set("site", u)
	}
	if n.SiteID > 0 {
		q.Set("siteid", strconv.Itoa(n.SiteID))
	}
	if st := cleanOneLine(n.Status); st != "" {
		q.Set("reported", st)
	}
	if node := cleanOneLine(n.Node); node != "" {
		q.Set("node", node)
	}
	if ev := strings.TrimSpace(n.Reason); ev != "" {
		if r := []rune(ev); len(r) > maxEvidenceRunes {
			ev = string(r[:maxEvidenceRunes]) + "…（已截断）"
		}
		q.Set("evidence", ev)
	}
	return falsePositiveIssueURL + "?" + q.Encode()
}

// failureInfo 按实际判定与错误证据给出站长看得懂的说明和排查方向。
// 只输出最相关的 2~3 条建议，不贴通用模板。
func failureInfo(status, reason string) (string, []string) {
	st := strings.ToUpper(strings.TrimSpace(status))
	low := strings.ToLower(reason)
	code, codeErr := strconv.Atoi(st)
	if summary, tips, ok := waf.AdviceFor(reason); ok {
		return summary, tips
	}

	switch {
	case st == "LOST" || strings.Contains(low, "no entry"):
		summary := "页面中未找到开往入口。"
		if strings.Contains(low, "after render") {
			summary = "浏览器渲染完成后，页面中仍未找到开往入口。"
		} else if strings.Contains(low, "raw html") {
			summary = "页面中没有找到开往入口。"
		}
		return summary, []string{
			"确认首页（包括移动端）仍然保留开往入口 https://www.travellings.cn/go.html；",
			"检查近期是否更换主题、调整导航栏或改版，导致入口被移除；",
			"如果入口由 JavaScript 动态插入，请确认渲染完成后它仍在页面中，而不是位于 iframe 或 Shadow DOM 内。",
		}
	case codeErr == nil && code >= 400 && code <= 499:
		switch code {
		case 401, 403, 406, 429:
			return fmt.Sprintf("站点返回了 HTTP %d 响应，巡查时被拒绝或受到访问限制。", code), []string{
				"检查是否开启了 WAF、防盗链、访问频率限制，或首页需要登录/验证码才能访问；",
				"确认站点没有屏蔽巡查节点的访问，并适当放宽对正常读者的访问限制。",
			}
		case 404, 410:
			return fmt.Sprintf("站点返回了 HTTP %d 响应，巡查时未能找到页面。", code), []string{
				"确认首页地址是否变更、站点是否已迁移，或页面是否被删除；",
				"检查服务器的路由或重写规则是否正确。",
			}
		default:
			return fmt.Sprintf("站点返回了 HTTP %d 响应，巡查时无法正常访问。", code), []string{
				"检查服务器对该请求的访问限制、重写规则与权限配置；",
				"确认站点首页可以直接访问，没有被防火墙或 CDN 拦截。",
			}
		}
	case codeErr == nil && code >= 500 && code <= 599:
		return fmt.Sprintf("站点返回了 HTTP %d 响应（服务端错误）。", code), []string{
			"检查源站应用日志、服务进程与资源占用，确认源站能正常响应请求；",
			"如果使用了 CDN，请检查回源状态以及源站证书、端口配置（52x 错误通常与 CDN 回源或握手有关）。",
		}
	case hasAny(low, "no such host", "nxdomain", "dns error", "dns", "err_name_not_resolved", "err_name_resolution_failed"):
		return "域名无法解析，巡查节点无法连接到站点。", []string{
			"检查域名是否已过期，以及 DNS 的 A/AAAA/CNAME 记录是否指向当前站点服务器；",
			"确认域名服务器（NS）工作正常，解析结果在公网可以正常查询。",
		}
	case hasAny(low, "x509", "certificate", "tls", "err_cert_", "err_ssl_", "unsupported protocol"):
		return "HTTPS 证书或 TLS 握手异常，巡查节点无法安全连接站点。", []string{
			"检查 HTTPS 证书是否过期、证书链是否完整、证书域名是否与站点域名匹配；",
			"确认服务器已正确配置 TLS，并建议启用 HTTP 到 HTTPS 的跳转。",
		}
	case st == "TIMEOUT" || hasAny(low, "timeout", "timed out", "deadline", "exceeded"):
		return "在巡查的超时时间内，站点未能完成加载。", []string{
			"检查源站响应速度、服务器负载与 CDN 回源是否正常；",
			"排查页面中耗时过长的资源或阻塞脚本，尽量降低首屏加载时间（LCP 超过 8 秒可能被判定为不友好）；",
			"确认防火墙、WAF 或 CDN 没有对巡查节点的请求限速或拦截。",
		}
	case hasAny(low, "connection refused", "connection reset", "connection closed", "broken pipe", "unexpected eof", "eof", "refused", "err_connection_"):
		return "连接被拒绝或意外中断，巡查节点无法访问站点。", []string{
			"确认源站服务正在运行并监听对应端口；",
			"检查防火墙、安全组或 WAF 是否拦截了巡查节点的访问。",
		}
	default:
		return "访问站点时出现异常，本次巡查未能通过。", []string{
			"确认站点可以正常访问、HTTPS 证书有效，并且首页保留开往入口 https://www.travellings.cn/go.html；",
			"如果问题持续，请检查服务器与 CDN 日志，或将本邮件中的原始巡查记录发给维护组协助排查。",
		}
	}
}

// BuildEmail 生成站长提醒邮件：主题、纯文本与 HTML 双版本。
func BuildEmail(n Notice) Message {
	rawName := cleanOneLine(n.Name)
	link := cleanOneLine(n.Link)
	node := cleanOneLine(n.Node)
	if node == "" {
		node = "未知节点"
	}
	status := cleanOneLine(n.Status)
	if status == "" {
		status = "未通过"
	}
	reason := strings.TrimSpace(n.Reason)
	if reason == "" {
		reason = "（无）"
	}
	refail := n.Refail
	if refail < 0 {
		refail = 0
	}
	summary, tips := failureInfo(status, reason)

	subjectName := rawName
	if subjectName == "" {
		subjectName = link
	}
	if subjectName == "" {
		subjectName = "您的网站"
	}
	subject := fmt.Sprintf("[开往] 巡查提醒：您的网站「%s」已连续 %d 次未通过自动巡查", subjectName, refail)
	greeting := "您好："
	if rawName != "" {
		greeting = fmt.Sprintf("%s 的站长，您好：", rawName)
	}
	linkText := link
	if linkText == "" {
		linkText = "（未填写站点链接）"
	}
	rule := ruleText
	fpURL := falsePositiveURL(n)
	contact := fmt.Sprintf("如果这是误报，欢迎提交误报反馈：\n%s\n如果你已经修复了问题，也可以发邮件至 %s 告诉我们，或等待下一轮自动巡查。", fpURL, ContactAddress)
	changeURL := changeRequestURL(n)

	var text strings.Builder
	text.WriteString(greeting + "\n\n")
	fmt.Fprintf(&text, "开往的自动巡查发现，您的网站 %s 已连续 %d 次未能通过检查。最近一次巡查由「%s」节点完成，判定为 %s：%s\n\n", linkText, refail, node, status, summary)
	fmt.Fprintf(&text, "原始巡查记录：%s\n\n", reason)
	text.WriteString(rule + "\n\n")
	fmt.Fprintf(&text, "针对本次 %s，建议您优先检查：\n", status)
	for i, tip := range tips {
		fmt.Fprintf(&text, "%d. %s\n", i+1, tip)
	}
	text.WriteString("\n" + contact + "\n\n")
	text.WriteString("不想再通过邮件接收巡查提醒？可以提交一份「申请变更信息」：\n" + changeURL + "\n" + unsubscribeText + "\n")
	text.WriteString("\n开往维护组\n本邮件由系统自动发送，请勿直接回复。\n")

	esc := html.EscapeString
	var h strings.Builder
	h.WriteString("<!DOCTYPE html>\n<html lang=\"zh-CN\">\n<head><meta charset=\"utf-8\"><meta name=\"viewport\" content=\"width=device-width, initial-scale=1\"></head>\n")
	h.WriteString("<body style=\"margin:0;padding:0;background:#f5f5f5;\">\n")
	h.WriteString("<div style=\"max-width:600px;margin:0 auto;padding:24px 16px;font-family:-apple-system,BlinkMacSystemFont,'Segoe UI','PingFang SC','Microsoft YaHei',sans-serif;font-size:15px;line-height:1.75;color:#333;\">\n")
	h.WriteString("<div style=\"background:#ffffff;border-radius:8px;padding:28px 28px 20px;\">\n")
	fmt.Fprintf(&h, "<p style=\"margin:0 0 18px;\">%s</p>\n", esc(greeting))

	if u := safeURL(link); u != "" {
		fmt.Fprintf(&h, "<p style=\"margin:0 0 14px;\">开往的自动巡查发现，您的网站 <a href=\"%s\" style=\"color:#1677ff;word-break:break-all;\">%s</a> 已连续 <strong>%d</strong> 次未能通过检查。最近一次巡查由「%s」节点完成，判定为 <strong>%s</strong>：%s</p>\n", esc(u), esc(linkText), refail, esc(node), esc(status), esc(summary))
	} else {
		fmt.Fprintf(&h, "<p style=\"margin:0 0 14px;\">开往的自动巡查发现，您的网站 %s 已连续 <strong>%d</strong> 次未能通过检查。最近一次巡查由「%s」节点完成，判定为 <strong>%s</strong>：%s</p>\n", esc(linkText), refail, esc(node), esc(status), esc(summary))
	}
	fmt.Fprintf(&h, "<p style=\"margin:0 0 16px;padding:10px 12px;background:#f7f8fa;border-left:3px solid #d9d9d9;color:#666;font-size:13px;word-break:break-word;\">原始巡查记录：%s</p>\n", esc(reason))
	fmt.Fprintf(&h, "<p style=\"margin:0 0 14px;\">%s</p>\n", esc(rule))
	fmt.Fprintf(&h, "<p style=\"margin:0 0 8px;\">针对本次 %s，建议您优先检查：</p>\n<ul style=\"margin:0 0 16px;padding-left:22px;\">\n", esc(status))
	for _, tip := range tips {
		fmt.Fprintf(&h, "<li style=\"margin:0 0 6px;\">%s</li>\n", esc(tip))
	}
	h.WriteString("</ul>\n")
	fmt.Fprintf(&h, "<p style=\"margin:0 0 18px;\">如果这是误报，欢迎 <a href=\"%s\" style=\"color:#1677ff;\">提交误报反馈</a>；如果你已经修复了问题，也可以发邮件至 <a href=\"mailto:%s\" style=\"color:#1677ff;\">%s</a> 告诉我们，或等待下一轮自动巡查。</p>\n", esc(fpURL), ContactAddress, ContactAddress)
	fmt.Fprintf(&h, "<p style=\"margin:0 0 18px;\">不想再通过邮件接收巡查提醒？可以提交一份 <a href=\"%s\" style=\"color:#1677ff;\">申请变更信息</a>，%s</p>\n", esc(changeURL), esc(unsubscribeText))
	h.WriteString("<p style=\"margin:24px 0 0;color:#666;\">开往维护组</p>\n")
	h.WriteString("<p style=\"margin:4px 0 0;color:#999;font-size:12px;\">本邮件由系统自动发送，请勿直接回复。</p>\n")
	h.WriteString("</div>\n</div>\n</body>\n</html>\n")

	return Message{Subject: subject, Text: text.String(), HTML: h.String()}
}

// IssueComment 生成给站长 GitHub Issue 的 Markdown 提醒评论，内容与邮件同源同口径。
func IssueComment(n Notice) string {
	rawName := cleanOneLine(n.Name)
	link := cleanOneLine(n.Link)
	node := cleanOneLine(n.Node)
	if node == "" {
		node = "未知节点"
	}
	status := cleanOneLine(n.Status)
	if status == "" {
		status = "未通过"
	}
	reason := strings.TrimSpace(n.Reason)
	if reason == "" {
		reason = "（无）"
	}
	refail := n.Refail
	if refail < 0 {
		refail = 0
	}
	summary, tips := failureInfo(status, reason)
	greeting := "您好："
	if rawName != "" {
		greeting = fmt.Sprintf("%s 的站长，您好：", rawName)
	}
	linkText := link
	if linkText == "" {
		linkText = "（未填写站点链接）"
	} else if u := safeURL(linkText); u != "" {
		linkText = u
	}
	var b strings.Builder
	b.WriteString("### 开往自动巡查提醒\n\n")
	b.WriteString(greeting + "\n\n")
	fmt.Fprintf(&b, "开往的自动巡查发现，您的网站 %s 已连续 **%d** 次未能通过检查。最近一次巡查由「%s」节点完成，判定为 **%s**：%s\n\n", linkText, refail, node, status, summary)
	b.WriteString("原始巡查记录：\n\n")
	for _, line := range strings.Split(strings.ReplaceAll(reason, "\r\n", "\n"), "\n") {
		b.WriteString("    " + line + "\n")
	}
	b.WriteString("\n" + ruleText + "\n\n")
	fmt.Fprintf(&b, "针对本次 **%s**，建议您优先检查：\n\n", status)
	for _, tip := range tips {
		// Issue Markdown 中反引号内的 URL 不会被 autolink，避免紧随其后的「；」被吞进链接。
		tip = strings.ReplaceAll(tip, "https://www.travellings.cn/go.html", "`https://www.travellings.cn/go.html`")
		b.WriteString("- " + tip + "\n")
	}
	b.WriteString("\n如果这是误报，或者你已经修复了原网站的问题，欢迎直接在本 Issue 下回复，或发送邮件至 " + ContactAddress + "；也可以等待下一轮自动巡查（站点恢复后本单会自动关闭）。\n\n")
	b.WriteString("如果您是要更换网址、网站名称或修改通知联系方式，烦请前往提交 [申请变更信息](" + changeRequestURL(n) + ")，相关字段已为您预填。变更审核生效后，原巡查工单会自动收尾关闭，后续提醒以变更后的设置为准。\n\n")
	b.WriteString("开往维护组\n由自动巡查系统发布。\n")
	return b.String()
}

// RecoveryComment 生成站点恢复 RUN 后关闭巡查异常单时的 Markdown 评论。
func RecoveryComment(n Notice) string {
	rawName := cleanOneLine(n.Name)
	link := cleanOneLine(n.Link)
	greeting := "您好："
	if rawName != "" {
		greeting = fmt.Sprintf("%s 的站长，您好：", rawName)
	}
	linkText := link
	if linkText == "" {
		linkText = "（未填写站点链接）"
	} else if u := safeURL(linkText); u != "" {
		linkText = u
	}
	var b strings.Builder
	b.WriteString("### 开往自动巡查提醒：站点已恢复正常\n\n")
	b.WriteString(greeting + "\n\n")
	fmt.Fprintf(&b, "好消息，您的网站 %s 在最近一次自动巡查中重新通过了检查（判定为 RUN），连续未通过次数已清零，本次巡查异常提醒就此关闭。\n\n", linkText)
	b.WriteString("之后可以随时查看[开往成员列表](https://list.travellings.cn/)了解站点状态。\n\n")
	b.WriteString("开往维护组\n由自动巡查系统发布。\n")
	return b.String()
}

// RecoveryEmail 生成站点恢复后的邮件，和 Issue 恢复评论保持同一事实口径。
func RecoveryEmail(n Notice) Message {
	rawName := cleanOneLine(n.Name)
	link := cleanOneLine(n.Link)
	name := rawName
	if name == "" {
		name = "您的网站"
	}
	linkText := link
	if linkText == "" {
		linkText = "（未填写站点链接）"
	}
	subject := fmt.Sprintf("[开往] 站点恢复正常：%s", name)
	greeting := "您好："
	if rawName != "" {
		greeting = fmt.Sprintf("%s 的站长，您好：", rawName)
	}
	text := fmt.Sprintf("%s\n\n好消息，您的网站 %s 在最近一次自动巡查中重新通过了检查（判定为 RUN），连续未通过次数已清零，本次巡查异常提醒已关闭。\n\n之后可以随时查看开往成员列表（https://list.travellings.cn/）了解站点状态。\n\n开往维护组\n本邮件由系统自动发送，请勿直接回复。\n", greeting, linkText)
	esc := html.EscapeString
	htmlBody := fmt.Sprintf(`<!DOCTYPE html><html lang="zh-CN"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"></head><body style="margin:0;padding:0;background:#f5f5f5;"><div style="max-width:600px;margin:0 auto;padding:24px 16px;font-family:-apple-system,BlinkMacSystemFont,'Segoe UI','PingFang SC','Microsoft YaHei',sans-serif;font-size:15px;line-height:1.75;color:#333;"><div style="background:#fff;border-radius:8px;padding:28px;"><h1 style="font-size:22px;margin:0 0 20px;">站点恢复正常</h1><p>%s</p><p>好消息，您的网站 %s 在最近一次自动巡查中重新通过了检查（判定为 <strong>RUN</strong>），连续未通过次数已清零，本次巡查异常提醒已关闭。</p><p>之后可以随时查看<a href="https://list.travellings.cn/">开往成员列表</a>了解站点状态。</p><p style="margin-top:24px;color:#666;">开往维护组</p><p style="color:#999;font-size:12px;">本邮件由系统自动发送，请勿直接回复。</p></div></div></body></html>`, esc(greeting), esc(linkText))
	if u := safeURL(link); u != "" {
		text = strings.Replace(text, linkText, u, 1)
		htmlBody = strings.Replace(htmlBody, esc(linkText), fmt.Sprintf(`<a href="%s">%s</a>`, esc(u), esc(linkText)), 1)
	}
	return Message{Subject: subject, Text: text, HTML: htmlBody}
}

type smtpConfig struct {
	Host string
	Port string
	User string
	Pass string
	From string
}

func loadSMTPConfig() smtpConfig {
	port := strings.TrimSpace(os.Getenv("SMTP_PORT"))
	if port == "" {
		port = "587"
	}
	from := strings.TrimSpace(os.Getenv("SMTP_FROM"))
	if from == "" {
		from = DefaultFrom
	}
	return smtpConfig{
		Host: strings.TrimSpace(os.Getenv("SMTP_HOST")),
		Port: port,
		User: os.Getenv("SMTP_USER"),
		Pass: os.Getenv("SMTP_PASS"),
		From: from,
	}
}

func parseStrictAddress(s string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" || strings.ContainsAny(s, "\r\n") {
		return "", errors.New("邮箱地址为空或包含非法换行")
	}
	addr, err := netmail.ParseAddress(s)
	if err != nil {
		return "", err
	}
	if strings.ContainsAny(addr.Address, "\r\n") {
		return "", errors.New("邮箱地址包含非法换行")
	}
	return addr.Address, nil
}

func writeBase64Part(mw *multipart.Writer, contentType, content string) error {
	h := textproto.MIMEHeader{}
	h.Set("Content-Type", contentType)
	h.Set("Content-Transfer-Encoding", "base64")
	p, err := mw.CreatePart(h)
	if err != nil {
		return err
	}
	enc := base64.StdEncoding.EncodeToString([]byte(content))
	for len(enc) > 76 {
		if _, err := p.Write([]byte(enc[:76] + "\r\n")); err != nil {
			return err
		}
		enc = enc[76:]
	}
	_, err = p.Write([]byte(enc + "\r\n"))
	return err
}

func composeMessage(fromHeader, toAddr string, msg Message) ([]byte, error) {
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	if err := writeBase64Part(mw, "text/plain; charset=UTF-8", msg.Text); err != nil {
		return nil, err
	}
	if err := writeBase64Part(mw, "text/html; charset=UTF-8", msg.HTML); err != nil {
		return nil, err
	}
	if err := mw.Close(); err != nil {
		return nil, err
	}

	var out bytes.Buffer
	fmt.Fprintf(&out, "From: %s\r\n", fromHeader)
	fmt.Fprintf(&out, "To: <%s>\r\n", toAddr)
	fmt.Fprintf(&out, "Reply-To: <%s>\r\n", ContactAddress)
	fmt.Fprintf(&out, "Subject: %s\r\n", mime.BEncoding.Encode("UTF-8", msg.Subject))
	fmt.Fprintf(&out, "Date: %s\r\n", time.Now().Format(time.RFC1123Z))
	fmt.Fprintf(&out, "Message-ID: <%d@travellings.cn>\r\n", time.Now().UnixNano())
	out.WriteString("MIME-Version: 1.0\r\n")
	fmt.Fprintf(&out, "Content-Type: multipart/alternative; boundary=\"%s\"\r\n\r\n", mw.Boundary())
	out.Write(body.Bytes())
	return out.Bytes(), nil
}

type plainAuth struct {
	username string
	password string
}

func (a plainAuth) Start(server *smtp.ServerInfo) (string, []byte, error) {
	return "PLAIN", []byte("\x00" + a.username + "\x00" + a.password), nil
}

func (a plainAuth) Next(fromServer []byte, more bool) ([]byte, error) {
	if more {
		return nil, errors.New("SMTP 服务器返回了未预期的认证挑战")
	}
	return nil, nil
}

var sendMail = sendSMTP

func sendSMTP(ctx context.Context, cfg smtpConfig, fromAddr, toAddr string, msg []byte) error {
	hostPort := net.JoinHostPort(cfg.Host, cfg.Port)
	dialer := &net.Dialer{Timeout: 10 * time.Second}
	deadline, ok := ctx.Deadline()
	if !ok {
		deadline = time.Now().Add(30 * time.Second)
	}
	var (
		conn net.Conn
		err  error
	)
	if cfg.Port == "465" {
		conn, err = tls.DialWithDialer(dialer, "tcp", hostPort, &tls.Config{ServerName: cfg.Host, MinVersion: tls.VersionTLS12})
	} else {
		conn, err = dialer.DialContext(ctx, "tcp", hostPort)
	}
	if err != nil {
		return err
	}
	defer conn.Close()
	_ = conn.SetDeadline(deadline)

	c, err := smtp.NewClient(conn, cfg.Host)
	if err != nil {
		return err
	}
	defer c.Close()
	secure := cfg.Port == "465"
	if !secure {
		if ok, _ := c.Extension("STARTTLS"); ok {
			if err := c.StartTLS(&tls.Config{ServerName: cfg.Host, MinVersion: tls.VersionTLS12}); err != nil {
				return err
			}
			secure = true
		}
	}
	if cfg.User != "" {
		if !secure {
			return errors.New("SMTP 服务器未提供 TLS，拒绝明文发送认证信息")
		}
		if err := c.Auth(plainAuth{username: cfg.User, password: cfg.Pass}); err != nil {
			return err
		}
	}
	if err := c.Mail(fromAddr); err != nil {
		return err
	}
	if err := c.Rcpt(toAddr); err != nil {
		return err
	}
	w, err := c.Data()
	if err != nil {
		return err
	}
	if _, err := w.Write(msg); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	return c.Quit()
}

// SendEmail 发送一封站长提醒邮件。SMTP_HOST 未配置时静默跳过（返回 sent=false, err=nil），
// 收件人取 Notice.Email，From 默认 noreply@travellings.cn，Reply-To 为 contact@travellings.cn。
// EmailEnabled 报告邮件渠道是否已配置（SMTP_HOST 非空），供批量发送前统计实际渠道。
func EmailEnabled() bool { return strings.TrimSpace(os.Getenv("SMTP_HOST")) != "" }

func SendEmail(ctx context.Context, n Notice) (sent bool, err error) {
	return sendEmailMessage(ctx, n.Email, BuildEmail(n))
}

// SendRecoveryEmail 发送站点恢复邮件。未配置 SMTP 或邮箱为空时静默跳过。
func SendRecoveryEmail(ctx context.Context, n Notice) (sent bool, err error) {
	return sendEmailMessage(ctx, n.Email, RecoveryEmail(n))
}

func sendEmailMessage(ctx context.Context, email string, msg Message) (sent bool, err error) {
	cfg := loadSMTPConfig()
	if !EmailEnabled() {
		pkglog.Debug().Msg("未配置 SMTP_HOST，跳过邮件通知")
		return false, nil
	}
	toAddr, err := parseStrictAddress(email)
	if err != nil {
		return false, fmt.Errorf("收件人邮箱无效: %w", err)
	}
	fromParsed, err := netmail.ParseAddress(cfg.From)
	if err != nil {
		return false, fmt.Errorf("SMTP_FROM 无效: %w", err)
	}
	fromAddr := fromParsed.Address
	fromName := fromParsed.Name
	if fromName == "" {
		fromName = "开往自动巡查"
	}
	fromHeader := mime.BEncoding.Encode("UTF-8", fromName) + " <" + fromAddr + ">"
	raw, err := composeMessage(fromHeader, toAddr, msg)
	if err != nil {
		return false, err
	}
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := sendMail(cctx, cfg, fromAddr, toAddr, raw); err != nil {
		return false, err
	}
	pkglog.Info().Str("to", toAddr).Msg("站长邮件已发送")
	return true, nil
}
