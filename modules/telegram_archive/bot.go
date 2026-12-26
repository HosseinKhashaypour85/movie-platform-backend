package telegramarchive

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm"
	"movie-platform/modules/library"
)

type editState struct {
	SubID uint
	Field string // "title", "desc", "poster"
}

type Bot struct {
	db     *gorm.DB
	cfg    Config
	client *http.Client

	editMu    sync.Mutex
	editState map[int64]editState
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
		db:        db,
		cfg:       cfg,
		client:    newTelegramHTTPClient(40 * time.Second),
		editState: make(map[int64]editState),
	}
}

type TelegramResponse[T any] struct {
	OK          bool   `json:"ok"`
	Result      T      `json:"result"`
	Description string `json:"description"`
}

type Update struct {
	UpdateID      int            `json:"update_id"`
	Message       *Message       `json:"message"`
	ChannelPost   *Message       `json:"channel_post"`
	CallbackQuery *CallbackQuery `json:"callback_query"`
}

type CallbackQuery struct {
	ID      string   `json:"id"`
	From    struct {
		ID int64 `json:"id"`
	} `json:"from"`
	Message *Message `json:"message"`
	Data    string   `json:"data"`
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
	Voice     *Audio      `json:"voice"`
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
	FileID    string `json:"file_id"`
	FileName  string `json:"file_name"`
	MimeType  string `json:"mime_type"`
	Title     string `json:"title"`
	Performer string `json:"performer"`
	Duration  int    `json:"duration"`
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

func (b *Bot) sendMessageWithMarkup(ctx context.Context, chatID int64, text string, markup any) error {
	return b.callAPI(ctx, "sendMessage", map[string]any{
		"chat_id":      chatID,
		"text":         text,
		"reply_markup": markup,
	}, nil)
}

func (b *Bot) editMessageText(ctx context.Context, chatID int64, msgID int, text string, markup any) error {
	payload := map[string]any{
		"chat_id":    chatID,
		"message_id": msgID,
		"text":       text,
	}
	if markup != nil {
		payload["reply_markup"] = markup
	}
	return b.callAPI(ctx, "editMessageText", payload, nil)
}

func (b *Bot) answerCallback(ctx context.Context, callbackID, text string) {
	_ = b.callAPI(ctx, "answerCallbackQuery", map[string]any{
		"callback_query_id": callbackID,
		"text":              text,
	}, nil)
}

func kindLabelFa(kind string) string {
	switch kind {
	case "series":
		return "📺 سریال"
	case "music":
		return "🎵 موزیک"
	case "book":
		return "📚 کتاب"
	default:
		return "🎬 فیلم"
	}
}

func confirmCardText(sub Submission) string {
	posterStatus := "ندارد (پیش‌فرض)"
	if strings.HasPrefix(sub.AdminNote, "/api/v1/uploads/") || strings.HasPrefix(sub.AdminNote, "http://") || strings.HasPrefix(sub.AdminNote, "https://") {
		posterStatus = "تنظیم شده ✅"
	}
	desc := strings.TrimSpace(sub.Caption)
	if len([]rune(desc)) > 180 {
		desc = string([]rune(desc)[:180]) + "..."
	}
	if desc == "" {
		desc = "—"
	}
	return fmt.Sprintf(
		"📥 محتوای جدید دریافت شد!\nآیا از انتشار این محتوا روی سایت و اپلیکیشن اطمینان دارید؟\n\n"+
			"🆔 شناسه: #%d\n"+
			"📌 عنوان: %s\n"+
			"📂 نوع محتوا: %s\n"+
			"🖼 پوستر: %s\n"+
			"📝 توضیحات: %s",
		sub.ID, sub.Title, kindLabelFa(sub.Kind), posterStatus, desc,
	)
}

func confirmCardKeyboard(subID uint) map[string]any {
	return map[string]any{
		"inline_keyboard": [][]map[string]any{
			{
				{"text": "✅ تأیید و انتشار", "callback_data": fmt.Sprintf("pub:%d", subID)},
				{"text": "❌ لغو و حذف", "callback_data": fmt.Sprintf("del:%d", subID)},
			},
			{
				{"text": "✏️ ویرایش عنوان", "callback_data": fmt.Sprintf("edt_title:%d", subID)},
				{"text": "🖼 تغییر پوستر", "callback_data": fmt.Sprintf("edt_poster:%d", subID)},
			},
			{
				{"text": "📝 ویرایش توضیحات", "callback_data": fmt.Sprintf("edt_desc:%d", subID)},
				{"text": "📂 تغییر نوع", "callback_data": fmt.Sprintf("edt_kind:%d", subID)},
			},
		},
	}
}

func kindPickerKeyboard(subID uint) map[string]any {
	return map[string]any{
		"inline_keyboard": [][]map[string]any{
			{
				{"text": "🎬 فیلم", "callback_data": fmt.Sprintf("set_kind:%d:movie", subID)},
				{"text": "📺 سریال", "callback_data": fmt.Sprintf("set_kind:%d:series", subID)},
			},
			{
				{"text": "🎵 موزیک", "callback_data": fmt.Sprintf("set_kind:%d:music", subID)},
				{"text": "📚 کتاب", "callback_data": fmt.Sprintf("set_kind:%d:book", subID)},
			},
			{
				{"text": "🔙 بازگشت", "callback_data": fmt.Sprintf("back:%d", subID)},
			},
		},
	}
}

func (b *Bot) notifyAdminsForConfirm(ctx context.Context, sub Submission) {
	text := confirmCardText(sub)
	kb := confirmCardKeyboard(sub.ID)
	for adminID := range b.cfg.AdminIDs {
		_ = b.sendMessageWithMarkup(ctx, adminID, text, kb)
	}
}

func (b *Bot) Run(ctx context.Context) {
	if b.cfg.Token == "" {
		log.Println("Telegram archive bot disabled")
		return
	}

	log.Println("Telegram archive bot started (interactive confirm/edit for movies, series, books & music)")

	var offset int

	for {
		if ctx.Err() != nil {
			return
		}

		var updates []Update

		err := b.callAPI(ctx, "getUpdates", map[string]any{
			"offset":          offset,
			"timeout":         int(b.cfg.PollTimeout.Seconds()),
			"allowed_updates": []string{"message", "channel_post", "callback_query"},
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

			if update.CallbackQuery != nil {
				b.handleCallbackQuery(ctx, update.CallbackQuery)
				continue
			}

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

func detectKindAndTitle(msg *Message, fileType, fileName, caption string) (string, string) {
	title, kind := ParseTitleAndKind(caption)
	if fileName != "" && title == "بدون عنوان" {
		title, kind = ParseTitleAndKind(fileName)
	}
	if msg.Audio != nil && strings.TrimSpace(msg.Audio.Title) != "" && (title == "بدون عنوان" || title == "") {
		if strings.TrimSpace(msg.Audio.Performer) != "" {
			title = strings.TrimSpace(msg.Audio.Performer) + " - " + strings.TrimSpace(msg.Audio.Title)
		} else {
			title = strings.TrimSpace(msg.Audio.Title)
		}
	}

	ext := strings.ToLower(filepath.Ext(fileName))
	lowCap := strings.ToLower(caption)
	switch {
	case fileType == "audio" || fileType == "voice" || ext == ".mp3" || ext == ".m4a" || ext == ".ogg" || ext == ".wav" || ext == ".flac" || strings.Contains(lowCap, "موزیک:") || strings.Contains(lowCap, "آهنگ:"):
		kind = "music"
	case ext == ".pdf" || ext == ".epub" || strings.Contains(lowCap, "کتاب:"):
		kind = "book"
	}
	return title, kind
}

func (b *Bot) handleChannelPost(ctx context.Context, msg *Message) {
	var ch TelegramChannel
	if err := b.db.Where("chat_id = ? AND is_active = ?", msg.Chat.ID, true).First(&ch).Error; err != nil {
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

	title, kind := detectKindAndTitle(msg, fileType, fileName, caption)

	// Always save as pending first and ask admin for confirmation/editing!
	submission := Submission{
		TelegramChatID: msg.Chat.ID,
		TelegramMsgID:  msg.MessageID,
		TelegramUserID: msg.From.ID,
		Kind:           kind,
		Title:          title,
		Caption:        caption,
		TelegramFileID: fileID,
		FileType:       fileType,
		Status:         "pending",
	}

	if err := b.db.Create(&submission).Error; err != nil {
		if !strings.Contains(strings.ToLower(err.Error()), "duplicate") {
			log.Printf("failed to save channel post submission: %v", err)
		}
		return
	}

	streamPath := fmt.Sprintf("/api/v1/telegram/stream/%d", submission.ID)
	_ = b.db.Model(&submission).Update("source_url", streamPath).Error
	submission.SourceURL = streamPath

	b.notifyAdminsForConfirm(ctx, submission)
}

func (b *Bot) handleCallbackQuery(ctx context.Context, cq *CallbackQuery) {
	userID := cq.From.ID
	if !b.cfg.AdminIDs[userID] {
		b.answerCallback(ctx, cq.ID, "⛔ دسترسی ندارید")
		return
	}

	parts := strings.Split(cq.Data, ":")
	if len(parts) < 2 {
		b.answerCallback(ctx, cq.ID, "دستور نامعتبر")
		return
	}
	action := parts[0]
	subID64, err := strconv.ParseUint(parts[1], 10, 64)
	if err != nil || subID64 == 0 {
		b.answerCallback(ctx, cq.ID, "شناسه نامعتبر")
		return
	}
	subID := uint(subID64)

	var sub Submission
	if err := b.db.First(&sub, subID).Error; err != nil {
		b.answerCallback(ctx, cq.ID, "محتوا یافت نشد")
		return
	}

	chatID := userID
	msgID := 0
	if cq.Message != nil {
		chatID = cq.Message.Chat.ID
		msgID = cq.Message.MessageID
	}

	switch action {
	case "pub":
		b.clearEditState(userID)
		if err := b.publishSubmission(ctx, &sub); err != nil {
			b.answerCallback(ctx, cq.ID, "خطا در انتشار")
			return
		}
		b.answerCallback(ctx, cq.ID, "✅ منتشر شد!")
		doneText := fmt.Sprintf(
			"✅ با موفقیت روی سایت و اپلیکیشن منتشر شد!\n\n🆔 شناسه: #%d\n📌 عنوان: %s\n📂 بخش: %s",
			sub.ID, sub.Title, kindLabelFa(sub.Kind),
		)
		if msgID > 0 {
			_ = b.editMessageText(ctx, chatID, msgID, doneText, nil)
		}

	case "del":
		b.clearEditState(userID)
		_ = b.db.Delete(&Submission{}, subID).Error
		b.answerCallback(ctx, cq.ID, "🗑 حذف شد")
		if msgID > 0 {
			_ = b.editMessageText(ctx, chatID, msgID, fmt.Sprintf("❌ محتوای #%d (%s) لغو و حذف شد.", sub.ID, sub.Title), nil)
		}

	case "edt_title":
		b.setEditState(userID, editState{SubID: subID, Field: "title"})
		b.answerCallback(ctx, cq.ID, "عنوان جدید را بفرستید")
		_ = b.sendMessage(ctx, chatID, fmt.Sprintf("✏️ عنوان جدید برای #%d (%s) را ارسال کنید:", sub.ID, sub.Title))

	case "edt_desc":
		b.setEditState(userID, editState{SubID: subID, Field: "desc"})
		b.answerCallback(ctx, cq.ID, "توضیحات جدید را بفرستید")
		_ = b.sendMessage(ctx, chatID, fmt.Sprintf("📝 توضیحات جدید (یا نام خواننده/نویسنده) برای #%d را ارسال کنید:", sub.ID))

	case "edt_poster":
		b.setEditState(userID, editState{SubID: subID, Field: "poster"})
		b.answerCallback(ctx, cq.ID, "عکس پوستر را بفرستید")
		_ = b.sendMessage(ctx, chatID, fmt.Sprintf("🖼 عکس پوستر برای #%d را بفرستید (یا لینک مستقیم عکس را ارسال کنید):", sub.ID))

	case "edt_kind":
		b.answerCallback(ctx, cq.ID, "نوع محتوا را انتخاب کنید")
		if msgID > 0 {
			_ = b.editMessageText(ctx, chatID, msgID, fmt.Sprintf("📂 نوع محتوا برای #%d (%s) را انتخاب کنید:", sub.ID, sub.Title), kindPickerKeyboard(subID))
		}

	case "set_kind":
		if len(parts) < 3 {
			return
		}
		newKind := parts[2]
		if newKind != "movie" && newKind != "series" && newKind != "music" && newKind != "book" {
			return
		}
		_ = b.db.Model(&sub).Update("kind", newKind).Error
		sub.Kind = newKind
		b.answerCallback(ctx, cq.ID, "نوع تغییر کرد ✅")
		if msgID > 0 {
			_ = b.editMessageText(ctx, chatID, msgID, confirmCardText(sub), confirmCardKeyboard(sub.ID))
		}

	case "back":
		b.answerCallback(ctx, cq.ID, "")
		if msgID > 0 {
			_ = b.editMessageText(ctx, chatID, msgID, confirmCardText(sub), confirmCardKeyboard(sub.ID))
		}
	}
}

func (b *Bot) publishSubmission(_ context.Context, sub *Submission) error {
	streamPath := fmt.Sprintf("/api/v1/telegram/stream/%d", sub.ID)
	if err := b.db.Model(sub).Updates(map[string]any{
		"status":     "approved",
		"source_url": streamPath,
	}).Error; err != nil {
		return err
	}
	sub.Status = "approved"
	sub.SourceURL = streamPath

	posterURL := ""
	if strings.HasPrefix(sub.AdminNote, "/api/v1/uploads/") || strings.HasPrefix(sub.AdminNote, "http://") || strings.HasPrefix(sub.AdminNote, "https://") {
		posterURL = sub.AdminNote
	}

	switch sub.Kind {
	case "music":
		artist := "Gate Play"
		title := sub.Title
		if parts := strings.SplitN(sub.Title, " - ", 2); len(parts) == 2 {
			artist = strings.TrimSpace(parts[0])
			title = strings.TrimSpace(parts[1])
		}
		track := library.MusicTrack{
			Title:       title,
			Artist:      artist,
			Category:    "پاپ",
			CoverURL:    posterURL,
			AudioURL:    streamPath,
			IsPublished: true,
		}
		return b.db.Create(&track).Error

	case "book":
		author := "ناشر گیت"
		desc := strings.TrimSpace(sub.Caption)
		book := library.Book{
			Title:       sub.Title,
			Author:      author,
			Category:    "رمان",
			Description: desc,
			CoverURL:    posterURL,
			FileURL:     streamPath,
			Rating:      4.8,
			IsPublished: true,
		}
		return b.db.Create(&book).Error
	}

	return nil
}

func (b *Bot) setEditState(userID int64, st editState) {
	b.editMu.Lock()
	b.editState[userID] = st
	b.editMu.Unlock()
}

func (b *Bot) getEditState(userID int64) (editState, bool) {
	b.editMu.Lock()
	st, ok := b.editState[userID]
	b.editMu.Unlock()
	return st, ok
}

func (b *Bot) clearEditState(userID int64) {
	b.editMu.Lock()
	delete(b.editState, userID)
	b.editMu.Unlock()
}

func (b *Bot) downloadTelegramPhotoToUploads(ctx context.Context, fileID string) (string, error) {
	var tgFile struct {
		FilePath string `json:"file_path"`
	}
	if err := b.callAPI(ctx, "getFile", map[string]any{"file_id": fileID}, &tgFile); err != nil || tgFile.FilePath == "" {
		return "", fmt.Errorf("getFile failed")
	}

	uploadDir := strings.TrimSpace(os.Getenv("UPLOAD_DIR"))
	if uploadDir == "" {
		uploadDir = "/app/uploads"
	}
	coversDir := filepath.Join(uploadDir, "covers")
	if err := os.MkdirAll(coversDir, 0o755); err != nil {
		return "", err
	}

	var rnd [12]byte
	_, _ = rand.Read(rnd[:])
	ext := strings.ToLower(filepath.Ext(tgFile.FilePath))
	if ext == "" {
		ext = ".jpg"
	}
	outName := "tg_" + hex.EncodeToString(rnd[:]) + ext
	outPath := filepath.Join(coversDir, outName)

	var src io.ReadCloser
	if strings.HasPrefix(tgFile.FilePath, "/") {
		clean := filepath.Clean(tgFile.FilePath)
		if !strings.HasPrefix(clean, "/var/lib/telegram-bot-api/") {
			return "", fmt.Errorf("invalid local path")
		}
		f, err := os.Open(clean)
		if err != nil {
			return "", err
		}
		src = f
	} else {
		fileURL := fmt.Sprintf("%s/file/bot%s/%s", b.cfg.APIBaseURL, b.cfg.Token, tgFile.FilePath)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, fileURL, nil)
		if err != nil {
			return "", err
		}
		resp, err := b.client.Do(req)
		if err != nil {
			return "", err
		}
		src = resp.Body
	}
	defer src.Close()

	dst, err := os.Create(outPath)
	if err != nil {
		return "", err
	}
	defer dst.Close()
	if _, err := io.Copy(dst, io.LimitReader(src, 15<<20)); err != nil {
		return "", err
	}

	return "/api/v1/uploads/covers/" + outName, nil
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
		b.clearEditState(userID)
		_ = b.sendMessage(ctx, chatID,
			"🎬 ربات هوشمند آرشیو ابری گیت (Gate Play)\n\n"+
				"هر فیلم، سریال، موزیک یا کتاب (PDF/EPUB) را در کانال @gate_play یا همین‌جا فوروارد کنید.\n"+
				"ربات قبل از انتشار از شما تأیید می‌گیرد و می‌توانید عنوان، پوستر، توضیحات و نوع محتوا را ویرایش کنید.",
		)
		return
	}

	// Handle active edit state (title / desc / poster)
	if st, editing := b.getEditState(userID); editing {
		var sub Submission
		if err := b.db.First(&sub, st.SubID).Error; err != nil {
			b.clearEditState(userID)
			_ = b.sendMessage(ctx, chatID, "محتوای مورد نظر یافت نشد.")
			return
		}

		switch st.Field {
		case "title":
			if text == "" {
				_ = b.sendMessage(ctx, chatID, "لطفاً عنوان متنی ارسال کنید.")
				return
			}
			_ = b.db.Model(&sub).Update("title", text).Error
			sub.Title = text
			b.clearEditState(userID)
			_ = b.sendMessageWithMarkup(ctx, chatID, "✅ عنوان به‌روزرسانی شد!\n\n"+confirmCardText(sub), confirmCardKeyboard(sub.ID))
			return

		case "desc":
			if text == "" {
				_ = b.sendMessage(ctx, chatID, "لطفاً متن توضیحات را ارسال کنید.")
				return
			}
			_ = b.db.Model(&sub).Update("caption", text).Error
			sub.Caption = text
			b.clearEditState(userID)
			_ = b.sendMessageWithMarkup(ctx, chatID, "✅ توضیحات به‌روزرسانی شد!\n\n"+confirmCardText(sub), confirmCardKeyboard(sub.ID))
			return

		case "poster":
			var posterURL string
			if len(msg.Photo) > 0 {
				photoID := msg.Photo[len(msg.Photo)-1].FileID
				u, err := b.downloadTelegramPhotoToUploads(ctx, photoID)
				if err != nil {
					_ = b.sendMessage(ctx, chatID, "❌ خطا در ذخیره عکس پوستر. دوباره امتحان کنید یا لینک عکس بفرستید.")
					return
				}
				posterURL = u
			} else if strings.HasPrefix(text, "http://") || strings.HasPrefix(text, "https://") {
				posterURL = text
			} else {
				_ = b.sendMessage(ctx, chatID, "لطفاً یک عکس پوستر یا لینک مستقیم عکس ارسال کنید.")
				return
			}
			_ = b.db.Model(&sub).Update("admin_note", posterURL).Error
			sub.AdminNote = posterURL
			b.clearEditState(userID)
			_ = b.sendMessageWithMarkup(ctx, chatID, "✅ پوستر جدید ذخیره شد!\n\n"+confirmCardText(sub), confirmCardKeyboard(sub.ID))
			return
		}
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

	title, kind := detectKindAndTitle(msg, fileType, fileName, caption)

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
		submission.SourceURL = streamPath
	}

	_ = b.sendMessageWithMarkup(ctx, chatID, confirmCardText(submission), confirmCardKeyboard(submission.ID))
}

func extractFile(msg *Message) (string, string, string) {
	if msg.Video != nil {
		return msg.Video.FileID, "video", msg.Video.FileName
	}

	if msg.Audio != nil {
		return msg.Audio.FileID, "audio", msg.Audio.FileName
	}

	if msg.Voice != nil {
		return msg.Voice.FileID, "voice", "voice.ogg"
	}

	if msg.Document != nil {
		return msg.Document.FileID, "document", msg.Document.FileName
	}

	if msg.Animation != nil {
		return msg.Animation.FileID, "animation", msg.Animation.FileName
	}

	if len(msg.Photo) > 0 {
		return msg.Photo[len(msg.Photo)-1].FileID, "photo", "photo.jpg"
	}

	return "", "", ""
}
