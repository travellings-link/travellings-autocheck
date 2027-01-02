package db

import (
	"errors"
	"os"
	"strings"
	"time"

	"github.com/glebarez/sqlite"
	"gorm.io/driver/mysql"
	"gorm.io/gorm"
)

// Config 是 DB 连接配置。字段对齐 .env（生产用 MySQL，本地用 SQLite）。
type Config struct {
	Driver     string // "sqlite" | "mysql"
	DSN        string
	SQLitePath string // Driver=sqlite 时用
}

func open(cfg Config) (*gorm.DB, error) {
	switch cfg.Driver {
	case "sqlite":
		return gorm.Open(sqlite.Open(cfg.SQLitePath), &gorm.Config{})
	case "mysql":
		return gorm.Open(mysql.Open(cfg.DSN), &gorm.Config{})
	default:
		return nil, errors.New("未知 driver: " + cfg.Driver)
	}
}

// Web 对齐 webs 表（成员站 + 巡查状态）。name/link/tag 是成员元数据，本包只读不写。
type Web struct {
	ID           int     `gorm:"column:id;primaryKey"`
	Status       string  `gorm:"column:status"`
	Name         string  `gorm:"column:name"`
	Link         string  `gorm:"column:link"`
	Email        *string `gorm:"column:email"`
	Issue        *int    `gorm:"column:issue"`
	Refail       int     `gorm:"column:refail"`
	Tag          *string `gorm:"column:tag"`
	FailedReason *string `gorm:"column:failedReason"`
	// lastManualCheck 列故意不声明字段：30 天豁免在 SQL WHERE 里完成，Go 侧从不读它的值。
	// 一旦声明 *time.Time，mysql 驱动在 DSN 未开 parseTime 时会把 DATETIME 当 []uint8 返回、
	// 整行扫描直接报错（2026-11-02 线上实测：unsupported Scan ... into *time.Time）。
}

// TableName 固定 webs 表（gorm 默认会把 Web 复数成 webs，但显式写出防歧义）。
func (Web) TableName() string { return "webs" }

// ListSites 取待巡清单：按 30 天豁免过滤（线上口径契约）。
// WAIT 是人工挂起态，直接跳过巡查，不进入派发清单。
func ListSites(db *gorm.DB, now time.Time) ([]Web, error) {
	cutoff := now.Add(-30 * 24 * time.Hour)
	var ws []Web
	err := db.Where(
		"lastManualCheck IS NULL OR lastManualCheck < ?",
		cutoff,
	).Where("status IS NULL OR status <> ?", statusWait).Find(&ws).Error
	return ws, err
}

// Open 从环境/参数构造。供 cmd 调用。
func Open(driver, sqlitePath, mysqlDSN string) (*gorm.DB, error) {
	if driver == "" {
		driver = os.Getenv("DB_DRIVER")
	}
	if driver == "sqlite" {
		if sqlitePath == "" {
			sqlitePath = os.Getenv("SQLITE_PATH")
		}
		if sqlitePath == "" {
			sqlitePath = "gorm.db"
		}
		return open(Config{Driver: "sqlite", SQLitePath: sqlitePath})
	}
	// MySQL
	if mysqlDSN == "" {
		mysqlDSN = os.Getenv("DB_DSN")
	}
	if mysqlDSN == "" {
		return nil, errors.New("mysql 需要 DB_DSN 或 --dsn")
	}
	return open(Config{Driver: "mysql", DSN: mysqlDSN})
}

// VerdictUpdate 是待写回的一条判定。
type VerdictUpdate struct {
	SiteID int
	Status string
	Reason string
	// DefaultGoEntry 表示命中的入口是默认跳转页 go.html（由 check.IsDefaultGoEntry
	// 从证据里判定）。只有它为真才补 go 标签——RUN 只代表找到了入口，
	// 入口有 10 种，用 train/go-by-clouds 的站点不该被打上 go。
	DefaultGoEntry bool
	// Node 是产出该判定的巡查节点名，用于站长通知里说明是哪台节点查到的。
	Node string
}

// NotifyTarget 是本轮写库后需要给站长发提醒的站点快照。
// 只在 refail 实际递增到 3 的正倍数、且站长至少选择了一个联系渠道时返回。
// 渠道语义与上游一致：issue / email 哪列为空就不走哪条渠道，两者都有则双发。
type NotifyTarget struct {
	SiteID int
	Name   string
	Link   string
	Email  string
	Issue  int
	Refail int
	Status string
	Reason string
	Node   string
}

// RecoveredTarget 是本轮从连续失败恢复到 RUN 的站点快照：只有原本 refail>=3（已触发过
// 异常提醒）且站长登记了邮件或 Issue 渠道的站点才会返回，用于恢复收尾通知。
type RecoveredTarget struct {
	SiteID int
	Issue  int
	Email  string
	Name   string
	Link   string
}

// refailNext 计算 webs.refail（连续自动巡查失败次数）的新值。
// 口径：原状态 WAIT（人工挂起）永远保持原值，哪怕新判定是 RUN；
// 否则判 RUN 归零，判 IGNORE 保持原值，其余状态一律 +1。
// changed=false 表示这一次不该动这一列。
//
// 判定必须用**旧状态**，所以调用方先读旧值再调这里：GORM 用 map 拼 UPDATE，
// 列顺序随机，SQL 里再引用 status 有可能读到同一语句刚赋进去的新值。
func refailNext(oldStatus, newStatus string) (any, bool) {
	switch {
	case oldStatus == statusWait:
		return nil, false
	case newStatus == statusRun:
		return 0, true
	case newStatus == statusIgnore:
		return nil, false
	default:
		return gorm.Expr("refail + 1"), true
	}
}

// WriteVerdicts 批量写回 webs。动 status/failedReason/lastManualCheck/refail，
// 命中默认跳转页 go.html 时补上 go 标签。
//
// tag 的特殊性：name/link/tag 属成员元数据，原则上只读；唯独 go 是「这个站挂了
// 默认跳转页」的事实凭证，由巡查结果本身得出——机器扫到了入口却不记这个标签，
// 随机巡查的 tag=go 筛选就会永远漏掉它。所以只做「追加 go」，不覆盖、不删除
// 任何既有标签。
//
// WAIT 不变量：旧状态已是 WAIT 的站点整行跳过自动更新，连 failedReason/tag/lastManualCheck 都不动；
// SQL 里再保留一层 status='WAIT' 永远不改的保护。
func WriteVerdicts(db *gorm.DB, updates []VerdictUpdate) ([]NotifyTarget, []RecoveredTarget, error) {
	if len(updates) == 0 {
		return nil, nil, nil
	}
	var targets []NotifyTarget
	var recovered []RecoveredTarget
	err := db.Transaction(func(tx *gorm.DB) error {
		// 旧值批量预读：refail 要按「原本的状态」判定，tag 的 go 追加也要看旧值。
		// 一轮上千个站点，逐条 SELECT 会把写库变成上千次往返。
		ids := make([]int, 0, len(updates))
		for _, u := range updates {
			ids = append(ids, u.SiteID)
		}
		var olds []Web
		if err := tx.Select("id", "tag", "status", "refail", "issue", "email", "name", "link").Where("id IN ?", ids).Find(&olds).Error; err != nil {
			return err
		}
		oldByID := make(map[int]Web, len(olds))
		for _, w := range olds {
			oldByID[w.ID] = w
		}

		// 记录本轮 refail 实际 +1 的站点及对应节点；RUN 归零、IGNORE/原 WAIT 保持原值
		// 都不算「这一次失败」，不能拿历史碰巧是 3 的倍数重发通知。
		failNodes := make(map[int]string)
		for _, u := range updates {
			old, ok := oldByID[u.SiteID]
			// 恢复判定用旧值：只有达到过异常提醒门槛（refail>=3、非 WAIT）后恢复到 RUN 才收尾；
			// refail 1~2 次的短暂波动没发过异常提醒，不补发恢复通知（但下方 refail 计数仍照常归零）。
			if ok && old.Status != statusWait && old.Refail >= 3 && u.Status == statusRun {
				email := ""
				if old.Email != nil {
					email = *old.Email
				}
				issue := 0
				if old.Issue != nil {
					issue = *old.Issue
				}
				if issue > 0 || strings.TrimSpace(email) != "" {
					recovered = append(recovered, RecoveredTarget{SiteID: old.ID, Issue: issue, Email: email, Name: old.Name, Link: old.Link})
				}
			}
			if ok && old.Status == statusWait {
				continue
			}
			cols := map[string]interface{}{
				"status": gorm.Expr(
					"CASE WHEN status = 'WAIT' THEN 'WAIT' ELSE ? END",
					u.Status),
				"failedReason":    nullableReason(u.Reason),
				"lastManualCheck": nil,
			}

			// 查不到站点不算错误：可能刚被上游删除，写回本就会影响 0 行。
			if ok {
				if next, changed := refailNext(old.Status, u.Status); changed {
					cols["refail"] = next
				}
				if old.Status != statusWait && u.Status != statusRun && u.Status != statusIgnore {
					failNodes[u.SiteID] = u.Node
				}
				// 命中入口 = 挂着开往外链，就该带上 go。避免 FIND_IN_SET
				// （MySQL 专有）——本包测试跑 SQLite，必须两边都能用。
				if u.DefaultGoEntry {
					if next, changed := AppendTag(old.Tag, TagGo); changed {
						cols["tag"] = next
					}
				}
			}

			if res := tx.Model(&Web{}).Where("id = ?", u.SiteID).Updates(cols); res.Error != nil {
				return res.Error
			}
		}
		if len(failNodes) == 0 {
			return nil
		}
		failIDs := make([]int, 0, len(failNodes))
		for id := range failNodes {
			failIDs = append(failIDs, id)
		}
		var rows []struct {
			ID           int     `gorm:"column:id"`
			Name         string  `gorm:"column:name"`
			Link         string  `gorm:"column:link"`
			Email        *string `gorm:"column:email"`
			Issue        *int    `gorm:"column:issue"`
			Refail       int     `gorm:"column:refail"`
			Status       string  `gorm:"column:status"`
			FailedReason *string `gorm:"column:failedReason"`
		}
		if err := tx.Table("webs").
			Select("id, name, link, email, issue, refail, status, failedReason").
			Where("id IN ? AND refail > 0 AND refail % 3 = 0 AND ((email IS NOT NULL AND email <> '') OR (issue IS NOT NULL AND issue > 0))", failIDs).
			Order("id").Scan(&rows).Error; err != nil {
			return err
		}
		for _, r := range rows {
			reason := ""
			if r.FailedReason != nil {
				reason = *r.FailedReason
			}
			email := ""
			if r.Email != nil {
				email = *r.Email
			}
			issue := 0
			if r.Issue != nil {
				issue = *r.Issue
			}
			targets = append(targets, NotifyTarget{
				SiteID: r.ID, Name: r.Name, Link: r.Link, Email: email, Issue: issue,
				Refail: r.Refail, Status: r.Status, Reason: reason, Node: failNodes[r.ID],
			})
		}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	return targets, recovered, nil
}

// statusRun / TagGo 用常量而非字面量：判定语汇散落时最容易两处不一致。
const (
	statusRun    = "RUN"
	statusIgnore = "IGNORE"
	statusWait   = "WAIT"
	TagGo        = "go"
)

// AppendTag 在逗号分隔的标签串末尾追加一个标签；已存在则原样返回。
// MySQL 的 FIND_IN_SET 在 SQLite 下不可用，所以这段逻辑放 Go 里做。
func AppendTag(current *string, want string) (string, bool) {
	if current == nil || *current == "" {
		return want, true
	}
	for _, part := range strings.Split(*current, ",") {
		if strings.TrimSpace(part) == want {
			return *current, false
		}
	}
	return *current + "," + want, true
}

func nullableReason(r string) *string {
	if r == "" {
		return nil
	}
	return &r
}

// RunStats 计算本轮 RUN 占比（用于熔断闸门）。分母 = 非 WAIT。
func RunStats(updates []VerdictUpdate) (runPct float64, count int) {
	var runN, total int
	for _, u := range updates {
		total++
		if u.Status == "RUN" {
			runN++
		}
	}
	if total == 0 {
		return 0, 0
	}
	return 100 * float64(runN) / float64(total), total
}
