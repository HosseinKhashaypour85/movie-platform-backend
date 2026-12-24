package sms

import (
	"context"
	"fmt"
	"strings"
)

type SMSService struct {
	client     *FarazSMSClient
	repository *Repository
}

func NewSMSService(
	client *FarazSMSClient,
	repository *Repository,
) *SMSService {
	return &SMSService{
		client:     client,
		repository: repository,
	}
}

// NormalizePhone converts Iranian mobile numbers (09..., +989..., 989..., 00989...,
// including Persian/Arabic numerals) into the canonical 11-digit "09XXXXXXXXX" format.
func NormalizePhone(phone string) (string, error) {
	phone = strings.TrimSpace(phone)
	var b strings.Builder
	b.Grow(len(phone))
	for _, r := range phone {
		switch {
		case r >= '0' && r <= '9':
			b.WriteRune(r)
		case r >= '۰' && r <= '۹':
			b.WriteRune('0' + (r - '۰'))
		case r >= '٠' && r <= '٩':
			b.WriteRune('0' + (r - '٠'))
		case r == '+' && b.Len() == 0:
			b.WriteRune(r)
		case r == ' ' || r == '-' || r == '(' || r == ')':
			continue
		default:
			return "", ErrInvalidPhone
		}
	}

	normalized := b.String()
	switch {
	case strings.HasPrefix(normalized, "+98"):
		normalized = "0" + normalized[3:]
	case strings.HasPrefix(normalized, "0098"):
		normalized = "0" + normalized[4:]
	case strings.HasPrefix(normalized, "98") && len(normalized) == 12:
		normalized = "0" + normalized[2:]
	}

	if len(normalized) != 11 || !strings.HasPrefix(normalized, "09") {
		return "", ErrInvalidPhone
	}
	for _, ch := range normalized {
		if ch < '0' || ch > '9' {
			return "", ErrInvalidPhone
		}
	}
	return normalized, nil
}

// ToE164 converts a valid Iranian mobile number into "+989XXXXXXXXX" for Faraz SMS Edge API.
func ToE164(phone string) (string, error) {
	local, err := NormalizePhone(phone)
	if err != nil {
		return "", err
	}
	return "+98" + local[1:], nil
}

func normalizePhone(phone string) (string, error) {
	return NormalizePhone(phone)
}

func (s *SMSService) SendPattern(
	ctx context.Context,
	phone string,
	patternCode string,
	attributes map[string]string,
	messageType string,
) error {
	phone, err := NormalizePhone(phone)
	if err != nil {
		return err
	}

	logEntry := &SMSLog{
		Phone:  phone,
		Type:   messageType,
		Status: "pending",
	}

	if err := s.repository.CreateSMSLog(logEntry); err != nil {
		return fmt.Errorf("create sms log: %w", err)
	}

	result, err := s.client.SendPattern(
		ctx,
		patternCode,
		phone,
		attributes,
	)

	if err != nil {
		logEntry.Status = "failed"
		logEntry.Error = truncateString(err.Error(), 500)
		_ = s.repository.UpdateSMSLog(logEntry)

		return fmt.Errorf("send sms: %w", err)
	}

	logEntry.Status = "sent"
	if result != nil {
		logEntry.MessageID = result.PrimaryMessageID()
	}

	if err := s.repository.UpdateSMSLog(logEntry); err != nil {
		return fmt.Errorf("update sms log: %w", err)
	}

	return nil
}

func truncateString(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen]
}
