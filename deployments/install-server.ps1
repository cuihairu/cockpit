# Cockpit Server Windows install script
# Run as administrator: .\install-server.ps1

#requires -RunAsAdministrator

param(
    [string]$InstallDir = "C:\Program Files\Cockpit",
    [string]$ReleaseVersion = "latest",
    [string]$BinaryUrl = "",
    [string]$AdminUsername = "admin",
    [string]$AdminPassword = ""
)

Write-Host "Cockpit Server 安装脚本" -ForegroundColor Cyan
Write-Host "======================" -ForegroundColor Cyan
Write-Host ""

# Detect architecture
$arch = if ([Environment]::Is64BitOperatingSystem) { "amd64" } else { "386" }
Write-Host "系统架构: $arch" -ForegroundColor Green

# Create the install directory
Write-Host "创建安装目录: $InstallDir" -ForegroundColor Yellow
if (!(Test-Path $InstallDir)) {
    New-Item -ItemType Directory -Path $InstallDir -Force | Out-Null
}

# Download the binary
$binaryName = "cockpit-windows-$arch.exe"
if ([string]::IsNullOrEmpty($BinaryUrl)) {
    $BinaryUrl = "https://github.com/cuihairu/cockpit/releases/download/$ReleaseVersion/$binaryName"
}

$binaryPath = "$InstallDir\cockpit.exe"

Write-Host "下载: $BinaryUrl" -ForegroundColor Yellow
try {
    Invoke-WebRequest -Uri $BinaryUrl -OutFile $binaryPath -UseBasicParsing
} catch {
    Write-Host "下载失败: $_" -ForegroundColor Red
    exit 1
}

# Create the data directory
$dataDir = "C:\ProgramData\Cockpit"
if (!(Test-Path $dataDir)) {
    New-Item -ItemType Directory -Path $dataDir -Force | Out-Null
}

# Set required environment variables
if ([string]::IsNullOrEmpty($AdminPassword)) {
    $AdminPassword = Read-Host "请输入管理员初始密码（至少 8 位）"
}
if ($AdminPassword.Length -lt 8) {
    Write-Host "管理员密码至少需要 8 位" -ForegroundColor Red
    exit 1
}
[Environment]::SetEnvironmentVariable("ADMIN_USERNAME", $AdminUsername, "Machine")
[Environment]::SetEnvironmentVariable("ADMIN_PASSWORD", $AdminPassword, "Machine")
$env:ADMIN_USERNAME = $AdminUsername
$env:ADMIN_PASSWORD = $AdminPassword

# Create the config file
$configPath = "$dataDir\config.yaml"
if (!(Test-Path $configPath)) {
    @"
# Cockpit Server Configuration
server:
  host: 0.0.0.0
  port: 9000
  static_dir: "C:/ProgramData/Cockpit/web"
  agent_registration:
    allow_unknown: false
    allow_secretless: false
    enrollment_secret: "`${AGENT_ENROLLMENT_SECRET}"

database:
  path: "C:/ProgramData/Cockpit/cockpit.db"

inventory:
  path: "C:/ProgramData/Cockpit/inventory.yaml"
  watch: false

jwt:
  secret: change-me-in-production
  expiration: 24h

email:
  enabled: false

notification:
  enabled: false

agent:
  api_key_header: X-API-Key
"@ | Out-File -FilePath $configPath -Encoding UTF8
    Write-Host "配置文件: $configPath" -ForegroundColor Green
}

# Create the service
Write-Host "注册 Windows 服务..." -ForegroundColor Yellow

# Remove the old service first (if present)
$serviceName = "CockpitServer"
if (Get-Service -Name $serviceName -ErrorAction SilentlyContinue) {
    Write-Host "删除旧服务..." -ForegroundColor Yellow
    Stop-Service -Name $serviceName -Force
    Remove-Service -Name $serviceName
    Start-Sleep -Seconds 2
}

# Create the new service
$executablePath = $binaryPath
$arguments = "server -config `"$configPath`""

try {
    New-Service -Name $serviceName `
        -BinaryPathName "`"$executablePath`" $arguments" `
        -DisplayName "Cockpit Infrastructure Management Server" `
        -Description "Personal hybrid infrastructure management platform" `
        -StartupType Automatic
} catch {
    Write-Host "创建服务失败: $_" -ForegroundColor Red
    exit 1
}

# Configure service recovery options
Write-Host "配置服务恢复策略..." -ForegroundColor Yellow
& sc.exe failure $serviceName reset= 86400 actions= restart/5000/restart/10000/restart/20000

# Start the service
Write-Host "启动服务..." -ForegroundColor Yellow
try {
    Start-Service -Name $serviceName
    Start-Sleep -Seconds 2

    $service = Get-Service -Name $serviceName
    if ($service.Status -eq "Running") {
        Write-Host "服务已启动!" -ForegroundColor Green
    } else {
        Write-Host "服务状态: $($service.Status)" -ForegroundColor Yellow
        Write-Host "请检查事件查看器获取详细错误信息" -ForegroundColor Yellow
    }
} catch {
    Write-Host "启动服务失败: $_" -ForegroundColor Red
    Write-Host "手动启动: Start-Service -Name $serviceName" -ForegroundColor Yellow
}

# Add the firewall rule
Write-Host "配置防火墙..." -ForegroundColor Yellow
try {
    New-NetFirewallRule -DisplayName "Cockpit Server" `
        -Direction Inbound `
        -LocalPort 9000 `
        -Protocol TCP `
        -Action Allow `
        -Profile Any `
        -ErrorAction SilentlyContinue
    Write-Host "防火墙规则已添加" -ForegroundColor Green
} catch {
    Write-Host "防火墙配置失败（可能需要手动配置）: $_" -ForegroundColor Yellow
}

Write-Host ""
Write-Host "安装完成!" -ForegroundColor Green
Write-Host ""
Write-Host "管理命令:" -ForegroundColor Cyan
Write-Host "  查看状态: Get-Service -Name $serviceName" -ForegroundColor White
Write-Host "  启动服务: Start-Service -Name $serviceName" -ForegroundColor White
Write-Host "  停止服务: Stop-Service -Name $serviceName" -ForegroundColor White
Write-Host "  重启服务: Restart-Service -Name $serviceName" -ForegroundColor White
Write-Host "  查看日志: Get-EventLog -LogName Application -Source $serviceName -Newest 50" -ForegroundColor White
Write-Host "  卸载服务: & sc.exe delete $serviceName" -ForegroundColor White
Write-Host ""
Write-Host "Web UI: http://localhost:9000" -ForegroundColor Cyan
