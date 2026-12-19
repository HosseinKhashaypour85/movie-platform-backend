package telegram_archive

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"gorm.io/gorm"
)

type Config struct {
	Token       string
	AdminIDs    []int64
	APIBaseURL  string
	PollTimeout time.Duration
}

type Bot struct {
	db     *gorm.DB
	cfg    Config
	client *http.Client
	logger *slog.Logger
}

type telegramUpdate struct {
	UpdateID int64 `json:"update_id"`
	Message  *telegramMessage `json:"message"`
}

type telegramMessage struct {
	MessageID int `json:"message_id"`
	Chat      struct { ID int64 `json:"id"` } `json:"chat"`
	From      *struct { ID int64 `json:"id"` } `json:"from"`
	Text      string `json:"text"`
	Caption   string `json:"caption"`
	ForwardOrigin json.RawMessage `json:"forward_origin"`
	ForwardFrom *struct { ID int64 `json:"id"` } `json:"forward_from"`
	ForwardFromChat *struct { ID int64 `json:"id"`; Title string `json:"title"` } `json:"forward_from_chat"`
	Video *telegramFile `json:"video"`
	Document *telegramFile `json:"document"`
	Audio *telegramFile `json:"audio"`
	Animation *telegramFile `json:"animation"`
	Photo []telegramFile `json:"photo"`
}

type telegramFile struct {
	FileID   string `json:"file_id"`
	FileName string `json:"file_name"`
	MimeType string `json:"mime_type"`
}

type apiResponse[T any] struct {
	OK          bool   `json:"ok"`
	Result      T      `json:"result"`
	Description string `json:"description"`
}

var yearPattern = regexp.MustCompile(`\b(19\d{2}|20\d{2})\b`)
var episodePattern = regexp.MustCompile(`(?i)\b(s\d{1,2}e\d{1,3}|season\s*\d+|قسمت\s*\d+|فصل\s*\d+)\b`)

func New(db *gorm.DB, cfg Config, logger *slog.Logger) (*Bot, error) {
	if db == nil { return nil, errors.New("telegram archive bot requires database") }
	if strings.TrimSpace(cfg.Token) == "" { return nil, errors.New("TELEGRAM_ARCHIVE_BOT_TOKEN is required") }
	if len(cfg.AdminIDs) == 0 { return nil, errors.New("TELEGRAM_ARCHIVE_ADMIN_IDS must contain at least one Telegram user ID") }
	if cfg.APIBaseURL == "" { cfg.APIBaseURL = "https://api.telegram.org" }
	if cfg.PollTimeout <= 0 || cfg.PollTimeout > 50*time.Second { cfg.PollTimeout = 25*time.Second }
	if logger == nil { logger = slog.Default() }
	return &Bot{db:db,cfg:cfg,client:&http.Client{Timeout:cfg.PollTimeout+15*time.Second},logger:logger},nil
}

func (b *Bot) Run(ctx context.Context) {
	var offset int64
	b.logger.Info("telegram archive bot polling started")
	for ctx.Err() == nil {
		updates, err := b.getUpdates(ctx, offset)
		if err != nil {
			if ctx.Err() != nil { return }
			b.logger.Warn("telegram getUpdates failed", "error", err)
			select { case <-ctx.Done(): return; case <-time.After(3*time.Second): }
			continue
		}
		for _, update := range updates {
			if update.UpdateID >= offset { offset = update.UpdateID+1 }
			if update.Message != nil {
				if err := b.handleMessage(ctx, update.Message); err != nil {
					b.logger.Error("telegram archive message failed", "error", err, "update_id", update.UpdateID)
				}
			}
		}
	}
}

func (b *Bot) getUpdates(ctx context.Context, offset int64) ([]telegramUpdate, error) {
	values := url.Values{"offset":{strconv.FormatInt(offset,10)},"timeout":{strconv.Itoa(int(b.cfg.PollTimeout.Seconds()))},"allowed_updates":{ "[\"message\"]" }}
	req,err:=http.NewRequestWithContext(ctx,http.MethodGet,b.apiURL("getUpdates")+"?"+values.Encode(),nil); if err!=nil{return nil,err}
	resp,err:=b.client.Do(req);if err!=nil{return nil,err};defer resp.Body.Close()
	var result apiResponse[[]telegramUpdate]
	if err=json.NewDecoder(io.LimitReader(resp.Body,2<<20)).Decode(&result);err!=nil{return nil,err}
	if !result.OK{return nil,fmt.Errorf("telegram API: %s",result.Description)}
	return result.Result,nil
}

func (b *Bot) handleMessage(ctx context.Context, m *telegramMessage) error {
	if m.From == nil || !b.isAdmin(m.From.ID) {
		return b.sendMessage(ctx,m.Chat.ID,"این ربات فقط برای ادمین‌های مجاز آرشیو است.")
	}
	body:=strings.TrimSpace(m.Caption);if body==""{body=strings.TrimSpace(m.Text)}
	if body=="/start" { return b.sendMessage(ctx,m.Chat.ID,"پیام فیلم یا سریال را از کانال/گروه فوروارد کن.\nبرای تعیین نوع، ابتدای کپشن بنویس «فیلم:» یا «سریال:».\nثبت‌ها به‌صورت پیش‌نویس در صف آرشیو قرار می‌گیرند.") }
	if body=="" { return b.sendMessage(ctx,m.Chat.ID,"پیام باید عنوان فیلم/سریال یا توضیح همراه رسانه داشته باشد.") }
	if (len(m.ForwardOrigin)==0 || string(m.ForwardOrigin)=="null") && m.ForwardFrom==nil && m.ForwardFromChat==nil {
		return b.sendMessage(ctx,m.Chat.ID,"لطفاً پیام فیلم یا سریال را به ربات فوروارد کن.")
	}
	title,kind:=parseTitleAndKind(body)
	if title=="" { title=truncate(body,240) }
	fileID,fileType:=extractFile(m)
	var sourceURL string
	for _,word:=range strings.Fields(body){if strings.HasPrefix(word,"https://")||strings.HasPrefix(word,"http://"){sourceURL=truncate(word,2048);break}}
	sub:=Submission{TelegramChatID:m.Chat.ID,TelegramMsgID:m.MessageID,TelegramUserID:m.From.ID,Kind:kind,Title:title,Caption:body,SourceURL:sourceURL,TelegramFileID:fileID,FileType:fileType,Status:"pending"}
	err:=b.db.WithContext(ctx).Create(&sub).Error
	if err!=nil {
		var existing Submission
		if errors.Is(b.db.WithContext(ctx).Where("telegram_chat_id = ? AND telegram_message_id = ?",m.Chat.ID,m.MessageID).First(&existing).Error,gorm.ErrRecordNotFound) {
			return err
		}
		return b.sendMessage(ctx,m.Chat.ID,fmt.Sprintf("این پیام قبلاً ثبت شده است. شناسه آرشیو: %d",existing.ID))
	}
	return b.sendMessage(ctx,m.Chat.ID,fmt.Sprintf("✅ به صف آرشیو اضافه شد\nشناسه: %d\nنوع: %s\nعنوان: %s\nوضعیت: پیش‌نویس؛ نیازمند تکمیل و تأیید در پنل ادمین",sub.ID,kind,title))
}

func parseTitleAndKind(text string)(string,string){
	kind:="movie"
	lower:=strings.ToLower(text)
	if strings.Contains(lower,"series:")||strings.Contains(lower,"سریال")||episodePattern.MatchString(text){kind="series"}
	text=strings.TrimSpace(text)
	for _,prefix:=range []string{"فیلم:","فیلم ","سریال:","سریال ","Movie:","Series:","movie:","series:"}{if strings.HasPrefix(text,prefix){text=strings.TrimSpace(strings.TrimPrefix(text,prefix));break}}
	if i:=strings.IndexAny(text,"\n");i>=0{text=text[:i]}
	if loc:=episodePattern.FindStringIndex(text);loc!=nil && loc[0]>0 { text=strings.TrimSpace(text[:loc[0]]) }
	if loc:=yearPattern.FindStringIndex(text);loc!=nil && loc[0]>0 { text=strings.TrimSpace(text[:loc[0]]) }
	text=strings.Trim(text," -–|:؛,")
	return truncate(text,240),kind
}

func extractFile(m *telegramMessage)(string,string){
	if m.Video!=nil{return m.Video.FileID,"video"}
	if m.Document!=nil{return m.Document.FileID,"document"}
	if m.Audio!=nil{return m.Audio.FileID,"audio"}
	if m.Animation!=nil{return m.Animation.FileID,"animation"}
	if len(m.Photo)>0{return m.Photo[len(m.Photo)-1].FileID,"photo"}
	return "",""
}

func (b *Bot) isAdmin(id int64)bool{for _,adminID:=range b.cfg.AdminIDs{if id==adminID{return true}};return false}
func (b *Bot) sendMessage(ctx context.Context,chatID int64,text string)error{
	payload:=struct{ChatID int64 `json:"chat_id"`;Text string `json:"text"`} {chatID,text}
	data,err:=json.Marshal(payload);if err!=nil{return err}
	req,err:=http.NewRequestWithContext(ctx,http.MethodPost,b.apiURL("sendMessage"),bytes.NewReader(data));if err!=nil{return err}
	req.Header.Set("Content-Type","application/json")
	resp,err:=b.client.Do(req);if err!=nil{return err};defer resp.Body.Close()
	var result apiResponse[json.RawMessage]
	if err=json.NewDecoder(io.LimitReader(resp.Body,1<<20)).Decode(&result);err!=nil{return err}
	if !result.OK{return fmt.Errorf("telegram sendMessage: %s",result.Description)}
	return nil
}
func (b *Bot) apiURL(method string)string{return strings.TrimRight(b.cfg.APIBaseURL,"/")+"/bot"+b.cfg.Token+"/"+method}
func truncate(s string,n int)string{r:=[]rune(strings.TrimSpace(s));if len(r)>n{return string(r[:n])};return string(r)}
