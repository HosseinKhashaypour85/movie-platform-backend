package sms

import "errors"

var (
	ErrInvalidPhone    = errors.New("invalid phone number")
	ErrInvalidOTP      = errors.New("invalid otp")
	ErrExpiredOTP      = errors.New("otp expired")
	ErrTooManyAttempts = errors.New("too many attempts")
	ErrCooldown        = errors.New("otp resend cooldown active")
	ErrRateLimit       = errors.New("otp rate limit exceeded")
	ErrOTPNotFound     = errors.New("otp not found")
	ErrSMSProvider     = errors.New("sms provider error")
)
