package telegramarchive

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"gorm.io/gorm"
)

type Bot struct {
	db     *gorm.DB
	cfg    Config
	client *http.Client
}

func newTelegramHTTPClient(timeout time.Duration) *http.Client {
	transport := &http.Transport{
		DialContext:           (&net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		TLSHandshakeTimeout:   15 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
	}
	if rawProxy := strings.TrimSpace(os.Getenv("LIVETV_PROXY_URL")); rawProxy != "" {
		if proxyURL, err := url.Parse(rawProxy); err == nil {
			transport.Proxy = func(req *http.Request) (*url.URL, error) {
				host := strings.ToLower(req.URL.Hostname())
				if host == "localhost" || host == "127.0.0.1" || host == "::1" || host == "telegram-bot-api" || !strings.Contains(host, ".") {
					return nil, nil
				}
				return proxyURL, nil
			}
		}
	}
	return &http.Client{
		Transport: transport,
		Timeout:   timeout,
	}
}

func NewBot(db *gorm.DB, cfg Config) *Bot {
	return &Bot{
		db:     db,
		cfg:    cfg,
		client: newTelegramHTTPClient(40 * time.Second),
	}
}

type TelegramResponse[T any] struct {
	OK          bool   `json:"ok"`
	Result      T      `json:"result"`
	Description string `json:"description"`
}

type Update struct {
	UpdateID    int      `json:"update_id"`
	Message     *Message `json:"message"`
	ChannelPost *Message `json:"channel_post"`
}

type Message struct {
	MessageID int `json:"message_id"`

	Chat struct {
		ID       int64  `json:"id"`
		Title    string `json:"title"`
		Username string `json:"username"`
		Type     string `json:"type"`
	} `json:"chat"`

	From struct {
		ID int64 `json:"id"`
	} `json:"from"`

	Text      string      `json:"text"`
	Caption   string      `json:"caption"`
	Video     *Video      `json:"video"`
	Document  *Document   `json:"document"`
	Audio     *Audio      `json:"audio"`
	Animation *Video      `json:"animation"`
	Photo     []PhotoSize `json:"photo"`

	ForwardOrigin json.RawMessage `json:"forward_origin"`
}

type Video struct {
	FileID   string `json:"file_id"`
	FileName string `json:"file_name"`
	MimeType string `json:"mime_type"`
}

type Document struct {
	FileID   string `json:"file_id"`
	FileName string `json:"file_name"`
	MimeType string `json:"mime_type"`
}

type Audio struct {
	FileID   string `json:"file_id"`
	FileName string `json:"file_name"`
	MimeType string `json:"mime_type"`
}

type PhotoSize struct {
	FileID string `json:"file_id"`
}

func (b *Bot) apiURL(method string) string {
	return fmt.Sprintf("%s/bot%s/%s", b.cfg.APIBaseURL, b.cfg.Token, method)
}

func (b *Bot) callAPI(ctx context.Context, method string, payload any, result any) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}

	req, err := http.NewRequestWithContext(
		ctx,
		http.MethodPost,
		b.apiURL(method),
		bytes.NewReader(body),
	)
	if err != nil {
		return err
	}

	req.Header.Set("Content-Type", "application/json")

	resp, err := b.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		responseBody, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("telegram API error: %s", responseBody)
	}

	var response struct {
		OK          bool            `json:"ok"`
		Result      json.RawMessage `json:"result"`
		Description string          `json:"description"`
	}

	if err := json.NewDecoder(resp.Body).Decode(&response); err != nil {
		return err
	}

	if !response.OK {
		return fmt.Errorf("telegram API: %s", response.Description)
	}

	if result != nil {
		return json.Unmarshal(response.Result, result)
	}

	return nil
}

func (b *Bot) sendMessage(ctx context.Context, chatID int64, text string) error {
	return b.callAPI(ctx, "sendMessage", map[string]any{
		"chat_id": chatID,
		"text":    text,
	}, nil)
}

func (b *Bot) Run(ctx context.Context) {
	if b.cfg.Token == "" {
		log.Println("Telegram archive bot disabled")
		return
	}

	log.Println("Telegram archive bot started (supporting direct messages & registered channels)")

	var offset int

	for {
		if ctx.Err() != nil {
			return
		}

		var updates []Update

		err := b.callAPI(ctx, "getUpdates", map[string]any{
			"offset":          offset,
			"timeout":         int(b.cfg.PollTimeout.Seconds()),
			"allowed_updates": []string{"message", "channel_post"},
		}, &updates)

		if err != nil {
			if ctx.Err() != nil {
				return
			}

			log.Printf("telegram polling error: %v", err)
			time.Sleep(3 * time.Second)
			continue
		}

		for _, update := range updates {
			offset = update.UpdateID + 1

			if update.ChannelPost != nil {
				b.handleChannelPost(ctx, update.ChannelPost)
				continue
			}

			if update.Message != nil {
				b.handleMessage(ctx, update.Message)
			}
		}
	}
}

func (b *Bot) handleChannelPost(ctx context.Context, msg *Message) {
	var ch TelegramChannel
	if err := b.db.Where("chat_id = ? AND is_active = ?", msg.Chat.ID, true).First(&ch).Error; err != nil {
		// Ignore posts from unregistered or disabled channels.
		return
	}

	fileID, fileType, fileName := extractFile(msg)
	if fileID == "" {
		return
	}

	caption := strings.TrimSpace(msg.Caption)
	if caption == "" {
		caption = strings.TrimSpace(msg.Text)
	}

	title, kind := ParseTitleAndKind(caption)
	if fileName != "" && title == "بدون عنوان" {
		title, kind = ParseTitleAndKind(fileName)
	}

	status := "pending"
	if ch.AutoPublish {
		status = "approved"
	}

	submission := Submission{
		TelegramChatID: msg.Chat.ID,
		TelegramMsgID:  msg.MessageID,
		TelegramUserID: msg.From.ID,
		Kind:           kind,
		Title:          title,
		Caption:        caption,
		TelegramFileID: fileID,
		FileType:       fileType,
		Status:         status,
	}

	if err := b.db.Create(&submission).Error; err != nil {
		if !strings.Contains(strings.ToLower(err.Error()), "duplicate") {
			log.Printf("failed to save channel post submission: %v", err)
		}
		return
	}

	streamPath := fmt.Sprintf("/api/v1/telegram/stream/%d", submission.ID)
	_ = b.db.Model(&submission).Update("source_url", streamPath).Error
}

func (b *Bot) handleMessage(ctx context.Context, msg *Message) {
	userID := msg.From.ID
	chatID := msg.Chat.ID

	if !b.cfg.AdminIDs[userID] {
		_ = b.sendMessage(ctx, chatID, "⛔ دسترسی ندارید.")
		return
	}

	text := strings.TrimSpace(msg.Text)

	if text == "/start" || text == "/help" {
		_ = b.sendMessage(ctx, chatID,
			"ربات آرشیو ابری فیلم و سریال\n\n"+
				"فیلم را همراه کپشن ارسال یا داخل کانال ثبت‌شده فوروارد کنید.\n"+
				"برای تعیین نوع محتوا:\n"+
				"فیلم: نام فیلم\n"+
				"سریال: نام سریال\n\n"+
				"فایل‌ها بدون اشغال فضای سرور مستقیم از ابر تلگرام پخش می‌شوند.",
		)
		return
	}

	fileID, fileType, fileName := extractFile(msg)

	if fileID == "" && text == "" && msg.Caption == "" {
		_ = b.sendMessage(ctx, chatID, "پیام قابل ثبت نیست.")
		return
	}

	caption := strings.TrimSpace(msg.Caption)
	if caption == "" {
		caption = text
	}

	title, kind := ParseTitleAndKind(caption)

	if fileName != "" && title == "بدون عنوان" {
		title, kind = ParseTitleAndKind(fileName)
	}

	submission := Submission{
		TelegramChatID: chatID,
		TelegramMsgID:  msg.MessageID,
		TelegramUserID: userID,
		Kind:           kind,
		Title:          title,
		Caption:        caption,
		TelegramFileID: fileID,
		FileType:       fileType,
		Status:         "pending",
	}

	if err := b.db.Create(&submission).Error; err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "duplicate") {
			_ = b.sendMessage(ctx, chatID, "این پیام قبلاً ثبت شده است.")
			return
		}

		log.Printf("failed to save submission: %v", err)
		_ = b.sendMessage(ctx, chatID, "خطا در ذخیره محتوا.")
		return
	}

	if fileID != "" {
		streamPath := fmt.Sprintf("/api/v1/telegram/stream/%d", submission.ID)
		_ = b.db.Model(&submission).Update("source_url", streamPath).Error
	}

	_ = b.sendMessage(ctx, chatID,
		fmt.Sprintf(
			"✅ محتوا ثبت شد\n\nشناسه: %d\nعنوان: %s\nنوع: %s\nوضعیت: pending",
			submission.ID,
			submission.Title,
			submission.Kind,
		),
	)
}

func extractFile(msg *Message) (string, string, string) {
	if msg.Video != nil {
		return msg.Video.FileID, "video", msg.Video.FileName
	}

	if msg.Document != nil {
		return msg.Document.FileID, "document", msg.Document.FileName
	}

	if msg.Audio != nil {
		return msg.Audio.FileID, "audio", msg.Audio.FileName
	}

	if msg.Animation != nil {
		return msg.Animation.FileID, "animation", msg.Animation.FileName
	}

	if len(msg.Photo) > 0 {
		photo := msg.Photo[len(msg.Photo)-1]
		return photo.FileID, "photo", ""
	}

	return "", "", ""
}
