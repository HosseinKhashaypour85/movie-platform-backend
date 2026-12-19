package watchparty

import (
	"time"

	"gorm.io/gorm"
)

type RoomStatus string

const (
	RoomStatusOpen    RoomStatus = "open"
	RoomStatusClosed  RoomStatus = "closed"
	RoomStatusExpired RoomStatus = "expired"
)

type MemberRole string

const (
	MemberRoleHost   MemberRole = "host"
	MemberRoleMember MemberRole = "member"
)

type WatchRoom struct {
	ID          string     `gorm:"type:char(36);primaryKey" json:"id"`
	HostID      uint       `gorm:"not null" json:"host_id"`
	AssetID     uint       `gorm:"not null" json:"asset_id"`
	AssetKind   string     `gorm:"type:enum('movie','episode');not null" json:"asset_kind"`
	InviteCode  string     `gorm:"size:16;not null;uniqueIndex" json:"invite_code"`
	Status      RoomStatus `gorm:"type:enum('open','closed','expired');not null;default:'open';index" json:"status"`
	IsPrivate   bool       `gorm:"not null;default:true" json:"is_private"`
	MaxMembers  uint       `gorm:"not null;default:10" json:"max_members"`
	CreatedAt   time.Time  `gorm:"not null" json:"created_at"`
	UpdatedAt   time.Time  `gorm:"not null" json:"updated_at"`
	ExpiresAt   time.Time  `gorm:"not null;index" json:"expires_at"`

	Host   *User           `gorm:"foreignKey:HostID;references:ID" json:"-"`
	Members []WatchRoomMember `gorm:"foreignKey:RoomID;references:ID" json:"members,omitempty"`
	State  *WatchRoomState `gorm:"foreignKey:RoomID;references:ID" json:"state,omitempty"`
}

func (WatchRoom) TableName() string { return "watch_rooms" }

type WatchRoomMember struct {
	ID         uint        `gorm:"primaryKey;autoIncrement" json:"id"`
	RoomID     string      `gorm:"type:char(36);not null;index" json:"room_id"`
	UserID     uint        `gorm:"not null;index" json:"user_id"`
	Role       MemberRole  `gorm:"type:enum('host','member');not null;default:'member'" json:"role"`
	JoinedAt   time.Time   `gorm:"not null" json:"joined_at"`
	LastSeenAt time.Time   `gorm:"not null" json:"last_seen_at"`

	Room *WatchRoom `gorm:"foreignKey:RoomID;references:ID" json:"-"`
	User *User      `gorm:"foreignKey:UserID;references:ID" json:"-"`
}

func (WatchRoomMember) TableName() string { return "watch_room_members" }

type WatchRoomState struct {
	RoomID         string    `gorm:"type:char(36);primaryKey" json:"room_id"`
	IsPlaying      bool      `gorm:"not null;default:false" json:"is_playing"`
	PositionSeconds uint     `gorm:"not null;default:0" json:"position_seconds"`
	PlaybackRate   float64   `gorm:"type:decimal(3,2);not null;default:1.00" json:"playback_rate"`
	UpdatedAt      time.Time `gorm:"not null" json:"updated_at"`
	UpdatedBy      uint      `gorm:"not null" json:"updated_by"`

	Room *WatchRoom `gorm:"foreignKey:RoomID;references:ID" json:"-"`
}

func (WatchRoomState) TableName() string { return "watch_room_states" }

type User struct {
	ID        uint      `gorm:"primaryKey" json:"id"`
	Name      string    `gorm:"size:100;not null" json:"name"`
	Email     string    `gorm:"size:254;uniqueIndex;not null" json:"-"`
	CreatedAt time.Time `json:"created_at"`
}

func (User) TableName() string { return "users" }

type CreateRoomRequest struct {
	AssetID    uint   `json:"asset_id" validate:"required"`
	AssetKind  string `json:"asset_kind" validate:"required,oneof=movie episode"`
	IsPrivate  bool   `json:"is_private"`
	MaxMembers int    `json:"max_members"`
}

type JoinRoomRequest struct {
	InviteCode string `json:"invite_code" validate:"required"`
}

type InviteRequest struct {
	UserIDs []uint `json:"user_ids" validate:"required,min=1,max=50"`
}

type TransferHostRequest struct {
	UserID uint `json:"user_id" validate:"required"`
}

type RoomResponse struct {
	ID         string         `json:"id"`
	HostID     uint           `json:"host_id"`
	AssetID    uint           `json:"asset_id"`
	AssetKind  string         `json:"asset_kind"`
	InviteCode string         `json:"invite_code"`
	Status     RoomStatus     `json:"status"`
	IsPrivate  bool           `json:"is_private"`
	MaxMembers int            `json:"max_members"`
	CreatedAt  time.Time      `json:"created_at"`
	UpdatedAt  time.Time      `json:"updated_at"`
	ExpiresAt  time.Time      `json:"expires_at"`
	Members    []MemberResponse `json:"members,omitempty"`
	State      *StateResponse `json:"state,omitempty"`
}

type MemberResponse struct {
	ID        uint       `json:"id"`
	UserID    uint       `json:"user_id"`
	UserName  string     `json:"user_name"`
	Role      MemberRole `json:"role"`
	JoinedAt  time.Time  `json:"joined_at"`
	LastSeenAt time.Time `json:"last_seen_at"`
}

type StateResponse struct {
	IsPlaying      bool    `json:"is_playing"`
	PositionSeconds uint   `json:"position_seconds"`
	PlaybackRate   float64 `json:"playback_rate"`
	UpdatedAt      time.Time `json:"updated_at"`
	UpdatedBy      uint    `json:"updated_by"`
}

func (r *WatchRoom) ToResponse() RoomResponse {
	resp := RoomResponse{
		ID:          r.ID,
		HostID:      r.HostID,
		AssetID:     r.AssetID,
		AssetKind:   r.AssetKind,
		InviteCode:  r.InviteCode,
		Status:      r.Status,
		IsPrivate:   r.IsPrivate,
		MaxMembers:  int(r.MaxMembers),
		CreatedAt:   r.CreatedAt,
		UpdatedAt:   r.UpdatedAt,
		ExpiresAt:   r.ExpiresAt,
	}
	if r.Members != nil {
		resp.Members = make([]MemberResponse, len(r.Members))
		for i, m := range r.Members {
			resp.Members[i] = MemberResponse{
				ID:         m.ID,
				UserID:     m.UserID,
				Role:       m.Role,
				JoinedAt:   m.JoinedAt,
				LastSeenAt: m.LastSeenAt,
			}
			if m.User != nil {
				resp.Members[i].UserName = m.User.Name
			}
		}
	}
	if r.State != nil {
		resp.State = &StateResponse{
			IsPlaying:       r.State.IsPlaying,
			PositionSeconds: r.State.PositionSeconds,
			PlaybackRate:    r.State.PlaybackRate,
			UpdatedAt:       r.State.UpdatedAt,
			UpdatedBy:       r.State.UpdatedBy,
		}
	}
	return resp
}

func (m *WatchRoomMember) ToResponse() MemberResponse {
	resp := MemberResponse{
		ID:         m.ID,
		UserID:     m.UserID,
		Role:       m.Role,
		JoinedAt:   m.JoinedAt,
		LastSeenAt: m.LastSeenAt,
	}
	if m.User != nil {
		resp.UserName = m.User.Name
	}
	return resp
}

func (s *WatchRoomState) ToResponse() StateResponse {
	return StateResponse{
		IsPlaying:       s.IsPlaying,
		PositionSeconds: s.PositionSeconds,
		PlaybackRate:    s.PlaybackRate,
		UpdatedAt:       s.UpdatedAt,
		UpdatedBy:       s.UpdatedBy,
	}
}

var ErrRoomNotFound = gorm.ErrRecordNotFound
var ErrRoomClosed = &watchPartyError{code: "room_closed", message: "room is closed"}
var ErrRoomExpired = &watchPartyError{code: "room_expired", message: "room has expired"}
var ErrRoomFull = &watchPartyError{code: "room_full", message: "room has reached maximum capacity"}
var ErrAlreadyMember = &watchPartyError{code: "already_member", message: "user is already a member of this room"}
var ErrNotMember = &watchPartyError{code: "not_member", message: "user is not a member of this room"}
var ErrNotHost = &watchPartyError{code: "not_host", message: "only the host can perform this action"}
var ErrInvalidInviteCode = &watchPartyError{code: "invalid_invite_code", message: "invalid or expired invite code"}
var ErrInvalidAssetKind = &watchPartyError{code: "invalid_asset_kind", message: "asset_kind must be 'movie' or 'episode'"}
var ErrMaxMembersExceeded = &watchPartyError{code: "max_members_exceeded", message: "max_members exceeds allowed limit"}
var ErrUserNotFound = &watchPartyError{code: "user_not_found", message: "user not found"}

type watchPartyError struct {
	code    string
	message string
}

func (e *watchPartyError) Error() string { return e.message }
func (e *watchPartyError) Code() string  { return e.code }
func IsWatchPartyError(err error, code string) bool {
	return err != nil && (err == ErrRoomClosed || err == ErrRoomExpired || err == ErrRoomFull ||
		err == ErrAlreadyMember || err == ErrNotMember || err == ErrNotHost ||
		err == ErrInvalidInviteCode || err == ErrInvalidAssetKind ||
		err == ErrMaxMembersExceeded || err == ErrUserNotFound)
}
