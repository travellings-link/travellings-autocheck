package report

import (
	"context"
	"fmt"
	"strings"

	"travellings-bot-go/db"
	"travellings-bot-go/internal/maintainer"
	"travellings-bot-go/internal/notice"
	"travellings-bot-go/pipeline"

	"github.com/rs/zerolog"
	"gorm.io/gorm"
)

// pkglog 由 SetLogger 注入（对齐 pipeline/crawl/feishu 模式）。
var pkglog = zerolog.Nop()

// SetLogger 让调用方把配置好的 logger 传进来。
func SetLogger(l zerolog.Logger) { pkglog = l }

// siteNotifyPerRoundLimit 是一轮内逐站发送站长提醒的条数上限（按实际发出的
// 邮件 + Issue 评论总数计）。超过阈值说明不是个别站点到期，可能是本轮批量
// 失败或数据异常；此时逐站发信/评论会打扰大量站长，改为只开一张系统异常单。
// 阈值与 IGNORE 逐站开单的 ignorePerRoundLimit 保持一致。
const siteNotifyPerRoundLimit = 20

// 发送/告警接点做成包级变量，测试可替换，避免真实 SMTP/GitHub 网络依赖。
var (
	sendEmailFunc         = notice.SendEmail
	sendRecoveryEmailFunc = notice.SendRecoveryEmail
	newSiteNotifierFunc   = maintainer.NewSiteNotifierFromEnv
	alertSystemFunc       = maintainer.Alert
	maintainerConfigFunc  = maintainer.FromEnv
	emailEnabledFunc      = notice.EmailEnabled
)

// Finalize 执行轮末「占比闸门→写回」共享逻辑（MS_TASK §5：bot run 与 master 各调一次，
// 不复制实现）。调用前提：非中断、cfg.Write 已开、d 非 nil——这些判断留在调用方，
// 因为两侧语义来源不同（run 是 ^C 信号，master 是无中断批处理）。
// 返回 (written, err)：闸门丢弃 = (false, nil)；写库出错 = (false, err)，
// 由调用方上抛/记录——保持与抽取前 runOnce 完全的控制流语义（写库失败仍走错误路径）。
// 日志措辞与抽取前的 runOnce 尾段逐字一致，保证运维口径不变。
// 返回的 pct 供调用方判断是否要发「合格率过低」告警——闸门判完就把数丢在这里，
// 调用方再算一遍就成了两份实现。
func Finalize(d *gorm.DB, verdicts []pipeline.Verdict, minPct float64) (written bool, pct float64, err error) {
	ups := Updates(verdicts)
	pct, count := db.RunStats(ups)
	pkglog.Info().Float64("run_pct", pct).Int("sites", count).Msg("RUN 占比")
	if pct < minPct {
		pkglog.Warn().Float64("min_pct", minPct).Msg("低于阈值，本轮结果丢弃不写库")
		return false, pct, nil
	}
	if err := Write(d, verdicts); err != nil {
		return false, pct, err
	}
	return true, pct, nil
}

// Write 直接写回（不判占比闸门）——--limit 调试/灰度轮的旁路用，
// bot run 与 master 共用同一实现。日志措辞与抽取前 runOnce 一致。
func Write(d *gorm.DB, verdicts []pipeline.Verdict) error {
	ups := Updates(verdicts)
	targets, recovered, err := db.WriteVerdicts(d, ups)
	if err != nil {
		return err
	}
	pkglog.Info().Int("sites", len(ups)).Msg("已写回")
	notifySites(targets)
	notifyRecovered(recovered)
	return nil
}

// notifyRecovered 在站点恢复 RUN 后给站长 Issue 收尾：追加恢复评论并关闭巡查异常单。
// 只处理仍 open 且带「巡查异常」标签的 Issue（见 CloseRecovered），失败只记日志。
func notifyRecovered(rs []db.RecoveredTarget) {
	if len(rs) == 0 {
		return
	}
	commenter, err := newSiteNotifierFunc()
	if err != nil {
		pkglog.Error().Err(err).Msg("初始化站长 Issue 通知失败")
		commenter = nil
	}
	// 邮件渠道不依赖 GitHub App；Issue 初始化失败不能阻断恢复邮件。
	if commenter == nil {
		pkglog.Debug().Msg("GitHub App 不可用，仅跳过恢复 Issue 收尾")
	}
	for _, r := range rs {
		n := notice.Notice{SiteID: r.SiteID, Name: r.Name, Link: r.Link, Issue: r.Issue}
		if strings.TrimSpace(r.Email) != "" {
			n.Email = r.Email
			if sent, err := sendRecoveryEmailFunc(context.Background(), n); err != nil {
				pkglog.Error().Err(err).Int("site_id", r.SiteID).Msg("站长恢复邮件发送失败")
			} else if sent {
				pkglog.Info().Int("site_id", r.SiteID).Msg("站长恢复邮件已发送")
			}
		}
		if commenter != nil && r.Issue > 0 {
			ok, err := commenter.CloseRecovered(context.Background(), r.Issue, notice.RecoveryComment(n))
			if err != nil {
				pkglog.Error().Err(err).Int("site_id", r.SiteID).Int("issue", r.Issue).Msg("站长恢复 Issue 通知发送失败")
			} else if ok {
				pkglog.Info().Int("site_id", r.SiteID).Int("issue", r.Issue).Msg("站长 Issue 已恢复并关闭")
			}
		}
	}
}

// notifySites 按站长在 webs.issue / webs.email 中选择的渠道发送提醒：
// 单有哪个就发哪个，两者都有就双发；某一渠道失败只记日志，不影响写库结果和其他渠道。
func notifySites(targets []db.NotifyTarget) {
	if len(targets) == 0 {
		return
	}
	commenter, cerr := newSiteNotifierFunc()
	if cerr != nil {
		pkglog.Error().Err(cerr).Msg("初始化站长 Issue 通知失败")
		commenter = nil
	}
	emailOn := emailEnabledFunc()
	emailN, issueN := 0, 0
	for _, t := range targets {
		if emailOn && strings.TrimSpace(t.Email) != "" {
			emailN++
		}
		if commenter != nil && t.Issue > 0 {
			issueN++
		}
	}
	total := emailN + issueN
	if total > siteNotifyPerRoundLimit {
		pkglog.Warn().Int("targets", len(targets)).Int("emails", emailN).
			Int("issues", issueN).Int("limit", siteNotifyPerRoundLimit).
			Msg("站长提醒过多，跳过逐站发送并上报系统异常")
		if err := alertNotifyFlood(targets, emailN, issueN, total); err != nil {
			pkglog.Error().Err(err).Msg("站长提醒过多，系统异常单发送失败")
		}
		return
	}
	for _, t := range targets {
		n := notice.Notice{
			SiteID: t.SiteID, Name: t.Name, Link: t.Link, Email: t.Email, Issue: t.Issue,
			Refail: t.Refail, Status: t.Status, Reason: t.Reason, Node: t.Node,
		}
		if emailOn && strings.TrimSpace(t.Email) != "" {
			sent, err := sendEmailFunc(context.Background(), n)
			if err != nil {
				pkglog.Error().Err(err).Int("site_id", t.SiteID).Int("refail", t.Refail).Msg("站长邮件通知发送失败")
			} else if sent {
				pkglog.Info().Int("site_id", t.SiteID).Int("refail", t.Refail).Msg("站长邮件通知已发送")
			}
		}
		if t.Issue > 0 {
			if commenter == nil {
				continue
			}
			// 人工接管（open 且无「自动巡查」）的 Issue 不评论、不重开、不改标签；
			// 读不到状态时同样不干预，宁可漏一条提醒也不打扰人工跟进。
			auto, err := commenter.AutoControlled(context.Background(), t.Issue)
			if err != nil {
				pkglog.Error().Err(err).Int("site_id", t.SiteID).Int("issue", t.Issue).Msg("读取站长 Issue 状态失败，跳过 Issue 提醒")
				continue
			}
			if !auto {
				pkglog.Info().Int("site_id", t.SiteID).Int("issue", t.Issue).Msg("站长 Issue 已由人工接管，跳过 Issue 提醒")
				continue
			}
			if err := commenter.Comment(context.Background(), t.Issue, notice.IssueComment(n)); err != nil {
				pkglog.Error().Err(err).Int("site_id", t.SiteID).Int("issue", t.Issue).Msg("站长 Issue 回复发送失败")
			} else {
				pkglog.Info().Int("site_id", t.SiteID).Int("issue", t.Issue).Msg("站长 Issue 回复已发送")
				// 提醒评论已发出：把已关闭的站长 Issue 重新打开，回到 Open 列表等待处理。
				// 失败只记日志，不影响已经发出的评论和其他站点通知。
				if err := commenter.Reopen(context.Background(), t.Issue); err != nil {
					pkglog.Error().Err(err).Int("site_id", t.SiteID).Int("issue", t.Issue).Msg("站长 Issue 重新打开失败")
				} else {
					pkglog.Info().Int("site_id", t.SiteID).Int("issue", t.Issue).Msg("站长 Issue 已重新打开")
				}
				// 打上巡查异常与自动巡查：后者表示本单由程序控制，人工去掉它即视为接管。
				// 失败只记日志，不影响已发出的评论。
				if err := commenter.AddLabel(context.Background(), t.Issue, maintainer.PatrolAlertLabel, maintainer.AutoPatrolLabel); err != nil {
					pkglog.Error().Err(err).Int("site_id", t.SiteID).Int("issue", t.Issue).Msg("站长 Issue 打标签失败")
				} else {
					pkglog.Info().Int("site_id", t.SiteID).Int("issue", t.Issue).Msg("站长 Issue 已打标签")
				}
			}
		}
	}
}

// alertNotifyFlood 复用维护者系统异常单：同一 Kind 在 open 期间只留一张，
// 后续再超限就往原单追加评论，避免故障持续期间每天刷出新单。
func alertNotifyFlood(targets []db.NotifyTarget, emails, issues, total int) error {
	cfg := maintainerConfigFunc()
	if cfg.AppID == "" || cfg.PrivateKey == "" || cfg.InstallationID == "" {
		return fmt.Errorf("未配置 GITHUB_APP_*，无法开系统异常单")
	}
	sample := make([]string, 0, 5)
	for _, t := range targets {
		if len(sample) >= 5 {
			break
		}
		sample = append(sample, fmt.Sprintf("#%d", t.SiteID))
	}
	summary := fmt.Sprintf("本轮站长提醒共 %d 条（邮件 %d、Issue 评论 %d），超过阈值 %d 条；已跳过逐站发送，避免批量打扰站长。",
		total, emails, issues, siteNotifyPerRoundLimit)
	if len(sample) > 0 {
		summary += "\n\n样例站点：" + strings.Join(sample, "、")
	}
	return alertSystemFunc(context.Background(), cfg, maintainer.SystemAlert{
		Kind: "site-notify-flood", Title: "站长提醒过多", Summary: summary,
	})
}

// FinishRound 是轮末写库的完整决策：--limit 轮跳过占比闸门直写（调试/灰度语义），
// 全量轮走 Finalize。bot run 与 bot master 各调一次，旁路逻辑不再两份（D1）。
// 日志措辞与抽取前 runOnce 逐字一致。
// --limit 轮跳过闸门，返回的 pct 是 0：那种轮次不适用合格率语义，调用方不该据此告警。
func FinishRound(d *gorm.DB, verdicts []pipeline.Verdict, minPct float64, limit int) (written bool, pct float64, err error) {
	if limit > 0 {
		pkglog.Info().Int("limit", limit).Msg("--limit 生效，跳过占比闸门")
		if err := Write(d, verdicts); err != nil {
			return false, 0, err
		}
		return true, 0, nil
	}
	return Finalize(d, verdicts, minPct)
}
