package library

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"gorm.io/gorm"
	"movie-platform/internal/httpx"
	"movie-platform/internal/middleware"
)

const maxUploadSize = 150 << 20 // 150 MB

var allowedFolders = map[string]bool{
	"books":  true,
	"music":  true,
	"covers": true,
}

var allowedExtensions = map[string]bool{
	".pdf":  true,
	".epub": true,
	".mp3":  true,
	".m4a":  true,
	".wav":  true,
	".ogg":  true,
	".flac": true,
	".jpg":  true,
	".jpeg": true,
	".png":  true,
	".webp": true,
}

type Handler struct {
	db        *gorm.DB
	uploadDir string
}

func NewHandler(db *gorm.DB) *Handler {
	dir := strings.TrimSpace(os.Getenv("UPLOAD_DIR"))
	if dir == "" {
		dir = "/app/uploads"
	}
	return &Handler{db: db, uploadDir: dir}
}

func RegisterPublicRoutes(r chi.Router, h *Handler) {
	r.Get("/books", h.ListPublicBooks)
	r.Get("/books/{id}", h.GetPublicBook)
	r.Get("/music", h.ListPublicMusic)
	r.Get("/music/{id}", h.GetPublicMusic)
	r.Get("/music/{id}/synced-lyrics", h.GetSyncedMusicLyrics)
}

func RegisterAdminRoutes(r chi.Router, h *Handler) {
	r.Group(func(a chi.Router) {
		a.Use(middleware.RequireRole("admin", "super_admin"))
		a.Get("/admin/books", h.ListAdminBooks)
		a.Post("/admin/books", h.CreateBook)
		a.Delete("/admin/books/{id}", h.DeleteBook)

		a.Get("/admin/music", h.ListAdminMusic)
		a.Post("/admin/music", h.CreateMusic)
		a.Put("/admin/music/{id}/lyrics", h.UpdateMusicLyrics)
		a.Post("/admin/music/fetch-lyrics", h.FetchLyrics)
		a.Delete("/admin/music/{id}", h.DeleteMusic)
	})
}

func RegisterUploadRoutes(r chi.Router, h *Handler, jwtSecret []byte, jwtIssuer string) {
	r.Get("/uploads/{folder}/{filename}", h.ServeUpload)
	r.Group(func(a chi.Router) {
		a.Use(middleware.Auth(jwtSecret, jwtIssuer))
		a.Use(middleware.RequireRole("admin", "super_admin"))
		a.Post("/admin/uploads/file", h.UploadFile)
	})
}

func (h *Handler) UploadFile(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxUploadSize)
	if err := r.ParseMultipartForm(32 << 20); err != nil {
		httpx.Error(w, http.StatusBadRequest, "invalid_upload", "file is too large or invalid multipart upload")
		return
	}
	folder := strings.ToLower(strings.TrimSpace(r.FormValue("folder")))
	if !allowedFolders[folder] {
		folder = "books"
	}

	file, header, err := r.FormFile("file")
	if err != nil {
		httpx.Error(w, http.StatusBadRequest, "missing_file", "file field is required")
		return
	}
	defer file.Close()

	ext := strings.ToLower(filepath.Ext(header.Filename))
	if !allowedExtensions[ext] {
		httpx.Error(w, http.StatusBadRequest, "unsupported_file_type", "unsupported file extension")
		return
	}

	targetDir := filepath.Join(h.uploadDir, folder)
	if err := os.MkdirAll(targetDir, 0o755); err != nil {
		httpx.Error(w, http.StatusInternalServerError, "storage_error", "could not prepare upload directory")
		return
	}

	var rnd [16]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		httpx.Error(w, http.StatusInternalServerError, "storage_error", "could not generate filename")
		return
	}
	filename := hex.EncodeToString(rnd[:]) + ext
	fullPath := filepath.Join(targetDir, filename)

	dst, err := os.Create(fullPath)
	if err != nil {
		httpx.Error(w, http.StatusInternalServerError, "storage_error", "could not save uploaded file")
		return
	}
	defer dst.Close()

	written, err := io.Copy(dst, file)
	if err != nil {
		_ = os.Remove(fullPath)
		httpx.Error(w, http.StatusInternalServerError, "storage_error", "failed writing uploaded file")
		return
	}

	httpx.JSON(w, http.StatusCreated, map[string]any{
		"url":        "/api/v1/uploads/" + folder + "/" + filename,
		"filename":   filename,
		"size_bytes": written,
		"folder":     folder,
	})
}

func (h *Handler) ServeUpload(w http.ResponseWriter, r *http.Request) {
	folder := strings.ToLower(strings.TrimSpace(chi.URLParam(r, "folder")))
	filename := filepath.Base(strings.TrimSpace(chi.URLParam(r, "filename")))
	if !allowedFolders[folder] || filename == "" || filename == "." || filename == ".." {
		httpx.Error(w, http.StatusNotFound, "not_found", "file not found")
		return
	}
	fullPath := filepath.Join(h.uploadDir, folder, filename)
	if _, err := os.Stat(fullPath); err != nil {
		httpx.Error(w, http.StatusNotFound, "not_found", "file not found")
		return
	}
	w.Header().Set("Cache-Control", "public, max-age=86400")
	w.Header().Set("Accept-Ranges", "bytes")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	http.ServeFile(w, r, fullPath)
}

func (h *Handler) ListPublicBooks(w http.ResponseWriter, r *http.Request) {
	var items []Book
	if err := h.db.Where("is_published = ?", true).Order("id DESC").Limit(100).Find(&items).Error; err != nil {
		httpx.Error(w, http.StatusInternalServerError, "internal_error", "internal server error")
		return
	}
	httpx.JSON(w, http.StatusOK, map[string]any{"items": items})
}

func (h *Handler) GetPublicBook(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseUint(chi.URLParam(r, "id"), 10, 64)
	if err != nil || id == 0 {
		httpx.Error(w, http.StatusBadRequest, "invalid_id", "invalid book id")
		return
	}
	var item Book
	if err := h.db.Where("id = ? AND is_published = ?", id, true).First(&item).Error; err != nil {
		httpx.Error(w, http.StatusNotFound, "not_found", "book not found")
		return
	}
	httpx.JSON(w, http.StatusOK, item)
}

func (h *Handler) ListAdminBooks(w http.ResponseWriter, r *http.Request) {
	var items []Book
	if err := h.db.Order("id DESC").Limit(200).Find(&items).Error; err != nil {
		httpx.Error(w, http.StatusInternalServerError, "internal_error", "internal server error")
		return
	}
	httpx.JSON(w, http.StatusOK, map[string]any{"items": items})
}

func (h *Handler) CreateBook(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Title           string  `json:"title"`
		Author          string  `json:"author"`
		Category        string  `json:"category"`
		Description     string  `json:"description"`
		CoverURL        string  `json:"cover_url"`
		FileURL         string  `json:"file_url"`
		AudioURL        string  `json:"audio_url"`
		PagesOrDuration string  `json:"pages_or_duration"`
		Rating          float32 `json:"rating"`
		IsPublished     *bool   `json:"is_published"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		httpx.Error(w, http.StatusBadRequest, "invalid_json", "invalid request body")
		return
	}
	in.Title = strings.TrimSpace(in.Title)
	in.Author = strings.TrimSpace(in.Author)
	if in.Title == "" || in.Author == "" {
		httpx.Error(w, http.StatusBadRequest, "validation_error", "title and author are required")
		return
	}
	if strings.TrimSpace(in.Category) == "" {
		in.Category = "رمان"
	}
	rating := in.Rating
	if rating <= 0 || rating > 5 {
		rating = 4.8
	}
	published := true
	if in.IsPublished != nil {
		published = *in.IsPublished
	}
	row := Book{
		Title:           in.Title,
		Author:          in.Author,
		Category:        strings.TrimSpace(in.Category),
		Description:     strings.TrimSpace(in.Description),
		CoverURL:        strings.TrimSpace(in.CoverURL),
		FileURL:         strings.TrimSpace(in.FileURL),
		AudioURL:        strings.TrimSpace(in.AudioURL),
		PagesOrDuration: strings.TrimSpace(in.PagesOrDuration),
		Rating:          rating,
		IsPublished:     published,
	}
	if err := h.db.Create(&row).Error; err != nil {
		httpx.Error(w, http.StatusInternalServerError, "internal_error", "could not create book")
		return
	}
	httpx.JSON(w, http.StatusCreated, row)
}

func (h *Handler) DeleteBook(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseUint(chi.URLParam(r, "id"), 10, 64)
	if err != nil || id == 0 {
		httpx.Error(w, http.StatusBadRequest, "invalid_id", "invalid book id")
		return
	}
	if err := h.db.Delete(&Book{}, id).Error; err != nil {
		httpx.Error(w, http.StatusInternalServerError, "internal_error", "could not delete book")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) ListPublicMusic(w http.ResponseWriter, r *http.Request) {
	var items []MusicTrack
	if err := h.db.Where("is_published = ?", true).Order("id DESC").Limit(100).Find(&items).Error; err != nil {
		httpx.Error(w, http.StatusInternalServerError, "internal_error", "internal server error")
		return
	}
	httpx.JSON(w, http.StatusOK, map[string]any{"items": items})
}

func (h *Handler) GetPublicMusic(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseUint(chi.URLParam(r, "id"), 10, 64)
	if err != nil || id == 0 {
		httpx.Error(w, http.StatusBadRequest, "invalid_id", "invalid music id")
		return
	}
	var item MusicTrack
	if err := h.db.Where("id = ? AND is_published = ?", id, true).First(&item).Error; err != nil {
		httpx.Error(w, http.StatusNotFound, "not_found", "music track not found")
		return
	}
	httpx.JSON(w, http.StatusOK, item)
}

func (h *Handler) ListAdminMusic(w http.ResponseWriter, r *http.Request) {
	var items []MusicTrack
	if err := h.db.Order("id DESC").Limit(200).Find(&items).Error; err != nil {
		httpx.Error(w, http.StatusInternalServerError, "internal_error", "internal server error")
		return
	}
	httpx.JSON(w, http.StatusOK, map[string]any{"items": items})
}

func (h *Handler) CreateMusic(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Title       string `json:"title"`
		Artist      string `json:"artist"`
		Album       string `json:"album"`
		Category    string `json:"category"`
		CoverURL    string `json:"cover_url"`
		AudioURL        string `json:"audio_url"`
		Duration        string `json:"duration"`
		Lyrics          string `json:"lyrics"`
		LyricsSourceURL string `json:"lyrics_source_url"`
		IsPublished     *bool  `json:"is_published"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		httpx.Error(w, http.StatusBadRequest, "invalid_json", "invalid request body")
		return
	}
	in.Title = strings.TrimSpace(in.Title)
	in.Artist = strings.TrimSpace(in.Artist)
	in.AudioURL = strings.TrimSpace(in.AudioURL)
	if in.Title == "" || in.Artist == "" || in.AudioURL == "" {
		httpx.Error(w, http.StatusBadRequest, "validation_error", "title, artist, and audio_url are required")
		return
	}
	if strings.TrimSpace(in.Category) == "" {
		in.Category = "پاپ"
	}
	published := true
	if in.IsPublished != nil {
		published = *in.IsPublished
	}
	lyricsText := strings.TrimSpace(in.Lyrics)
	if lyricsText == "" && strings.TrimSpace(in.LyricsSourceURL) != "" {
		lyricsText = fetchLyricsFromURL(r.Context(), in.LyricsSourceURL)
	}
	if lyricsText == "" {
		if syncedLyr, _ := fetchSyncedLRCFromLRCLib(r.Context(), in.Title, in.Artist); syncedLyr != "" {
			lyricsText = syncedLyr
		}
	}
	row := MusicTrack{
		Title:       in.Title,
		Artist:      in.Artist,
		Album:       strings.TrimSpace(in.Album),
		Category:    strings.TrimSpace(in.Category),
		CoverURL:    strings.TrimSpace(in.CoverURL),
		AudioURL:    in.AudioURL,
		Duration:    strings.TrimSpace(in.Duration),
		Lyrics:      lyricsText,
		IsPublished: published,
	}
	if err := h.db.Create(&row).Error; err != nil {
		httpx.Error(w, http.StatusInternalServerError, "internal_error", "could not create music track")
		return
	}
	httpx.JSON(w, http.StatusCreated, row)
}

func (h *Handler) GetSyncedMusicLyrics(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseUint(chi.URLParam(r, "id"), 10, 64)
	if err != nil || id == 0 {
		httpx.Error(w, http.StatusBadRequest, "invalid_id", "invalid music id")
		return
	}
	var item MusicTrack
	if err := h.db.Where("id = ? AND is_published = ?", id, true).First(&item).Error; err != nil {
		httpx.Error(w, http.StatusNotFound, "not_found", "music track not found")
		return
	}
	if hasLRCTimestamps(item.Lyrics) {
		httpx.JSON(w, http.StatusOK, map[string]any{
			"synced": true,
			"source": "db",
			"lyrics": item.Lyrics,
		})
		return
	}
	// Try to auto-upgrade untimed lyrics using LRCLIB synced LRC and persist to DB if found.
	if syncedLyr, isSynced := fetchSyncedLRCFromLRCLib(r.Context(), item.Title, item.Artist); isSynced && syncedLyr != "" {
		_ = h.db.Model(&MusicTrack{}).Where("id = ?", item.ID).Update("lyrics", syncedLyr).Error
		httpx.JSON(w, http.StatusOK, map[string]any{
			"synced": true,
			"source": "lrclib",
			"lyrics": syncedLyr,
		})
		return
	}
	httpx.JSON(w, http.StatusOK, map[string]any{
		"synced": false,
		"source": "plain",
		"lyrics": item.Lyrics,
	})
}

func (h *Handler) UpdateMusicLyrics(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseUint(chi.URLParam(r, "id"), 10, 64)
	if err != nil || id == 0 {
		httpx.Error(w, http.StatusBadRequest, "invalid_id", "invalid music id")
		return
	}
	var in struct {
		Lyrics string `json:"lyrics"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		httpx.Error(w, http.StatusBadRequest, "invalid_json", "invalid request body")
		return
	}
	if err := h.db.Model(&MusicTrack{}).Where("id = ?", id).Update("lyrics", strings.TrimSpace(in.Lyrics)).Error; err != nil {
		httpx.Error(w, http.StatusInternalServerError, "internal_error", "could not update lyrics")
		return
	}
	httpx.JSON(w, http.StatusOK, map[string]any{"ok": true, "synced": hasLRCTimestamps(in.Lyrics)})
}

func (h *Handler) DeleteMusic(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseUint(chi.URLParam(r, "id"), 10, 64)
	if err != nil || id == 0 {
		httpx.Error(w, http.StatusBadRequest, "invalid_id", "invalid music id")
		return
	}
	if err := h.db.Delete(&MusicTrack{}, id).Error; err != nil {
		httpx.Error(w, http.StatusInternalServerError, "internal_error", "could not delete music track")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
