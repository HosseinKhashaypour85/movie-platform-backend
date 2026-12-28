package users

import (
	"time"

	"gorm.io/gorm"
)

type Repository struct {
	DB *gorm.DB
}

func NewRepository(db *gorm.DB) *Repository {
	return &Repository{DB: db}
}

func (r *Repository) Create(user *User) error {
	return r.DB.Create(user).Error
}

func (r *Repository) FindByEmail(email string) (*User, error) {
	var user User
	err := r.DB.Where("email = ?", email).First(&user).Error
	return &user, err
}

func (r *Repository) FindByPhone(phone string) (*User, error) {
	var user User
	err := r.DB.Where("phone = ?", phone).First(&user).Error
	return &user, err
}

func (r *Repository) FindByUsername(username string) (*User, error) {
	var user User
	err := r.DB.Where("username = ?", username).First(&user).Error
	return &user, err
}

func (r *Repository) UpdateProfileIdentity(userID uint, name, firstName, lastName, username string, age *uint8) error {
	updates := map[string]any{
		"name":       name,
		"first_name": firstName,
		"last_name":  lastName,
		"username":   username,
	}
	if age != nil {
		updates["age"] = *age
	}
	return r.DB.Model(&User{}).Where("id = ?", userID).Updates(updates).Error
}

func (r *Repository) FindByID(id uint) (*User, error) {
	var user User
	err := r.DB.First(&user, id).Error
	return &user, err
}

func (r *Repository) MarkPhoneVerified(userID uint, phone string, verifiedAt time.Time) error {
	return r.DB.Model(&User{}).Where("id = ?", userID).Updates(map[string]any{
		"phone":             phone,
		"phone_verified_at": verifiedAt,
	}).Error
}

func (r *Repository) UpdatePassword(userID uint, passwordHash string) error {
	return r.DB.Model(&User{}).Where("id = ?", userID).Update("password", passwordHash).Error
}

func (r *Repository) SaveTOTPSecret(userID uint, secret string) error {
	return r.DB.Model(&User{}).Where("id = ?", userID).Update("totp_secret", secret).Error
}

func (r *Repository) EnableTOTP(userID uint) error {
	return r.DB.Model(&User{}).Where("id = ?", userID).Update("totp_enabled", true).Error
}
