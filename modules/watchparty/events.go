package watchparty

import (
	"encoding/json"
	"time"
)

const (
	EventTypeRoomState       = "room_state"
	EventTypePlaybackUpdated = "playback_updated"
	EventTypeMemberJoined    = "member_joined"
	EventTypeMemberLeft      = "member_left"
	EventTypeMemberKicked    = "member_kicked"
	EventTypeHostChanged     = "host_changed"
	EventTypeChatMessage     = "chat_message"
	EventTypeReaction        = "reaction"
	EventTypeRoomClosed      = "room_closed"
	EventTypeError           = "error"
	EventTypePong            = "pong"
	EventTypePing            = "ping"
	EventTypeSyncRequest     = "sync_request"
	EventTypePlay            = "play"
	EventTypePause           = "pause"
	EventTypeSeek            = "seek"
)

var allowedReactions = map[string]bool{
	"like":      true,
	"love":      true,
	"haha":      true,
	"wow":       true,
	"sad":       true,
	"angry":     true,
	"clap":      true,
	"fire":      true,
}

func IsValidReaction(reaction string) bool {
	return allowedReactions[reaction]
}

type EventEnvelope struct {
	Type      string          `json:"type"`
	RoomID    string          `json:"roomId,omitempty"`
	UserID    uint            `json:"userId,omitempty"`
	Timestamp int64           `json:"timestamp"`
	Payload   json.RawMessage `json:"payload,omitempty"`
}

func NewEvent(eventType string, roomID string, userID uint, payload any) ([]byte, error) {
	var raw json.RawMessage
	if payload != nil {
		data, err := json.Marshal(payload)
		if err != nil {
			return nil, err
		}
		raw = data
	}
	env := EventEnvelope{
		Type:      eventType,
		RoomID:    roomID,
		UserID:    userID,
		Timestamp: time.Now().UnixMilli(),
		Payload:   raw,
	}
	return json.Marshal(env)
}

func ParseEvent(data []byte) (*EventEnvelope, error) {
	var env EventEnvelope
	if err := json.Unmarshal(data, &env); err != nil {
		return nil, err
	}
	return &env, nil
}

type RoomStatePayload struct {
	IsPlaying      bool    `json:"is_playing"`
	PositionSeconds uint   `json:"position_seconds"`
	PlaybackRate   float64 `json:"playback_rate"`
	ServerTime     int64   `json:"server_time"`
}

type PlaybackUpdatedPayload struct {
	Action         string  `json:"action"`
	PositionSeconds uint   `json:"position_seconds,omitempty"`
	PlaybackRate   float64 `json:"playback_rate,omitempty"`
}

type MemberJoinedPayload struct {
	Member MemberResponse `json:"member"`
}

type MemberLeftPayload struct {
	UserID uint `json:"user_id"`
}

type MemberKickedPayload struct {
	UserID  uint `json:"user_id"`
	ByUserID uint `json:"by_user_id"`
}

type HostChangedPayload struct {
	NewHostID uint `json:"new_host_id"`
}

type ChatMessagePayload struct {
	MessageID   string    `json:"message_id"`
	UserID      uint      `json:"user_id"`
	UserName    string    `json:"user_name"`
	Content     string    `json:"content"`
	SentAt      time.Time `json:"sent_at"`
}

type ReactionPayload struct {
	UserID   uint   `json:"user_id"`
	UserName string `json:"user_name"`
	Reaction string `json:"reaction"`
}

type RoomClosedPayload struct {
	Reason string `json:"reason,omitempty"`
}

type ErrorPayload struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type SeekPayload struct {
	PositionSeconds uint `json:"position_seconds"`
}

type SyncRequestPayload struct{}

type PlayPayload struct{}
type PausePayload struct{}
