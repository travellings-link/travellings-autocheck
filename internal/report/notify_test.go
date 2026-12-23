package report

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"travellings-bot-go/db"
	"travellings-bot-go/internal/maintainer"
	"travellings-bot-go/internal/notice"
)

func stubNotifySends(t *testing.T) (sentEmails *int, alerts *[]maintainer.SystemAlert) {
	t.Helper()
	oldSend, oldRecoverySend, oldNew := sendEmailFunc, sendRecoveryEmailFunc, newSiteNotifierFunc
	oldAlert, oldCfg, oldEmail := alertSystemFunc, maintainerConfigFunc, emailEnabledFunc
	t.Cleanup(func() {
		sendEmailFunc, sendRecoveryEmailFunc, newSiteNotifierFunc = oldSend, oldRecoverySend, oldNew
		alertSystemFunc, maintainerConfigFunc, emailEnabledFunc = oldAlert, oldCfg, oldEmail
	})
	n := 0
	var got []maintainer.SystemAlert
	sendEmailFunc = func(context.Context, notice.Notice) (bool, error) {
		n++
		return true, nil
	}
	newSiteNotifierFunc = func() (*maintainer.SiteNotifier, error) {
		return new(maintainer.SiteNotifier), nil
	}
	alertSystemFunc = func(_ context.Context, _ maintainer.Config, a maintainer.SystemAlert) error {
		got = append(got, a)
		return nil
	}
	maintainerConfigFunc = func() maintainer.Config {
		return maintainer.Config{AppID: "id", PrivateKey: "key", InstallationID: "inst", Maintainer: "m"}
	}
	emailEnabledFunc = func() bool { return true }
	return &n, &got
}

func TestNotifyRecoveredSendsEmailWithoutGitHubApp(t *testing.T) {
	oldSend, oldNew := sendRecoveryEmailFunc, newSiteNotifierFunc
	t.Cleanup(func() { sendRecoveryEmailFunc, newSiteNotifierFunc = oldSend, oldNew })
	newSiteNotifierFunc = func() (*maintainer.SiteNotifier, error) { return nil, nil }
	var got []notice.Notice
	sendRecoveryEmailFunc = func(_ context.Context, n notice.Notice) (bool, error) {
		got = append(got, n)
		return true, nil
	}
	notifyRecovered([]db.RecoveredTarget{{SiteID: 7, Name: "email only", Link: "https://example.com", Email: "owner@example.com"}})
	if len(got) != 1 || got[0].Email != "owner@example.com" || got[0].SiteID != 7 {
		t.Fatalf("email-only 恢复目标应收到一封恢复邮件：%+v", got)
	}
}

func TestNotifyRecoveredKeepsEmailWhenGitHubInitFails(t *testing.T) {
	oldSend, oldNew := sendRecoveryEmailFunc, newSiteNotifierFunc
	t.Cleanup(func() { sendRecoveryEmailFunc, newSiteNotifierFunc = oldSend, oldNew })
	newSiteNotifierFunc = func() (*maintainer.SiteNotifier, error) { return nil, fmt.Errorf("GitHub unavailable") }
	calls := 0
	sendRecoveryEmailFunc = func(_ context.Context, n notice.Notice) (bool, error) {
		calls++
		if n.Email != "owner@example.com" {
			t.Fatalf("错误收件人: %q", n.Email)
		}
		return true, nil
	}
	notifyRecovered([]db.RecoveredTarget{{SiteID: 8, Email: "owner@example.com"}})
	if calls != 1 {
		t.Fatalf("GitHub App 初始化失败不应阻断邮件，calls=%d", calls)
	}
}

func notifyTargets(n int, withEmail, withIssue bool) []db.NotifyTarget {
	out := make([]db.NotifyTarget, 0, n)
	for i := 1; i <= n; i++ {
		t := db.NotifyTarget{SiteID: i, Name: fmt.Sprintf("n%d", i), Link: "https://example.com", Refail: 3, Status: "LOST", Reason: "no entry"}
		if withEmail {
			t.Email = fmt.Sprintf("u%d@example.com", i)
		}
		if withIssue {
			t.Issue = 1000 + i
		}
		out = append(out, t)
	}
	return out
}

// 11 个站各双渠道 = 22 条实际发送，超过阈值 20：逐站发送全部跳过，只开一张系统异常单。
func TestNotifySitesFloodSkipsIndividualAndAlerts(t *testing.T) {
	sent, alerts := stubNotifySends(t)
	notifySites(notifyTargets(11, true, true))
	if *sent != 0 {
		t.Fatalf("超限时不得逐站发邮件, got %d", *sent)
	}
	if len(*alerts) != 1 {
		t.Fatalf("超限应上报一次系统异常单, got %d", len(*alerts))
	}
	a := (*alerts)[0]
	if a.Kind != "site-notify-flood" || a.Title != "站长提醒过多" {
		t.Fatalf("系统异常单类型/标题不对: %+v", a)
	}
	for _, want := range []string{"22", "邮件 11", "Issue 评论 11", "超过阈值 20", "#1"} {
		if !strings.Contains(a.Summary, want) {
			t.Fatalf("Summary 缺 %q: %s", want, a.Summary)
		}
	}
}

// 恰好 20 条（10 个站双渠道）未超阈值：正常逐站发送，不触发系统异常。
func TestNotifySitesAtLimitStillSends(t *testing.T) {
	sent, alerts := stubNotifySends(t)
	notifySites(notifyTargets(10, true, true))
	if *sent != 10 {
		t.Fatalf("阈值内应逐站发 10 封邮件, got %d", *sent)
	}
	if len(*alerts) != 0 {
		t.Fatalf("未超阈值不应开系统异常单, got %d", len(*alerts))
	}
}

// 仅邮件渠道：21 封也超阈值，同样只开系统异常单。
func TestNotifySitesEmailOnlyFlood(t *testing.T) {
	sent, alerts := stubNotifySends(t)
	notifySites(notifyTargets(21, true, false))
	if *sent != 0 || len(*alerts) != 1 {
		t.Fatalf("21 封邮件应跳过逐站发送并告警: sent=%d alerts=%d", *sent, len(*alerts))
	}
	if !strings.Contains((*alerts)[0].Summary, "邮件 21") {
		t.Fatalf("Summary 应注明邮件 21: %s", (*alerts)[0].Summary)
	}
}

// 人工接管（open 且无「自动巡查」）的站长 Issue：只发邮件，不评论、不重开、不改标签。
// 已关闭的 Issue 则由程序接手：评论、重开并打上巡查异常与自动巡查。
func TestNotifySitesRespectsManualTakeover(t *testing.T) {
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, _ := x509.MarshalPKCS8PrivateKey(k)
	pemStr := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
	var mu sync.Mutex
	states := map[string]string{"501": `{"state":"open","labels":[{"name":"巡查异常"},{"name":"待回应"}]}`, "502": `{"state":"closed","labels":[]}`}
	var writes []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if strings.HasSuffix(r.URL.Path, "/access_tokens") {
			fmt.Fprint(w, `{"token":"t","expires_at":"2099-01-01T00:00:00Z"}`)
			return
		}
		parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/repos/travellings-link/travellings/issues/"), "/")
		if r.Method == http.MethodGet && len(parts) == 1 {
			fmt.Fprint(w, states[parts[0]])
			return
		}
		writes = append(writes, r.Method+" "+strings.Join(parts, "/"))
		fmt.Fprint(w, `{}`)
	}))
	defer srv.Close()
	defer maintainer.SetAPIBaseForTest(srv.URL)()
	t.Setenv("GITHUB_APP_ID", "123")
	t.Setenv("GITHUB_APP_PRIVATE_KEY", pemStr)
	t.Setenv("GITHUB_APP_INSTALLATION_ID", "42")
	t.Setenv("GITHUB_SITE_REPO", "")
	oldSend, oldNew, oldEmail := sendEmailFunc, newSiteNotifierFunc, emailEnabledFunc
	t.Cleanup(func() { sendEmailFunc, newSiteNotifierFunc, emailEnabledFunc = oldSend, oldNew, oldEmail })
	newSiteNotifierFunc = maintainer.NewSiteNotifierFromEnv
	emailEnabledFunc = func() bool { return true }
	emails := 0
	sendEmailFunc = func(context.Context, notice.Notice) (bool, error) { emails++; return true, nil }
	notifySites([]db.NotifyTarget{
		{SiteID: 1, Name: "manual", Link: "https://a.example", Email: "a@example.com", Issue: 501, Refail: 3, Status: "LOST"},
		{SiteID: 2, Name: "auto", Link: "https://b.example", Issue: 502, Refail: 3, Status: "LOST"},
	})
	if emails != 1 {
		t.Errorf("人工接管不影响邮件渠道，应发 1 封，得到 %d", emails)
	}
	for _, w := range writes {
		if strings.Contains(w, "501") {
			t.Errorf("人工接管的 Issue 不应被写入: %s", w)
		}
	}
	want := []string{"POST 502/comments", "PATCH 502", "POST 502/labels"}
	if strings.Join(writes, ",") != strings.Join(want, ",") {
		t.Errorf("已关闭 Issue 应依次评论、重开、打标签，得到 %v", writes)
	}
}
