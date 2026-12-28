package direct

import "time"

type DirectMessage struct {
	ID         uint64    `gorm:"primaryKey" json:"id"`
	SenderID   uint      `gorm:"not null;index" json:"sender_id"`
	ReceiverID uint      `gorm:"not null;index" json:"receiver_id"`
	Body       string    `gorm:"type:text;not null" json:"body"`
	MediaRef   string    `gorm:"size:512;not null;default:''" json:"media_ref,omitempty"`
	IsRead     bool      `gorm:"not null;default:false" json:"is_read"`
	CreatedAt  time.Time `json:"created_at"`
}

func (DirectMessage) TableName() string {
	return "direct_messages"
}

type PeerSummary struct {
	ID       uint   `json:"id"`
	Name     string `json:"name"`
	Username string `json:"username"`
}

type ConversationSummary struct {
	Peer        PeerSummary `json:"peer"`
	LastMessage string      `json:"last_message"`
	LastSender  uint        `json:"last_sender_id"`
	LastAt      time.Time   `json:"last_at"`
	UnreadCount int64       `json:"unread_count"`
}
