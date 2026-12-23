package maintainer

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"travellings-bot-go/check"
	"travellings-bot-go/pipeline"
)

const testKeyPEMHead = "PRIVATE KEY"

// testKey 生成一把临时 RSA 私钥并编码成 PEM：真签 JWT 才证明认证链路成立。
func testKey(t *testing.T) string {
	t.Helper()
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("生成测试私钥: %v", err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(k)
	if err != nil {
		t.Fatalf("编码 PKCS#8: %v", err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: testKeyPEMHead, Bytes: der}))
}

// pushAll 是测试的统一入口：起 Pusher、灌入所有终判、Close 等冲刷完。
// 生产路径正是这样用的——master 逐条 Push，退出前 Close 保证最后几条不丢。
func pushAll(t *testing.T, cfg Config, vs []pipeline.Verdict) {
	t.Helper()
	p := NewPusher(context.Background(), cfg)
	for _, v := range vs {
		p.Push(v)
	}
	p.Close()
}

// 未配置（尤其缺主要维护者）必须一个请求都不发——跳过不是失败，巡查照常。
func TestSkipWhenNotConfigured(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatalf("未配置却发了请求: %s %s", r.Method, r.URL.Path)
	}))
	defer srv.Close()
	oldBase := apiBase
	apiBase = srv.URL
	defer func() { apiBase = oldBase }()

	vs := []pipeline.Verdict{{SiteID: 1, Status: check.Error, InfraErr: "attach cdp"}}
	for _, cfg := range []Config{
		{},
		{AppID: "1", PrivateKey: "x", InstallationID: "2"},        // 缺 Maintainer
		{Maintainer: "who", PrivateKey: "x", InstallationID: "2"}, // 缺 AppID
	} {
		pushAll(t, cfg, vs) // 不应 panic，也不应发请求
	}
}

// 端到端：签 JWT 换 token → 搜 open Issue → 已存在则留言、不存在则开单。
func TestPushCommentsExistingAndCreatesMissing(t *testing.T) {
	pemStr := testKey(t)
	var mu sync.Mutex
	var created []map[string]any
	var comments []string
	var searched bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case strings.HasSuffix(r.URL.Path, "/access_tokens"):
			if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
				t.Errorf("换 token 必须带 App JWT，得到 %q", r.Header.Get("Authorization"))
			}
			fmt.Fprint(w, "{\"token\":\"inst-token\",\"expires_at\":\"2099-01-01T00:00:00Z\"}")
		case r.URL.Path == "/search/issues":
			searched = true
			if got := r.URL.Query().Get("q"); !strings.Contains(got, "is:open") {
				t.Errorf("搜索条件必须限定 open，得到 %q", got)
			}
			// 8 号站已有 open 单；顺带塞一个标题里恰好出现 #8 但前缀不是锚点的干扰项。
			fmt.Fprint(w, "{\"items\":[{\"number\":77,\"title\":\"[巡查] #8 ex8 结果不可信\"},{\"number\":88,\"title\":\"修复 #8 的问题\"}]}")
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/issues/77/comments"):
			var body struct {
				Body string `json:"body"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			comments = append(comments, body.Body)
			fmt.Fprint(w, "{\"id\":1}")
		case r.Method == http.MethodPost && r.URL.Path == "/repos/owner/repo/issues":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			created = append(created, body)
			fmt.Fprint(w, "{\"number\":99}")
		default:
			t.Errorf("未预期的请求: %s %s", r.Method, r.URL.Path)
		}
	}))
	defer srv.Close()
	oldBase := apiBase
	apiBase = srv.URL
	defer func() { apiBase = oldBase }()

	cfg := Config{AppID: "123", PrivateKey: pemStr, InstallationID: "42", Repo: "owner/repo", Maintainer: "alice"}
	pushAll(t, cfg, []pipeline.Verdict{
		{SiteID: 8, Name: "ex8", URL: "https://ex8.example", Status: check.Error, Stage: check.JS, InfraErr: "attach cdp: connection refused", Evidence: "attach cdp: connection refused"},
		{SiteID: 9, Name: "ex9", URL: "https://ex9.example", Status: check.Timeout, NavTimeout: "nav timeout", Evidence: "nav timeout after 30s"},
		{SiteID: 10, Name: "ok", URL: "https://ok.example", Status: check.Run}, // 可信，不该出现在 Issue 里
	})

	if !searched {
		t.Fatal("必须先搜 open Issue 才能决定开单还是留言")
	}
	if len(comments) != 1 {
		t.Fatalf("应只有 1 条留言，得到 %d", len(comments))
	}
	// 留言必须带全排查要素：站点、ID、不可信原因。
	for _, want := range []string{"ex8", "8", "工具链故障", "attach cdp"} {
		if !strings.Contains(comments[0], want) {
			t.Fatalf("留言缺 %q: %s", want, comments[0])
		}
	}
	if len(created) != 1 {
		t.Fatalf("应只新建 1 条 Issue，得到 %d", len(created))
	}
	title, _ := created[0]["title"].(string)
	if !strings.Contains(title, "#9") {
		t.Fatalf("新 Issue 标题须含站点 ID #9，得到 %q", title)
	}
	body, _ := created[0]["body"].(string)
	for _, want := range []string{"ex9", "站点导航超时", "nav timeout"} {
		if !strings.Contains(body, want) {
			t.Fatalf("新 Issue 正文缺 %q: %s", want, body)
		}
	}
	// 新建必须打上「低置信度」标签，否则列表里筛不出来。
	if labels, _ := created[0]["labels"].([]any); len(labels) != 1 || labels[0] != labelLowConfidence {
		t.Fatalf("新 Issue 必须带 %q 标签，得到 %v", labelLowConfidence, created[0]["labels"])
	}
	// 指派走 API 字段，正文不 @人：@ 是噪声，assignees 才能追踪归属。
	if assignees, _ := created[0]["assignees"].([]any); len(assignees) != 1 || assignees[0] != "alice" {
		t.Fatalf("新 Issue 必须指派给主要维护者，得到 %v", created[0]["assignees"])
	}
	if strings.Contains(body, "@alice") {
		t.Fatal("正文不该 @主要维护者（指派已由 assignees 完成）")
	}
	// 可信站点不许进 Issue。
	if strings.Contains(title, "#10") || strings.Contains(body, "ok.example") {
		t.Fatal("可信站点不该出现在 Issue 里")
	}
}

// 站长 Issue 通知：复用 GITHUB_APP_*（不要求 GITHUB_MAINTAINER），默认评论到 travellings 仓库。
func TestSiteNotifierCommentsExistingIssue(t *testing.T) {
	pemStr := testKey(t)
	var mu sync.Mutex
	var gotPath, gotAuth, gotBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case strings.HasSuffix(r.URL.Path, "/access_tokens"):
			fmt.Fprint(w, "{\"token\":\"site-token\",\"expires_at\":\"2099-01-01T00:00:00Z\"}")
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/comments"):
			gotPath = r.URL.Path
			gotAuth = r.Header.Get("Authorization")
			var body struct {
				Body string `json:"body"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			gotBody = body.Body
			fmt.Fprint(w, "{\"id\":1}")
		default:
			t.Errorf("未预期的请求: %s %s", r.Method, r.URL.Path)
		}
	}))
	defer srv.Close()
	oldBase := apiBase
	apiBase = srv.URL
	defer func() { apiBase = oldBase }()
	t.Setenv("GITHUB_APP_ID", "123")
	t.Setenv("GITHUB_APP_PRIVATE_KEY", pemStr)
	t.Setenv("GITHUB_APP_INSTALLATION_ID", "42")
	t.Setenv("GITHUB_SITE_REPO", "")
	n, err := NewSiteNotifierFromEnv()
	if err != nil || n == nil {
		t.Fatalf("NewSiteNotifierFromEnv: n=%v err=%v", n, err)
	}
	if err := n.Comment(context.Background(), 987, "巡查提醒正文"); err != nil {
		t.Fatalf("Comment: %v", err)
	}
	if gotPath != "/repos/travellings-link/travellings/issues/987/comments" {
		t.Errorf("评论应发到站长 Issue，得到路径 %q", gotPath)
	}
	if gotAuth != "Bearer site-token" || gotBody != "巡查提醒正文" {
		t.Errorf("评论请求不对: auth=%q body=%q", gotAuth, gotBody)
	}
	if err := n.Comment(context.Background(), 0, "x"); err == nil {
		t.Error("无效 Issue 编号应报错")
	}
}

func TestSiteNotifierSkipsWhenNotConfigured(t *testing.T) {
	t.Setenv("GITHUB_APP_ID", "")
	t.Setenv("GITHUB_APP_PRIVATE_KEY", "")
	t.Setenv("GITHUB_APP_INSTALLATION_ID", "")
	n, err := NewSiteNotifierFromEnv()
	if err != nil || n != nil {
		t.Fatalf("未配置应返回 nil, nil: n=%v err=%v", n, err)
	}
}

// autocheck 在已关闭的站长 Issue 下发出巡查提醒后，要 PATCH state=open 重新打开它。
func TestSiteNotifierReopensIssue(t *testing.T) {
	pemStr := testKey(t)
	var mu sync.Mutex
	var patchPath, patchState string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case strings.HasSuffix(r.URL.Path, "/access_tokens"):
			fmt.Fprint(w, `{"token":"site-token","expires_at":"2099-01-01T00:00:00Z"}`)
		case r.Method == http.MethodPatch && strings.HasSuffix(r.URL.Path, "/issues/987"):
			patchPath = r.URL.Path
			var body struct {
				State string `json:"state"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			patchState = body.State
			fmt.Fprint(w, `{"number":987,"state":"open"}`)
		default:
			t.Errorf("未预期的请求: %s %s", r.Method, r.URL.Path)
		}
	}))
	defer srv.Close()
	oldBase := apiBase
	apiBase = srv.URL
	defer func() { apiBase = oldBase }()
	t.Setenv("GITHUB_APP_ID", "123")
	t.Setenv("GITHUB_APP_PRIVATE_KEY", pemStr)
	t.Setenv("GITHUB_APP_INSTALLATION_ID", "42")
	t.Setenv("GITHUB_SITE_REPO", "")
	n, err := NewSiteNotifierFromEnv()
	if err != nil || n == nil {
		t.Fatalf("NewSiteNotifierFromEnv: n=%v err=%v", n, err)
	}
	if err := n.Reopen(context.Background(), 987); err != nil {
		t.Fatalf("Reopen: %v", err)
	}
	if patchPath != "/repos/travellings-link/travellings/issues/987" || patchState != "open" {
		t.Fatalf("reopen 请求不对: path=%q state=%q", patchPath, patchState)
	}
	if err := n.Reopen(context.Background(), 0); err == nil {
		t.Error("无效 Issue 编号应报错")
	}
}

// 巡查提醒 reopen 后要追加「巡查异常」标签：走 POST /labels（追加，不覆盖已有标签）。
func TestSiteNotifierAddsPatrolLabel(t *testing.T) {
	pemStr := testKey(t)
	var mu sync.Mutex
	var gotMethod, gotPath string
	var gotLabels []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case strings.HasSuffix(r.URL.Path, "/access_tokens"):
			fmt.Fprint(w, `{"token":"site-token","expires_at":"2099-01-01T00:00:00Z"}`)
		case strings.HasSuffix(r.URL.Path, "/issues/987/labels"):
			gotMethod, gotPath = r.Method, r.URL.Path
			var body struct {
				Labels []string `json:"labels"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			gotLabels = body.Labels
			fmt.Fprint(w, `[{"name":"巡查异常"}]`)
		default:
			t.Errorf("未预期的请求: %s %s", r.Method, r.URL.Path)
		}
	}))
	defer srv.Close()
	oldBase := apiBase
	apiBase = srv.URL
	defer func() { apiBase = oldBase }()
	t.Setenv("GITHUB_APP_ID", "123")
	t.Setenv("GITHUB_APP_PRIVATE_KEY", pemStr)
	t.Setenv("GITHUB_APP_INSTALLATION_ID", "42")
	t.Setenv("GITHUB_SITE_REPO", "")
	n, err := NewSiteNotifierFromEnv()
	if err != nil || n == nil {
		t.Fatalf("NewSiteNotifierFromEnv: n=%v err=%v", n, err)
	}
	if err := n.AddLabel(context.Background(), 987, PatrolAlertLabel); err != nil {
		t.Fatalf("AddLabel: %v", err)
	}
	if gotMethod != http.MethodPost || gotPath != "/repos/travellings-link/travellings/issues/987/labels" {
		t.Fatalf("应 POST 追加标签，实际 %s %s", gotMethod, gotPath)
	}
	if len(gotLabels) != 1 || gotLabels[0] != "巡查异常" {
		t.Fatalf("标签不对: %v", gotLabels)
	}
	if err := n.AddLabel(context.Background(), 0, PatrolAlertLabel); err == nil {
		t.Error("无效 Issue 编号应报错")
	}
	if err := n.AddLabel(context.Background(), 987, " "); err == nil {
		t.Error("空标签应报错")
	}
}

// 超过阈值就不再逐站开单：改为一张「系统异常」。
//
// 阈值存在的理由是信号质量：一轮几十条 IGNORE 说明管线坏了，逐站开单会把仓库
// 刷成一片、把真正要看的那条淹没。这里钉死边界——超一条就切换模式。
func TestPushOverLimitSendsSystemAlert(t *testing.T) {
	pemStr := testKey(t)
	var mu sync.Mutex
	newN := 0
	var title, body string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case strings.HasSuffix(r.URL.Path, "/access_tokens"):
			fmt.Fprint(w, "{\"token\":\"t\",\"expires_at\":\"2099-01-01T00:00:00Z\"}")
		case r.URL.Path == "/search/issues":
			fmt.Fprint(w, "{\"items\":[]}")
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/issues"):
			newN++
			var req map[string]any
			_ = json.NewDecoder(r.Body).Decode(&req)
			title, _ = req["title"].(string)
			body, _ = req["body"].(string)
			if labels, _ := req["labels"].([]any); len(labels) != 1 || labels[0] != labelSystemError {
				t.Errorf("系统异常单必须打「%s」标签，得到 %v", labelSystemError, req["labels"])
			}
			fmt.Fprintf(w, "{\"number\":%d}", newN)
		default:
			t.Errorf("未预期的请求: %s %s", r.Method, r.URL.Path)
		}
	}))
	defer srv.Close()
	oldBase := apiBase
	apiBase = srv.URL
	defer func() { apiBase = oldBase }()

	const n = ignorePerRoundLimit + 1
	vs := make([]pipeline.Verdict, 0, n)
	for i := 0; i < n; i++ {
		vs = append(vs, pipeline.Verdict{SiteID: i + 1, Name: "x", URL: "https://x", Status: check.Error, InfraErr: "attach cdp"})
	}
	cfg := Config{AppID: "1", PrivateKey: pemStr, InstallationID: "42", Repo: "owner/repo", Maintainer: "alice"}
	pushAll(t, cfg, vs)

	if newN != 1 {
		t.Fatalf("超过阈值应只开 1 张系统异常单，实际开了 %d 张", newN)
	}
	if !strings.Contains(title, "系统异常") {
		t.Fatalf("超限时开出的单必须标明系统异常，得到 %q", title)
	}
	if !strings.Contains(body, "超过阈值") {
		t.Fatalf("正文要说清是爆量而非个别站点，得到 %q", body)
	}
}

// 阈值以内仍然逐站开单：这是「个别站点存疑」的正常工作模式，不能被阈值误伤。
func TestPushWithinLimitOpensPerSite(t *testing.T) {
	pemStr := testKey(t)
	var mu sync.Mutex
	newN := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case strings.HasSuffix(r.URL.Path, "/access_tokens"):
			fmt.Fprint(w, "{\"token\":\"t\",\"expires_at\":\"2099-01-01T00:00:00Z\"}")
		case r.URL.Path == "/search/issues":
			fmt.Fprint(w, "{\"items\":[]}")
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/issues"):
			newN++
			fmt.Fprintf(w, "{\"number\":%d}", newN)
		default:
			t.Errorf("未预期的请求: %s %s", r.Method, r.URL.Path)
		}
	}))
	defer srv.Close()
	oldBase := apiBase
	apiBase = srv.URL
	defer func() { apiBase = oldBase }()

	vs := make([]pipeline.Verdict, 0, ignorePerRoundLimit)
	for i := 0; i < ignorePerRoundLimit; i++ {
		vs = append(vs, pipeline.Verdict{SiteID: i + 1, Name: "x", URL: "https://x", Status: check.Error, InfraErr: "attach cdp"})
	}
	cfg := Config{AppID: "1", PrivateKey: pemStr, InstallationID: "42", Repo: "owner/repo", Maintainer: "alice"}
	pushAll(t, cfg, vs)
	// 恰好等于阈值：仍属「个别站点存疑」，必须逐站开单。
	if newN != ignorePerRoundLimit {
		t.Fatalf("恰好 %d 条（不超阈值）应逐站开单，实际开了 %d 张", ignorePerRoundLimit, newN)
	}
}

// 维护者不是仓库协作者时 GitHub 回 422：不能因此丢单，降级为不指派重开。
func TestCreateFallsBackWhenAssignRejected(t *testing.T) {
	pemStr := testKey(t)
	var mu sync.Mutex
	var attempts []map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case strings.HasSuffix(r.URL.Path, "/access_tokens"):
			fmt.Fprint(w, "{\"token\":\"t\",\"expires_at\":\"2099-01-01T00:00:00Z\"}")
		case r.URL.Path == "/search/issues":
			fmt.Fprint(w, "{\"items\":[]}")
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/issues"):
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			attempts = append(attempts, body)
			if _, has := body["assignees"]; has {
				w.WriteHeader(http.StatusUnprocessableEntity)
				fmt.Fprint(w, "{\"message\":\"Validation Failed\",\"errors\":[{\"field\":\"assignees\"}]}")
				return
			}
			fmt.Fprint(w, "{\"number\":7}")
		default:
			t.Errorf("未预期的请求: %s %s", r.Method, r.URL.Path)
		}
	}))
	defer srv.Close()
	oldBase := apiBase
	apiBase = srv.URL
	defer func() { apiBase = oldBase }()

	cfg := Config{AppID: "1", PrivateKey: pemStr, InstallationID: "42", Repo: "owner/repo", Maintainer: "not-a-collaborator"}
	pushAll(t, cfg, []pipeline.Verdict{{SiteID: 3, Name: "ex3", URL: "https://ex3", Status: check.Error, InfraErr: "attach cdp"}})

	if len(attempts) != 2 {
		t.Fatalf("应重试一次（指派被拒后降级重开），得到 %d 次请求", len(attempts))
	}
	for _, k := range []string{"assignees", "labels"} {
		if _, has := attempts[1][k]; has {
			t.Fatalf("降级重开必须去掉 %s", k)
		}
	}
}

// 私钥既接受 PEM 内容，也接受文件路径。
func TestLoadKeyFromPathAndContent(t *testing.T) {
	pemStr := testKey(t)
	if _, err := loadKey(pemStr); err != nil {
		t.Fatalf("PEM 内容应被接受: %v", err)
	}
	if _, err := loadKey("/nonexistent/key.pem"); err == nil {
		t.Fatal("不存在的路径必须报错")
	}
	if _, err := loadKey("not a pem"); err == nil {
		t.Fatal("非 PEM 必须报错")
	}
}

// 恢复收尾只在 Issue 仍 open 且带「自动巡查」（程序控制）时执行：评论 → 关单 → 移除巡查异常与自动巡查；
// 已关闭、或 open 但无「自动巡查」（人工接管）的 Issue 一律不动。
func TestSiteNotifierCloseRecovered(t *testing.T) {
	pemStr := testKey(t)
	var mu sync.Mutex
	state, labeled, auto := "open", true, true
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case strings.HasSuffix(r.URL.Path, "/access_tokens"):
			fmt.Fprint(w, `{"token":"site-token","expires_at":"2099-01-01T00:00:00Z"}`)
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/issues/987"):
			names := []string{`{"name":"待回应"}`}
			if labeled {
				names = append(names, `{"name":"巡查异常"}`)
			}
			if auto {
				names = append(names, `{"name":"自动巡查"}`)
			}
			fmt.Fprintf(w, `{"state":%q,"labels":[%s]}`, state, strings.Join(names, ","))
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/issues/987/comments"):
			var body struct {
				Body string `json:"body"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if !strings.Contains(body.Body, "已恢复正常") {
				t.Errorf("恢复评论内容不对: %s", body.Body)
			}
			calls = append(calls, "comment")
			fmt.Fprint(w, `{"id":1}`)
		case r.Method == http.MethodPatch && strings.HasSuffix(r.URL.Path, "/issues/987"):
			var body struct {
				State string `json:"state"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			state = body.State
			calls = append(calls, "close"+body.State)
			fmt.Fprint(w, `{"state":"closed"}`)
		case r.Method == http.MethodDelete && strings.HasSuffix(r.URL.Path, "/issues/987/labels/巡查异常"):
			labeled = false
			calls = append(calls, "unlabel")
		case r.Method == http.MethodDelete && strings.HasSuffix(r.URL.Path, "/issues/987/labels/自动巡查"):
			auto = false
			calls = append(calls, "unauto")
		default:
			t.Errorf("未预期的请求: %s %s", r.Method, r.URL.Path)
		}
	}))
	defer srv.Close()
	oldBase := apiBase
	apiBase = srv.URL
	defer func() { apiBase = oldBase }()
	t.Setenv("GITHUB_APP_ID", "123")
	t.Setenv("GITHUB_APP_PRIVATE_KEY", pemStr)
	t.Setenv("GITHUB_APP_INSTALLATION_ID", "42")
	t.Setenv("GITHUB_SITE_REPO", "")
	n, err := NewSiteNotifierFromEnv()
	if err != nil || n == nil {
		t.Fatalf("NewSiteNotifierFromEnv: n=%v err=%v", n, err)
	}
	ok, err := n.CloseRecovered(context.Background(), 987, "已恢复正常")
	if err != nil || !ok {
		t.Fatalf("首次收尾应执行: ok=%v err=%v", ok, err)
	}
	if strings.Join(calls, ",") != "comment,closeclosed,unlabel,unauto" {
		t.Fatalf("动作顺序不对: %v", calls)
	}
	// 已关闭：再调用不产生任何请求。
	calls = nil
	if ok, _ := n.CloseRecovered(context.Background(), 987, "已恢复正常"); ok || len(calls) != 0 {
		t.Errorf("已关闭的 Issue 不应再动: ok=%v calls=%v", ok, calls)
	}
	// open 但没有任何巡查标签（例如站长自己的申请单）：不关。
	state, labeled, auto, calls = "open", false, false, nil
	if ok, _ := n.CloseRecovered(context.Background(), 987, "已恢复正常"); ok || len(calls) != 0 {
		t.Errorf("不带自动巡查标签的 Issue 不应关闭: ok=%v calls=%v", ok, calls)
	}
	// open 且带巡查异常、但「自动巡查」已被人工去掉：视为人工接管，不评论不关闭不改标签。
	state, labeled, auto, calls = "open", true, false, nil
	if ok, _ := n.CloseRecovered(context.Background(), 987, "已恢复正常"); ok || len(calls) != 0 {
		t.Errorf("人工接管的 Issue 不应被程序收尾: ok=%v calls=%v", ok, calls)
	}
}

// 提醒前的控制权判断：已关闭由程序接手；open 只有带「自动巡查」才归程序，否则人工接管。
func TestSiteNotifierAutoControlled(t *testing.T) {
	pemStr := testKey(t)
	var mu sync.Mutex
	state, labels := "open", `[]`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case strings.HasSuffix(r.URL.Path, "/access_tokens"):
			fmt.Fprint(w, `{"token":"site-token","expires_at":"2099-01-01T00:00:00Z"}`)
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/issues/987"):
			fmt.Fprintf(w, `{"state":%q,"labels":%s}`, state, labels)
		default:
			t.Errorf("控制权判断只应 GET Issue，收到 %s %s", r.Method, r.URL.Path)
		}
	}))
	defer srv.Close()
	oldBase := apiBase
	apiBase = srv.URL
	defer func() { apiBase = oldBase }()
	t.Setenv("GITHUB_APP_ID", "123")
	t.Setenv("GITHUB_APP_PRIVATE_KEY", pemStr)
	t.Setenv("GITHUB_APP_INSTALLATION_ID", "42")
	t.Setenv("GITHUB_SITE_REPO", "")
	n, err := NewSiteNotifierFromEnv()
	if err != nil || n == nil {
		t.Fatalf("NewSiteNotifierFromEnv: n=%v err=%v", n, err)
	}
	for _, c := range []struct {
		state, labels string
		want          bool
	}{
		{"closed", `[]`, true},
		{"closed", `[{"name":"巡查异常"}]`, true},
		{"open", `[{"name":"自动巡查"},{"name":"巡查异常"}]`, true},
		{"open", `[{"name":"巡查异常"},{"name":"待回应"}]`, false},
		{"open", `[]`, false},
	} {
		mu.Lock()
		state, labels = c.state, c.labels
		mu.Unlock()
		got, err := n.AutoControlled(context.Background(), 987)
		if err != nil || got != c.want {
			t.Errorf("state=%s labels=%s: got=%v err=%v want=%v", c.state, c.labels, got, err, c.want)
		}
	}
	if _, err := n.AutoControlled(context.Background(), 0); err == nil {
		t.Error("无效 Issue 编号应报错")
	}
}
