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
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm"
	"movie-platform/modules/library"
)

type editState struct {
	SubID uint
	Field string // "title", "desc", "poster", "episode"
}

var (
	reSeasonEpEN   = regexp.MustCompile(`(?i)s(\d{1,2})\s*e(\d{1,3})`)
	reEpisodeFa    = regexp.MustCompile(`(?:قسمت|اپیزود|part|ep|e)\s*[:#\-]?\s*(\d{1,3})`)
	reSeasonFa     = regexp.MustCompile(`(?:فصل|season|s)\s*[:#\-]?\s*(\d{1,2})`)
	reStripEp      = regexp.MustCompile(`(?i)(?:فصل\s*\d+|قسمت\s*\d+|اپیزود\s*\d+|s\d{1,2}\s*e\d{1,3}|ep\.?\s*\d+|season\s*\d+|episode\s*\d+)`)
	reForeignURL   = regexp.MustCompile(`(?i)(?:https?://\S+|www\.\S+|(?:t\.me|telegram\.me|instagram\.com|youtube\.com|youtu\.be)/\S+)`)
	reForeignTag   = regexp.MustCompile(`@[A-Za-z0-9_]{3,}`)
	reMultiBlankLn = regexp.MustCompile(`\n{3,}`)
	rePromoLine    = regexp.MustCompile(`(?i)(کانال\s*تلگرام|انتشار\s*شده\s*از\s*کانال|عضویت\s*در\s*کانال|سینما\s*شب|^\s*#?فیلم[_\s]ممنوعه\s*$)`)
	reHashtagWord  = regexp.MustCompile(`#([\p{L}\p{N}_]+)`)
)

func isEmojiOrNoiseRune(r rune) bool {
	if r == '\u0640' || r == '\uFE0E' || r == '\uFE0F' || r == '\u200D' ||
		(r >= 0x2066 && r <= 0x2069) || (r >= 0x202A && r <= 0x202E) ||
		r == '\u200E' || r == '\u200F' {
		return true
	}
	if (r >= 0x1F1E0 && r <= 0x1FAFF) ||
		(r >= 0x2600 && r <= 0x27BF) ||
		(r >= 0x2300 && r <= 0x23FF) ||
		(r >= 0x2B00 && r <= 0x2BFF) ||
		(r >= 0x25AA && r <= 0x25FE) ||
		r == 0x203C || r == 0x2049 || r == 0x2122 || r == 0x2139 ||
		(r >= 0x2194 && r <= 0x21AA) {
		return true
	}
	return false
}

// stripEmojis removes all Unicode emojis, pictographs, variation selectors, bidi isolates, and kashida.
func stripEmojis(raw string) string {
	if raw == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(raw))
	for _, r := range raw {
		if isEmojiOrNoiseRune(r) {
			continue
		}
		if r == '\u00A0' {
			b.WriteRune(' ')
			continue
		}
		b.WriteRune(r)
	}
	s := strings.ReplaceAll(b.String(), "**", "")
	return s
}

// stripForeignLinks removes external URLs, @handles, emojis, hashtags, and Telegram promo lines for sleek formatting.
func stripForeignLinks(raw string) string {
	s := stripEmojis(raw)
	s = reForeignURL.ReplaceAllString(s, "")
	s = reForeignTag.ReplaceAllString(s, "")
	lines := strings.Split(s, "\n")
	cleaned := make([]string, 0, len(lines))
	seen := make(map[string]bool, len(lines))
	for _, ln := range lines {
		ln = reHashtagWord.ReplaceAllStringFunc(ln, func(m string) string {
			return strings.ReplaceAll(strings.TrimPrefix(m, "#"), "_", " ")
		})
		ln = strings.ReplaceAll(ln, "_", " ")
		t := strings.Join(strings.Fields(ln), " ")
		t = strings.Trim(t, " \t|-–—•·:")
		if t == "" || rePromoLine.MatchString(t) {
			continue
		}
		if seen[t] {
			continue
		}
		seen[t] = true
		cleaned = append(cleaned, t)
	}
	res := strings.Join(cleaned, "\n")
	res = reMultiBlankLn.ReplaceAllString(res, "\n\n")
	return strings.TrimSpace(res)
}

func parseSeriesMeta(title, caption string) (seriesKey string, season int, episode int) {
	season = 1
	episode = 0
	combined := title + " " + caption
	if m := reSeasonEpEN.FindStringSubmatch(combined); len(m) == 3 {
		if s, err := strconv.Atoi(m[1]); err == nil && s > 0 {
			season = s
		}
		if e, err := strconv.Atoi(m[2]); err == nil && e > 0 {
			episode = e
		}
	} else {
		if m := reSeasonFa.FindStringSubmatch(combined); len(m) == 2 {
			if s, err := strconv.Atoi(m[1]); err == nil && s > 0 {
				season = s
			}
		}
		if m := reEpisodeFa.FindStringSubmatch(combined); len(m) == 2 {
			if e, err := strconv.Atoi(m[1]); err == nil && e > 0 {
				episode = e
			}
		}
	}
	clean := reStripEp.ReplaceAllString(title, "")
	clean = strings.Trim(clean, " -–—|:،,.\t\n")
	clean = strings.Join(strings.Fields(clean), " ")
	if clean == "" {
		clean = strings.TrimSpace(title)
	}
	return clean, season, episode
}

type pendingPosterDraft struct {
	PosterURL string
	Title     string
	Caption   string
	Kind      string
	CreatedAt time.Time
}

type groupAdminEntry struct {
	ok        bool
	expiresAt time.Time
}

type threadCtxKey struct{}

func withThreadID(ctx context.Context, msg *Message) context.Context {
	if msg != nil && msg.MessageThreadID > 1 {
		return context.WithValue(ctx, threadCtxKey{}, msg.MessageThreadID)
	}
	return ctx
}

func threadIDFromCtx(ctx context.Context) int {
	if v, ok := ctx.Value(threadCtxKey{}).(int); ok && v > 0 {
		return v
	}
	return 0
}

func topicKey(chatID int64, threadID int) string {
	if threadID > 0 {
		return fmt.Sprintf("%d:%d", chatID, threadID)
	}
	return strconv.FormatInt(chatID, 10)
}

type Bot struct {
	db     *gorm.DB
	cfg    Config
	client *http.Client

	editMu    sync.Mutex
	editState map[string]editState

	draftMu sync.Mutex
	drafts  map[string]*pendingPosterDraft

	settingsMu sync.RWMutex
	settings   BotSettings

	modeMu      sync.Mutex
	uploadModes map[string]*uploadSession

	groupAdminMu    sync.Mutex
	groupAdminCache map[string]groupAdminEntry
}

func newTelegramHTTPClient(timeout time.Duration) *http.Client {
	respHeaderTimeout := 30 * time.Second
	if timeout == 0 {
		// Streaming & large-file getFile (>20MB..2GB) may take >30s before first response header.
		respHeaderTimeout = 0
	}
	transport := &http.Transport{
		DialContext:           (&net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		TLSHandshakeTimeout:   15 * time.Second,
		ResponseHeaderTimeout: respHeaderTimeout,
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
		db:              db,
		cfg:             cfg,
		client:          newTelegramHTTPClient(40 * time.Second),
		editState:       make(map[string]editState),
		drafts:          make(map[string]*pendingPosterDraft),
		settings:        loadBotSettings(),
		uploadModes:     make(map[string]*uploadSession),
		groupAdminCache: make(map[string]groupAdminEntry),
	}
}

func isGroupChat(chatType string) bool {
	return chatType == "group" || chatType == "supergroup"
}

// normalizeBotCommand strips "@BotUsername" suffix used in Telegram groups (e.g. "/upload@mybot" -> "/upload").
func normalizeBotCommand(text string) string {
	t := strings.TrimSpace(text)
	if !strings.HasPrefix(t, "/") {
		return ""
	}
	first := strings.Fields(t)[0]
	if idx := strings.Index(first, "@"); idx > 0 {
		first = first[:idx]
	}
	return strings.ToLower(first)
}

// isAuthorizedInChat returns true if userID is a main bot admin, a Sub-Admin (شبه ادمین), OR an administrator/creator of the Telegram group.
func (b *Bot) isAuthorizedInChat(ctx context.Context, chatID int64, chatType string, userID int64) bool {
	if b.isAdmin(userID) || b.isSubAdmin(userID) {
		return true
	}
	if !isGroupChat(chatType) {
		return false
	}
	// Official Telegram Anonymous Group Admin bot ID
	if userID == 1087968824 {
		return true
	}
	if userID <= 0 || chatID == 0 {
		return false
	}

	key := fmt.Sprintf("%d:%d", chatID, userID)
	now := time.Now()
	b.groupAdminMu.Lock()
	if entry, ok := b.groupAdminCache[key]; ok && now.Before(entry.expiresAt) {
		b.groupAdminMu.Unlock()
		return entry.ok
	}
	b.groupAdminMu.Unlock()

	var member struct {
		Status string `json:"status"`
	}
	isAdm := false
	if err := b.callAPI(ctx, "getChatMember", map[string]any{
		"chat_id": chatID,
		"user_id": userID,
	}, &member); err == nil {
		isAdm = member.Status == "creator" || member.Status == "administrator"
	}

	b.groupAdminMu.Lock()
	if b.groupAdminCache == nil {
		b.groupAdminCache = make(map[string]groupAdminEntry)
	}
	b.groupAdminCache[key] = groupAdminEntry{
		ok:        isAdm,
		expiresAt: now.Add(5 * time.Minute),
	}
	b.groupAdminMu.Unlock()
	return isAdm
}

func (b *Bot) setPosterDraft(ctx context.Context, chatID int64, d *pendingPosterDraft) {
	b.draftMu.Lock()
	defer b.draftMu.Unlock()
	if b.drafts == nil {
		b.drafts = make(map[string]*pendingPosterDraft)
	}
	b.drafts[topicKey(chatID, threadIDFromCtx(ctx))] = d
}

// consumePosterDraft returns the recent poster draft for chatID/topic without deleting it immediately,
// so forwarding [Poster -> 1080p -> 720p -> 480p] back-to-back attaches the exact same poster & clean title
// to ALL qualities of the movie (expires after 2 minutes or when a new poster arrives).
func (b *Bot) consumePosterDraft(ctx context.Context, chatID int64) *pendingPosterDraft {
	b.draftMu.Lock()
	defer b.draftMu.Unlock()
	key := topicKey(chatID, threadIDFromCtx(ctx))
	d, ok := b.drafts[key]
	if !ok || d == nil {
		return nil
	}
	if time.Since(d.CreatedAt) > 2*time.Minute {
		delete(b.drafts, key)
		return nil
	}
	cp := *d
	return &cp
}

func isTeaserOrTrailer(title, caption, fileName string) bool {
	low := strings.ToLower(title + " " + caption + " " + fileName)
	return strings.Contains(low, "تیزر") ||
		strings.Contains(low, "تيزر") ||
		strings.Contains(low, "تریلر") ||
		strings.Contains(low, "تريلر") ||
		strings.Contains(low, "پیش‌نمایش") ||
		strings.Contains(low, "پیش نمایش") ||
		strings.Contains(low, "trailer") ||
		strings.Contains(low, "teaser")
}

func applyPosterDraft(sub *Submission, draft *pendingPosterDraft) bool {
	if draft == nil {
		return false
	}
	if draft.PosterURL != "" {
		sub.AdminNote = draft.PosterURL
	}
	if draft.Title != "" && draft.Title != "بدون عنوان" {
		sub.Title = truncateRunes(draft.Title, 240)
	}
	if draft.Caption != "" {
		if sub.Caption == "" {
			sub.Caption = draft.Caption
		} else if !strings.Contains(draft.Caption, sub.Caption) {
			sub.Caption = draft.Caption + "\n\n" + sub.Caption
		}
	}
	// Preserve music/book if the media file itself is audio/pdf; otherwise adopt draft kind (e.g. series/movie)
	if sub.Kind != "music" && sub.Kind != "book" && draft.Kind != "" {
		if sub.Kind == "series" || draft.Kind == "series" {
			sub.Kind = "series"
		} else {
			sub.Kind = truncateRunes(draft.Kind, 20)
		}
	}
	return true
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
	MessageID       int  `json:"message_id"`
	MessageThreadID int  `json:"message_thread_id"`
	IsTopicMessage  bool `json:"is_topic_message"`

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

	ForwardOrigin        json.RawMessage `json:"forward_origin"`
	ForwardFromMessageID int             `json:"forward_from_message_id"`
	ForwardFromChat      *struct {
		ID       int64  `json:"id"`
		Title    string `json:"title"`
		Username string `json:"username"`
		Type     string `json:"type"`
	} `json:"forward_from_chat"`
}

func extractForwardedChannel(msg *Message) (chatID int64, title, username string, fwdMsgID int, ok bool) {
	if msg == nil {
		return 0, "", "", 0, false
	}
	if len(msg.ForwardOrigin) > 0 {
		var origin struct {
			Type      string `json:"type"`
			MessageID int    `json:"message_id"`
			Chat      struct {
				ID       int64  `json:"id"`
				Title    string `json:"title"`
				Username string `json:"username"`
				Type     string `json:"type"`
			} `json:"chat"`
		}
		if err := json.Unmarshal(msg.ForwardOrigin, &origin); err == nil && origin.Chat.ID != 0 {
			return origin.Chat.ID, strings.TrimSpace(origin.Chat.Title), strings.TrimSpace(origin.Chat.Username), origin.MessageID, true
		}
	}
	if msg.ForwardFromChat != nil && msg.ForwardFromChat.ID != 0 {
		return msg.ForwardFromChat.ID, strings.TrimSpace(msg.ForwardFromChat.Title), strings.TrimSpace(msg.ForwardFromChat.Username), msg.ForwardFromMessageID, true
	}
	return 0, "", "", 0, false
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
	payload := map[string]any{
		"chat_id": chatID,
		"text":    text,
	}
	tid := 0
	if chatID < 0 {
		tid = threadIDFromCtx(ctx)
		if tid > 0 {
			payload["message_thread_id"] = tid
		}
	}
	err := b.callAPI(ctx, "sendMessage", payload, nil)
	if err != nil && tid > 0 {
		log.Printf("telegram sendMessage in thread %d failed (%v), retrying without thread_id", tid, err)
		delete(payload, "message_thread_id")
		err = b.callAPI(ctx, "sendMessage", payload, nil)
	}
	if err != nil {
		log.Printf("telegram sendMessage to %d failed: %v", chatID, err)
	}
	return err
}

func (b *Bot) sendMessageWithMarkup(ctx context.Context, chatID int64, text string, markup any) error {
	payload := map[string]any{
		"chat_id":      chatID,
		"text":         text,
		"reply_markup": markup,
	}
	tid := 0
	if chatID < 0 {
		tid = threadIDFromCtx(ctx)
		if tid > 0 {
			payload["message_thread_id"] = tid
		}
	}
	err := b.callAPI(ctx, "sendMessage", payload, nil)
	if err != nil && tid > 0 {
		log.Printf("telegram sendMessageWithMarkup in thread %d failed (%v), retrying without thread_id", tid, err)
		delete(payload, "message_thread_id")
		err = b.callAPI(ctx, "sendMessage", payload, nil)
	}
	if err != nil {
		log.Printf("telegram sendMessageWithMarkup to %d failed: %v", chatID, err)
	}
	return err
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
	seriesLine := ""
	if sub.Kind == "series" {
		sk := strings.TrimSpace(sub.SeriesKey)
		if sk == "" {
			sk = sub.Title
		}
		sNum := sub.SeasonNumber
		if sNum <= 0 {
			sNum = 1
		}
		eNum := sub.EpisodeNumber
		if eNum <= 0 {
			eNum = 1
		}
		seriesLine = fmt.Sprintf("📺 سریال: %s (فصل %d، قسمت %d)\n", sk, sNum, eNum)
	}
	statusLabel := "⏳ در انتظار تأیید (pending)"
	switch strings.ToLower(strings.TrimSpace(sub.Status)) {
	case "approved":
		statusLabel = "✅ منتشر شده (approved)"
	case "rejected":
		statusLabel = "❌ رد شده (rejected)"
	}
	return fmt.Sprintf(
		"📥 محتوای جدید دریافت شد!\nآیا از انتشار این محتوا روی سایت و اپلیکیشن اطمینان دارید؟\n\n"+
			"🆔 شناسه: #%d\n"+
			"📊 وضعیت: %s\n"+
			"📌 عنوان: %s\n"+
			"📂 نوع محتوا: %s\n"+
			"%s"+
			"🖼 پوستر: %s\n"+
			"📝 توضیحات: %s",
		sub.ID, statusLabel, sub.Title, kindLabelFa(sub.Kind), seriesLine, posterStatus, desc,
	)
}

func confirmCardKeyboard(subID uint, kind string) map[string]any {
	rows := [][]map[string]any{
		{
			{"text": "✅ تأیید و انتشار", "callback_data": fmt.Sprintf("pub:%d", subID)},
			{"text": "❌ لغو و حذف", "callback_data": fmt.Sprintf("del:%d", subID)},
		},
		{
			{"text": "✅ تأیید همگانی (همه در انتظارها)", "callback_data": "pub_all"},
		},
		{
			{"text": "✏️ ویرایش عنوان", "callback_data": fmt.Sprintf("edt_title:%d", subID)},
			{"text": "🖼 تغییر پوستر", "callback_data": fmt.Sprintf("edt_poster:%d", subID)},
		},
		{
			{"text": "📝 ویرایش توضیحات", "callback_data": fmt.Sprintf("edt_desc:%d", subID)},
			{"text": "📂 تغییر نوع", "callback_data": fmt.Sprintf("edt_kind:%d", subID)},
		},
	}
	if kind == "series" {
		rows = append(rows, []map[string]any{
			{"text": "🔢 انتخاب سریال / شماره قسمت", "callback_data": fmt.Sprintf("edt_ep:%d", subID)},
		})
	}
	return map[string]any{"inline_keyboard": rows}
}

type existingSeriesSummary struct {
	SampleID   uint
	SeriesKey  string
	MaxSeason  int
	MaxEpisode int
	Poster     string
}

func (b *Bot) listExistingSeries(excludeSubID uint) []existingSeriesSummary {
	var subs []Submission
	_ = b.db.Where("kind = ? AND series_key <> '' AND id <> ? AND status IN ?", "series", excludeSubID, []string{"approved", "pending"}).
		Order("id DESC").
		Limit(200).
		Find(&subs).Error

	byKey := make(map[string]*existingSeriesSummary)
	var order []string
	for _, s := range subs {
		key := strings.TrimSpace(s.SeriesKey)
		if key == "" {
			continue
		}
		entry, ok := byKey[key]
		if !ok {
			entry = &existingSeriesSummary{
				SampleID:   s.ID,
				SeriesKey:  key,
				MaxSeason:  s.SeasonNumber,
				MaxEpisode: s.EpisodeNumber,
				Poster:     resolvePosterFromNote(s.AdminNote),
			}
			byKey[key] = entry
			order = append(order, key)
		} else {
			if s.SeasonNumber > entry.MaxSeason || (s.SeasonNumber == entry.MaxSeason && s.EpisodeNumber > entry.MaxEpisode) {
				entry.MaxSeason = s.SeasonNumber
				entry.MaxEpisode = s.EpisodeNumber
			}
			if entry.Poster == "" {
				entry.Poster = resolvePosterFromNote(s.AdminNote)
			}
		}
	}
	out := make([]existingSeriesSummary, 0, len(order))
	for _, k := range order {
		if len(out) >= 6 {
			break
		}
		out = append(out, *byKey[k])
	}
	return out
}

func (b *Bot) seriesPickerKeyboard(subID uint) (string, map[string]any) {
	existing := b.listExistingSeries(subID)
	rows := make([][]map[string]any, 0, len(existing)+3)
	for _, s := range existing {
		nextEp := s.MaxEpisode + 1
		if nextEp <= 0 {
			nextEp = 1
		}
		sec := s.MaxSeason
		if sec <= 0 {
			sec = 1
		}
		rows = append(rows, []map[string]any{
			{
				"text":          fmt.Sprintf("📺 %s ← افزودن به فصل %d قسمت %d", s.SeriesKey, sec, nextEp),
				"callback_data": fmt.Sprintf("attach_s:%d:%d", subID, s.SampleID),
			},
		})
	}
	rows = append(rows,
		[]map[string]any{
			{"text": "🔢 وارد کردن دستی شماره قسمت", "callback_data": fmt.Sprintf("manual_ep:%d", subID)},
		},
		[]map[string]any{
			{"text": "➕ سریال جدید (فصل ۱ قسمت ۱)", "callback_data": fmt.Sprintf("new_s:%d", subID)},
			{"text": "🔙 بازگشت", "callback_data": fmt.Sprintf("back:%d", subID)},
		},
	)

	prompt := "📺 این ویدیو به کدام سریال و کدام قسمت اضافه شود؟\n(اگر قبلاً قسمت‌های قبلی آن را فرستاده‌اید، از لیست زیر انتخاب کنید تا خودکار قسمت بعدی ثبت شود:)"
	return prompt, map[string]any{"inline_keyboard": rows}
}

func truncateRunes(s string, max int) string {
	s = strings.TrimSpace(s)
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return strings.TrimSpace(string(r[:max]))
}

func (b *Bot) autoFillSeriesInfo(sub *Submission) {
	if sub.Kind != "series" {
		return
	}
	sk, sNum, eNum := parseSeriesMeta(sub.Title, sub.Caption)
	if sk == "" {
		sk = sub.Title
	}
	sk = truncateRunes(sk, 190)
	// Check if a series with a matching name already exists in DB
	existing := b.listExistingSeries(sub.ID)
	for _, ex := range existing {
		if strings.EqualFold(ex.SeriesKey, sk) || strings.Contains(strings.ToLower(sk), strings.ToLower(ex.SeriesKey)) || strings.Contains(strings.ToLower(ex.SeriesKey), strings.ToLower(sk)) {
			sk = ex.SeriesKey
			if sNum <= 1 && ex.MaxSeason > 1 {
				sNum = ex.MaxSeason
			}
			if eNum <= 0 {
				eNum = ex.MaxEpisode + 1
			}
			if resolvePosterFromNote(sub.AdminNote) == "" && ex.Poster != "" {
				sub.AdminNote = ex.Poster
			}
			break
		}
	}
	if sNum <= 0 {
		sNum = 1
	}
	if eNum <= 0 {
		eNum = 1
	}
	sub.SeriesKey = truncateRunes(sk, 190)
	sub.SeasonNumber = sNum
	sub.EpisodeNumber = eNum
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
	b.notifyAdminsForConfirmFromGroup(ctx, sub, "", "")
}

func (b *Bot) notifyAdminsForConfirmFromGroup(ctx context.Context, sub Submission, groupTitle, groupCat string) {
	header := ""
	if strings.TrimSpace(groupTitle) != "" {
		catNote := ""
		if groupCat != "" {
			catNote = " (" + groupCategoryLabelFa(groupCat) + ")"
		}
		header = fmt.Sprintf("📍 ارسال‌شده از گروه «%s»%s\n\n", strings.TrimSpace(groupTitle), catNote)
	}
	text := header + confirmCardText(sub)
	kb := confirmCardKeyboard(sub.ID, sub.Kind)
	for _, adminID := range b.allAdminIDs() {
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
	cleanCap := stripForeignLinks(caption)
	title, kind := ParseTitleAndKind(cleanCap)
	if fileName != "" && title == "بدون عنوان" {
		title, kind = ParseTitleAndKind(stripForeignLinks(fileName))
	}
	title = stripForeignLinks(title)
	if title == "" {
		title = "بدون عنوان"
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
	title = truncateRunes(title, 240)
	return title, kind
}

func (b *Bot) handleChannelPost(ctx context.Context, msg *Message) {
	var ch TelegramChannel
	if err := b.db.Where("chat_id = ? AND is_active = ?", msg.Chat.ID, true).First(&ch).Error; err != nil {
		return
	}

	fileID, fileType, fileName := extractFile(msg)
	caption := stripForeignLinks(strings.TrimSpace(msg.Caption))
	if caption == "" {
		caption = stripForeignLinks(strings.TrimSpace(msg.Text))
	}

	// Step 1: Photo/Text post in channel -> buffer as poster + description for the upcoming video post
	if fileID == "" || fileType == "photo" {
		var posterURL string
		if len(msg.Photo) > 0 {
			photoID := msg.Photo[len(msg.Photo)-1].FileID
			if u, err := b.downloadTelegramPhotoToUploads(ctx, photoID); err == nil {
				posterURL = u
			}
		}
		if posterURL == "" && caption == "" {
			return
		}
		t, k := detectKindAndTitle(msg, "", "", caption)
		b.setPosterDraft(ctx, msg.Chat.ID, &pendingPosterDraft{
			PosterURL: posterURL,
			Title:     t,
			Caption:   caption,
			Kind:      k,
			CreatedAt: time.Now(),
		})
		return
	}

	title, kind := detectKindAndTitle(msg, fileType, fileName, caption)

	// Always save as pending first and ask admin for confirmation/editing!
	submission := Submission{
		TelegramChatID: msg.Chat.ID,
		TelegramMsgID:  msg.MessageID,
		TelegramUserID: msg.From.ID,
		Kind:           truncateRunes(kind, 20),
		Title:          truncateRunes(title, 240),
		Caption:        caption,
		TelegramFileID: truncateRunes(fileID, 990),
		FileType:       truncateRunes(fileType, 48),
		Status:         "pending",
	}
	// Step 2: Auto-pair with buffered poster & description from Message 1
	applyPosterDraft(&submission, b.consumePosterDraft(ctx, msg.Chat.ID))
	b.autoFillSeriesInfo(&submission)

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
	chatID := userID
	chatType := "private"
	if cq.Message != nil {
		ctx = withThreadID(ctx, cq.Message)
		chatID = cq.Message.Chat.ID
		chatType = cq.Message.Chat.Type
	}
	if !b.isAuthorizedInChat(ctx, chatID, chatType, userID) {
		b.answerCallback(ctx, cq.ID, "⛔ فقط ادمین‌ها دسترسی دارند")
		return
	}

	if cq.Data == "pub_all" {
		if !b.isAdmin(userID) {
			b.answerCallback(ctx, cq.ID, "⛔ تأیید همگانی فقط توسط مدیر اصلی انجام می‌شود")
			return
		}
		var pending []Submission
		if err := b.db.Where("status = ?", "pending").Order("id ASC").Find(&pending).Error; err != nil {
			b.answerCallback(ctx, cq.ID, "خطا در خواندن لیست در انتظار")
			return
		}
		if len(pending) == 0 {
			b.answerCallback(ctx, cq.ID, "هیچ محتوای در انتظار تاییدی وجود ندارد")
			return
		}
		published := 0
		for i := range pending {
			if err := b.publishSubmission(ctx, &pending[i]); err == nil {
				published++
			}
		}
		b.answerCallback(ctx, cq.ID, fmt.Sprintf("✅ %d مورد منتشر شد!", published))
		doneMsg := fmt.Sprintf(
			"✅ تأیید همگانی انجام شد!\n\nتعداد %d محتوای در انتظار تایید، همگی با موفقیت روی سایت و اپلیکیشن منتشر شدند.",
			published,
		)
		if cq.Message != nil && cq.Message.MessageID > 0 {
			_ = b.editMessageText(ctx, chatID, cq.Message.MessageID, doneMsg, nil)
		} else {
			_ = b.sendMessage(ctx, chatID, doneMsg)
		}
		return
	}

	parts := strings.Split(cq.Data, ":")
	if len(parts) < 2 {
		b.answerCallback(ctx, cq.ID, "دستور نامعتبر")
		return
	}
	action := parts[0]
	if action == "cfg" {
		if !b.isAdmin(userID) {
			b.answerCallback(ctx, cq.ID, "⛔ تنظیمات ربات فقط در اختیار مدیر اصلی است")
			return
		}
		b.handleSettingsCallback(ctx, cq, parts[1])
		return
	}
	if action == "grp" {
		b.handleGroupBindCallback(ctx, cq, parts[1])
		return
	}
	if action == "mode" {
		b.handleModeCallback(ctx, cq, parts)
		return
	}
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

	msgID := 0
	if cq.Message != nil {
		msgID = cq.Message.MessageID
	}

	switch action {
	case "pub":
		if !b.isAdmin(userID) {
			b.answerCallback(ctx, cq.ID, "⛔ تایید نهایی و انتشار فقط توسط مدیر اصلی انجام می‌شود")
			return
		}
		b.clearEditState(chatID, userID)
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
		if !b.isAdmin(userID) {
			b.answerCallback(ctx, cq.ID, "⛔ حذف محتوا فقط توسط مدیر اصلی انجام می‌شود")
			return
		}
		b.clearEditState(chatID, userID)
		_ = b.db.Delete(&Submission{}, subID).Error
		b.answerCallback(ctx, cq.ID, "🗑 حذف شد")
		if msgID > 0 {
			_ = b.editMessageText(ctx, chatID, msgID, fmt.Sprintf("❌ محتوای #%d (%s) لغو و حذف شد.", sub.ID, sub.Title), nil)
		}

	case "edt_title":
		b.setEditState(chatID, userID, editState{SubID: subID, Field: "title"})
		b.answerCallback(ctx, cq.ID, "عنوان جدید را بفرستید")
		_ = b.sendMessage(ctx, chatID, fmt.Sprintf("✏️ عنوان جدید برای #%d (%s) را ارسال کنید:", sub.ID, sub.Title))

	case "edt_desc":
		b.setEditState(chatID, userID, editState{SubID: subID, Field: "desc"})
		b.answerCallback(ctx, cq.ID, "توضیحات جدید را بفرستید")
		_ = b.sendMessage(ctx, chatID, fmt.Sprintf("📝 توضیحات جدید (یا نام خواننده/نویسنده) برای #%d را ارسال کنید:", sub.ID))

	case "edt_poster":
		b.setEditState(chatID, userID, editState{SubID: subID, Field: "poster"})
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
		sub.Kind = newKind
		updates := map[string]any{"kind": newKind}
		if newKind == "series" {
			b.autoFillSeriesInfo(&sub)
			updates["series_key"] = sub.SeriesKey
			updates["season_number"] = sub.SeasonNumber
			updates["episode_number"] = sub.EpisodeNumber
			if sub.AdminNote != "" {
				updates["admin_note"] = sub.AdminNote
			}
		}
		_ = b.db.Model(&sub).Updates(updates).Error
		b.answerCallback(ctx, cq.ID, "نوع تغییر کرد ✅")
		if msgID > 0 {
			if newKind == "series" {
				prompt, kb := b.seriesPickerKeyboard(sub.ID)
				_ = b.editMessageText(ctx, chatID, msgID, prompt, kb)
			} else {
				_ = b.editMessageText(ctx, chatID, msgID, confirmCardText(sub), confirmCardKeyboard(sub.ID, sub.Kind))
			}
		}

	case "edt_ep":
		b.answerCallback(ctx, cq.ID, "سریال و قسمت را انتخاب کنید")
		if msgID > 0 {
			prompt, kb := b.seriesPickerKeyboard(sub.ID)
			_ = b.editMessageText(ctx, chatID, msgID, prompt, kb)
		}

	case "attach_s":
		if len(parts) < 3 {
			return
		}
		sampleID64, err := strconv.ParseUint(parts[2], 10, 64)
		if err != nil || sampleID64 == 0 {
			return
		}
		var sample Submission
		if err := b.db.First(&sample, uint(sampleID64)).Error; err != nil || strings.TrimSpace(sample.SeriesKey) == "" {
			b.answerCallback(ctx, cq.ID, "سریال یافت نشد")
			return
		}
		// Find highest season/episode for this series_key
		var latest Submission
		_ = b.db.Where("kind = ? AND series_key = ? AND id <> ?", "series", sample.SeriesKey, sub.ID).
			Order("season_number DESC, episode_number DESC").
			First(&latest).Error
		sNum := latest.SeasonNumber
		if sNum <= 0 {
			sNum = 1
		}
		eNum := latest.EpisodeNumber + 1
		if eNum <= 0 {
			eNum = 1
		}
		updates := map[string]any{
			"kind":           "series",
			"series_key":     sample.SeriesKey,
			"season_number":  sNum,
			"episode_number": eNum,
			"title":          fmt.Sprintf("%s - فصل %d قسمت %d", sample.SeriesKey, sNum, eNum),
		}
		if resolvePosterFromNote(sub.AdminNote) == "" {
			if p := resolvePosterFromNote(sample.AdminNote); p != "" {
				updates["admin_note"] = p
				sub.AdminNote = p
			}
		}
		_ = b.db.Model(&sub).Updates(updates).Error
		sub.Kind = "series"
		sub.SeriesKey = sample.SeriesKey
		sub.SeasonNumber = sNum
		sub.EpisodeNumber = eNum
		sub.Title = updates["title"].(string)
		b.answerCallback(ctx, cq.ID, fmt.Sprintf("به قسمت %d اضافه شد ✅", eNum))
		if msgID > 0 {
			_ = b.editMessageText(ctx, chatID, msgID, confirmCardText(sub), confirmCardKeyboard(sub.ID, sub.Kind))
		}

	case "new_s":
		sk, _, _ := parseSeriesMeta(sub.Title, sub.Caption)
		if sk == "" {
			sk = sub.Title
		}
		updates := map[string]any{
			"kind":           "series",
			"series_key":     sk,
			"season_number":  1,
			"episode_number": 1,
		}
		_ = b.db.Model(&sub).Updates(updates).Error
		sub.Kind = "series"
		sub.SeriesKey = sk
		sub.SeasonNumber = 1
		sub.EpisodeNumber = 1
		b.answerCallback(ctx, cq.ID, "سریال جدید (قسمت ۱) ثبت شد ✅")
		if msgID > 0 {
			_ = b.editMessageText(ctx, chatID, msgID, confirmCardText(sub), confirmCardKeyboard(sub.ID, sub.Kind))
		}

	case "manual_ep":
		b.setEditState(chatID, userID, editState{SubID: subID, Field: "episode"})
		b.answerCallback(ctx, cq.ID, "شماره قسمت را بفرستید")
		_ = b.sendMessage(ctx, chatID, fmt.Sprintf("🔢 شماره قسمت را بفرستید (مثلاً: 3 یا فصل 1 قسمت 3 یا 2-5) برای #%d:", sub.ID))

	case "back":
		b.answerCallback(ctx, cq.ID, "")
		if msgID > 0 {
			_ = b.editMessageText(ctx, chatID, msgID, confirmCardText(sub), confirmCardKeyboard(sub.ID, sub.Kind))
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

func (b *Bot) setEditState(chatID, userID int64, st editState) {
	b.editMu.Lock()
	if b.editState == nil {
		b.editState = make(map[string]editState)
	}
	b.editState[chatUserKey(chatID, userID)] = st
	b.editMu.Unlock()
}

func (b *Bot) getEditState(chatID, userID int64) (editState, bool) {
	b.editMu.Lock()
	st, ok := b.editState[chatUserKey(chatID, userID)]
	b.editMu.Unlock()
	return st, ok
}

func (b *Bot) clearEditState(chatID, userID int64) {
	b.editMu.Lock()
	delete(b.editState, chatUserKey(chatID, userID))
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
	ctx = withThreadID(ctx, msg)
	userID := msg.From.ID
	chatID := msg.Chat.ID
	isGroup := isGroupChat(msg.Chat.Type)

	if !b.isAuthorizedInChat(ctx, chatID, msg.Chat.Type, userID) {
		if !isGroup {
			_ = b.sendMessage(ctx, chatID, "⛔ دسترسی ندارید.")
		}
		return
	}

	text := strings.TrimSpace(msg.Text)
	cmd := normalizeBotCommand(text)
	groupCat := ""
	if isGroup {
		groupCat = b.resolveGroupCategory(chatID, threadIDFromCtx(ctx), msg.Chat.Title)
	}

	if cmd == "/pending" {
		if !b.isAdmin(userID) {
			_ = b.sendMessage(ctx, chatID, "⛔ مشاهده و تأیید لیست در انتظار فقط برای مدیر اصلی است.")
			return
		}
		b.sendPendingList(ctx, chatID)
		return
	}

	if cmd == "/start" || cmd == "/help" {
		b.clearEditState(chatID, userID)
		s := b.getSettings()
		extra := ""
		if isGroup {
			extra = fmt.Sprintf("\n\n📍 وضعیت این گروه: %s\n(برای تغییر نوع گروه، مدیر اصلی می‌تواند دستور /bind را ارسال کند.)", groupCategoryLabelFa(groupCat))
		}
		_ = b.sendMessageWithMarkup(ctx, chatID, s.WelcomeText+extra, uploadModePickerKeyboard())
		return
	}

	if cmd == "/bind" || cmd == "/setgroup" {
		if !isGroup {
			_ = b.sendMessage(ctx, chatID, "این دستور مخصوص گروه‌هاست؛ آن را داخل گروه فیلم، سریال یا انیمه ارسال کنید.")
			return
		}
		if !b.isAdmin(userID) {
			return
		}
		b.clearEditState(chatID, userID)
		curLabel := groupCategoryLabelFa(groupCat)
		_ = b.sendMessageWithMarkup(
			ctx,
			chatID,
			fmt.Sprintf("🏷 تنظیم نوع این گروه («%s»)\nوضعیت فعلی: %s\n\nنوع محتوای این گروه را انتخاب کنید:", msg.Chat.Title, curLabel),
			groupBindKeyboard(),
		)
		return
	}

	if cmd == "/upload" || cmd == "/mode" || cmd == "/new" {
		b.clearEditState(chatID, userID)
		_ = b.sendMessageWithMarkup(ctx, chatID, "📤 ابتدا نوع محتوایی که می‌خواهید ارسال کنید را انتخاب کنید:", uploadModePickerKeyboard())
		return
	}

	if cmd == "/done" || cmd == "/cancel" {
		b.clearEditState(chatID, userID)
		b.setUploadSession(chatID, userID, nil)
		_ = b.sendMessageWithMarkup(ctx, chatID, "✅ حالت ارسال دسته‌ای بسته شد.", uploadModePickerKeyboard())
		return
	}

	if cmd == "/register" || cmd == "/addchannel" {
		if !b.isAdmin(userID) {
			if !isGroup {
				_ = b.sendMessage(ctx, chatID, "⛔ ثبت کانال فقط در اختیار مدیر اصلی است.")
			}
			return
		}
		b.setEditState(chatID, userID, editState{SubID: 0, Field: "register_channel"})
		_ = b.sendMessage(
			ctx,
			chatID,
			"📡 ثبت خودکار کانال خصوصی یا عمومی\n\n"+
				"کافی است همین الان **یک پست (ویدیو، عکس یا پیام)** از کانال مورد نظر را به اینجا فوروارد کنید.\n"+
				"ربات به‌صورت خودکار آیدی عددی کانال (`-100...`) را می‌خواند، کانال را در پنل ادمین ثبت می‌کند و استخراج ویدیوها را شروع می‌کند:",
		)
		return
	}

	if cmd == "/settings" || cmd == "/customize" || cmd == "/config" {
		if !b.isAdmin(userID) {
			if !isGroup {
				_ = b.sendMessage(ctx, chatID, "⛔ تنظیمات ربات فقط در اختیار مدیر اصلی است.")
			}
			return
		}
		b.clearEditState(chatID, userID)
		_ = b.sendMessageWithMarkup(ctx, chatID, b.settingsCardText(), b.settingsCardKeyboard())
		return
	}

	// Handle active edit state (bot settings, register channel, custom group bind, batch series/anime name, or submission title / desc / poster / episode)
	if st, editing := b.getEditState(chatID, userID); editing {
		if st.Field == "register_channel" {
			chID, chTitle, chUser, fwdMsgID, ok := extractForwardedChannel(msg)
			if !ok || chID == 0 {
				_ = b.sendMessage(ctx, chatID, "❌ این پیام از یک کانال فوروارد نشده است.\nلطفاً یک پست را مستقیماً از داخل کانال خصوصی یا عمومی فوروارد کنید (یا /cancel بزنید).")
				return
			}
			if chTitle == "" {
				if chUser != "" {
					chTitle = "@" + chUser
				} else {
					chTitle = fmt.Sprintf("کانال %d", chID)
				}
			}
			b.clearEditState(chatID, userID)

			var ch TelegramChannel
			err := b.db.Where("chat_id = ?", chID).First(&ch).Error
			if err != nil {
				ch = TelegramChannel{
					ChatID:      chID,
					Username:    chUser,
					Title:       truncateRunes(chTitle, 180),
					AutoPublish: true,
					IsActive:    true,
				}
				if createErr := b.db.Create(&ch).Error; createErr != nil {
					_ = b.sendMessage(ctx, chatID, "❌ خطا در ذخیره کانال در دیتابیس.")
					return
				}
			} else {
				_ = b.db.Model(&ch).Updates(map[string]any{
					"title":     truncateRunes(chTitle, 180),
					"username":  chUser,
					"is_active": true,
				}).Error
				ch.Title = truncateRunes(chTitle, 180)
				ch.Username = chUser
				ch.IsActive = true
			}

			kindTag := "خصوصی"
			if chUser != "" {
				kindTag = "@" + chUser
			}
			_ = b.sendMessage(
				ctx,
				chatID,
				fmt.Sprintf(
					"✅ کانال «%s» (%s) با آیدی `%d` در پنل ادمین ثبت شد!\n\n⏳ در حال اسکن و استخراج ویدیوهای کانال از طریق ربات (از پیام #%d به قبل)...",
					ch.Title, kindTag, ch.ChatID, fwdMsgID,
				),
			)

			replyCtx := withThreadID(context.Background(), msg)
			go func(targetCh TelegramChannel, startMsgID int, replyChatID int64) {
				bgCtx, cancel := context.WithTimeout(replyCtx, 3*time.Minute)
				defer cancel()
				h := NewHandler(b.db, b.cfg)
				rep, _ := h.extractChannelVideosWithOpts(bgCtx, &targetCh, syncOptions{
					FromMsgID: startMsgID,
					Limit:     200,
				})
				summary := rep.Message
				if summary == "" {
					summary = fmt.Sprintf("استخراج کانال «%s» انجام شد: %d ویدیو ثبت شد.", targetCh.Title, rep.Extracted)
				}
				_ = b.sendMessage(bgCtx, replyChatID, fmt.Sprintf("📡 نتیجه استخراج کانال «%s»:\n%s", targetCh.Title, summary))
			}(ch, fwdMsgID, chatID)
			return
		}
		if st.Field == "grp_custom_bind" {
			customName := strings.TrimSpace(stripForeignLinks(text))
			if customName == "" {
				_ = b.sendMessage(ctx, chatID, "لطفاً نام معتبر برای دسته‌بندی این تاپیک/گروه ارسال کنید.")
				return
			}
			customName = truncateRunes(customName, 60)
			bindKey := topicKey(chatID, threadIDFromCtx(ctx))
			b.updateSettings(func(s *BotSettings) {
				if s.GroupBindings == nil {
					s.GroupBindings = make(map[string]string)
				}
				s.GroupBindings[bindKey] = "custom:" + customName
			})
			b.clearEditState(chatID, userID)
			_ = b.sendMessage(
				ctx,
				chatID,
				fmt.Sprintf(
					"✅ این تاپیک/گروه با موفقیت روی دسته‌بندی دلخواه «%s» تنظیم شد!\n\n"+
						"از این پس هر محتوایی که در این بخش ارسال شود با تگ «%s» ثبت شده و برای تایید نهایی به پی‌وی مدیر اصلی ارسال می‌شود.",
					customName, customName,
				),
			)
			return
		}
		if st.Field == "mode_series_name" || st.Field == "mode_anime_name" {
			seriesName := cleanMovieTitle(text)
			if seriesName == "" || seriesName == "بدون عنوان" {
				_ = b.sendMessage(ctx, chatID, "لطفاً نام معتبر را ارسال کنید.")
				return
			}
			seriesName = truncateRunes(seriesName, 180)
			isAnime := st.Field == "mode_anime_name" || groupCat == "anime"
			b.clearEditState(chatID, userID)
			b.setUploadSession(chatID, userID, &uploadSession{
				Kind:           "series",
				IsAnime:        isAnime,
				SeriesKey:      seriesName,
				Season:         1,
				CurrentEpisode: 0,
				NextEpisode:    1,
				AgeRating:      "16+",
			})
			label := "سریال"
			if isAnime {
				label = "انیمه"
			}
			_ = b.sendMessageWithMarkup(
				ctx,
				chatID,
				fmt.Sprintf(
					"📺 نام %s «%s» ثبت شد!\n\n🔞 حالا رده سنی را انتخاب کنید:",
					label, seriesName,
				),
				ageRatingPickerKeyboard(),
			)
			return
		}
		if strings.HasPrefix(st.Field, "cfg_") {
			switch st.Field {
			case "cfg_welcome":
				if text == "" {
					_ = b.sendMessage(ctx, chatID, "لطفاً متن جدید را ارسال کنید.")
					return
				}
				b.updateSettings(func(s *BotSettings) { s.WelcomeText = text })
				b.clearEditState(chatID, userID)
				_ = b.sendMessageWithMarkup(ctx, chatID, "✅ پیام خوش‌آمدگویی ذخیره شد!\n\n"+b.settingsCardText(), b.settingsCardKeyboard())
				return
			case "cfg_footer":
				val := text
				if val == "حذف" || strings.EqualFold(val, "none") || val == "-" {
					val = ""
				}
				b.updateSettings(func(s *BotSettings) { s.CaptionFooter = val })
				b.clearEditState(chatID, userID)
				_ = b.sendMessageWithMarkup(ctx, chatID, "✅ امضای توضیحات ذخیره شد!\n\n"+b.settingsCardText(), b.settingsCardKeyboard())
				return
			case "cfg_add_admin":
				newID, err := strconv.ParseInt(strings.TrimSpace(text), 10, 64)
				if err != nil || newID <= 0 {
					_ = b.sendMessage(ctx, chatID, "لطفاً یک آیدی عددی معتبر ارسال کنید (مثلاً 5511971794).")
					return
				}
				b.updateSettings(func(s *BotSettings) {
					for _, ex := range s.ExtraAdminIDs {
						if ex == newID {
							return
						}
					}
					s.ExtraAdminIDs = append(s.ExtraAdminIDs, newID)
				})
				b.clearEditState(chatID, userID)
				_ = b.sendMessageWithMarkup(ctx, chatID, fmt.Sprintf("✅ ادمین %d اضافه شد!\n\n", newID)+b.settingsCardText(), b.settingsCardKeyboard())
				return
			case "cfg_rem_admin":
				remID, err := strconv.ParseInt(strings.TrimSpace(text), 10, 64)
				if err != nil || remID <= 0 {
					_ = b.sendMessage(ctx, chatID, "لطفاً یک آیدی عددی معتبر ارسال کنید.")
					return
				}
				b.updateSettings(func(s *BotSettings) {
					kept := make([]int64, 0, len(s.ExtraAdminIDs))
					for _, ex := range s.ExtraAdminIDs {
						if ex != remID {
							kept = append(kept, ex)
						}
					}
					s.ExtraAdminIDs = kept
				})
				b.clearEditState(chatID, userID)
				_ = b.sendMessageWithMarkup(ctx, chatID, fmt.Sprintf("✅ ادمین %d از لیست اضافه حذف شد.\n\n", remID)+b.settingsCardText(), b.settingsCardKeyboard())
				return
			case "cfg_add_subadmin":
				newID, err := strconv.ParseInt(strings.TrimSpace(text), 10, 64)
				if err != nil || newID <= 0 {
					_ = b.sendMessage(ctx, chatID, "لطفاً یک آیدی عددی معتبر ارسال کنید.")
					return
				}
				b.updateSettings(func(s *BotSettings) {
					for _, ex := range s.SubAdminIDs {
						if ex == newID {
							return
						}
					}
					s.SubAdminIDs = append(s.SubAdminIDs, newID)
				})
				b.clearEditState(chatID, userID)
				_ = b.sendMessageWithMarkup(ctx, chatID, fmt.Sprintf("✅ شبه‌ادمین %d اضافه شد! (فقط دسترسی آپلود دارد؛ تایید نهایی با شماست)\n\n", newID)+b.settingsCardText(), b.settingsCardKeyboard())
				return
			case "cfg_rem_subadmin":
				remID, err := strconv.ParseInt(strings.TrimSpace(text), 10, 64)
				if err != nil || remID <= 0 {
					_ = b.sendMessage(ctx, chatID, "لطفاً یک آیدی عددی معتبر ارسال کنید.")
					return
				}
				b.updateSettings(func(s *BotSettings) {
					kept := make([]int64, 0, len(s.SubAdminIDs))
					for _, ex := range s.SubAdminIDs {
						if ex != remID {
							kept = append(kept, ex)
						}
					}
					s.SubAdminIDs = kept
				})
				b.clearEditState(chatID, userID)
				_ = b.sendMessageWithMarkup(ctx, chatID, fmt.Sprintf("✅ شبه‌ادمین %d حذف شد.\n\n", remID)+b.settingsCardText(), b.settingsCardKeyboard())
				return
			}
		}

		var sub Submission
		if err := b.db.First(&sub, st.SubID).Error; err != nil {
			b.clearEditState(chatID, userID)
			_ = b.sendMessage(ctx, chatID, "محتوای مورد نظر یافت نشد.")
			return
		}

		switch st.Field {
		case "title":
			if text == "" {
				_ = b.sendMessage(ctx, chatID, "لطفاً عنوان متنی ارسال کنید.")
				return
			}
			updates := map[string]any{"title": text}
			sub.Title = text
			if sub.Kind == "series" {
				sk, _, _ := parseSeriesMeta(text, "")
				if sk != "" {
					updates["series_key"] = sk
					sub.SeriesKey = sk
				}
			}
			_ = b.db.Model(&sub).Updates(updates).Error
			b.clearEditState(chatID, userID)
			_ = b.sendMessageWithMarkup(ctx, chatID, "✅ عنوان به‌روزرسانی شد!\n\n"+confirmCardText(sub), confirmCardKeyboard(sub.ID, sub.Kind))
			return

		case "desc":
			if text == "" {
				_ = b.sendMessage(ctx, chatID, "لطفاً متن توضیحات را ارسال کنید.")
				return
			}
			_ = b.db.Model(&sub).Update("caption", text).Error
			sub.Caption = text
			b.clearEditState(chatID, userID)
			_ = b.sendMessageWithMarkup(ctx, chatID, "✅ توضیحات به‌روزرسانی شد!\n\n"+confirmCardText(sub), confirmCardKeyboard(sub.ID, sub.Kind))
			return

		case "episode":
			sNum := sub.SeasonNumber
			if sNum <= 0 {
				sNum = 1
			}
			eNum := 0
			cleanText := strings.TrimSpace(text)
			if n, err := strconv.Atoi(cleanText); err == nil && n > 0 {
				eNum = n
			} else if pair := strings.Split(cleanText, "-"); len(pair) == 2 {
				if s, err1 := strconv.Atoi(strings.TrimSpace(pair[0])); err1 == nil && s > 0 {
					if e, err2 := strconv.Atoi(strings.TrimSpace(pair[1])); err2 == nil && e > 0 {
						sNum, eNum = s, e
					}
				}
			} else {
				_, ps, pe := parseSeriesMeta("", cleanText)
				if pe > 0 {
					sNum, eNum = ps, pe
				}
			}
			if eNum <= 0 {
				_ = b.sendMessage(ctx, chatID, "لطفاً یک عدد معتبر (مثلاً 3 یا 1-3) ارسال کنید.")
				return
			}
			sk := strings.TrimSpace(sub.SeriesKey)
			if sk == "" {
				sk = sub.Title
			}
			newTitle := fmt.Sprintf("%s - فصل %d قسمت %d", sk, sNum, eNum)
			_ = b.db.Model(&sub).Updates(map[string]any{
				"kind":           "series",
				"series_key":     sk,
				"season_number":  sNum,
				"episode_number": eNum,
				"title":          newTitle,
			}).Error
			sub.Kind = "series"
			sub.SeriesKey = sk
			sub.SeasonNumber = sNum
			sub.EpisodeNumber = eNum
			sub.Title = newTitle
			b.clearEditState(chatID, userID)
			_ = b.sendMessageWithMarkup(ctx, chatID, fmt.Sprintf("✅ فصل %d، قسمت %d ثبت شد!\n\n", sNum, eNum)+confirmCardText(sub), confirmCardKeyboard(sub.ID, sub.Kind))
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
			b.clearEditState(chatID, userID)
			_ = b.sendMessageWithMarkup(ctx, chatID, "✅ پوستر جدید ذخیره شد!\n\n"+confirmCardText(sub), confirmCardKeyboard(sub.ID, sub.Kind))
			return
		}
	}

	fileID, fileType, fileName := extractFile(msg)

	if fileID == "" && text == "" && msg.Caption == "" {
		if !isGroup {
			_ = b.sendMessage(ctx, chatID, "پیام قابل ثبت نیست.")
		}
		return
	}

	// In groups, ignore normal text chatter from admins so everyday conversation never triggers poster buffering.
	// Admins can send/forward a Photo (poster+caption), Video, Audio, Document, or use /upload commands.
	if isGroup && fileID == "" {
		return
	}

	// Auto-skip teaser/trailer clips so they don't pollute the archive or override the movie's poster draft!
	if fileID != "" && fileType != "photo" && isTeaserOrTrailer(fileName, msg.Caption, text) {
		return
	}

	caption := stripForeignLinks(strings.TrimSpace(msg.Caption))
	if caption == "" {
		caption = stripForeignLinks(text)
	}

	activeMode := b.getUploadSession(chatID, userID)

	// Step 1: Photo (poster) or text-only info message -> attach to active Series/Anime batch OR buffer for Message 2
	if fileID == "" || fileType == "photo" {
		var posterURL string
		if len(msg.Photo) > 0 {
			photoID := msg.Photo[len(msg.Photo)-1].FileID
			if u, err := b.downloadTelegramPhotoToUploads(ctx, photoID); err == nil {
				posterURL = u
			}
		}
		if activeMode != nil && activeMode.Kind == "series" && activeMode.SeriesKey != "" {
			b.updateUploadSession(chatID, userID, func(s *uploadSession) {
				if posterURL != "" {
					s.PosterURL = posterURL
				}
				if caption != "" {
					s.Caption = caption
				}
			})
			_ = b.sendMessageWithMarkup(
				ctx,
				chatID,
				fmt.Sprintf("🖼 پوستر و توضیحات برای تمام قسمت‌های «%s» ثبت شد!\n\n📤 حالا قسمت‌ها را پشت سر هم فوروارد کنید.", activeMode.SeriesKey),
				activeBatchKeyboard("series"),
			)
			return
		}
		t, k := detectKindAndTitle(msg, "", "", caption)
		if activeMode != nil && activeMode.Kind != "" {
			k = activeMode.Kind
		} else if groupCat != "" {
			switch groupCat {
			case "anime", "series":
				k = "series"
			case "movie", "music", "book":
				k = groupCat
			}
		}
		b.setPosterDraft(ctx, chatID, &pendingPosterDraft{
			PosterURL: posterURL,
			Title:     t,
			Caption:   caption,
			Kind:      k,
			CreatedAt: time.Now(),
		})
		if isGroup || !b.isAdmin(userID) {
			return
		}
		posterNote := "🖼 پوستر و توضیحات"
		if posterURL == "" {
			posterNote = "📝 عنوان و توضیحات"
		}
		_ = b.sendMessage(
			ctx,
			chatID,
			fmt.Sprintf("%s «%s» دریافت شد!\n\n📤 حالا پیام دوم (فایل) را فوروارد کنید تا خودکار به هم متصل شوند.", posterNote, t),
		)
		return
	}

	botCfg := b.getSettings()
	title, kind := detectKindAndTitle(msg, fileType, fileName, caption)
	isAnimeUpload := groupCat == "anime" || (activeMode != nil && activeMode.IsAnime)
	if activeMode != nil && activeMode.Kind != "" {
		kind = activeMode.Kind
	} else if groupCat != "" {
		switch groupCat {
		case "anime":
			_, _, epCheck := parseSeriesMeta(fileName+" "+title, caption)
			if epCheck > 0 || kind == "series" {
				kind = "series"
			} else {
				kind = "series"
			}
		case "series":
			kind = "series"
		case "movie":
			kind = "movie"
		case "music", "book":
			kind = groupCat
		}
	} else if kind == "movie" && botCfg.DefaultKind != "" && botCfg.DefaultKind != "movie" {
		kind = botCfg.DefaultKind
	}

	customTag := ""
	if strings.HasPrefix(groupCat, "custom:") {
		customTag = strings.TrimSpace(strings.TrimPrefix(groupCat, "custom:"))
	}

	ensureAnimeTag := func(c string) string {
		tag := ""
		if isAnimeUpload {
			tag = "انیمه"
		} else if customTag != "" {
			tag = customTag
		}
		if tag == "" {
			return c
		}
		if strings.Contains(c, tag) {
			return c
		}
		if strings.TrimSpace(c) == "" {
			return "ژانر: " + tag
		}
		return "ژانر: " + tag + "\n" + c
	}

	// Fast Batch Series/Anime Mode: automatically unify every forwarded episode under activeMode.SeriesKey with multi-quality & age rating!
	if activeMode != nil && activeMode.Kind == "series" && activeMode.SeriesKey != "" {
		_, parsedSeason, parsedEp := parseSeriesMeta(fileName+" "+title, caption)
		sNum := activeMode.Season
		if parsedSeason > 0 {
			sNum = parsedSeason
		}
		eNum := activeMode.NextEpisode
		if activeMode.SameEpisode && activeMode.CurrentEpisode > 0 {
			eNum = activeMode.CurrentEpisode
		} else if parsedEp > 0 {
			eNum = parsedEp
		}
		if eNum <= 0 {
			eNum = 1
		}
		quality := detectQuality(fileName + " " + title + " " + caption)
		ageRating := normalizeAgeRating(activeMode.AgeRating)
		epCaption := activeMode.Caption
		if epCaption == "" {
			epCaption = caption
		}
		epCaption = ensureAnimeTag(epCaption)
		isOwner := b.isAdmin(userID)
		batchStatus := "pending"
		if isOwner && !isGroup {
			batchStatus = "approved"
		}
		submission := Submission{
			TelegramChatID: chatID,
			TelegramMsgID:  msg.MessageID,
			TelegramUserID: userID,
			Kind:           "series",
			SeriesKey:      truncateRunes(activeMode.SeriesKey, 190),
			SeasonNumber:   sNum,
			EpisodeNumber:  eNum,
			Quality:        quality,
			AgeRating:      ageRating,
			Title:          truncateRunes(fmt.Sprintf("%s - فصل %d قسمت %d", activeMode.SeriesKey, sNum, eNum), 240),
			Caption:        epCaption,
			AdminNote:      activeMode.PosterURL,
			TelegramFileID: truncateRunes(fileID, 990),
			FileType:       truncateRunes(fileType, 48),
			IsFeatured:     isOwner && !isGroup && botCfg.AutoFeatured,
			Status:         batchStatus,
		}
		if err := b.db.Create(&submission).Error; err != nil {
			if strings.Contains(strings.ToLower(err.Error()), "duplicate") {
				_ = b.sendMessage(ctx, chatID, "این فایل قبلاً ثبت شده است.")
				return
			}
			log.Printf("failed to save batch episode: %v", err)
			_ = b.sendMessage(ctx, chatID, "خطا در ذخیره قسمت.")
			return
		}
		streamPath := fmt.Sprintf("/api/v1/telegram/stream/%d", submission.ID)
		_ = b.db.Model(&submission).Update("source_url", streamPath).Error
		submission.SourceURL = streamPath
		b.updateUploadSession(chatID, userID, func(s *uploadSession) {
			s.Season = sNum
			s.CurrentEpisode = eNum
			s.NextEpisode = eNum + 1
			s.SameEpisode = false
			s.Count++
		})
		if batchStatus == "approved" {
			_ = b.sendMessageWithMarkup(
				ctx,
				chatID,
				fmt.Sprintf(
					"✅ قسمت %d از فصل %d «%s» ثبت و منتشر شد!\n🎞 کیفیت: %s  |  🔞 رده سنی: %s  |  🆔 #%d",
					eNum, sNum, activeMode.SeriesKey, quality, ageRating, submission.ID,
				),
				seriesBatchEpisodeKeyboard(eNum, ageRating),
			)
		} else {
			b.notifyAdminsForConfirmFromGroup(ctx, submission, msg.Chat.Title, groupCat)
		}
		return
	}

	detectedQ := detectQuality(fileName + " " + title + " " + caption)
	submission := Submission{
		TelegramChatID: chatID,
		TelegramMsgID:  msg.MessageID,
		TelegramUserID: userID,
		Kind:           truncateRunes(kind, 20),
		Quality:        detectedQ,
		AgeRating:      detectAgeRating(title + " " + caption),
		Title:          truncateRunes(title, 240),
		Caption:        ensureAnimeTag(caption),
		TelegramFileID: truncateRunes(fileID, 990),
		FileType:       truncateRunes(fileType, 48),
		IsFeatured:     b.isAdmin(userID) && !isGroup && botCfg.AutoFeatured,
		Status:         "pending",
	}
	// Step 2: Automatically attach buffered Poster & Description from Message 1
	paired := applyPosterDraft(&submission, b.consumePosterDraft(ctx, chatID))
	submission.Caption = ensureAnimeTag(submission.Caption)
	if botCfg.AutoCleanTitle {
		submission.Title = cleanMovieTitle(submission.Title)
	}
	if footer := strings.TrimSpace(botCfg.CaptionFooter); footer != "" && !strings.Contains(submission.Caption, footer) {
		if submission.Caption == "" {
			submission.Caption = footer
		} else {
			submission.Caption = submission.Caption + "\n\n" + footer
		}
	}
	b.autoFillSeriesInfo(&submission)

	if err := b.db.Create(&submission).Error; err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "duplicate") {
			_ = b.sendMessage(ctx, chatID, "این پیام قبلاً ثبت شده است.")
			return
		}

		log.Printf("failed to save submission: %v", err)
		_ = b.sendMessage(ctx, chatID, "خطا در ذخیره محتوا. لطفاً دوباره امتحان کنید.")
		return
	}

	if fileID != "" {
		streamPath := fmt.Sprintf("/api/v1/telegram/stream/%d", submission.ID)
		_ = b.db.Model(&submission).Update("source_url", streamPath).Error
		submission.SourceURL = streamPath
	}

	isOwner := b.isAdmin(userID)
	if isOwner && !isGroup && botCfg.AutoPublish {
		if err := b.publishSubmission(ctx, &submission); err == nil {
			_ = b.sendMessage(
				ctx,
				chatID,
				fmt.Sprintf("⚡ انتشار خودکار انجام شد!\n\n🆔 شناسه: #%d\n📌 عنوان: %s\n📂 بخش: %s", submission.ID, submission.Title, kindLabelFa(submission.Kind)),
			)
			return
		}
	}

	prefix := ""
	if paired {
		prefix = "🔗 پوستر و توضیحات پیام اول به‌صورت خودکار به این فایل متصل شد!\n\n"
	}
	if isGroup || !isOwner {
		// In groups (فیلم / سریال / انیمه) OR when uploaded by a Sub-Admin (شبه ادمین),
		// silently forward the final approval card to Main Admins' DM without replying in chat.
		b.notifyAdminsForConfirmFromGroup(ctx, submission, msg.Chat.Title, groupCat)
		return
	}
	_ = b.sendMessageWithMarkup(ctx, chatID, prefix+confirmCardText(submission), confirmCardKeyboard(submission.ID, submission.Kind))
}

func (b *Bot) pendingCount() int64 {
	var cnt int64
	_ = b.db.Model(&Submission{}).Where("status = ?", "pending").Count(&cnt).Error
	return cnt
}

func (b *Bot) sendPendingList(ctx context.Context, chatID int64) {
	total := b.pendingCount()
	if total == 0 {
		_ = b.sendMessage(ctx, chatID, "✅ هیچ محتوای در انتظار تأییدی (pending) وجود ندارد.")
		return
	}
	var items []Submission
	_ = b.db.Where("status = ?", "pending").Order("id DESC").Limit(25).Find(&items).Error

	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("⏳ لیست محتواهای در انتظار تأیید (pending): %d مورد\n\n", total))
	for _, it := range items {
		sb.WriteString(fmt.Sprintf("• #%d | %s | %s [pending]\n", it.ID, kindLabelFa(it.Kind), truncateRunes(it.Title, 55)))
	}
	if total > int64(len(items)) {
		sb.WriteString(fmt.Sprintf("\n... و %d مورد دیگر.", total-int64(len(items))))
	}

	kb := map[string]any{
		"inline_keyboard": [][]map[string]any{
			{
				{"text": fmt.Sprintf("✅ تأیید همگانی (%d مورد)", total), "callback_data": "pub_all"},
			},
			{
				{"text": "🔄 بروزرسانی لیست pending", "callback_data": "cfg:list_pending"},
			},
		},
	}
	_ = b.sendMessageWithMarkup(ctx, chatID, sb.String(), kb)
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
