package watchparty

import (
	"encoding/json"
	"testing"
	"time"
)

func TestWatchRoom_ToResponse(t *testing.T) {
	now := time.Now().UTC()
	room := &WatchRoom{
		ID:          "test-room-id",
		HostID:      1,
		AssetID:     42,
		AssetKind:   "movie",
		InviteCode:  "abc123",
		Status:      RoomStatusOpen,
		IsPrivate:   true,
		MaxMembers:  10,
		CreatedAt:   now,
		UpdatedAt:   now,
		ExpiresAt:   now.Add(4 * time.Hour),
		Host:        &User{ID: 1, Name: "Host User"},
		Members: []WatchRoomMember{
			{ID: 1, RoomID: "test-room-id", UserID: 1, Role: MemberRoleHost, JoinedAt: now, LastSeenAt: now, User: &User{ID: 1, Name: "Host User"}},
			{ID: 2, RoomID: "test-room-id", UserID: 2, Role: MemberRoleMember, JoinedAt: now, LastSeenAt: now, User: &User{ID: 2, Name: "Member User"}},
		},
		State: &WatchRoomState{RoomID: "test-room-id", IsPlaying: true, PositionSeconds: 120, PlaybackRate: 1.0, UpdatedAt: now, UpdatedBy: 1},
	}

	resp := room.ToResponse()

	if resp.ID != "test-room-id" {
		t.Errorf("expected ID test-room-id, got %s", resp.ID)
	}
	if resp.HostID != 1 {
		t.Errorf("expected HostID 1, got %d", resp.HostID)
	}
	if resp.AssetID != 42 {
		t.Errorf("expected AssetID 42, got %d", resp.AssetID)
	}
	if resp.AssetKind != "movie" {
		t.Errorf("expected AssetKind movie, got %s", resp.AssetKind)
	}
	if resp.InviteCode != "abc123" {
		t.Errorf("expected InviteCode abc123, got %s", resp.InviteCode)
	}
	if resp.Status != RoomStatusOpen {
		t.Errorf("expected Status open, got %s", resp.Status)
	}
	if !resp.IsPrivate {
		t.Error("expected IsPrivate true")
	}
	if resp.MaxMembers != 10 {
		t.Errorf("expected MaxMembers 10, got %d", resp.MaxMembers)
	}
	if len(resp.Members) != 2 {
		t.Errorf("expected 2 members, got %d", len(resp.Members))
	}
	if resp.Members[0].UserName != "Host User" {
		t.Errorf("expected first member name Host User, got %s", resp.Members[0].UserName)
	}
	if resp.Members[1].UserName != "Member User" {
		t.Errorf("expected second member name Member User, got %s", resp.Members[1].UserName)
	}
	if resp.State == nil {
		t.Error("expected State to be non-nil")
	} else {
		if !resp.State.IsPlaying {
			t.Error("expected IsPlaying true")
		}
		if resp.State.PositionSeconds != 120 {
			t.Errorf("expected PositionSeconds 120, got %d", resp.State.PositionSeconds)
		}
	}
}

func TestWatchRoomMember_ToResponse(t *testing.T) {
	now := time.Now().UTC()
	member := &WatchRoomMember{
		ID:         1,
		RoomID:     "test-room-id",
		UserID:     42,
		Role:       MemberRoleHost,
		JoinedAt:   now,
		LastSeenAt: now,
		User:       &User{ID: 42, Name: "Test User"},
	}

	resp := member.ToResponse()

	if resp.ID != 1 {
		t.Errorf("expected ID 1, got %d", resp.ID)
	}
	if resp.UserID != 42 {
		t.Errorf("expected UserID 42, got %d", resp.UserID)
	}
	if resp.UserName != "Test User" {
		t.Errorf("expected UserName Test User, got %s", resp.UserName)
	}
	if resp.Role != MemberRoleHost {
		t.Errorf("expected Role host, got %s", resp.Role)
	}
}

func TestWatchRoomState_ToResponse(t *testing.T) {
	now := time.Now().UTC()
	state := &WatchRoomState{
		RoomID:          "test-room-id",
		IsPlaying:       true,
		PositionSeconds: 300,
		PlaybackRate:    1.5,
		UpdatedAt:       now,
		UpdatedBy:       1,
	}

	resp := state.ToResponse()

	if !resp.IsPlaying {
		t.Error("expected IsPlaying true")
	}
	if resp.PositionSeconds != 300 {
		t.Errorf("expected PositionSeconds 300, got %d", resp.PositionSeconds)
	}
	if resp.PlaybackRate != 1.5 {
		t.Errorf("expected PlaybackRate 1.5, got %f", resp.PlaybackRate)
	}
	if resp.UpdatedBy != 1 {
		t.Errorf("expected UpdatedBy 1, got %d", resp.UpdatedBy)
	}
}

func TestIsValidReaction(t *testing.T) {
	valid := []string{"like", "love", "haha", "wow", "sad", "angry", "clap", "fire"}
	invalid := []string{"thumbs_up", "heart", "laugh", "", "invalid"}

	for _, r := range valid {
		if !IsValidReaction(r) {
			t.Errorf("reaction %q should be valid", r)
		}
	}
	for _, r := range invalid {
		if IsValidReaction(r) {
			t.Errorf("reaction %q should be invalid", r)
		}
	}
}

func TestEventEnvelope_Serialization(t *testing.T) {
	payload := RoomStatePayload{
		IsPlaying:       true,
		PositionSeconds: 100,
		PlaybackRate:    1.0,
		ServerTime:      1234567890000,
	}

	data, err := NewEvent(EventTypeRoomState, "room-123", 42, payload)
	if err != nil {
		t.Fatalf("NewEvent failed: %v", err)
	}

	var env EventEnvelope
	err = json.Unmarshal(data, &env)
	if err != nil {
		t.Fatalf("Unmarshal failed: %v", err)
	}

	if env.Type != EventTypeRoomState {
		t.Errorf("expected type room_state, got %s", env.Type)
	}
	if env.RoomID != "room-123" {
		t.Errorf("expected roomID room-123, got %s", env.RoomID)
	}
	if env.UserID != 42 {
		t.Errorf("expected userID 42, got %d", env.UserID)
	}
	// Timestamp is set to current time, just verify it's recent
	if env.Timestamp <= 0 {
		t.Error("expected timestamp to be positive")
	}
	if env.Payload == nil {
		t.Error("expected payload to be non-nil")
	}

	var parsed RoomStatePayload
	err = json.Unmarshal(env.Payload, &parsed)
	if err != nil {
		t.Fatalf("Unmarshal payload failed: %v", err)
	}
	if parsed.IsPlaying != payload.IsPlaying {
		t.Errorf("expected IsPlaying %v, got %v", payload.IsPlaying, parsed.IsPlaying)
	}
	if parsed.PositionSeconds != payload.PositionSeconds {
		t.Errorf("expected PositionSeconds %d, got %d", payload.PositionSeconds, parsed.PositionSeconds)
	}
	if parsed.PlaybackRate != payload.PlaybackRate {
		t.Errorf("expected PlaybackRate %f, got %f", payload.PlaybackRate, parsed.PlaybackRate)
	}
	if parsed.ServerTime != payload.ServerTime {
		t.Errorf("expected ServerTime %d, got %d", payload.ServerTime, parsed.ServerTime)
	}
}

func TestParseEvent_InvalidJSON(t *testing.T) {
	_, err := ParseEvent([]byte("{invalid json"))
	if err == nil {
		t.Error("expected error for invalid JSON")
	}
}

func TestParseEvent_EmptyPayload(t *testing.T) {
	data, err := NewEvent(EventTypePing, "room-1", 1, nil)
	if err != nil {
		t.Fatalf("NewEvent failed: %v", err)
	}

	env, err := ParseEvent(data)
	if err != nil {
		t.Fatalf("ParseEvent failed: %v", err)
	}
	if env.Type != EventTypePing {
		t.Errorf("expected type ping, got %s", env.Type)
	}
	if env.Payload != nil {
		t.Error("expected payload to be nil")
	}
}
