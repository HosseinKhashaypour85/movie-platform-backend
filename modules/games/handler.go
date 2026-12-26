package games

import (
	"bytes"
	"context"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"movie-platform/internal/httpx"
)

type Game struct {
	ID           string `json:"id"`
	Kind         string `json:"kind"`
	Slug         string `json:"slug"`
	Title        string `json:"title"`
	Description  string `json:"description,omitempty"`
	Genre        string `json:"genre"`
	ThumbnailURL string `json:"thumbnail_url"`
	PlayURL      string `json:"play_url"`
	DeepLink     string `json:"deep_link"`
}

var (
	reAppCard    = regexp.MustCompile(`(?s)<a[^>]+href="/apps/([^"/]+)/"[^>]*class="apps-card"[^>]*style="background-image:\s*url\('([^']+)'\);"[^>]*>(.*?)</a>`)
	reAppTitle   = regexp.MustCompile(`(?s)<span class="apps-card-title">(.*?)</span>`)
	reAppDesc    = regexp.MustCompile(`(?s)<span class="apps-card-desc">(.*?)</span>`)
	reArcadeCard = regexp.MustCompile(`(?s)<a[^>]+class="game-card"[^>]+href="/arcade/([^"/]+)/"[^>]*data-bg="([^"]*)"[^>]*data-game-id="([^"]*)"[^>]*data-game-name="([^"]*)"[^>]*data-game-genre="([^"]*)"[^>]*>(.*?)</a>`)
	reArcadeName = regexp.MustCompile(`(?s)<span class="game-card-title">(.*?)</span>`)
	reIframeSrc  = regexp.MustCompile(`(?i)<iframe[^>]+src="([^"]+)"`)
	reTags       = regexp.MustCompile(`<[^>]+>`)
)

type Handler struct {
	client       *http.Client
	streamClient *http.Client

	mu        sync.RWMutex
	items     []Game
	byID      map[string]Game
	genres    []string
	expiresAt time.Time

	playMu    sync.RWMutex
	playCache map[string]string
}

func newXrayTransport(respTimeout time.Duration) *http.Transport {
	transport := &http.Transport{
		DialContext:           (&net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		TLSHandshakeTimeout:   15 * time.Second,
		ResponseHeaderTimeout: respTimeout,
		MaxIdleConns:          50,
		IdleConnTimeout:       60 * time.Second,
	}
	if rawProxy := strings.TrimSpace(os.Getenv("LIVETV_PROXY_URL")); rawProxy != "" {
		if proxyURL, err := url.Parse(rawProxy); err == nil {
			transport.Proxy = http.ProxyURL(proxyURL)
		}
	}
	return transport
}

func NewHandler() *Handler {
	return &Handler{
		client:       &http.Client{Transport: newXrayTransport(25 * time.Second), Timeout: 35 * time.Second},
		streamClient: &http.Client{Transport: newXrayTransport(30 * time.Second)},
		byID:         make(map[string]Game),
		playCache:    make(map[string]string),
	}
}

func RegisterPublicRoutes(r chi.Router, h *Handler) {
	r.Get("/games", h.ListGames)
	r.Get("/games/{kind}/{slug}", h.GetGame)
}

// RegisterProxyRoutes mounts Xray-backed thumbnail and game asset routes without the 15s JSON timeout.
func RegisterProxyRoutes(r chi.Router, h *Handler) {
	r.Get("/games/thumb", h.ProxyThumb)
	r.Get("/games/static/*", h.ProxyStatic)
	r.Get("/games/proxy/{host}/*", h.ProxyHost)
	r.Get("/games/proxy/{host}", h.ProxyHost)
}

func isAllowedQuenqHost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	if h == "" || strings.ContainsAny(h, "/\\@: ") {
		return false
	}
	return h == "quenq.com" || strings.HasSuffix(h, ".quenq.com")
}

func cleanText(raw string) string {
	s := reTags.ReplaceAllString(raw, " ")
	s = html.UnescapeString(s)
	return strings.TrimSpace(strings.Join(strings.Fields(s), " "))
}

func proxiedThumbURL(raw string) string {
	if raw == "" {
		return ""
	}
	return "/api/v1/games/thumb?url=" + url.QueryEscape(raw)
}

func proxiedGameURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	host := strings.ToLower(u.Host)
	if isAllowedQuenqHost(host) {
		p := strings.TrimPrefix(u.Path, "/")
		out := "/api/v1/games/proxy/" + host + "/" + p
		if u.RawQuery != "" {
			out += "?" + u.RawQuery
		}
		return out
	}
	return raw
}

func (h *Handler) fetchHTML(ctx context.Context, target string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/124.0.0.0 Safari/537.36")
	resp, err := h.client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return "", fmt.Errorf("upstream status %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return "", err
	}
	return string(body), nil
}

func (h *Handler) ensureCatalog(ctx context.Context, force bool) ([]Game, []string, error) {
	if !force {
		h.mu.RLock()
		if len(h.items) > 0 && time.Now().Before(h.expiresAt) {
			items := h.items
			genres := h.genres
			h.mu.RUnlock()
			return items, genres, nil
		}
		h.mu.RUnlock()
	}

	var list []Game
	byID := make(map[string]Game)
	genreSet := map[string]bool{"featured": true}

	if appsHTML, err := h.fetchHTML(ctx, "https://quenq.com/apps/"); err == nil {
		for _, m := range reAppCard.FindAllStringSubmatch(appsHTML, -1) {
			if len(m) < 4 {
				continue
			}
			slug := strings.TrimSpace(m[1])
			bg := strings.TrimSpace(m[2])
			inner := m[3]
			title := slug
			if tm := reAppTitle.FindStringSubmatch(inner); len(tm) > 1 {
				title = cleanText(tm[1])
			}
			desc := ""
			if dm := reAppDesc.FindStringSubmatch(inner); len(dm) > 1 {
				desc = cleanText(dm[1])
			}
			thumb := bg
			if strings.HasPrefix(thumb, "/") {
				thumb = "https://quenq.com" + thumb
			}
			g := Game{
				ID:           "apps/" + slug,
				Kind:         "apps",
				Slug:         slug,
				Title:        title,
				Description:  desc,
				Genre:        "featured",
				ThumbnailURL: proxiedThumbURL(thumb),
				PlayURL:      fmt.Sprintf("/api/v1/games/static/apps/%s/app.html", slug),
				DeepLink:     fmt.Sprintf("gateplay://game/apps/%s", slug),
			}
			list = append(list, g)
			byID[g.ID] = g
		}
	}

	if arcadeHTML, err := h.fetchHTML(ctx, "https://quenq.com/arcade/"); err == nil {
		for _, m := range reArcadeCard.FindAllStringSubmatch(arcadeHTML, -1) {
			if len(m) < 7 {
				continue
			}
			slug := strings.TrimSpace(m[1])
			bg := strings.TrimSpace(m[2])
			genre := strings.ToLower(strings.TrimSpace(m[5]))
			if genre == "" {
				genre = "arcade"
			}
			inner := m[6]
			title := strings.TrimSpace(m[4])
			if tm := reArcadeName.FindStringSubmatch(inner); len(tm) > 1 {
				t := cleanText(tm[1])
				if t != "" {
					title = t
				}
			}
			thumb := bg
			if thumb != "" && !strings.HasPrefix(thumb, "http") {
				thumb = "https://static.quenq.com/" + strings.TrimPrefix(thumb, "/")
			}
			g := Game{
				ID:           "arcade/" + slug,
				Kind:         "arcade",
				Slug:         slug,
				Title:        title,
				Description:  "بازی آنلاین آرکید",
				Genre:        genre,
				ThumbnailURL: proxiedThumbURL(thumb),
				PlayURL:      fmt.Sprintf("/api/v1/games/proxy/static.quenq.com/games/%s/", slug),
				DeepLink:     fmt.Sprintf("gateplay://game/arcade/%s", slug),
			}
			if _, exists := byID[g.ID]; !exists {
				list = append(list, g)
				byID[g.ID] = g
				genreSet[genre] = true
			}
		}
	}

	if len(list) == 0 {
		h.mu.RLock()
		if len(h.items) > 0 {
			items := h.items
			genres := h.genres
			h.mu.RUnlock()
			return items, genres, nil
		}
		h.mu.RUnlock()
		return nil, nil, fmt.Errorf("failed to load games catalog")
	}

	genres := make([]string, 0, len(genreSet))
	for g := range genreSet {
		genres = append(genres, g)
	}
	sort.Strings(genres)

	h.mu.Lock()
	h.items = list
	h.byID = byID
	h.genres = genres
	h.expiresAt = time.Now().Add(1 * time.Hour)
	h.mu.Unlock()

	return list, genres, nil
}

func (h *Handler) resolvePlayURL(ctx context.Context, g Game) string {
	h.playMu.RLock()
	if cached, ok := h.playCache[g.ID]; ok {
		h.playMu.RUnlock()
		return cached
	}
	h.playMu.RUnlock()

	pageURL := fmt.Sprintf("https://quenq.com/%s/%s/", g.Kind, g.Slug)
	if pageHTML, err := h.fetchHTML(ctx, pageURL); err == nil {
		if m := reIframeSrc.FindStringSubmatch(pageHTML); len(m) > 1 {
			src := strings.TrimSpace(html.UnescapeString(m[1]))
			if strings.HasPrefix(src, "https://") || strings.HasPrefix(src, "http://") {
				proxied := proxiedGameURL(src)
				h.playMu.Lock()
				h.playCache[g.ID] = proxied
				h.playMu.Unlock()
				return proxied
			}
		}
	}
	return g.PlayURL
}

func (h *Handler) ListGames(w http.ResponseWriter, r *http.Request) {
	force := r.URL.Query().Get("refresh") == "1"
	items, genres, err := h.ensureCatalog(r.Context(), force)
	if err != nil {
		httpx.Error(w, http.StatusBadGateway, "games_unavailable", "لیست بازی‌ها در دسترس نیست")
		return
	}

	q := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))
	kind := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("kind")))
	genre := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("genre")))
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 {
		limit = 48
	}
	if limit > 200 {
		limit = 200
	}
	offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
	if offset < 0 {
		offset = 0
	}

	filtered := make([]Game, 0, len(items))
	for _, g := range items {
		if kind != "" && kind != "all" && g.Kind != kind {
			continue
		}
		if genre != "" && genre != "all" && g.Genre != genre {
			continue
		}
		if q != "" && !strings.Contains(strings.ToLower(g.Title), q) && !strings.Contains(strings.ToLower(g.Slug), q) && !strings.Contains(strings.ToLower(g.Genre), q) {
			continue
		}
		filtered = append(filtered, g)
	}

	total := len(filtered)
	if offset > total {
		offset = total
	}
	end := offset + limit
	if end > total {
		end = total
	}

	httpx.JSON(w, http.StatusOK, map[string]any{
		"items":  filtered[offset:end],
		"total":  total,
		"limit":  limit,
		"offset": offset,
		"genres": genres,
	})
}

func (h *Handler) GetGame(w http.ResponseWriter, r *http.Request) {
	kind := strings.ToLower(strings.TrimSpace(chi.URLParam(r, "kind")))
	slug := strings.TrimSpace(chi.URLParam(r, "slug"))
	if (kind != "apps" && kind != "arcade") || slug == "" {
		httpx.Error(w, http.StatusBadRequest, "invalid_game", "invalid game identifier")
		return
	}
	_, _, _ = h.ensureCatalog(r.Context(), false)

	id := kind + "/" + slug
	h.mu.RLock()
	g, ok := h.byID[id]
	h.mu.RUnlock()

	if !ok {
		thumb := fmt.Sprintf("https://static.quenq.com/thumbnails/%s.jpg", slug)
		play := fmt.Sprintf("/api/v1/games/proxy/static.quenq.com/games/%s/", slug)
		if kind == "apps" {
			thumb = fmt.Sprintf("https://quenq.com/apps/%s/og.jpg", slug)
			play = fmt.Sprintf("/api/v1/games/proxy/static.quenq.com/apps/%s/app.html", slug)
		}
		g = Game{
			ID:           id,
			Kind:         kind,
			Slug:         slug,
			Title:        strings.ReplaceAll(slug, "-", " "),
			Genre:        kind,
			ThumbnailURL: proxiedThumbURL(thumb),
			PlayURL:      play,
			DeepLink:     fmt.Sprintf("gateplay://game/%s/%s", kind, slug),
		}
	}
	g.PlayURL = h.resolvePlayURL(r.Context(), g)
	httpx.JSON(w, http.StatusOK, g)
}

// ProxyThumb proxies game thumbnails from quenq.com through Xray so they load reliably in Iran.
func (h *Handler) ProxyThumb(w http.ResponseWriter, r *http.Request) {
	rawURL := strings.TrimSpace(r.URL.Query().Get("url"))
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || (!strings.EqualFold(u.Host, "quenq.com") && !strings.HasSuffix(strings.ToLower(u.Host), ".quenq.com")) {
		httpx.Error(w, http.StatusBadRequest, "invalid_url", "invalid thumbnail url")
		return
	}
	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, rawURL, nil)
	if err != nil {
		httpx.Error(w, http.StatusBadRequest, "invalid_url", "invalid request")
		return
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/124.0.0.0 Safari/537.36")
	resp, err := h.client.Do(req)
	if err != nil {
		httpx.Error(w, http.StatusBadGateway, "upstream_error", "failed fetching thumbnail")
		return
	}
	defer resp.Body.Close()

	if ct := resp.Header.Get("Content-Type"); ct != "" {
		w.Header().Set("Content-Type", ct)
	}
	w.Header().Set("Cache-Control", "public, max-age=86400")
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, io.LimitReader(resp.Body, 5<<20))
}

// ProxyStatic proxies static.quenq.com game assets through Xray core.
func (h *Handler) ProxyStatic(w http.ResponseWriter, r *http.Request) {
	h.proxyQuenqAsset(w, r, "static.quenq.com", chi.URLParam(r, "*"))
}

// ProxyHost proxies any *.quenq.com game subdomain (iii.quenq.com, vc.quenq.com, san.quenq.com, xp.quenq.com, static.quenq.com) via Xray.
func (h *Handler) ProxyHost(w http.ResponseWriter, r *http.Request) {
	host := strings.ToLower(strings.TrimSpace(chi.URLParam(r, "host")))
	if !isAllowedQuenqHost(host) {
		httpx.Error(w, http.StatusBadRequest, "invalid_host", "unsupported game host")
		return
	}
	h.proxyQuenqAsset(w, r, host, chi.URLParam(r, "*"))
}

func (h *Handler) proxyQuenqAsset(w http.ResponseWriter, r *http.Request, host, assetPath string) {
	if strings.Contains(assetPath, "..") {
		httpx.Error(w, http.StatusBadRequest, "invalid_path", "invalid game asset path")
		return
	}
	target := "https://" + host + "/" + strings.TrimPrefix(assetPath, "/")
	if r.URL.RawQuery != "" {
		target += "?" + r.URL.RawQuery
	}

	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, target, nil)
	if err != nil {
		httpx.Error(w, http.StatusBadRequest, "invalid_url", "invalid upstream url")
		return
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/124.0.0.0 Safari/537.36")
	req.Header.Set("Referer", "https://quenq.com/")
	if rng := r.Header.Get("Range"); rng != "" {
		req.Header.Set("Range", rng)
	}

	resp, err := h.streamClient.Do(req)
	if err != nil {
		httpx.Error(w, http.StatusBadGateway, "upstream_error", "failed loading game asset via xray")
		return
	}
	defer resp.Body.Close()

	ct := resp.Header.Get("Content-Type")
	if ct != "" {
		w.Header().Set("Content-Type", ct)
	}
	if cr := resp.Header.Get("Content-Range"); cr != "" {
		w.Header().Set("Content-Range", cr)
	}
	if ar := resp.Header.Get("Accept-Ranges"); ar != "" {
		w.Header().Set("Accept-Ranges", ar)
	}
	w.Header().Set("X-Frame-Options", "SAMEORIGIN")
	w.Header().Set("Content-Security-Policy", "frame-ancestors 'self'")
	w.Header().Set("Cache-Control", "public, max-age=3600")

	if strings.Contains(strings.ToLower(ct), "text/html") {
		body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		if err != nil {
			httpx.Error(w, http.StatusBadGateway, "upstream_error", "failed reading game page")
			return
		}
		prefix := "/api/v1/games/proxy/" + host + "/"
		body = bytes.ReplaceAll(body, []byte(`src="/`), []byte(`src="`+prefix))
		body = bytes.ReplaceAll(body, []byte(`href="/`), []byte(`href="`+prefix))
		body = bytes.ReplaceAll(body, []byte(`https://static.quenq.com/`), []byte(`/api/v1/games/proxy/static.quenq.com/`))
		body = bytes.ReplaceAll(body, []byte(`https://`+host+`/`), []byte(prefix))
		w.WriteHeader(resp.StatusCode)
		_, _ = w.Write(body)
		return
	}

	if cl := resp.Header.Get("Content-Length"); cl != "" {
		w.Header().Set("Content-Length", cl)
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}
