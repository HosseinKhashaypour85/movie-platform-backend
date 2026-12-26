package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/subtle"
	"encoding/base32"
	"encoding/binary"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"golang.org/x/crypto/bcrypt"
	"movie-platform/internal/httpx"
	"movie-platform/modules/users"
)

const (
	totpIssuer      = "CinemaPlus"
	totpPeriod      = 30
	totpChallengeTT = 5 * time.Minute
)

var (
	ErrForbiddenAdmin = errors.New("admin role required")
	ErrInvalidTOTP    = errors.New("invalid totp code")
	ErrInvalidToken   = errors.New("invalid challenge token")
)

func generateTOTPSecret() (string, error) {
	buf := make([]byte, 20)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(buf), nil
}

func buildOTPAuthURI(account, secret string) string {
	label := url.PathEscape(fmt.Sprintf("%s:%s", totpIssuer, account))
	q := url.Values{}
	q.Set("secret", secret)
	q.Set("issuer", totpIssuer)
	q.Set("algorithm", "SHA1")
	q.Set("digits", "6")
	q.Set("period", "30")
	return fmt.Sprintf("otpauth://totp/%s?%s", label, q.Encode())
}

func totpCodeAt(secret string, counter uint64) (string, error) {
	clean := strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(secret), " ", ""))
	key, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(clean)
	if err != nil {
		return "", err
	}
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], counter)
	mac := hmac.New(sha1.New, key)
	mac.Write(msg[:])
	sum := mac.Sum(nil)

	offset := sum[len(sum)-1] & 0x0f
	code := (uint32(sum[offset]&0x7f) << 24) |
		(uint32(sum[offset+1]) << 16) |
		(uint32(sum[offset+2]) << 8) |
		uint32(sum[offset+3])
	return fmt.Sprintf("%06d", code%1000000), nil
}

func verifyTOTP(secret, code string, now time.Time) bool {
	code = strings.TrimSpace(code)
	if len(code) != 6 {
		return false
	}
	step := uint64(now.Unix() / totpPeriod)
	for delta := -1; delta <= 1; delta++ {
		if delta < 0 && step == 0 {
			continue
		}
		candidate, err := totpCodeAt(secret, uint64(int64(step)+int64(delta)))
		if err != nil {
			continue
		}
		if subtle.ConstantTimeCompare([]byte(candidate), []byte(code)) == 1 {
			return true
		}
	}
	return false
}

func isAdminRole(role string) bool {
	r := strings.ToLower(strings.TrimSpace(role))
	return r == "admin" || r == "super_admin"
}

func (s *Service) issueAdminChallenge(u *users.User) (string, error) {
	now := time.Now()
	claims := jwt.MapClaims{
		"user_id": u.ID,
		"role":    u.Role,
		"purpose": "admin_totp_challenge",
		"iss":     s.Config.JWTIssuer,
		"sub":     fmt.Sprint(u.ID),
		"iat":     now.Unix(),
		"exp":     now.Add(totpChallengeTT).Unix(),
	}
	return jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString(s.Config.JWTSecret)
}

func (s *Service) parseAdminChallenge(tokenStr string) (uint, error) {
	parsed, err := jwt.Parse(tokenStr, func(t *jwt.Token) (any, error) {
		if _, ok := t.Method.(*jwt.SigningMethodHMAC); !ok {
			return nil, ErrInvalidToken
		}
		return s.Config.JWTSecret, nil
	})
	if err != nil || !parsed.Valid {
		return 0, ErrInvalidToken
	}
	claims, ok := parsed.Claims.(jwt.MapClaims)
	if !ok || claims["purpose"] != "admin_totp_challenge" || claims["iss"] != s.Config.JWTIssuer {
		return 0, ErrInvalidToken
	}
	rawID, ok := claims["user_id"].(float64)
	if !ok || rawID <= 0 {
		return 0, ErrInvalidToken
	}
	return uint(rawID), nil
}

type adminLoginResult struct {
	TOTPSetupRequired bool   `json:"totp_setup_required"`
	TOTPRequired      bool   `json:"totp_required"`
	ChallengeToken    string `json:"challenge_token"`
	TOTPSecret        string `json:"totp_secret,omitempty"`
	OTPAuthURI        string `json:"otpauth_uri,omitempty"`
}

func (s *Service) AdminLoginStep1(email, password string) (*adminLoginResult, error) {
	u, err := s.Users.FindByEmail(strings.ToLower(strings.TrimSpace(email)))
	if err != nil {
		return nil, ErrInvalidCredentials
	}
	if !u.IsActive || bcrypt.CompareHashAndPassword([]byte(u.Password), []byte(password)) != nil {
		return nil, ErrInvalidCredentials
	}
	if !isAdminRole(u.Role) {
		return nil, ErrForbiddenAdmin
	}

	challenge, err := s.issueAdminChallenge(u)
	if err != nil {
		return nil, err
	}

	if !u.TOTPEnabled {
		secret := strings.TrimSpace(u.TOTPSecret)
		if secret == "" {
			secret, err = generateTOTPSecret()
			if err != nil {
				return nil, err
			}
			if err := s.Users.SaveTOTPSecret(u.ID, secret); err != nil {
				return nil, err
			}
		}
		return &adminLoginResult{
			TOTPSetupRequired: true,
			TOTPRequired:      true,
			ChallengeToken:    challenge,
			TOTPSecret:        secret,
			OTPAuthURI:        buildOTPAuthURI(u.Email, secret),
		}, nil
	}

	return &adminLoginResult{
		TOTPSetupRequired: false,
		TOTPRequired:      true,
		ChallengeToken:    challenge,
	}, nil
}

func (s *Service) AdminVerifyTOTP(challengeToken, code, userAgent, ip string) (string, string, *users.User, error) {
	userID, err := s.parseAdminChallenge(strings.TrimSpace(challengeToken))
	if err != nil {
		return "", "", nil, ErrInvalidToken
	}
	u, err := s.Users.FindByID(userID)
	if err != nil || !u.IsActive || !isAdminRole(u.Role) {
		return "", "", nil, ErrForbiddenAdmin
	}
	if strings.TrimSpace(u.TOTPSecret) == "" || !verifyTOTP(u.TOTPSecret, code, time.Now().UTC()) {
		return "", "", nil, ErrInvalidTOTP
	}
	if !u.TOTPEnabled {
		if err := s.Users.EnableTOTP(u.ID); err != nil {
			return "", "", nil, err
		}
		u.TOTPEnabled = true
	}
	access, refresh, err := s.issueTokens(u, userAgent, ip)
	if err != nil {
		return "", "", nil, err
	}
	return access, refresh, u, nil
}

type adminTOTPVerifyRequest struct {
	ChallengeToken string `json:"challenge_token"`
	Code           string `json:"code"`
}

func (h *Handler) AdminLogin(w http.ResponseWriter, r *http.Request) {
	var q loginRequest
	if decode(r, &q) != nil || strings.TrimSpace(q.Email) == "" || q.Password == "" {
		httpx.Error(w, 400, "invalid_input", "email and password are required")
		return
	}
	res, err := h.Service.AdminLoginStep1(q.Email, q.Password)
	if err != nil {
		switch {
		case errors.Is(err, ErrInvalidCredentials):
			httpx.Error(w, 401, "invalid_credentials", "email or password is incorrect")
		case errors.Is(err, ErrForbiddenAdmin):
			httpx.Error(w, 403, "forbidden", "admin role required")
		default:
			httpx.Error(w, 500, "internal_error", "internal server error")
		}
		return
	}
	httpx.JSON(w, 200, res)
}

func (h *Handler) AdminVerifyTOTP(w http.ResponseWriter, r *http.Request) {
	var q adminTOTPVerifyRequest
	if decode(r, &q) != nil || strings.TrimSpace(q.ChallengeToken) == "" || strings.TrimSpace(q.Code) == "" {
		httpx.Error(w, 400, "invalid_input", "challenge_token and 6-digit code are required")
		return
	}
	access, refresh, u, err := h.Service.AdminVerifyTOTP(q.ChallengeToken, q.Code, r.UserAgent(), clientIP(r))
	if err != nil {
		switch {
		case errors.Is(err, ErrInvalidToken):
			httpx.Error(w, 401, "invalid_challenge", "admin login session expired, please sign in again")
		case errors.Is(err, ErrInvalidTOTP):
			httpx.Error(w, 401, "invalid_totp", "invalid Google Authenticator code")
		case errors.Is(err, ErrForbiddenAdmin):
			httpx.Error(w, 403, "forbidden", "admin role required")
		default:
			httpx.Error(w, 500, "internal_error", "internal server error")
		}
		return
	}
	httpx.JSON(w, 200, map[string]any{
		"access_token":  access,
		"refresh_token": refresh,
		"token_type":    "Bearer",
		"expires_in":    int64(h.Service.Config.JWTTTL.Seconds()),
		"user":          u,
	})
}
