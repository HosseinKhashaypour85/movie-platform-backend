package auth

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"movie-platform/internal/config"
)

func TestOTPHandlers_UnconfiguredSMSReturns503(t *testing.T) {
	svc := NewService(nil, nil, config.Config{
		JWTSecret: []byte("01234567890123456789012345678901"),
		JWTIssuer: "movie-platform",
		JWTTTL:    15 * time.Minute,
	})
	h := NewHandler(svc)

	tests := []struct {
		name    string
		handler http.HandlerFunc
		body    string
	}{
		{"send", h.SendOTP, `{"phone":"09123456789","purpose":"login"}`},
		{"verify", h.VerifyOTP, `{"phone":"09123456789","code":"123456","purpose":"login"}`},
		{"reset", h.ResetPasswordWithOTP, `{"phone":"09123456789","code":"123456","new_password":"NewStrongPassword123!"}`},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/", bytes.NewBufferString(tc.body))
			rec := httptest.NewRecorder()
			tc.handler(rec, req)
			if rec.Code != http.StatusServiceUnavailable {
				t.Errorf("status = %d, want 503; body = %s", rec.Code, rec.Body.String())
			}
		})
	}
}

func TestOTPHandlers_InvalidInputReturns400(t *testing.T) {
	svc := NewService(nil, nil, config.Config{
		JWTSecret: []byte("01234567890123456789012345678901"),
		JWTIssuer: "movie-platform",
		JWTTTL:    15 * time.Minute,
	})
	h := NewHandler(svc)

	req := httptest.NewRequest(http.MethodPost, "/", bytes.NewBufferString(`{"phone":""}`))
	rec := httptest.NewRecorder()
	h.SendOTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("status = %d, want 400", rec.Code)
	}
}
