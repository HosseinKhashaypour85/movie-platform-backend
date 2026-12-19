package watchparty

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"log/slog"
	"time"

	"gorm.io/gorm"
	"movie-platform/modules/catalog"
	"movie-platform/modules/media"
)

type Service struct {
	repo       *Repository
	cfg        Config
	db         *gorm.DB
	broadcaster Broadcaster
	catalog    *catalog.Repository
	media      *media.Playback
	logger     *slog.Logger
}

func NewService(repo *Repository, cfg Config, db *gorm.DB, broadcaster Broadcaster, catalog *catalog.Repository, media *media.Playback, logger *slog.Logger) *Service {
	return &Service{
		repo:        repo,
		cfg:         cfg,
		db:          db,
		broadcaster: broadcaster,
		catalog:     catalog,
		media:       media,
		logger:      logger,
	}
}

func (s *Service) CreateRoom(ctx context.Context, hostID uint, req CreateRoomRequest) (*WatchRoom, error) {
	if req.AssetKind != "movie" && req.AssetKind != "episode" {
		return nil, ErrInvalidAssetKind
	}
	if req.MaxMembers > 50 || req.MaxMembers < 2 {
		return nil, ErrMaxMembersExceeded
	}
	maxMembers := req.MaxMembers
	if maxMembers == 0 {
		maxMembers = s.cfg.MaxMembers
	}
	if maxMembers > 50 {
		maxMembers = 50
	}

	exists, err := s.repo.IsUserInAnyActiveRoom(ctx, hostID)
	if err != nil {
		return nil, err
	}
	if exists {
		return nil, &watchPartyError{code: "host_busy", message: "user already has an active room"}
	}

	var asset media.Asset
	q := s.db.WithContext(ctx).Where("kind = ? AND is_active = ?", "video", true)
	if req.AssetKind == "movie" {
		var movie catalog.Movie
		if err := s.db.WithContext(ctx).Where("id = ? AND is_published = ?", req.AssetID, true).First(&movie).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return nil, &watchPartyError{code: "asset_not_found", message: "movie not found or not published"}
			}
			return nil, err
		}
		q = q.Where("movie_id = ?", req.AssetID)
	} else {
		var episode catalog.Episode
		err := s.db.WithContext(ctx).Table("episodes").
			Joins("JOIN seasons ON seasons.id = episodes.season_id").
			Joins("JOIN series ON series.id = seasons.series_id").
			Where("episodes.id = ? AND episodes.is_published = ? AND series.is_published = ? AND series.deleted_at IS NULL", req.AssetID, true, true).
			Select("episodes.*").Take(&episode).Error
		if err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return nil, &watchPartyError{code: "asset_not_found", message: "episode not found or not published"}
			}
			return nil, err
		}
		q = q.Where("episode_id = ?", req.AssetID)
	}
	if err := q.Order("id DESC").First(&asset).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, &watchPartyError{code: "asset_not_found", message: "no active video asset for this content"}
		}
		return nil, err
	}

	now := time.Now().UTC()
	room := &WatchRoom{
		ID:         generateUUID(),
		HostID:     hostID,
		AssetID:    asset.ID,
		AssetKind:  req.AssetKind,
		Status:     RoomStatusOpen,
		IsPrivate:  req.IsPrivate,
		MaxMembers: uint(maxMembers),
		CreatedAt:  now,
		UpdatedAt:  now,
		ExpiresAt:  now.Add(s.cfg.RoomTTL),
	}

	if err := s.repo.CreateRoom(ctx, room); err != nil {
		return nil, err
	}

	member := &WatchRoomMember{
		RoomID:     room.ID,
		UserID:     hostID,
		Role:       MemberRoleHost,
		JoinedAt:   now,
		LastSeenAt: now,
	}
	if err := s.repo.AddMember(ctx, member); err != nil {
		return nil, err
	}

	state := &WatchRoomState{
		RoomID:          room.ID,
		IsPlaying:       false,
		PositionSeconds: 0,
		PlaybackRate:    1.0,
		UpdatedAt:       now,
		UpdatedBy:       hostID,
	}
	if err := s.repo.UpdateState(ctx, state); err != nil {
		return nil, err
	}

	room.Members = []WatchRoomMember{*member}
	room.State = state

	s.logger.Info("watch party room created", "room_id", room.ID, "host_id", hostID, "asset_id", asset.ID)
	return room, nil
}

func (s *Service) JoinRoom(ctx context.Context, userID uint, inviteCode string) (*WatchRoom, error) {
	room, err := s.repo.FindRoomByInviteCode(ctx, inviteCode)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrInvalidInviteCode
		}
		return nil, err
	}

	if room.Status != RoomStatusOpen {
		if room.Status == RoomStatusExpired || room.ExpiresAt.Before(time.Now().UTC()) {
			return nil, ErrRoomExpired
		}
		return nil, ErrRoomClosed
	}

	if room.ExpiresAt.Before(time.Now().UTC()) {
		s.repo.UpdateRoomStatus(ctx, room.ID, RoomStatusExpired)
		return nil, ErrRoomExpired
	}

	existing, err := s.repo.FindMember(ctx, room.ID, userID)
	if err == nil && existing != nil {
		return nil, ErrAlreadyMember
	}

	count, err := s.repo.CountMembers(ctx, room.ID)
	if err != nil {
		return nil, err
	}
	if count >= int64(room.MaxMembers) {
		return nil, ErrRoomFull
	}

	now := time.Now().UTC()
	member := &WatchRoomMember{
		RoomID:     room.ID,
		UserID:     userID,
		Role:       MemberRoleMember,
		JoinedAt:   now,
		LastSeenAt: now,
	}
	if err := s.repo.AddMember(ctx, member); err != nil {
		return nil, err
	}

	room.Members = append(room.Members, *member)
	room.UpdatedAt = now

	if err := s.repo.UpdateRoom(ctx, room); err != nil {
		return nil, err
	}

	s.broadcastMemberJoined(ctx, room, member)
	s.logger.Info("user joined watch party", "room_id", room.ID, "user_id", userID)
	return room, nil
}

func (s *Service) LeaveRoom(ctx context.Context, userID uint, roomID string) error {
	member, err := s.repo.FindMember(ctx, roomID, userID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return ErrNotMember
		}
		return err
	}

	room, err := s.repo.FindRoomByID(ctx, roomID)
	if err != nil {
		return err
	}

	isHost := member.Role == MemberRoleHost
	if err := s.repo.RemoveMember(ctx, roomID, userID); err != nil {
		return err
	}

	s.broadcastMemberLeft(ctx, room, userID)

	count, err := s.repo.CountMembers(ctx, roomID)
	if err != nil {
		return err
	}
	if count == 0 {
		s.repo.UpdateRoomStatus(ctx, roomID, RoomStatusClosed)
		s.broadcastRoomClosed(ctx, room, "last_member_left")
		s.logger.Info("watch party room closed (empty)", "room_id", roomID)
		return nil
	}

	if isHost {
		var newHost WatchRoomMember
		if err := s.db.WithContext(ctx).
			Where("room_id = ?", roomID).
			Order("joined_at ASC").
			First(&newHost).Error; err == nil {
			s.repo.UpdateMemberRole(ctx, roomID, newHost.UserID, MemberRoleHost)
			s.repo.UpdateRoom(ctx, room)
			s.broadcastHostChanged(ctx, room, newHost.UserID)
			s.logger.Info("host transferred", "room_id", roomID, "new_host_id", newHost.UserID)
		}
	}

	return nil
}

func (s *Service) KickMember(ctx context.Context, hostID, targetUserID uint, roomID string) error {
	hostMember, err := s.repo.FindMember(ctx, roomID, hostID)
	if err != nil || hostMember.Role != MemberRoleHost {
		return ErrNotHost
	}

	targetMember, err := s.repo.FindMember(ctx, roomID, targetUserID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return ErrNotMember
		}
		return err
	}
	if targetMember.Role == MemberRoleHost {
		return ErrNotHost
	}

	if err := s.repo.RemoveMember(ctx, roomID, targetUserID); err != nil {
		return err
	}

	s.broadcastMemberKicked(ctx, roomID, targetUserID, hostID)
	s.logger.Info("member kicked", "room_id", roomID, "target_user_id", targetUserID, "by_host_id", hostID)
	return nil
}

func (s *Service) TransferHost(ctx context.Context, currentHostID, newHostID uint, roomID string) error {
	hostMember, err := s.repo.FindMember(ctx, roomID, currentHostID)
	if err != nil || hostMember.Role != MemberRoleHost {
		return ErrNotHost
	}

	_, err = s.repo.FindMember(ctx, roomID, newHostID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return ErrNotMember
		}
		return err
	}

	s.repo.UpdateMemberRole(ctx, roomID, currentHostID, MemberRoleMember)
	s.repo.UpdateMemberRole(ctx, roomID, newHostID, MemberRoleHost)

	room, _ := s.repo.FindRoomByID(ctx, roomID)
	if room != nil {
		room.HostID = newHostID
		s.repo.UpdateRoom(ctx, room)
	}

	s.broadcastHostChanged(ctx, room, newHostID)
	s.logger.Info("host transferred", "room_id", roomID, "new_host_id", newHostID)
	return nil
}

func (s *Service) CloseRoom(ctx context.Context, hostID uint, roomID string) error {
	hostMember, err := s.repo.FindMember(ctx, roomID, hostID)
	if err != nil || hostMember.Role != MemberRoleHost {
		return ErrNotHost
	}

	s.repo.UpdateRoomStatus(ctx, roomID, RoomStatusClosed)
	room, _ := s.repo.FindRoomByID(ctx, roomID)
	s.broadcastRoomClosed(ctx, room, "closed_by_host")
	s.logger.Info("watch party room closed by host", "room_id", roomID)
	return nil
}

func (s *Service) GetRoom(ctx context.Context, roomID string) (*WatchRoom, error) {
	return s.repo.FindRoomByID(ctx, roomID)
}

func (s *Service) GetRoomMembers(ctx context.Context, roomID string) ([]WatchRoomMember, error) {
	return s.repo.FindMembers(ctx, roomID)
}

func (s *Service) UpdatePlaybackState(ctx context.Context, roomID string, userID uint, isPlaying bool, positionSeconds uint, playbackRate float64) error {
	member, err := s.repo.FindMember(ctx, roomID, userID)
	if err != nil || member.Role != MemberRoleHost {
		return ErrNotHost
	}

	if playbackRate < 0.5 || playbackRate > 2.0 {
		playbackRate = 1.0
	}

	state, err := s.repo.GetOrCreateState(ctx, roomID)
	if err != nil {
		return err
	}

	state.IsPlaying = isPlaying
	state.PositionSeconds = positionSeconds
	state.PlaybackRate = playbackRate
	state.UpdatedAt = time.Now().UTC()
	state.UpdatedBy = userID

	if err := s.repo.UpdateState(ctx, state); err != nil {
		return err
	}

	payload := PlaybackUpdatedPayload{
		Action:          map[bool]string{true: "play", false: "pause"}[isPlaying],
		PositionSeconds: positionSeconds,
		PlaybackRate:    playbackRate,
	}
	data, _ := NewEvent(EventTypePlaybackUpdated, roomID, userID, payload)
	s.broadcaster.Publish(ctx, roomID, data)
	return nil
}

func (s *Service) SeekPlayback(ctx context.Context, roomID string, userID uint, positionSeconds uint) error {
	return s.UpdatePlaybackState(ctx, roomID, userID, true, positionSeconds, 1.0)
}

func (s *Service) GetPlaybackState(ctx context.Context, roomID string) (*WatchRoomState, error) {
	return s.repo.FindState(ctx, roomID)
}

func (s *Service) SendChatMessage(ctx context.Context, roomID string, userID uint, content string) error {
	member, err := s.repo.FindMember(ctx, roomID, userID)
	if err != nil {
		return ErrNotMember
	}
	if len(content) > 500 {
		return &watchPartyError{code: "message_too_long", message: "message exceeds 500 characters"}
	}

	msgID := generateUUID()
	payload := ChatMessagePayload{
		MessageID: msgID,
		UserID:    userID,
		UserName:  member.User.Name,
		Content:   content,
		SentAt:    time.Now().UTC(),
	}
	data, _ := NewEvent(EventTypeChatMessage, roomID, userID, payload)
	return s.broadcaster.Publish(ctx, roomID, data)
}

func (s *Service) SendReaction(ctx context.Context, roomID string, userID uint, reaction string) error {
	if !IsValidReaction(reaction) {
		return &watchPartyError{code: "invalid_reaction", message: "invalid reaction type"}
	}
	member, err := s.repo.FindMember(ctx, roomID, userID)
	if err != nil {
		return ErrNotMember
	}

	payload := ReactionPayload{
		UserID:   userID,
		UserName: member.User.Name,
		Reaction: reaction,
	}
	data, _ := NewEvent(EventTypeReaction, roomID, userID, payload)
	return s.broadcaster.Publish(ctx, roomID, data)
}

func (s *Service) SyncState(ctx context.Context, roomID string, userID uint) ([]byte, error) {
	_, err := s.repo.FindMember(ctx, roomID, userID)
	if err != nil {
		return nil, ErrNotMember
	}

	room, err := s.repo.FindRoomByID(ctx, roomID)
	if err != nil {
		return nil, err
	}

	state := room.State
	if state == nil {
		state, _ = s.repo.GetOrCreateState(ctx, roomID)
	}

	payload := RoomStatePayload{
		IsPlaying:       state.IsPlaying,
		PositionSeconds: state.PositionSeconds,
		PlaybackRate:    state.PlaybackRate,
		ServerTime:      time.Now().UnixMilli(),
	}
	return NewEvent(EventTypeRoomState, roomID, 0, payload)
}

func (s *Service) broadcastMemberJoined(ctx context.Context, room *WatchRoom, member *WatchRoomMember) {
	payload := MemberJoinedPayload{Member: member.ToResponse()}
	data, _ := NewEvent(EventTypeMemberJoined, room.ID, 0, payload)
	s.broadcaster.Publish(ctx, room.ID, data)
}

func (s *Service) broadcastMemberLeft(ctx context.Context, room *WatchRoom, userID uint) {
	payload := MemberLeftPayload{UserID: userID}
	data, _ := NewEvent(EventTypeMemberLeft, room.ID, 0, payload)
	s.broadcaster.Publish(ctx, room.ID, data)
}

func (s *Service) broadcastMemberKicked(ctx context.Context, roomID string, targetUserID, byUserID uint) {
	payload := MemberKickedPayload{UserID: targetUserID, ByUserID: byUserID}
	data, _ := NewEvent(EventTypeMemberKicked, roomID, 0, payload)
	s.broadcaster.Publish(ctx, roomID, data)
}

func (s *Service) broadcastHostChanged(ctx context.Context, room *WatchRoom, newHostID uint) {
	payload := HostChangedPayload{NewHostID: newHostID}
	data, _ := NewEvent(EventTypeHostChanged, room.ID, 0, payload)
	s.broadcaster.Publish(ctx, room.ID, data)
}

func (s *Service) broadcastRoomClosed(ctx context.Context, room *WatchRoom, reason string) {
	payload := RoomClosedPayload{Reason: reason}
	data, _ := NewEvent(EventTypeRoomClosed, room.ID, 0, payload)
	s.broadcaster.Publish(ctx, room.ID, data)
}

func generateUUID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return hex.EncodeToString(b[:4]) + "-" + hex.EncodeToString(b[4:6]) + "-" + hex.EncodeToString(b[6:8]) + "-" + hex.EncodeToString(b[8:10]) + "-" + hex.EncodeToString(b[10:])
}
