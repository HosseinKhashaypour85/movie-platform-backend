package auth

import (
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"

	"movie-platform/internal/httpx"
	"movie-platform/internal/middleware"
)

type Handler struct{ Service *Service }

func NewHandler(s *Service) *Handler { return &Handler{Service: s} }

type registerRequest struct {
	FirstName string `json:"first_name"`
	LastName  string `json:"last_name"`
	Username  string `json:"username"`
	Age       *int   `json:"age"`
	Name      string `json:"name"`
	Email     string `json:"email"`
	Password  string `json:"password"`
}
type completeProfileRequest struct {
	FirstName string `json:"first_name"`
	LastName  string `json:"last_name"`
	Username  string `json:"username"`
	Age       *int   `json:"age"`
}
type loginRequest struct {
	Email    string `json:"email"`
	Password string `json:"password"`
}

func decode(r *http.Request, dst any) error {
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if e := d.Decode(dst); e != nil {
		return e
	}
	var extra any
	if e := d.Decode(&extra); e != io.EOF {
		return errors.New("request must contain one json object")
	}
	return nil
}
func (h *Handler) Register(w http.ResponseWriter, r *http.Request) {
	var q registerRequest
	if decode(r, &q) != nil {
		httpx.Error(w, 400, "invalid_json", "invalid request body")
		return
	}
	u, e := h.Service.RegisterWithProfile(q.FirstName, q.LastName, q.Name, q.Username, q.Age, q.Email, q.Password)
	if e != nil {
		switch {
		case errors.Is(e, ErrUsernameTaken):
			httpx.Error(w, 409, "username_taken", "این آیدی قبلاً انتخاب شده است، لطفاً آیدی دیگری وارد کنید")
		case errors.Is(e, ErrInvalidUsername):
			httpx.Error(w, 400, "invalid_username", "آیدی باید بین ۳ تا ۲۴ کاراکتر و فقط شامل حروف انگلیسی، عدد و _ باشد")
		case errors.Is(e, ErrEmailAlreadyExists):
			httpx.Error(w, 409, "account_conflict", "unable to create account with supplied details")
		case errors.Is(e, ErrInvalidInput):
			httpx.Error(w, 400, "invalid_input", "name, email or password is invalid")
		default:
			httpx.Error(w, 500, "internal_error", "internal server error")
		}
		return
	}
	httpx.JSON(w, 201, map[string]any{"user": u})
}

func (h *Handler) CheckUsername(w http.ResponseWriter, r *http.Request) {
	raw := r.URL.Query().Get("username")
	norm, available, err := h.Service.CheckUsernameAvailable(raw)
	if errors.Is(err, ErrInvalidUsername) {
		httpx.JSON(w, 200, map[string]any{
			"available": false,
			"valid":     false,
			"username":  strings.TrimSpace(raw),
			"message":   "آیدی باید بین ۳ تا ۲۴ کاراکتر (حروف انگلیسی، عدد و _) باشد",
		})
		return
	}
	if err != nil {
		httpx.Error(w, 500, "internal_error", "internal server error")
		return
	}
	msg := "این آیدی آزاد و قابل انتخاب است"
	if !available {
		msg = "این آیدی قبلاً انتخاب شده است"
	}
	httpx.JSON(w, 200, map[string]any{
		"available": available,
		"valid":     true,
		"username":  norm,
		"message":   msg,
	})
}

func (h *Handler) CompleteProfile(w http.ResponseWriter, r *http.Request) {
	userID, ok := middleware.UserIDFromContext(r.Context())
	if !ok {
		httpx.Error(w, 401, "unauthorized", "authentication required")
		return
	}
	var q completeProfileRequest
	if decode(r, &q) != nil {
		httpx.Error(w, 400, "invalid_json", "invalid request body")
		return
	}
	u, err := h.Service.CompleteProfile(userID, q.FirstName, q.LastName, q.Username, q.Age)
	if err != nil {
		switch {
		case errors.Is(err, ErrUsernameTaken):
			httpx.Error(w, 409, "username_taken", "این آیدی قبلاً انتخاب شده است، لطفاً آیدی دیگری وارد کنید")
		case errors.Is(err, ErrInvalidUsername):
			httpx.Error(w, 400, "invalid_username", "آیدی باید بین ۳ تا ۲۴ کاراکتر و فقط شامل حروف انگلیسی، عدد و _ باشد")
		case errors.Is(err, ErrInvalidInput):
			httpx.Error(w, 400, "invalid_input", "نام و نام خانوادگی معتبر وارد کنید")
		default:
			httpx.Error(w, 500, "internal_error", "internal server error")
		}
		return
	}
	httpx.JSON(w, 200, map[string]any{"user": u})
}
func (h *Handler) Login(w http.ResponseWriter, r *http.Request) {
	var q loginRequest
	if decode(r, &q) != nil || strings.TrimSpace(q.Email) == "" || q.Password == "" {
		httpx.Error(w, 400, "invalid_input", "email and password are required")
		return
	}
	token, refresh, u, e := h.Service.LoginWithSession(q.Email, q.Password, r.UserAgent(), clientIP(r))
	if e != nil {
		httpx.Error(w, 401, "invalid_credentials", "email or password is incorrect")
		return
	}
	httpx.JSON(w, 200, map[string]any{"access_token": token, "refresh_token": refresh, "token_type": "Bearer", "expires_in": int64(h.Service.Config.JWTTTL.Seconds()), "user": u})
}

type refreshRequest struct {
	RefreshToken string `json:"refresh_token"`
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return ""
	}
	return host
}

func (h *Handler) Refresh(w http.ResponseWriter, r *http.Request) {
	var q refreshRequest
	if decode(r, &q) != nil || strings.TrimSpace(q.RefreshToken) == "" {
		httpx.Error(w, 400, "invalid_input", "refresh_token is required")
		return
	}
	access, refresh, err := h.Service.Refresh(q.RefreshToken)
	if err != nil {
		httpx.Error(w, 401, "invalid_refresh_token", "refresh token is invalid or expired")
		return
	}
	httpx.JSON(w, 200, map[string]any{"access_token": access, "refresh_token": refresh, "token_type": "Bearer", "expires_in": int64(h.Service.Config.JWTTTL.Seconds())})
}

func (h *Handler) Logout(w http.ResponseWriter, r *http.Request) {
	userID, ok := middleware.UserIDFromContext(r.Context())
	if !ok {
		httpx.Error(w, 401, "unauthorized", "authentication required")
		return
	}
	var q refreshRequest
	if decode(r, &q) != nil || strings.TrimSpace(q.RefreshToken) == "" {
		httpx.Error(w, 400, "invalid_input", "refresh_token is required")
		return
	}
	if err := h.Service.Sessions.Revoke(q.RefreshToken, userID); err != nil {
		httpx.Error(w, 500, "internal_error", "internal server error")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) LogoutAll(w http.ResponseWriter, r *http.Request) {
	userID, ok := middleware.UserIDFromContext(r.Context())
	if !ok {
		httpx.Error(w, 401, "unauthorized", "authentication required")
		return
	}
	if err := h.Service.Sessions.RevokeAll(userID); err != nil {
		httpx.Error(w, 500, "internal_error", "internal server error")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
