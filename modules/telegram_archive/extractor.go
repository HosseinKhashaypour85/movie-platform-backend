package telegramarchive

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"html"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"gorm.io/gorm/clause"
)

var (
	reDataPost  = regexp.MustCompile(`data-post="([^"/]+)/(\d+)"`)
	reVideoSrc  = regexp.MustCompile(`<video[^>]+src="([^"]+)"`)
	reMsgText   = regexp.MustCompile(`(?s)<div class="tgme_widget_message_text[^"]*"[^>]*>(.*?)</div>`)
	reHTMLTags  = regexp.MustCompile(`<[^>]+>`)
	reDirectVid = regexp.MustCompile(`https?://[^\s"'<>]+\.(?:mp4|m3u8|mkv|webm)(?:\?[^\s"'<>]*)?`)
	rePageTitle = regexp.MustCompile(`(?s)<div class="tgme_channel_info_header_title"[^>]*>.*?<span[^>]*>(.*?)</span>`)
	reBefore    = regexp.MustCompile(`href="/s/[^"?]+\?before=(\d+)"`)
)

func normalizeChannelTarget(raw string) (chatID int64, username string) {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(s, "https://")
	s = strings.TrimPrefix(s, "http://")
	s = strings.TrimPrefix(s, "t.me/s/")
	s = strings.TrimPrefix(s, "t.me/")
	s = strings.TrimPrefix(s, "telegram.me/")
	s = strings.TrimPrefix(s, "@")
	s = strings.SplitN(s, "/", 2)[0]
	s = strings.SplitN(s, "?", 2)[0]
	s = strings.TrimSpace(s)

	if id, err := strconv.ParseInt(s, 10, 64); err == nil && id != 0 {
		return id, ""
	}
	return 0, s
}

func syntheticChatID(username string) int64 {
	h := fnv.New32a()
	_, _ = h.Write([]byte(strings.ToLower(strings.TrimSpace(username))))
	return -1000000000000 - int64(h.Sum32())
}

func (h *Handler) resolveBotChatInfo(ctx context.Context, target string) (int64, string, string) {
	id, title, username, _ := h.resolveBotChatInfoDetailed(ctx, target)
	return id, title, username
}

func (h *Handler) resolveBotChatInfoDetailed(ctx context.Context, target string) (int64, string, string, string) {
	if strings.TrimSpace(h.cfg.Token) == "" || target == "" {
		return 0, "", "", "bot token not configured"
	}
	apiURL := fmt.Sprintf("%s/bot%s/getChat?chat_id=%s", h.cfg.APIBaseURL, h.cfg.Token, url.QueryEscape(target))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiURL, nil)
	if err != nil {
		return 0, "", "", err.Error()
	}
	resp, err := h.apiClient.Do(req)
	if err != nil {
		return 0, "", "", err.Error()
	}
	defer resp.Body.Close()

	var parsed struct {
		OK          bool   `json:"ok"`
		Description string `json:"description"`
		Result      struct {
			ID       int64  `json:"id"`
			Title    string `json:"title"`
			Username string `json:"username"`
		} `json:"result"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return 0, "", "", err.Error()
	}
	if !parsed.OK {
		return 0, "", "", strings.TrimSpace(parsed.Description)
	}
	return parsed.Result.ID, strings.TrimSpace(parsed.Result.Title), strings.TrimSpace(parsed.Result.Username), ""
}

func cleanTelegramCaption(rawHTML string) (title, caption string) {
	text := strings.ReplaceAll(rawHTML, "<br/>", "\n")
	text = strings.ReplaceAll(text, "<br>", "\n")
	text = reHTMLTags.ReplaceAllString(text, " ")
	text = html.UnescapeString(text)
	lines := strings.Split(text, "\n")
	cleaned := make([]string, 0, len(lines))
	for _, l := range lines {
		l = strings.TrimSpace(l)
		if l != "" {
			cleaned = append(cleaned, l)
		}
	}
	caption = strings.Join(cleaned, "\n")
	if len(cleaned) > 0 {
		title = cleaned[0]
		if len([]rune(title)) > 120 {
			title = string([]rune(title)[:120])
		}
	}
	return title, caption
}

type extractReport struct {
	Extracted       int
	AlreadyExists   int
	SkippedTooLarge int
	PreviewDisabled bool
	BotFallbackUsed bool
	LatestMsgID     int
	PageTitle       string
	Message         string
}

type syncOptions struct {
	FromMsgID int
	Limit     int
}

type botForwardStatus int

const (
	fwdOK botForwardStatus = iota
	fwdNotFound
	fwdProtected
	fwdAdminBlocked
	fwdChatInaccessible
	fwdRateLimited
	fwdOtherError
)

type botForwardResult struct {
	Status      botForwardStatus
	Description string
	Message     *Message
}

func classifyForwardError(statusCode int, desc string, chatVerified bool) botForwardStatus {
	d := strings.ToLower(strings.TrimSpace(desc))
	if statusCode == http.StatusTooManyRequests || strings.Contains(d, "too many requests") || strings.Contains(d, "retry after") {
		return fwdRateLimited
	}
	if strings.Contains(d, "protected") || strings.Contains(d, "can't be forwarded") || strings.Contains(d, "cannot be forwarded") || strings.Contains(d, "has protected content") {
		return fwdProtected
	}
	if strings.Contains(d, "message to forward not found") || strings.Contains(d, "message_id_invalid") || strings.Contains(d, "message not found") || strings.Contains(d, "message to copy not found") {
		return fwdNotFound
	}
	if strings.Contains(d, "bot was blocked") || strings.Contains(d, "user is deactivated") || strings.Contains(d, "bot can't initiate conversation") || strings.Contains(d, "forbidden: bot") {
		return fwdAdminBlocked
	}
	if strings.Contains(d, "chat not found") {
		if chatVerified {
			return fwdAdminBlocked
		}
		return fwdChatInaccessible
	}
	if strings.Contains(d, "not enough rights") || strings.Contains(d, "kicked") || strings.Contains(d, "need administrator rights") || strings.Contains(d, "channel_private") {
		return fwdChatInaccessible
	}
	return fwdOtherError
}

func (h *Handler) forwardSingleMessage(ctx context.Context, adminID int64, fromChat any, msgID int, chatVerified bool) botForwardResult {
	payload, _ := json.Marshal(map[string]any{
		"chat_id":              adminID,
		"from_chat_id":         fromChat,
		"message_id":           msgID,
		"disable_notification": true,
	})
	apiURL := fmt.Sprintf("%s/bot%s/forwardMessage", h.cfg.APIBaseURL, h.cfg.Token)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, apiURL, bytes.NewReader(payload))
	if err != nil {
		return botForwardResult{Status: fwdOtherError, Description: err.Error()}
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := h.apiClient.Do(req)
	if err != nil {
		return botForwardResult{Status: fwdOtherError, Description: err.Error()}
	}
	var parsed struct {
		OK          bool    `json:"ok"`
		Description string  `json:"description"`
		Result      Message `json:"result"`
	}
	decErr := json.NewDecoder(resp.Body).Decode(&parsed)
	statusCode := resp.StatusCode
	resp.Body.Close()
	if decErr != nil {
		return botForwardResult{Status: fwdOtherError, Description: decErr.Error()}
	}
	if !parsed.OK {
		return botForwardResult{
			Status:      classifyForwardError(statusCode, parsed.Description, chatVerified),
			Description: strings.TrimSpace(parsed.Description),
		}
	}

	// Clean up the temporary forwarded message immediately
	if parsed.Result.MessageID > 0 {
		delPayload, _ := json.Marshal(map[string]any{
			"chat_id":    adminID,
			"message_id": parsed.Result.MessageID,
		})
		delURL := fmt.Sprintf("%s/bot%s/deleteMessage", h.cfg.APIBaseURL, h.cfg.Token)
		if dReq, err := http.NewRequestWithContext(ctx, http.MethodPost, delURL, bytes.NewReader(delPayload)); err == nil {
			dReq.Header.Set("Content-Type", "application/json")
			if dResp, err := h.apiClient.Do(dReq); err == nil {
				dResp.Body.Close()
			}
		}
	}

	msgCopy := parsed.Result
	return botForwardResult{Status: fwdOK, Message: &msgCopy}
}

func (h *Handler) probeChannelMessageViaBot(ctx context.Context, fromChat any, msgID int, preferredAdmin *int64, chatVerified bool) botForwardResult {
	if strings.TrimSpace(h.cfg.Token) == "" || len(h.cfg.AdminIDs) == 0 || msgID <= 0 {
		return botForwardResult{Status: fwdOtherError, Description: "bot not configured"}
	}

	// Try preferred working admin first
	if preferredAdmin != nil && *preferredAdmin != 0 {
		res := h.forwardSingleMessage(ctx, *preferredAdmin, fromChat, msgID, chatVerified)
		if res.Status != fwdAdminBlocked {
			return res
		}
		*preferredAdmin = 0
	}

	var lastRes botForwardResult
	for adminID := range h.cfg.AdminIDs {
		res := h.forwardSingleMessage(ctx, adminID, fromChat, msgID, chatVerified)
		lastRes = res
		if res.Status == fwdOK || res.Status == fwdNotFound || res.Status == fwdProtected || res.Status == fwdRateLimited || res.Status == fwdChatInaccessible {
			if preferredAdmin != nil && (res.Status == fwdOK || res.Status == fwdNotFound) {
				*preferredAdmin = adminID
			}
			return res
		}
	}
	return lastRes
}

// findLatestChannelMsgID discovers the highest existing message_id in a channel using
// silent forwardMessage probes (exponential/anchor bracket + binary search).
func (h *Handler) findLatestChannelMsgID(
	ctx context.Context,
	fromChat any,
	maxExisting int,
	preferredAdmin *int64,
	chatVerified bool,
	cache map[int]*Message,
) (int, botForwardStatus, string) {
	probeBudget := 45
	probeOne := func(id int) botForwardResult {
		if id <= 0 {
			return botForwardResult{Status: fwdNotFound}
		}
		if msg, ok := cache[id]; ok {
			return botForwardResult{Status: fwdOK, Message: msg}
		}
		if probeBudget <= 0 || ctx.Err() != nil {
			return botForwardResult{Status: fwdOtherError, Description: "probe budget exhausted"}
		}
		probeBudget--
		res := h.probeChannelMessageViaBot(ctx, fromChat, id, preferredAdmin, chatVerified)
		if res.Status == fwdOK && res.Message != nil {
			cache[id] = res.Message
		}
		time.Sleep(60 * time.Millisecond)
		return res
	}

	// probeAround tolerates up to 2 consecutive deleted posts around an ID.
	probeAround := func(id int) (int, botForwardStatus, string) {
		for offset := 0; offset < 3; offset++ {
			cand := id + offset
			res := probeOne(cand)
			if res.Status == fwdOK {
				return cand, fwdOK, ""
			}
			if res.Status != fwdNotFound {
				return 0, res.Status, res.Description
			}
		}
		return 0, fwdNotFound, ""
	}

	low := 0
	high := 0

	if maxExisting > 0 {
		if found, st, desc := probeAround(maxExisting); st == fwdOK {
			low = found
		} else if st != fwdNotFound {
			return 0, st, desc
		}
	}

	if low > 0 {
		// Exponential step forward from known maxExisting
		step := 1
		for low+step <= 2000000 && probeBudget > 6 {
			cand := low + step
			found, st, desc := probeAround(cand)
			if st == fwdOK {
				low = found
				step *= 2
				continue
			}
			if st == fwdNotFound {
				high = cand
				break
			}
			return low, st, desc
		}
	} else {
		// Anchor sweep to locate any valid post even if early posts were deleted
		anchors := []int{1, 5, 10, 25, 50, 100, 250, 500, 1000, 2500, 5000, 10000, 25000, 50000, 100000, 250000, 500000}
		for _, a := range anchors {
			if probeBudget <= 6 {
				break
			}
			found, st, desc := probeAround(a)
			if st == fwdOK {
				low = found
				continue
			}
			if st == fwdNotFound {
				if low > 0 {
					high = a
					break
				}
				continue
			}
			return 0, st, desc
		}
	}

	if low == 0 {
		return 0, fwdNotFound, ""
	}
	if high == 0 {
		return low, fwdOK, ""
	}

	// Binary search between low and high
	for high-low > 3 && probeBudget > 3 {
		mid := low + (high-low)/2
		found, st, desc := probeAround(mid)
		if st == fwdOK {
			low = found
			continue
		}
		if st == fwdNotFound {
			high = mid
			continue
		}
		return low, st, desc
	}

	// Fine-tune the last 1..3 IDs above low
	for cand := low + 1; cand < high && probeBudget > 0; cand++ {
		res := probeOne(cand)
		if res.Status == fwdOK {
			low = cand
		} else if res.Status != fwdNotFound {
			break
		}
	}

	return low, fwdOK, ""
}

// extractChannelViaBot extracts channel videos via Bot API forwardMessage when /s/ web preview
// is disabled (or for private channels without username).
func (h *Handler) extractChannelViaBot(ctx context.Context, ch *TelegramChannel, opts syncOptions) extractReport {
	var report extractReport
	report.BotFallbackUsed = true

	uname := strings.TrimPrefix(strings.TrimSpace(ch.Username), "@")
	if strings.TrimSpace(h.cfg.Token) == "" || len(h.cfg.AdminIDs) == 0 {
		if uname != "" {
			report.PreviewDisabled = true
			report.Message = fmt.Sprintf(
				"تلگرام پیش‌نمایش وب (/s/) کانال @%s را غیرفعال کرده است. برای استخراج از طریق ربات، TELEGRAM_ARCHIVE_BOT_TOKEN و TELEGRAM_ARCHIVE_ADMIN_IDS را در سرور تنظیم کرده و ربات را ادمین کانال کنید.",
				uname,
			)
		} else {
			report.Message = "برای استخراج کانال خصوصی، TELEGRAM_ARCHIVE_BOT_TOKEN و TELEGRAM_ARCHIVE_ADMIN_IDS باید در سرور تنظیم شوند."
		}
		return report
	}

	// Verify channel access via getChat and auto-heal synthetic ChatID if needed
	botLookup := strconv.FormatInt(ch.ChatID, 10)
	if uname != "" {
		botLookup = "@" + uname
	}
	botChatID, botTitle, botUsername, chatErr := h.resolveBotChatInfoDetailed(ctx, botLookup)
	chatVerified := botChatID != 0
	if chatVerified {
		if botChatID != ch.ChatID {
			if err := h.db.Model(ch).Update("chat_id", botChatID).Error; err == nil {
				ch.ChatID = botChatID
			}
		}
		if botTitle != "" {
			report.PageTitle = botTitle
		}
		if uname == "" && botUsername != "" {
			uname = botUsername
		}
	} else if uname == "" {
		report.Message = fmt.Sprintf("ربات به این کانال دسترسی ندارد (%s). مطمئن شوید ربات ادمین کانال است.", chatErr)
		return report
	}

	var fromChat any = ch.ChatID
	if !chatVerified && uname != "" {
		fromChat = "@" + uname
	}

	scanCtx, cancel := context.WithTimeout(ctx, 110*time.Second)
	defer cancel()

	var maxExisting, minExisting int
	_ = h.db.Model(&Submission{}).
		Where("telegram_chat_id = ? AND telegram_msg_id > 0", ch.ChatID).
		Select("COALESCE(MAX(telegram_msg_id), 0)").
		Scan(&maxExisting).Error
	_ = h.db.Model(&Submission{}).
		Where("telegram_chat_id = ? AND telegram_msg_id > 0", ch.ChatID).
		Select("COALESCE(MIN(telegram_msg_id), 0)").
		Scan(&minExisting).Error

	var preferredAdmin int64
	msgCache := make(map[int]*Message)

	startID := opts.FromMsgID
	if startID <= 0 {
		latestID, st, desc := h.findLatestChannelMsgID(scanCtx, fromChat, maxExisting, &preferredAdmin, chatVerified, msgCache)
		switch st {
		case fwdProtected:
			report.PreviewDisabled = true
			report.Message = "این کانال گزینه «محدودیت ذخیره و فوروارد محتوا» (Protect Content) را فعال کرده است؛ تلگرام اجازه فوروارد پیام‌های آن را حتی به ربات ادمین نمی‌دهد."
			return report
		case fwdAdminBlocked:
			report.PreviewDisabled = true
			report.Message = "ربات نتوانست پیام را به ادمین فوروارد کند. ابتدا در تلگرام وارد پی‌وی ربات شوید و دستور /start را بزنید (و مطمئن شوید آیدی عددی شما در TELEGRAM_ARCHIVE_ADMIN_IDS درست است)."
			return report
		case fwdChatInaccessible:
			report.PreviewDisabled = true
			report.Message = fmt.Sprintf("ربات به کانال دسترسی ندارد (%s). مطمئن شوید ربات با دسترسی ادمین در کانال عضو است.", desc)
			return report
		case fwdRateLimited:
			report.PreviewDisabled = true
			report.Message = "محدودیت موقت تلگرام (Rate Limit). چند لحظه صبر کنید و دوباره روی دکمه استخراج بزنید."
			return report
		}
		if latestID <= 0 {
			report.PreviewDisabled = true
			report.Message = "پیامی برای استخراج در این کانال یافت نشد. اگر ربات تازه ادمین شده، مطمئن شوید /start را در پی‌وی ربات زده‌اید و کانال حداقل یک پست دارد."
			return report
		}
		startID = latestID
	}
	report.LatestMsgID = startID

	maxVideos := opts.Limit
	if maxVideos <= 0 {
		maxVideos = 200
	}
	if maxVideos > 200 {
		maxVideos = 200
	}

	status := "pending"
	if ch.AutoPublish {
		status = "approved"
	}

	// Build scan ranges:
	// 1) If FromMsgID was explicitly provided: scan backwards from FromMsgID.
	// 2) Otherwise: first scan newer posts [startID .. maxExisting+1], then older posts [minExisting-1 .. 1].
	type idRange struct {
		from int
		to   int
	}
	var ranges []idRange
	if opts.FromMsgID > 0 {
		ranges = append(ranges, idRange{from: startID, to: 1})
	} else if maxExisting > 0 {
		if startID > maxExisting {
			ranges = append(ranges, idRange{from: startID, to: maxExisting + 1})
		}
		if minExisting > 1 {
			ranges = append(ranges, idRange{from: minExisting - 1, to: 1})
		} else if startID <= maxExisting {
			// Re-check recent window in case any earlier post was missed
			lowBound := maxExisting - 60
			if lowBound < 1 {
				lowBound = 1
			}
			ranges = append(ranges, idRange{from: startID, to: lowBound})
		}
	} else {
		ranges = append(ranges, idRange{from: startID, to: 1})
	}

	const maxScanMessages = 350
	scanned := 0
	stopReason := fwdOK

	for _, rg := range ranges {
		for msgID := rg.from; msgID >= rg.to && scanned < maxScanMessages && report.Extracted < maxVideos; msgID-- {
			if scanCtx.Err() != nil {
				break
			}

			// Skip already extracted messages with a valid TelegramFileID
			var existing Submission
			if err := h.db.Select("id", "telegram_file_id").
				Where("telegram_chat_id = ? AND telegram_msg_id = ?", ch.ChatID, msgID).
				First(&existing).Error; err == nil && strings.TrimSpace(existing.TelegramFileID) != "" {
				report.AlreadyExists++
				continue
			}

			scanned++
			var msg *Message
			if cached, ok := msgCache[msgID]; ok {
				msg = cached
			} else {
				res := h.probeChannelMessageViaBot(scanCtx, fromChat, msgID, &preferredAdmin, chatVerified)
				if res.Status == fwdNotFound {
					time.Sleep(25 * time.Millisecond)
					continue
				}
				if res.Status != fwdOK {
					stopReason = res.Status
					break
				}
				msg = res.Message
				time.Sleep(55 * time.Millisecond)
			}
			if msg == nil {
				continue
			}

			fid, ftype, fname := extractFile(msg)
			if fid == "" || ftype == "photo" {
				continue
			}

			rawCap := strings.TrimSpace(msg.Caption)
			if rawCap == "" {
				rawCap = strings.TrimSpace(msg.Text)
			}
			if isTeaserOrTrailer(fname, rawCap, "") {
				continue
			}
			caption := stripForeignLinks(rawCap)

			title := ""
			if caption != "" {
				firstLine := strings.SplitN(caption, "\n", 2)[0]
				if cleaned := cleanMovieTitle(firstLine); cleaned != "" && cleaned != "بدون عنوان" {
					title = cleaned
				}
			}
			if title == "" && fname != "" {
				if fnClean := cleanMovieTitle(fname); fnClean != "" && fnClean != "بدون عنوان" {
					title = fnClean
				}
			}
			if title == "" {
				if uname != "" {
					title = fmt.Sprintf("فیلم #%d از @%s", msgID, uname)
				} else {
					title = fmt.Sprintf("فیلم #%d", msgID)
				}
			}

			kind := "movie"
			lowerCap := strings.ToLower(title + " " + caption + " " + fname)
			if strings.Contains(lowerCap, "سریال") || strings.Contains(lowerCap, "قسمت") || strings.Contains(lowerCap, "season") || strings.Contains(lowerCap, "episode") {
				kind = "series"
			}
			quality := normalizeQuality(detectQuality(fname + " " + title + " " + caption))

			adminNote := ""
			if uname != "" {
				adminNote = fmt.Sprintf("https://t.me/%s/%d", uname, msgID)
			}

			sub := Submission{
				TelegramChatID: ch.ChatID,
				TelegramMsgID:  msgID,
				Kind:           kind,
				Quality:        quality,
				AgeRating:      "16+",
				Title:          truncateRunes(title, 240),
				Caption:        caption,
				TelegramFileID: truncateRunes(fid, 990),
				FileType:       truncateRunes(ftype, 48),
				Status:         status,
				AdminNote:      adminNote,
			}
			if kind == "series" {
				sKey, sNum, epNum := parseSeriesMeta(sub.Title, sub.Caption)
				sub.SeriesKey = truncateRunes(sKey, 190)
				sub.SeasonNumber = sNum
				sub.EpisodeNumber = epNum
			}

			if h.isDuplicateSubmission(sub.Kind, sub.Title, sub.SeriesKey, sub.SeasonNumber, sub.EpisodeNumber, sub.Quality, sub.TelegramFileID) {
				report.AlreadyExists++
				continue
			}

			if err := h.db.Clauses(clause.OnConflict{
				Columns:   []clause.Column{{Name: "telegram_chat_id"}, {Name: "telegram_msg_id"}},
				DoUpdates: clause.AssignmentColumns([]string{"telegram_file_id", "title", "caption", "quality", "updated_at"}),
			}).Create(&sub).Error; err == nil {
				if sub.ID == 0 {
					_ = h.db.Select("id").Where("telegram_chat_id = ? AND telegram_msg_id = ?", ch.ChatID, msgID).First(&sub).Error
				}
				if sub.ID > 0 {
					streamPath := fmt.Sprintf("/api/v1/telegram/stream/%d", sub.ID)
					_ = h.db.Model(&Submission{}).Where("id = ?", sub.ID).Update("source_url", streamPath).Error
				}
				report.Extracted++
			}
		}
		if stopReason != fwdOK || scanned >= maxScanMessages || report.Extracted >= maxVideos {
			break
		}
	}

	if report.Extracted > 0 {
		if report.AlreadyExists > 0 {
			report.Message = fmt.Sprintf("استخراج از طریق ربات ادمین انجام شد: %d ویدیوی جدید ثبت شد و %d مورد تکراری رد شد (تا پیام #%d). برای استخراج پست‌های قدیمی‌تر می‌توانید دوباره دکمه استخراج را بزنید.", report.Extracted, report.AlreadyExists, startID)
		} else {
			report.Message = fmt.Sprintf("استخراج از طریق ربات ادمین انجام شد: %d ویدیو (تا پیام #%d) با لینک استریم ثبت شد. برای استخراج پست‌های قدیمی‌تر می‌توانید دوباره دکمه استخراج را بزنید.", report.Extracted, startID)
		}
	} else if stopReason == fwdProtected {
		report.Message = "این کانال محدودیت فوروارد (Protect Content) دارد و تلگرام اجازه فوروارد پیام‌های آن را نمی‌دهد."
	} else if stopReason == fwdRateLimited {
		report.Message = "محدودیت موقت تلگرام (Rate Limit). چند لحظه بعد دوباره امتحان کنید."
	} else if report.AlreadyExists > 0 {
		report.Message = fmt.Sprintf("همه ویدیوهای اخیر این کانال (%d مورد) قبلاً استخراج شده‌اند.", report.AlreadyExists)
	} else {
		report.Message = fmt.Sprintf("در %d پیام بررسی‌شده (تا پیام #%d) ویدیوی جدیدی یافت نشد.", scanned, startID)
	}
	return report
}

// resolveLargeVideoViaBot uses the configured Local Telegram Bot API (supports up to 2GB)
// to forward a single channel message silently to an admin chat, grab its file_id, and
// immediately delete the temporary forwarded message so the admin chat stays clean.
func (h *Handler) resolveLargeVideoViaBot(ctx context.Context, fromChat string, msgID int) (fileID, fileType, fileName, botCaption string, ok bool) {
	if strings.TrimSpace(h.cfg.Token) == "" || len(h.cfg.AdminIDs) == 0 || fromChat == "" || msgID <= 0 {
		return "", "", "", "", false
	}

	for adminID := range h.cfg.AdminIDs {
		payload, _ := json.Marshal(map[string]any{
			"chat_id":              adminID,
			"from_chat_id":         fromChat,
			"message_id":           msgID,
			"disable_notification": true,
		})
		apiURL := fmt.Sprintf("%s/bot%s/forwardMessage", h.cfg.APIBaseURL, h.cfg.Token)
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, apiURL, bytes.NewReader(payload))
		if err != nil {
			continue
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := h.apiClient.Do(req)
		if err != nil {
			continue
		}
		var parsed struct {
			OK     bool    `json:"ok"`
			Result Message `json:"result"`
		}
		decErr := json.NewDecoder(resp.Body).Decode(&parsed)
		resp.Body.Close()
		if decErr != nil || !parsed.OK {
			continue
		}

		// Clean up the temporary forwarded message immediately
		if parsed.Result.MessageID > 0 {
			delPayload, _ := json.Marshal(map[string]any{
				"chat_id":    adminID,
				"message_id": parsed.Result.MessageID,
			})
			delURL := fmt.Sprintf("%s/bot%s/deleteMessage", h.cfg.APIBaseURL, h.cfg.Token)
			if dReq, err := http.NewRequestWithContext(ctx, http.MethodPost, delURL, bytes.NewReader(delPayload)); err == nil {
				dReq.Header.Set("Content-Type", "application/json")
				if dResp, err := h.apiClient.Do(dReq); err == nil {
					dResp.Body.Close()
				}
			}
		}

		fid, ftype, fname := extractFile(&parsed.Result)
		if fid == "" || ftype == "photo" {
			return "", "", "", "", false
		}
		capText := strings.TrimSpace(parsed.Result.Caption)
		if capText == "" {
			capText = strings.TrimSpace(parsed.Result.Text)
		}
		return fid, ftype, fname, capText, true
	}

	return "", "", "", "", false
}

// extractChannelVideos fetches https://t.me/s/<username> (up to 3 pages via Xray proxy)
// and falls back to Bot API message-ID scanning when web preview (/s/) is disabled.
func (h *Handler) extractChannelVideos(ctx context.Context, ch *TelegramChannel) (extractReport, error) {
	return h.extractChannelVideosWithOpts(ctx, ch, syncOptions{})
}

func (h *Handler) extractChannelVideosWithOpts(ctx context.Context, ch *TelegramChannel, opts syncOptions) (extractReport, error) {
	var report extractReport
	uname := strings.TrimPrefix(strings.TrimSpace(ch.Username), "@")
	if uname == "" {
		if strings.TrimSpace(h.cfg.Token) != "" && len(h.cfg.AdminIDs) > 0 {
			return h.extractChannelViaBot(ctx, ch, opts), nil
		}
		report.Message = "کانال خصوصی بدون یوزرنیم است؛ ویدیوهای فورواردشده توسط ربات به صورت خودکار دریافت می‌شوند."
		return report, nil
	}

	// If caller explicitly passed a FromMsgID, go directly to Bot API scan
	if opts.FromMsgID > 0 && strings.TrimSpace(h.cfg.Token) != "" && len(h.cfg.AdminIDs) > 0 {
		return h.extractChannelViaBot(ctx, ch, opts), nil
	}

	status := "pending"
	if ch.AutoPublish {
		status = "approved"
	}

	nextURL := fmt.Sprintf("https://t.me/s/%s", url.PathEscape(uname))
	seenBefore := map[string]bool{}

	for page := 0; page < 10 && nextURL != ""; page++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, nextURL, nil)
		if err != nil {
			return report, err
		}
		req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/124.0.0.0 Safari/537.36")

		resp, err := h.apiClient.Do(req)
		if err != nil {
			return report, err
		}
		finalPath := ""
		if resp.Request != nil && resp.Request.URL != nil {
			finalPath = resp.Request.URL.Path
		}
		bodyBytes, readErr := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		resp.Body.Close()
		if readErr != nil {
			return report, readErr
		}
		pageHTML := string(bodyBytes)

		// Detect when Telegram redirects /s/<username> -> /<username> (web preview disabled / restricted channel)
		if !strings.Contains(finalPath, "/s/") || !strings.Contains(pageHTML, "tgme_widget_message_wrap") {
			if page == 0 {
				if strings.TrimSpace(h.cfg.Token) != "" && len(h.cfg.AdminIDs) > 0 {
					return h.extractChannelViaBot(ctx, ch, opts), nil
				}
				report.PreviewDisabled = true
				report.Message = fmt.Sprintf(
					"تلگرام پیش‌نمایش وب (/s/) کانال @%s را غیرفعال کرده است (معمولاً در کانال‌های فیلم/محدود). برای استخراج از این کانال، توکن ربات تلگرام (TELEGRAM_ARCHIVE_BOT_TOKEN) را در سرور تنظیم کرده و ربات را ادمین کانال کنید تا فیلم‌ها با فوروارد استریم شوند.",
					uname,
				)
			}
			break
		}

		if report.PageTitle == "" {
			if m := rePageTitle.FindStringSubmatch(pageHTML); len(m) > 1 {
				report.PageTitle = strings.TrimSpace(html.UnescapeString(reHTMLTags.ReplaceAllString(m[1], "")))
			}
		}

		blocks := strings.Split(pageHTML, "tgme_widget_message_wrap")
		botForwards := 0
		for _, block := range blocks[1:] {
			pm := reDataPost.FindStringSubmatch(block)
			if len(pm) < 3 {
				continue
			}
			postUser := pm[1]
			msgID, err := strconv.Atoi(pm[2])
			if err != nil || msgID <= 0 {
				continue
			}

			videoURL := ""
			if vm := reVideoSrc.FindStringSubmatch(block); len(vm) > 1 {
				videoURL = html.UnescapeString(strings.TrimSpace(vm[1]))
			}
			if videoURL == "" {
				if dm := reDirectVid.FindString(block); dm != "" {
					videoURL = html.UnescapeString(strings.TrimSpace(dm))
				}
			}

			botFileID := ""
			botFileType := "video"
			botFileName := ""
			botCaption := ""

			if videoURL == "" {
				isLargeMedia := strings.Contains(block, "media_not_supported") ||
					strings.Contains(block, "tgme_widget_message_video_player") ||
					strings.Contains(block, "tgme_widget_message_document")
				if !isLargeMedia {
					continue
				}

				// Skip if already extracted with a valid TelegramFileID
				var existing Submission
				if err := h.db.Select("id", "telegram_file_id").
					Where("telegram_chat_id = ? AND telegram_msg_id = ?", ch.ChatID, msgID).
					First(&existing).Error; err == nil && strings.TrimSpace(existing.TelegramFileID) != "" {
					report.AlreadyExists++
					continue
				}

				if botForwards < 200 {
					if fid, ftype, fname, bcap, ok := h.resolveLargeVideoViaBot(ctx, "@"+uname, msgID); ok {
						botFileID = fid
						botFileType = ftype
						botFileName = fname
						botCaption = bcap
						botForwards++
						time.Sleep(60 * time.Millisecond)
					} else {
						report.SkippedTooLarge++
						continue
					}
				} else {
					report.SkippedTooLarge++
					continue
				}
			}

			title := fmt.Sprintf("فیلم #%d از @%s", msgID, postUser)
			caption := ""
			if tm := reMsgText.FindStringSubmatch(block); len(tm) > 1 {
				t, c := cleanTelegramCaption(tm[1])
				if t != "" {
					title = t
				}
				caption = c
			}
			if caption == "" && botCaption != "" {
				caption = stripForeignLinks(botCaption)
			} else {
				caption = stripForeignLinks(caption)
			}
			if cleaned := cleanMovieTitle(title); cleaned != "" && cleaned != "بدون عنوان" {
				title = cleaned
			} else if botFileName != "" {
				if fnClean := cleanMovieTitle(botFileName); fnClean != "" && fnClean != "بدون عنوان" {
					title = fnClean
				}
			}

			if isTeaserOrTrailer(botFileName, title, caption) {
				continue
			}

			kind := "movie"
			lowerCap := strings.ToLower(title + " " + caption + " " + botFileName)
			if strings.Contains(lowerCap, "سریال") || strings.Contains(lowerCap, "قسمت") || strings.Contains(lowerCap, "season") || strings.Contains(lowerCap, "episode") {
				kind = "series"
			}
			quality := normalizeQuality(detectQuality(botFileName + " " + title + " " + caption))

			sub := Submission{
				TelegramChatID: ch.ChatID,
				TelegramMsgID:  msgID,
				Kind:           kind,
				Quality:        quality,
				AgeRating:      "16+",
				Title:          truncateRunes(title, 240),
				Caption:        caption,
				TelegramFileID: truncateRunes(botFileID, 990),
				SourceURL:      videoURL,
				FileType:       truncateRunes(botFileType, 48),
				Status:         status,
				AdminNote:      fmt.Sprintf("https://t.me/%s/%d", postUser, msgID),
			}
			if kind == "series" {
				sKey, sNum, epNum := parseSeriesMeta(sub.Title, sub.Caption)
				sub.SeriesKey = truncateRunes(sKey, 190)
				sub.SeasonNumber = sNum
				sub.EpisodeNumber = epNum
			}

			if h.isDuplicateSubmission(sub.Kind, sub.Title, sub.SeriesKey, sub.SeasonNumber, sub.EpisodeNumber, sub.Quality, sub.TelegramFileID) {
				report.AlreadyExists++
				continue
			}

			if err := h.db.Clauses(clause.OnConflict{
				Columns:   []clause.Column{{Name: "telegram_chat_id"}, {Name: "telegram_msg_id"}},
				DoUpdates: clause.AssignmentColumns([]string{"telegram_file_id", "source_url", "title", "caption", "quality", "updated_at"}),
			}).Create(&sub).Error; err == nil {
				if botFileID != "" {
					if sub.ID == 0 {
						_ = h.db.Select("id").Where("telegram_chat_id = ? AND telegram_msg_id = ?", ch.ChatID, msgID).First(&sub).Error
					}
					if sub.ID > 0 {
						streamPath := fmt.Sprintf("/api/v1/telegram/stream/%d", sub.ID)
						_ = h.db.Model(&Submission{}).Where("id = ?", sub.ID).Update("source_url", streamPath).Error
					}
				}
				report.Extracted++
			}
		}

		// Find older page (?before=...)
		nextURL = ""
		if bm := reBefore.FindStringSubmatch(pageHTML); len(bm) > 1 && !seenBefore[bm[1]] {
			seenBefore[bm[1]] = true
			nextURL = fmt.Sprintf("https://t.me/s/%s?before=%s", url.PathEscape(uname), bm[1])
		}
	}

	if report.Message == "" {
		if report.Extracted > 0 {
			report.Message = fmt.Sprintf("استخراج انجام شد: %d ویدیو (شامل فایل‌های حجیم از طریق ربات محلی) با لینک پخش استریم ثبت شد.", report.Extracted)
		} else if report.AlreadyExists > 0 {
			report.Message = fmt.Sprintf("همه %d ویدیوی این کانال قبلاً استخراج و در آرشیو ثبت شده‌اند.", report.AlreadyExists)
		} else if report.SkippedTooLarge > 0 {
			report.Message = fmt.Sprintf(
				"در پیش‌نمایش وب @%s تعداد %d ویدیوی حجیم (>۲۰ مگابایت) دیده شد. مطمئن شوید ربات تلگرام را /start کرده‌اید و فوروارد در کانال @%s مجاز است (یا ربات ادمین کانال باشد).",
				uname, report.SkippedTooLarge, uname,
			)
		} else {
			report.Message = fmt.Sprintf("ویدیوی قابل استریم در آخرین پست‌های کانال @%s یافت نشد.", uname)
		}
	}

	return report, nil
}

// isDuplicateSubmission checks whether an identical file or same movie/episode+quality
// already exists anywhere in the archive so channel extraction never inserts duplicates.
func (h *Handler) isDuplicateSubmission(kind, title, seriesKey string, seasonNum, epNum int, quality, fileID string) bool {
	if fid := strings.TrimSpace(fileID); fid != "" {
		var count int64
		if err := h.db.Model(&Submission{}).
			Where("telegram_file_id = ?", fid).
			Count(&count).Error; err == nil && count > 0 {
			return true
		}
	}

	normQ := normalizeQuality(quality)

	if kind == "series" && strings.TrimSpace(seriesKey) != "" {
		normKey := strings.ToLower(strings.TrimSpace(seriesKey))
		var count int64
		q := h.db.Model(&Submission{}).
			Where("kind = ? AND LOWER(TRIM(series_key)) = ? AND season_number = ? AND episode_number = ?", "series", normKey, seasonNum, epNum)
		if normQ != "" {
			q = q.Where("quality = ?", normQ)
		}
		if err := q.Count(&count).Error; err == nil && count > 0 {
			return true
		}
		return false
	}

	normTitle := strings.ToLower(strings.TrimSpace(title))
	if normTitle != "" && !strings.HasPrefix(normTitle, "فیلم #") {
		var count int64
		q := h.db.Model(&Submission{}).
			Where("kind = ? AND LOWER(TRIM(title)) = ?", kind, normTitle)
		if normQ != "" {
			q = q.Where("quality = ?", normQ)
		}
		if err := q.Count(&count).Error; err == nil && count > 0 {
			return true
		}
	}
	return false
}

// resolveFreshTelegramVideoURL refreshes an expired Telegram CDN video URL from the post embed page.
func (h *Handler) resolveFreshTelegramVideoURL(ctx context.Context, postURL string) string {
	postURL = strings.TrimSpace(postURL)
	if !strings.HasPrefix(postURL, "https://t.me/") {
		return ""
	}
	embedURL := postURL + "?embed=1&single=1"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, embedURL, nil)
	if err != nil {
		return ""
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/124.0.0.0 Safari/537.36")
	resp, err := h.apiClient.Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return ""
	}
	if vm := reVideoSrc.FindStringSubmatch(string(body)); len(vm) > 1 {
		return html.UnescapeString(strings.TrimSpace(vm[1]))
	}
	return ""
}
