package library

import (
	"context"
	"encoding/json"
	"html"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"movie-platform/internal/httpx"
)

var (
	reStripScript   = regexp.MustCompile(`(?is)<script[^>]*>.*?</script>`)
	reStripStyle    = regexp.MustCompile(`(?is)<style[^>]*>.*?</style>`)
	reStripNav      = regexp.MustCompile(`(?is)<nav[^>]*>.*?</nav>`)
	reStripHeader   = regexp.MustCompile(`(?is)<header[^>]*>.*?</header>`)
	reStripFooter   = regexp.MustCompile(`(?is)<footer[^>]*>.*?</footer>`)
	reStripAside    = regexp.MustCompile(`(?is)<aside[^>]*>.*?</aside>`)
	reStripSVG      = regexp.MustCompile(`(?is)<svg[^>]*>.*?</svg>`)
	reLyricsBlock   = regexp.MustCompile(`(?is)<div[^>]*(?:data-lyrics-container="true"|class="[^"]*(?:lyrics|lyric|matn|song-text|track-lyrics)[^"]*"|id="[^"]*(?:lyrics|lyric|matn)[^"]*")[^>]*>(.*?)</div>`)
	reArticleBlock  = regexp.MustCompile(`(?is)<(?:article|div[^>]*class="[^"]*(?:entry-content|post-content|content-text)[^"]*")[^>]*>(.*?)</(?:article|div)>`)
	reLineBreakTags = regexp.MustCompile(`(?i)<\s*(?:br|/p|/div|/li|/h[1-6])\s*/?>`)
	reAnyTag        = regexp.MustCompile(`<[^>]+>`)
)

func newLyricsHTTPClient(useProxy bool) *http.Client {
	tr := &http.Transport{
		DialContext:           (&net.Dialer{Timeout: 12 * time.Second}).DialContext,
		TLSHandshakeTimeout:   12 * time.Second,
		ResponseHeaderTimeout: 18 * time.Second,
	}
	if useProxy {
		if rawProxy := strings.TrimSpace(os.Getenv("LIVETV_PROXY_URL")); rawProxy != "" {
			if proxyURL, err := url.Parse(rawProxy); err == nil {
				tr.Proxy = http.ProxyURL(proxyURL)
			}
		}
	}
	return &http.Client{Transport: tr, Timeout: 22 * time.Second}
}

func extractLyricsFromHTML(rawHTML string) string {
	cleaned := rawHTML
	for _, re := range []*regexp.Regexp{reStripScript, reStripStyle, reStripNav, reStripHeader, reStripFooter, reStripAside, reStripSVG} {
		cleaned = re.ReplaceAllString(cleaned, "\n")
	}

	var candidates []string
	for _, m := range reLyricsBlock.FindAllStringSubmatch(cleaned, -1) {
		if len(m) > 1 {
			candidates = append(candidates, m[1])
		}
	}
	if len(candidates) == 0 {
		for _, m := range reArticleBlock.FindAllStringSubmatch(cleaned, 3) {
			if len(m) > 1 {
				candidates = append(candidates, m[1])
			}
		}
	}

	rawBlock := strings.Join(candidates, "\n")
	if strings.TrimSpace(rawBlock) == "" {
		return ""
	}

	text := reLineBreakTags.ReplaceAllString(rawBlock, "\n")
	text = reAnyTag.ReplaceAllString(text, " ")
	text = html.UnescapeString(text)

	lines := strings.Split(text, "\n")
	out := make([]string, 0, len(lines))
	for _, l := range lines {
		l = strings.TrimSpace(strings.Join(strings.Fields(l), " "))
		if len([]rune(l)) < 2 {
			continue
		}
		lower := strings.ToLower(l)
		if strings.Contains(lower, "cookie") || strings.Contains(lower, "privacy policy") || strings.Contains(lower, "copyright") {
			continue
		}
		out = append(out, l)
		if len(out) >= 140 {
			break
		}
	}
	result := strings.Join(out, "\n")
	if len([]rune(result)) < 20 {
		return ""
	}
	return result
}

func fetchLyricsFromURL(ctx context.Context, rawURL string) string {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return ""
	}

	tryFetch := func(useProxy bool) (string, bool) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
		if err != nil {
			return "", false
		}
		req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/124.0.0.0 Safari/537.36")
		resp, err := newLyricsHTTPClient(useProxy).Do(req)
		if err != nil {
			return "", false
		}
		defer resp.Body.Close()
		if resp.StatusCode >= 400 {
			return "", false
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
		if err != nil {
			return "", false
		}
		return extractLyricsFromHTML(string(body)), true
	}

	if lyr, ok := tryFetch(true); ok && lyr != "" {
		return lyr
	}
	if lyr, ok := tryFetch(false); ok && lyr != "" {
		return lyr
	}
	return ""
}

var reLRCTimestamp = regexp.MustCompile(`\[\d{1,2}:\d{2}(?:\.\d{1,3})?\]`)

func hasLRCTimestamps(text string) bool {
	return len(reLRCTimestamp.FindAllString(text, 3)) >= 2
}

func cleanMusicQuery(s string) string {
	s = strings.TrimSpace(s)
	// Strip common suffixes like (Official Audio), [320], - MP3
	reNoise := regexp.MustCompile(`(?i)\s*[\(\[](?:official|lyric|audio|video|hd|hq|320|128|mp3|remix|live)[^\)\]]*[\)\]]`)
	s = reNoise.ReplaceAllString(s, " ")
	return strings.TrimSpace(strings.Join(strings.Fields(s), " "))
}

// fetchSyncedLRCFromLRCLib queries lrclib.net for timestamped [mm:ss.xx] LRC lyrics by title & artist.
func fetchSyncedLRCFromLRCLib(ctx context.Context, title, artist string) (lyrics string, synced bool) {
	title = cleanMusicQuery(title)
	artist = cleanMusicQuery(artist)
	if title == "" {
		return "", false
	}

	endpoints := make([]string, 0, 2)
	q1 := url.Values{}
	q1.Set("track_name", title)
	if artist != "" {
		q1.Set("artist_name", artist)
	}
	endpoints = append(endpoints, "https://lrclib.net/api/search?"+q1.Encode())

	// Fuzzy fallback query if exact track_name/artist_name misses
	q2 := url.Values{}
	if artist != "" {
		q2.Set("q", title+" "+artist)
	} else {
		q2.Set("q", title)
	}
	endpoints = append(endpoints, "https://lrclib.net/api/search?"+q2.Encode())

	trySearch := func(endpoint string, useProxy bool) (string, bool, bool) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return "", false, false
		}
		req.Header.Set("User-Agent", "GatePlay/1.0 (https://gateplay.ir)")
		resp, err := newLyricsHTTPClient(useProxy).Do(req)
		if err != nil {
			return "", false, false
		}
		defer resp.Body.Close()
		if resp.StatusCode >= 400 {
			return "", false, false
		}
		var rows []struct {
			SyncedLyrics string `json:"syncedLyrics"`
			PlainLyrics  string `json:"plainLyrics"`
		}
		if err := json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(&rows); err != nil {
			return "", false, false
		}
		for _, r := range rows {
			if strings.TrimSpace(r.SyncedLyrics) != "" {
				return strings.TrimSpace(r.SyncedLyrics), true, true
			}
		}
		for _, r := range rows {
			if strings.TrimSpace(r.PlainLyrics) != "" {
				return strings.TrimSpace(r.PlainLyrics), false, true
			}
		}
		return "", false, true
	}

	var plainFallback string
	for _, ep := range endpoints {
		if lyr, isSynced, ok := trySearch(ep, true); ok && lyr != "" {
			if isSynced {
				return lyr, true
			}
			if plainFallback == "" {
				plainFallback = lyr
			}
		} else if lyr, isSynced, ok := trySearch(ep, false); ok && lyr != "" {
			if isSynced {
				return lyr, true
			}
			if plainFallback == "" {
				plainFallback = lyr
			}
		}
	}
	if plainFallback != "" {
		return plainFallback, false
	}
	return "", false
}

func (h *Handler) FetchLyrics(w http.ResponseWriter, r *http.Request) {
	var in struct {
		URL    string `json:"url"`
		Title  string `json:"title"`
		Artist string `json:"artist"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		httpx.Error(w, http.StatusBadRequest, "invalid_json", "invalid request body")
		return
	}

	// 1. Prefer millisecond-synced LRC from LRCLIB when title is supplied and no explicit URL overrides it (or as primary sync).
	if strings.TrimSpace(in.Title) != "" && strings.TrimSpace(in.URL) == "" {
		if lyr, synced := fetchSyncedLRCFromLRCLib(r.Context(), in.Title, in.Artist); lyr != "" {
			httpx.JSON(w, http.StatusOK, map[string]any{
				"found":  true,
				"synced": synced,
				"lyrics": lyr,
			})
			return
		}
	}

	// 2. If explicit reference URL is provided, extract from it (and if empty, fall back to LRCLIB).
	if strings.TrimSpace(in.URL) != "" {
		if lyr := fetchLyricsFromURL(r.Context(), in.URL); lyr != "" {
			httpx.JSON(w, http.StatusOK, map[string]any{
				"found":  true,
				"synced": strings.Contains(lyr, "[0"),
				"lyrics": lyr,
			})
			return
		}
	}

	if strings.TrimSpace(in.Title) != "" {
		if lyr, synced := fetchSyncedLRCFromLRCLib(r.Context(), in.Title, in.Artist); lyr != "" {
			httpx.JSON(w, http.StatusOK, map[string]any{
				"found":  true,
				"synced": synced,
				"lyrics": lyr,
			})
			return
		}
	}

	httpx.JSON(w, http.StatusOK, map[string]any{
		"found":  false,
		"synced": false,
		"lyrics": "",
	})
}
