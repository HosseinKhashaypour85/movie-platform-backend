package sms

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"gorm.io/gorm"
)

// EnvConfig holds environment-driven Faraz SMS and OTP settings.
type EnvConfig struct {
	Faraz                   FarazSMSConfig
	OTP                     OTPConfig
	NotificationPatternCode string
}

// LoadFromEnv loads Faraz SMS & OTP configuration from environment variables.
// Returns (nil, nil, nil) when Faraz SMS is intentionally unconfigured.
func LoadOTPServiceFromEnv(db *gorm.DB, fallbackHashSecret string) (*OTPService, *SMSService, error) {
	apiKey := strings.TrimSpace(os.Getenv("FARAZSMS_API_KEY"))
	lineNumber := strings.TrimSpace(os.Getenv("FARAZSMS_LINE_NUMBER"))
	otpPattern := strings.TrimSpace(os.Getenv("FARAZSMS_OTP_PATTERN_CODE"))

	if apiKey == "" && lineNumber == "" && otpPattern == "" {
		return nil, nil, nil
	}
	if apiKey == "" || lineNumber == "" || otpPattern == "" {
		return nil, nil, fmt.Errorf("FARAZSMS_API_KEY, FARAZSMS_LINE_NUMBER, and FARAZSMS_OTP_PATTERN_CODE must all be set together")
	}

	client, err := NewFarazSMSClient(FarazSMSConfig{
		APIKey:     apiKey,
		BaseURL:    strings.TrimSpace(os.Getenv("FARAZSMS_BASE_URL")),
		LineNumber: lineNumber,
	})
	if err != nil {
		return nil, nil, err
	}

	repo := NewRepository(db)
	smsSvc := NewSMSService(client, repo)

	hashSecret := strings.TrimSpace(os.Getenv("OTP_HASH_SECRET"))
	if hashSecret == "" {
		hashSecret = fallbackHashSecret
	}

	otpSvc, err := NewOTPService(smsSvc, repo, OTPConfig{
		PatternCode:          otpPattern,
		ParamName:            envString("FARAZSMS_OTP_PARAM_NAME", "verification_code"),
		AuthSuccessCode:      strings.TrimSpace(os.Getenv("FARAZSMS_AUTH_SUCCESS_CODE")),
		AuthSuccessParamName: envString("FARAZSMS_AUTH_SUCCESS_PARAM_NAME", "name"),
		HashSecret:           hashSecret,
		Length:               envInt("OTP_LENGTH", 6),
		TTL:                  envDuration("OTP_TTL", 2*time.Minute),
		ResendCooldown:       envDuration("OTP_RESEND_COOLDOWN", time.Minute),
		MaxAttempts:          envInt("OTP_MAX_ATTEMPTS", 5),
		MaxSendsPerHour:      envInt("OTP_MAX_SENDS_PER_HOUR", 5),
	})
	if err != nil {
		return nil, nil, err
	}

	return otpSvc, smsSvc, nil
}

func envString(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

func envInt(key string, def int) int {
	v, err := strconv.Atoi(strings.TrimSpace(os.Getenv(key)))
	if err != nil {
		return def
	}
	return v
}

func envDuration(key string, def time.Duration) time.Duration {
	v, err := time.ParseDuration(strings.TrimSpace(os.Getenv(key)))
	if err != nil {
		return def
	}
	return v
}
