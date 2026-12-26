package games

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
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

type gmFeedItem struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	Description string `json:"description"`
	Category    string `json:"category"`
	URL         string `json:"url"`
	Thumb       string `json:"thumb"`
}

type Handler struct {
	client *http.Client

	mu        sync.RWMutex
	items     []Game
	byID      map[string]Game
	genres    []string
	expiresAt time.Time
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
		client: &http.Client{Transport: newXrayTransport(25 * time.Second), Timeout: 35 * time.Second},
		byID:   make(map[string]Game),
	}
}

func RegisterPublicRoutes(r chi.Router, h *Handler) {
	r.Get("/games", h.ListGames)
	r.Get("/games/{kind}/{slug}", h.GetGame)
}

func RegisterProxyRoutes(r chi.Router, h *Handler) {
	r.Get("/games/thumb", h.ProxyThumb)
}

func isAllowedThumbHost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	return h == "img.gamemonetize.com" ||
		strings.HasSuffix(h, ".gamemonetize.com") ||
		strings.HasSuffix(h, ".gamemonetize.co")
}

func proxiedThumbURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	return "/api/v1/games/thumb?url=" + url.QueryEscape(raw)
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

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://gamemonetize.com/feed.php?format=0&num=200&page=1", nil)
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/124.0.0.0 Safari/537.36")

	resp, err := h.client.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return nil, nil, fmt.Errorf("upstream status %d", resp.StatusCode)
	}

	var feed []gmFeedItem
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&feed); err != nil {
		return nil, nil, err
	}

	list := make([]Game, 0, len(feed))
	byID := make(map[string]Game, len(feed))
	genreSet := map[string]bool{"featured": true}

	for idx, item := range feed {
		slug := strings.TrimSpace(item.ID)
		playURL := strings.TrimSpace(item.URL)
		if slug == "" || playURL == "" {
			continue
		}
		kind := "arcade"
		genre := strings.ToLower(strings.TrimSpace(item.Category))
		if genre == "" {
			genre = "arcade"
		}
		if idx < 16 {
			kind = "apps"
		}
		g := Game{
			ID:           kind + "/" + slug,
			Kind:         kind,
			Slug:         slug,
			Title:        strings.TrimSpace(item.Title),
			Description:  strings.TrimSpace(item.Description),
			Genre:        genre,
			ThumbnailURL: proxiedThumbURL(item.Thumb),
			PlayURL:      playURL,
			DeepLink:     fmt.Sprintf("gateplay://game/%s/%s", kind, slug),
		}
		list = append(list, g)
		byID[g.ID] = g
		byID["apps/"+slug] = g
		byID["arcade/"+slug] = g
		genreSet[genre] = true
	}

	if len(list) == 0 {
		return nil, nil, fmt.Errorf("empty games feed")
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
		if genre != "" && genre != "all" {
			if genre == "featured" {
				if g.Kind != "apps" {
					continue
				}
			} else if g.Genre != genre {
				continue
			}
		}
		if q != "" && !strings.Contains(strings.ToLower(g.Title), q) && !strings.Contains(strings.ToLower(g.Genre), q) && !strings.Contains(strings.ToLower(g.Description), q) {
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

	h.mu.RLock()
	g, ok := h.byID[kind+"/"+slug]
	h.mu.RUnlock()
	if !ok {
		httpx.Error(w, http.StatusNotFound, "not_found", "بازی مورد نظر یافت نشد")
		return
	}
	httpx.JSON(w, http.StatusOK, g)
}

// ProxyThumb proxies game thumbnails from GameMonetize through Xray for fast loading.
func (h *Handler) ProxyThumb(w http.ResponseWriter, r *http.Request) {
	rawURL := strings.TrimSpace(r.URL.Query().Get("url"))
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || !isAllowedThumbHost(u.Host) {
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
