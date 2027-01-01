package ytdl

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"movie-platform/internal/httpx"
)

var (
	reYTID      = regexp.MustCompile(`^[A-Za-z0-9_-]{11}$`)
	reSafeFname = regexp.MustCompile(`[^\p{L}\p{N}\s._-]+`)
)

type YouTubeSearchItem struct {
	ID            string `json:"id"`
	Title         string `json:"title"`
	Channel       string `json:"channel"`
	Duration      string `json:"duration"`
	Views         string `json:"views"`
	PublishedText string `json:"published_text"`
	Thumbnail     string `json:"thumbnail"`
}

type FormatOption struct {
	FormatID    string `json:"format_id"`
	Quality     string `json:"quality"`
	Ext         string `json:"ext"`
	Filesize    int64  `json:"filesize"`
	IsAudio     bool   `json:"is_audio"`
	HasAudio    bool   `json:"has_audio"`
	StreamURL   string `json:"stream_url,omitempty"`
	DownloadURL string `json:"download_url"`
	rawURL      string
}

type ResolvedMedia struct {
	ID          string         `json:"id,omitempty"`
	Title       string         `json:"title"`
	Uploader    string         `json:"uploader"`
	Platform    string         `json:"platform"`
	Duration    int            `json:"duration"`
	ViewCount   int64          `json:"view_count,omitempty"`
	Description string         `json:"description,omitempty"`
	Thumbnail   string         `json:"thumbnail"`
	Formats     []FormatOption `json:"formats"`
}

type searchCacheEntry struct {
	items     []YouTubeSearchItem
	expiresAt time.Time
}

type resolveCacheEntry struct {
	media     ResolvedMedia
	expiresAt time.Time
}

type Handler struct {
	proxyURL     string
	apiClient    *http.Client
	streamClient *http.Client

	mu           sync.RWMutex
	searchCache  map[string]searchCacheEntry
	resolveCache map[string]resolveCacheEntry
}

func NewHandlerFromEnv() *Handler {
	rawProxy := strings.TrimSpace(os.Getenv("LIVETV_PROXY_URL"))
	mkClient := func(timeout time.Duration) *http.Client {
		tr := &http.Transport{
			DialContext:           (&net.Dialer{Timeout: 20 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
			TLSHandshakeTimeout:   25 * time.Second,
			ResponseHeaderTimeout: 35 * time.Second,
			ForceAttemptHTTP2:     false,
		}
		if timeout == 0 {
			tr.ResponseHeaderTimeout = 0
		}
		if rawProxy != "" {
			if pURL, err := url.Parse(rawProxy); err == nil {
				tr.Proxy = http.ProxyURL(pURL)
			}
		}
		return &http.Client{Transport: tr, Timeout: timeout}
	}

	return &Handler{
		proxyURL:     rawProxy,
		apiClient:    mkClient(45 * time.Second),
		streamClient: mkClient(0),
		searchCache:  make(map[string]searchCacheEntry),
		resolveCache: make(map[string]resolveCacheEntry),
	}
}

func (h *Handler) doGetWithRetry(ctx context.Context, targetURL string, attempts int) (*http.Response, error) {
	if attempts <= 0 {
		attempts = 3
	}
	var lastErr error
	for i := 0; i < attempts; i++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/126.0.0.0 Safari/537.36")
		req.Header.Set("Accept-Language", "fa,en;q=0.9")
		resp, err := h.apiClient.Do(req)
		if err == nil {
			return resp, nil
		}
		lastErr = err
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(300 * time.Millisecond):
		}
	}
	return nil, lastErr
}

func validateExternalURL(raw string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return nil, errors.New("آدرس لینک نامعتبر است")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, errors.New("فقط لینک‌های http و https پشتیبانی می‌شوند")
	}
	host := strings.ToLower(u.Hostname())
	if host == "" || host == "localhost" || !strings.Contains(host, ".") {
		return nil, errors.New("آدرس نامعتبر است")
	}
	if ip := net.ParseIP(host); ip != nil {
		if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsUnspecified() {
			return nil, errors.New("دسترسی به آدرس داخلی مجاز نیست")
		}
	}
	return u, nil
}

func sanitizeFilename(name, ext string) string {
	s := strings.TrimSpace(reSafeFname.ReplaceAllString(name, " "))
	s = strings.Join(strings.Fields(s), "_")
	r := []rune(s)
	if len(r) > 64 {
		s = string(r[:64])
	}
	if s == "" {
		s = "gate_media"
	}
	ext = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(ext)), ".")
	if ext == "" || len(ext) > 8 {
		ext = "mp4"
	}
	return s + "." + ext
}

// --- YouTube Search (via Xray, zero API key) ---

func (h *Handler) YouTubeSearch(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if q == "" {
		q = "موزیک ویدیو جدید فارسی"
	}

	cacheKey := strings.ToLower(q)
	h.mu.RLock()
	if ce, ok := h.searchCache[cacheKey]; ok && time.Now().Before(ce.expiresAt) {
		h.mu.RUnlock()
		httpx.JSON(w, 200, map[string]any{"query": q, "items": ce.items, "total": len(ce.items)})
		return
	}
	h.mu.RUnlock()

	searchURL := "https://www.youtube.com/results?search_query=" + url.QueryEscape(q) + "&hl=fa&gl=US"
	var items []YouTubeSearchItem
	if resp, err := h.doGetWithRetry(r.Context(), searchURL, 3); err == nil {
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		resp.Body.Close()
		if readErr == nil {
			items = parseYTInitialDataSearch(string(body))
		}
	}
	if len(items) == 0 {
		// Fallback to yt-dlp flat-playlist search over Xray
		items = h.ytdlpFlatSearch(r.Context(), q)
	}
	if len(items) == 0 {
		httpx.Error(w, 502, "youtube_unreachable", "خطا در اتصال به یوتیوب از طریق هسته Xray؛ لطفاً چند لحظه بعد دوباره تلاش کنید")
		return
	}

	h.mu.Lock()
	h.searchCache[cacheKey] = searchCacheEntry{
		items:     items,
		expiresAt: time.Now().Add(5 * time.Minute),
	}
	h.mu.Unlock()

	httpx.JSON(w, 200, map[string]any{
		"query": q,
		"items": items,
		"total": len(items),
	})
}

func (h *Handler) ytdlpFlatSearch(ctx context.Context, q string) []YouTubeSearchItem {
	runCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	args := []string{
		"--flat-playlist",
		"--dump-single-json",
		"--no-warnings",
		"--socket-timeout", "12",
		"--retries", "3",
	}
	if h.proxyURL != "" {
		args = append(args, "--proxy", h.proxyURL)
	}
	args = append(args, "ytsearch18:"+q)
	outBytes, err := exec.CommandContext(runCtx, "yt-dlp", args...).Output()
	if err != nil {
		return nil
	}
	var parsed struct {
		Entries []struct {
			ID             string  `json:"id"`
			Title          string  `json:"title"`
			Channel        string  `json:"channel"`
			Uploader       string  `json:"uploader"`
			DurationString string  `json:"duration_string"`
			ViewCount      int64   `json:"view_count"`
		} `json:"entries"`
	}
	if err := json.Unmarshal(outBytes, &parsed); err != nil {
		return nil
	}
	out := make([]YouTubeSearchItem, 0, len(parsed.Entries))
	for _, e := range parsed.Entries {
		if !reYTID.MatchString(e.ID) || strings.TrimSpace(e.Title) == "" {
			continue
		}
		ch := strings.TrimSpace(e.Channel)
		if ch == "" {
			ch = strings.TrimSpace(e.Uploader)
		}
		views := ""
		if e.ViewCount > 0 {
			views = fmt.Sprintf("%d بازدید", e.ViewCount)
		}
		out = append(out, YouTubeSearchItem{
			ID:        e.ID,
			Title:     strings.TrimSpace(e.Title),
			Channel:   ch,
			Duration:  e.DurationString,
			Views:     views,
			Thumbnail: "/api/v1/video/thumb?id=" + e.ID,
		})
	}
	return out
}

func extractJSONObjectAfter(html, marker string) string {
	idx := strings.Index(html, marker)
	if idx < 0 {
		return ""
	}
	rest := html[idx+len(marker):]
	start := strings.IndexByte(rest, '{')
	if start < 0 {
		return ""
	}
	depth := 0
	inStr := false
	escaped := false
	for i := start; i < len(rest); i++ {
		ch := rest[i]
		if inStr {
			if escaped {
				escaped = false
			} else if ch == '\\' {
				escaped = true
			} else if ch == '"' {
				inStr = false
			}
			continue
		}
		switch ch {
		case '"':
			inStr = true
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return rest[start : i+1]
			}
		}
	}
	return ""
}

func ytText(v any) string {
	m, ok := v.(map[string]any)
	if !ok {
		return ""
	}
	if s, ok := m["simpleText"].(string); ok && s != "" {
		return s
	}
	if runs, ok := m["runs"].([]any); ok {
		var sb strings.Builder
		for _, r := range runs {
			if rm, ok := r.(map[string]any); ok {
				if t, ok := rm["text"].(string); ok {
					sb.WriteString(t)
				}
			}
		}
		return sb.String()
	}
	return ""
}

func parseYTInitialDataSearch(html string) []YouTubeSearchItem {
	rawJSON := extractJSONObjectAfter(html, "var ytInitialData =")
	if rawJSON == "" {
		rawJSON = extractJSONObjectAfter(html, `window["ytInitialData"] =`)
	}
	if rawJSON == "" {
		return []YouTubeSearchItem{}
	}

	var root any
	if err := json.Unmarshal([]byte(rawJSON), &root); err != nil {
		return []YouTubeSearchItem{}
	}

	seen := make(map[string]bool)
	out := make([]YouTubeSearchItem, 0, 24)

	var walk func(node any)
	walk = func(node any) {
		if len(out) >= 24 {
			return
		}
		switch v := node.(type) {
		case map[string]any:
			if vr, ok := v["videoRenderer"].(map[string]any); ok {
				vid, _ := vr["videoId"].(string)
				if reYTID.MatchString(vid) && !seen[vid] {
					seen[vid] = true
					title := strings.TrimSpace(ytText(vr["title"]))
					if title != "" {
						out = append(out, YouTubeSearchItem{
							ID:            vid,
							Title:         title,
							Channel:       strings.TrimSpace(ytText(vr["ownerText"])),
							Duration:      strings.TrimSpace(ytText(vr["lengthText"])),
							Views:         strings.TrimSpace(ytText(vr["shortViewCountText"])),
							PublishedText: strings.TrimSpace(ytText(vr["publishedTimeText"])),
							Thumbnail:     "/api/v1/video/thumb?id=" + vid,
						})
					}
				}
				return
			}
			for _, child := range v {
				walk(child)
			}
		case []any:
			for _, item := range v {
				walk(item)
			}
		}
	}
	walk(root)
	return out
}

// --- YouTube Thumbnail Proxy (via Xray) ---

func (h *Handler) YouTubeThumb(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.URL.Query().Get("id"))
	if !reYTID.MatchString(id) {
		httpx.Error(w, 400, "invalid_id", "invalid youtube video id")
		return
	}
	thumbURL := fmt.Sprintf("https://i.ytimg.com/vi/%s/hqdefault.jpg", id)
	h.proxyImageURL(w, r, thumbURL)
}

func (h *Handler) DownloaderThumb(w http.ResponseWriter, r *http.Request) {
	rawURL := strings.TrimSpace(r.URL.Query().Get("url"))
	if _, err := validateExternalURL(rawURL); err != nil {
		httpx.Error(w, 400, "invalid_url", err.Error())
		return
	}
	h.proxyImageURL(w, r, rawURL)
}

func (h *Handler) proxyImageURL(w http.ResponseWriter, r *http.Request, targetURL string) {
	resp, err := h.doGetWithRetry(r.Context(), targetURL, 2)
	if err != nil {
		httpx.Error(w, 502, "thumb_error", "failed to fetch thumbnail")
		return
	}
	defer resp.Body.Close()

	ct := resp.Header.Get("Content-Type")
	if ct == "" {
		ct = "image/jpeg"
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Cache-Control", "public, max-age=86400")
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, io.LimitReader(resp.Body, 5<<20))
}

// --- yt-dlp Resolution (via Xray) ---

type ytdlpJSON struct {
	ID          string  `json:"id"`
	Title       string  `json:"title"`
	Uploader    string  `json:"uploader"`
	Channel     string  `json:"channel"`
	Extractor   string  `json:"extractor_key"`
	Duration    float64 `json:"duration"`
	ViewCount   int64   `json:"view_count"`
	Description string  `json:"description"`
	Thumbnail   string  `json:"thumbnail"`
	URL         string  `json:"url"`
	Ext         string  `json:"ext"`
	Formats     []struct {
		FormatID       string  `json:"format_id"`
		URL            string  `json:"url"`
		Ext            string  `json:"ext"`
		Height         int     `json:"height"`
		FormatNote     string  `json:"format_note"`
		VCodec         string  `json:"vcodec"`
		ACodec         string  `json:"acodec"`
		Filesize       int64   `json:"filesize"`
		FilesizeApprox int64   `json:"filesize_approx"`
		ABR            float64 `json:"abr"`
		Protocol       string  `json:"protocol"`
	} `json:"formats"`
}

func (h *Handler) resolveWithYTDLP(ctx context.Context, targetURL string, isYouTube bool) (ResolvedMedia, error) {
	cacheKey := targetURL
	h.mu.RLock()
	if ce, ok := h.resolveCache[cacheKey]; ok && time.Now().Before(ce.expiresAt) {
		h.mu.RUnlock()
		return ce.media, nil
	}
	h.mu.RUnlock()

	runCtx, cancel := context.WithTimeout(ctx, 75*time.Second)
	defer cancel()

	args := []string{
		"--no-playlist",
		"--no-warnings",
		"--skip-download",
		"--dump-single-json",
		"--no-check-certificates",
		"--socket-timeout", "15",
		"--retries", "3",
	}
	if isYouTube {
		args = append(args, "--extractor-args", "youtube:player_client=android_vr,web")
	}
	if h.proxyURL != "" {
		args = append(args, "--proxy", h.proxyURL)
	}
	args = append(args, targetURL)

	cmd := exec.CommandContext(runCtx, "yt-dlp", args...)
	outBytes, err := cmd.Output()
	if err != nil {
		return ResolvedMedia{}, fmt.Errorf("yt-dlp failed: %w", err)
	}

	var parsed ytdlpJSON
	if err := json.Unmarshal(outBytes, &parsed); err != nil {
		return ResolvedMedia{}, err
	}

	uploader := strings.TrimSpace(parsed.Channel)
	if uploader == "" {
		uploader = strings.TrimSpace(parsed.Uploader)
	}

	thumb := ""
	if isYouTube && reYTID.MatchString(parsed.ID) {
		thumb = "/api/v1/video/thumb?id=" + parsed.ID
	} else if strings.HasPrefix(parsed.Thumbnail, "http") {
		thumb = "/api/v1/downloader/thumb?url=" + url.QueryEscape(parsed.Thumbnail)
	}

	// Collect playable progressive video formats (video + audio) and best audio-only formats
	progByHeight := make(map[int]FormatOption)
	var bestAudio *FormatOption
	var fallbackVideo *FormatOption

	for _, f := range parsed.Formats {
		if f.URL == "" || strings.Contains(f.Protocol, "m3u8") || strings.Contains(f.Protocol, "dash") {
			continue
		}
		if f.Ext == "mhtml" || f.FormatNote == "storyboard" {
			continue
		}
		hasVideo := f.VCodec != "" && f.VCodec != "none"
		hasAudio := f.ACodec != "" && f.ACodec != "none"
		size := f.Filesize
		if size <= 0 {
			size = f.FilesizeApprox
		}

		if hasVideo && hasAudio {
			hKey := f.Height
			if hKey <= 0 {
				hKey = 480
			}
			qLabel := fmt.Sprintf("%dp", hKey)
			opt := FormatOption{
				FormatID: f.FormatID,
				Quality:  qLabel,
				Ext:      f.Ext,
				Filesize: size,
				IsAudio:  false,
				HasAudio: true,
				rawURL:   f.URL,
			}
			existing, ok := progByHeight[hKey]
			if !ok || (existing.Ext != "mp4" && f.Ext == "mp4") {
				progByHeight[hKey] = opt
			}
		} else if !hasVideo && hasAudio {
			abr := int(f.ABR)
			qLabel := "صوتی (MP3/M4A)"
			if abr > 0 {
				qLabel = fmt.Sprintf("صوتی %dkbps", abr)
			}
			opt := FormatOption{
				FormatID: f.FormatID,
				Quality:  qLabel,
				Ext:      f.Ext,
				Filesize: size,
				IsAudio:  true,
				HasAudio: true,
				rawURL:   f.URL,
			}
			if bestAudio == nil || (bestAudio.Ext != "m4a" && f.Ext == "m4a") || (f.Ext == bestAudio.Ext && size > bestAudio.Filesize) {
				cp := opt
				bestAudio = &cp
			}
		} else if hasVideo && !hasAudio && f.Ext == "mp4" && f.Height >= 720 && f.Height <= 1080 {
			if fallbackVideo == nil || f.Height > 720 {
				cp := FormatOption{
					FormatID: f.FormatID,
					Quality:  fmt.Sprintf("%dp (بدون صدا)", f.Height),
					Ext:      f.Ext,
					Filesize: size,
					IsAudio:  false,
					HasAudio: false,
					rawURL:   f.URL,
				}
				fallbackVideo = &cp
			}
		}
	}

	heights := make([]int, 0, len(progByHeight))
	for hVal := range progByHeight {
		heights = append(heights, hVal)
	}
	sort.Sort(sort.Reverse(sort.IntSlice(heights)))

	formats := make([]FormatOption, 0, len(heights)+2)
	for _, hVal := range heights {
		formats = append(formats, progByHeight[hVal])
	}
	if len(formats) == 0 && parsed.URL != "" {
		formats = append(formats, FormatOption{
			FormatID: "best",
			Quality:  "کیفیت اصلی",
			Ext:      parsed.Ext,
			HasAudio: true,
			rawURL:   parsed.URL,
		})
	}
	if bestAudio != nil {
		formats = append(formats, *bestAudio)
	}
	if len(formats) == 0 && fallbackVideo != nil {
		formats = append(formats, *fallbackVideo)
	}

	for i := range formats {
		if isYouTube && reYTID.MatchString(parsed.ID) {
			formats[i].StreamURL = fmt.Sprintf("/api/v1/video/stream?id=%s&format=%s", url.QueryEscape(parsed.ID), url.QueryEscape(formats[i].FormatID))
			formats[i].DownloadURL = formats[i].StreamURL + "&download=1"
		} else {
			formats[i].DownloadURL = fmt.Sprintf("/api/v1/downloader/download?url=%s&format=%s", url.QueryEscape(targetURL), url.QueryEscape(formats[i].FormatID))
		}
	}

	desc := strings.TrimSpace(parsed.Description)
	if rDesc := []rune(desc); len(rDesc) > 600 {
		desc = string(rDesc[:600]) + "..."
	}

	res := ResolvedMedia{
		ID:          parsed.ID,
		Title:       strings.TrimSpace(parsed.Title),
		Uploader:    uploader,
		Platform:    strings.TrimSpace(parsed.Extractor),
		Duration:    int(parsed.Duration),
		ViewCount:   parsed.ViewCount,
		Description: desc,
		Thumbnail:   thumb,
		Formats:     formats,
	}
	if res.Title == "" {
		res.Title = "ویدیو"
	}

	h.mu.Lock()
	h.resolveCache[cacheKey] = resolveCacheEntry{
		media:     res,
		expiresAt: time.Now().Add(15 * time.Minute),
	}
	h.mu.Unlock()

	return res, nil
}

// --- YouTube Info & Stream ---

func (h *Handler) YouTubeInfo(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.URL.Query().Get("id"))
	if !reYTID.MatchString(id) {
		httpx.Error(w, 400, "invalid_id", "شناسه ویدیوی یوتیوب نامعتبر است")
		return
	}
	ytURL := "https://www.youtube.com/watch?v=" + id
	media, err := h.resolveWithYTDLP(r.Context(), ytURL, true)
	if err != nil {
		httpx.Error(w, 502, "resolve_failed", "خطا در دریافت اطلاعات ویدیو از یوتیوب")
		return
	}
	httpx.JSON(w, 200, media)
}

func (h *Handler) YouTubeStream(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.URL.Query().Get("id"))
	if !reYTID.MatchString(id) {
		httpx.Error(w, 400, "invalid_id", "invalid youtube video id")
		return
	}
	formatID := strings.TrimSpace(r.URL.Query().Get("format"))
	asDownload := r.URL.Query().Get("download") == "1"

	ytURL := "https://www.youtube.com/watch?v=" + id
	media, err := h.resolveWithYTDLP(r.Context(), ytURL, true)
	if err != nil || len(media.Formats) == 0 {
		httpx.Error(w, 502, "stream_unavailable", "لینک پخش یوتیوب در دسترس نیست")
		return
	}

	chosen := media.Formats[0]
	if formatID != "" {
		for _, f := range media.Formats {
			if f.FormatID == formatID {
				chosen = f
				break
			}
		}
	}
	if chosen.rawURL == "" {
		httpx.Error(w, 502, "stream_unavailable", "لینک مستقیم یافت نشد")
		return
	}

	h.proxyMediaStream(w, r, chosen.rawURL, sanitizeFilename(media.Title, chosen.Ext), asDownload)
}

// --- Universal Downloader ---

type resolveRequest struct {
	URL string `json:"url"`
}

func (h *Handler) DownloaderResolve(w http.ResponseWriter, r *http.Request) {
	var in resolveRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&in); err != nil {
		httpx.Error(w, 400, "invalid_json", "درخواست نامعتبر است")
		return
	}
	parsedURL, err := validateExternalURL(in.URL)
	if err != nil {
		httpx.Error(w, 400, "invalid_url", err.Error())
		return
	}

	isYT := strings.Contains(strings.ToLower(parsedURL.Hostname()), "youtube.com") ||
		strings.Contains(strings.ToLower(parsedURL.Hostname()), "youtu.be")

	media, err := h.resolveWithYTDLP(r.Context(), parsedURL.String(), isYT)
	if err == nil && len(media.Formats) > 0 {
		httpx.JSON(w, 200, media)
		return
	}

	// Fallback: direct downloadable file (MP4, MP3, PDF, ZIP, etc.)
	headReq, hErr := http.NewRequestWithContext(r.Context(), http.MethodHead, parsedURL.String(), nil)
	if hErr != nil {
		httpx.Error(w, 400, "resolve_failed", "لینک قابل دانلود نیست یا پشتیبانی نمی‌شود")
		return
	}
	headReq.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 Chrome/126.0.0.0 Safari/537.36")
	headResp, hErr := h.apiClient.Do(headReq)
	if hErr != nil {
		httpx.Error(w, 502, "resolve_failed", "خطا در بررسی لینک از طریق هسته Xray")
		return
	}
	headResp.Body.Close()

	baseName := path.Base(parsedURL.Path)
	if baseName == "" || baseName == "/" || baseName == "." {
		baseName = "downloaded_file"
	}
	ext := strings.TrimPrefix(strings.ToLower(path.Ext(baseName)), ".")
	if ext == "" {
		ext = "mp4"
	}
	size, _ := strconv.ParseInt(headResp.Header.Get("Content-Length"), 10, 64)

	direct := ResolvedMedia{
		Title:    baseName,
		Uploader: parsedURL.Hostname(),
		Platform: "Direct Link",
		Formats: []FormatOption{
			{
				FormatID:    "direct",
				Quality:     "لینک مستقیم اصلی",
				Ext:         ext,
				Filesize:    size,
				HasAudio:    true,
				DownloadURL: fmt.Sprintf("/api/v1/downloader/download?url=%s&format=direct", url.QueryEscape(parsedURL.String())),
				rawURL:      parsedURL.String(),
			},
		},
	}
	httpx.JSON(w, 200, direct)
}

func (h *Handler) DownloaderDownload(w http.ResponseWriter, r *http.Request) {
	rawURL := strings.TrimSpace(r.URL.Query().Get("url"))
	parsedURL, err := validateExternalURL(rawURL)
	if err != nil {
		httpx.Error(w, 400, "invalid_url", err.Error())
		return
	}
	formatID := strings.TrimSpace(r.URL.Query().Get("format"))

	if formatID == "direct" {
		baseName := path.Base(parsedURL.Path)
		ext := strings.TrimPrefix(strings.ToLower(path.Ext(baseName)), ".")
		h.proxyMediaStream(w, r, parsedURL.String(), sanitizeFilename(strings.TrimSuffix(baseName, "."+ext), ext), true)
		return
	}

	isYT := strings.Contains(strings.ToLower(parsedURL.Hostname()), "youtube.com") ||
		strings.Contains(strings.ToLower(parsedURL.Hostname()), "youtu.be")

	media, err := h.resolveWithYTDLP(r.Context(), parsedURL.String(), isYT)
	if err != nil || len(media.Formats) == 0 {
		httpx.Error(w, 502, "download_failed", "خطا در آماده‌سازی فایل برای دانلود")
		return
	}

	chosen := media.Formats[0]
	if formatID != "" {
		for _, f := range media.Formats {
			if f.FormatID == formatID {
				chosen = f
				break
			}
		}
	}
	if chosen.rawURL == "" {
		httpx.Error(w, 502, "download_failed", "لینک مستقیم فایل یافت نشد")
		return
	}

	h.proxyMediaStream(w, r, chosen.rawURL, sanitizeFilename(media.Title, chosen.Ext), true)
}

func (h *Handler) proxyMediaStream(w http.ResponseWriter, r *http.Request, upstreamURL, filename string, asAttachment bool) {
	// Disable server write deadline for long streaming/downloads
	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Time{})

	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, upstreamURL, nil)
	if err != nil {
		httpx.Error(w, 500, "stream_error", "invalid upstream url")
		return
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/126.0.0.0 Safari/537.36")
	if rng := r.Header.Get("Range"); rng != "" {
		req.Header.Set("Range", rng)
	}

	resp, err := h.streamClient.Do(req)
	if err != nil {
		httpx.Error(w, 502, "upstream_failed", "خطا در اتصال به سرور مبدا از طریق Xray")
		return
	}
	defer resp.Body.Close()

	for _, hdr := range []string{"Content-Type", "Content-Length", "Content-Range", "Accept-Ranges"} {
		if v := resp.Header.Get(hdr); v != "" {
			w.Header().Set(hdr, v)
		}
	}
	if w.Header().Get("Accept-Ranges") == "" {
		w.Header().Set("Accept-Ranges", "bytes")
	}
	if asAttachment {
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}
