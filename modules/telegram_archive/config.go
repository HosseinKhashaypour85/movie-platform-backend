package telegramarchive

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

type Config struct {
	Token       string
	APIBaseURL  string
	AdminIDs    map[int64]bool
	PollTimeout time.Duration
}

func LoadConfig() (Config, error) {
	cfg := Config{
		Token:      strings.TrimSpace(os.Getenv("TELEGRAM_ARCHIVE_BOT_TOKEN")),
		APIBaseURL: strings.TrimRight(os.Getenv("TELEGRAM_ARCHIVE_API_BASE_URL"), "/"),
		AdminIDs:   make(map[int64]bool),
	}

	if cfg.APIBaseURL == "" {
		cfg.APIBaseURL = "https://api.telegram.org"
	}

	timeout := os.Getenv("TELEGRAM_ARCHIVE_POLL_TIMEOUT")
	if timeout == "" {
		cfg.PollTimeout = 25 * time.Second
	} else {
		parsed, err := time.ParseDuration(timeout)
		if err != nil {
			return cfg, fmt.Errorf("invalid polling timeout: %w", err)
		}
		cfg.PollTimeout = parsed
	}

	ids := strings.Split(os.Getenv("TELEGRAM_ARCHIVE_ADMIN_IDS"), ",")

	for _, rawID := range ids {
		rawID = strings.TrimSpace(rawID)
		if rawID == "" {
			continue
		}

		id, err := strconv.ParseInt(rawID, 10, 64)
		if err != nil {
			return cfg, fmt.Errorf("invalid telegram admin ID: %s", rawID)
		}

		cfg.AdminIDs[id] = true
	}

	if cfg.Token != "" && len(cfg.AdminIDs) == 0 {
		return cfg, fmt.Errorf("telegram admin IDs are required when bot is enabled")
	}

	return cfg, nil
}