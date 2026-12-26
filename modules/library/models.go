package library

import "time"

type Book struct {
	ID              uint      `gorm:"primaryKey" json:"id"`
	Title           string    `gorm:"size:240;not null" json:"title"`
	Author          string    `gorm:"size:160;not null" json:"author"`
	Category        string    `gorm:"size:80;not null;default:رمان;index" json:"category"`
	Description     string    `gorm:"type:text" json:"description,omitempty"`
	CoverURL        string    `gorm:"size:2048" json:"cover_url,omitempty"`
	FileURL         string    `gorm:"size:2048" json:"file_url,omitempty"`
	AudioURL        string    `gorm:"size:2048" json:"audio_url,omitempty"`
	PagesOrDuration string    `gorm:"size:80" json:"pages_or_duration,omitempty"`
	Rating          float32   `gorm:"not null;default:4.8" json:"rating"`
	IsPublished     bool      `gorm:"not null;default:true;index" json:"is_published"`
	CreatedAt       time.Time `json:"created_at"`
	UpdatedAt       time.Time `json:"updated_at"`
}

func (Book) TableName() string { return "books" }

type MusicTrack struct {
	ID          uint      `gorm:"primaryKey" json:"id"`
	Title       string    `gorm:"size:240;not null" json:"title"`
	Artist      string    `gorm:"size:160;not null" json:"artist"`
	Album       string    `gorm:"size:160" json:"album,omitempty"`
	Category    string    `gorm:"size:80;not null;default:پاپ;index" json:"category"`
	CoverURL    string    `gorm:"size:2048" json:"cover_url,omitempty"`
	AudioURL    string    `gorm:"size:2048;not null" json:"audio_url"`
	Duration    string    `gorm:"size:40" json:"duration,omitempty"`
	Lyrics      string    `gorm:"type:text" json:"lyrics,omitempty"`
	IsPublished bool      `gorm:"not null;default:true;index" json:"is_published"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

func (MusicTrack) TableName() string { return "music_tracks" }
