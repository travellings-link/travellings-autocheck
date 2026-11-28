package check

// 渲染阶段失败的归类：这一小块逻辑曾被抄在五处（pipeline 的 evalRendered 与
// retry 分支、worker 的 judgeBrowser、check 子命令、ci 子命令），任何一处口径
// 改动漏掉其余几处，就会出现"同一个站不同命令给不同结论"的假象——#281 那次
// 恰恰是这类分裂的产物。所以收敛到这里，只此一份。
const (
	// EvidenceNavTimeout 前缀：站点侧失败（预算内没加载完）。
	EvidenceNavTimeout = "nav timeout: "
	// EvidenceInfraErr 前缀：我方工具链故障。
	EvidenceInfraErr = "infra js-leg: "
)

// RenderFailure 是渲染失败的责任归属与对外语汇。
//
// NavTimeout 与 InfraErr 恰有一个非空：
//   - NavTimeout：站点正常但不给力（页面太重/服务端太慢）→ 不写库，提示调预算
//   - InfraErr：CDP 连不上/浏览器崩溃 → 不写库，提示查工具链
//
// 两者都不写库，但报告措辞必须区分，否则运维会照着"工具链故障"去查 CDP，
// 查半天发现 CDP 好好的。
type RenderFailure struct {
	Verdict    Verdict
	Evidence   string
	NavTimeout string
	InfraErr   string
}

// RenderFailureFrom 按**调用方已经判定的归属**构造结果，不再重新猜。
//
// 有些路径（单机管线的 Renderer→Judge）在更早的一环就把「站点超时」与
// 「工具链故障」分开了，字段里带着结论。这类调用方必须用本函数——若拿
// ClassifyRenderError 再按关键词判一遍，反而会把已经判对的归属抹掉
// （例如 InfraErr="navigation exceeded 30000ms deadline" 会被误当成站点超时，
// 于是写库环节的跳过标记丢失）。实测被 TestInfraTimeoutYieldsTimeoutVerdict 抓到。
//
// navTimeout 与 infraErr 恰有一个非空；都为空返回零值。
func RenderFailureFrom(navTimeout, infraErr string) RenderFailure {
	switch {
	case navTimeout != "":
		return RenderFailure{Verdict: Timeout, Evidence: EvidenceNavTimeout + navTimeout, NavTimeout: navTimeout}
	case infraErr != "":
		v := Evaluate(Page{FetchErr: infraErr}, JS)
		return RenderFailure{Verdict: v.Verdict, Evidence: EvidenceInfraErr + infraErr, InfraErr: infraErr}
	}
	return RenderFailure{}
}

// ClassifyRenderError 把 crawl.Rendered 返回的错误归类——用于**还没判过归属**的
// 调用方（check / ci 子命令、worker 的渲染腿）。空串返回零值。
func ClassifyRenderError(errMsg string) RenderFailure {
	if IsSiteNavTimeout(errMsg) {
		return RenderFailure{
			Verdict:    Timeout,
			Evidence:   EvidenceNavTimeout + errMsg,
			NavTimeout: errMsg,
		}
	}
	// 语汇仍交给 Evaluate 判（超时→TIMEOUT、其余→ERROR），与线上状态串一致。
	v := Evaluate(Page{FetchErr: errMsg}, JS)
	return RenderFailure{
		Verdict:  v.Verdict,
		Evidence: EvidenceInfraErr + errMsg,
		InfraErr: errMsg,
	}
}
