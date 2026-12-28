package users

import "time"

type User struct {
	ID              uint       `gorm:"primaryKey" json:"id"`
	Name            string     `gorm:"size:100;not null" json:"name"`
	FirstName       string     `gorm:"size:60" json:"first_name,omitempty"`
	LastName        string     `gorm:"size:60" json:"last_name,omitempty"`
	Username        *string    `gorm:"size:64;uniqueIndex" json:"username,omitempty"`
	Age             *uint8     `json:"age,omitempty"`
	Email           string     `gorm:"size:254;uniqueIndex;not null" json:"email"`
	Phone           *string    `gorm:"size:15;uniqueIndex" json:"phone,omitempty"`
	PhoneVerifiedAt *time.Time `json:"phone_verified_at,omitempty"`
	Password        string     `gorm:"not null" json:"-"`
	Role            string     `gorm:"size:20;default:user" json:"role"`
	TOTPSecret      string     `gorm:"size:128" json:"-"`
	TOTPEnabled     bool       `gorm:"default:false" json:"totp_enabled"`
	IsActive        bool       `gorm:"default:true" json:"is_active"`
	CreatedAt       time.Time  `json:"created_at"`
	UpdatedAt       time.Time  `json:"updated_at"`
}
