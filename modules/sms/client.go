package sms

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const DefaultFarazSMSBaseURL = "https://edge.ippanel.com/v1"

// FarazSMSConfig holds settings for the official Faraz SMS / IPPanel Edge REST API.
type FarazSMSConfig struct {
	APIKey     string
	BaseURL    string
	LineNumber string
	HTTPClient *http.Client
}

// FarazSMSClient calls the Faraz SMS (IPPanel Edge) REST API:
// POST https://edge.ippanel.com/v1/api/send
type FarazSMSClient struct {
	config     FarazSMSConfig
	httpClient *http.Client
}

// PatternRequest matches the Faraz SMS Edge API pattern-sending payload.
type PatternRequest struct {
	SendingType string            `json:"sending_type"`
	FromNumber  string            `json:"from_number"`
	Code        string            `json:"code"`
	Recipients  []string          `json:"recipients"`
	Params      map[string]string `json:"params"`
}

// FarazSMSResponse matches the Faraz SMS Edge API JSON response structure.
type FarazSMSResponse struct {
	Data struct {
		MessageOutboxIDs []int64 `json:"message_outbox_ids"`
	} `json:"data"`
	Meta struct {
		Status            bool     `json:"status"`
		Message           string   `json:"message"`
		MessageParameters []string `json:"message_parameters"`
		MessageCode       string   `json:"message_code"`
	} `json:"meta"`
}

// PrimaryMessageID returns the first message outbox ID as a string, if present.
func (r *FarazSMSResponse) PrimaryMessageID() string {
	if r == nil || len(r.Data.MessageOutboxIDs) == 0 {
		return ""
	}
	return strconv.FormatInt(r.Data.MessageOutboxIDs[0], 10)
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
		httpClient = &http.Client{Timeout: 10 * time.Second}
	}

	return &FarazSMSClient{
		config:     cfg,
		httpClient: httpClient,
	}, nil
}

// SendPattern dispatches an instant pattern/OTP SMS through Faraz SMS Edge API.
func (c *FarazSMSClient) SendPattern(
	ctx context.Context,
	patternCode string,
	recipient string,
	params map[string]string,
) (*FarazSMSResponse, error) {
	patternCode = strings.TrimSpace(patternCode)
	if patternCode == "" {
		return nil, fmt.Errorf("pattern code is required")
	}

	e164Recipient, err := ToE164(recipient)
	if err != nil {
		return nil, err
	}

	payload := PatternRequest{
		SendingType: "pattern",
		FromNumber:  c.config.LineNumber,
		Code:        patternCode,
		Recipients:  []string{e164Recipient},
		Params:      params,
	}

	body, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("marshal request: %w", err)
	}

	url := c.config.BaseURL + "/api/send"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}

	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", c.config.APIKey)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("farazsms request failed: %w", err)
	}
	defer resp.Body.Close()

	responseBody, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("read response: %w", err)
	}

	var result FarazSMSResponse
	_ = json.Unmarshal(responseBody, &result)

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		if result.Meta.Message != "" {
			return nil, fmt.Errorf("farazsms returned status %d (%s): %s", resp.StatusCode, result.Meta.MessageCode, result.Meta.Message)
		}
		return nil, fmt.Errorf("farazsms returned status %d", resp.StatusCode)
	}

	if err := json.Unmarshal(responseBody, &result); err != nil {
		return nil, fmt.Errorf("decode farazsms response: %w", err)
	}

	if !result.Meta.Status {
		return nil, fmt.Errorf("farazsms rejected request (%s): %s", result.Meta.MessageCode, result.Meta.Message)
	}

	return &result, nil
}
