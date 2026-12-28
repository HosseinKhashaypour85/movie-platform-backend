package auth

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"
	"movie-platform/internal/httpx"
	"movie-platform/modules/sms"
	"movie-platform/modules/users"
)

var (
	ErrSMSNotConfigured   = errors.New("sms service is not configured")
	ErrPhoneAlreadyExists = errors.New("phone number already exists")
	ErrUserNotFound       = errors.New("user not found")
)

type sendOTPRequest struct {
	Phone   string `json:"phone"`
	Purpose string `json:"purpose"`
}

type verifyOTPRequest struct {
	Phone     string `json:"phone"`
	Code      string `json:"code"`
	Purpose   string `json:"purpose"`
	FirstName string `json:"first_name"`
	LastName  string `json:"last_name"`
	Username  string `json:"username"`
	Age       *int   `json:"age"`
	Name      string `json:"name"`
	Email     string `json:"email"`
}

type resetPasswordOTPRequest struct {
	Phone       string `json:"phone"`
	Code        string `json:"code"`
	NewPassword string `json:"new_password"`
}

func (s *Service) SendOTP(ctx context.Context, phone, purpose string) (string, string, error) {
	if s.OTP == nil {
		return "", "", ErrSMSNotConfigured
	}
	normalizedPhone, err := sms.NormalizePhone(phone)
	if err != nil {
		return "", "", err
	}
	purpose = strings.TrimSpace(strings.ToLower(purpose))
	if purpose == "" {
		purpose = "login"
	}
	if !sms.ValidPurpose(purpose) {
		return "", "", ErrInvalidInput
	}

	switch purpose {
	case "register":
		if _, err := s.Users.FindByPhone(normalizedPhone); err == nil {
			return "", "", ErrPhoneAlreadyExists
		} else if !errors.Is(err, gorm.ErrRecordNotFound) {
			return "", "", err
		}
	case "reset_password":
		u, err := s.Users.FindByPhone(normalizedPhone)
		if errors.Is(err, gorm.ErrRecordNotFound) || (err == nil && !u.IsActive) {
			// Avoid leaking whether a phone number is registered.
			return normalizedPhone, purpose, nil
		}
		if err != nil {
			return "", "", err
		}
	}

	if err := s.OTP.Send(ctx, normalizedPhone, purpose); err != nil {
		return "", "", err
	}
	return normalizedPhone, purpose, nil
}

func (s *Service) VerifyOTPAndLogin(
	phone, code, purpose, name, email, userAgent, ip string,
) (string, string, *users.User, bool, error) {
	return s.VerifyOTPAndLoginWithProfile(phone, code, purpose, "", "", name, "", nil, email, userAgent, ip)
}

func (s *Service) VerifyOTPAndLoginWithProfile(
	phone, code, purpose, firstName, lastName, name, username string, age *int, email, userAgent, ip string,
) (string, string, *users.User, bool, error) {
	if s.OTP == nil {
		return "", "", nil, false, ErrSMSNotConfigured
	}
	agePtr, err := normalizeAge(age)
	if err != nil {
		return "", "", nil, false, err
	}
	normalizedPhone, err := sms.NormalizePhone(phone)
	if err != nil {
		return "", "", nil, false, err
	}
	purpose = strings.TrimSpace(strings.ToLower(purpose))
	if purpose == "" {
		purpose = "login"
	}
	if purpose != "login" && purpose != "register" {
		return "", "", nil, false, ErrInvalidInput
	}

	// Validate username availability BEFORE consuming OTP if supplied
	var usernamePtr *string
	if strings.TrimSpace(username) != "" {
		norm, uErr := NormalizeUsername(username)
		if uErr != nil {
			return "", "", nil, false, uErr
		}
		if _, uErr := s.Users.FindByUsername(norm); uErr == nil {
			return "", "", nil, false, ErrUsernameTaken
		} else if !errors.Is(uErr, gorm.ErrRecordNotFound) {
			return "", "", nil, false, uErr
		}
		usernamePtr = &norm
	}

	if err := s.OTP.Verify(normalizedPhone, purpose, code); err != nil {
		return "", "", nil, false, err
	}

	now := time.Now().UTC()
	u, err := s.Users.FindByPhone(normalizedPhone)
	isNewUser := false

	if errors.Is(err, gorm.ErrRecordNotFound) {
		fn, ln, displayName := combineFullName(firstName, lastName, name)
		if !utf8.ValidString(displayName) || len(displayName) < 2 || len([]byte(displayName)) > 100 {
			displayName = "User " + normalizedPhone[len(normalizedPhone)-4:]
		}

		userEmail := strings.ToLower(strings.TrimSpace(email))
		if userEmail == "" {
			userEmail = normalizedPhone + "@phone.movieplatform.local"
		} else if len(userEmail) > 254 || !strings.Contains(userEmail, "@") || strings.HasPrefix(userEmail, "@") || strings.HasSuffix(userEmail, "@") {
			return "", "", nil, false, ErrInvalidInput
		}

		randomPass := make([]byte, 32)
		if _, err := rand.Read(randomPass); err != nil {
			return "", "", nil, false, err
		}
		hash, err := bcrypt.GenerateFromPassword([]byte(hex.EncodeToString(randomPass)), bcrypt.DefaultCost)
		if err != nil {
			return "", "", nil, false, err
		}

		phoneCopy := normalizedPhone
		u = &users.User{
			Name:            displayName,
			FirstName:       fn,
			LastName:        ln,
			Username:        usernamePtr,
			Age:             agePtr,
			Email:           userEmail,
			Phone:           &phoneCopy,
			PhoneVerifiedAt: &now,
			Password:        string(hash),
			Role:            "user",
			IsActive:        true,
		}
		if err := s.Users.Create(u); err != nil {
			low := strings.ToLower(err.Error())
			if strings.Contains(low, "username") && strings.Contains(low, "duplicate") {
				return "", "", nil, false, ErrUsernameTaken
			}
			if strings.Contains(low, "duplicate") {
				return "", "", nil, false, ErrEmailAlreadyExists
			}
			return "", "", nil, false, err
		}
		isNewUser = true
	} else if err != nil {
		return "", "", nil, false, err
	} else {
		if !u.IsActive {
			return "", "", nil, false, ErrInvalidCredentials
		}
		if u.PhoneVerifiedAt == nil {
			_ = s.Users.MarkPhoneVerified(u.ID, normalizedPhone, now)
			u.PhoneVerifiedAt = &now
		}
	}

	access, refresh, err := s.issueTokens(u, userAgent, ip)
	if err != nil {
		return "", "", nil, false, err
	}
	if isNewUser {
		go func(phoneNum, userName string) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			_ = s.OTP.SendAuthSuccess(ctx, phoneNum, userName)
		}(normalizedPhone, u.Name)
	}
	return access, refresh, u, isNewUser, nil
}

func (s *Service) ResetPasswordWithOTP(phone, code, newPassword string) error {
	if s.OTP == nil {
		return ErrSMSNotConfigured
	}
	if len(newPassword) < 12 || len([]byte(newPassword)) > 72 {
		return ErrInvalidInput
	}
	normalizedPhone, err := sms.NormalizePhone(phone)
	if err != nil {
		return err
	}
	if err := s.OTP.Verify(normalizedPhone, "reset_password", code); err != nil {
		return err
	}
	u, err := s.Users.FindByPhone(normalizedPhone)
	if err != nil || !u.IsActive {
		return ErrUserNotFound
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(newPassword), bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	if err := s.Users.UpdatePassword(u.ID, string(hash)); err != nil {
		return err
	}
	return s.Sessions.RevokeAll(u.ID)
}

func (h *Handler) SendOTP(w http.ResponseWriter, r *http.Request) {
	var q sendOTPRequest
	if decode(r, &q) != nil || strings.TrimSpace(q.Phone) == "" {
		httpx.Error(w, 400, "invalid_input", "phone is required")
		return
	}
	phone, purpose, err := h.Service.SendOTP(r.Context(), q.Phone, q.Purpose)
	if err != nil {
		writeOTPError(w, err)
		return
	}
	cfg := h.Service.OTP.Config()
	httpx.JSON(w, 200, map[string]any{
		"message":      "otp sent",
		"phone":        phone,
		"purpose":      purpose,
		"expires_in":   int64(cfg.TTL.Seconds()),
		"resend_after": int64(cfg.ResendCooldown.Seconds()),
	})
}

func (h *Handler) VerifyOTP(w http.ResponseWriter, r *http.Request) {
	var q verifyOTPRequest
	if decode(r, &q) != nil || strings.TrimSpace(q.Phone) == "" || strings.TrimSpace(q.Code) == "" {
		httpx.Error(w, 400, "invalid_input", "phone and code are required")
		return
	}
	access, refresh, user, isNewUser, err := h.Service.VerifyOTPAndLoginWithProfile(
		q.Phone, q.Code, q.Purpose, q.FirstName, q.LastName, q.Name, q.Username, q.Age, q.Email, r.UserAgent(), clientIP(r),
	)
	if err != nil {
		writeOTPError(w, err)
		return
	}
	httpx.JSON(w, 200, map[string]any{
		"access_token":  access,
		"refresh_token": refresh,
		"token_type":    "Bearer",
		"expires_in":    int64(h.Service.Config.JWTTTL.Seconds()),
		"is_new_user":   isNewUser,
		"user":          user,
	})
}

func (h *Handler) ResetPasswordWithOTP(w http.ResponseWriter, r *http.Request) {
	var q resetPasswordOTPRequest
	if decode(r, &q) != nil || strings.TrimSpace(q.Phone) == "" || strings.TrimSpace(q.Code) == "" || q.NewPassword == "" {
		httpx.Error(w, 400, "invalid_input", "phone, code and new_password are required")
		return
	}
	if err := h.Service.ResetPasswordWithOTP(q.Phone, q.Code, q.NewPassword); err != nil {
		writeOTPError(w, err)
		return
	}
	httpx.JSON(w, 200, map[string]string{
		"message": "password updated successfully",
	})
}

func writeOTPError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrSMSNotConfigured):
		httpx.Error(w, 503, "sms_not_configured", "SMS authentication service is not configured")
	case errors.Is(err, sms.ErrSMSProvider):
		httpx.Error(w, 502, "sms_provider_error", "SMS provider is temporarily unavailable, please try again")
	case errors.Is(err, sms.ErrInvalidPhone):
		httpx.Error(w, 400, "invalid_phone", "phone number must be a valid Iranian mobile number")
	case errors.Is(err, sms.ErrCooldown):
		httpx.Error(w, 429, "otp_cooldown", "please wait before requesting another verification code")
	case errors.Is(err, sms.ErrRateLimit):
		httpx.Error(w, 429, "otp_rate_limit", "hourly verification code limit exceeded")
	case errors.Is(err, sms.ErrTooManyAttempts):
		httpx.Error(w, 429, "too_many_attempts", "too many invalid verification attempts")
	case errors.Is(err, sms.ErrExpiredOTP):
		httpx.Error(w, 400, "otp_expired", "verification code has expired")
	case errors.Is(err, sms.ErrOTPNotFound), errors.Is(err, sms.ErrInvalidOTP):
		httpx.Error(w, 400, "invalid_otp", "verification code is invalid")
	case errors.Is(err, ErrUsernameTaken):
		httpx.Error(w, 409, "username_taken", "این آیدی قبلاً انتخاب شده است، لطفاً آیدی دیگری وارد کنید")
	case errors.Is(err, ErrInvalidUsername):
		httpx.Error(w, 400, "invalid_username", "آیدی باید بین ۳ تا ۲۴ کاراکتر و فقط شامل حروف انگلیسی، عدد و _ باشد")
	case errors.Is(err, ErrPhoneAlreadyExists):
		httpx.Error(w, 409, "phone_already_exists", "an account with this phone number already exists")
	case errors.Is(err, ErrEmailAlreadyExists):
		httpx.Error(w, 409, "account_conflict", "unable to create account with supplied details")
	case errors.Is(err, ErrInvalidCredentials):
		httpx.Error(w, 401, "invalid_credentials", "account is inactive or credentials are invalid")
	case errors.Is(err, ErrUserNotFound):
		httpx.Error(w, 404, "not_found", "user not found")
	case errors.Is(err, ErrInvalidInput):
		httpx.Error(w, 400, "invalid_input", "invalid input parameters")
	default:
		httpx.Error(w, 500, "internal_error", "internal server error")
	}
}
