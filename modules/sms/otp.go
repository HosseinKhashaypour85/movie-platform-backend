package sms

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math/big"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type OTPConfig struct {
	PatternCode          string
	ParamName            string
	AuthSuccessCode      string
	AuthSuccessParamName string
	HashSecret           string
	Length               int
	TTL                  time.Duration
	ResendCooldown       time.Duration
	MaxAttempts          int
	MaxSendsPerHour      int
}

type OTPService struct {
	sms        *SMSService
	repository *Repository
	config     OTPConfig
}

func NewOTPService(
	smsService *SMSService,
	repository *Repository,
	cfg OTPConfig,
) (*OTPService, error) {
	if len(cfg.HashSecret) < 32 {
		return nil, fmt.Errorf("OTP hash secret must be at least 32 characters")
	}
	if strings.TrimSpace(cfg.PatternCode) == "" {
		return nil, fmt.Errorf("OTP pattern code is required")
	}
	if strings.TrimSpace(cfg.ParamName) == "" {
		cfg.ParamName = "code"
	}
	if strings.TrimSpace(cfg.AuthSuccessParamName) == "" {
		cfg.AuthSuccessParamName = "name"
	}
	if cfg.Length < 4 || cfg.Length > 8 {
		cfg.Length = 6
	}
	if cfg.TTL <= 0 {
		cfg.TTL = 2 * time.Minute
	}
	if cfg.ResendCooldown <= 0 {
		cfg.ResendCooldown = time.Minute
	}
	if cfg.MaxAttempts <= 0 {
		cfg.MaxAttempts = 5
	}
	if cfg.MaxSendsPerHour <= 0 {
		cfg.MaxSendsPerHour = 5
	}

	return &OTPService{
		sms:        smsService,
		repository: repository,
		config:     cfg,
	}, nil
}

func (s *OTPService) Config() OTPConfig {
	return s.config
}

// SendAuthSuccess dispatches the configured post-signup welcome/success pattern SMS
// (FARAZSMS_AUTH_SUCCESS_CODE) when configured.
func (s *OTPService) SendAuthSuccess(ctx context.Context, phone, name string) error {
	patternCode := strings.TrimSpace(s.config.AuthSuccessCode)
	if patternCode == "" || s.sms == nil {
		return nil
	}
	params := map[string]string{}
	if paramName := strings.TrimSpace(s.config.AuthSuccessParamName); paramName != "" && strings.TrimSpace(name) != "" {
		params[paramName] = strings.TrimSpace(name)
	}
	return s.sms.SendPattern(ctx, phone, patternCode, params, "auth_success")
}

func generateOTP(length int) (string, error) {
	maxVal := int64(1)
	for i := 0; i < length; i++ {
		maxVal *= 10
	}

	n, err := rand.Int(rand.Reader, big.NewInt(maxVal))
	if err != nil {
		return "", err
	}

	return fmt.Sprintf("%0*d", length, n.Int64()), nil
}

func (s *OTPService) hashCode(phone, purpose, code string) string {
	mac := hmac.New(sha256.New, []byte(s.config.HashSecret))
	mac.Write([]byte(phone + ":" + purpose + ":" + code))
	return hex.EncodeToString(mac.Sum(nil))
}

func (s *OTPService) Send(
	ctx context.Context,
	phone string,
	purpose string,
) error {
	phone, err := NormalizePhone(phone)
	if err != nil {
		return err
	}

	if !ValidPurpose(purpose) {
		return ErrInvalidOTP
	}

	now := time.Now().UTC()

	latest, err := s.repository.GetLatestOTP(phone, purpose)
	if err == nil && now.Sub(latest.CreatedAt) < s.config.ResendCooldown {
		return ErrCooldown
	}

	count, err := s.repository.CountRecentOTPs(
		phone,
		now.Add(-time.Hour),
	)
	if err != nil {
		return err
	}

	if count >= int64(s.config.MaxSendsPerHour) {
		return ErrRateLimit
	}

	code, err := generateOTP(s.config.Length)
	if err != nil {
		return err
	}

	otp := &OTP{
		Phone:     phone,
		Purpose:   purpose,
		CodeHash:  s.hashCode(phone, purpose, code),
		ExpiresAt: now.Add(s.config.TTL),
	}

	if err := s.repository.CreateOTP(otp); err != nil {
		return err
	}

	err = s.sms.SendPattern(
		ctx,
		phone,
		s.config.PatternCode,
		map[string]string{
			s.config.ParamName: code,
		},
		"otp",
	)
	if err != nil {
		// Remove unsent OTP so the user is not blocked by resend cooldown.
		_ = s.repository.db.Delete(otp).Error
		return err
	}

	return nil
}

func ValidPurpose(purpose string) bool {
	switch purpose {
	case "login", "register", "verify_phone", "reset_password":
		return true
	default:
		return false
	}
}

func (s *OTPService) Verify(
	phone string,
	purpose string,
	code string,
) error {
	phone, err := NormalizePhone(phone)
	if err != nil {
		return err
	}

	code = strings.TrimSpace(code)
	if !ValidPurpose(purpose) || len(code) != s.config.Length {
		return ErrInvalidOTP
	}

	for _, ch := range code {
		if ch < '0' || ch > '9' {
			return ErrInvalidOTP
		}
	}

	var verifyErr error
	txErr := s.repository.db.Transaction(func(tx *gorm.DB) error {
		var otp OTP

		err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("phone = ? AND purpose = ? AND consumed_at IS NULL", phone, purpose).
			Order("created_at DESC").
			First(&otp).Error
		if err != nil {
			if err == gorm.ErrRecordNotFound {
				verifyErr = ErrOTPNotFound
				return nil
			}
			return err
		}

		now := time.Now().UTC()

		if now.After(otp.ExpiresAt) {
			verifyErr = ErrExpiredOTP
			return nil
		}

		if otp.Attempts >= s.config.MaxAttempts {
			verifyErr = ErrTooManyAttempts
			return nil
		}

		otp.Attempts++

		expected := s.hashCode(phone, purpose, code)
		if !hmac.Equal([]byte(expected), []byte(otp.CodeHash)) {
			if err := tx.Save(&otp).Error; err != nil {
				return err
			}
			// Return nil from transaction so the failed attempt increment is committed.
			verifyErr = ErrInvalidOTP
			return nil
		}

		otp.VerifiedAt = &now
		otp.ConsumedAt = &now

		return tx.Save(&otp).Error
	})
	if txErr != nil {
		return txErr
	}
	return verifyErr
}
