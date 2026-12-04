package auth

import (
	"fmt"
	"strings"
	"time"

	"github.com/pquerna/otp"
	"github.com/pquerna/otp/totp"
)

// GenerateTOTPSecret generates a TOTP secret
func GenerateTOTPSecret(username, issuer string) (string, error) {
	key, err := totp.Generate(totp.GenerateOpts{
		Issuer:      issuer,
		AccountName: username,
		SecretSize:  20,
	})
	if err != nil {
		return "", err
	}
	return key.Secret(), nil
}

// GenerateTOTPURL generates the TOTP URL (used for the QR code)
func GenerateTOTPURL(secret, username, issuer string) (string, error) {
	// build directly from the URL via otp.Key
	key, err := otp.NewKeyFromURL(fmt.Sprintf(
		"otpauth://totp/%s:%s?secret=%s&issuer=%s",
		issuer, username, secret, issuer,
	))
	if err != nil {
		return "", err
	}
	return key.String(), nil
}

// ValidateTOTP validates a TOTP code
func ValidateTOTP(secret, code string) bool {
	// allow a ±1 time-step tolerance
	valid, _ := totp.ValidateCustom(
		code,
		secret,
		time.Now(),
		totp.ValidateOpts{
			Period:    30,
			Skew:      1,
			Digits:    otp.DigitsSix,
			Algorithm: otp.AlgorithmSHA1,
		},
	)
	return valid
}

// GenerateQRCodeData generates the QR code data
// Note: the actual QR code image is generated on the frontend; this only returns the URL
func GenerateQRCodeData(secret, username, issuer string) (string, error) {
	url, err := GenerateTOTPURL(secret, username, issuer)
	if err != nil {
		return "", err
	}
	return url, nil
}

// FormatBackupCode formats a backup code for display
func FormatBackupCode(code string) string {
	// xxxx-xxxx-xxxx format
	if len(code) == 12 {
		return strings.ToUpper(fmt.Sprintf("%s-%s-%s", code[0:4], code[4:8], code[8:12]))
	}
	return strings.ToUpper(code)
}
