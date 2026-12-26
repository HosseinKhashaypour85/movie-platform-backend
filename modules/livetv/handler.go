package livetv

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"movie-platform/internal/httpx"
)

var allowedPlaylistSources = map[string]string{
	"fas":      "https://iptv-org.github.io/iptv/languages/fas.m3u",
	"ir":       "https://iptv-org.github.io/iptv/countries/ir.m3u",
	"country":  "https://iptv-org.github.io/iptv/index.country.m3u",
	"category": "https://iptv-org.github.io/iptv/index.category.m3u",
	"gem":      "https://raw.githubusercontent.com/DarkNamaTv/FaTv/main/data/channels.json",
}

var uriAttrRegex = regexp.MustCompile(`URI="([^"]+)"`)

type cachedPlaylist struct {
	body      []byte
	expiresAt time.Time
}

type Handler struct {
	playlistClient *http.Client
	streamClient   *http.Client
	proxyEnabled   bool

	cacheMu sync.RWMutex
	cache   map[string]cachedPlaylist
}

func NewHandlerFromEnv() (*Handler, error) {
	rawProxy := strings.TrimSpace(os.Getenv("LIVETV_PROXY_URL"))

	playlistTransport := &http.Transport{
		DialContext:           (&net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		TLSHandshakeTimeout:   15 * time.Second,
		ResponseHeaderTimeout: 25 * time.Second,
		MaxIdleConns:          50,
		IdleConnTimeout:       60 * time.Second,
	}
	streamTransport := &http.Transport{
		DialContext:           (&net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		TLSHandshakeTimeout:   15 * time.Second,
		ResponseHeaderTimeout: 20 * time.Second,
		MaxIdleConns:          100,
		IdleConnTimeout:       60 * time.Second,
	}

	proxyEnabled := false
	if rawProxy != "" {
		proxyURL, err := url.Parse(rawProxy)
		if err != nil {
			return nil, err
		}
		playlistTransport.Proxy = http.ProxyURL(proxyURL)
		streamTransport.Proxy = http.ProxyURL(proxyURL)
		proxyEnabled = true
	}

	return &Handler{
		playlistClient: &http.Client{
			Transport: playlistTransport,
			Timeout:   40 * time.Second,
		},
		streamClient: &http.Client{
			Transport: streamTransport,
			// No total Timeout so continuous live streams do not drop mid-playback.
		},
		proxyEnabled: proxyEnabled,
		cache:        make(map[string]cachedPlaylist),
	}, nil
}

func (h *Handler) ProxyEnabled() bool {
	return h.proxyEnabled
}

func RegisterPublicRoutes(r chi.Router, h *Handler) {
	r.Get("/live-tv/playlist", h.GetPlaylist)
	r.Get("/live-tv/stream", h.ProxyStream)
}

func (h *Handler) GetPlaylist(w http.ResponseWriter, r *http.Request) {
	source := strings.TrimSpace(strings.ToLower(r.URL.Query().Get("source")))
	if source == "" {
		source = "fas"
	}
	targetURL, ok := allowedPlaylistSources[source]
	if !ok {
		httpx.Error(w, http.StatusBadRequest, "invalid_source", "source must be fas, ir, country, or category")
		return
	}

	if r.URL.Query().Get("refresh") != "1" {
		h.cacheMu.RLock()
		entry, found := h.cache[source]
		h.cacheMu.RUnlock()
		if found && time.Now().Before(entry.expiresAt) {
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl; charset=utf-8")
			w.Header().Set("Cache-Control", "public, max-age=300")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(entry.body)
			return
		}
	}

	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, targetURL, nil)
	if err != nil {
		httpx.Error(w, http.StatusInternalServerError, "internal_error", "failed to prepare playlist request")
		return
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Linux; Android 14) AppleWebKit/537.36 Chrome/126.0 Mobile Safari/537.36")

	resp, err := h.playlistClient.Do(req)
	if err != nil {
		httpx.Error(w, http.StatusBadGateway, "upstream_error", "failed to fetch IPTV playlist via proxy")
		return
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		httpx.Error(w, http.StatusBadGateway, "upstream_error", "IPTV playlist source returned an error")
		return
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, 25<<20))
	if err != nil {
		httpx.Error(w, http.StatusBadGateway, "upstream_error", "failed to read IPTV playlist")
		return
	}

	if source == "gem" {
		body = h.buildLiveGemM3U(r.Context(), body)
	}

	h.cacheMu.Lock()
	h.cache[source] = cachedPlaylist{
		body:      body,
		expiresAt: time.Now().Add(5 * time.Minute),
	}
	h.cacheMu.Unlock()

	w.Header().Set("Content-Type", "application/vnd.apple.mpegurl; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=300")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}

func (h *Handler) buildLiveGemM3U(ctx context.Context, raw []byte) []byte {
	var parsed struct {
		Channels []struct {
			ID         int    `json:"channel_id"`
			CategoryID int    `json:"category_id"`
			NameFa     string `json:"channel_name"`
			NameEn     string `json:"channel_name_en"`
			Image      string `json:"channel_image"`
			URL        string `json:"channel_url"`
		} `json:"channels"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return []byte("#EXTM3U\n")
	}

	type candidate struct {
		id    int
		title string
		image string
		group string
		url   string
		alive bool
	}

	var list []candidate
	for _, ch := range parsed.Channels {
		u := strings.TrimSpace(ch.URL)
		if u == "" || (!strings.HasPrefix(u, "http://") && !strings.HasPrefix(u, "https://")) {
			continue
		}
		hay := strings.ToLower(ch.NameEn + " " + ch.NameFa)
		isGem := ch.CategoryID == 6164 ||
			strings.Contains(hay, "gem") ||
			strings.Contains(hay, "جم") ||
			strings.Contains(hay, "rubix") ||
			strings.Contains(hay, "river")
		if !isGem {
			continue
		}

		group := "Series"
		switch {
		case strings.Contains(hay, "sport"):
			group = "Sports"
		case strings.Contains(hay, "kid") || strings.Contains(hay, "junior"):
			group = "Kids"
		case strings.Contains(hay, "mifa") || strings.Contains(hay, "music"):
			group = "Music"
		case strings.Contains(hay, "nature") || strings.Contains(hay, "documentary"):
			group = "Documentary"
		case strings.Contains(hay, "film") || strings.Contains(hay, "movie") || strings.Contains(hay, "bollywood") || strings.Contains(hay, "onyx") || strings.Contains(hay, "classic"):
			group = "Movies"
		case strings.Contains(hay, "food") || strings.Contains(hay, "life") || strings.Contains(hay, "fit") || strings.Contains(hay, "entertainment") || strings.Contains(hay, "comedy"):
			group = "Entertainment"
		}

		title := strings.TrimSpace(ch.NameFa)
		if en := strings.TrimSpace(ch.NameEn); en != "" {
			if title != "" && !strings.EqualFold(title, en) {
				title = fmt.Sprintf("%s (%s)", title, en)
			} else {
				title = en
			}
		}
		if title == "" {
			title = "GEM TV"
		}

		list = append(list, candidate{
			id:    ch.ID,
			title: title,
			image: strings.TrimSpace(ch.Image),
			group: group,
			url:   u,
		})
	}

	// Probe all candidate GEM streams concurrently (bounded to 8 at a time) so only live playable streams are returned.
	sem := make(chan struct{}, 8)
	var wg sync.WaitGroup
	for i := range list {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()

			probeCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			req, err := http.NewRequestWithContext(probeCtx, http.MethodGet, list[idx].url, nil)
			if err != nil {
				return
			}
			req.Header.Set("User-Agent", "Mozilla/5.0 (Linux; Android 14) AppleWebKit/537.36 Chrome/126.0 Mobile Safari/537.36")
			resp, err := h.playlistClient.Do(req)
			if err != nil {
				return
			}
			defer resp.Body.Close()
			if resp.StatusCode >= 200 && resp.StatusCode < 300 {
				head, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
				if bytes.Contains(head, []byte("#EXTM3U")) {
					list[idx].alive = true
				}
			}
		}(i)
	}
	wg.Wait()

	var buf bytes.Buffer
	buf.WriteString("#EXTM3U\n")
	for _, c := range list {
		if !c.alive {
			continue
		}
		fmt.Fprintf(&buf, "#EXTINF:-1 tvg-id=\"gem-%d\" tvg-logo=\"%s\" group-title=\"%s\",%s\n%s\n",
			c.id, c.image, c.group, c.title, c.url)
	}
	return buf.Bytes()
}

func (h *Handler) ProxyStream(w http.ResponseWriter, r *http.Request) {
	rawURL := strings.TrimSpace(r.URL.Query().Get("url"))
	targetURL, err := validateExternalStreamURL(rawURL)
	if err != nil {
		httpx.Error(w, http.StatusBadRequest, "invalid_url", err.Error())
		return
	}

	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, targetURL.String(), nil)
	if err != nil {
		httpx.Error(w, http.StatusInternalServerError, "internal_error", "failed to create stream request")
		return
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Linux; Android 14) AppleWebKit/537.36 Chrome/126.0 Mobile Safari/537.36")
	if rng := r.Header.Get("Range"); rng != "" {
		req.Header.Set("Range", rng)
	}

	resp, err := h.streamClient.Do(req)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return
		}
		httpx.Error(w, http.StatusBadGateway, "stream_unavailable", "failed to connect to live stream")
		return
	}
	defer resp.Body.Close()

	ct := resp.Header.Get("Content-Type")
	isPlaylist := isHLSPlaylist(resp.Request.URL.Path, ct)

	if isPlaylist && resp.StatusCode >= 200 && resp.StatusCode < 300 {
		rawPlaylist, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		if err != nil {
			httpx.Error(w, http.StatusBadGateway, "stream_unavailable", "failed to read HLS manifest")
			return
		}
		rewritten := rewriteHLSPlaylist(rawPlaylist, resp.Request.URL)
		w.Header().Set("Content-Type", "application/vnd.apple.mpegurl; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(rewritten)
		return
	}

	if ct != "" {
		w.Header().Set("Content-Type", ct)
	}
	if cl := resp.Header.Get("Content-Length"); cl != "" {
		w.Header().Set("Content-Length", cl)
	}
	if cr := resp.Header.Get("Content-Range"); cr != "" {
		w.Header().Set("Content-Range", cr)
	}
	if ar := resp.Header.Get("Accept-Ranges"); ar != "" {
		w.Header().Set("Accept-Ranges", ar)
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}

func isHLSPlaylist(path, contentType string) bool {
	p := strings.ToLower(path)
	ct := strings.ToLower(contentType)
	return strings.HasSuffix(p, ".m3u8") ||
		strings.HasSuffix(p, ".m3u") ||
		strings.Contains(ct, "mpegurl")
}

func rewriteHLSPlaylist(data []byte, baseURL *url.URL) []byte {
	var out bytes.Buffer
	scanner := bufio.NewScanner(bytes.NewReader(data))
	// Allow long HLS lines
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)

	for scanner.Scan() {
		line := scanner.Text()
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			out.WriteString("\n")
			continue
		}

		if strings.HasPrefix(trimmed, "#") {
			// Rewrite URI="..." inside tags like #EXT-X-KEY or #EXT-X-MEDIA
			if strings.Contains(trimmed, `URI="`) {
				line = uriAttrRegex.ReplaceAllStringFunc(line, func(match string) string {
					sub := uriAttrRegex.FindStringSubmatch(match)
					if len(sub) != 2 {
						return match
					}
					resolved := resolveAndWrap(baseURL, sub[1])
					if resolved == "" {
						return match
					}
					return `URI="` + resolved + `"`
				})
			}
			out.WriteString(line)
			out.WriteString("\n")
			continue
		}

		wrapped := resolveAndWrap(baseURL, trimmed)
		if wrapped != "" {
			out.WriteString(wrapped)
		} else {
			out.WriteString(line)
		}
		out.WriteString("\n")
	}
	return out.Bytes()
}

func resolveAndWrap(baseURL *url.URL, ref string) string {
	parsedRef, err := url.Parse(strings.TrimSpace(ref))
	if err != nil {
		return ""
	}
	resolved := baseURL.ResolveReference(parsedRef)
	if resolved.Scheme != "http" && resolved.Scheme != "https" {
		return ""
	}
	return "/api/v1/live-tv/stream?url=" + url.QueryEscape(resolved.String())
}

func validateExternalStreamURL(raw string) (*url.URL, error) {
	if raw == "" {
		return nil, errors.New("url query parameter is required")
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return nil, errors.New("url must be a valid http or https URL")
	}
	host := strings.ToLower(u.Hostname())
	if host == "localhost" || host == "mysql" || host == "xray" || strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".internal") {
		return nil, errors.New("target host is not allowed")
	}
	if ip := net.ParseIP(host); ip != nil {
		if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified() {
			return nil, errors.New("private IP targets are not allowed")
		}
	}
	return u, nil
}
