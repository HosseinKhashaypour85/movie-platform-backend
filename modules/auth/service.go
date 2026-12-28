package auth

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/golang-jwt/jwt/v5"
	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"
	"movie-platform/internal/config"
	"movie-platform/modules/sms"
	"movie-platform/modules/users"
)

var (
	ErrEmailAlreadyExists = errors.New("email already exists")
	ErrUsernameTaken      = errors.New("username already taken")
	ErrInvalidUsername    = errors.New("invalid username")
	ErrInvalidCredentials = errors.New("invalid credentials")
	ErrInvalidInput       = errors.New("invalid input")
	usernameRegex         = regexp.MustCompile(`^[a-z0-9_]{3,24}$`)
)

func NormalizeUsername(raw string) (string, error) {
	u := strings.ToLower(strings.TrimSpace(raw))
	u = strings.TrimPrefix(u, "@")
	if !usernameRegex.MatchString(u) {
		return "", ErrInvalidUsername
	}
	return u, nil
}

func combineFullName(firstName, lastName, fallbackName string) (string, string, string) {
	fn := strings.TrimSpace(firstName)
	ln := strings.TrimSpace(lastName)
	full := strings.TrimSpace(strings.TrimSpace(fn + " " + ln))
	if full == "" {
		full = strings.TrimSpace(fallbackName)
	}
	return fn, ln, full
}

type Service struct {
	Users    *users.Repository
	Sessions *SessionRepository
	OTP      *sms.OTPService
	Config   config.Config
}

func NewService(u *users.Repository, sessions *SessionRepository, c config.Config, otp ...*sms.OTPService) *Service {
	var otpSvc *sms.OTPService
	if len(otp) > 0 {
		otpSvc = otp[0]
	}
	return &Service{Users: u, Sessions: sessions, OTP: otpSvc, Config: c}
}
func validate(name, email, password string) error {
	name = strings.TrimSpace(name)
	email = strings.ToLower(strings.TrimSpace(email))
	if !utf8.ValidString(name) || len(name) < 2 || len([]byte(name)) > 100 {
		return ErrInvalidInput
	}
	if len(email) > 254 || !strings.Contains(email, "@") || strings.HasPrefix(email, "@") || strings.HasSuffix(email, "@") {
		return ErrInvalidInput
	}
	if len(password) < 12 || len([]byte(password)) > 72 {
		return ErrInvalidInput
	}
	return nil
}
func normalizeAge(age *int) (*uint8, error) {
	if age == nil {
		return nil, nil
	}
	if *age < 3 || *age > 120 {
		return nil, ErrInvalidInput
	}
	v := uint8(*age)
	return &v, nil
}

func (s *Service) Register(name, email, password string) (*users.User, error) {
	return s.RegisterWithProfile("", "", name, "", nil, email, password)
}

func (s *Service) CheckUsernameAvailable(raw string) (string, bool, error) {
	norm, err := NormalizeUsername(raw)
	if err != nil {
		return "", false, err
	}
	_, err = s.Users.FindByUsername(norm)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return norm, true, nil
	}
	if err != nil {
		return norm, false, err
	}
	return norm, false, nil
}

func (s *Service) RegisterWithProfile(firstName, lastName, name, username string, age *int, email, password string) (*users.User, error) {
	fn, ln, fullName := combineFullName(firstName, lastName, name)
	if e := validate(fullName, email, password); e != nil {
		return nil, e
	}
	agePtr, err := normalizeAge(age)
	if err != nil {
		return nil, err
	}
	var usernamePtr *string
	if strings.TrimSpace(username) != "" {
		norm, err := NormalizeUsername(username)
		if err != nil {
			return nil, err
		}
		if _, err := s.Users.FindByUsername(norm); err == nil {
			return nil, ErrUsernameTaken
		} else if !errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, err
		}
		usernamePtr = &norm
	}
	email = strings.ToLower(strings.TrimSpace(email))
	hash, e := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if e != nil {
		return nil, e
	}
	u := &users.User{
		Name:      fullName,
		FirstName: fn,
		LastName:  ln,
		Username:  usernamePtr,
		Age:       agePtr,
		Email:     email,
		Password:  string(hash),
		Role:      "user",
		IsActive:  true,
	}
	if e = s.Users.Create(u); e != nil {
		low := strings.ToLower(e.Error())
		if strings.Contains(low, "username") && strings.Contains(low, "duplicate") {
			return nil, ErrUsernameTaken
		}
		if strings.Contains(low, "duplicate") {
			return nil, ErrEmailAlreadyExists
		}
		return nil, e
	}
	return u, nil
}

func (s *Service) CompleteProfile(userID uint, firstName, lastName, username string, age *int) (*users.User, error) {
	fn, ln, fullName := combineFullName(firstName, lastName, "")
	if !utf8.ValidString(fn) || len(fn) < 2 || !utf8.ValidString(ln) || len(ln) < 2 || len([]byte(fullName)) > 100 {
		return nil, ErrInvalidInput
	}
	agePtr, err := normalizeAge(age)
	if err != nil {
		return nil, err
	}
	norm, err := NormalizeUsername(username)
	if err != nil {
		return nil, err
	}
	if existing, err := s.Users.FindByUsername(norm); err == nil && existing.ID != userID {
		return nil, ErrUsernameTaken
	} else if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, err
	}
	if err := s.Users.UpdateProfileIdentity(userID, fullName, fn, ln, norm, agePtr); err != nil {
		low := strings.ToLower(err.Error())
		if strings.Contains(low, "duplicate") {
			return nil, ErrUsernameTaken
		}
		return nil, err
	}
	return s.Users.FindByID(userID)
}
func (s *Service) Login(email, password string) (string, *users.User, error) {
	access, _, user, err := s.LoginWithSession(email, password, "", "")
	return access, user, err
}

func (s *Service) LoginWithSession(email, password, userAgent, ip string) (string, string, *users.User, error) {
	u, e := s.Users.FindByEmail(strings.ToLower(strings.TrimSpace(email)))
	if e != nil {
		return "", "", nil, ErrInvalidCredentials
	}
	if !u.IsActive || bcrypt.CompareHashAndPassword([]byte(u.Password), []byte(password)) != nil {
		return "", "", nil, ErrInvalidCredentials
	}
	signed, refresh, err := s.issueTokens(u, userAgent, ip)
	if err != nil {
		return "", "", nil, err
	}
	return signed, refresh, u, nil
}

func (s *Service) issueTokens(u *users.User, userAgent, ip string) (string, string, error) {
	now := time.Now()
	c := jwt.MapClaims{"user_id": u.ID, "role": u.Role, "iss": s.Config.JWTIssuer, "sub": fmt.Sprint(u.ID), "iat": now.Unix(), "exp": now.Add(s.Config.JWTTTL).Unix()}
	t := jwt.NewWithClaims(jwt.SigningMethodHS256, c)
	signed, err := t.SignedString(s.Config.JWTSecret)
	if err != nil {
		return "", "", err
	}
	refresh, err := s.Sessions.Create(u.ID, userAgent, ip)
	if err != nil {
		return "", "", err
	}
	return signed, refresh, nil
}

func (s *Service) Refresh(raw string) (string, string, error) {
	userID, rotated, err := s.Sessions.Rotate(raw)
	if err != nil {
		return "", "", ErrInvalidRefreshToken
	}
	user, err := s.Users.FindByID(userID)
	if err != nil || !user.IsActive {
		_ = s.Sessions.Revoke(rotated, userID)
		return "", "", ErrInvalidRefreshToken
	}
	now := time.Now()
	claims := jwt.MapClaims{"user_id": user.ID, "role": user.Role, "iss": s.Config.JWTIssuer, "sub": fmt.Sprint(user.ID), "iat": now.Unix(), "exp": now.Add(s.Config.JWTTTL).Unix()}
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	access, err := token.SignedString(s.Config.JWTSecret)
	if err != nil {
		return "", "", err
	}
	return access, rotated, nil
}
