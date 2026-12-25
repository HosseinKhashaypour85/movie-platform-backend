package sms

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

const DefaultFarazSMSBaseURL = "https://api.iranpayamak.com"

// FarazSMSConfig holds settings for the Faraz SMS / IranPayamak Pattern REST API.
type FarazSMSConfig struct {
	APIKey     string
	BaseURL    string
	LineNumber string
	HTTPClient *http.Client
}

// FarazSMSClient calls POST https://api.iranpayamak.com/ws/v1/sms/pattern
type FarazSMSClient struct {
	config     FarazSMSConfig
	httpClient *http.Client
}

// PatternRequest matches the Faraz SMS / IranPayamak pattern-sending payload.
type PatternRequest struct {
	Code         string            `json:"code"`
	Attributes   map[string]string `json:"attributes"`
	Recipient    string            `json:"recipient"`
	LineNumber   string            `json:"line_number"`
	NumberFormat string            `json:"number_format"`
}

// FarazSMSResponse matches the Faraz SMS / IranPayamak JSON response structure.
type FarazSMSResponse struct {
	Status  string `json:"status"`
	Message string `json:"message"`
	Data    struct {
		ID        string `json:"id"`
		MessageID string `json:"message_id"`
	} `json:"data"`
}

// PrimaryMessageID returns the provider message identifier if present.
func (r *FarazSMSResponse) PrimaryMessageID() string {
	if r == nil {
		return ""
	}
	if r.Data.ID != "" {
		return r.Data.ID
	}
	return r.Data.MessageID
}

func NewFarazSMSClient(cfg FarazSMSConfig) (*FarazSMSClient, error) {
	if strings.TrimSpace(cfg.APIKey) == "" {
		return nil, fmt.Errorf("farazsms api key is required")
	}
	if strings.TrimSpace(cfg.LineNumber) == "" {
		return nil, fmt.Errorf("farazsms line number is required")
	}
	if strings.TrimSpace(cfg.BaseURL) == "" {
		cfg.BaseURL = DefaultFarazSMSBaseURL
	}
	cfg.BaseURL = strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	cfg.APIKey = strings.TrimSpace(cfg.APIKey)
	cfg.LineNumber = strings.TrimSpace(cfg.LineNumber)

	httpClient := cfg.HTTPClient
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 15 * time.Second}
	}

	return &FarazSMSClient{
		config:     cfg,
		httpClient: httpClient,
	}, nil
}

func newIdempotencyKey() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// SendPattern dispatches a pattern SMS through https://api.iranpayamak.com/ws/v1/sms/pattern.
func (c *FarazSMSClient) SendPattern(
	ctx context.Context,
	patternCode string,
	recipient string,
	attributes map[string]string,
) (*FarazSMSResponse, error) {
	patternCode = strings.TrimSpace(patternCode)
	if patternCode == "" {
		return nil, fmt.Errorf("pattern code is required")
	}

	localRecipient, err := NormalizePhone(recipient)
	if err != nil {
		return nil, err
	}

	if attributes == nil {
		attributes = map[string]string{}
	}

	payload := PatternRequest{
		Code:         patternCode,
		Attributes:   attributes,
		Recipient:    localRecipient,
		LineNumber:   c.config.LineNumber,
		NumberFormat: "english",
	}

	body, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("marshal request: %w", err)
	}

	url := c.config.BaseURL + "/ws/v1/sms/pattern"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}

	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Api-Key", c.config.APIKey)
	req.Header.Set("Idempotency-Key", newIdempotencyKey())

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: farazsms request failed: %v", ErrSMSProvider, err)
	}
	defer resp.Body.Close()

	responseBody, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("%w: read response: %v", ErrSMSProvider, err)
	}

	var result FarazSMSResponse
	_ = json.Unmarshal(responseBody, &result)

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := strings.TrimSpace(result.Message)
		if msg == "" {
			msg = strings.TrimSpace(string(responseBody))
		}
		if len(msg) > 200 {
			msg = msg[:200]
		}
		return nil, fmt.Errorf("%w: farazsms returned status %d: %s", ErrSMSProvider, resp.StatusCode, msg)
	}

	return &result, nil
}
