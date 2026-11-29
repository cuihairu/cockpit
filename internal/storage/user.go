package storage

import (
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

// User user table
type User struct {
	ID         string `gorm:"primaryKey" json:"id"`
	Username   string `gorm:"uniqueIndex;not null" json:"username"`
	Password   string `gorm:"not null" json:"-"` // never return the password
	Email      string `json:"email"`
	Phone      string `json:"phone,omitempty"`
	Department string `json:"department,omitempty"`
	Role       string `gorm:"index;default:user" json:"role"` // admin, user
	// TOTP fields
	TOTPSecret  string     `gorm:"column:totp_secret" json:"-"`
	TOTPEnabled bool       `gorm:"column:totp_enabled;default:false" json:"totp_enabled"`
	BackupCodes string     `gorm:"column:backup_codes;type:text" json:"-"`
	TOTPSetupAt *time.Time `gorm:"column:totp_setup_at" json:"totp_setup_at,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
	UpdatedAt   time.Time  `json:"updated_at"`
}

// BeforeCreate GORM hook
func (u *User) BeforeCreate(tx *gorm.DB) error {
	if u.ID == "" {
		u.ID = uuid.New().String()
	}
	return nil
}

// CreateUser creates a user
func (d *DB) CreateUser(user *User) error {
	return d.db.Create(user).Error
}

// GetUserByUsername gets a user by username
func (d *DB) GetUserByUsername(username string) (*User, error) {
	var user User
	err := d.db.Where("username = ?", username).First(&user).Error
	if err == gorm.ErrRecordNotFound {
		return nil, ErrNotFound
	}
	return &user, err
}

// GetUserByID gets a user by ID
func (d *DB) GetUserByID(id string) (*User, error) {
	var user User
	err := d.db.First(&user, "id = ?", id).Error
	if err == gorm.ErrRecordNotFound {
		return nil, ErrNotFound
	}
	return &user, err
}

// ListUsers lists all users (excluding passwords)
func (d *DB) ListUsers() ([]User, error) {
	var users []User
	err := d.db.Select("id", "username", "email", "phone", "department", "role", "created_at", "updated_at").
		Order("created_at DESC").
		Find(&users).Error
	return users, err
}

// UpdateUser updates a user
func (d *DB) UpdateUser(user *User) error {
	return d.db.Model(&User{}).
		Where("id = ?", user.ID).
		Updates(map[string]interface{}{
			"email":      user.Email,
			"phone":      user.Phone,
			"department": user.Department,
			"role":       user.Role,
		}).Error
}

// UpdatePassword updates a password
func (d *DB) UpdatePassword(userID, hashedPassword string) error {
	return d.db.Model(&User{}).
		Where("id = ?", userID).
		Update("password", hashedPassword).Error
}

// DeleteUser deletes a user
func (d *DB) DeleteUser(id string) error {
	return d.db.Delete(&User{}, "id = ?", id).Error
}

// VerifyPassword verifies a user's password
func (d *DB) VerifyPassword(username, password string) (*User, error) {
	user, err := d.GetUserByUsername(username)
	if err != nil {
		return nil, err
	}

	if !verifyPassword(user.Password, password) {
		return nil, ErrNotFound
	}

	// Return with the password field cleared
	user.Password = ""
	return user, nil
}

// InitAdminUser initializes the admin user
func (d *DB) InitAdminUser(username, password string) error {
	// Check whether it already exists
	_, err := d.GetUserByUsername(username)
	if err == nil {
		return nil // already exists, no need to create
	}

	// Create the admin
	hashedPassword, err := hashPassword(password)
	if err != nil {
		return err
	}

	admin := &User{
		Username: username,
		Password: hashedPassword,
		Role:     "admin",
	}

	return d.CreateUser(admin)
}
