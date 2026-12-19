package sms

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

type FarazSMSConfig struct {
	APIKey     string
	BaseURL    string
	LineNumber string
}

type FarazSMSClient struct {
	config     FarazSMSConfig
	httpClient *http.Client
}

type PatternRequest struct {
	Code       string            `json:"code"`
	Attributes map[string]string `json:"attributes"`
	Recipient  string            `json:"recipient"`
	LineNumber string            `json:"line_number"`
}

type FarazSMSResponse struct {
	Data struct {
		ID string `json:"id"`
	} `json:"data"`

	Message string `json:"message"`
}

func NewFarazSMSClient(cfg FarazSMSConfig) (*FarazSMSClient, error) {
	if strings.TrimSpace(cfg.APIKey) == "" {
		return nil, fmt.Errorf("farazsms api key is required")
	}

	if strings.TrimSpace(cfg.LineNumber) == "" {
		return nil, fmt.Errorf("farazsms line number is required")
	}

	if cfg.BaseURL == "" {
		cfg.BaseURL = "https://api.iranpayamak.com"
	}

	cfg.BaseURL = strings.TrimRight(cfg.BaseURL, "/")

	return &FarazSMSClient{
		config: cfg,
		httpClient: &http.Client{
			Timeout: 10 * time.Second,
		},
	}, nil
}

func (c *FarazSMSClient) SendPattern(
	ctx context.Context,
	patternCode string,
	recipient string,
	attributes map[string]string,
) (*FarazSMSResponse, error) {

	if patternCode == "" {
		return nil, fmt.Errorf("pattern code is required")
	}

	payload := PatternRequest{
		Code:       patternCode,
		Attributes: attributes,
		Recipient:  recipient,
		LineNumber: c.config.LineNumber,
	}

	body, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("marshal request: %w", err)
	}

	url := c.config.BaseURL + "/ws/v1/sms/pattern"

	req, err := http.NewRequestWithContext(
		ctx,
		http.MethodPost,
		url,
		bytes.NewReader(body),
	)
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}

	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Api-Key", c.config.APIKey)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("farazsms request failed: %w", err)
	}
	defer resp.Body.Close()

	responseBody, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("read response: %w", err)
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf(
			"farazsms returned status %d",
			resp.StatusCode,
		)
	}

	var result FarazSMSResponse

	if err := json.Unmarshal(responseBody, &result); err != nil {
		return nil, fmt.Errorf("decode farazsms response: %w", err)
	}

	return &result, nil
}