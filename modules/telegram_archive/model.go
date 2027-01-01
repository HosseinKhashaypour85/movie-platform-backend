package telegramarchive

import (
	"time"

	"gorm.io/gorm"
)

type TelegramChannel struct {
	ID          uint      `gorm:"primaryKey" json:"id"`
	ChatID      int64     `gorm:"uniqueIndex;not null" json:"chat_id"`
	Username    string    `gorm:"size:120" json:"username"`
	Title       string    `gorm:"size:200;not null" json:"title"`
	AutoPublish bool      `gorm:"default:true" json:"auto_publish"`
	IsActive    bool      `gorm:"default:true;index" json:"is_active"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

func (TelegramChannel) TableName() string {
	return "telegram_channels"
}

type Submission struct {
	ID             uint           `gorm:"primaryKey" json:"id"`
	TelegramChatID int64          `gorm:"uniqueIndex:idx_telegram_message" json:"telegram_chat_id"`
	TelegramMsgID  int            `gorm:"uniqueIndex:idx_telegram_message" json:"telegram_msg_id"`
	TelegramUserID int64          `gorm:"index" json:"telegram_user_id"`
	Kind           string         `gorm:"size:20;index" json:"kind"`
	SeriesKey      string         `gorm:"size:200;default:'';index" json:"series_key,omitempty"`
	SeasonNumber   int            `gorm:"default:1" json:"season_number"`
	EpisodeNumber  int            `gorm:"default:1" json:"episode_number"`
	Quality        string         `gorm:"size:20;default:''" json:"quality,omitempty"`
	AgeRating      string         `gorm:"size:16;default:'16+'" json:"age_rating,omitempty"`
	IMDBRating     float64        `gorm:"column:imdb_rating;type:decimal(3,1);default:0" json:"imdb_rating,omitempty"`
	ReleaseYear    int            `gorm:"column:release_year;default:0" json:"release_year,omitempty"`
	Genres         string         `gorm:"column:genres;size:255;default:''" json:"genres,omitempty"`
	SubtitleURL    string         `gorm:"column:subtitle_url;size:1000;default:''" json:"subtitle_url,omitempty"`
	Title          string         `gorm:"size:255" json:"title"`
	Caption        string         `gorm:"type:text" json:"caption"`
	SourceURL      string         `gorm:"size:1000" json:"source_url"`
	TelegramFileID string         `gorm:"size:1000" json:"telegram_file_id"`
	FileType       string         `gorm:"size:50" json:"file_type"`
	Status         string         `gorm:"size:20;default:pending;index" json:"status"`
	IsFeatured     bool           `gorm:"default:false;index" json:"is_featured"`
	AdminNote      string         `gorm:"type:text" json:"admin_note"`
	PosterURL      string         `gorm:"-" json:"poster_url,omitempty"`
	CreatedAt      time.Time      `json:"created_at"`
	UpdatedAt      time.Time      `json:"updated_at"`
	DeletedAt      gorm.DeletedAt `gorm:"index" json:"-"`
}

type CloudWatchProgress struct {
	ID           uint      `gorm:"primaryKey" json:"id"`
	UserID       uint      `gorm:"uniqueIndex:idx_cloud_progress_user_sub;not null" json:"user_id"`
	SubmissionID uint      `gorm:"uniqueIndex:idx_cloud_progress_user_sub;not null" json:"submission_id"`
	PositionSec  int       `gorm:"not null;default:0" json:"position_sec"`
	DurationSec  int       `gorm:"not null;default:0" json:"duration_sec"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

func (CloudWatchProgress) TableName() string {
	return "cloud_watch_progress"
}
