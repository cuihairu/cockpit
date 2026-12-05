# Cockpit Agent one-shot installer (Windows PowerShell 5.1+ / pwsh)
#
# For GUI installs prefer cockpit-agent-setup-nightly.exe from the nightly release (Inno
# Setup installer: install dir/start menu/desktop shortcut/service autostart on boot/uninstaller in one step).
# This script is the no-GUI/scripted bulk install path, capability-equivalent (service registration via the agent's own
# `service install` subcommand with full SCM protocol answers).
#
# Fetches the cockpit-agent matching the local architecture from the daily build (nightly
# release, anonymous direct download) and installs it, optionally registering a Windows service (autostart).
#
# Usage:
#   # One-liner (auto-detects architecture, installs to the current user dir, no admin needed):
#   irm https://raw.githubusercontent.com/cuihairu/cockpit/main/install.ps1 | iex
#
#   # With parameters (registers a Windows service, needs admin PowerShell):
#   & ([scriptblock]::Create((irm https://raw.githubusercontent.com/cuihairu/cockpit/main/install.ps1))) `
#       -WithService -ServerUrl "wss://cockpit.cuihairu.site/ws"
#
#   # Silent install (zero interaction; without -ServerUrl it prints manual config instructions after install):
#   & ([scriptblock]::Create((irm <this script URL>))) -Silent -ServerUrl "cockpit.cuihairu.site"
#
#   # Use environment variables when passing params through the pipe is inconvenient:
#   $env:COCKPIT_WITH_SERVICE='1'; $env:COCKPIT_SERVER='wss://...'; irm <url> | iex
#
# Idempotent: re-running upgrades in place (overwrites the binary; a registered service is restarted to load the new version).
#requires -Version 5.1

param(
    [string]$ServerUrl = $env:COCKPIT_SERVER,
    [string]$AgentId = $env:COCKPIT_AGENT_ID,
    [string]$Secret = $env:COCKPIT_SECRET,
    [string]$Region = $env:COCKPIT_REGION,
    [string]$Zone = $env:COCKPIT_ZONE,
    [string]$Labels = $env:COCKPIT_LABELS,
    [string]$InstallDir = $env:COCKPIT_INSTALL_DIR,
    [switch]$WithService = ($env:COCKPIT_WITH_SERVICE -eq '1'),
    [switch]$Silent = ($env:COCKPIT_SILENT -eq '1')
)

$ErrorActionPreference = 'Stop'
$Repo = if ($env:COCKPIT_REPO) { $env:COCKPIT_REPO } else { 'cuihairu/cockpit' }
$ReleaseTag = if ($env:COCKPIT_RELEASE) { $env:COCKPIT_RELEASE } else { 'nightly' }
$ServiceName = 'CockpitAgent'

function Test-IsAdmin {
    $id = [Security.Principal.WindowsIdentity]::GetCurrent()
    return (New-Object Security.Principal.WindowsPrincipal($id)).IsInRole(
        [Security.Principal.WindowsBuiltInRole]::Administrator)
}

# Pure logic helpers (arch/asset name/URL/start args), testable outside a Windows environment
function Get-AgentArch {
    # 32-bit PowerShell on a 64-bit OS reports PROCESSOR_ARCHITECTURE as x86; the real arch is in W6432
    $pa = $env:PROCESSOR_ARCHITECTURE
    if ($env:PROCESSOR_ARCHITEW6432) { $pa = $env:PROCESSOR_ARCHITEW6432 }
    switch ($pa) {
        'AMD64' { return 'amd64' }
        'ARM64' { return 'arm64' }
        'x86'   { throw "不支持的架构: 32 位 x86 —— nightly 未提供 windows-386 产物" }
        default { throw "不支持的架构: $pa —— 已支持: AMD64(x86_64)、ARM64" }
    }
}

function Get-AssetUrl {
    param([string]$Arch)
    return "https://github.com/$Repo/releases/download/$ReleaseTag/cockpit-agent-windows-$Arch-$ReleaseTag.zip"
}

function ConvertTo-ServerUrl {
    # Normalize server address: domain/IP[:port] -> wss://<addr>/ws (a bare address defaults to wss --
    # the server fronts nginx, which 301s port 80 to https, and the ws:// handshake does not follow redirects and fails);
    # a full ws(s):// address is kept as-is with the /ws path appended. Returns $null on invalid input
    param([string]$Value)
    $s = "$Value".Trim()
    if (-not $s) { return $null }
    if ($s -match '^(?i)wss?://') {
        $s = $s.TrimEnd('/')
        if ($s -notmatch '/ws$') {
            $s = $s + '/ws'
        }
        return $s
    }
    # domain / IPv4[:port]
    if ($s -notmatch '^[A-Za-z0-9._-]+(:\d{1,5})?$' -and $s -notmatch '^\[[0-9A-Fa-f:]+\](:\d{1,5})?$') {
        return $null
    }
    if ($s -match ':') {
        $port = ($s -split ':')[-1]
        if ($port -match '^\d+$' -and ([int]$port -lt 1 -or [int]$port -gt 65535)) { return $null }
    }
    return "wss://$s/ws"
}

function Test-ServerInConfig {
    # Verify the SERVER_URL line in config.env exactly equals the expected value
    param([string]$ConfigPath, [string]$Expected)
    if (-not (Test-Path $ConfigPath)) { return $false }
    return [bool](Select-String -Path $ConfigPath -Pattern ("^SERVER_URL=" + [regex]::Escape($Expected) + "$") -Quiet)
}

function Build-StartArgs {
    # Service start args (one-to-one with the cockpit-agent start flag set).
    # Returns raw values without pre-quoting: the call site is a native PowerShell invoke `& $exe @args`,
    # PowerShell escapes per argv semantics itself; pre-quoting would pass a literal " into the Go
    # flag value (quoting was only needed when the old version assembled the BinaryPathName string; that path is retired)
    if ([string]::IsNullOrEmpty($ServerUrl)) { throw "注册服务需要 -ServerUrl（或既有 $ServiceName 服务）" }
    $startArgs = @('start', '-server', $ServerUrl)
    if (-not [string]::IsNullOrEmpty($AgentId)) { $startArgs += @('-id', $AgentId) }
    if (-not [string]::IsNullOrEmpty($Secret)) { $startArgs += @('-secret', $Secret) }
    if (-not [string]::IsNullOrEmpty($Region)) { $startArgs += @('-region', $Region) }
    if (-not [string]::IsNullOrEmpty($Zone)) { $startArgs += @('-zone', $Zone) }
    if (-not [string]::IsNullOrEmpty($Labels)) { $startArgs += @('-labels', $Labels) }
    return $startArgs
}

function Write-Step($msg) { Write-Host $msg -ForegroundColor Yellow }

try {
    Write-Host "Cockpit Agent 一键安装" -ForegroundColor Cyan
    Write-Host "======================" -ForegroundColor Cyan

    # WinPS 5.1 may not enable TLS1.2 by default (required for GitHub downloads)
    if ([Net.ServicePointManager]::SecurityProtocol -band [Net.SecurityProtocolType]::Tls12 -eq 0) {
        [Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12
    }

    $isAdmin = Test-IsAdmin
    $arch = Get-AgentArch
    $assetUrl = Get-AssetUrl -Arch $arch

    # Install dir: registering a service with admin rights -> system dir; otherwise the current user dir (no admin needed)
    if ([string]::IsNullOrEmpty($InstallDir)) {
        if ($WithService -and $isAdmin) {
            $InstallDir = 'C:\Program Files\CockpitAgent'
        } else {
            $InstallDir = Join-Path $env:LOCALAPPDATA 'Programs\Cockpit\bin'
        }
    }

    Write-Host ""
    Write-Host "  架构: $arch"
    Write-Host "  安装目录: $InstallDir"
    Write-Host "  来源: $assetUrl"
    Write-Host ""

    # Stop the existing service before downloading (Windows cannot overwrite a running exe)
    $svc = Get-Service -Name $ServiceName -ErrorAction SilentlyContinue
    if ($svc -and $svc.Status -ne 'Stopped') {
        if (-not $isAdmin) {
            throw "检测到正在运行的 $ServiceName 服务，升级需以管理员身份重跑本脚本"
        }
        Write-Step "停止既有 $ServiceName 服务..."
        Stop-Service -Name $ServiceName -Force
    }

    Write-Step "下载 nightly 产物..."
    $tmpZip = Join-Path ([IO.Path]::GetTempPath()) "cockpit-agent-$([guid]::NewGuid().ToString()).zip"
    $tmpDir = Join-Path ([IO.Path]::GetTempPath()) ("cockpit-agent-" + [guid]::NewGuid().ToString())
    try {
        Invoke-WebRequest -Uri $assetUrl -OutFile $tmpZip -UseBasicParsing
    } catch {
        throw "下载失败: $assetUrl`n  - 404：该平台（windows-$arch）的 nightly 产物可能尚未生成——每日构建在近 24h 有提交时于 00:00 UTC 重建；`n  - 网络问题：$($_.Exception.Message)"
    }
    Expand-Archive -Path $tmpZip -DestinationPath $tmpDir -Force
    $srcExe = Join-Path $tmpDir 'cockpit-agent.exe'
    if (-not (Test-Path $srcExe)) { throw "解包异常：包内未找到 cockpit-agent.exe" }

    Write-Step "安装到 $InstallDir ..."
    if (-not (Test-Path $InstallDir)) { New-Item -ItemType Directory -Path $InstallDir -Force | Out-Null }
    $binPath = Join-Path $InstallDir 'cockpit-agent.exe'
    Copy-Item -Path $srcExe -Destination $binPath -Force
    Remove-Item $tmpZip, $tmpDir -Recurse -Force -ErrorAction SilentlyContinue

    # User PATH (idempotent: skipped if already present)
    $userPath = [Environment]::GetEnvironmentVariable('Path', 'User')
    if ([string]::IsNullOrEmpty($userPath)) {
        [Environment]::SetEnvironmentVariable('Path', $InstallDir, 'User')
        Write-Host "已写入用户 PATH: $InstallDir" -ForegroundColor Green
    } elseif ("$userPath;" -notlike "*$InstallDir;*") {
        [Environment]::SetEnvironmentVariable('Path', "$userPath;$InstallDir", 'User')
        Write-Host "已加入用户 PATH: $InstallDir（新开终端生效）" -ForegroundColor Green
    }
    if ($env:Path -notlike "*$InstallDir*") { $env:Path += ";$InstallDir" }

    # Post-install verification
    $ver = & $binPath --version 2>$null
    if ($LASTEXITCODE -ne 0 -or -not ($ver -match '^Cockpit Agent v')) {
        throw "安装后验证失败：$binPath --version 输出异常"
    }
    Write-Host "已安装: $ver -> $binPath" -ForegroundColor Green

    # Server address resolution: explicit param > interactive prompt; registering a service without an address fails and stops
    if (-not [string]::IsNullOrEmpty($ServerUrl)) {
        $normalized = ConvertTo-ServerUrl $ServerUrl
        if (-not $normalized) {
            throw "无效的服务端地址: $ServerUrl（应为 域名[:端口] 或完整 ws(s):// URL）"
        }
        $ServerUrl = $normalized
        Write-Host "服务端地址: $ServerUrl" -ForegroundColor White
    } else {
        $interactive = (-not $Silent) -and [Environment]::UserInteractive
        if ($interactive) {
            $tries = 3
            while ($tries -gt 0) {
                $addrInput = Read-Host "请输入 Cockpit 服务端地址（域名或 IP，例: cockpit.cuihairu.site 或 10.0.0.5:9000；完整 wss:// 地址亦可；直接回车跳过）"
                $addrInput = "$addrInput".Trim()
                if (-not $addrInput) { break }
                $normalized = ConvertTo-ServerUrl $addrInput
                if ($normalized) {
                    $ServerUrl = $normalized
                    Write-Host "服务端地址: $ServerUrl" -ForegroundColor White
                    break
                }
                Write-Host "[警告] 地址格式无效: $addrInput（应为 域名[:端口] 或完整 ws(s):// URL）" -ForegroundColor Yellow
                $tries--
            }
        }
        if ([string]::IsNullOrEmpty($ServerUrl) -and $WithService) {
            throw "注册服务需要 -ServerUrl=<域名或IP>，或以交互方式输入"
        }
    }

    # Explicit server address with an existing service -> re-register to refresh start args (Windows service args are baked into
    # BinaryPathName; editing the config file alone has no effect, so re-registration is required)
    $needRegister = $WithService -or ($svc -and -not [string]::IsNullOrEmpty($ServerUrl))

    # Service registration (optional, needs admin)
    if ($needRegister) {
        if (-not $isAdmin) {
            throw "注册/更新 Windows 服务需要管理员权限——请以管理员身份运行 PowerShell 后重试"
        }
        if (-not $ServerUrl -and -not $svc) {
            throw "注册服务需要 -ServerUrl（或已注册过 $ServiceName 服务）"
        }

        $startArgs = Build-StartArgs
        # Service registration is delegated to the agent's own subcommand (the binary answers the SCM protocol inline:
        # StartServiceCtrlDispatcher + state machine within 60s, auto-restart on failure 5s/10s/20s).
        # The legacy New-Service approach hanging `start` directly gets killed by SCM as unresponsive -- that path is retired.
        # When already registered the agent upgrades in place: stop service -> refresh start args (BinaryPathName) -> restart
        Write-Step "注册/升级 Windows 服务 $ServiceName（Automatic + 失败自动重启）..."
        $svcArgs = @('service', 'install') + ($startArgs | Select-Object -Skip 1)
        & $binPath @svcArgs
        if ($LASTEXITCODE -ne 0) { throw "service install 失败（exit $LASTEXITCODE）" }

        # Persist connection info (after changing service args via config, re-run this script to re-register)
        $configDir = 'C:\ProgramData\CockpitAgent'
        if (-not (Test-Path $configDir)) { New-Item -ItemType Directory -Path $configDir -Force | Out-Null }
        @"
SERVER_URL=$ServerUrl
AGENT_ID=$AgentId
SECRET=$Secret
REGION=$Region
ZONE=$Zone
LABELS=$Labels
"@ | Out-File -FilePath (Join-Path $configDir 'config.env') -Encoding ASCII

        Write-Step "确认服务状态..."
        & $binPath service status
        $svc = Get-Service -Name $ServiceName
        if ($svc.Status -eq 'Running') {
            Write-Host "服务已启动: $ServiceName（Automatic + 失败自动重启）" -ForegroundColor Green
        } else {
            Write-Host "服务状态: $($svc.Status)——请检查事件查看器" -ForegroundColor Yellow
        }
    } elseif ($svc) {
        # No registration requested but the service exists (and no explicit address): restart to load the new version (re-run = upgrade)
        if (-not $isAdmin) {
            Write-Host "检测到既有 $ServiceName 服务但当前非管理员——新版本将在下次服务重启时生效" -ForegroundColor Yellow
        } else {
            Write-Step "重启既有 $ServiceName 服务以加载新版本..."
            Restart-Service -Name $ServiceName
            Write-Host "服务已重启: $ServiceName" -ForegroundColor Green
        }
    } elseif (-not [string]::IsNullOrEmpty($ServerUrl)) {
        # Service not registered and server address known: write user-level connection config (persisted at install time)
        $configDir = Join-Path $env:APPDATA 'CockpitAgent'
        if (-not (Test-Path $configDir)) { New-Item -ItemType Directory -Path $configDir -Force | Out-Null }
        $userConfig = Join-Path $configDir 'config.env'
        @"
SERVER_URL=$ServerUrl
AGENT_ID=$AgentId
SECRET=$Secret
REGION=$Region
ZONE=$Zone
LABELS=$Labels
"@ | Out-File -FilePath $userConfig -Encoding ASCII
        if (-not (Test-ServerInConfig $userConfig $ServerUrl)) {
            throw "配置写入校验失败: $userConfig 中未找到 SERVER_URL=$ServerUrl"
        }
        Write-Host "连接配置已写入: $userConfig（SERVER_URL=$ServerUrl）" -ForegroundColor Green
    }

    Write-Host ""
    Write-Host "完成。下一步:" -ForegroundColor Cyan
    if (-not $needRegister) {
        Write-Host "  注册 Windows 服务（管理员 PowerShell）:" -ForegroundColor White
        Write-Host "    & ([scriptblock]::Create((irm <本脚本URL>))) -WithService -ServerUrl `"wss://cockpit.cuihairu.site/ws`"" -ForegroundColor White
        if (-not [string]::IsNullOrEmpty($ServerUrl)) {
            Write-Host "  或手动启动: cockpit-agent start -server $ServerUrl" -ForegroundColor White
        } else {
            Write-Host "  未配置服务端地址——之后自己手动执行配置:" -ForegroundColor White
            Write-Host "    cockpit-agent start -server wss://<你的服务端>/ws（例: wss://cockpit.cuihairu.site/ws）" -ForegroundColor White
            Write-Host "    或重跑本脚本并带 -ServerUrl <域名或IP>（自动写入连接配置）" -ForegroundColor White
        }
    }
    Write-Host "  验证版本: cockpit-agent --version" -ForegroundColor White
    Write-Host "  查看服务: Get-Service -Name $ServiceName" -ForegroundColor White
} catch {
    Write-Host "错误: $_" -ForegroundColor Red
    exit 1
}
