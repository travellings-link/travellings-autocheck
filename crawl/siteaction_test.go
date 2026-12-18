package crawl

import (
	"strings"
	"testing"
)

func TestSiteActionForKnownHostOnly(t *testing.T) {
	act, ok := siteActionFor("https://blog.awaae001.top/")
	if !ok || !strings.Contains(act.script, "nav-terminal-trigger") || !strings.Contains(act.script, "window.open") {
		t.Fatalf("awaae 站点适配脚本未命中: ok=%v", ok)
	}
	daoAct, ok := siteActionFor("https://blog.dao.js.cn/")
	if !ok || !strings.Contains(daoAct.script, "cert-badges") || !strings.Contains(daoAct.script, "dispatchEvent(new Event('toggle'))") {
		t.Fatalf("dao.js.cn 站点适配脚本未命中: ok=%v", ok)
	}
	if daoAct.timeout.Seconds() < 15 {
		t.Fatalf("dao.js.cn 异步徽章拉取需要更长超时, got %v", daoAct.timeout)
	}
	if _, ok := siteActionFor("https://example.com/"); ok {
		t.Fatal("未配置的站点不应执行交互适配")
	}
	ecylt, ok := siteActionFor("https://www.ecylt.top/")
	if !ok || !strings.Contains(ecylt.script, "travellings") {
		t.Fatalf("ecylt 站点适配脚本未命中: ok=%v", ok)
	}
	y2k, ok := siteActionFor("https://y2k.numb.tech/")
	if !ok || !strings.Contains(y2k.script, "desktop-icon") {
		t.Fatalf("y2k 站点适配脚本未命中: ok=%v", ok)
	}
	sudown, ok := siteActionFor("https://sutdown.github.io/")
	if !ok || !strings.Contains(sudown.script, "/travelling/") {
		t.Fatalf("sutdown 站点适配脚本未命中: ok=%v", ok)
	}
}

func TestGenericWindowOpenAction(t *testing.T) {
	if !strings.Contains(genericWindowOpenAction, "window.open") || !strings.Contains(genericWindowOpenAction, "开往") || !strings.Contains(genericWindowOpenAction, "travelling") {
		t.Fatal("通用 window.open 适配脚本缺少关键匹配逻辑")
	}
	if !strings.Contains(genericWindowOpenAction, "onclick") || !strings.Contains(genericWindowOpenAction, "data-url") {
		t.Fatal("通用适配脚本应提取 onclick/data-url 属性里的跳转 URL")
	}
	if !strings.Contains(genericWindowOpenAction, "[href]") {
		t.Fatal("通用适配脚本应提取任意元素的 href 属性（兼容 mdui-button-icon 等自定义元素）")
	}
	if !strings.Contains(genericWindowOpenAction, "data-travel-url") || !strings.Contains(genericWindowOpenAction, "atob") {
		t.Fatal("通用适配脚本应支持 data-travel-url 与 data-url Base64")
	}
	if !strings.Contains(genericScriptScanAction, "travellings") || !strings.Contains(genericScriptScanAction, "document.scripts") {
		t.Fatal("通用脚本扫描兜底缺少同源脚本提取逻辑")
	}
}

func TestAppendUniqueLinks(t *testing.T) {
	got := appendUniqueLinks([]string{"https://www.travellings.cn/go"}, " https://www.travellings.cn/go ", "", "https://example.com/")
	if len(got) != 2 || got[0] != "https://www.travellings.cn/go" || got[1] != "https://example.com/" {
		t.Fatalf("去重/trim 结果不对: %v", got)
	}
}
