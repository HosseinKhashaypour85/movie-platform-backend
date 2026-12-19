package sms

import (
	"context"
	"fmt"
)

type NotificationService struct {
	sms               *SMSService
	patternCode       string
}

func NewNotificationService(
	smsService *SMSService,
	patternCode string,
) (*NotificationService, error) {

	if patternCode == "" {
		return nil, fmt.Errorf("notification pattern code is required")
	}

	return &NotificationService{
		sms:         smsService,
		patternCode: patternCode,
	}, nil
}

func (s *NotificationService) Send(
	ctx context.Context,
	phone string,
	attributes map[string]string,
) error {

	return s.sms.SendPattern(
		ctx,
		phone,
		s.patternCode,
		attributes,
		"notification",
	)
}