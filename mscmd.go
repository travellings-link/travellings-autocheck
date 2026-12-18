package main

import (
	"context"
	"fmt"
	"net"
	"os"
	"sync"
	"time"

	"google.golang.org/grpc"
	"gorm.io/gorm"

	"travellings-bot-go/crawl"
	"travellings-bot-go/db"
	"travellings-bot-go/internal/feishu"
	"travellings-bot-go/internal/maintainer"
	"travellings-bot-go/internal/report"
	"travellings-bot-go/internal/sdnotify"
	"travellings-bot-go/master"
	"travellings-bot-go/pipeline"
	mspb "travellings-bot-go/proto/mspb"
	"travellings-bot-go/worker"

	"github.com/spf13/cobra"
)

// masterConfig 是 bot master 的参数集（D6/D11/D13）。
type masterConfig struct {
	Listen, Token                                            string
	Driver, SQLitePath, DSN                                  string
	ReclaimHTTP, ReclaimBrowser                              time.Duration
	RenderRetries, HTTPRetries, TimeoutMS, JSSettleMS, Limit int
	Write, DryRun, FromAPI                                   bool
	MinPct                                                   float64
	Format                                                   string // table|json（json 供与 bot run 逐站对照 diff）
}

// workerConfig 是 bot worker 的参数集（D5/D9/D10）。
type workerConfig struct {
	Master, Token                          string
	HTTPWorkers, BrowserWorkers, RefillPct int
	TimeoutMS, JSSettleMS, CDPConns        int
	CDPURL                                 string
	Node                                   string
}

// loadMasterTasks 取本轮清单：--from-api 走 api.travellings.cn（完全不碰 DB，
// 便于本地测试），否则走 db.ListSites（含 30 天豁免，线上口径）。
// 与 bot run 共用同一批函数，互斥契约也照搬：--from-api 与 --write 互斥。
//
// 返回 db 连接供轮末写库（--from-api 时为 nil）：master 全程持有，取清单和写回用同一条。
// 连接关闭由调用方（masterCmd）负责，避免取完清单即弃、轮末无库可写。
func loadMasterTasks(ctx context.Context, c masterConfig) (*gorm.DB, []*mspb.Task, error) {
	if c.FromAPI && c.Write {
		return nil, nil, fmt.Errorf("--from-api 与 --write 互斥：API 清单无行级上下文，不能写回")
	}
	var (
		sites []pipeline.Site
		d     *gorm.DB
	)
	if c.FromAPI {
		got, err := pipeline.FetchSitesFromAPI(ctx)
		if err != nil {
			return nil, nil, fmt.Errorf("fetch api sites: %w", err)
		}
		sites = got
		log.Info().Str("source", "api.travellings.cn").Msg("清单来源")
	} else {
		var err error
		d, err = db.Open(c.Driver, c.SQLitePath, c.DSN)
		if err != nil {
			return nil, nil, fmt.Errorf("open db: %w", err)
		}
		ws, err := db.ListSites(d, time.Now())
		if err != nil {
			if sql, e := d.DB(); e == nil {
				_ = sql.Close()
			}
			return nil, nil, fmt.Errorf("list sites: %w", err)
		}
		sites = make([]pipeline.Site, 0, len(ws))
		for _, w := range ws {
			sites = append(sites, pipeline.Site{ID: w.ID, Name: w.Name, URL: w.Link})
		}
		log.Info().Str("source", "db").Msg("清单来源（30 天豁免已生效）")
	}
	if c.Limit > 0 && len(sites) > c.Limit {
		sites = sites[:c.Limit]
	}
	tasks := make([]*mspb.Task, 0, len(sites))
	for _, s := range sites {
		tasks = append(tasks, &mspb.Task{Id: int32(s.ID), Url: s.URL, Name: s.Name})
	}
	return d, tasks, nil
}

// dryRunFromEnv 判定 MS_DRY_RUN 是否要求演练。
// 拉起来的机器上，单位文件里写死了 --write；想临时不写库只能靠环境变量翻盘。
// 空值与 "0" 视为关闭——运维写 MS_DRY_RUN=0 时的心智是「关掉」，不该反过来变演练。
func dryRunFromEnv(v string) bool { return v != "" && v != "0" }

// masterCmd：开 gRPC 服务、灌本轮清单、等 worker 拉取，收口后走轮末闸门写库+通知+哨兵。
// 清单来源：默认 DB（30 天豁免）/ --from-api（本地测试）；写库复用 report.FinishRound（与 bot run 同一实现）。
func masterCmd() *cobra.Command {
	var c masterConfig
	cmd := &cobra.Command{
		Use:   "master",
		Short: "主从模式 master：灌任务队列、等 worker 拉取、收口后闸门写库+通知+哨兵",
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			if c.Token == "" {
				return fmt.Errorf("--token 必填：worker 凭共享 token 接入（v1 无 TLS，仅限内网/隧道）")
			}
			// MS_DRY_RUN=1：给 systemd 拉起的一次性演练用。
			// unit 的 ExecStart 里写死了 --write，想临时 dry-run 又不能改 unit，
			// 只能走环境变量——systemd 不继承 manager 环境，靠临时 drop-in 注入
			// （deploy-all.ps1 -DryRun 做的就是这件事）。
			// 与 --dry-run 同一语义：强制不写库，优先级高于 --write。
			if v := os.Getenv("MS_DRY_RUN"); dryRunFromEnv(v) {
				c.DryRun = true
				log.Info().Str("MS_DRY_RUN", v).Msg("演练模式：强制 dry-run，本轮不写库")
			}
			d, tasks, err := loadMasterTasks(ctx, c)
			if err != nil {
				return err
			}
			if len(tasks) == 0 {
				return fmt.Errorf("本轮清单为空（30 天豁免把站点全跳过了？还是 --limit 0 站）")
			}
			// DB 连接 master 全程持有（取清单与轮末写回同一条），结束即关。
			if d != nil {
				if sqlDB, derr := d.DB(); derr == nil {
					defer func() { _ = sqlDB.Close() }()
				}
			}
			round := master.NewRound(c.Token, tasks, 0)
			t0 := time.Now()

			// 租约（D11，flag 可覆盖）。设计前提「租约 > worker 单任务预算」必须成立：
			// HTTP = timeout×3；Browser = crawl.BrowserTaskBudget(settle)×(1+重试) + 15s 缓冲。
			// 旧公式 (js-settle+timeout)×(1+retries)+10s 两头错：×retries 是单机本地重试
			// 时代的遗留（D14 后不存在），且没覆盖建页/setup/关页段——默认参数下
			// 79s < 最坏任务 83s，慢站必被误回收（树莓派实测）。重试预算内的站要连续
			// 多次满预算渲染，所以乘 (1+RenderRetries) 而非只保单次。
			httpLease := c.ReclaimHTTP
			if httpLease <= 0 {
				httpLease = time.Duration(c.TimeoutMS) * 3 * time.Millisecond
			}
			brLease := c.ReclaimBrowser
			if brLease <= 0 {
				brLease = browserLease(c.JSSettleMS, c.RenderRetries)
			}
			round.SetLease(httpLease, brLease, nil)
			round.SetHTTPRetries(c.HTTPRetries)     // HTTP 腿最大重试次数（不含首次）
			round.SetRenderRetries(c.RenderRetries) // Browser 腿最大重试次数（不含首次）

			// 三行进度（爬取/渲染/所有任务）复用 run 的同一组件；仅 TTY 且非 -v 生效。
			// 不可信结果推到主要维护者：Push 只把终判攒进内存切片（无 IO，因为
			// 它被持锁的终结路径调用），轮末 Close 才按阈值决定逐站开单还是一张系统异常单。
			// dry-run 照样推：dry-run 只表示不把判定写回库，飞书通知本就照发，
			// 排查用的 Issue 更没有理由少开——演练轮产出的不可信结果同样值得人看。
			// 未配置时返回 nil，Push/Close 对 nil 安全——接线无需再做开关判断。
			pusher := maintainer.NewPusher(ctx, maintainer.FromEnv())
			defer pusher.Close()
			round.SetOnVerdict(func(v *mspb.Verdict) { pusher.Push(master.ToPipelineVerdict(v)) })

			prog := newMasterProgress(round.Snapshot, verbose)
			progStop := make(chan struct{})
			prog.Start(progStop)
			activeProg.Store(prog)
			var stopOnce sync.Once
			stopProg := func() {
				stopOnce.Do(func() {
					close(progStop)
					prog.Finish()
					activeProg.Store(nil)
				})
			}
			defer stopProg()

			lis, err := net.Listen("tcp", c.Listen)
			if err != nil {
				return fmt.Errorf("listen %s: %w", c.Listen, err)
			}
			srv := grpc.NewServer()
			// 收口即优雅退出：OnClose→GracefulStop→Serve 返回→停进度→master 退（D7 闭环）。
			round.OnClose(srv.GracefulStop)
			master.Register(srv, round)
			go func() {
				<-ctx.Done()
				srv.GracefulStop()
			}()
			// 后台回收扫描：间隔取最短租约的一半（够密即可，别空转烧 CPU）。
			interval := httpLease
			if brLease < interval {
				interval = brLease
			}
			if interval > 30*time.Second {
				interval = 30 * time.Second
			}
			// 节点离线判定按 nodeIdleGrace 收敛，回收扫描别比它慢太多。
			if interval > 5*time.Second {
				interval = 5 * time.Second
			}
			go func() {
				tk := time.NewTicker(interval)
				defer tk.Stop()
				for {
					select {
					case <-ctx.Done():
						return
					case <-tk.C:
						if n := round.Reclaim(time.Now()); n > 0 {
							log.Warn().Int("reclaimed", n).Msg("租约到期的任务已回收重派/终结")
						}
					}
				}
			}()
			log.Info().Str("listen", c.Listen).Int("tasks", len(tasks)).
				Dur("lease_http", httpLease).Dur("lease_browser", brLease).
				Bool("from_api", c.FromAPI).Bool("dry_run", c.DryRun || !c.Write).
				Msg("master 已就绪")
			// systemd Type=notify：此刻 gRPC 已在 listen、清单已灌完，是真正的就绪点。
			// 提前报就绪会让 deploy 脚本的「先 master 后 worker」顺序失去意义。
			if err := sdnotify.Ready(); err != nil {
				log.Warn().Err(err).Msg("sd_notify READY=1 失败（非 systemd 拉起可忽略）")
			}
			err = srv.Serve(lis)
			stopProg()
			elapsed := time.Since(t0)
			// 惊群量化：轮询时代此数 ≈ 站数×轮询频率（worker 空转也在拉）；
			// 长挂后只随「真有活可派 / 收口」增长（Pull 无限挂起、无空批轮询），运维据此确认风暴已消。
			log.Info().Int64("pulls", round.PullCount()).Int("tasks", len(tasks)).
				Msg("本轮 Pull 次数")

			// 收口判定：Serve 返回后仍齐判 = 正常轮末；不齐只可能是 ^C 中断，
			// 按既有契约「中断轮不写库」（D12：master 无内部 deadline，进程级交 systemd）。
			// 未写库时不发 ROUND_DONE——在线 worker 继续重试，等下次 timer 开新轮。
			if !round.Completed() {
				log.Warn().Int("total", len(tasks)).Msg("巡查被中断，本轮结果不写库")
				notifyFeishuMaster(ctx, round.ToVerdicts(), elapsed, false)
				return err
			}
			vs := round.ToVerdicts()
			// 输出与 bot run 同款分流：json 逐站一行（对照回归按 id diff），table 给人看。
			if c.Format == "json" {
				if err := report.WriteJSON(vs); err != nil {
					return err
				}
			} else {
				report.Print(os.Stdout, vs, elapsed, false)
			}

			dry := c.DryRun || !c.Write
			if dry {
				log.Info().Msg("dry-run：未写库")
				notifyFeishuMaster(ctx, vs, elapsed, false)
				return err
			}
			if d == nil {
				// 理论不可达：--from-api 与 --write 在取清单前已互斥。显式断言防放宽。
				notifyFeishuMaster(ctx, vs, elapsed, false)
				return fmt.Errorf("内部错误：写库路径无数据库连接（FromAPI=%v）", c.FromAPI)
			}
			written, pct, ferr := report.FinishRound(d, vs, c.MinPct, c.Limit)
			if ferr != nil {
				notifyFeishuMaster(ctx, vs, elapsed, false)
				return fmt.Errorf("write verdicts: %w", ferr)
			}
			// 合格率不足 = 整轮被闸门丢弃，这是「管线坏了」级别的信号，
			// 逐站的不可信单看不出来，必须单独告警。--limit 轮 pct 恒为 0，据此跳过。
			if !written && pct > 0 && pct < c.MinPct {
				pusher.AlertRate(pct, c.MinPct, len(vs))
			}
			notifyFeishuMaster(ctx, vs, elapsed, written)
			return err
		},
	}
	addMasterFlags(cmd, &c)
	return cmd
}

// workerCmd：连 master 跑拉流循环；连不上按 D8 无限重试（指数退避封顶 60s）。
// 两腿并发：HTTP 初审 crawl.Raw+check.Evaluate；Browser 渲染 crawl.Rendered（M3 真实）。
func workerCmd() *cobra.Command {
	var c workerConfig
	cmd := &cobra.Command{
		Use:   "worker",
		Short: "主从模式 worker：从 master 拉任务并逐条回传（HTTP+Browser 两腿真实干活）",
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			if c.Master == "" || c.Token == "" {
				return fmt.Errorf("--master 与 --token 必填")
			}
			if c.HTTPWorkers <= 0 && c.BrowserWorkers <= 0 {
				return fmt.Errorf("无能力：--http-workers 与 --browser-workers 至少一个 >0（D5）")
			}
			// 渲染腿连接模型照搬 runOnce：并行度来自连接数，默认跟随 --browser-workers；
			// 池是懒建的（首次 crawl.Rendered 才 Dial），无 Browser 能力时这行无副作用。
			conns := c.CDPConns
			if conns <= 0 {
				conns = c.BrowserWorkers
			}
			if conns > 0 {
				crawl.SetConnCount(conns)
				defer crawl.CloseBrowser()
			}
			// 首次真正连上 master 才报就绪：systemd Type=notify 的 READY=1。
			worker.SetReadyFunc(func() {
				if err := sdnotify.Ready(); err != nil {
					log.Warn().Err(err).Msg("sd_notify READY=1 失败（非 systemd 拉起可忽略）")
				}
			})
			backoff := time.Second
			for {
				n, err := worker.RunOnce(ctx, worker.Options{
					Master: c.Master, Token: c.Token,
					HTTPWorkers: c.HTTPWorkers, BrowserWorkers: c.BrowserWorkers,
					TimeoutMS: c.TimeoutMS, JSSettleMS: c.JSSettleMS, CDPURL: c.CDPURL,
					RefillPct: c.RefillPct,
					Node:      resolveNodeName(c.Node),
				})
				if ctx.Err() != nil {
					return ctx.Err()
				}
				if err == nil {
					log.Info().Int("reported", n).Msg("本轮结束（收到 ROUND_DONE 哨兵），worker 退出")
					return nil // D7：exit 0，由 systemd timer 进入下一轮等待
				}
				log.Warn().Err(err).Dur("retry_in", backoff).Msg("连不上 master，按 D8 重试")
				select {
				case <-time.After(backoff):
				case <-ctx.Done():
					return ctx.Err()
				}
				if backoff *= 2; backoff > 60*time.Second {
					backoff = 60 * time.Second
				}
			}
		},
	}
	addWorkerFlags(cmd, &c)
	return cmd
}

// browserLease 是 D11 的 Browser 租约默认公式：必须覆盖「连续 (1+重试) 次满预算
// 渲染 + 调度间隙」——crawl.BrowserTaskBudget 是 Rendered 的单任务最坏内部预算
// （建页 10+setup 20+导航 settle+35+关页 ~10）。树莓派实测旧公式（未覆盖建页关页段、
// 乘数是 D14 后已不存在的本地重试）导致慢站被周期性误回收，勿再往短改；
// 要动先动 crawl 侧预算并让 lease_test 的不变量红给你看。
func browserLease(jsSettleMS, renderRetries int) time.Duration {
	return crawl.BrowserTaskBudget(time.Duration(jsSettleMS)*time.Millisecond)*
		time.Duration(1+renderRetries) + 15*time.Second
}

// notifyFeishuMaster 与 bot run 的 notify 闭包同语义：webhook 未配置静默跳过，
// 标题色 = 本轮是否实际写库。卡片构建/发送复用 feishu 包，不复制。
func notifyFeishuMaster(ctx context.Context, vs []pipeline.Verdict, elapsed time.Duration, written bool) {
	if err := feishu.Notify(ctx, feishu.BuildCard(vs, elapsed, written)); err != nil {
		log.Error().Err(err).Msg("飞书通知发送失败")
	} else {
		log.Info().Bool("written", written).Msg("飞书通知已发送")
	}
}
