package telegram_archive

import "time"

// Submission stores forwarded Telegram media as an unpublished catalog intake item.
// An admin can review it and add the media metadata/playback asset through the CMS.
type Submission struct {
	ID             uint      `gorm:"primaryKey" json:"id"`
	TelegramChatID int64     `gorm:"not null;uniqueIndex:idx_tg_message" json:"telegram_chat_id"`
	TelegramMsgID  int       `gorm:"not null;uniqueIndex:idx_tg_message" json:"telegram_message_id"`
	TelegramUserID int64     `gorm:"not null;index" json:"telegram_user_id"`
	Kind           string    `gorm:"size:16;not null;index" json:"kind"`
	Title          string    `gorm:"size:240;not null;index" json:"title"`
	Caption        string    `gorm:"type:text" json:"caption,omitempty"`
	SourceURL      string    `gorm:"size:2048" json:"source_url,omitempty"`
	TelegramFileID string    `gorm:"size:512" json:"telegram_file_id,omitempty"`
	FileType       string    `gorm:"size:32" json:"file_type,omitempty"`
	Status         string    `gorm:"size:20;not null;default:pending;index" json:"status"`
	AdminNote      string    `gorm:"type:text" json:"admin_note,omitempty"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
}
