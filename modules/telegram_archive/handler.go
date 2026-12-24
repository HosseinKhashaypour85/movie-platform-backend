package telegramarchive

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"gorm.io/gorm"
	"movie-platform/internal/httpx"
	"movie-platform/internal/middleware"
)

type Handler struct {
	db *gorm.DB
}

func NewHandler(db *gorm.DB) *Handler {
	return &Handler{db: db}
}

func (h *Handler) ListSubmissions(w http.ResponseWriter, r *http.Request) {
	status := strings.TrimSpace(r.URL.Query().Get("status"))
	kind := strings.TrimSpace(r.URL.Query().Get("kind"))
	page := queryInt(r, "page", 1, 1, 10000)
	limit := queryInt(r, "limit", 20, 1, 100)

	q := h.db.Model(&Submission{})
	if status != "" {
		if !validSubmissionStatus(status) {
			httpx.Error(w, 400, "invalid_status", "status must be pending, approved, or rejected")
			return
		}
		q = q.Where("status = ?", status)
	}
	if kind != "" {
		if kind != "movie" && kind != "series" && kind != "unknown" {
			httpx.Error(w, 400, "invalid_kind", "kind must be movie, series, or unknown")
			return
		}
		q = q.Where("kind = ?", kind)
	}

	var total int64
	if err := q.Count(&total).Error; err != nil {
		httpx.Error(w, 500, "internal_error", "internal server error")
		return
	}

	var items []Submission
	if err := q.Order("created_at DESC").Offset((page - 1) * limit).Limit(limit).Find(&items).Error; err != nil {
		httpx.Error(w, 500, "internal_error", "internal server error")
		return
	}

	httpx.JSON(w, 200, map[string]any{
		"items": items,
		"page":  page,
		"limit": limit,
		"total": total,
	})
}

func (h *Handler) GetSubmission(w http.ResponseWriter, r *http.Request) {
	id, ok := parseUintID(w, chi.URLParam(r, "id"))
	if !ok {
		return
	}
	var item Submission
	if err := h.db.First(&item, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			httpx.Error(w, 404, "not_found", "submission not found")
			return
		}
		httpx.Error(w, 500, "internal_error", "internal server error")
		return
	}
	httpx.JSON(w, 200, item)
}

type updateSubmissionRequest struct {
	Status    *string `json:"status"`
	Kind      *string `json:"kind"`
	Title     *string `json:"title"`
	SourceURL *string `json:"source_url"`
	AdminNote *string `json:"admin_note"`
}

func (h *Handler) UpdateSubmission(w http.ResponseWriter, r *http.Request) {
	id, ok := parseUintID(w, chi.URLParam(r, "id"))
	if !ok {
		return
	}
	var in updateSubmissionRequest
	if err := decodeJSON(r, &in); err != nil {
		httpx.Error(w, 400, "invalid_json", "invalid request body")
		return
	}

	updates := map[string]any{}
	if in.Status != nil {
		s := strings.TrimSpace(strings.ToLower(*in.Status))
		if !validSubmissionStatus(s) {
			httpx.Error(w, 400, "invalid_status", "status must be pending, approved, or rejected")
			return
		}
		updates["status"] = s
	}
	if in.Kind != nil {
		k := strings.TrimSpace(strings.ToLower(*in.Kind))
		if k != "movie" && k != "series" && k != "unknown" {
			httpx.Error(w, 400, "invalid_kind", "kind must be movie, series, or unknown")
			return
		}
		updates["kind"] = k
	}
	if in.Title != nil {
		t := strings.TrimSpace(*in.Title)
		if t == "" || len(t) > 255 {
			httpx.Error(w, 400, "invalid_title", "title must be between 1 and 255 characters")
			return
		}
		updates["title"] = t
	}
	if in.SourceURL != nil {
		u := strings.TrimSpace(*in.SourceURL)
		if len(u) > 1000 {
			httpx.Error(w, 400, "invalid_source_url", "source_url exceeds maximum length")
			return
		}
		updates["source_url"] = u
	}
	if in.AdminNote != nil {
		updates["admin_note"] = strings.TrimSpace(*in.AdminNote)
	}

	if len(updates) == 0 {
		httpx.Error(w, 400, "invalid_input", "no updatable fields supplied")
		return
	}

	var item Submission
	if err := h.db.First(&item, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			httpx.Error(w, 404, "not_found", "submission not found")
			return
		}
		httpx.Error(w, 500, "internal_error", "internal server error")
		return
	}

	if err := h.db.Model(&item).Updates(updates).Error; err != nil {
		httpx.Error(w, 500, "internal_error", "internal server error")
		return
	}
	if err := h.db.First(&item, id).Error; err != nil {
		httpx.Error(w, 500, "internal_error", "internal server error")
		return
	}
	httpx.JSON(w, 200, item)
}

func (h *Handler) DeleteSubmission(w http.ResponseWriter, r *http.Request) {
	id, ok := parseUintID(w, chi.URLParam(r, "id"))
	if !ok {
		return
	}
	res := h.db.Delete(&Submission{}, id)
	if res.Error != nil {
		httpx.Error(w, 500, "internal_error", "internal server error")
		return
	}
	if res.RowsAffected == 0 {
		httpx.Error(w, 404, "not_found", "submission not found")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func RegisterAdminRoutes(r chi.Router, h *Handler) {
	r.Group(func(admin chi.Router) {
		admin.Use(middleware.RequireRole("admin"))
		admin.Get("/admin/telegram-archive/submissions", h.ListSubmissions)
		admin.Get("/admin/telegram-archive/submissions/{id}", h.GetSubmission)
		admin.Patch("/admin/telegram-archive/submissions/{id}", h.UpdateSubmission)
		admin.Delete("/admin/telegram-archive/submissions/{id}", h.DeleteSubmission)
	})
}

func validSubmissionStatus(s string) bool {
	return s == "pending" || s == "approved" || s == "rejected"
}

func parseUintID(w http.ResponseWriter, raw string) (uint, bool) {
	v, err := strconv.ParseUint(strings.TrimSpace(raw), 10, 64)
	if err != nil || v == 0 {
		httpx.Error(w, 400, "invalid_id", "invalid submission id")
		return 0, false
	}
	return uint(v), true
}

func queryInt(r *http.Request, key string, def, minVal, maxVal int) int {
	v, err := strconv.Atoi(strings.TrimSpace(r.URL.Query().Get(key)))
	if err != nil {
		return def
	}
	if v < minVal {
		return minVal
	}
	if v > maxVal {
		return maxVal
	}
	return v
}

func decodeJSON(r *http.Request, dst any) error {
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if err := d.Decode(dst); err != nil {
		return err
	}
	var extra any
	if err := d.Decode(&extra); err != io.EOF {
		return errors.New("request must contain one json object")
	}
	return nil
}
