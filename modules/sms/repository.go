package sms

import (
	"time"

	"gorm.io/gorm"
)

type Repository struct {
	db *gorm.DB
}

func NewRepository(db *gorm.DB) *Repository {
	return &Repository{db: db}
}

func (r *Repository) CreateOTP(otp *OTP) error {
	return r.db.Create(otp).Error
}

func (r *Repository) GetLatestOTP(
	phone string,
	purpose string,
) (*OTP, error) {

	var otp OTP

	err := r.db.
		Where("phone = ? AND purpose = ?", phone, purpose).
		Order("created_at DESC").
		First(&otp).Error

	if err != nil {
		return nil, err
	}

	return &otp, nil
}

func (r *Repository) GetValidOTP(
	phone string,
	purpose string,
) (*OTP, error) {

	var otp OTP

	err := r.db.
		Where(`
			phone = ?
			AND purpose = ?
			AND expires_at > ?
			AND consumed_at IS NULL
		`, phone, purpose, time.Now()).
		Order("created_at DESC").
		First(&otp).Error

	if err != nil {
		return nil, err
	}

	return &otp, nil
}

func (r *Repository) UpdateOTP(otp *OTP) error {
	return r.db.Save(otp).Error
}

func (r *Repository) CountRecentOTPs(
	phone string,
	since time.Time,
) (int64, error) {

	var count int64

	err := r.db.Model(&OTP{}).
		Where("phone = ? AND created_at >= ?", phone, since).
		Count(&count).Error

	return count, err
}

func (r *Repository) CreateSMSLog(log *SMSLog) error {
	return r.db.Create(log).Error
}

func (r *Repository) UpdateSMSLog(log *SMSLog) error {
	return r.db.Save(log).Error
}