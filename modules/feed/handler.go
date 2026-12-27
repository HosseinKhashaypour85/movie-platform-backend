package feed

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"gorm.io/gorm"
	"movie-platform/internal/httpx"
	telegramarchive "movie-platform/modules/telegram_archive"
)

type FeedLike struct {
	ID           uint      `gorm:"primaryKey" json:"id"`
	SubmissionID uint      `gorm:"uniqueIndex:uq_feed_like;index:idx_feed_likes_sub;not null" json:"submission_id"`
	UserKey      string    `gorm:"size:120;uniqueIndex:uq_feed_like;not null" json:"user_key"`
	CreatedAt    time.Time `json:"created_at"`
}

func (FeedLike) TableName() string { return "feed_likes" }

type FeedComment struct {
	ID           uint      `gorm:"primaryKey" json:"id"`
	SubmissionID uint      `gorm:"index:idx_feed_comments_sub;not null" json:"submission_id"`
	AuthorName   string    `gorm:"size:120;not null" json:"author_name"`
	Body         string    `gorm:"type:text;not null" json:"body"`
	CreatedAt    time.Time `json:"created_at"`
}

func (FeedComment) TableName() string { return "feed_comments" }

type FeedItem struct {
	ID              uint    `json:"id"`
	MediaID         uint    `json:"media_id"`
	Kind            string  `json:"kind"`
	Title           string  `json:"title"`
	Caption         string  `json:"caption"`
	PosterURL       string  `json:"poster_url,omitempty"`
	StreamURL       string  `json:"stream_url"`
	ClipStartRatio  float64 `json:"clip_start_ratio"`
	ClipDurationSec int     `json:"clip_duration_sec"`
	HighlightLabel  string  `json:"highlight_label"`
	LikesCount      int64   `json:"likes_count"`
	CommentsCount   int64   `json:"comments_count"`
	Liked           bool    `json:"liked"`
}

type Handler struct {
	db *gorm.DB
}

func NewHandler(db *gorm.DB) *Handler {
	return &Handler{db: db}
}

func RegisterPublicRoutes(r chi.Router, h *Handler) {
	r.Get("/feed", h.ListFeed)
	r.Post("/feed/{id}/like", h.ToggleLike)
	r.Get("/feed/{id}/comments", h.ListComments)
	r.Post("/feed/{id}/comments", h.CreateComment)
}

var (
	reLink   = regexp.MustCompile(`(?i)(?:https?://\S+|www\.\S+|t\.me/\S+|@[A-Za-z0-9_]{3,})`)
	reSpaces = regexp.MustCompile(`\s{2,}`)
)

func cleanText(s string) string {
	s = reLink.ReplaceAllString(s, "")
	s = reSpaces.ReplaceAllString(s, " ")
	return strings.TrimSpace(s)
}

func resolvePoster(note string) string {
	s := strings.TrimSpace(note)
	if strings.HasPrefix(s, "/api/v1/uploads/") {
		return s
	}
	if (strings.HasPrefix(s, "http://") || strings.HasPrefix(s, "https://")) && !strings.HasPrefix(s, "https://t.me/") {
		return s
	}
	return ""
}

func (h *Handler) ListFeed(w http.ResponseWriter, r *http.Request) {
	userKey := strings.TrimSpace(r.URL.Query().Get("user_key"))

	var subs []telegramarchive.Submission
	if err := h.db.Where("status = ? AND kind IN ? AND (telegram_file_id <> '' OR source_url <> '')", "approved", []string{"movie", "series"}).
		Order("created_at DESC").
		Limit(60).
		Find(&subs).Error; err != nil {
		httpx.Error(w, http.StatusInternalServerError, "internal_error", "failed to load feed")
		return
	}

	// Count likes & comments per submission in batch
	type countRow struct {
		SubmissionID uint  `gorm:"column:submission_id"`
		Cnt          int64 `gorm:"column:cnt"`
	}
	likeCounts := make(map[uint]int64)
	var lRows []countRow
	_ = h.db.Model(&FeedLike{}).Select("submission_id, COUNT(*) AS cnt").Group("submission_id").Scan(&lRows).Error
	for _, row := range lRows {
		likeCounts[row.SubmissionID] = row.Cnt
	}

	commentCounts := make(map[uint]int64)
	var cRows []countRow
	_ = h.db.Model(&FeedComment{}).Select("submission_id, COUNT(*) AS cnt").Group("submission_id").Scan(&cRows).Error
	for _, row := range cRows {
		commentCounts[row.SubmissionID] = row.Cnt
	}

	likedSet := make(map[uint]bool)
	if userKey != "" {
		var myLikes []FeedLike
		_ = h.db.Where("user_key = ?", userKey).Find(&myLikes).Error
		for _, lk := range myLikes {
			likedSet[lk.SubmissionID] = true
		}
	}

	// Highlight offsets in the middle/climax of the movie (35%..55%)
	highlightRatios := []float64{0.42, 0.36, 0.50, 0.45, 0.38, 0.54}
	highlightLabels := []string{
		"سکانس پرطرفدار میانی",
		"لحظه اوج فیلم",
		"برش ۳۰ ثانیه‌ای منتخب",
		"سکانس اکشن و جذاب",
	}

	seenTitles := make(map[string]bool)
	items := make([]FeedItem, 0, len(subs))
	for i, s := range subs {
		title := cleanText(s.Title)
		if title == "" {
			title = fmt.Sprintf("فیلم ویژه گیت #%d", s.ID)
		}
		norm := strings.ToLower(title)
		if s.Kind == "movie" && seenTitles[norm] {
			continue
		}
		seenTitles[norm] = true

		caption := cleanText(s.Caption)
		if caption == "" {
			caption = "برش ۳۰ ثانیه‌ای از بخش‌های پرطرفدار — برای تماشای نسخه کامل روی دکمه زیر بزنید."
		}

		items = append(items, FeedItem{
			ID:              s.ID,
			MediaID:         100000 + s.ID,
			Kind:            s.Kind,
			Title:           title,
			Caption:         caption,
			PosterURL:       resolvePoster(s.AdminNote),
			StreamURL:       fmt.Sprintf("/api/v1/telegram/stream/%d", s.ID),
			ClipStartRatio:  highlightRatios[i%len(highlightRatios)],
			ClipDurationSec: 30,
			HighlightLabel:  highlightLabels[i%len(highlightLabels)],
			LikesCount:      likeCounts[s.ID],
			CommentsCount:   commentCounts[s.ID],
			Liked:           likedSet[s.ID],
		})
	}

	httpx.JSON(w, http.StatusOK, map[string]any{
		"items": items,
		"total": len(items),
	})
}

func (h *Handler) ToggleLike(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseUint(chi.URLParam(r, "id"), 10, 64)
	if err != nil || id == 0 {
		httpx.Error(w, http.StatusBadRequest, "invalid_id", "invalid feed item id")
		return
	}
	var in struct {
		UserKey string `json:"user_key"`
	}
	_ = json.NewDecoder(r.Body).Decode(&in)
	userKey := strings.TrimSpace(in.UserKey)
	if userKey == "" {
		userKey = "guest_" + strings.Split(r.RemoteAddr, ":")[0]
	}

	var existing FeedLike
	err = h.db.Where("submission_id = ? AND user_key = ?", uint(id), userKey).First(&existing).Error
	liked := false
	if err == nil {
		_ = h.db.Delete(&existing).Error
		liked = false
	} else {
		_ = h.db.Create(&FeedLike{SubmissionID: uint(id), UserKey: userKey}).Error
		liked = true
	}

	var total int64
	_ = h.db.Model(&FeedLike{}).Where("submission_id = ?", uint(id)).Count(&total).Error

	httpx.JSON(w, http.StatusOK, map[string]any{
		"liked":       liked,
		"likes_count": total,
	})
}

func (h *Handler) ListComments(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseUint(chi.URLParam(r, "id"), 10, 64)
	if err != nil || id == 0 {
		httpx.Error(w, http.StatusBadRequest, "invalid_id", "invalid feed item id")
		return
	}
	var items []FeedComment
	if err := h.db.Where("submission_id = ?", uint(id)).Order("created_at DESC").Limit(100).Find(&items).Error; err != nil {
		httpx.Error(w, http.StatusInternalServerError, "internal_error", "failed to load comments")
		return
	}
	httpx.JSON(w, http.StatusOK, map[string]any{"items": items, "total": len(items)})
}

func (h *Handler) CreateComment(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseUint(chi.URLParam(r, "id"), 10, 64)
	if err != nil || id == 0 {
		httpx.Error(w, http.StatusBadRequest, "invalid_id", "invalid feed item id")
		return
	}
	var in struct {
		AuthorName string `json:"author_name"`
		Body       string `json:"body"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		httpx.Error(w, http.StatusBadRequest, "invalid_json", "invalid json body")
		return
	}
	body := strings.TrimSpace(in.Body)
	if body == "" || len([]rune(body)) > 500 {
		httpx.Error(w, http.StatusBadRequest, "validation_error", "متن دیدگاه نامعتبر است")
		return
	}
	author := strings.TrimSpace(in.AuthorName)
	if author == "" {
		author = "کاربر گیت"
	}

	row := FeedComment{
		SubmissionID: uint(id),
		AuthorName:   author,
		Body:         body,
	}
	if err := h.db.Create(&row).Error; err != nil {
		httpx.Error(w, http.StatusInternalServerError, "internal_error", "could not save comment")
		return
	}
	var total int64
	_ = h.db.Model(&FeedComment{}).Where("submission_id = ?", uint(id)).Count(&total).Error

	httpx.JSON(w, http.StatusCreated, map[string]any{
		"comment":        row,
		"comments_count": total,
	})
}
