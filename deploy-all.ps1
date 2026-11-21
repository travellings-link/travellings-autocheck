#Requires -Version 5.1
<#
.SYNOPSIS
    把 bot 铺到集群各节点，可选按序起一轮巡查。

.DESCRIPTION
    节点、二进制路径、systemd unit 都已在运维侧配好，脚本只管三件事：
    交叉编译 -> 传过去 -> （可选）按序启动。

    节点清单改下面的 Master 与 Hosts 变量即可。

.PARAMETER Start
    换完二进制后按序起一轮：先 master，再其余节点。

.PARAMETER DryRun
    隐含 -Start。master 以演练模式跑：不写库，但飞书通知与不可信结果 Issue 照发。

.PARAMETER Plan
    纯预演：只做只读探测（ssh uname 探架构），所有写操作只打印不执行。
    用来确认「会往哪台机器传什么、跑哪条命令」，不碰任何节点。

.EXAMPLE
    .\deploy-all.ps1              # 只更新二进制（下次 timer 触发即生效）

.EXAMPLE
    .\deploy-all.ps1 -Plan        # 先看看会做什么，不动任何节点

.EXAMPLE
    .\deploy-all.ps1 -Start       # 更新后按序起一轮

.EXAMPLE
    .\deploy-all.ps1 -DryRun      # 演练一轮：不写库

.NOTES
    需要本机有 go（交叉编译）、ssh/scp（Windows 10+ 自带 OpenSSH 客户端）、git（取版本号）。
    远端节点需能免密 ssh（BatchMode），否则会在探测架构那步失败。
#>
[CmdletBinding()]
param(
    [switch]$Start,
    [switch]$DryRun,
    [switch]$Plan,
    [switch]$Help
)

# 用法直接内嵌：靠 Get-Help 解析注释块在未注册脚本上不稳，-Help 必须每次都可用。
$Usage = @'
用法：
  .\deploy-all.ps1              # 只更新二进制（下次 timer 触发即生效）
  .\deploy-all.ps1 -Plan        # 纯预演：只打印会做什么，不动任何节点
  .\deploy-all.ps1 -Start       # 更新后按序起一轮：先 master，再其余节点
  .\deploy-all.ps1 -DryRun      # 同上，但 master 以演练模式跑：不写库（Issue/通知照发）

节点清单改脚本顶部的 Master 与 Hosts 变量。
'@

if ($Help) { Write-Host $Usage; exit 0 }

$ErrorActionPreference = 'Continue'

if ($DryRun) { $Start = $true }   # 演练要见证一轮跑完才有意义

# —— 集群拓扑 ——
$Master     = 'tvhk'                        # master 机：先起 automaster
$Hosts      = @('opiz3', 'ymqc', 'tvhk')    # 全部节点（含 master 自己）
$BotPath    = '/root/travellings-autocheck/bot'
$RepoDir    = $PSScriptRoot
$OutDir     = Join-Path $RepoDir 'dist'

# master 的 unit 名，以及演练时挂临时 drop-in 的目录。
$MasterUnit   = 'automaster'
$MasterDropIn = '/etc/systemd/system/' + $MasterUnit + '.service.d'

$script:Plan = [bool]$Plan

function Get-Version {
    if ($env:VERSION) { return $env:VERSION }
    # git 不在 PATH 时直接退回 dev，不要让整条命令抛异常。
    if (-not (Get-Command git -ErrorAction SilentlyContinue)) { return 'dev' }
    $v = & git -C $RepoDir describe --tags --always --dirty 2>$null
    if ($LASTEXITCODE -eq 0 -and $v) { return ($v -join '').Trim() }
    return 'dev'
}

# 只读探测：真执行。stderr 也收进来——失败时要能告诉人真实原因
# （host key 未接受 / 网络不通 / 权限拒绝），而不是一句含糊的「失败」。
function Invoke-Probe {
    param([string]$HostName, [string]$Command)
    $out = & ssh -o BatchMode=yes -o ConnectTimeout=10 $HostName $Command 2>&1
    $code = $LASTEXITCODE
    $text = ($out | ForEach-Object { $_.ToString() }) -join [string][char]10
    return @{ Code = $code; Output = $text }
}

# 写操作：Plan 模式只打印。这是脚本唯一的「动手」出口，所以闸门放在这里。
function Invoke-Write {
    param([string]$HostName, [string]$Command)
    if ($script:Plan) {
        Write-Host ('      [plan] ssh ' + $HostName + ' ' + $Command)
        return @{ Code = 0; Output = '' }
    }
    $out = & ssh -o BatchMode=yes -o ConnectTimeout=10 $HostName $Command 2>&1
    $code = $LASTEXITCODE
    $text = ($out | ForEach-Object { $_.ToString() }) -join [string][char]10
    return @{ Code = $code; Output = $text }
}

# 探测架构：节点自己 uname -m 回答，不靠人记。
function Get-RemoteArch {
    param([string]$HostName)
    $r = Invoke-Probe $HostName 'uname -s; uname -m'
    if ($r.Code -ne 0) {
        # 「连不上」和「架构不认识」必须分开报：前者是运维问题（host key 未接受 / 网络），
        # 后者是脚本问题（要补架构映射）。混成一句会让人往错的方向查半天。
        $why = @($r.Output -split "`r?`n" | Where-Object { $_ -ne '' })
        if ($why.Count -gt 0) { return @{ Arch = $null; Err = $why[$why.Count - 1] } }
        return @{ Arch = $null; Err = 'ssh 退出码 ' + $r.Code }
    }
    $lines = @($r.Output -split "`r?`n" | Where-Object { $_ -ne '' })
    if ($lines.Count -lt 2) { return @{ Arch = $null; Err = 'uname 输出不完整' } }
    $pair = $lines[0].Trim() + '/' + $lines[1].Trim()
    $arch = $null
    switch ($pair) {
        'Linux/x86_64'  { $arch = 'amd64' }
        'Linux/amd64'   { $arch = 'amd64' }
        'Linux/aarch64' { $arch = 'arm64' }
        'Linux/arm64'   { $arch = 'arm64' }
        'Linux/armv7l'  { $arch = 'armv7' }
        'Linux/armv7'   { $arch = 'armv7' }
        'Linux/armv6l'  { $arch = 'armv6' }
        'Linux/i386'    { $arch = '386' }
        'Linux/i686'    { $arch = '386' }
    }
    if (-not $arch) { return @{ Arch = $null; Err = '不支持的目标 ' + $pair } }
    return @{ Arch = $arch; Err = $null }
}

# 按架构编译一次，多台同架构复用；混合架构各有一份产物。
$script:Built = @{}
function Build-For {
    param([string]$Token)
    $out = Join-Path $OutDir ('bot-linux-' + $Token)
    if ($script:Built.ContainsKey($Token)) { return $out }

    # 32 位 ARM 必须显式给 GOARM，否则默认 v6：armv7 系统上会非法指令。
    $goarch = $Token
    $goarm  = ''
    switch ($Token) {
        'armv7' { $goarch = 'arm'; $goarm = '7' }
        'armv6' { $goarch = 'arm'; $goarm = '6' }
    }

    New-Item -ItemType Directory -Force -Path $OutDir | Out-Null
    # 编译用的环境变量用完必须还原，否则会污染同一会话里的后续命令。
    $saved = @{
        CGO_ENABLED = $env:CGO_ENABLED; GOOS = $env:GOOS
        GOARCH = $env:GOARCH; GOARM = $env:GOARM
    }
    Write-Host ('   交叉编译 linux/' + $Token + ' ...')
    $code = 1
    try {
        $env:CGO_ENABLED = '0'
        $env:GOOS = 'linux'
        $env:GOARCH = $goarch
        if ($goarm) { $env:GOARM = $goarm } else { Remove-Item Env:GOARM -ErrorAction SilentlyContinue }
        Push-Location $RepoDir
        try {
            & go build -trimpath -ldflags ('-s -w -X main.botVersion=' + $script:Version) -o $out .
            $code = $LASTEXITCODE
        } finally { Pop-Location }
    } finally {
        foreach ($k in $saved.Keys) {
            if ($null -eq $saved[$k]) { Remove-Item ('Env:' + $k) -ErrorAction SilentlyContinue }
            else { Set-Item ('Env:' + $k) $saved[$k] }
        }
    }
    if ($code -ne 0) { return $null }
    $script:Built[$Token] = $true
    return $out
}

# 撤掉演练 drop-in。必须幂等：残留一份就是个定时炸弹——
# 下一轮 timer 拉起的 master 也会不写库，还没人会想到是上次演练留下的。
$script:RehearsalActive = $false
function Clear-Rehearsal {
    if (-not $script:RehearsalActive) { return $true }
    $cmd = 'rm -f ' + $MasterDropIn + '/90-dry-run.conf; systemctl daemon-reload'
    $r = Invoke-Write $Master $cmd
    if ($r.Code -ne 0) { return $false }
    $script:RehearsalActive = $false
    return $true
}

$script:Version = Get-Version
Write-Host ('== 版本 ' + $script:Version + '，节点 ' + ($Hosts -join ' ') + ' ==')
if ($script:Plan) { Write-Host '   [plan 模式] 不做任何写操作，只打印将执行的远端命令' }

$failed = @()
try {
    foreach ($h in $Hosts) {
        Write-Host ('== ' + $h + ' ==')
        $det = Get-RemoteArch $h
        if (-not $det.Arch) {
            Write-Host ('   x ' + $det.Err)
            $failed += $h
            continue
        }
        $arch = $det.Arch
        Write-Host ('   架构 ' + $arch)

        $bin = Build-For $arch
        if (-not $bin) { Write-Host '   x 编译失败'; $failed += $h; continue }

        $sum = (Get-FileHash -Path $bin -Algorithm SHA256).Hash.ToLower()

        # 传临时文件 -> 校验 -> 原子 rename：断线不会把线上二进制切成半截。
        $tmp = '/tmp/bot.deploy.' + $PID
        if ($script:Plan) {
            Write-Host ('      [plan] scp ' + $bin + ' ' + $h + ':' + $tmp)
        } else {
            & scp -o BatchMode=yes -o ConnectTimeout=10 $bin ($h + ':' + $tmp) 2>$null
            if ($LASTEXITCODE -ne 0) { Write-Host '   x 传输失败'; $failed += $h; continue }
        }

        # 远端自己算一遍哈希再比，省得多层引号嵌套。
        $r = Invoke-Probe $h ('sha256sum ' + $tmp)
        $ok = $true
        if ($script:Plan) {
            Write-Host '      [plan] 校验哈希（Plan 模式下跳过）'
        } else {
            $got = $null
            if ($r.Code -eq 0 -and $r.Output) { $got = ($r.Output -split '\s+')[0].Trim().ToLower() }
            if ($got -ne $sum) {
                Write-Host '   x 校验失败（传输损坏）'
                Invoke-Write $h ('rm -f ' + $tmp) | Out-Null
                $failed += $h
                $ok = $false
            }
        }
        if (-not $ok) { continue }

        $install = 'set -e; chmod 755 ' + $tmp + '; mv -f ' + $tmp + ' ' + $BotPath + '; ' + $BotPath + ' --version'
        $r = Invoke-Write $h $install
        if ($r.Code -ne 0) {
            Write-Host ('   x 安装失败：' + $r.Output)
            $failed += $h
            continue
        }
    }

    # —— 可选：按序起一轮 ——
    # 这一步能「先 master 后 worker」串行，靠的是 unit 配了 Type=notify：
    # systemctl start 要等 READY=1 才返回，master 一 listen 就报就绪，于是这里
    # 拿到的返回 = master 真的在收任务了。若 unit 还是 Type=oneshot，
    # systemctl start 会一直等到整轮跑完才返回——那时再起 worker 已经没活可拉。
    if ($Start -and $failed.Count -eq 0) {
        Write-Host ''
        Write-Host '== 启动 =='
        if ($DryRun) {
            # unit 的 ExecStart 写死了 --write，命令行改不了；systemd 又不继承 manager 环境
            # （PassEnvironment 是唯一的显式通道），所以只能临时挂 drop-in 注 MS_DRY_RUN=1。
            # master 在 exec 那一刻就拿到了变量，之后撤 drop-in 不影响已在跑的进程。
            # drop-in 内容走 base64：远端解码写文件，全程纯 ASCII、没有引号嵌套。
            Write-Host ('   ' + $Master + ': 注入 MS_DRY_RUN=1（演练：不写库，Issue 照开）')
            $conf = '[Service]' + [char]10 + 'Environment=MS_DRY_RUN=1' + [char]10
            $b64 = [Convert]::ToBase64String([Text.Encoding]::UTF8.GetBytes($conf))
            $inject = 'set -e; mkdir -p ' + $MasterDropIn + '; echo ' + $b64 + ' | base64 -d > ' + $MasterDropIn + '/90-dry-run.conf; systemctl daemon-reload'
            $r = Invoke-Write $Master $inject
            if ($r.Code -ne 0) {
                Write-Host ('   x ' + $Master + ' 注入演练模式失败：' + $r.Output)
                throw 'inject failed'
            }
            $script:RehearsalActive = $true
        }
        Write-Host ('   ' + $Master + ': systemctl start ' + $MasterUnit)
        $r = Invoke-Write $Master ('systemctl start ' + $MasterUnit)
        if ($r.Code -ne 0) {
            Write-Host ('   x ' + $Master + ' 启动失败：' + $r.Output)
            throw 'master start failed'
        }
        foreach ($h in $Hosts) {
            if ($h -eq $Master) { continue }
            Write-Host ('   ' + $h + ': systemctl start autocheck')
            $r = Invoke-Write $h 'systemctl start autocheck'
            if ($r.Code -ne 0) { Write-Host ('   ! ' + $h + ' 启动有告警（可能已在跑）：' + $r.Output) }
        }
        if ($DryRun) {
            Write-Host ('   ' + $Master + ': 撤离演练模式')
            if (-not (Clear-Rehearsal)) {
                Write-Host ('   ! ' + $Master + ' 撤离失败，请手工删 ' + $MasterDropIn + '/90-dry-run.conf')
            }
        }
    }
} finally {
    if ($DryRun -and $script:RehearsalActive) {
        # 走到这里说明中途抛异常（注入成功但启动失败）。drop-in 留着会让下一轮静默不写库，
        # 必须让运维看见——所以先尝试删，再把结果说出来。
        if (Clear-Rehearsal) { Write-Host '   已自动撤离演练模式' }
        else { Write-Host ('   ! 撤离失败，请手工删 ' + $MasterDropIn + '/90-dry-run.conf') }
    }
}

Write-Host ''
if ($failed.Count -gt 0) {
    Write-Host ('失败 ' + $failed.Count + ' 台: ' + ($failed -join ' '))
    exit 1
}
if ($DryRun) { Write-Host '全部完成，已以演练模式跑完一轮（未写库）' }
elseif ($Start) { Write-Host '全部完成，已启动一轮' }
else { Write-Host '全部完成' }
