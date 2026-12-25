package sms

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestNormalizePhoneAndToE164(t *testing.T) {
	cases := []struct {
		in        string
		wantLocal string
		wantE164  string
		wantErr   bool
	}{
		{"09123456789", "09123456789", "+989123456789", false},
		{"+989123456789", "09123456789", "+989123456789", false},
		{"989123456789", "09123456789", "+989123456789", false},
		{"00989123456789", "09123456789", "+989123456789", false},
		{"۰۹۱۲۳۴۵۶۷۸۹", "09123456789", "+989123456789", false},
		{"+98 912-345-6789", "09123456789", "+989123456789", false},
		{"08123456789", "", "", true},
		{"0912345", "", "", true},
		{"invalid", "", "", true},
	}

	for _, tc := range cases {
		got, err := NormalizePhone(tc.in)
		if tc.wantErr {
			if err == nil {
				t.Errorf("NormalizePhone(%q): expected error, got %q", tc.in, got)
			}
			continue
		}
		if err != nil {
			t.Errorf("NormalizePhone(%q): unexpected error: %v", tc.in, err)
			continue
		}
		if got != tc.wantLocal {
			t.Errorf("NormalizePhone(%q) = %q, want %q", tc.in, got, tc.wantLocal)
		}
		e164, err := ToE164(tc.in)
		if err != nil || e164 != tc.wantE164 {
			t.Errorf("ToE164(%q) = (%q, %v), want (%q, nil)", tc.in, e164, err, tc.wantE164)
		}
	}
}

func TestFarazSMSClient_SendPattern_IranPayamakContract(t *testing.T) {
	var receivedReq PatternRequest
	var receivedAPIKey string
	var receivedIdempotency string
	var receivedPath string

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receivedPath = r.URL.Path
		receivedAPIKey = r.Header.Get("Api-Key")
		receivedIdempotency = r.Header.Get("Idempotency-Key")
		if err := json.NewDecoder(r.Body).Decode(&receivedReq); err != nil {
			t.Fatalf("failed to decode request body: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{
			"status": "success",
			"message": "sent",
			"data": {"id": "msg_1123594208"}
		}`))
	}))
	defer server.Close()

	client, err := NewFarazSMSClient(FarazSMSConfig{
		APIKey:     "test-faraz-api-key",
		BaseURL:    server.URL,
		LineNumber: "+983000505",
		HTTPClient: server.Client(),
	})
	if err != nil {
		t.Fatalf("NewFarazSMSClient failed: %v", err)
	}

	resp, err := client.SendPattern(context.Background(), "zQRHCd65yh", "+989123456789", map[string]string{
		"code": "654321",
	})
	if err != nil {
		t.Fatalf("SendPattern failed: %v", err)
	}

	if receivedPath != "/ws/v1/sms/pattern" {
		t.Errorf("path = %q, want /ws/v1/sms/pattern", receivedPath)
	}
	if receivedAPIKey != "test-faraz-api-key" {
		t.Errorf("Api-Key header = %q, want test-faraz-api-key", receivedAPIKey)
	}
	if receivedIdempotency == "" {
		t.Error("expected non-empty Idempotency-Key header")
	}
	if receivedReq.Code != "zQRHCd65yh" {
		t.Errorf("code = %q, want zQRHCd65yh", receivedReq.Code)
	}
	if receivedReq.LineNumber != "+983000505" {
		t.Errorf("line_number = %q, want +983000505", receivedReq.LineNumber)
	}
	if receivedReq.Recipient != "09123456789" {
		t.Errorf("recipient = %q, want 09123456789", receivedReq.Recipient)
	}
	if receivedReq.NumberFormat != "english" {
		t.Errorf("number_format = %q, want english", receivedReq.NumberFormat)
	}
	if receivedReq.Attributes["code"] != "654321" {
		t.Errorf("attributes = %v, want code=654321", receivedReq.Attributes)
	}
	if resp.PrimaryMessageID() != "msg_1123594208" {
		t.Errorf("PrimaryMessageID() = %q, want msg_1123594208", resp.PrimaryMessageID())
	}
}

func TestFarazSMSClient_SendPattern_APIError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"message": "invalid api key"}`))
	}))
	defer server.Close()

	client, err := NewFarazSMSClient(FarazSMSConfig{
		APIKey:     "bad-key",
		BaseURL:    server.URL,
		LineNumber: "+983000505",
		HTTPClient: server.Client(),
	})
	if err != nil {
		t.Fatalf("NewFarazSMSClient failed: %v", err)
	}

	_, err = client.SendPattern(context.Background(), "zQRHCd65yh", "09123456789", map[string]string{
		"code": "654321",
	})
	if !errors.Is(err, ErrSMSProvider) {
		t.Fatalf("expected ErrSMSProvider, got %v", err)
	}
}
