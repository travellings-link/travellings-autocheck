package check

import "testing"

// 渲染失败的责任归属只有这一份实现，四个调用方共用。这里把它两条分支钉住：
// 站点超时与工具链故障都不写库，但语汇必须不同——否则运维会照着
// "工具链故障"去查 CDP，查半天发现 CDP 好好的。
func TestClassifyRenderError(t *testing.T) {
	navTimeout := []string{
		"navigate: context deadline exceeded",
		"navigate: operation timed out",
		"navigate: net::ERR_NAME_NOT_RESOLVED",
		"navigate: tls: failed to verify certificate",
	}
	for _, msg := range navTimeout {
		f := ClassifyRenderError(msg)
		if f.NavTimeout == "" || f.InfraErr != "" {
			t.Errorf("%q 应归为站点侧：NavTimeout=%q InfraErr=%q", msg, f.NavTimeout, f.InfraErr)
		}
		if f.Verdict != Timeout {
			t.Errorf("%q 应判 TIMEOUT，实际 %v", msg, f.Verdict)
		}
		if f.Evidence != EvidenceNavTimeout+msg {
			t.Errorf("%q 证据前缀不对：%q", msg, f.Evidence)
		}
	}

	infra := []string{
		"attach cdp: dial tcp 127.0.0.1:9222: connect: connection refused",
		"executor doesn't exist",
		"target closed",
		"browser closed",
		"websocket: close 1006",
	}
	for _, msg := range infra {
		f := ClassifyRenderError(msg)
		if f.InfraErr == "" || f.NavTimeout != "" {
			t.Errorf("%q 应归为工具链：NavTimeout=%q InfraErr=%q", msg, f.NavTimeout, f.InfraErr)
		}
		if f.Evidence != EvidenceInfraErr+msg {
			t.Errorf("%q 证据前缀不对：%q", msg, f.Evidence)
		}
	}
}
