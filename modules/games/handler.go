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

type consoleClassicDef struct {
	Slug        string
	Title       string
	Genre       string
	Description string
	PlayURL     string
	ThumbURL    string
}

// Verified playable GTA (FivePlay Web) & Console/DOS/Arcade classics (Internet Archive) — all 200 OK, iframe-embeddable.
var curatedConsoleClassics = []consoleClassicDef{
	// FivePlay GTA Series
	{Slug: "fiveplay-gta5-v2", Title: "Grand Theft Auto V (GTA 5)", Genre: "console", Description: "اجرای مستقیم جی تی ای ۵ در مرورگر و اپلیکیشن با گرافیک WebGPU و ذخیره بازی", PlayURL: "https://v2.fiveplay.lol/", ThumbURL: "https://fiveplay.lol/beta/img/gta5.jpg"},
	{Slug: "fiveplay-gta5-mp", Title: "Grand Theft Auto V Online (Multiplayer)", Genre: "console", Description: "نسخه آنلاین و چندنفره جی تی ای ۵ مستقیم روی مرورگر", PlayURL: "https://v4.fiveplay.lol/", ThumbURL: "https://fiveplay.lol/beta/img/gta5.jpg"},
	{Slug: "fiveplay-gta5-classic", Title: "Grand Theft Auto V (Classic WebGL)", Genre: "console", Description: "نسخه سبک‌تر جی تی ای ۵ مناسب گوشی و سیستم‌های متوسط", PlayURL: "https://fiveplay.lol/v1.html", ThumbURL: "https://fiveplay.lol/beta/img/gta5.jpg"},
	{Slug: "fiveplay-gta4", Title: "Grand Theft Auto IV (GTA 4)", Genre: "console", Description: "جی تی ای ۴ (لیبرتی سیتی) با اجرای مستقیم آنلاین", PlayURL: "https://gta4.fiveplay.lol/", ThumbURL: "https://fiveplay.lol/beta/img/gta4.jpg"},
	{Slug: "fiveplay-gtasa", Title: "Grand Theft Auto: San Andreas", Genre: "console", Description: "جی تی ای سن آندریاس خاطره‌انگیز با اجرای مستقیم آنلاین", PlayURL: "https://gtasa.fiveplay.lol/", ThumbURL: "https://fiveplay.lol/beta/img/gtasa.jpg"},
	{Slug: "fiveplay-gtavc", Title: "Grand Theft Auto: Vice City", Genre: "console", Description: "جی تی ای وایس سیتی کلاسیک با اجرای مستقیم", PlayURL: "https://vc.fiveplay.lol/", ThumbURL: "https://fiveplay.lol/beta/img/gtavc.png"},
	{Slug: "fiveplay-gta3", Title: "Grand Theft Auto III (GTA 3)", Genre: "console", Description: "جی تی ای ۳ نسخه وب با اجرای مستقیم بدون نصب", PlayURL: "https://gta3.fiveplay.lol/", ThumbURL: "https://fiveplay.lol/beta/img/gta3.png"},

	// Internet Archive Console / DOS / Arcade Classics
	{Slug: "psx_gta", Title: "Grand Theft Auto (PS1)", Genre: "console", Description: "نسخه کلاسیک پلی‌استیشن ۱ بازی محبوب GTA با اجرای مستقیم روی مرورگر"},
	{Slug: "psx_gta2", Title: "Grand Theft Auto 2 (PS1)", Genre: "console", Description: "نسخه دوم بازی GTA برای کنسول پلی‌استیشن ۱"},
	{Slug: "grand-theft-auto-1997-dma-design", Title: "Grand Theft Auto (1997 Classic)", Genre: "console", Description: "نسخه کلاسیک ۱۹۹۷ بازی GTA (DMA Design)"},
	{Slug: "grand_theft-auto-advance", Title: "Grand Theft Auto Advance (GBA)", Genre: "console", Description: "نسخه کنسول دستی Game Boy Advance بازی GTA"},
	{Slug: "msdos_The_Need_for_Speed_-_Special_Edition_1996", Title: "The Need for Speed: Special Edition", Genre: "racing", Description: "مسابقه اتومبیل‌رانی کلاسیک نید فور اسپید نسخه ویژه"},
	{Slug: "arcade_tekken", Title: "Tekken (Arcade / PS1)", Genre: "fighting", Description: "بازی مبارزه‌ای محبوب تیکن نسخه آرکید و کنسول"},
	{Slug: "arcade_mk4", Title: "Mortal Kombat 4", Genre: "fighting", Description: "مورتال کمبت ۴ کلاسیک با اجرای مستقیم"},
	{Slug: "arcade_umk3", Title: "Ultimate Mortal Kombat 3", Genre: "fighting", Description: "نسخه آلتیمیت مورتال کمبت ۳ کنسول و آرکید"},
	{Slug: "msdos_Mortal_Kombat_1993", Title: "Mortal Kombat (Classic)", Genre: "fighting", Description: "نسخه اول و خاطره‌انگیز مورتال کمبت"},
	{Slug: "arcade_mslug", Title: "Metal Slug", Genre: "action", Description: "متال اسلاگ (سرباز کوچولو) نسخه آرکید نئو-جئو"},
	{Slug: "arcade_mslug3", Title: "Metal Slug 3", Genre: "action", Description: "متال اسلاگ ۳ یکی از بهترین بازی‌های اکشن کلاسیک"},
	{Slug: "msdos_DOOM_1993", Title: "DOOM (1993)", Genre: "shooting", Description: "بازی افسانه‌ای دوم با اجرای آنلاین"},
	{Slug: "msdos_Quake_1996", Title: "Quake (1996)", Genre: "shooting", Description: "تیراندازی اول شخص کلاسیک کویک"},
	{Slug: "DUKE3D_DOS", Title: "Duke Nukem 3D", Genre: "shooting", Description: "بازی اکشن کلاسیک دوک نوکم ۳ بعدی"},
	{Slug: "msdos_Wolfenstein_3D_1992", Title: "Wolfenstein 3D", Genre: "shooting", Description: "ولفنشتاین ۳ بعدی کلاسیک"},
	{Slug: "tomb_raider_1996", Title: "Tomb Raider (1996)", Genre: "adventure", Description: "مقبره‌نورد کلاسیک (لارا کرافت)"},
	{Slug: "msdos_Prince_of_Persia_1990", Title: "Prince of Persia (1990)", Genre: "platform", Description: "شاهزاده ایرانی کلاسیک ۱۹۹۰"},
	{Slug: "msdos_Super_Mario_World_DX_2002", Title: "Super Mario World DX", Genre: "platform", Description: "سوپر ماریو ورد کلاسیک کنسولی"},
	{Slug: "msdos_Disneys_Aladdin_1994", Title: "Disney's Aladdin", Genre: "platform", Description: "بازی خاطره‌انگیز علاءالدین کنسول سگا و داس"},
	{Slug: "msdos_The_Lion_King_1994", Title: "The Lion King", Genre: "platform", Description: "شیرشاه کلاسیک کنسولی"},
	{Slug: "msdos_Contra_1988", Title: "Contra", Genre: "action", Description: "بازی نوستالژیک کونترا"},
	{Slug: "msdos_Pac-Man_1983", Title: "Pac-Man", Genre: "arcade", Description: "پک‌من کلاسیک"},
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
		client: &http.Client{Transport: newXrayTransport(25 * time.Second), Timeout: 40 * time.Second},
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
		strings.HasSuffix(h, ".gamemonetize.co") ||
		h == "archive.org" ||
		strings.HasSuffix(h, ".archive.org") ||
		h == "fiveplay.lol" ||
		strings.HasSuffix(h, ".fiveplay.lol")
}

func proxiedThumbURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	return "/api/v1/games/thumb?url=" + url.QueryEscape(raw)
}

func (h *Handler) fetchGameMonetizePage(ctx context.Context, page int) ([]gmFeedItem, error) {
	u := fmt.Sprintf("https://gamemonetize.com/feed.php?format=0&num=200&page=%d", page)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/124.0.0.0 Safari/537.36")

	resp, err := h.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("upstream status %d", resp.StatusCode)
	}

	var feed []gmFeedItem
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&feed); err != nil {
		return nil, err
	}
	return feed, nil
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

	const totalPages = 6
	pages := make([][]gmFeedItem, totalPages)
	var wg sync.WaitGroup
	for p := 1; p <= totalPages; p++ {
		wg.Add(1)
		go func(pageNum int) {
			defer wg.Done()
			pCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
			defer cancel()
			if items, err := h.fetchGameMonetizePage(pCtx, pageNum); err == nil {
				pages[pageNum-1] = items
			}
		}(p)
	}
	wg.Wait()

	list := make([]Game, 0, len(curatedConsoleClassics)+totalPages*200)
	byID := make(map[string]Game, len(curatedConsoleClassics)+totalPages*200)
	seenSlugs := make(map[string]bool, totalPages*200)
	genreSet := map[string]bool{
		"console":  true,
		"featured": true,
	}

	// 1. Add verified GTA (FivePlay) & Console/Retro Classics first so they are prominently accessible.
	for _, c := range curatedConsoleClassics {
		slug := c.Slug
		playURL := c.PlayURL
		if playURL == "" {
			playURL = "https://archive.org/embed/" + slug
		}
		thumbURL := c.ThumbURL
		if thumbURL == "" {
			thumbURL = "https://archive.org/services/img/" + slug
		}
		g := Game{
			ID:           "console/" + slug,
			Kind:         "console",
			Slug:         slug,
			Title:        c.Title,
			Description:  c.Description,
			Genre:        c.Genre,
			ThumbnailURL: proxiedThumbURL(thumbURL),
			PlayURL:      playURL,
			DeepLink:     "gateplay://game/console/" + slug,
		}
		list = append(list, g)
		byID[g.ID] = g
		byID["apps/"+slug] = g
		byID["arcade/"+slug] = g
		genreSet[c.Genre] = true
	}

	// 2. Append 1,200+ embeddable HTML5 games from GameMonetize (pages 1..6, deduplicated).
	gmIdx := 0
	for _, feed := range pages {
		for _, item := range feed {
			slug := strings.TrimSpace(item.ID)
			playURL := strings.TrimSpace(item.URL)
			if slug == "" || playURL == "" || seenSlugs[slug] {
				continue
			}
			seenSlugs[slug] = true

			kind := "arcade"
			genre := strings.ToLower(strings.TrimSpace(item.Category))
			if genre == "" {
				genre = "arcade"
			}
			if gmIdx < 24 {
				kind = "apps"
			}
			gmIdx++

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
	h.expiresAt = time.Now().Add(2 * time.Hour)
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
				if g.Kind != "apps" && g.Kind != "console" {
					continue
				}
			} else if genre == "console" {
				if g.Kind != "console" {
					continue
				}
			} else if g.Genre != genre {
				continue
			}
		}
		if q != "" {
			haystack := strings.ToLower(g.Title + " " + g.Genre + " " + g.Description + " " + g.Kind)
			if q == "gta" || q == "جی تی ای" {
				if !strings.Contains(haystack, "grand theft auto") && !strings.Contains(haystack, "gta") {
					continue
				}
			} else if !strings.Contains(haystack, q) {
				continue
			}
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
	if (kind != "apps" && kind != "arcade" && kind != "console") || slug == "" {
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

// ProxyThumb proxies game thumbnails from GameMonetize and Internet Archive through Xray for fast loading.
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
