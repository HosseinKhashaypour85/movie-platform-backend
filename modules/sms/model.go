package sms

import "time"

type OTP struct {
	ID         uint      `gorm:"primaryKey"`
	Phone      string    `gorm:"size:11;not null;index"`
	Purpose    string    `gorm:"size:32;not null;index"`
	CodeHash   string    `gorm:"size:64;not null"`
	ExpiresAt  time.Time `gorm:"not null;index"`
	VerifiedAt *time.Time
	ConsumedAt *time.Time
	Attempts   int `gorm:"not null;default:0"`
	CreatedAt  time.Time
}

func (OTP) TableName() string {
	return "sms_otps"
}

type SMSLog struct {
	ID        uint   `gorm:"primaryKey"`
	Phone     string `gorm:"size:11;not null;index"`
	Type      string `gorm:"size:32;not null;index"`
	Status    string `gorm:"size:20;not null;index"`
	MessageID string `gorm:"size:128"`
	Error     string `gorm:"size:500"`
	CreatedAt time.Time
}

func (SMSLog) TableName() string {
	return "sms_logs"
}