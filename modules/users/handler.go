package users

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"
	"movie-platform/internal/httpx"
	"movie-platform/internal/middleware"
	"movie-platform/modules/sms"
)

type Handler struct {
	db  *gorm.DB
	otp *sms.OTPService
}

func NewHandler(db *gorm.DB, otp ...*sms.OTPService) *Handler {
	var otpSvc *sms.OTPService
	if len(otp) > 0 {
		otpSvc = otp[0]
	}
	return &Handler{db: db, otp: otpSvc}
}

var reValidUsername = regexp.MustCompile(`^[a-z0-9_]{3,32}$`)

func (h *Handler) Profile(w http.ResponseWriter, r *http.Request) {
	id, ok := middleware.UserIDFromContext(r.Context())
	if !ok {
		httpx.Error(w, 401, "unauthorized", "authentication required")
		return
	}
	var user User
	if err := h.db.Select("id", "name", "first_name", "last_name", "username", "age", "email", "phone", "phone_verified_at", "role", "is_active", "created_at", "updated_at").First(&user, id).Error; err != nil || !user.IsActive {
		httpx.Error(w, 401, "unauthorized", "authentication required")
		return
	}
	httpx.JSON(w, 200, user)
}

func (h *Handler) UpdateProfile(w http.ResponseWriter, r *http.Request) {
	id, ok := middleware.UserIDFromContext(r.Context())
	if !ok {
		httpx.Error(w, 401, "unauthorized", "authentication required")
		return
	}
	var in struct {
		Name      string `json:"name"`
		FirstName string `json:"first_name"`
		LastName  string `json:"last_name"`
		Username  string `json:"username"`
		Age       *int   `json:"age"`
	}
	if !decodeUser(w, r, &in) {
		return
	}

	updates := map[string]any{}

	fn := strings.TrimSpace(in.FirstName)
	ln := strings.TrimSpace(in.LastName)
	fullName := strings.TrimSpace(in.Name)
	if fn != "" || ln != "" {
		if len([]rune(fn)) < 1 || len([]rune(fn)) > 60 {
			httpx.Error(w, 400, "validation_error", "نام باید بین ۱ تا ۶۰ کاراکتر باشد")
			return
		}
		if len([]rune(ln)) > 60 {
			httpx.Error(w, 400, "validation_error", "نام خانوادگی باید حداکثر ۶۰ کاراکتر باشد")
			return
		}
		updates["first_name"] = fn
		updates["last_name"] = ln
		updates["name"] = strings.TrimSpace(fn + " " + ln)
	} else if fullName != "" {
		if len([]rune(fullName)) < 2 || len([]rune(fullName)) > 100 {
			httpx.Error(w, 400, "validation_error", "name must be between 2 and 100 characters")
			return
		}
		updates["name"] = fullName
	}

	if uname := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(in.Username, "@"))); uname != "" {
		if !reValidUsername.MatchString(uname) {
			httpx.Error(w, 400, "invalid_username", "آیدی باید ۳ تا ۳۲ کاراکتر (حروف انگلیسی، عدد یا _) باشد")
			return
		}
		var taken int64
		_ = h.db.Model(&User{}).Where("username = ? AND id <> ?", uname, id).Count(&taken).Error
		if taken > 0 {
			httpx.Error(w, 409, "username_taken", "این آیدی قبلاً توسط کاربر دیگری انتخاب شده است")
			return
		}
		updates["username"] = uname
	}

	if in.Age != nil {
		if *in.Age < 3 || *in.Age > 120 {
			httpx.Error(w, 400, "invalid_age", "سن باید بین ۳ تا ۱۲۰ سال باشد")
			return
		}
		a := uint8(*in.Age)
		updates["age"] = a
	}

	if len(updates) == 0 {
		httpx.Error(w, 400, "validation_error", "هیچ فیلدی برای ویرایش ارسال نشده است")
		return
	}

	res := h.db.Model(&User{}).Where("id = ? AND is_active = ?", id, true).Updates(updates)
	if res.Error != nil {
		if strings.Contains(strings.ToLower(res.Error.Error()), "duplicate") {
			httpx.Error(w, 409, "username_taken", "این آیدی قبلاً توسط کاربر دیگری انتخاب شده است")
			return
		}
		httpx.Error(w, 500, "internal_error", "internal server error")
		return
	}

	var updated User
	if err := h.db.Select("id", "name", "first_name", "last_name", "username", "age", "email", "phone", "phone_verified_at", "role", "is_active", "created_at", "updated_at").First(&updated, id).Error; err != nil {
		httpx.Error(w, 404, "not_found", "user not found")
		return
	}
	httpx.JSON(w, 200, updated)
}

func (h *Handler) VerifyPhone(w http.ResponseWriter, r *http.Request) {
	id, ok := middleware.UserIDFromContext(r.Context())
	if !ok {
		httpx.Error(w, 401, "unauthorized", "authentication required")
		return
	}
	if h.otp == nil {
		httpx.Error(w, 503, "sms_not_configured", "SMS verification service is not configured")
		return
	}
	var in struct {
		Phone string `json:"phone"`
		Code  string `json:"code"`
	}
	if !decodeUser(w, r, &in) {
		return
	}
	normalizedPhone, err := sms.NormalizePhone(in.Phone)
	if err != nil {
		httpx.Error(w, 400, "invalid_phone", "phone number must be a valid Iranian mobile number")
		return
	}
	if err := h.otp.Verify(normalizedPhone, "verify_phone", in.Code); err != nil {
		switch {
		case errors.Is(err, sms.ErrExpiredOTP):
			httpx.Error(w, 400, "otp_expired", "verification code has expired")
		case errors.Is(err, sms.ErrTooManyAttempts):
			httpx.Error(w, 429, "too_many_attempts", "too many invalid verification attempts")
		case errors.Is(err, sms.ErrOTPNotFound), errors.Is(err, sms.ErrInvalidOTP):
			httpx.Error(w, 400, "invalid_otp", "verification code is invalid")
		default:
			httpx.Error(w, 500, "internal_error", "internal server error")
		}
		return
	}
	now := time.Now().UTC()
	res := h.db.Model(&User{}).Where("id = ? AND is_active = ?", id, true).Updates(map[string]any{
		"phone":             normalizedPhone,
		"phone_verified_at": now,
	})
	if res.Error != nil {
		if strings.Contains(strings.ToLower(res.Error.Error()), "duplicate") {
			httpx.Error(w, 409, "phone_conflict", "phone number is already linked to another account")
			return
		}
		httpx.Error(w, 500, "internal_error", "internal server error")
		return
	}
	if res.RowsAffected == 0 {
		httpx.Error(w, 404, "not_found", "user not found")
		return
	}
	httpx.JSON(w, 200, map[string]any{
		"phone":             normalizedPhone,
		"phone_verified_at": now,
	})
}

func (h *Handler) ChangePassword(w http.ResponseWriter, r *http.Request) {
	id, ok := middleware.UserIDFromContext(r.Context())
	if !ok {
		httpx.Error(w, 401, "unauthorized", "authentication required")
		return
	}
	var in struct {
		CurrentPassword string `json:"current_password"`
		NewPassword     string `json:"new_password"`
	}
	if !decodeUser(w, r, &in) {
		return
	}
	if len(in.NewPassword) < 12 || len([]byte(in.NewPassword)) > 72 {
		httpx.Error(w, 400, "validation_error", "new password must be 12-72 bytes")
		return
	}
	var user User
	if err := h.db.First(&user, id).Error; err != nil || !user.IsActive {
		httpx.Error(w, 401, "unauthorized", "authentication required")
		return
	}
	if bcrypt.CompareHashAndPassword([]byte(user.Password), []byte(in.CurrentPassword)) != nil {
		httpx.Error(w, 400, "invalid_password", "current password is incorrect")
		return
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(in.NewPassword), bcrypt.DefaultCost)
	if err != nil {
		httpx.Error(w, 500, "internal_error", "internal server error")
		return
	}
	now := time.Now().UTC()
	err = h.db.Transaction(func(tx *gorm.DB) error {
		if e := tx.Model(&User{}).Where("id = ?", id).Update("password", string(hash)).Error; e != nil {
			return e
		}
		return tx.Table("sessions").Where("user_id = ? AND revoked_at IS NULL", id).Update("revoked_at", now).Error
	})
	if err != nil {
		httpx.Error(w, 500, "internal_error", "internal server error")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func decodeUser(w http.ResponseWriter, r *http.Request, dst any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if err := d.Decode(dst); err != nil {
		httpx.Error(w, 400, "invalid_body", "invalid request body")
		return false
	}
	var extra any
	if err := d.Decode(&extra); err != io.EOF {
		httpx.Error(w, 400, "invalid_body", "request must contain one JSON object")
		return false
	}
	return true
}

func RegisterRoutes(r interface {
	Get(string, http.HandlerFunc)
	Patch(string, http.HandlerFunc)
	Put(string, http.HandlerFunc)
	Post(string, http.HandlerFunc)
}, h *Handler) {
	r.Get("/profile", h.Profile)
	r.Patch("/profile", h.UpdateProfile)
	r.Put("/profile", h.UpdateProfile)
	r.Post("/profile/change-password", h.ChangePassword)
	r.Post("/profile/verify-phone", h.VerifyPhone)
}
