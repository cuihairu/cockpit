package storage

import (
	"encoding/json"
	"errors"
	"time"

	"github.com/pquerna/otp"
	"github.com/pquerna/otp/totp"
)

// jsonMarshal injection point: serialization of []string cannot fail; the error branch exists only for test coverage.
var jsonMarshal = json.Marshal

var (
	// ErrBackupCodeUsed error for an already-used backup code
	ErrBackupCodeUsed = errors.New("backup code already used")
)

// EnableTOTP enables TOTP verification
func (d *DB) EnableTOTP(userID, encryptedSecret string, hashedBackupCodes []string) error {
	backupJSON, err := jsonMarshal(hashedBackupCodes)
	if err != nil {
		return err
	}
	now := time.Now()
	return d.db.Model(&User{}).
		Where("id = ?", userID).
		Updates(map[string]interface{}{
			"totp_secret":   encryptedSecret,
			"totp_enabled":  true,
			"backup_codes":  string(backupJSON),
			"totp_setup_at": now,
		}).Error
}

// DisableTOTP disables TOTP verification
func (d *DB) DisableTOTP(userID string) error {
	return d.db.Model(&User{}).
		Where("id = ?", userID).
		Updates(map[string]interface{}{
			"totp_secret":   "",
			"totp_enabled":  false,
			"backup_codes":  "",
			"totp_setup_at": nil,
		}).Error
}

// UpdateTOTPSecret updates the TOTP secret
func (d *DB) UpdateTOTPSecret(userID, encryptedSecret string) error {
	return d.db.Model(&User{}).
		Where("id = ?", userID).
		Update("totp_secret", encryptedSecret).Error
}

// ConsumeBackupCode validates and consumes a backup code
// Returns (true, nil) if the backup code was valid and has been consumed
// Returns (false, nil) if the backup code was invalid or already consumed
// Returns (false, err) for database or other errors
func (d *DB) ConsumeBackupCode(userID, codeHash string) (bool, error) {
	var user User
	err := d.db.Where("id = ?", userID).First(&user).Error
	if err != nil {
		return false, err
	}

	// If there are no backup codes, return invalid without an error
	if user.BackupCodes == "" {
		return false, nil
	}

	var codes []string
	if err := json.Unmarshal([]byte(user.BackupCodes), &codes); err != nil {
		return false, nil
	}

	// If the backup code list is empty, return invalid without an error
	if len(codes) == 0 {
		return false, nil
	}

	// Find the matching backup code
	found := -1
	for i, code := range codes {
		if code == codeHash {
			found = i
			break
		}
	}

	// No matching backup code found; return invalid without an error
	if found == -1 {
		return false, nil
	}

	// Remove the used backup code
	codes = append(codes[:found], codes[found+1:]...)

	// Update the database
	backupJSON, _ := json.Marshal(codes)
	if err := d.db.Model(&User{}).
		Where("id = ?", userID).
		Update("backup_codes", string(backupJSON)).Error; err != nil {
		return false, err
	}

	return true, nil
}

// RegenerateBackupCodes regenerates backup codes
func (d *DB) RegenerateBackupCodes(userID string, hashedBackupCodes []string) error {
	backupJSON, err := jsonMarshal(hashedBackupCodes)
	if err != nil {
		return err
	}
	return d.db.Model(&User{}).
		Where("id = ?", userID).
		Update("backup_codes", string(backupJSON)).Error
}

// ValidateTOTPCode validates a TOTP code or a backup code
// Returns (isValid, isBackup, error)
func (d *DB) ValidateTOTPCode(userID, code string) (bool, bool, error) {
	user, err := d.GetUserByID(userID)
	if err != nil {
		return false, false, err
	}

	if !user.TOTPEnabled {
		return false, false, nil
	}

	// Try validating the TOTP code
	// The secret needs to be decrypted
	secret, err := Decrypt(user.TOTPSecret)
	if err == nil && secret != "" {
		// Validate directly using the totp package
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
		if valid {
			return true, false, nil
		}
	}

	// Try validating a backup code
	codeHash := HashSingleBackupCode(code)
	valid, err := d.ConsumeBackupCode(userID, codeHash)
	if err != nil {
		return false, false, err
	}
	if valid {
		return true, true, nil
	}

	return false, false, nil
}
