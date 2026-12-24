package sms

import (
	"context"
	"encoding/json"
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

func TestFarazSMSClient_SendPattern_EdgeAPIContract(t *testing.T) {
	var receivedReq PatternRequest
	var receivedAuth string
	var receivedPath string

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receivedPath = r.URL.Path
		receivedAuth = r.Header.Get("Authorization")
		if err := json.NewDecoder(r.Body).Decode(&receivedReq); err != nil {
			t.Fatalf("failed to decode request body: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{
			"data": {"message_outbox_ids": [1123594208]},
			"meta": {"status": true, "message": "انجام شد", "message_parameters": [], "message_code": "200-1"}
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

	resp, err := client.SendPattern(context.Background(), "otp_pattern_123", "09123456789", map[string]string{
		"verification_code": "654321",
	})
	if err != nil {
		t.Fatalf("SendPattern failed: %v", err)
	}

	if receivedPath != "/api/send" {
		t.Errorf("path = %q, want /api/send", receivedPath)
	}
	if receivedAuth != "test-faraz-api-key" {
		t.Errorf("Authorization header = %q, want test-faraz-api-key", receivedAuth)
	}
	if receivedReq.SendingType != "pattern" {
		t.Errorf("sending_type = %q, want pattern", receivedReq.SendingType)
	}
	if receivedReq.FromNumber != "+983000505" {
		t.Errorf("from_number = %q, want +983000505", receivedReq.FromNumber)
	}
	if receivedReq.Code != "otp_pattern_123" {
		t.Errorf("code = %q, want otp_pattern_123", receivedReq.Code)
	}
	if len(receivedReq.Recipients) != 1 || receivedReq.Recipients[0] != "+989123456789" {
		t.Errorf("recipients = %v, want [+989123456789]", receivedReq.Recipients)
	}
	if receivedReq.Params["verification_code"] != "654321" {
		t.Errorf("params = %v, want verification_code=654321", receivedReq.Params)
	}
	if resp.PrimaryMessageID() != "1123594208" {
		t.Errorf("PrimaryMessageID() = %q, want 1123594208", resp.PrimaryMessageID())
	}
}

func TestFarazSMSClient_SendPattern_APIError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{
			"data": null,
			"meta": {"status": false, "message": "کلید دسترسی نامعتبر است", "message_parameters": [], "message_code": "401-1"}
		}`))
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

	_, err = client.SendPattern(context.Background(), "otp_pattern_123", "09123456789", map[string]string{
		"verification_code": "654321",
	})
	if err == nil {
		t.Fatal("expected error for 401 response, got nil")
	}
}
