package auth

import (
	"github.com/go-chi/chi/v5"
	"movie-platform/internal/middleware"
)

func RegisterRoutes(r chi.Router, h *Handler) {
	r.Get("/auth/check-username", h.CheckUsername)
	r.Post("/auth/register", h.Register)
	r.Post("/auth/login", h.Login)
	r.Post("/auth/refresh", h.Refresh)
	r.Post("/auth/otp/send", h.SendOTP)
	r.Post("/auth/otp/verify", h.VerifyOTP)
	r.Post("/auth/otp/reset-password", h.ResetPasswordWithOTP)
	r.Post("/admin/auth/login", h.AdminLogin)
	r.Post("/admin/auth/totp/verify", h.AdminVerifyTOTP)
	r.Group(func(p chi.Router) {
		p.Use(middleware.Auth(h.Service.Config.JWTSecret, h.Service.Config.JWTIssuer))
		p.Post("/auth/complete-profile", h.CompleteProfile)
		p.Post("/auth/logout", h.Logout)
		p.Post("/auth/logout-all", h.LogoutAll)
	})
}
