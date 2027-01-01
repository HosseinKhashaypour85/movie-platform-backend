package telegramarchive

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"gorm.io/gorm"
	"movie-platform/internal/httpx"
	"movie-platform/internal/middleware"
)

type Handler struct {
	db           *gorm.DB
	cfg          Config
	apiClient    *http.Client
	streamClient *http.Client

	pathMu       sync.RWMutex
	filePaths    map[string]string
	inflightMu   sync.Mutex
	inflightLock map[string]*sync.Mutex
}

func NewHandler(db *gorm.DB, cfg ...Config) *Handler {
	var c Config
	if len(cfg) > 0 {
		c = cfg[0]
	} else {
		c, _ = LoadConfig()
	}
	return &Handler{
		db:           db,
		cfg:          c,
		apiClient:    newTelegramHTTPClient(20 * time.Second),
		streamClient: newTelegramHTTPClient(0), // no timeout for streaming / large getFile
		filePaths:    make(map[string]string),
		inflightLock: make(map[string]*sync.Mutex),
	}
}

func (h *Handler) lockForFileID(fileID string) *sync.Mutex {
	h.inflightMu.Lock()
	defer h.inflightMu.Unlock()
	m, ok := h.inflightLock[fileID]
	if !ok {
		m = &sync.Mutex{}
		h.inflightLock[fileID] = m
	}
	return m
}

// --- Admin Channel Management ---

func (h *Handler) ListChannels(w http.ResponseWriter, r *http.Request) {
	var items []TelegramChannel
	if err := h.db.Order("created_at DESC").Find(&items).Error; err != nil {
		httpx.Error(w, 500, "internal_error", "internal server error")
		return
	}
	httpx.JSON(w, 200, map[string]any{"items": items, "total": len(items)})
}

type createChannelRequest struct {
	Target      string `json:"target"`
	ChatID      int64  `json:"chat_id"`
	Username    string `json:"username"`
	Title       string `json:"title"`
	AutoPublish *bool  `json:"auto_publish"`
}

func (h *Handler) CreateChannel(w http.ResponseWriter, r *http.Request) {
	var in createChannelRequest
	if err := decodeJSON(r, &in); err != nil {
		httpx.Error(w, 400, "invalid_json", "invalid request body")
		return
	}

	rawTarget := strings.TrimSpace(in.Target)
	if rawTarget == "" {
		if strings.TrimSpace(in.Username) != "" {
			rawTarget = in.Username
		} else if in.ChatID != 0 {
			rawTarget = strconv.FormatInt(in.ChatID, 10)
		}
	}
	if rawTarget == "" {
		httpx.Error(w, 400, "invalid_input", "target channel id or username is required")
		return
	}

	parsedChatID, parsedUsername := normalizeChannelTarget(rawTarget)
	if in.ChatID != 0 {
		parsedChatID = in.ChatID
	}
	if parsedUsername == "" && strings.TrimSpace(in.Username) != "" {
		_, parsedUsername = normalizeChannelTarget(in.Username)
	}

	botLookup := rawTarget
	if parsedUsername != "" {
		botLookup = "@" + parsedUsername
	}
	botChatID, botTitle, botUsername := h.resolveBotChatInfo(r.Context(), botLookup)
	if botChatID != 0 {
		parsedChatID = botChatID
	}
	if parsedUsername == "" && botUsername != "" {
		parsedUsername = botUsername
	}
	if parsedChatID == 0 && parsedUsername != "" {
		parsedChatID = syntheticChatID(parsedUsername)
	}
	if parsedChatID == 0 {
		httpx.Error(w, 400, "invalid_input", "could not resolve channel id")
		return
	}

	title := strings.TrimSpace(in.Title)
	if title == "" {
		if botTitle != "" {
			title = botTitle
		} else if parsedUsername != "" {
			title = "@" + parsedUsername
		} else {
			title = fmt.Sprintf("کانال %d", parsedChatID)
		}
	}

	autoPublish := true
	if in.AutoPublish != nil {
		autoPublish = *in.AutoPublish
	}

	ch := TelegramChannel{
		ChatID:      parsedChatID,
		Username:    parsedUsername,
		Title:       title,
		AutoPublish: autoPublish,
		IsActive:    true,
	}
	if err := h.db.Create(&ch).Error; err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "duplicate") {
			httpx.Error(w, 409, "channel_conflict", "این کانال قبلاً ثبت شده است")
			return
		}
		httpx.Error(w, 500, "internal_error", "internal server error")
		return
	}

	var report extractReport
	if ch.Username != "" {
		if rep, err := h.extractChannelVideos(r.Context(), &ch); err == nil {
			report = rep
			if rep.PageTitle != "" && ch.Title == "@"+ch.Username {
				ch.Title = rep.PageTitle
				_ = h.db.Model(&ch).Update("title", rep.PageTitle).Error
			}
		}
	}

	httpx.JSON(w, 201, map[string]any{
		"channel":          ch,
		"extracted_count":  report.Extracted,
		"preview_disabled": report.PreviewDisabled,
		"message":          report.Message,
	})
}

type syncChannelRequest struct {
	FromMsgID int `json:"from_msg_id"`
	Limit     int `json:"limit"`
}

func (h *Handler) SyncChannel(w http.ResponseWriter, r *http.Request) {
	id, ok := parseUintID(w, chi.URLParam(r, "id"))
	if !ok {
		return
	}
	var ch TelegramChannel
	if err := h.db.First(&ch, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			httpx.Error(w, 404, "not_found", "channel not found")
			return
		}
		httpx.Error(w, 500, "internal_error", "internal server error")
		return
	}

	var opts syncOptions
	if r.Body != nil {
		var in syncChannelRequest
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&in); err == nil {
			opts.FromMsgID = in.FromMsgID
			opts.Limit = in.Limit
		}
	}
	if opts.FromMsgID <= 0 {
		if v, err := strconv.Atoi(strings.TrimSpace(r.URL.Query().Get("from_msg_id"))); err == nil && v > 0 {
			opts.FromMsgID = v
		}
	}
	if opts.Limit <= 0 {
		if v, err := strconv.Atoi(strings.TrimSpace(r.URL.Query().Get("limit"))); err == nil && v > 0 {
			opts.Limit = v
		}
	}

	rep, err := h.extractChannelVideosWithOpts(r.Context(), &ch, opts)
	if err != nil {
		httpx.Error(w, 502, "sync_failed", "خطا در دریافت ویدیوها از کانال تلگرام")
		return
	}
	if rep.PageTitle != "" && ch.Title == "@"+ch.Username {
		_ = h.db.Model(&ch).Update("title", rep.PageTitle).Error
	}
	httpx.JSON(w, 200, map[string]any{
		"extracted_count":   rep.Extracted,
		"skipped_large":     rep.SkippedTooLarge,
		"preview_disabled":  rep.PreviewDisabled,
		"bot_fallback_used": rep.BotFallbackUsed,
		"latest_msg_id":     rep.LatestMsgID,
		"message":           rep.Message,
		"channel_id":        ch.ID,
	})
}

type updateChannelRequest struct {
	Title       *string `json:"title"`
	Username    *string `json:"username"`
	AutoPublish *bool   `json:"auto_publish"`
	IsActive    *bool   `json:"is_active"`
}

func (h *Handler) UpdateChannel(w http.ResponseWriter, r *http.Request) {
	id, ok := parseUintID(w, chi.URLParam(r, "id"))
	if !ok {
		return
	}
	var in updateChannelRequest
	if err := decodeJSON(r, &in); err != nil {
		httpx.Error(w, 400, "invalid_json", "invalid request body")
		return
	}
	updates := map[string]any{}
	if in.Title != nil {
		t := strings.TrimSpace(*in.Title)
		if len(t) < 2 || len(t) > 200 {
			httpx.Error(w, 400, "invalid_title", "title must be 2-200 characters")
			return
		}
		updates["title"] = t
	}
	if in.Username != nil {
		updates["username"] = strings.TrimSpace(*in.Username)
	}
	if in.AutoPublish != nil {
		updates["auto_publish"] = *in.AutoPublish
	}
	if in.IsActive != nil {
		updates["is_active"] = *in.IsActive
	}
	if len(updates) == 0 {
		httpx.Error(w, 400, "invalid_input", "no updatable fields supplied")
		return
	}
	var ch TelegramChannel
	if err := h.db.First(&ch, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			httpx.Error(w, 404, "not_found", "channel not found")
			return
		}
		httpx.Error(w, 500, "internal_error", "internal server error")
		return
	}
	if err := h.db.Model(&ch).Updates(updates).Error; err != nil {
		httpx.Error(w, 500, "internal_error", "internal server error")
		return
	}
	_ = h.db.First(&ch, id)
	httpx.JSON(w, 200, ch)
}

func (h *Handler) DeleteChannel(w http.ResponseWriter, r *http.Request) {
	id, ok := parseUintID(w, chi.URLParam(r, "id"))
	if !ok {
		return
	}
	res := h.db.Delete(&TelegramChannel{}, id)
	if res.Error != nil {
		httpx.Error(w, 500, "internal_error", "internal server error")
		return
	}
	if res.RowsAffected == 0 {
		httpx.Error(w, 404, "not_found", "channel not found")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// --- Admin Submissions Management ---

func (h *Handler) ListSubmissions(w http.ResponseWriter, r *http.Request) {
	status := strings.TrimSpace(r.URL.Query().Get("status"))
	kind := strings.TrimSpace(r.URL.Query().Get("kind"))
	featuredParam := strings.TrimSpace(strings.ToLower(r.URL.Query().Get("featured")))
	searchQ := strings.TrimSpace(r.URL.Query().Get("q"))
	page := queryInt(r, "page", 1, 1, 10000)
	limit := queryInt(r, "limit", 50, 1, 200)

	q := h.db.Model(&Submission{})
	if status != "" {
		if !validSubmissionStatus(status) {
			httpx.Error(w, 400, "invalid_status", "status must be pending, approved, or rejected")
			return
		}
		q = q.Where("status = ?", status)
	}
	if kind != "" {
		if kind != "movie" && kind != "series" && kind != "music" && kind != "book" && kind != "unknown" {
			httpx.Error(w, 400, "invalid_kind", "invalid kind")
			return
		}
		q = q.Where("kind = ?", kind)
	}
	if featuredParam == "true" || featuredParam == "1" {
		q = q.Where("is_featured = ?", true)
	}
	if searchQ != "" {
		like := "%" + searchQ + "%"
		q = q.Where("title LIKE ? OR caption LIKE ? OR series_key LIKE ?", like, like, like)
	}

	var total int64
	if err := q.Count(&total).Error; err != nil {
		httpx.Error(w, 500, "internal_error", "internal server error")
		return
	}

	var items []Submission
	if err := q.Order("is_featured DESC, created_at DESC").Offset((page - 1) * limit).Limit(limit).Find(&items).Error; err != nil {
		httpx.Error(w, 500, "internal_error", "internal server error")
		return
	}
	for i := range items {
		items[i].PosterURL = resolvePosterFromNote(items[i].AdminNote)
	}

	httpx.JSON(w, 200, map[string]any{
		"items": items,
		"page":  page,
		"limit": limit,
		"total": total,
	})
}

type createSubmissionRequest struct {
	Title         string `json:"title"`
	Kind          string `json:"kind"`
	Caption       string `json:"caption"`
	SourceURL     string `json:"source_url"`
	PosterURL     string `json:"poster_url"`
	Status        string `json:"status"`
	IsFeatured    bool   `json:"is_featured"`
	SeriesKey     string `json:"series_key"`
	SeasonNumber  int    `json:"season_number"`
	EpisodeNumber int    `json:"episode_number"`
	Quality       string `json:"quality"`
	AgeRating     string `json:"age_rating"`
}

func (h *Handler) CreateSubmission(w http.ResponseWriter, r *http.Request) {
	var in createSubmissionRequest
	if err := decodeJSON(r, &in); err != nil {
		httpx.Error(w, 400, "invalid_json", "invalid request body")
		return
	}
	title := truncateRunes(in.Title, 240)
	if title == "" {
		httpx.Error(w, 400, "invalid_title", "title is required")
		return
	}
	kind := strings.TrimSpace(strings.ToLower(in.Kind))
	if kind == "" {
		kind = "movie"
	}
	if kind != "movie" && kind != "series" && kind != "music" && kind != "book" && kind != "unknown" {
		httpx.Error(w, 400, "invalid_kind", "invalid kind")
		return
	}
	status := strings.TrimSpace(strings.ToLower(in.Status))
	if status == "" {
		status = "approved"
	}
	if !validSubmissionStatus(status) {
		httpx.Error(w, 400, "invalid_status", "status must be pending, approved, or rejected")
		return
	}
	seasonNum := in.SeasonNumber
	if seasonNum <= 0 {
		seasonNum = 1
	}
	epNum := in.EpisodeNumber
	if epNum <= 0 {
		epNum = 1
	}

	ageRating := strings.TrimSpace(in.AgeRating)
	if ageRating == "" {
		ageRating = "16+"
	}
	quality := normalizeQuality(in.Quality)
	if quality == "" {
		quality = detectQuality(title + " " + in.Caption)
	}

	// Synthetic unique negative chat/msg id for manual admin archive entries
	manualMsgID := int(time.Now().UnixNano() % 2000000000)
	sub := Submission{
		TelegramChatID: -999000,
		TelegramMsgID:  manualMsgID,
		TelegramUserID: 0,
		Kind:           kind,
		SeriesKey:      truncateRunes(in.SeriesKey, 190),
		SeasonNumber:   seasonNum,
		EpisodeNumber:  epNum,
		Quality:        quality,
		AgeRating:      truncateRunes(ageRating, 16),
		Title:          title,
		Caption:        strings.TrimSpace(in.Caption),
		SourceURL:      truncateRunes(in.SourceURL, 990),
		FileType:       "video",
		Status:         status,
		IsFeatured:     in.IsFeatured,
		AdminNote:      strings.TrimSpace(in.PosterURL),
	}
	if err := h.db.Create(&sub).Error; err != nil {
		httpx.Error(w, 500, "internal_error", "failed to create archive item")
		return
	}
	sub.PosterURL = resolvePosterFromNote(sub.AdminNote)
	httpx.JSON(w, 201, sub)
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
	Status        *string `json:"status"`
	Kind          *string `json:"kind"`
	Title         *string `json:"title"`
	Caption       *string `json:"caption"`
	SourceURL     *string `json:"source_url"`
	PosterURL     *string `json:"poster_url"`
	AdminNote     *string `json:"admin_note"`
	IsFeatured    *bool   `json:"is_featured"`
	SeriesKey     *string `json:"series_key"`
	SeasonNumber  *int    `json:"season_number"`
	EpisodeNumber *int    `json:"episode_number"`
	Quality       *string `json:"quality"`
	AgeRating     *string `json:"age_rating"`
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
		if k != "movie" && k != "series" && k != "music" && k != "book" && k != "unknown" {
			httpx.Error(w, 400, "invalid_kind", "invalid kind")
			return
		}
		updates["kind"] = k
	}
	if in.Title != nil {
		t := truncateRunes(*in.Title, 240)
		if t == "" {
			httpx.Error(w, 400, "invalid_title", "title must not be empty")
			return
		}
		updates["title"] = t
	}
	if in.Caption != nil {
		updates["caption"] = strings.TrimSpace(*in.Caption)
	}
	if in.SourceURL != nil {
		u := strings.TrimSpace(*in.SourceURL)
		if len(u) > 1000 {
			httpx.Error(w, 400, "invalid_source_url", "source_url exceeds maximum length")
			return
		}
		updates["source_url"] = u
	}
	if in.PosterURL != nil {
		updates["admin_note"] = strings.TrimSpace(*in.PosterURL)
	}
	if in.AdminNote != nil {
		updates["admin_note"] = strings.TrimSpace(*in.AdminNote)
	}
	if in.IsFeatured != nil {
		updates["is_featured"] = *in.IsFeatured
	}
	if in.SeriesKey != nil {
		updates["series_key"] = truncateRunes(*in.SeriesKey, 190)
	}
	if in.SeasonNumber != nil && *in.SeasonNumber > 0 {
		updates["season_number"] = *in.SeasonNumber
	}
	if in.EpisodeNumber != nil && *in.EpisodeNumber > 0 {
		updates["episode_number"] = *in.EpisodeNumber
	}
	if in.Quality != nil {
		updates["quality"] = normalizeQuality(*in.Quality)
	}
	if in.AgeRating != nil {
		ar := truncateRunes(*in.AgeRating, 16)
		if ar != "" {
			updates["age_rating"] = ar
		}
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
	_ = h.db.First(&item, id)
	item.PosterURL = resolvePosterFromNote(item.AdminNote)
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

// --- Public Telegram Cloud Catalog & Zero-Storage Stream Proxy ---

func resolvePosterFromNote(note string) string {
	s := strings.TrimSpace(note)
	if strings.HasPrefix(s, "/api/v1/uploads/") {
		return s
	}
	if (strings.HasPrefix(s, "http://") || strings.HasPrefix(s, "https://")) && !strings.HasPrefix(s, "https://t.me/") {
		return s
	}
	return ""
}

func (h *Handler) ListPublishedCloudCatalog(w http.ResponseWriter, r *http.Request) {
	var items []Submission
	// Fetch ALL approved movie/series rows (no hard Limit) before grouping series & deduplicating qualities,
	// so newly extracted channel items or large series never push older archives out of the catalog.
	if err := h.db.Select("id", "kind", "series_key", "season_number", "episode_number", "quality", "age_rating", "imdb_rating", "release_year", "genres", "subtitle_url", "title", "caption", "telegram_file_id", "source_url", "admin_note", "is_featured", "created_at").
		Where("status = ? AND kind IN ? AND (telegram_file_id <> '' OR source_url <> '')", "approved", []string{"movie", "series"}).
		Order("is_featured DESC, created_at DESC").
		Find(&items).Error; err != nil {
		httpx.Error(w, 500, "internal_error", "internal server error")
		return
	}

	// Group series episodes by series_key so each series shows as one clean card (pointing to Episode 1),
	// while keeping all movies individually. Return ONLY clean public fields (never leak internal IDs/tokens).
	type publicCatalogItem struct {
		ID            uint      `json:"id"`
		Kind          string    `json:"kind"`
		SeriesKey     string    `json:"series_key,omitempty"`
		SeasonNumber  int       `json:"season_number,omitempty"`
		EpisodeNumber int       `json:"episode_number,omitempty"`
		Quality       string    `json:"quality,omitempty"`
		AgeRating     string    `json:"age_rating,omitempty"`
		IMDBRating    float64   `json:"imdb_rating,omitempty"`
		ReleaseYear   int       `json:"release_year,omitempty"`
		Genres        string    `json:"genres,omitempty"`
		SubtitleURL   string    `json:"subtitle_url,omitempty"`
		Title         string    `json:"title"`
		Caption       string    `json:"caption,omitempty"`
		SourceURL     string    `json:"source_url"`
		PosterURL     string    `json:"poster_url,omitempty"`
		IsFeatured    bool      `json:"is_featured"`
		EpisodeCount  int       `json:"episode_count,omitempty"`
		CreatedAt     time.Time `json:"created_at"`
	}
	toPublic := func(s Submission, epCount int, includeCaption bool) publicCatalogItem {
		q := normalizeQuality(s.Quality)
		if q == "" {
			q = "HD"
		}
		age := strings.TrimSpace(s.AgeRating)
		if age == "" {
			age = "16+"
		}
		capText := ""
		if includeCaption {
			capText = truncateRunes(stripForeignLinks(s.Caption), 180)
		}
		return publicCatalogItem{
			ID:            s.ID,
			Kind:          s.Kind,
			SeriesKey:     s.SeriesKey,
			SeasonNumber:  s.SeasonNumber,
			EpisodeNumber: s.EpisodeNumber,
			Quality:       q,
			AgeRating:     age,
			IMDBRating:    s.IMDBRating,
			ReleaseYear:   s.ReleaseYear,
			Genres:        s.Genres,
			SubtitleURL:   s.SubtitleURL,
			Title:         stripForeignLinks(s.Title),
			Caption:       capText,
			SourceURL:     s.SourceURL,
			PosterURL:     s.PosterURL,
			IsFeatured:    s.IsFeatured,
			EpisodeCount:  epCount,
			CreatedAt:     s.CreatedAt,
		}
	}

	seriesGroups := make(map[string][]Submission)
	for i := range items {
		if strings.TrimSpace(items[i].TelegramFileID) != "" {
			items[i].SourceURL = fmt.Sprintf("/api/v1/cloud/stream/%d", items[i].ID)
		}
		items[i].PosterURL = resolvePosterFromNote(items[i].AdminNote)
		if items[i].Kind == "series" && strings.TrimSpace(items[i].SeriesKey) != "" {
			seriesGroups[items[i].SeriesKey] = append(seriesGroups[items[i].SeriesKey], items[i])
		}
	}

	seenSeries := make(map[string]bool)
	seenMovies := make(map[string]bool)
	out := make([]publicCatalogItem, 0, len(items))
	for _, it := range items {
		it.Title = stripForeignLinks(it.Title)
		it.Caption = stripForeignLinks(it.Caption)
		if it.Kind == "series" && strings.TrimSpace(it.SeriesKey) != "" {
			if seenSeries[it.SeriesKey] {
				continue
			}
			seenSeries[it.SeriesKey] = true
			eps := seriesGroups[it.SeriesKey]
			// Pick earliest episode (Season 1, Ep 1) as the entry point, but keep best poster & featured flag.
			rep := eps[0]
			bestPoster := rep.PosterURL
			anyFeatured := rep.IsFeatured
			uniqueEps := make(map[string]bool)
			for _, e := range eps {
				uniqueEps[fmt.Sprintf("%d:%d", e.SeasonNumber, e.EpisodeNumber)] = true
				if e.IsFeatured {
					anyFeatured = true
				}
				if e.PosterURL != "" && bestPoster == "" {
					bestPoster = e.PosterURL
				}
				if e.SeasonNumber < rep.SeasonNumber || (e.SeasonNumber == rep.SeasonNumber && e.EpisodeNumber < rep.EpisodeNumber) {
					rep = e
				}
			}
			if rep.PosterURL == "" {
				rep.PosterURL = bestPoster
			}
			rep.IsFeatured = anyFeatured
			rep.Title = stripForeignLinks(it.SeriesKey)
			rep.Caption = stripForeignLinks(rep.Caption)
			out = append(out, toPublic(rep, len(uniqueEps), rep.IsFeatured || len(out) < 12))
			continue
		}
		normMovie := strings.ToLower(strings.TrimSpace(it.Title))
		if normMovie != "" {
			if seenMovies[normMovie] {
				continue
			}
			seenMovies[normMovie] = true
		}
		out = append(out, toPublic(it, 0, it.IsFeatured || len(out) < 12))
	}

	httpx.JSON(w, 200, map[string]any{"items": out, "total": len(out)})
}

func (h *Handler) GetPublishedCloudItem(w http.ResponseWriter, r *http.Request) {
	id, ok := parseUintID(w, chi.URLParam(r, "id"))
	if !ok {
		return
	}
	var item Submission
	if err := h.db.Where("id = ? AND status = ?", id, "approved").First(&item).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			httpx.Error(w, 404, "not_found", "media not found")
			return
		}
		httpx.Error(w, 500, "internal_error", "internal server error")
		return
	}
	item.SourceURL = fmt.Sprintf("/api/v1/cloud/stream/%d", item.ID)
	item.PosterURL = resolvePosterFromNote(item.AdminNote)
	item.Title = stripForeignLinks(item.Title)
	item.Caption = stripForeignLinks(item.Caption)

	type qualityOption struct {
		ID        uint   `json:"id"`
		Quality   string `json:"quality"`
		SourceURL string `json:"source_url"`
	}
	type episodeEntry struct {
		ID            uint            `json:"id"`
		Kind          string          `json:"kind"`
		SeriesKey     string          `json:"series_key,omitempty"`
		SeasonNumber  int             `json:"season_number"`
		EpisodeNumber int             `json:"episode_number"`
		Quality       string          `json:"quality"`
		Title         string          `json:"title"`
		SourceURL     string          `json:"source_url"`
		PosterURL     string          `json:"poster_url,omitempty"`
		Qualities     []qualityOption `json:"qualities,omitempty"`
	}

	var allQualities []qualityOption
	var episodes []episodeEntry
	var nextEpisodeID uint

	if item.Kind == "series" && strings.TrimSpace(item.SeriesKey) != "" {
		var rawEps []Submission
		if err := h.db.Where("status = ? AND kind = ? AND series_key = ?", "approved", "series", item.SeriesKey).
			Order("season_number ASC, episode_number ASC, id ASC").
			Find(&rawEps).Error; err == nil {
			groupMap := make(map[string]*episodeEntry)
			groupOrder := make([]string, 0)
			for i := range rawEps {
				rawEps[i].SourceURL = fmt.Sprintf("/api/v1/cloud/stream/%d", rawEps[i].ID)
				rawEps[i].PosterURL = resolvePosterFromNote(rawEps[i].AdminNote)
				if rawEps[i].PosterURL == "" {
					rawEps[i].PosterURL = item.PosterURL
				}
				qLabel := normalizeQuality(rawEps[i].Quality)
				if qLabel == "" {
					qLabel = detectQuality(rawEps[i].Title + " " + rawEps[i].Caption)
				}
				if qLabel == "" {
					qLabel = "HD"
				}
				rawEps[i].Quality = qLabel

				epKey := fmt.Sprintf("%d:%d", rawEps[i].SeasonNumber, rawEps[i].EpisodeNumber)
				entry, exists := groupMap[epKey]
				if !exists {
					entry = &episodeEntry{
						ID:            rawEps[i].ID,
						Kind:          rawEps[i].Kind,
						SeriesKey:     rawEps[i].SeriesKey,
						SeasonNumber:  rawEps[i].SeasonNumber,
						EpisodeNumber: rawEps[i].EpisodeNumber,
						Quality:       qLabel,
						Title:         stripForeignLinks(rawEps[i].Title),
						SourceURL:     rawEps[i].SourceURL,
						PosterURL:     rawEps[i].PosterURL,
					}
					groupMap[epKey] = entry
					groupOrder = append(groupOrder, epKey)
				} else if qualityRank(qLabel) > qualityRank(entry.Quality) {
					// Prefer highest quality as default stream for this episode
					entry.ID = rawEps[i].ID
					entry.Quality = qLabel
					entry.SourceURL = rawEps[i].SourceURL
				}
				entry.Qualities = append(entry.Qualities, qualityOption{
					ID:        rawEps[i].ID,
					Quality:   qLabel,
					SourceURL: rawEps[i].SourceURL,
				})
			}

			curKey := fmt.Sprintf("%d:%d", item.SeasonNumber, item.EpisodeNumber)
			for idx, k := range groupOrder {
				entry := groupMap[k]
				sort.Slice(entry.Qualities, func(a, b int) bool {
					return qualityRank(entry.Qualities[a].Quality) > qualityRank(entry.Qualities[b].Quality)
				})
				episodes = append(episodes, *entry)
				if k == curKey {
					allQualities = entry.Qualities
					if idx+1 < len(groupOrder) {
						nextEpisodeID = groupMap[groupOrder[idx+1]].ID
					}
				}
			}
		}
	} else {
		// Movie: also group sibling qualities with the exact same normalized title
		var siblings []Submission
		_ = h.db.Where("status = ? AND kind = ? AND title = ?", "approved", item.Kind, item.Title).
			Order("id ASC").
			Find(&siblings).Error
		for _, s := range siblings {
			qLabel := normalizeQuality(s.Quality)
			if qLabel == "" {
				qLabel = detectQuality(s.Title + " " + s.Caption)
			}
			if qLabel == "" {
				qLabel = "HD"
			}
			allQualities = append(allQualities, qualityOption{
				ID:        s.ID,
				Quality:   qLabel,
				SourceURL: fmt.Sprintf("/api/v1/cloud/stream/%d", s.ID),
			})
		}
		sort.Slice(allQualities, func(a, b int) bool {
			return qualityRank(allQualities[a].Quality) > qualityRank(allQualities[b].Quality)
		})
	}

	curQuality := normalizeQuality(item.Quality)
	if curQuality == "" {
		curQuality = detectQuality(item.Title + " " + item.Caption)
	}
	if curQuality == "" {
		curQuality = "HD"
	}
	ageRating := strings.TrimSpace(item.AgeRating)
	if ageRating == "" {
		ageRating = "16+"
	}

	httpx.JSON(w, 200, map[string]any{
		"id":              item.ID,
		"kind":            item.Kind,
		"series_key":      item.SeriesKey,
		"season_number":   item.SeasonNumber,
		"episode_number":  item.EpisodeNumber,
		"quality":         curQuality,
		"age_rating":      ageRating,
		"imdb_rating":     item.IMDBRating,
		"release_year":    item.ReleaseYear,
		"genres":          item.Genres,
		"subtitle_url":    item.SubtitleURL,
		"qualities":       allQualities,
		"title":           item.Title,
		"caption":         item.Caption,
		"source_url":      item.SourceURL,
		"poster_url":      item.PosterURL,
		"episodes":        episodes,
		"next_episode_id": nextEpisodeID,
	})
}

// StreamTelegramFile streams video bytes directly from Telegram Cloud (via Bot API getFile
// OR extracted public channel CDN URL) with HTTP Range support and zero disk usage.
func (h *Handler) StreamTelegramFile(w http.ResponseWriter, r *http.Request) {
	id, ok := parseUintID(w, chi.URLParam(r, "id"))
	if !ok {
		return
	}

	var item Submission
	if err := h.db.First(&item, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			httpx.Error(w, 404, "not_found", "media not found")
			return
		}
		httpx.Error(w, 500, "internal_error", "internal server error")
		return
	}

	var fileURL string
	if item.TelegramFileID != "" {
		if strings.TrimSpace(h.cfg.Token) == "" {
			httpx.Error(w, 503, "telegram_not_configured", "Telegram archive bot token is not configured")
			return
		}
		// Fast path: serve directly if we already resolved this file_id to a local path on disk.
		h.pathMu.RLock()
		resolvedPath := h.filePaths[item.TelegramFileID]
		h.pathMu.RUnlock()
		if resolvedPath != "" {
			if _, err := os.Stat(resolvedPath); err != nil {
				resolvedPath = ""
			}
		}

		if resolvedPath == "" {
			// Serialize concurrent Range/metadata requests for the same file_id so telegram-bot-api only downloads once.
			fl := h.lockForFileID(item.TelegramFileID)
			fl.Lock()
			h.pathMu.RLock()
			resolvedPath = h.filePaths[item.TelegramFileID]
			h.pathMu.RUnlock()
			if resolvedPath != "" {
				if _, err := os.Stat(resolvedPath); err != nil {
					resolvedPath = ""
				}
			}
			if resolvedPath == "" {
				getFileURL := fmt.Sprintf("%s/bot%s/getFile?file_id=%s", h.cfg.APIBaseURL, h.cfg.Token, item.TelegramFileID)
				metaReq, err := http.NewRequestWithContext(r.Context(), http.MethodGet, getFileURL, nil)
				if err != nil {
					fl.Unlock()
					httpx.Error(w, 500, "internal_error", "failed to prepare telegram request")
					return
				}
				metaResp, err := h.streamClient.Do(metaReq)
				if err != nil {
					fl.Unlock()
					httpx.Error(w, 502, "telegram_upstream_error", "failed to resolve file on Telegram cloud")
					return
				}
				var tgFile struct {
					OK     bool `json:"ok"`
					Result struct {
						FilePath string `json:"file_path"`
						FileSize int64  `json:"file_size"`
					} `json:"result"`
				}
				decErr := json.NewDecoder(metaResp.Body).Decode(&tgFile)
				metaResp.Body.Close()
				if decErr != nil || !tgFile.OK || tgFile.Result.FilePath == "" {
					fl.Unlock()
					httpx.Error(w, 502, "telegram_file_unavailable", "Telegram cloud file could not be resolved")
					return
				}
				resolvedPath = tgFile.Result.FilePath
				if strings.HasPrefix(resolvedPath, "/var/lib/telegram-bot-api/") {
					h.pathMu.Lock()
					h.filePaths[item.TelegramFileID] = resolvedPath
					h.pathMu.Unlock()
				}
			}
			fl.Unlock()
		}

		// Local Telegram Bot API (--local) returns an absolute path inside /var/lib/telegram-bot-api/
		if strings.HasPrefix(resolvedPath, "/") {
			cleanPath := filepath.Clean(resolvedPath)
			if !strings.HasPrefix(cleanPath, "/var/lib/telegram-bot-api/") {
				httpx.Error(w, 403, "invalid_local_path", "invalid telegram local file path")
				return
			}
			f, err := os.Open(cleanPath)
			if err != nil {
				httpx.Error(w, 502, "telegram_file_unavailable", "Telegram local file not accessible")
				return
			}
			defer f.Close()
			st, err := f.Stat()
			if err != nil {
				httpx.Error(w, 502, "telegram_file_unavailable", "Telegram local file stat failed")
				return
			}
			ct := "video/mp4"
			ext := strings.ToLower(filepath.Ext(cleanPath))
			switch {
			case item.Kind == "music" || ext == ".mp3":
				ct = "audio/mpeg"
			case ext == ".m4a":
				ct = "audio/mp4"
			case ext == ".ogg":
				ct = "audio/ogg"
			case ext == ".wav":
				ct = "audio/wav"
			case ext == ".flac":
				ct = "audio/flac"
			case item.Kind == "book" && ext == ".epub":
				ct = "application/epub+zip"
			case item.Kind == "book" || ext == ".pdf":
				ct = "application/pdf"
			}
			w.Header().Set("Content-Type", ct)
			w.Header().Set("Cache-Control", "no-store")
			http.ServeContent(w, r, filepath.Base(cleanPath), st.ModTime(), f)
			return
		}

		fileURL = fmt.Sprintf("%s/file/bot%s/%s", h.cfg.APIBaseURL, h.cfg.Token, resolvedPath)
	} else if strings.HasPrefix(item.SourceURL, "http://") || strings.HasPrefix(item.SourceURL, "https://") {
		fileURL = item.SourceURL
	} else {
		httpx.Error(w, 404, "no_telegram_file", "submission has no playable stream URL")
		return
	}

	doStream := func(target string) (*http.Response, error) {
		streamReq, err := http.NewRequestWithContext(r.Context(), http.MethodGet, target, nil)
		if err != nil {
			return nil, err
		}
		if rng := r.Header.Get("Range"); rng != "" {
			streamReq.Header.Set("Range", rng)
		}
		streamReq.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/124.0.0.0 Safari/537.36")
		return h.streamClient.Do(streamReq)
	}

	streamResp, err := doStream(fileURL)
	if (err != nil || streamResp.StatusCode == http.StatusForbidden || streamResp.StatusCode == http.StatusNotFound || streamResp.StatusCode == http.StatusGone) && item.TelegramFileID == "" && strings.HasPrefix(item.AdminNote, "https://t.me/") {
		if streamResp != nil {
			streamResp.Body.Close()
		}
		if fresh := h.resolveFreshTelegramVideoURL(r.Context(), item.AdminNote); fresh != "" {
			_ = h.db.Model(&item).Update("source_url", fresh).Error
			streamResp, err = doStream(fresh)
		}
	}
	if err != nil || streamResp == nil {
		httpx.Error(w, 502, "telegram_stream_failed", "failed to stream media from Telegram cloud")
		return
	}
	defer streamResp.Body.Close()

	ct := streamResp.Header.Get("Content-Type")
	if ct == "" || ct == "application/octet-stream" {
		ct = "video/mp4"
	}
	w.Header().Set("Content-Type", ct)
	if cl := streamResp.Header.Get("Content-Length"); cl != "" {
		w.Header().Set("Content-Length", cl)
	}
	if cr := streamResp.Header.Get("Content-Range"); cr != "" {
		w.Header().Set("Content-Range", cr)
	}
	w.Header().Set("Accept-Ranges", "bytes")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(streamResp.StatusCode)
	_, _ = io.Copy(w, streamResp.Body)
}

func RegisterPublicRoutes(r chi.Router, h *Handler) {
	r.Get("/telegram/catalog", h.ListPublishedCloudCatalog)
	r.Get("/telegram/catalog/{id}", h.GetPublishedCloudItem)
	r.Get("/telegram/stream/{id}", h.StreamTelegramFile)
	// DPI-safe neutral aliases (no "telegram" keyword in plain HTTP URLs)
	r.Get("/cloud/catalog", h.ListPublishedCloudCatalog)
	r.Get("/cloud/catalog/{id}", h.GetPublishedCloudItem)
	r.Get("/cloud/stream/{id}", h.StreamTelegramFile)
	r.Get("/cloud/subtitle/{id}", h.ServeSubmissionSubtitle)
}

func RegisterProtectedRoutes(r chi.Router, h *Handler) {
	r.Get("/cloud/progress", h.ListCloudWatchProgress)
	r.Put("/cloud/progress/{id}", h.UpsertCloudWatchProgress)
	r.Delete("/cloud/progress/{id}", h.DeleteCloudWatchProgress)
}

func RegisterAdminRoutes(r chi.Router, h *Handler) {
	r.Group(func(admin chi.Router) {
		admin.Use(middleware.RequireRole("admin", "super_admin"))
		admin.Get("/admin/telegram-archive/channels", h.ListChannels)
		admin.Post("/admin/telegram-archive/channels", h.CreateChannel)
		admin.Post("/admin/telegram-archive/channels/{id}/sync", h.SyncChannel)
		admin.Patch("/admin/telegram-archive/channels/{id}", h.UpdateChannel)
		admin.Delete("/admin/telegram-archive/channels/{id}", h.DeleteChannel)

		admin.Get("/admin/telegram-archive/submissions", h.ListSubmissions)
		admin.Post("/admin/telegram-archive/submissions", h.CreateSubmission)
		admin.Get("/admin/telegram-archive/submissions/{id}", h.GetSubmission)
		admin.Patch("/admin/telegram-archive/submissions/{id}", h.UpdateSubmission)
		admin.Delete("/admin/telegram-archive/submissions/{id}", h.DeleteSubmission)
		admin.Post("/admin/telegram-archive/submissions/{id}/subtitle", h.UploadSubmissionSubtitle)
		admin.Post("/admin/telegram-archive/enrich", h.EnrichArchiveMetadata)
	})
}

func validSubmissionStatus(s string) bool {
	return s == "pending" || s == "approved" || s == "rejected"
}

func parseUintID(w http.ResponseWriter, raw string) (uint, bool) {
	v, err := strconv.ParseUint(strings.TrimSpace(raw), 10, 64)
	if err != nil || v == 0 {
		httpx.Error(w, 400, "invalid_id", "invalid id")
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
