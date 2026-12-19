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

func normalizePhone(phone string) (string, error) {
	phone = strings.TrimSpace(phone)

	if len(phone) != 11 ||
		!strings.HasPrefix(phone, "09") {
		return "", ErrInvalidPhone
	}

	for _, ch := range phone {
		if ch < '0' || ch > '9' {
			return "", ErrInvalidPhone
		}
	}

	return phone, nil
}

func (s *SMSService) SendPattern(
	ctx context.Context,
	phone string,
	patternCode string,
	attributes map[string]string,
	messageType string,
) error {

	phone, err := normalizePhone(phone)
	if err != nil {
		return err
	}

	log := &SMSLog{
		Phone:  phone,
		Type:   messageType,
		Status: "pending",
	}

	if err := s.repository.CreateSMSLog(log); err != nil {
		return fmt.Errorf("create sms log: %w", err)
	}

	result, err := s.client.SendPattern(
		ctx,
		patternCode,
		phone,
		attributes,
	)

	if err != nil {
		log.Status = "failed"
		log.Error = err.Error()
		_ = s.repository.UpdateSMSLog(log)

		return fmt.Errorf("send sms: %w", err)
	}

	log.Status = "sent"

	if result != nil {
		log.MessageID = result.Data.ID
	}

	if err := s.repository.UpdateSMSLog(log); err != nil {
		return fmt.Errorf("update sms log: %w", err)
	}

	return nil
}