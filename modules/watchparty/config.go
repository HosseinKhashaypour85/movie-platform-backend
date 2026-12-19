package watchparty

import (
	"os"
	"strconv"
	"time"
)

type Config struct {
	MaxMembers           int
	RoomTTL              time.Duration
	InviteCodeLength     int
	StatePersistInterval time.Duration
	WSMessageLimit       int
	WSPingInterval       time.Duration
	WSPongTimeout        time.Duration
	RateLimitPerMin      int
}

func LoadConfig() Config {
	return Config{
		MaxMembers:           intEnv("WATCH_PARTY_MAX_MEMBERS", 10),
		RoomTTL:              durationEnv("WATCH_PARTY_ROOM_TTL", 4*time.Hour),
		InviteCodeLength:     intEnv("WATCH_PARTY_INVITE_CODE_LENGTH", 8),
		StatePersistInterval: durationEnv("WATCH_PARTY_STATE_PERSIST_INTERVAL", 10*time.Second),
		WSMessageLimit:       intEnv("WATCH_PARTY_WS_MESSAGE_LIMIT", 16384),
		WSPingInterval:       durationEnv("WATCH_PARTY_WS_PING_INTERVAL", 30*time.Second),
		WSPongTimeout:        durationEnv("WATCH_PARTY_WS_PONG_TIMEOUT", 10*time.Second),
		RateLimitPerMin:      intEnv("WATCH_PARTY_RATE_LIMIT_PER_MIN", 60),
	}
}

func intEnv(key string, defaultVal int) int {
	if v := os.Getenv(key); v != "" {
		if i, err := strconv.Atoi(v); err == nil {
			return i
		}
	}
	return defaultVal
}

func durationEnv(key string, defaultVal time.Duration) time.Duration {
	if v := os.Getenv(key); v != "" {
		if d, err := time.ParseDuration(v); err == nil {
			return d
		}
	}
	return defaultVal
}
