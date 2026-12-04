package auth

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/smtp"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/cuihairu/cockpit/internal/config"
)

var (
	// ErrResetTokenInvalid reset token invalid
	ErrResetTokenInvalid = errors.New("invalid or expired reset token")
	// ErrEmailNotConfigured email not configured
	ErrEmailNotConfigured = errors.New("email service not configured")
)

// ResetTokenData reset token data
type ResetTokenData struct {
	UserID    string
	Email     string
	Code      string // 6-digit verification code
	ExpiresAt time.Time
}

// Reset token store (production should use Redis).
// GenerateResetToken starts a background cleanup goroutine, and HTTP handlers
// call it concurrently, so all reads and writes must hold resetTokenMu.
var (
	resetTokenMu    sync.Mutex
	resetTokenStore = make(map[string]*ResetTokenData)
)

// emailConfig global email configuration
var emailConfig *config.EmailConfig
var emailConfigMutex sync.RWMutex

// SetEmailConfig sets the email configuration
func SetEmailConfig(cfg *config.EmailConfig) {
	emailConfigMutex.Lock()
	defer emailConfigMutex.Unlock()
	emailConfig = cfg
}

// Generate a 6-digit numeric verification code
func generateVerificationCode() string {
	b := make([]byte, 3)
	rand.Read(b)
	return fmt.Sprintf("%06d", (int(b[0])<<16|int(b[1])<<8|int(b[2]))%1000000)
}

// GenerateResetToken generates a password reset token and verification code
func GenerateResetToken(userID, email string) (string, string, error) {
	// Generate a 32-byte random token
	tokenBytes := make([]byte, 32)
	if _, err := randRead(tokenBytes); err != nil {
		return "", "", err
	}
	token := hex.EncodeToString(tokenBytes)

	// Generate a 6-digit verification code
	code := generateVerificationCode()

	// Store it (valid for 30 minutes)
	data := &ResetTokenData{
		UserID:    userID,
		Email:     email,
		Code:      code,
		ExpiresAt: time.Now().Add(30 * time.Minute),
	}
	resetTokenMu.Lock()
	resetTokenStore[token] = data
	resetTokenMu.Unlock()

	// Clean up expired tokens
	go cleanupExpiredTokens()

	return token, code, nil
}

// ValidateResetToken validates a reset token
func ValidateResetToken(token string) (*ResetTokenData, error) {
	resetTokenMu.Lock()
	defer resetTokenMu.Unlock()

	data, exists := resetTokenStore[token]
	if !exists {
		return nil, ErrResetTokenInvalid
	}

	if time.Now().After(data.ExpiresAt) {
		delete(resetTokenStore, token)
		return nil, ErrResetTokenInvalid
	}

	return data, nil
}

// ValidateResetCode validates a reset verification code
func ValidateResetCode(token, code string) (*ResetTokenData, error) {
	data, err := ValidateResetToken(token)
	if err != nil {
		return nil, err
	}

	if data.Code != code {
		return nil, ErrResetTokenInvalid
	}

	return data, nil
}

// ConsumeResetToken consumes a reset token (delete it after validation)
func ConsumeResetToken(token string) bool {
	resetTokenMu.Lock()
	defer resetTokenMu.Unlock()

	data, exists := resetTokenStore[token]
	if !exists {
		return false
	}

	if time.Now().After(data.ExpiresAt) {
		delete(resetTokenStore, token)
		return false
	}

	delete(resetTokenStore, token)
	_ = data
	return true
}

// cleanupExpiredTokens cleans up expired tokens
func cleanupExpiredTokens() {
	now := time.Now()

	resetTokenMu.Lock()
	defer resetTokenMu.Unlock()
	for token, data := range resetTokenStore {
		if now.After(data.ExpiresAt) {
			delete(resetTokenStore, token)
		}
	}
}

// GetEmailConfig returns the email configuration (config file preferred, falling back to environment variables)
func GetEmailConfig() *config.EmailConfig {
	emailConfigMutex.RLock()
	defer emailConfigMutex.RUnlock()

	// If already configured via config file, return it directly
	if emailConfig != nil && emailConfig.Enabled {
		cfg := *emailConfig
		cfg.BaseURL = normalizeBaseURL(cfg.BaseURL)
		return &cfg
	}

	// Fall back to environment variables (kept for backwards compatibility)
	smtpUser := os.Getenv("SMTP_USER")
	smtpPass := os.Getenv("SMTP_PASS")
	if smtpUser == "" || smtpPass == "" {
		return nil // email not configured
	}

	return &config.EmailConfig{
		Enabled: true,
		SMTP: &config.SMTPConfig{
			Host:     getEnvOrDefault("SMTP_HOST", "smtp.gmail.com"),
			Port:     parseInt(getEnvOrDefault("SMTP_PORT", "587")),
			Username: smtpUser,
			Password: smtpPass,
			From:     getEnvOrDefault("SMTP_FROM", smtpUser),
			FromName: getEnvOrDefault("SMTP_FROM_NAME", "Cockpit"),
		},
		BaseURL: normalizeBaseURL(getEnvOrDefault("BASE_URL", "http://localhost:9000")),
	}
}

func getEnvOrDefault(key, defaultValue string) string {
	if val := os.Getenv(key); val != "" {
		return val
	}
	return defaultValue
}

func parseInt(s string) int {
	var i int
	fmt.Sscanf(s, "%d", &i)
	return i
}

// SendPasswordResetEmail sends a password reset email
func SendPasswordResetEmail(email, username, code, token string) error {
	cfg := GetEmailConfig()

	// Check the email configuration
	if cfg == nil || !cfg.Enabled || cfg.SMTP == nil || cfg.SMTP.Username == "" || cfg.SMTP.Password == "" {
		return ErrEmailNotConfigured
	}

	// Build the email content
	subject := "重置您的 Cockpit 密码"
	baseURL := normalizeBaseURL(cfg.BaseURL)
	if baseURL == "" {
		baseURL = getBaseURL()
	}
	resetURL := fmt.Sprintf("%s/reset-password?token=%s", baseURL, token)

	body := fmt.Sprintf(`
<!DOCTYPE html>
<html>
<head>
	<meta charset="UTF-8">
	<style>
		body { font-family: Arial, sans-serif; line-height: 1.6; color: #333; }
		.container { max-width: 600px; margin: 0 auto; padding: 20px; }
		.button { display: inline-block; padding: 12px 24px; background: #165DFF; color: white; text-decoration: none; border-radius: 4px; }
		.code { font-size: 24px; font-weight: bold; letter-spacing: 4px; background: #f5f5f5; padding: 16px; text-align: center; border-radius: 4px; }
	</style>
</head>
<body>
	<div class="container">
		<h2>密码重置请求</h2>
		<p>您好，<strong>%s</strong>：</p>
		<p>我们收到了您的密码重置请求。您的验证码是：</p>
		<div class="code">%s</div>
		<p>验证码有效期为 30 分钟。如果这不是您的操作，请忽略此邮件。</p>
		<p>或者点击以下链接直接重置密码：</p>
		<p><a href="%s" class="button">重置密码</a></p>
		<p>如果您无法点击上方按钮，请将以下链接复制到浏览器地址栏：</p>
		<p style="word-break: break-all; color: #666; font-size: 12px;">%s</p>
		<hr style="margin: 20px 0; border: none; border-top: 1px solid #eee;">
		<p style="font-size: 12px; color: #999;">此邮件由系统自动发送，请勿回复。</p>
	</div>
</body>
</html>
`, username, code, resetURL, resetURL)

	// Send the email
	return sendEmail(cfg, []string{email}, subject, body)
}

// sendEmail sends an email
func sendEmail(cfg *config.EmailConfig, to []string, subject, htmlBody string) error {
	smtpCfg := cfg.SMTP
	auth := smtp.PlainAuth("", smtpCfg.Username, smtpCfg.Password, smtpCfg.Host)

	addr := fmt.Sprintf("%s:%d", smtpCfg.Host, smtpCfg.Port)

	// Build the email content
	var content bytes.Buffer
	content.WriteString(fmt.Sprintf("From: %s <%s>\r\n", smtpCfg.FromName, smtpCfg.From))
	content.WriteString(fmt.Sprintf("To: %s\r\n", strings.Join(to, ", ")))
	content.WriteString(fmt.Sprintf("Subject: %s\r\n", subject))
	content.WriteString("MIME-Version: 1.0\r\n")
	content.WriteString("Content-Type: text/html; charset=UTF-8\r\n\r\n")
	content.WriteString(htmlBody)

	return smtp.SendMail(addr, auth, smtpCfg.From, to, content.Bytes())
}

// getBaseURL returns the base URL (used to build reset links)
func getBaseURL() string {
	if baseURL := os.Getenv("BASE_URL"); baseURL != "" {
		return normalizeBaseURL(baseURL)
	}
	return "http://localhost:9000" // default local address
}

func normalizeBaseURL(baseURL string) string {
	return strings.TrimSuffix(baseURL, "/")
}

// MaskEmail masks an email address
func MaskEmail(email string) string {
	parts := strings.Split(email, "@")
	if len(parts) != 2 {
		return email
	}
	username := parts[0]
	domain := parts[1]

	if len(username) <= 3 {
		return email
	}

	// Show only the first and last characters, replacing the middle with ***
	maskedUsername := string(username[0]) + "***" + string(username[len(username)-1])
	return maskedUsername + "@" + domain
}

// ForgotPasswordRequest forgot password request
type ForgotPasswordRequest struct {
	Username string `json:"username"`
}

// ForgotPasswordResponse forgot password response
type ForgotPasswordResponse struct {
	Message string `json:"message"`
}

// ResetPasswordRequest reset password request
type ResetPasswordRequest struct {
	Token       string `json:"token"`
	Code        string `json:"code"` // optional, used for verification code validation
	NewPassword string `json:"new_password"`
}
