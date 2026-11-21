package maintainer

// 本轮整体异常（系统异常）的出口。与逐站的「低置信度」是两个层次：
//   - 低置信度：某个站点的结果存疑，按站开单，人去核对那个站；
//   - 系统异常：整轮判定不可信（不可信条数爆量 / 合格率没到阈值），
//     人该去查机器而不是查站点。
//
// 同一个 Kind 在 open 期间只会有一张单，后续再触发就往里留言——
// 否则一次故障持续几天，就是每天一张新单，等于把要看的信号刷没了。

import (
	"context"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"travellings-bot-go/pipeline"
)

// SystemAlert 描述一次轮末级别的异常。
type SystemAlert struct {
	Kind    string             // 去重锚点：同一 Kind 复用同一张 open 单
	Title   string             // 人读的短标题，接在「[巡查] 系统异常」之后
	Summary string             // 一段话说清发生了什么
	Sample  []pipeline.Verdict // 少量样例站点，帮人快速判断是不是集中在某类站
}

// systemMarker 是系统异常单的标题锚点。带尾部的空格同理：防前缀互相吃掉。
func systemMarker(kind string) string {
	return titlePrefix + " 系统异常 · " + kind + " "
}

// Alert 开单或留言。失败只返回错误，由调用方记日志——告警发不出去不该推翻巡查结论。
func Alert(ctx context.Context, cfg Config, a SystemAlert) error {
	c, err := newClient(cfg)
	if err != nil {
		return fmt.Errorf("初始化 GitHub 客户端: %w", err)
	}
	num, err := c.findOpenByMarker(ctx, systemMarker(a.Kind))
	if err != nil {
		return fmt.Errorf("查找既有系统异常单: %w", err)
	}
	if num > 0 {
		if err := c.post(ctx, "/repos/"+cfg.repo()+"/issues/"+strconv.Itoa(num)+"/comments",
			map[string]any{"body": systemBody(a, false)}, nil); err != nil {
			return fmt.Errorf("系统异常留言到 #%d: %w", num, err)
		}
		pkglog.Info().Int("issue", num).Str("kind", a.Kind).Msg("系统异常已追加到既有 Issue")
		return nil
	}

	var res struct {
		Number int `json:"number"`
	}
	body := map[string]any{
		"title":     systemMarker(a.Kind) + a.Title,
		"body":      systemBody(a, true),
		"assignees": []string{cfg.Maintainer},
		"labels":    []string{labelSystemError},
	}
	err = c.post(ctx, "/repos/"+cfg.repo()+"/issues", body, &res)
	if err != nil && isAssignFailure(err) {
		// 与逐站开单同一套降级：维护者不是协作者时 GitHub 会 422 拒整单，
		// 丢告警比丢指派糟得多，所以去掉 assignees/labels 重开。
		pkglog.Warn().Err(err).Str("maintainer", cfg.Maintainer).
			Msg("系统异常单的指派或标签被拒，改为不带 assignees/labels 开单")
		delete(body, "assignees")
		delete(body, "labels")
		err = c.post(ctx, "/repos/"+cfg.repo()+"/issues", body, &res)
	}
	if err != nil {
		return fmt.Errorf("开系统异常单: %w", err)
	}
	pkglog.Warn().Int("issue", res.Number).Str("kind", a.Kind).Msg("已开系统异常 Issue")
	return nil
}

// findOpenByMarker 在 open 的巡查 Issue 里按标题锚点找单号，找不到返回 0。
// 单独实现而不复用 openIssues：那边按站点 ID 建索引，系统异常单没有站点 ID。
func (c *client) findOpenByMarker(ctx context.Context, marker string) (int, error) {
	v := url.Values{}
	v.Set("q", "repo:"+c.cfg.repo()+" is:issue is:open in:title 巡查")
	v.Set("per_page", "100")
	var res struct {
		Items []struct {
			Number int    `json:"number"`
			Title  string `json:"title"`
		} `json:"items"`
	}
	if err := c.get(ctx, "/search/issues?"+v.Encode(), &res); err != nil {
		return 0, err
	}
	for _, it := range res.Items {
		if strings.HasPrefix(it.Title, marker) {
			return it.Number, nil
		}
	}
	return 0, nil
}

func systemBody(a SystemAlert, created bool) string {
	var b strings.Builder
	if created {
		b.WriteString("本轮巡查出现**系统异常**。\n\n")
	} else {
		b.WriteString("本轮巡查**再次**出现系统异常。\n\n")
	}
	b.WriteString("| 项 | 值 |\n| --- | --- |\n")
	fmt.Fprintf(&b, "| 类型 | %s |\n", cell(a.Title))
	fmt.Fprintf(&b, "| 时间 | %s |\n", time.Now().Format("2006-01-02 15:04 MST"))
	b.WriteString("\n" + a.Summary + "\n")
	if len(a.Sample) > 0 {
		b.WriteString("\n样例站点：\n\n")
		b.WriteString("| 站点 | ID | 不可信原因 |\n| --- | --- | --- |\n")
		for _, v := range a.Sample {
			fmt.Fprintf(&b, "| %s | %d | %s |\n", cell(displayName(v)), v.SiteID, cell(reasonText(v)))
		}
	}
	return b.String()
}
