package telegramarchive

import (
	"time"

	"gorm.io/gorm"
)

type Submission struct {
	ID             uint           `gorm:"primaryKey" json:"id"`
	TelegramChatID int64          `gorm:"uniqueIndex:idx_telegram_message" json:"telegram_chat_id"`
	TelegramMsgID  int             `gorm:"uniqueIndex:idx_telegram_message" json:"telegram_msg_id"`
	TelegramUserID int64           `gorm:"index" json:"telegram_user_id"`
	Kind           string          `gorm:"size:20;index" json:"kind"`
	Title          string          `gorm:"size:255" json:"title"`
	Caption        string          `gorm:"type:text" json:"caption"`
	SourceURL      string          `gorm:"size:1000" json:"source_url"`
	TelegramFileID string          `gorm:"size:1000" json:"telegram_file_id"`
	FileType       string          `gorm:"size:50" json:"file_type"`
	Status         string          `gorm:"size:20;default:pending;index" json:"status"`
	AdminNote      string          `gorm:"type:text" json:"admin_note"`
	CreatedAt      time.Time       `json:"created_at"`
	UpdatedAt      time.Time       `json:"updated_at"`
	DeletedAt      gorm.DeletedAt  `gorm:"index" json:"-"`
}