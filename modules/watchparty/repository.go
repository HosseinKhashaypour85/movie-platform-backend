package watchparty

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type Repository struct {
	db *gorm.DB
	cfg Config
}

func NewRepository(db *gorm.DB, cfg Config) *Repository {
	return &Repository{db: db, cfg: cfg}
}

func (r *Repository) generateInviteCode() (string, error) {
	bytes := make([]byte, r.cfg.InviteCodeLength/2)
	if _, err := rand.Read(bytes); err != nil {
		return "", err
	}
	return hex.EncodeToString(bytes), nil
}

func (r *Repository) CreateRoom(ctx context.Context, room *WatchRoom) error {
	for i := 0; i < 3; i++ {
		code, err := r.generateInviteCode()
		if err != nil {
			return err
		}
		room.InviteCode = code
		err = r.db.WithContext(ctx).Create(room).Error
		if err == nil {
			return nil
		}
		if errors.Is(err, gorm.ErrDuplicatedKey) {
			continue
		}
		return err
	}
	return errors.New("failed to generate unique invite code")
}

func (r *Repository) FindRoomByID(ctx context.Context, id string) (*WatchRoom, error) {
	var room WatchRoom
	err := r.db.WithContext(ctx).
		Preload("Host").
		Preload("Members.User").
		Preload("State").
		Where("id = ?", id).
		First(&room).Error
	if err != nil {
		return nil, err
	}
	return &room, nil
}

func (r *Repository) FindRoomByInviteCode(ctx context.Context, code string) (*WatchRoom, error) {
	var room WatchRoom
	err := r.db.WithContext(ctx).
		Preload("Host").
		Preload("Members.User").
		Preload("State").
		Where("invite_code = ?", code).
		First(&room).Error
	if err != nil {
		return nil, err
	}
	return &room, nil
}

func (r *Repository) FindRoomsByHost(ctx context.Context, hostID uint, limit, offset int) ([]WatchRoom, int64, error) {
	var rooms []WatchRoom
	var total int64
	q := r.db.WithContext(ctx).Model(&WatchRoom{}).Where("host_id = ?", hostID)
	if err := q.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	if err := q.Order("created_at DESC").Limit(limit).Offset(offset).Find(&rooms).Error; err != nil {
		return nil, 0, err
	}
	return rooms, total, nil
}

func (r *Repository) UpdateRoom(ctx context.Context, room *WatchRoom) error {
	return r.db.WithContext(ctx).Save(room).Error
}

func (r *Repository) UpdateRoomStatus(ctx context.Context, id string, status RoomStatus) error {
	return r.db.WithContext(ctx).Model(&WatchRoom{}).
		Where("id = ?", id).
		Update("status", status).Error
}

func (r *Repository) AddMember(ctx context.Context, member *WatchRoomMember) error {
	return r.db.WithContext(ctx).
		Clauses(clause.OnConflict{
			Columns: []clause.Column{{Name: "room_id"}, {Name: "user_id"}},
			DoNothing: true,
		}).Create(member).Error
}

func (r *Repository) FindMember(ctx context.Context, roomID string, userID uint) (*WatchRoomMember, error) {
	var member WatchRoomMember
	err := r.db.WithContext(ctx).
		Where("room_id = ? AND user_id = ?", roomID, userID).
		First(&member).Error
	if err != nil {
		return nil, err
	}
	return &member, nil
}

func (r *Repository) FindMembers(ctx context.Context, roomID string) ([]WatchRoomMember, error) {
	var members []WatchRoomMember
	err := r.db.WithContext(ctx).
		Preload("User").
		Where("room_id = ?", roomID).
		Order("role DESC, joined_at ASC").
		Find(&members).Error
	return members, err
}

func (r *Repository) RemoveMember(ctx context.Context, roomID string, userID uint) error {
	return r.db.WithContext(ctx).
		Where("room_id = ? AND user_id = ?", roomID, userID).
		Delete(&WatchRoomMember{}).Error
}

func (r *Repository) UpdateMemberRole(ctx context.Context, roomID string, userID uint, role MemberRole) error {
	return r.db.WithContext(ctx).Model(&WatchRoomMember{}).
		Where("room_id = ? AND user_id = ?", roomID, userID).
		Update("role", role).Error
}

func (r *Repository) UpdateLastSeen(ctx context.Context, roomID string, userID uint) error {
	return r.db.WithContext(ctx).Model(&WatchRoomMember{}).
		Where("room_id = ? AND user_id = ?", roomID, userID).
		Update("last_seen_at", time.Now().UTC()).Error
}

func (r *Repository) CountMembers(ctx context.Context, roomID string) (int64, error) {
	var count int64
	err := r.db.WithContext(ctx).Model(&WatchRoomMember{}).
		Where("room_id = ?", roomID).
		Count(&count).Error
	return count, err
}

func (r *Repository) GetOrCreateState(ctx context.Context, roomID string) (*WatchRoomState, error) {
	var state WatchRoomState
	err := r.db.WithContext(ctx).Where("room_id = ?", roomID).First(&state).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		state = WatchRoomState{
			RoomID:          roomID,
			IsPlaying:       false,
			PositionSeconds: 0,
			PlaybackRate:    1.0,
			UpdatedAt:       time.Now().UTC(),
			UpdatedBy:       0,
		}
		if err := r.db.WithContext(ctx).Create(&state).Error; err != nil {
			return nil, err
		}
		return &state, nil
	}
	if err != nil {
		return nil, err
	}
	return &state, nil
}

func (r *Repository) UpdateState(ctx context.Context, state *WatchRoomState) error {
	return r.db.WithContext(ctx).Save(state).Error
}

func (r *Repository) FindState(ctx context.Context, roomID string) (*WatchRoomState, error) {
	var state WatchRoomState
	err := r.db.WithContext(ctx).Where("room_id = ?", roomID).First(&state).Error
	if err != nil {
		return nil, err
	}
	return &state, nil
}

func (r *Repository) IsUserInAnyActiveRoom(ctx context.Context, userID uint) (bool, error) {
	var count int64
	err := r.db.WithContext(ctx).Model(&WatchRoomMember{}).
		Joins("JOIN watch_rooms ON watch_rooms.id = watch_room_members.room_id").
		Where("watch_room_members.user_id = ? AND watch_rooms.status = ? AND watch_rooms.expires_at > ?",
			userID, RoomStatusOpen, time.Now().UTC()).
		Count(&count).Error
	return count > 0, err
}

func (r *Repository) FindActiveRoomsForUser(ctx context.Context, userID uint) ([]WatchRoom, error) {
	var rooms []WatchRoom
	err := r.db.WithContext(ctx).
		Joins("JOIN watch_room_members ON watch_room_members.room_id = watch_rooms.id").
		Where("watch_room_members.user_id = ? AND watch_rooms.status = ? AND watch_rooms.expires_at > ?",
			userID, RoomStatusOpen, time.Now().UTC()).
		Preload("Host").
		Preload("Members.User").
		Preload("State").
		Find(&rooms).Error
	return rooms, err
}

func (r *Repository) CleanupExpiredRooms(ctx context.Context) (int64, error) {
	result := r.db.WithContext(ctx).Model(&WatchRoom{}).
		Where("status = ? AND expires_at <= ?", RoomStatusOpen, time.Now().UTC()).
		Update("status", RoomStatusExpired)
	return result.RowsAffected, result.Error
}
