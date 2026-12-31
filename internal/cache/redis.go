package cache

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
)

// Client wraps go-redis with fail-open semantics and HTTP response caching middleware.
type Client struct {
	rdb    *redis.Client
	logger *slog.Logger
}

// NewFromEnv initializes a Redis cache client from REDIS_ADDR / REDIS_PASSWORD.
// If REDIS_ADDR is empty, returns a no-op Client so local dev/tests continue smoothly.
func NewFromEnv(logger *slog.Logger) *Client {
	addr := strings.TrimSpace(os.Getenv("REDIS_ADDR"))
	if addr == "" {
		return &Client{logger: logger}
	}
	password := os.Getenv("REDIS_PASSWORD")
	rdb := redis.NewClient(&redis.Options{
		Addr:         addr,
		Password:     password,
		DB:           0,
		DialTimeout:  1500 * time.Millisecond,
		ReadTimeout:  1500 * time.Millisecond,
		WriteTimeout: 1500 * time.Millisecond,
		PoolSize:     32,
	})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := rdb.Ping(ctx).Err(); err != nil {
		if logger != nil {
			logger.Warn("redis unavailable at startup, running fail-open", "addr", addr, "error", err)
		}
	} else if logger != nil {
		logger.Info("redis cache connected", "addr", addr)
	}
	return &Client{rdb: rdb, logger: logger}
}

func (c *Client) Enabled() bool {
	return c != nil && c.rdb != nil
}

func (c *Client) Close() error {
	if !c.Enabled() {
		return nil
	}
	return c.rdb.Close()
}

func (c *Client) Ping(ctx context.Context) error {
	if !c.Enabled() {
		return nil
	}
	return c.rdb.Ping(ctx).Err()
}

func (c *Client) InvalidatePrefix(ctx context.Context, prefix string) {
	if !c.Enabled() || prefix == "" {
		return
	}
	var cursor uint64
	pattern := prefix + "*"
	for {
		keys, next, err := c.rdb.Scan(ctx, cursor, pattern, 200).Result()
		if err != nil {
			return
		}
		if len(keys) > 0 {
			_ = c.rdb.Del(ctx, keys...).Err()
		}
		cursor = next
		if cursor == 0 {
			break
		}
	}
}

type cacheRule struct {
	namespace string
	ttl       time.Duration
}

// matchReadRule returns the cache namespace and TTL for cacheable GET endpoints.
func matchReadRule(path string) (cacheRule, bool) {
	// Never cache binary streams, proxies, websockets, auth, admin, or watch-party
	if strings.Contains(path, "/stream") ||
		strings.Contains(path, "/proxy") ||
		strings.Contains(path, "/file") ||
		strings.Contains(path, "/poster") ||
		strings.Contains(path, "/ws") ||
		strings.HasPrefix(path, "/api/v1/auth") ||
		strings.HasPrefix(path, "/api/v1/admin") ||
		strings.HasPrefix(path, "/api/v1/watch-party") {
		return cacheRule{}, false
	}

	switch {
	case strings.HasPrefix(path, "/api/v1/games"):
		return cacheRule{namespace: "gate:cache:games:", ttl: 15 * time.Minute}, true
	case path == "/api/v1/live-tv/channels":
		return cacheRule{namespace: "gate:cache:livetv:", ttl: 10 * time.Minute}, true
	case strings.HasPrefix(path, "/api/v1/books"):
		return cacheRule{namespace: "gate:cache:books:", ttl: 5 * time.Minute}, true
	case strings.HasPrefix(path, "/api/v1/music"):
		return cacheRule{namespace: "gate:cache:music:", ttl: 5 * time.Minute}, true
	case strings.HasPrefix(path, "/api/v1/telegram/catalog"), strings.HasPrefix(path, "/api/v1/cloud/catalog"):
		return cacheRule{namespace: "gate:cache:tg_catalog:", ttl: 2 * time.Minute}, true
	case path == "/api/v1/feed":
		return cacheRule{namespace: "gate:cache:feed:", ttl: 60 * time.Second}, true
	case strings.HasPrefix(path, "/api/v1/movies"),
		strings.HasPrefix(path, "/api/v1/series"),
		strings.HasPrefix(path, "/api/v1/genres"),
		strings.HasPrefix(path, "/api/v1/home"),
		strings.HasPrefix(path, "/api/v1/search"):
		return cacheRule{namespace: "gate:cache:catalog:", ttl: 2 * time.Minute}, true
	default:
		return cacheRule{}, false
	}
}

func invalidationPrefixesForMutation(path string) []string {
	switch {
	case strings.Contains(path, "/books"):
		return []string{"gate:cache:books:"}
	case strings.Contains(path, "/music"):
		return []string{"gate:cache:music:"}
	case strings.Contains(path, "/telegram"), strings.Contains(path, "/cloud"):
		return []string{"gate:cache:tg_catalog:", "gate:cache:feed:"}
	case strings.Contains(path, "/feed"):
		return []string{"gate:cache:feed:"}
	case strings.Contains(path, "/games"):
		return []string{"gate:cache:games:"}
	case strings.Contains(path, "/admin"):
		return []string{"gate:cache:catalog:", "gate:cache:tg_catalog:", "gate:cache:books:", "gate:cache:music:", "gate:cache:feed:"}
	default:
		return nil
	}
}

type captureWriter struct {
	http.ResponseWriter
	status int
	body   bytes.Buffer
}

func (w *captureWriter) WriteHeader(code int) {
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}

func (w *captureWriter) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	// Cap buffered payload at 4MB so huge responses never bloat memory
	if w.body.Len()+len(p) <= 4<<20 {
		w.body.Write(p)
	}
	return w.ResponseWriter.Write(p)
}

func cacheKey(namespace, rawURI string) string {
	sum := sha1.Sum([]byte(rawURI))
	return namespace + hex.EncodeToString(sum[:])
}

// Middleware caches eligible GET JSON responses in Redis and invalidates on mutations.
func (c *Client) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !c.Enabled() {
			next.ServeHTTP(w, r)
			return
		}

		// Handle mutations -> execute, then invalidate affected prefixes
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			next.ServeHTTP(w, r)
			if prefixes := invalidationPrefixesForMutation(r.URL.Path); len(prefixes) > 0 {
				go func(ps []string) {
					ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
					defer cancel()
					for _, p := range ps {
						c.InvalidatePrefix(ctx, p)
					}
				}(prefixes)
			}
			return
		}

		rule, ok := matchReadRule(r.URL.Path)
		if !ok {
			next.ServeHTTP(w, r)
			return
		}

		// Allow explicit cache bypass via ?nocache=1
		if r.URL.Query().Get("nocache") == "1" {
			next.ServeHTTP(w, r)
			return
		}

		key := cacheKey(rule.namespace, r.URL.RequestURI())
		ctx, cancel := context.WithTimeout(r.Context(), 1200*time.Millisecond)
		cached, err := c.rdb.Get(ctx, key).Bytes()
		cancel()
		if err == nil && len(cached) > 0 {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.Header().Set("X-Cache", "HIT")
			w.Header().Set("X-Cache-Store", "redis")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(cached)
			return
		}

		cw := &captureWriter{ResponseWriter: w}
		cw.Header().Set("X-Cache", "MISS")
		cw.Header().Set("X-Cache-Store", "redis")
		next.ServeHTTP(cw, r)

		if cw.status == http.StatusOK && cw.body.Len() > 0 && cw.body.Len() <= 4<<20 {
			ct := cw.Header().Get("Content-Type")
			if strings.Contains(ct, "application/json") {
				payload := append([]byte(nil), cw.body.Bytes()...)
				go func(k string, data []byte, ttl time.Duration) {
					sctx, scancel := context.WithTimeout(context.Background(), 2*time.Second)
					defer scancel()
					_ = c.rdb.Set(sctx, k, data, ttl).Err()
				}(key, payload, rule.ttl)
			}
		}
	})
}
