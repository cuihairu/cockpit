#!/bin/bash
set -e

# Cockpit Server installation script
# Usage: sudo ./install-server.sh

RELEASE_VERSION="${RELEASE_VERSION:-latest}"
BINARY_URL="${BINARY_URL:-https://github.com/cuihairu/cockpit/releases/download/${RELEASE_VERSION}}"
DOWNLOAD_URL="${DOWNLOAD_URL:-}"

echo "Cockpit Server 安装脚本"
echo "======================"

# Detect architecture
ARCH=$(uname -m)
case $ARCH in
    x86_64)  ARCH="amd64" ;;
    aarch64) ARCH="arm64" ;;
    armv7l)  ARCH="armv7" ;;
    *)
        echo "不支持的架构: $ARCH"
        exit 1
        ;;
esac

# Detect operating system
OS=$(uname -s | tr '[:upper:]' '[:lower:]')

BINARY_NAME="cockpit-${OS}-${ARCH}"

if [ -z "$DOWNLOAD_URL" ]; then
    DOWNLOAD_URL="${BINARY_URL}/${BINARY_NAME}"
fi

echo "系统: $OS"
echo "架构: $ARCH"
echo "下载地址: $DOWNLOAD_URL"
echo ""

# Check root privileges
if [ "$EUID" -ne 0 ]; then
    echo "请使用 sudo 运行此脚本"
    exit 1
fi

# Create user and group
echo "创建 cockpit 用户..."
if ! id cockpit &>/dev/null; then
    useradd --system --user-group --home-dir /var/lib/cockpit --shell /usr/sbin/nologin cockpit
fi

# Download binary
echo "下载 cockpit..."
TMP_FILE=$(mktemp)
curl -fsSL "$DOWNLOAD_URL" -o "$TMP_FILE"

# Install binary
echo "安装到 /usr/local/bin..."
install -o root -g root -m 755 "$TMP_FILE" /usr/local/bin/cockpit
rm -f "$TMP_FILE"

# Create state directory
echo "创建状态目录..."
mkdir -p /var/lib/cockpit
chown cockpit:cockpit /var/lib/cockpit

# Create config directory and default configuration
echo "创建配置文件..."
mkdir -p /etc/cockpit
if [ ! -f /etc/cockpit/config.yaml ]; then
    cat > /etc/cockpit/config.yaml << 'EOF'
# Cockpit Server Configuration
server:
  host: 0.0.0.0
  port: 9000
  static_dir: /var/lib/cockpit/web
  agent_registration:
    allow_unknown: false
    allow_secretless: false
    enrollment_secret: "${AGENT_ENROLLMENT_SECRET}"

database:
  path: /var/lib/cockpit/cockpit.db

inventory:
  path: /var/lib/cockpit/inventory.yaml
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
EOF
    chown root:cockpit /etc/cockpit/config.yaml
    chmod 640 /etc/cockpit/config.yaml
fi

if [ ! -f /etc/default/cockpit-server ]; then
    cat > /etc/default/cockpit-server << 'EOF'
# Cockpit Server environment
ADMIN_PASSWORD=change-this-password
ADMIN_USERNAME=admin
# PRODUCTION=true
# TOTP_ENCRYPTION_KEY=replace-with-a-strong-random-key
# AGENT_ENROLLMENT_SECRET=replace-with-a-random-enrollment-secret
# ALLOWED_ORIGINS=https://cockpit.example.com
EOF
    chmod 600 /etc/default/cockpit-server
fi

# Install systemd service
echo "安装 systemd 服务..."
cat > /etc/systemd/system/cockpit.service << 'EOF'
[Unit]
Description=Cockpit Server - Infrastructure Management Server
Documentation=https://github.com/cuihairu/cockpit
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
User=cockpit
Group=cockpit
EnvironmentFile=-/etc/default/cockpit-server
ExecStart=/usr/local/bin/cockpit server -config /etc/cockpit/config.yaml
Restart=always
RestartSec=5
StandardOutput=journal
StandardError=journal
SyslogIdentifier=cockpit
NoNewPrivileges=true
PrivateTmp=true
ProtectSystem=strict
ProtectHome=true
ReadWritePaths=/var/lib/cockpit
LimitNOFILE=65536

[Install]
WantedBy=multi-user.target
EOF

# Reload systemd
echo "重载 systemd..."
systemctl daemon-reload

echo ""
echo "安装完成！"
echo ""
echo "下一步:"
echo "  编辑环境: sudo vi /etc/default/cockpit-server"
echo "  编辑配置: sudo vi /etc/cockpit/config.yaml"
echo "  启动服务: sudo systemctl enable --now cockpit"
echo "  查看状态: sudo systemctl status cockpit"
echo "  查看日志: sudo journalctl -u cockpit -f"
echo ""
echo "  Web UI: http://$(hostname -I | awk '{print $1}'):9000"
