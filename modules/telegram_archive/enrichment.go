package telegramarchive

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"gorm.io/gorm/clause"
	"movie-platform/internal/httpx"
	"movie-platform/internal/middleware"
)

var (
	reIMDBRating    = regexp.MustCompile(`(?i)(?:imdb|امتیاز(?:\s*imdb)?)\s*[:：\-]?\s*([0-9](?:[\.,][0-9])?)`)
	reYearGregorian = regexp.MustCompile(`\b(19[5-9][0-9]|20[0-2][0-9])\b`)
	reYearPersian   = regexp.MustCompile(`\b(13[4-9][0-9]|140[0-6])\b`)
	reSRTTimestamp  = regexp.MustCompile(`(\d{2}:\d{2}:\d{2}),(\d{3})\s*-->\s*(\d{2}:\d{2}:\d{2}),(\d{3})`)
)

var knownGenreKeywords = []struct {
	Label    string
	Keywords []string
}{
	{"اکشن", []string{"اکشن", "action", "رزمی", "جنگی"}},
	{"کمدی", []string{"کمدی", "طنز", "comedy"}},
	{"درام", []string{"درام", "اجتماعی", "drama"}},
	{"ترسناک", []string{"ترسناک", "وحشت", "horror", "اسلشر"}},
	{"هیجان‌انگیز", []string{"هیجان‌انگیز", "هیجان انگیز", "مهیج", "thriller", "معمایی", "mystery"}},
	{"جنایی", []string{"جنایی", "پلیسی", "مافیایی", "crime"}},
	{"عاشقانه", []string{"عاشقانه", "رمانتیک", "romance"}},
	{"علمی تخیلی", []string{"علمی تخیلی", "علمی‌تخیلی", "تخیلی", "sci-fi", "science fiction"}},
	{"فانتزی", []string{"فانتزی", "ماجراجویی", "fantasy", "adventure"}},
	{"انیمیشن", []string{"انیمیشن", "کارتون", "animation"}},
	{"انیمه", []string{"انیمه", "anime"}},
	{"تاریخی", []string{"تاریخی", "بیوگرافی", "زندگی‌نامه", "history", "biography"}},
	{"خانوادگی", []string{"خانوادگی", "کودک", "family"}},
	{"مستند", []string{"مستند", "documentary"}},
	{"ایرانی", []string{"ایرانی", "ایران", "تهران", "محصول: ایران", "محصول : ایران"}},
}

func persianDigitsToASCII(s string) string {
	r := strings.NewReplacer(
		"۰", "0", "۱", "1", "۲", "2", "۳", "3", "۴", "4",
		"۵", "5", "۶", "6", "۷", "7", "۸", "8", "۹", "9",
	)
	return r.Replace(s)
}

func extractMetadataFromText(title, caption string) (rating float64, year int, genres string) {
	combined := persianDigitsToASCII(title + "\n" + caption)
	if m := reIMDBRating.FindStringSubmatch(combined); len(m) == 2 {
		v := strings.ReplaceAll(m[1], ",", ".")
		if parsed, err := strconv.ParseFloat(v, 64); err == nil && parsed > 0 && parsed <= 10 {
			rating = parsed
		}
	}
	if m := reYearGregorian.FindStringSubmatch(combined); len(m) == 2 {
		if y, err := strconv.Atoi(m[1]); err == nil {
			year = y
		}
	} else if m := reYearPersian.FindStringSubmatch(combined); len(m) == 2 {
		if y, err := strconv.Atoi(m[1]); err == nil {
			year = y
		}
	}
	lower := strings.ToLower(combined)
	found := make([]string, 0, 4)
	for _, g := range knownGenreKeywords {
		for _, kw := range g.Keywords {
			if strings.Contains(lower, kw) {
				found = append(found, g.Label)
				break
			}
		}
		if len(found) >= 4 {
			break
		}
	}
	genres = strings.Join(found, "، ")
	return rating, year, genres
}

// --- Subtitle (.srt -> .vtt) Upload & Serving ---

func convertSRTToVTT(raw string) string {
	s := strings.TrimPrefix(raw, "\xef\xbb\xbf")
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	s = strings.TrimSpace(s)
	if strings.HasPrefix(strings.ToUpper(s), "WEBVTT") {
		return s + "\n"
	}
	converted := reSRTTimestamp.ReplaceAllString(s, "$1.$2 --> $3.$4")
	return "WEBVTT\n\n" + converted + "\n"
}

func subtitleUploadDir() string {
	base := strings.TrimSpace(os.Getenv("UPLOAD_DIR"))
	if base == "" {
		base = "/app/uploads"
	}
	return filepath.Join(base, "subtitles")
}

func (h *Handler) UploadSubmissionSubtitle(w http.ResponseWriter, r *http.Request) {
	id, ok := parseUintID(w, chi.URLParam(r, "id"))
	if !ok {
		return
	}
	var item Submission
	if err := h.db.First(&item, id).Error; err != nil {
		httpx.Error(w, 404, "not_found", "submission not found")
		return
	}

	var rawContent string
	ct := strings.ToLower(r.Header.Get("Content-Type"))
	if strings.Contains(ct, "multipart/form-data") {
		if err := r.ParseMultipartForm(8 << 20); err != nil {
			httpx.Error(w, 400, "invalid_form", "فایل زیرنویس نامعتبر است")
			return
		}
		f, _, err := r.FormFile("file")
		if err != nil {
			httpx.Error(w, 400, "missing_file", "فایل زیرنویس (srt یا vtt) ارسال نشده است")
			return
		}
		defer f.Close()
		b, err := io.ReadAll(io.LimitReader(f, 5<<20))
		if err != nil {
			httpx.Error(w, 400, "read_error", "خطا در خواندن فایل زیرنویس")
			return
		}
		rawContent = string(b)
	} else {
		var body struct {
			Content string `json:"content"`
		}
		if err := decodeJSON(r, &body); err != nil || strings.TrimSpace(body.Content) == "" {
			httpx.Error(w, 400, "invalid_input", "محتوای زیرنویس ارسال نشده است")
			return
		}
		rawContent = body.Content
	}

	vtt := convertSRTToVTT(rawContent)
	dir := subtitleUploadDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		httpx.Error(w, 500, "storage_error", "خطا در ایجاد پوشه زیرنویس")
		return
	}
	outPath := filepath.Join(dir, fmt.Sprintf("sub_%d.vtt", item.ID))
	if err := os.WriteFile(outPath, []byte(vtt), 0o644); err != nil {
		httpx.Error(w, 500, "storage_error", "خطا در ذخیره فایل زیرنویس")
		return
	}

	subURL := fmt.Sprintf("/api/v1/cloud/subtitle/%d", item.ID)
	if err := h.db.Model(&item).Update("subtitle_url", subURL).Error; err != nil {
		httpx.Error(w, 500, "internal_error", "خطا در ثبت زیرنویس")
		return
	}
	httpx.JSON(w, 200, map[string]any{
		"id":           item.ID,
		"subtitle_url": subURL,
		"message":      "زیرنویس فارسی با موفقیت ذخیره شد",
	})
}

func (h *Handler) ServeSubmissionSubtitle(w http.ResponseWriter, r *http.Request) {
	id, ok := parseUintID(w, chi.URLParam(r, "id"))
	if !ok {
		return
	}
	filePath := filepath.Join(subtitleUploadDir(), fmt.Sprintf("sub_%d.vtt", id))
	b, err := os.ReadFile(filePath)
	if err != nil {
		httpx.Error(w, 404, "subtitle_not_found", "زیرنویسی برای این محتوا ثبت نشده است")
		return
	}
	w.Header().Set("Content-Type", "text/vtt; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=3600")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(b)
}

// --- Continue Watching (Cloud Watch Progress Sync) ---

func (h *Handler) ListCloudWatchProgress(w http.ResponseWriter, r *http.Request) {
	userID, ok := middleware.UserIDFromContext(r.Context())
	if !ok || userID == 0 {
		httpx.Error(w, 401, "unauthorized", "valid bearer token required")
		return
	}

	var rows []CloudWatchProgress
	if err := h.db.Where("user_id = ? AND position_sec > 5", userID).
		Order("updated_at DESC").
		Limit(20).
		Find(&rows).Error; err != nil {
		httpx.Error(w, 500, "internal_error", "internal server error")
		return
	}
	if len(rows) == 0 {
		httpx.JSON(w, 200, map[string]any{"items": []any{}, "total": 0})
		return
	}

	subIDs := make([]uint, 0, len(rows))
	for _, r := range rows {
		subIDs = append(subIDs, r.SubmissionID)
	}
	var subs []Submission
	_ = h.db.Where("id IN ? AND status = ?", subIDs, "approved").Find(&subs).Error
	subMap := make(map[uint]Submission, len(subs))
	for _, s := range subs {
		s.PosterURL = resolvePosterFromNote(s.AdminNote)
		subMap[s.ID] = s
	}

	type progressItem struct {
		SubmissionID    uint      `json:"submission_id"`
		Title           string    `json:"title"`
		Kind            string    `json:"kind"`
		SeriesKey       string    `json:"series_key,omitempty"`
		SeasonNumber    int       `json:"season_number,omitempty"`
		EpisodeNumber   int       `json:"episode_number,omitempty"`
		PosterURL       string    `json:"poster_url,omitempty"`
		Quality         string    `json:"quality,omitempty"`
		PositionSec     int       `json:"position_sec"`
		DurationSec     int       `json:"duration_sec"`
		ProgressPercent int       `json:"progress_percent"`
		UpdatedAt       time.Time `json:"updated_at"`
	}

	out := make([]progressItem, 0, len(rows))
	for _, row := range rows {
		s, exists := subMap[row.SubmissionID]
		if !exists {
			continue
		}
		pct := 0
		if row.DurationSec > 0 {
			pct = (row.PositionSec * 100) / row.DurationSec
			if pct > 100 {
				pct = 100
			}
		}
		// Skip fully finished movies (>96%) from Continue Watching
		if pct >= 96 && s.Kind != "series" {
			continue
		}
		out = append(out, progressItem{
			SubmissionID:    s.ID,
			Title:           stripForeignLinks(s.Title),
			Kind:            s.Kind,
			SeriesKey:       s.SeriesKey,
			SeasonNumber:    s.SeasonNumber,
			EpisodeNumber:   s.EpisodeNumber,
			PosterURL:       s.PosterURL,
			Quality:         normalizeQuality(s.Quality),
			PositionSec:     row.PositionSec,
			DurationSec:     row.DurationSec,
			ProgressPercent: pct,
			UpdatedAt:       row.UpdatedAt,
		})
	}
	httpx.JSON(w, 200, map[string]any{"items": out, "total": len(out)})
}

func (h *Handler) UpsertCloudWatchProgress(w http.ResponseWriter, r *http.Request) {
	userID, ok := middleware.UserIDFromContext(r.Context())
	if !ok || userID == 0 {
		httpx.Error(w, 401, "unauthorized", "valid bearer token required")
		return
	}
	subID, ok := parseUintID(w, chi.URLParam(r, "id"))
	if !ok {
		return
	}
	var in struct {
		PositionSec int `json:"position_sec"`
		DurationSec int `json:"duration_sec"`
	}
	if err := decodeJSON(r, &in); err != nil {
		httpx.Error(w, 400, "invalid_json", "invalid request body")
		return
	}
	if in.PositionSec < 0 {
		in.PositionSec = 0
	}
	if in.DurationSec < 0 {
		in.DurationSec = 0
	}

	rec := CloudWatchProgress{
		UserID:       userID,
		SubmissionID: subID,
		PositionSec:  in.PositionSec,
		DurationSec:  in.DurationSec,
		UpdatedAt:    time.Now(),
	}
	if err := h.db.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "user_id"}, {Name: "submission_id"}},
		DoUpdates: clause.AssignmentColumns([]string{"position_sec", "duration_sec", "updated_at"}),
	}).Create(&rec).Error; err != nil {
		httpx.Error(w, 500, "internal_error", "failed to save progress")
		return
	}
	httpx.JSON(w, 200, map[string]any{
		"submission_id": subID,
		"position_sec":  in.PositionSec,
		"duration_sec":  in.DurationSec,
	})
}

func (h *Handler) DeleteCloudWatchProgress(w http.ResponseWriter, r *http.Request) {
	userID, ok := middleware.UserIDFromContext(r.Context())
	if !ok || userID == 0 {
		httpx.Error(w, 401, "unauthorized", "valid bearer token required")
		return
	}
	subID, ok := parseUintID(w, chi.URLParam(r, "id"))
	if !ok {
		return
	}
	_ = h.db.Where("user_id = ? AND submission_id = ?", userID, subID).Delete(&CloudWatchProgress{}).Error
	w.WriteHeader(http.StatusNoContent)
}

// --- Auto-Enrich Metadata & Posters (Caption + iTunes/TVMaze via Xray) ---

func (h *Handler) downloadPosterLocally(ctx context.Context, imgURL string) string {
	imgURL = strings.TrimSpace(imgURL)
	if !strings.HasPrefix(imgURL, "http://") && !strings.HasPrefix(imgURL, "https://") {
		return ""
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, imgURL, nil)
	if err != nil {
		return ""
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36")
	resp, err := h.apiClient.Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return ""
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil || len(data) < 2048 {
		return ""
	}
	base := strings.TrimSpace(os.Getenv("UPLOAD_DIR"))
	if base == "" {
		base = "/app/uploads"
	}
	coversDir := filepath.Join(base, "covers")
	if err := os.MkdirAll(coversDir, 0o755); err != nil {
		return ""
	}
	var rnd [10]byte
	_, _ = rand.Read(rnd[:])
	outName := "enrich_" + hex.EncodeToString(rnd[:]) + ".jpg"
	if err := os.WriteFile(filepath.Join(coversDir, outName), data, 0o644); err != nil {
		return ""
	}
	return "/api/v1/uploads/covers/" + outName
}

func (h *Handler) lookupExternalPoster(ctx context.Context, title, kind string) (posterURL string, year int, genre string, rating float64) {
	q := strings.TrimSpace(title)
	if q == "" {
		return "", 0, "", 0
	}
	if kind == "series" {
		apiURL := "https://api.tvmaze.com/singlesearch/shows?q=" + url.QueryEscape(q)
		if req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiURL, nil); err == nil {
			if resp, err := h.apiClient.Do(req); err == nil {
				defer resp.Body.Close()
				if resp.StatusCode == http.StatusOK {
					var tv struct {
						Premiered string   `json:"premiered"`
						Genres    []string `json:"genres"`
						Rating    struct {
							Average float64 `json:"average"`
						} `json:"rating"`
						Image struct {
							Original string `json:"original"`
							Medium   string `json:"medium"`
						} `json:"image"`
					}
					if json.NewDecoder(resp.Body).Decode(&tv) == nil {
						img := tv.Image.Original
						if img == "" {
							img = tv.Image.Medium
						}
						if len(tv.Premiered) >= 4 {
							year, _ = strconv.Atoi(tv.Premiered[:4])
						}
						rating = tv.Rating.Average
						if len(tv.Genres) > 0 {
							genre = strings.Join(tv.Genres, "، ")
						}
						if img != "" {
							return img, year, genre, rating
						}
					}
				}
			}
		}
	}

	// Fallback / Movie: iTunes Search API (free, fast, high-res 600x900 posters)
	itURL := "https://itunes.apple.com/search?media=movie&limit=1&term=" + url.QueryEscape(q)
	if req, err := http.NewRequestWithContext(ctx, http.MethodGet, itURL, nil); err == nil {
		if resp, err := h.apiClient.Do(req); err == nil {
			defer resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				var it struct {
					Results []struct {
						ArtworkURL100    string `json:"artworkUrl100"`
						ReleaseDate      string `json:"releaseDate"`
						PrimaryGenreName string `json:"primaryGenreName"`
					} `json:"results"`
				}
				if json.NewDecoder(resp.Body).Decode(&it) == nil && len(it.Results) > 0 {
					r0 := it.Results[0]
					img := strings.Replace(r0.ArtworkURL100, "100x100bb", "600x900bb", 1)
					if len(r0.ReleaseDate) >= 4 {
						year, _ = strconv.Atoi(r0.ReleaseDate[:4])
					}
					return img, year, r0.PrimaryGenreName, 0
				}
			}
		}
	}
	return "", 0, "", 0
}

func (h *Handler) EnrichArchiveMetadata(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 55*time.Second)
	defer cancel()

	var items []Submission
	if err := h.db.Where("status = ? AND kind IN ?", "approved", []string{"movie", "series"}).
		Order("id DESC").
		Find(&items).Error; err != nil {
		httpx.Error(w, 500, "internal_error", "failed to load submissions")
		return
	}

	metaUpdated := 0
	postersFetched := 0
	posterBudget := 40 // fetch up to 40 missing external posters per click so request completes fast

	for i := range items {
		it := &items[i]
		updates := map[string]any{}

		rCap, yCap, gCap := extractMetadataFromText(it.Title, it.Caption)
		if it.IMDBRating == 0 && rCap > 0 {
			updates["imdb_rating"] = rCap
		}
		if it.ReleaseYear == 0 && yCap > 0 {
			updates["release_year"] = yCap
		}
		if strings.TrimSpace(it.Genres) == "" && gCap != "" {
			updates["genres"] = gCap
		}

		hasPoster := resolvePosterFromNote(it.AdminNote) != ""
		if !hasPoster && posterBudget > 0 && ctx.Err() == nil {
			posterBudget--
			extImg, extYear, extGenre, extRating := h.lookupExternalPoster(ctx, it.Title, it.Kind)
			if extImg != "" {
				if localPath := h.downloadPosterLocally(ctx, extImg); localPath != "" {
					updates["admin_note"] = localPath
					postersFetched++
				}
			}
			if it.ReleaseYear == 0 && yCap == 0 && extYear > 0 {
				updates["release_year"] = extYear
			}
			if it.IMDBRating == 0 && rCap == 0 && extRating > 0 {
				updates["imdb_rating"] = extRating
			}
			if strings.TrimSpace(it.Genres) == "" && gCap == "" && extGenre != "" {
				updates["genres"] = truncateRunes(extGenre, 240)
			}
		}

		if len(updates) > 0 {
			if err := h.db.Model(&Submission{}).Where("id = ?", it.ID).Updates(updates).Error; err == nil {
				metaUpdated++
			}
		}
	}

	httpx.JSON(w, 200, map[string]any{
		"scanned":         len(items),
		"meta_updated":    metaUpdated,
		"posters_fetched": postersFetched,
		"message":         fmt.Sprintf("تکمیل خودکار انجام شد: اطلاعات %d محتوا به‌روز شد و %d پوستر جدید ذخیره گردید.", metaUpdated, postersFetched),
	})
}
