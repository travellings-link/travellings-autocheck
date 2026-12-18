# 🚆Travellings Autocheck
_**开往自动化批量巡查工具**_

部分替代原先的 [travellings-link/travellings-bot](https://github.com/travellings-link/travellings-bot)，高性能的自动化巡查工具

## 环境
 - 自身使用 Go 开发，无需额外 Runtime
   - 开发环境：go version go1.26.0 windows/amd64
 - 外部依赖三选一：
   - [Obscura](https://github.com/h4ckf0r0day/obscura)（建议）
   - Chrome
   - 任意兼容 CDP 协议的东西

## 用法

```text
开往成员站巡查工具

Usage:
  bot [command]

Available Commands:
  check       判定单个站点是否仍挂有开往入口（不写库）
  completion  Generate the autocompletion script for the specified shell
  help        Help about any command
  run         全量巡查（默认 dry-run；--write 才写库）

Flags:
  -h, --help              help for bot
      --log-file string   日志写入指定文件（JSON 行格式）；留空则输出到 stderr
  -v, --verbose           输出 debug 级日志

Use "bot [command] --help" for more information about a command.
```

### run

```
全量巡查。默认 dry-run 只产判定、不写库。
配 --from-api 时站点清单取自 https://api.travellings.cn/all，完全不读数据库。

Usage:
  bot run [flags]

Flags:
      --browser-workers int        渲染阶段并发数 (default 4)
      --cdp-conns int              CDP 连接数，0 表示跟随 --browser-workers；每条连接是一条独立的并行通道
      --cdp-url string             浏览器调试端点 (default "ws://127.0.0.1:9222/devtools/browser")
      --driver string              数据库类型：sqlite 或 mysql
      --dry-run                    强制不写库（与 --write 同时给则以 --dry-run 为准）
      --dsn string                 mysql DSN
      --fetch-queue int            抓取到判定的队列深度，用于反压 (default 8)
      --format string              输出格式：table 人类可读，json 逐站一行 (default "table")
      --from-api                   站点清单取自 api.travellings.cn，完全不碰数据库
  -h, --help                       help for run
      --http-workers int           抓取阶段并发数 (default 20)
      --js-settle int              等待 SPA 挂载上限毫秒数（渲染阶段） (default 8000)
      --limit int                  本次最多巡查站数，0 表示全量
      --min-run-percentage float   低于该 RUN 占比则丢弃本轮结果，不写库 (default 50)
      --render-retries int         渲染失败后重试次数（排队尾重试；确定性失败不重试） (default 2)
      --sqlite string              sqlite 文件
      --stage string               both=抓取+渲染，raw=只抓取不渲染，js=全部交浏览器渲染 (default "both")
      --timeout int                单请求超时毫秒数（抓取阶段） (default 15000)
      --write                      把判定写回数据库（默认只读不写）

Global Flags:
      --log-file string   日志写入指定文件（JSON 行格式）；留空则输出到 stderr
  -v, --verbose           输出 debug 级日志
```

速查表：

| 场景示例                             | 执行命令                             |
| ------------------------------------ | ------------------------------------ |
| 完全脱离数据库干运行                 | `bot run --from-api`                 |
| 使用多线程渲染 **（注意内存占用！）** | `bot run --browser-workers [线程数]` |
| 连接 MySQL 并 **实际写入** 数据库      | `bot run --dsn [DSN]`                |

#### --browser-workers

指定启动几个渲染进程，如果使用 obscura 作为渲染器，那么这个参数的值应当小于 `obscura --workers` 的参数值。如果是 Chrome 作为渲染器，该参数决定了最多同时打开几个 Tabs。

#### --cdp-conns

该参数与 `--browser-workers` 伴生，意思是最多打开几个 CDP 连接。obscura 对同一 CDP 连接中的页面请求是串行的，这会由于性能原因导致大量的假阳性（超时）数据，需要通过连接池的方式分散在 obscura 的 workers 中。如果以 Chrome 作为渲染后端，Chrome 会自动处理多线程，此值应为 1，防止意外启动多个 Chrome 进程。

通常无需设置此参数，当程序连接到外部 CDP 服务时，此值默认等于 `--browser-workers`；当程序没有连上外部 CDP 而回退到 Chrome 时，会强制设置此值为 1。

#### --cdp-url

浏览器调试端点，默认 `ws://127.0.0.1:9222/devtools/browser`——正是 Obscura serve 的默认监听地址。程序先用它探活一次：连上了就用这个外部浏览器；连不上**自动回退**为自启一个本地无头 Chrome（CI / 临时机器不会空跑，日志会提示回退）。

#### --driver

数据库类型，`sqlite` 或 `mysql`。只要碰库就要给：不配 `--from-api` 时清单从库读（dry-run 也算读库），配 `--write` 时判定写回。留空则读环境变量 `DB_DRIVER`。

#### --dry-run

强制不写库，即使同时给了 `--write` 也以它为准。演练、出 baseline、CI 校验都用这个。

#### --dsn

MySQL 连接串，形如 `user:pass@tcp(host:3306)/dbname`；留空读 `DB_DSN`。带凭据，建议走 `EnvironmentFile` 而不是命令行。

#### --fetch-queue

抓取到判定的队列深度，默认 8。抓取阶段快、判定是单点收口，中间用这条队列缓冲「已抓取待判定」的页面——这就是反压机制。为什么不调大：队列每条携带整页 HTML（上限 2MB），调大只会多吃内存，判定吞吐不变（收口的 Judge 只有一个）。

#### --format

`table`（默认）输出人类可读报告：状态分布 + 问题站点明细；`json` 每站点一行判定，供脚本消费。日志一律走 stderr 或 `--log-file`，所以 stdout 是干净的数据流，可以直接 `bot run --format json --from-api | jq`。

#### --from-api

站点清单改从 `https://api.travellings.cn/all` 拉取，全程不碰数据库，且与 `--write` 互斥（API 清单没有行级上下文，写不回库）。注意口径：API 只有布尔 `isManualChecked`、没有 `lastManualCheck` 时间戳，因此不做 30 天豁免、全量扫——**与生产待巡清单不等价**，适合打 baseline / 对比，不适合当正式巡查。

#### --http-workers

抓取阶段并发数，默认 20。HTTP 抓取便宜，约束主要在本地带宽与对方站点的容忍度；跑在判定前面的部分由 `--fetch-queue` 反压兜住，不会无限堆内存。

#### --js-settle

渲染阶段等待 SPA 挂载的上限（毫秒），默认 8000。是上限不是死等：渲染带回执判定，页面里一出现有效入口立刻返回，快站几百毫秒就交卷；只有确实慢的站才会等满。调太小会误伤慢 SPA 站（判成站点超时、本轮不写库）；调太大纯粹烧渲染预算。

#### --limit

本轮最多巡查前 N 个站点，0 为全量。快速验证用的。给 `--limit` 时**占比闸门自动禁用**——部分结果代表不了全量，拿它判 RUN 占比只会误判。

#### --min-run-percentage

占比闸门阈值，默认 50（%）。本轮 RUN 占比低于它就整轮丢弃不写库。防的是我们自己：断网、CDP 挂掉这类故障会让大面积站点被误判 TIMEOUT/ERROR，写库等于用自己的故障判大面积站点死刑（配合 IGNORE 计数看报告，能立刻分辨是站点坏了还是工具链坏了）。

#### --render-retries

渲染失败后的重试次数，默认 2。失败站点丢回渲染池队尾重新排队（不堵正在排队的站点），偶发的超时、CDP 抖动往往重跑就过——直接判死会误伤好站。确定性失败不重试：域名解析不了、证书过期、协议不支持，重试多少次结果都一样，白白占着浏览器池。0 为关闭重试。

#### --sqlite

sqlite 文件路径（配 `--driver sqlite` 使用），留空读 `SQLITE_PATH`。

#### --stage

巡查深度。`both`（默认）= 抓取先判，未命中的升级浏览器渲染终判，正常生产口径；`raw` = 只抓取不渲染，最快最省，但内容在 JS 里的 SPA 站会被判 LOST（误杀面见 `--from-api` 同款说明）；`js` = 全部站点交浏览器渲染（抓取阶段仍会跑，但其结果不做判定），终判最全、成本最高，适合拿一轮数据校准两种口径的翻转名单。

#### --timeout

抓取阶段单请求超时（毫秒），默认 15000。用满预算仍无响应直接终判 TIMEOUT、**不升级渲染**——抓取等不到的，浏览器进去也只是把等待重演一遍，最后仍超时收场（实测一个站白烧 15s+30s=45s），结论不会变。

#### --write

把判定写回线上 webs 表；不给就是 dry-run，只出报告不写库。写库范围与契约（只动三列、WAIT 不变量、双闸门、中断轮不写）见「数据库」一节。

### check

判定单个站点是否仍挂有开往入口，**不读也不写数据库**——手边有网址想快速确认时用这个，不用起一整轮巡查。

```text
判定单个站点是否仍挂有开往入口（不写库）

Usage:
  bot check <url> [flags]

Flags:
      --cdp-url string       已运行的浏览器调试端点 (default "ws://127.0.0.1:9222/devtools/browser")
  -h, --help                 help for check
      --js-settle duration   等待 SPA 挂载上限（渲染阶段） (default 8s)
      --json                 单行 JSON 输出，便于脚本消费
      --perf                 完整检测网站性能：强制起浏览器并采集 GET/FCP/入口/LCP/load（单指标最长 60s）
      --timeout duration     单请求超时时间（抓取阶段） (default 15s)
```

```sh
bot check --json https://example.com

# 只看性能：强制起浏览器，raw 命中或非 2xx 也不跳过
bot check --perf --json https://example.com
```

`--perf` 会强制升级渲染（`ForceRender`）：性能指标只有真起过浏览器才有，
raw 阶段就命中入口、或早已按状态码终判的站，也要进浏览器跑一遍。采到的五个
指标写在 `get_ms` / `fcp_ms` / `entry_ms` / `lcp_ms` / `load_ms` 里，
没采到（该事件未发生）就不输出这个键。导航预算同时放宽到 60s，慢站不会半路被掐断。

一轮检测最长要跑 3~5 轮、每轮上限 60s，期间会往 stderr 打过程日志
（发起初审 → 升级浏览器 → 每轮开始/完成 → 等待期每 10s 一次心跳 → 采样结束），
用来分辨「慢站还在加载」和「卡住了」。日志走 stderr 或 `--log-file`，不影响 stdout 的 JSON。

**多轮采样取中位数**：单次采样不可信——同一站点连测 5 次，`load_ms` 极差实测
可达 3.6 倍、`get_ms` 达 4.3 倍（CDN 命中与否、浏览器抖动、对端瞬时负载都在变）。
所以默认串行跑 3 轮取各字段中位数；任一指标相对极差 > 50% 且绝对差 > 100ms 时
补测，最多 5 轮。`perf_runs` 给出实际归并的轮数。同一浏览器里会先关掉 HTTP 缓存，
保证每轮都是冷启动、数字可比。

**离散度**：每个指标还会给出 `*_range`（该指标在各轮里的最小~最大值），例如
`"get_ms_range":"422..983"`。这是必读信息而不是装饰——用 10 轮实测样本做 bootstrap，
5 轮中位数的 90% 带宽约 ±31%（快站更宽），只看中位数会把它当成精确毫秒数。
各轮数值完全一致时该键照常输出（最小=最大），说明这次测得稳。

### ci

把「一个网址是否仍挂有开往入口」的检查结果，按 travellings 仓 `issue-open.yml` 消费的
`results.json` 结构输出到 stdout——用于替换 CI 里那次 `pnpm run cli`（`travellings-bot`）。

```text
Usage:
  bot ci <url> [url...] [flags]

Flags:
      --cdp-url string       已运行的浏览器调试端点 (default "ws://127.0.0.1:9222/devtools/browser")
      --js-settle duration   等待 SPA 挂载上限（渲染阶段） (default 8s)
      --timeout duration     单请求超时时间（抓取阶段） (default 15s)
```

```sh
bot ci https://example.com
```

```json
{"results":{"https://khbit.cn":{"browserCheck":{"status":"403"},"axiosCheck":{"status":"LOST","failedReason":"no entry in raw html"},"perf":{"getMs":27,"fcpMs":124,"lcpMs":124,"loadMs":74,"runs":3,"getRange":[23,65],"fcpRange":[80,128],"lcpRange":[80,128],"loadRange":[65,75]}}}}
```

两腿字段名与 bot 逐字一致（`axiosCheck` 带 `failedReason`，RUN 时为 `null`；`browserCheck` 只有 `status`），
CI 那边的评论模板不用改。

- `axiosCheck` —— HTTP 抓取腿的结论，总是有值。
- `browserCheck` —— 浏览器腿的结论。ci 子命令**一律强制执行**这一腿（`ForceRender`），
  所以正常情况下不会是 `SKIP`，每条评论都能带上真实性能数据。
- `perf` —— 浏览器侧性能指标，只有真的采到 `getMs` 时才出现；渲染腿整体失败则整块省略。
  字段 `getMs` / `fcpMs` / `entryMs` / `lcpMs` / `loadMs`，未发生的指标不输出键。
  `runs` 是采样轮数（这些数字是各轮中位数），`*Range` 是各轮 `[最小,最大]`；
  极差为 0（各轮完全一致）时不带 `*Range`，免得稳定站被无信息量的区间刷屏。

本仓的判定流程对非 2xx 是终判不升级的（同一台服务器、同一份证书，换客户端不会变），
但 ci 子命令为了性能指标会强制跑浏览器腿。此时浏览器对**空 body 的非 2xx** 直接报
`net::ERR_HTTP_RESPONSE_CODE_FAILURE`，这是服务端状态码在浏览器里的另一种表达、不是工具链故障——
所以以 raw 已经拿到的真实状态码为准，两腿给出同一个码，而不是把浏览器腿记成 `ERROR`。
`SKIP` 的语义仍然保留在纯函数 `ciItemFrom` 里（`ev.Stage != check.JS` 时兜底），
只是 ci 子命令不再产出这种输入。

## 输出格式

`bot check --json` 与 `bot run --format json` 输出单行 JSON（stdout 只有判定流，人读日志一律走 stderr 或 --log-file，可直接接 `jq`）：

```json
{"url":"https://example.com","verdict":"LOST","stage":"js","evidence":"no entry after render","raw_ms":886,"js_ms":9685}
```

```json
{"id":1,"url":"https://blog.oalo.cn","verdict":"RUN","stage":"raw","evidence":"https://www.travellings.cn/go.html"}
```

`evidence`：通过时是命中的开往入口 URL，失败时是判定依据原文（HTTP 状态、错误链等）——诊断就看它，不会被截断。
`raw_ms` / `js_ms`：抓取与渲染两阶段各自耗时（未进入渲染阶段则无 js_ms）。

`--perf` 额外给出浏览器侧性能指标：

- `get_ms`：GET 响应时长（优先 `responseEnd`，缺省退回 `responseStart`）。**它和 `raw_ms` 不是同一个数**：
  `raw_ms` 是抓取阶段（Go 客户端）的整段墙钟耗时，含 DNS/TLS/读完 body/正则提取链接；
  `get_ms` 是浏览器自己 Navigation Timing 里的 `responseEnd`，相对浏览器导航起点。
  两者是两条独立连接上的两次请求，各自的 DNS/TLS 缓存状态也不同，不要互相校验。
- `fcp_ms`：首次内容绘制（First Contentful Paint）
- `entry_ms`：首次检索到开往入口的时刻，从发起导航起算
- `lcp_ms`：最大内容绘制（Largest Contentful Paint）
- `load_ms`：完全加载完成（`load` 事件 / `loadEventEnd`）

- `perf_runs`：实际纳入归并的采样轮数（默认 3，波动大补测到 5）
- `*_range`：对应指标的 `"最小..最大"`（如 `get_ms_range`），说明中位数有多稳

JSON 里中位数与区间是分开的键（数值归数值、区间归区间，便于脚本消费）；表格输出把它们
并成一行，例如 `fcp_ms  72ms（各轮 72..108 ms）`，一行一个指标，不用在两行之间找对应关系。

都相对导航起点计时，单位毫秒；事件没发生就不输出该键。单项最长 60s，慢站不会半路中断。
上面的数字是**多轮中位数**，不是某一次采样的瞬时值；`perf_runs` 说明它是几轮得出的，
`*_range` 说明这个中位数本身波动多大。

`bot run` 默认的 `--format table` 是人类可读报告：状态分布计数 + 问题站点明细（ID / 判定 / 阶段 / 站点 / 原因）。

## 判定结果

判定语汇沿用线上 status 词汇（API 直接消费，新增取值须先与上游对齐）：

| 判定                 | 含义                                             | 写库     |
| -------------------- | ------------------------------------------------ | -------- |
| `RUN`              | 页面上找到开往入口                               | ✅       |
| `LOST`             | 页面正常但找不到入口                             | ✅       |
| `ERROR`            | 证书 / 传输层失败（如实反映，不回避）            | ✅       |
| `TIMEOUT`          | 预算内没握完（`--timeout` / `--js-settle`）     | ✅       |
| HTTP 码（`403` 等） | 非 2xx 直接以状态码记录，渲染复核同一响应无意义  | ✅       |
| `IGNORE`           | 本轮结论不可信：工具链故障或站点导航超时         | ❌       |
| `WAIT`             | 人工预置状态                                       | 仅可变 `RUN` |

巡查分两个阶段（对应 `--stage`）：**抓取**（raw，并发 HTTP，便宜快）先判；未命中或失败才升级到**渲染**（js，CDP 浏览器，贵），渲染结论为终判不再升级——防环。IGNORE 的站点既不写库、也不混进正常错误统计，报告里单独计数并给出细分原因（工具链故障 / 站点超时）。

**已知限制：CDN/WAF 的限流拦截页会被判成 `LOST`。** 部分站点（实测 `khbit.cn`）被 CDN 自动限流
命中时仍返回 **HTTP 200**，只是响应头带 `X-Tengine-Error: denied by http_auto_ratelimit`、body 是压缩过的
拦截页——页面里当然没有开往入口，抓取腿判 `LOST`，浏览器腿复核的还是同一个拦截页，也是 `LOST`。
当前版本不读响应头特征，识别不了这类结论。人工核实时若某站反复 `LOST` 而浏览器直接访问正常，
优先怀疑限流而不是入口失效：**同一个出口 IP 短时间内反复检测同一站点，本身就是把对方限流打满的常见原因**，
隔一段时间再测，或换出口 IP 复测。

## 渲染后端

推荐 [Obscura](https://github.com/h4ckf0r0day/obscura)：巡查前先起它的 CDP 服务（默认监听 `ws://127.0.0.1:9222`）：

```sh
obscura serve --workers 8
```

`--workers` 是 Obscura 侧的渲染进程数；bot 侧的 `--browser-workers` 应当小于它（见上文速查表说明）。

生产部署见「定时」：Obscura 做成独立 unit，随巡查单元起停。上面这条命令用于本地调试与临时手跑。

**Chrome 或任何 CDP 兼容后端同理**，用 `--cdp-url` 指过去即可。不想起外部服务也能跑：连不上 `--cdp-url` 时自动回退到本地自启的无头 Chrome（CI / 临时机器可用），此时 `--cdp-conns` 强制压回 1，防止意外拉起多个 Chrome 进程。

## 数据库

`--write` 写回线上 `webs` 表，列：`id` / `status` / `name` / `link` / `tag` / `failedReason` / `lastManualCheck`。

连接方式三选一（也可直接吃环境变量：`DB_DRIVER` / `DB_DSN` / `SQLITE_PATH`）：

```sh
bot run --write --driver mysql --dsn "user:pass@tcp(host:3306)/dbname"
bot run --write --driver sqlite --sqlite ./webs.db
bot run --from-api --dry-run          # 完全不碰数据库
```

写库契约（与开往 API 共用这张库，所以动得克制）：

- 只动三列：`status`、`failedReason`、`lastManualCheck`；`name`/`link`/`tag` 等成员元数据只读，不 INSERT / 不 DELETE
- `WAIT` 不变量写进 SQL：`WAIT` 只会被改成 `RUN`，其余判定保持 `WAIT` 不动
- 30 天豁免：`lastManualCheck` 在 30 天内的站点不进本轮清单（人工刚查过就别机器再折腾）；判定写库时该字段置 `NULL`，即重新起算豁免窗口
- 占比闸门：本轮 RUN 占比低于 `--min-run-percentage`（默认 50）说明大概率是我们自己出了问题，整轮丢弃不写库；`--limit` 时闸门自动禁用
- `^C` 中断的轮次无论如何不写库——已判定的一小部分不能代表全量清单

## 定时

三个文件都在 `/etc/systemd/system/`。

`obscura.service`：

```ini
[Unit]
Description=Obscura CDP server
PartOf=autocheck.service

[Service]
# --workers 与 --worker-max-rss 按需调整
ExecStart=/usr/local/bin/obscura serve --workers 8 --worker-max-rss 1024 --quiet
MemoryMax=1G  # 按需调整
```

`autocheck.service`：

```ini
[Unit]
Description=Travellings autocheck
Requires=obscura.service
After=obscura.service

[Service]
Type=oneshot
EnvironmentFile=/etc/autocheck.env
# --log-file 按需调整
ExecStart=/usr/local/bin/bot run --write --driver mysql --log-file "/root/travellings-autocheck.log"
MemoryMax=1G  # 按需调整

[Install]
WantedBy=multi-user.target
```

`autocheck.timer`：

```ini
[Unit]
Description=Daily Travellings autocheck

[Timer]
OnCalendar=*-*-* 04:00:00  # 按需调整
Persistent=true

[Install]
WantedBy=timers.target
```

`/etc/autocheck.env`：

```ini
DB_DRIVER=mysql
DB_DSN=user:pass@tcp(127.0.0.1:3306)/dbname  # 按需调整
FEISHU_WEBHOOK=https://open.feishu.cn/open-apis/bot/v2/hook/xxxx  # 可选，留空则跳过通知
MS_TOKEN=换成长随机串  # 主从模式才需要：与该轮 master 的 --token 一致
AUTOCHECK_NODE=香港初七云  # 本机巡查节点名；也可用 --node，留空退回主机名

# 站长邮件提醒（可选，SMTP_HOST 留空则跳过）
SMTP_HOST=smtp.example.com
SMTP_PORT=587                       # 465 用隐式 TLS；其他端口在服务器支持时自动 STARTTLS
SMTP_USER=noreply@travellings.cn
SMTP_PASS=change-me
SMTP_FROM=noreply@travellings.cn    # 可选，默认 noreply@travellings.cn

# 站长 Issue 提醒（可选；复用 GITHUB_APP_*，不需要 GITHUB_MAINTAINER）
# App 需对 travellings-link/travellings 有 Issues 写权限
# GITHUB_APP_ID=123456
# GITHUB_APP_INSTALLATION_ID=12345678
# GITHUB_APP_PRIVATE_KEY=/etc/autocheck-app.pem
# GITHUB_SITE_REPO=travellings-link/travellings  # 可选，默认就是它
```

```sh
systemctl daemon-reload
systemctl enable --now autocheck.timer
systemctl start autocheck.service
systemctl list-timers autocheck.timer
journalctl -u autocheck.service -u obscura.service
```

每轮跑完自动发一张飞书交互卡片（`FEISHU_WEBHOOK` 未配置则跳过；文本含「巡查」满足关键词鉴权）。标题颜色 = 本轮是否实际写库：green 已写入，red 未写入（dry-run / 中断 / 闸门丢弃 / 写库失败）——群里扫一眼就知道要不要补跑。

**站长提醒**：每轮写库后，站点 `refail` 实际递增到 3 的正倍数（3、6、9…）时发送一次，渠道严格按 `webs.issue` / `webs.email` 是否为空选择：只填 `issue` 就在对应 Issue 下评论，只填 `email` 就发邮件，两者都有则双发；都没填则跳过。邮件发件人为 `noreply@travellings.cn`、Reply-To 为 `contact@travellings.cn`；邮件与 Issue 评论都按站点实际失败类型给出针对性检查建议，并注明触发本次巡查的节点名。某个渠道发送失败只记日志，不影响写库结果和其他渠道。

巡查连不上 `--cdp-url` 会静默回退本地 Chrome，所以 Obscura 必须先于巡查就绪：`Requires=` 拉起它、`After=` 排好顺序、`PartOf=` 让它在巡查单元停止时一并停掉（`Type=oneshot` 跑完即停，不会跨轮驻留）。内存相关的参数需依环境配置针对调整。

## 主从部署（master / worker 拉模式）

单机 `bot run` 之外，可把巡查算力拆到多台机器：`bot master` 只在轮末开一个短进程
（timer 调起，D2），维护 HTTP/Browser 两条待派发队列 + 已派发哈希表 + 已响应队列（纯内存、轮末即焚）；
`bot worker` 主动连 master **拉**任务、逐条回传——master 不追 worker 死活，NAT 后无妨，
天然背压与负载均衡。worker 绝不原地重试/升级：一切结果回 master 重分配。

**节点轮转重试**：worker 每次 Pull 上报节点名（`--node` / `AUTOCHECK_NODE` / 主机名），
master 动态记录本轮参与节点和每个站被哪些节点拉过。单站单腿最多派发
`1 + --http-retries`（HTTP 腿）/ `1 + --render-retries`（Browser 腿）次；重试优先派给
未拉过该站的节点，本节点已拉过的任务在它再次拉取时挪到待派队列末尾。达到最大重试次数后，
不管是否所有节点都返回过异常，都继承最后一次异常（含 IGNORE，清理不写库标记后）落库；
只有最大派发次数 >= 节点数时，调度才可能让每个节点都各试一次。节点中途下线由活跃 Pull/
在途租约 + 10s 空闲宽限判定，已试节点可按剩余重试预算接手。

三个必踩的坑，先说死：

1. **集群里必须至少有一台带 `--browser-workers` 的 worker。** SPA 站 HTTP 初审判 LOST 后会
   escalate 进 Browser 队列等渲染；纯 HTTP 集群遇到一个 SPA 站就永远凑不齐收口条件，
   本轮挂到 systemd `TimeoutStartSec` 才作废。
2. **worker unit 必须显式 `TimeoutStartSec=infinity`。** worker 起来先无限重试等 master 上线（D8），
   在那之前发不出 `READY=1`；`Type=notify` 下这个超时默认只有 90 秒，按默认值配就等于
   「master 晚起一分半，worker 被 systemd 掐死，然后永远连不上」。

`/etc/ms-master.env`（DB 凭据只在 master 侧）：

```ini
DB_DRIVER=mysql
DB_DSN=user:pass@tcp(127.0.0.1:3306)/dbname
MS_TOKEN=换成长随机串            # master --token 与所有 worker --token 用同一个
FEISHU_WEBHOOK=https://open.feishu.cn/open-apis/bot/v2/hook/xxxx  # 可选，通知仍只在 master 轮末发

# 站长提醒只在 master 轮末写库后发（worker 不碰 DB）。
SMTP_HOST=smtp.example.com
SMTP_PORT=587
SMTP_USER=noreply@travellings.cn
SMTP_PASS=change-me
SMTP_FROM=noreply@travellings.cn  # 可选，默认 noreply@travellings.cn

# 可选：把本轮判为 IGNORE（结果不可信）的站点推给主要维护者（轮末统一推）。
# 不超过 20 条按站点开 Issue（已开过就在原 Issue 里追加评论），超过则只开一张系统异常单。
# 留空任何一项 = 整体跳过。
GITHUB_MAINTAINER=octocat        # 主要维护者的 GitHub 登录名：新开 Issue 直接指派给他
GITHUB_APP_ID=123456             # 有组织权限的 GitHub App
GITHUB_APP_INSTALLATION_ID=12345678
GITHUB_APP_PRIVATE_KEY=/etc/ms-master-app.pem  # 直接写 PEM 内容也可以，但不能跨行塞进 env
GITHUB_REPO=travellings-link/travellings-autocheck  # 可选，留空即本仓库
# 站长 Issue 提醒复用上面的 GITHUB_APP_*，但不要求 GITHUB_MAINTAINER；
# 默认评论到 travellings-link/travellings，需给该仓库 Issues 写权限。
GITHUB_SITE_REPO=travellings-link/travellings  # 可选，默认就是它
```

`MS_DRY_RUN=1` 同样有效：给 systemd 拉起的一次性演练用。unit 的 `ExecStart` 里写死了 `--write`，
想临时 dry-run 又不想改 unit，只能走环境变量——优先级高于 `--write`。
演练轮**只是不把判定写回库**：飞书通知照发，不可信结果的 Issue 也照开（演练轮跑出来的不可信结果一样要人排查）。

不可信结果（`InfraErr` 工具链故障 / `NavTimeout` 导航超时）按契约不进库，此前只能翻日志找。
配上上述变量后，master 在**轮末**把本轮全部不可信结果一次性交给推送逻辑：master 只把终判追加进
内存切片（无锁竞争、不做网络 IO，因为它被持锁的终结路径调用），`Close` 时才真正发请求。
轮末而不是逐条，是为了让「一轮」成为判定单位——阈值与合格率都只有看完整轮才成立。

**阈值 20 条**是信号质量的闸门：

- **不超过 20 条**：逐站开单。这是「个别站点存疑」的正常模式，人去核站点。
  每站一个 Issue，标题带站点 ID（`[巡查] #123 站名 结果不可信`）作为去重锚点，打上仓库已有的
  `低置信度` 标签；正文含站点、ID、地址、判定、阶段、不可信原因与证据原文，并给出对应排查方向。
  同一站点再不可信时不新开单，只在原单下留言。
- **超过 20 条**：不再逐站开单——一轮几十条 IGNORE 说明**管线坏了**，不是几十个站点同时坏。
  此时只开一张系统异常单（标题 `[巡查] 系统异常 · ignore-flood`，打 `系统异常` 标签），
  正文给出本轮条数与阈值、前 5 条样例站点。同一类告警在 open 期间只留一张单，后续轮次往里留言，
  否则一次持续故障会变成每天一张新单。

**合格率过低**同样按「整轮不可信」处理：本轮因合格率闸门被丢弃（`--limit` 轮不算）时，
开一张 `[巡查] 系统异常 · low-pass-rate` 的单，写明实际合格率与阈值。逐站的单看不出这件事，
只有轮末的总量才看得出。

推送失败只记日志，不影响巡查结论。GitHub App 需要的仓库权限：**Issues: Read and write**
（读 open Issue 去重、建单、留言）。`GITHUB_MAINTAINER` 填的账号必须是该仓库的协作者，
否则指派会被 GitHub 以 422 拒绝——这时程序降级为「不指派照常开单」并记一条告警，
宁可少个指派也不丢单。

**多节点一次部署**（仓库根的 `deploy-all.ps1`，给 Windows 开发机用）：本地交叉编译、
按每台 `uname -m` 自动选 amd64/arm64/armv7 产物，先传临时文件、sha256 校验通过再原子
rename——断线不会留下半截二进制。节点清单写在脚本顶部的 `$Master` 与 `$Hosts` 里
（systemd unit 已在运维侧配好，脚本不碰）。

需要本机有 `go`、`ssh`/`scp`（Windows 10+ 自带 OpenSSH 客户端）、`git`（取版本号），
远端能免密 ssh。

```powershell
.\deploy-all.ps1              # 只换二进制（下次 timer 触发即生效）
.\deploy-all.ps1 -Plan        # 纯预演：只打印会做什么，不动任何节点
.\deploy-all.ps1 -Start       # 换完按序起一轮：先 master，再其余节点
.\deploy-all.ps1 -DryRun      # 同上，但 master 以演练模式跑：不写库（Issue/通知照发）
```

`--dry-run` 不是「只打印计划」：它照样部署、照样起一轮，只是让 tvhk 的 master 带 `MS_DRY_RUN=1`。
做法是临时挂一个 `automaster.service.d/90-dry-run.conf` drop-in（systemd 不继承 `systemctl set-environment`
设的值，`PassEnvironment` 是唯一显式通道），起完立刻撤；`trap EXIT` 兜住异常退出。
残留一份的后果是下一轮定时任务也不写库，所以撤离确认失败会明确告警。

单台失败不中断其余节点，末尾逐台列出成功/失败并以非零退出码收场。

### systemd 用 `Type=notify` 而不是 `Type=oneshot`

`oneshot` 下 `systemctl start` 要等**整轮**跑完才返回，`--start` 只能盲等超时；改 `notify` 后
进程真正就绪（master 已 listen 且清单灌完、worker 已成功拉到一个任务）才发 `READY=1`，
`systemctl start` 立刻返回，后续步骤可以放心串行。

```ini
[Service]
Type=notify
EnvironmentFile=/etc/ms-master.env
ExecStart=/usr/local/bin/bot master --listen 127.0.0.1:9500 --write --driver mysql --log-file "/root/travellings-ms-master.log"
TimeoutStartSec=600
```

就绪点选得保守：master 在 `net.Listen` 成功、任务清单灌完、gRPC 注册之后才报（提前报会让
「先 master 后 worker」的顺序失去意义）；worker 在**第一次成功 Pull** 之后才报，而不是 exec 完就报——
那时 master 可能还没起。非 systemd 拉起时 `NOTIFY_SOCKET` 为空，`sd_notify` 直接跳过，
单机命令行用法不受影响。

**从 `oneshot` 迁过来，除了 `Type=` 还有三处要一起处理**，漏掉任何一条都会变成「没报错、也没跑」：

1. **删掉 `RemainAfterExit=yes`**（如果原 unit 写了）。`oneshot` 下它让跑完的服务显示成
   `active (exited)`，看着像成功；`notify` 下进程退出后 systemd 本就该记成 inactive，
   留着的 `RemainAfterExit=yes` 会把服务钉死在 `active`——下一轮 timer 的 `systemctl start`
   看到「已 active」直接返回成功，**整轮静默不跑**，journal 里一个字都没有。
2. **`TimeoutStartSec` 要显式给**。`oneshot` 的默认是 `infinity`，`notify` 走
   `DefaultTimeoutStartSec`（发行版通常 90s）。master 给 `600` 容忍灌清单抖动；
   worker 必须 `infinity`（见坑②）。
3. **`ExecStart` 只能留一条**。`oneshot` 允许多条 `ExecStart` 顺序执行，其他类型只允许一条，
   有多条会在 `daemon-reload` 时报 `more than one ExecStart=`。需要前置动作就用 `ExecStartPre=`。

`NotifyAccess` 用默认 `main` 即可——`ExecStart` 直接起 `/usr/local/bin/bot`，`READY=1` 由主进程发。
若哪天包了一层 shell（`ExecStart=/bin/sh -c "..."`），报文来自子进程，必须改成 `NotifyAccess=all`，
否则 systemd 直接丢弃它、然后按超时判失败。timer 和 Obscura 那个 `oneshot` 单元都不用动。

**`TimeoutStartSec` 的语义要看清，别按 `oneshot` 的经验照搬**：它只约束「多久没等到
`READY=1` 就判启动失败」，进入 running 之后不再管整轮跑多久（这是 `Type=notify` 相对
`Type=oneshot` 的关键差别：`oneshot` 下它约束整轮，且默认是 `infinity`；`notify` 下
默认只有 90 秒）。所以：

- **master**：就绪不依赖 worker（listen 即就绪），默认值其实够用；显式给 `600` 是为了容忍
  灌清单与建连的抖动。
- **worker**：必须显式 `TimeoutStartSec=infinity`。它要先无限重试等 master 上线（坑②），
  没等到就永远发不出 `READY=1`——留着默认 90 秒就等于「master 晚起 91 秒，worker 被 systemd 掐死」。

worker 一侧只需改类型与超时，其余不变（`MS_TOKEN` 必须在 `/etc/autocheck.env` 里——
`ms-master.env` 只存在于 master 机）。每个 worker 在 `/etc/autocheck.env` 里配置自己的
`AUTOCHECK_NODE`（例如 `香港初七云` / `温州电信家宽` / `南京电信家宽`），或给命令加 `--node`；
节点会在回传结果时一并上报，用于站长提醒中的「触发巡查节点」，未配置时退回主机名：

```ini
[Service]
Type=notify
EnvironmentFile=/etc/autocheck.env
# AUTOCHECK_NODE=温州电信家宽  # 写在 EnvironmentFile 中，或用 --node 传
ExecStart=/usr/local/bin/bot worker --master ms.internal:9500 --token "$MS_TOKEN" --http-workers 20 --browser-workers 4
# 关键：master 没上线就一直等，不设超时（见上方坑②）
TimeoutStartSec=infinity
```

停止（`systemctl stop/restart`）发的是 `SIGTERM`，程序已一并接管，与 `^C` 同样走「先取消、
让管线把已判定的站点收尾成报告」；`TimeoutStopSec` 按收尾需要给足（建议 ≥ 300s）。

master 机：

```sh
systemctl daemon-reload
systemctl enable --now ms-master.timer
```

每台 worker 机（有 Chrome/Obscura 的那台给 --browser-workers）：

```sh
bot worker --master ms.internal:9500 --token "$MS_TOKEN" \
     --http-workers 20 --browser-workers 4 --cdp-url ws://127.0.0.1:9222/devtools/browser
```

参数口径：拉取批次 = 对应 `--http-workers`/`--browser-workers`（workers×1，无需在 master 指定）；
在手剩余 < 批次×`--refill-pct`%（默认 25）自动补拉；worker 炸掉未回传的任务按租约超时
自动回队重派（HTTP `--timeout`×3、Browser 按 js-settle+timeout 推算，`--reclaim-http/--reclaim-browser`
可覆盖），反复炸超预算则按不写库终结，轮照样收口。判定语汇、写库契约（WAIT 不变量、
RUN 占比闸门、`InfraErr/NavTimeout` 不写库）与单机逐条一致。

**对照回归**（上线前必跑一次）：主从与单机对同一份清单应产出逐站一致的判定。
手工跑一遍即可——起 master → 等就绪 → 放一台 both worker → 等收口 → 单机重跑 → 逐站 diff：

```sh
# 1) master（另开一个终端，--from-api 免配 DB）
MS_TOKEN=xxx ./bot master --listen 127.0.0.1:9500 --from-api --limit 50
# 2) worker：务必带 --browser-workers，纯 HTTP worker 会让 SPA 站永不收口（坑①）
MS_TOKEN=xxx ./bot worker --master 127.0.0.1:9500 --http-workers 4 --browser-workers 2
# 3) 单机重跑同一份清单，逐站比对 JSON 输出
./bot run --from-api --limit 50 --format json > single.json
```

依赖：能访问 api.travellings.cn（\`--from-api\` 免配 DB）、有可回退的无头 Chrome、jq。
脚本里 worker 特意带 \`--browser-workers 4\`——纯 HTTP worker 会让 SPA 站 escalate 后永不收口
（坑①，本机实测过）。diff 期望为空，或仅差个别渲染竞态站；大面积不一致 = 主从判定与单机分叉。

## 开发

```sh
go build -o bot .      # Windows: go build -o bot.exe .
go vet ./...
go test ./...          # 测试自包含，clone 后即可跑
```

涉及真实 CDP 的用例需要显式给出探活地址，否则自动跳过（不会误报失败）：

```sh
TRAVELLINGS_CDP_URL="ws://127.0.0.1:9222/devtools/browser" go test ./crawl
```

项目结构：

```text
check/      判定核：入口链接匹配、归一化、状态机裁决
crawl/      抓取（HTTP）与渲染（CDP 连接池）
pipeline/   巡查管线（单机 bot run）：Fetcher → Judge → Renderer，判定收集
db/         webs 表读写与写库契约
master/     主从模式 master：四结构 + 路由核 + 租约回收 + gRPC server
worker/     主从模式 worker：两腿并发拉流循环 + gRPC client
proto/      gRPC 接口定义与 protoc 生成代码（接口契约以 .proto 为准）
internal/ui 终端渲染原语：ANSI 颜色、显示宽度、排版助手
internal/report 巡查结果多出口：人读报表 / 逐站 JSON / 写库更新 + 轮末闸门
internal/feishu 飞书交互卡片构建与 webhook 发送
main.go     cobra 命令入口（run/check/master/worker）
flags.go    各子命令的全部参数定义
internal/sdnotify  systemd Type=notify 协议（READY=1）
internal/maintainer  不可信结果 → GitHub Issue（流式、按站点去重）
deploy-all.ps1        多节点交叉编译 + 分发 + 按序启动（Windows 开发机）
```

## 关于贡献

欢迎为项目提出 [Issue](https://github.com/travellings-link/travellings-autocheck/issues)、[Pull Request](https://github.com/travellings-link/travellings-autocheck/pulls)。
贡献时请参考本项目已有的 Commit History，规范 Commit message。

## 版权

Under [GPL v3](https://www.gnu.org/licenses/gpl-3.0.html)
2026 © Travellings-link Project. All rights reserved.
