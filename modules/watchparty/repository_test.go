package watchparty

import (
	"context"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func setupTestDB(t *testing.T) (*gorm.DB, func()) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("failed to open test db: %v", err)
	}

	err = db.AutoMigrate(
		&User{},
		&WatchRoom{},
		&WatchRoomMember{},
		&WatchRoomState{},
	)
	if err != nil {
		t.Fatalf("failed to migrate: %v", err)
	}

	cleanup := func() {
		sqlDB, _ := db.DB()
		sqlDB.Close()
	}
	return db, cleanup
}

func TestRepository_CreateRoom(t *testing.T) {
	db, cleanup := setupTestDB(t)
	defer cleanup()

	repo := NewRepository(db, Config{InviteCodeLength: 8})
	ctx := context.Background()

	room := &WatchRoom{
		ID:         "test-room-1",
		HostID:     1,
		AssetID:    42,
		AssetKind:  "movie",
		Status:     RoomStatusOpen,
		IsPrivate:  true,
		MaxMembers: 10,
		CreatedAt:  time.Now().UTC(),
		UpdatedAt:  time.Now().UTC(),
		ExpiresAt:  time.Now().UTC().Add(4 * time.Hour),
	}

	err := repo.CreateRoom(ctx, room)
	if err != nil {
		t.Fatalf("CreateRoom failed: %v", err)
	}

	if room.InviteCode == "" {
		t.Error("expected invite code to be generated")
	}
	if len(room.InviteCode) != 8 {
		t.Errorf("expected invite code length 8, got %d", len(room.InviteCode))
	}

	found, err := repo.FindRoomByID(ctx, room.ID)
	if err != nil {
		t.Fatalf("FindRoomByID failed: %v", err)
	}
	if found.ID != room.ID {
		t.Errorf("expected ID %s, got %s", room.ID, found.ID)
	}
	if found.InviteCode != room.InviteCode {
		t.Errorf("expected invite code %s, got %s", room.InviteCode, found.InviteCode)
	}
}

func TestRepository_FindRoomByInviteCode(t *testing.T) {
	db, cleanup := setupTestDB(t)
	defer cleanup()

	repo := NewRepository(db, Config{InviteCodeLength: 8})
	ctx := context.Background()

	room := &WatchRoom{
		ID:         "test-room-2",
		HostID:     1,
		AssetID:    42,
		AssetKind:  "movie",
		Status:     RoomStatusOpen,
		IsPrivate:  true,
		MaxMembers: 10,
		CreatedAt:  time.Now().UTC(),
		UpdatedAt:  time.Now().UTC(),
		ExpiresAt:  time.Now().UTC().Add(4 * time.Hour),
	}
	repo.CreateRoom(ctx, room)

	found, err := repo.FindRoomByInviteCode(ctx, room.InviteCode)
	if err != nil {
		t.Fatalf("FindRoomByInviteCode failed: %v", err)
	}
	if found.ID != room.ID {
		t.Errorf("expected ID %s, got %s", room.ID, found.ID)
	}
}

func TestRepository_AddMember(t *testing.T) {
	db, cleanup := setupTestDB(t)
	defer cleanup()

	repo := NewRepository(db, Config{})
	ctx := context.Background()

	room := &WatchRoom{
		ID:         "test-room-3",
		HostID:     1,
		AssetID:    42,
		AssetKind:  "movie",
		Status:     RoomStatusOpen,
		IsPrivate:  true,
		MaxMembers: 10,
		CreatedAt:  time.Now().UTC(),
		UpdatedAt:  time.Now().UTC(),
		ExpiresAt:  time.Now().UTC().Add(4 * time.Hour),
	}
	repo.CreateRoom(ctx, room)

	member := &WatchRoomMember{
		RoomID:     room.ID,
		UserID:     2,
		Role:       MemberRoleMember,
		JoinedAt:   time.Now().UTC(),
		LastSeenAt: time.Now().UTC(),
	}
	err := repo.AddMember(ctx, member)
	if err != nil {
		t.Fatalf("AddMember failed: %v", err)
	}

	found, err := repo.FindMember(ctx, room.ID, 2)
	if err != nil {
		t.Fatalf("FindMember failed: %v", err)
	}
	if found.UserID != 2 {
		t.Errorf("expected UserID 2, got %d", found.UserID)
	}
	if found.Role != MemberRoleMember {
		t.Errorf("expected Role member, got %s", found.Role)
	}
}

func TestRepository_DuplicateMember(t *testing.T) {
	db, cleanup := setupTestDB(t)
	defer cleanup()

	repo := NewRepository(db, Config{})
	ctx := context.Background()

	room := &WatchRoom{
		ID:         "test-room-4",
		HostID:     1,
		AssetID:    42,
		AssetKind:  "movie",
		Status:     RoomStatusOpen,
		IsPrivate:  true,
		MaxMembers: 10,
		CreatedAt:  time.Now().UTC(),
		UpdatedAt:  time.Now().UTC(),
		ExpiresAt:  time.Now().UTC().Add(4 * time.Hour),
	}
	repo.CreateRoom(ctx, room)

	member := &WatchRoomMember{
		RoomID:     room.ID,
		UserID:     2,
		Role:       MemberRoleMember,
		JoinedAt:   time.Now().UTC(),
		LastSeenAt: time.Now().UTC(),
	}
	err := repo.AddMember(ctx, member)
	if err != nil {
		t.Fatalf("first AddMember failed: %v", err)
	}

	err = repo.AddMember(ctx, member)
	if err != nil {
		t.Fatalf("second AddMember should not error (DoNothing): %v", err)
	}

	count, err := repo.CountMembers(ctx, room.ID)
	if err != nil {
		t.Fatalf("CountMembers failed: %v", err)
	}
	if count != 1 {
		t.Errorf("expected 1 member, got %d", count)
	}
}

func TestRepository_UpdateMemberRole(t *testing.T) {
	db, cleanup := setupTestDB(t)
	defer cleanup()

	repo := NewRepository(db, Config{})
	ctx := context.Background()

	room := &WatchRoom{
		ID:         "test-room-5",
		HostID:     1,
		AssetID:    42,
		AssetKind:  "movie",
		Status:     RoomStatusOpen,
		IsPrivate:  true,
		MaxMembers: 10,
		CreatedAt:  time.Now().UTC(),
		UpdatedAt:  time.Now().UTC(),
		ExpiresAt:  time.Now().UTC().Add(4 * time.Hour),
	}
	repo.CreateRoom(ctx, room)

	member := &WatchRoomMember{
		RoomID:     room.ID,
		UserID:     2,
		Role:       MemberRoleMember,
		JoinedAt:   time.Now().UTC(),
		LastSeenAt: time.Now().UTC(),
	}
	repo.AddMember(ctx, member)

	err := repo.UpdateMemberRole(ctx, room.ID, 2, MemberRoleHost)
	if err != nil {
		t.Fatalf("UpdateMemberRole failed: %v", err)
	}

	found, err := repo.FindMember(ctx, room.ID, 2)
	if err != nil {
		t.Fatalf("FindMember failed: %v", err)
	}
	if found.Role != MemberRoleHost {
		t.Errorf("expected Role host, got %s", found.Role)
	}
}

func TestRepository_RemoveMember(t *testing.T) {
	db, cleanup := setupTestDB(t)
	defer cleanup()

	repo := NewRepository(db, Config{})
	ctx := context.Background()

	room := &WatchRoom{
		ID:         "test-room-6",
		HostID:     1,
		AssetID:    42,
		AssetKind:  "movie",
		Status:     RoomStatusOpen,
		IsPrivate:  true,
		MaxMembers: 10,
		CreatedAt:  time.Now().UTC(),
		UpdatedAt:  time.Now().UTC(),
		ExpiresAt:  time.Now().UTC().Add(4 * time.Hour),
	}
	repo.CreateRoom(ctx, room)

	member := &WatchRoomMember{
		RoomID:     room.ID,
		UserID:     2,
		Role:       MemberRoleMember,
		JoinedAt:   time.Now().UTC(),
		LastSeenAt: time.Now().UTC(),
	}
	repo.AddMember(ctx, member)

	err := repo.RemoveMember(ctx, room.ID, 2)
	if err != nil {
		t.Fatalf("RemoveMember failed: %v", err)
	}

	_, err = repo.FindMember(ctx, room.ID, 2)
	if err == nil {
		t.Error("expected member to be removed")
	}
}

func TestRepository_CountMembers(t *testing.T) {
	db, cleanup := setupTestDB(t)
	defer cleanup()

	repo := NewRepository(db, Config{})
	ctx := context.Background()

	room := &WatchRoom{
		ID:         "test-room-7",
		HostID:     1,
		AssetID:    42,
		AssetKind:  "movie",
		Status:     RoomStatusOpen,
		IsPrivate:  true,
		MaxMembers: 10,
		CreatedAt:  time.Now().UTC(),
		UpdatedAt:  time.Now().UTC(),
		ExpiresAt:  time.Now().UTC().Add(4 * time.Hour),
	}
	repo.CreateRoom(ctx, room)

	count, err := repo.CountMembers(ctx, room.ID)
	if err != nil {
		t.Fatalf("CountMembers failed: %v", err)
	}
	if count != 0 {
		t.Errorf("expected 0 members initially, got %d", count)
	}

	for i := 2; i <= 5; i++ {
		member := &WatchRoomMember{
			RoomID:     room.ID,
			UserID:     uint(i),
			Role:       MemberRoleMember,
			JoinedAt:   time.Now().UTC(),
			LastSeenAt: time.Now().UTC(),
		}
		repo.AddMember(ctx, member)
	}

	count, err = repo.CountMembers(ctx, room.ID)
	if err != nil {
		t.Fatalf("CountMembers failed: %v", err)
	}
	if count != 4 {
		t.Errorf("expected 4 members, got %d", count)
	}
}

func TestRepository_GetOrCreateState(t *testing.T) {
	db, cleanup := setupTestDB(t)
	defer cleanup()

	repo := NewRepository(db, Config{})
	ctx := context.Background()

	room := &WatchRoom{
		ID:         "test-room-8",
		HostID:     1,
		AssetID:    42,
		AssetKind:  "movie",
		Status:     RoomStatusOpen,
		IsPrivate:  true,
		MaxMembers: 10,
		CreatedAt:  time.Now().UTC(),
		UpdatedAt:  time.Now().UTC(),
		ExpiresAt:  time.Now().UTC().Add(4 * time.Hour),
	}
	repo.CreateRoom(ctx, room)

	state, err := repo.GetOrCreateState(ctx, room.ID)
	if err != nil {
		t.Fatalf("GetOrCreateState failed: %v", err)
	}
	if state == nil {
		t.Fatal("expected state to be created")
	}
	if state.RoomID != room.ID {
		t.Errorf("expected RoomID %s, got %s", room.ID, state.RoomID)
	}
	if state.IsPlaying {
		t.Error("expected IsPlaying false by default")
	}
	if state.PositionSeconds != 0 {
		t.Errorf("expected PositionSeconds 0, got %d", state.PositionSeconds)
	}
	if state.PlaybackRate != 1.0 {
		t.Errorf("expected PlaybackRate 1.0, got %f", state.PlaybackRate)
	}

	state2, err := repo.GetOrCreateState(ctx, room.ID)
	if err != nil {
		t.Fatalf("second GetOrCreateState failed: %v", err)
	}
	if state2.RoomID != state.RoomID {
		t.Error("expected same state to be returned")
	}
}

func TestRepository_UpdateState(t *testing.T) {
	db, cleanup := setupTestDB(t)
	defer cleanup()

	repo := NewRepository(db, Config{})
	ctx := context.Background()

	room := &WatchRoom{
		ID:         "test-room-9",
		HostID:     1,
		AssetID:    42,
		AssetKind:  "movie",
		Status:     RoomStatusOpen,
		IsPrivate:  true,
		MaxMembers: 10,
		CreatedAt:  time.Now().UTC(),
		UpdatedAt:  time.Now().UTC(),
		ExpiresAt:  time.Now().UTC().Add(4 * time.Hour),
	}
	repo.CreateRoom(ctx, room)

	state, _ := repo.GetOrCreateState(ctx, room.ID)
	state.IsPlaying = true
	state.PositionSeconds = 120
	state.PlaybackRate = 1.5
	state.UpdatedAt = time.Now().UTC()
	state.UpdatedBy = 1

	err := repo.UpdateState(ctx, state)
	if err != nil {
		t.Fatalf("UpdateState failed: %v", err)
	}

	found, err := repo.FindState(ctx, room.ID)
	if err != nil {
		t.Fatalf("FindState failed: %v", err)
	}
	if !found.IsPlaying {
		t.Error("expected IsPlaying true")
	}
	if found.PositionSeconds != 120 {
		t.Errorf("expected PositionSeconds 120, got %d", found.PositionSeconds)
	}
	if found.PlaybackRate != 1.5 {
		t.Errorf("expected PlaybackRate 1.5, got %f", found.PlaybackRate)
	}
}

func TestRepository_UpdateRoomStatus(t *testing.T) {
	db, cleanup := setupTestDB(t)
	defer cleanup()

	repo := NewRepository(db, Config{})
	ctx := context.Background()

	room := &WatchRoom{
		ID:         "test-room-10",
		HostID:     1,
		AssetID:    42,
		AssetKind:  "movie",
		Status:     RoomStatusOpen,
		IsPrivate:  true,
		MaxMembers: 10,
		CreatedAt:  time.Now().UTC(),
		UpdatedAt:  time.Now().UTC(),
		ExpiresAt:  time.Now().UTC().Add(4 * time.Hour),
	}
	repo.CreateRoom(ctx, room)

	err := repo.UpdateRoomStatus(ctx, room.ID, RoomStatusClosed)
	if err != nil {
		t.Fatalf("UpdateRoomStatus failed: %v", err)
	}

	found, err := repo.FindRoomByID(ctx, room.ID)
	if err != nil {
		t.Fatalf("FindRoomByID failed: %v", err)
	}
	if found.Status != RoomStatusClosed {
		t.Errorf("expected Status closed, got %s", found.Status)
	}
}
