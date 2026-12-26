package telegramarchive

import (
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
	if strings.TrimSpace(h.cfg.Token) == "" || target == "" {
		return 0, "", ""
	}
	apiURL := fmt.Sprintf("%s/bot%s/getChat?chat_id=%s", h.cfg.APIBaseURL, h.cfg.Token, url.QueryEscape(target))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiURL, nil)
	if err != nil {
		return 0, "", ""
	}
	resp, err := h.apiClient.Do(req)
	if err != nil {
		return 0, "", ""
	}
	defer resp.Body.Close()

	var parsed struct {
		OK     bool `json:"ok"`
		Result struct {
			ID       int64  `json:"id"`
			Title    string `json:"title"`
			Username string `json:"username"`
		} `json:"result"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil || !parsed.OK {
		return 0, "", ""
	}
	return parsed.Result.ID, strings.TrimSpace(parsed.Result.Title), strings.TrimSpace(parsed.Result.Username)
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
	SkippedTooLarge int
	PreviewDisabled bool
	PageTitle       string
	Message         string
}

// extractChannelVideos fetches https://t.me/s/<username> (up to 3 pages via Xray proxy)
// and extracts video posts & direct stream URLs into submissions with zero disk storage.
func (h *Handler) extractChannelVideos(ctx context.Context, ch *TelegramChannel) (extractReport, error) {
	var report extractReport
	uname := strings.TrimPrefix(strings.TrimSpace(ch.Username), "@")
	if uname == "" {
		report.Message = "کانال خصوصی بدون یوزرنیم است؛ ویدیوهای فورواردشده توسط ربات به صورت خودکار دریافت می‌شوند."
		return report, nil
	}

	status := "pending"
	if ch.AutoPublish {
		status = "approved"
	}

	nextURL := fmt.Sprintf("https://t.me/s/%s", url.PathEscape(uname))
	seenBefore := map[string]bool{}

	for page := 0; page < 3 && nextURL != ""; page++ {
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
			if videoURL == "" {
				if strings.Contains(block, "media_not_supported") || strings.Contains(block, "tgme_widget_message_video_player") {
					report.SkippedTooLarge++
				}
				continue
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

			kind := "movie"
			lowerCap := strings.ToLower(title + " " + caption)
			if strings.Contains(lowerCap, "سریال") || strings.Contains(lowerCap, "قسمت") || strings.Contains(lowerCap, "season") || strings.Contains(lowerCap, "episode") {
				kind = "series"
			}

			sub := Submission{
				TelegramChatID: ch.ChatID,
				TelegramMsgID:  msgID,
				Kind:           kind,
				Title:          title,
				Caption:        caption,
				SourceURL:      videoURL,
				FileType:       "video",
				Status:         status,
				AdminNote:      fmt.Sprintf("https://t.me/%s/%d", postUser, msgID),
			}

			if err := h.db.Clauses(clause.OnConflict{
				Columns:   []clause.Column{{Name: "telegram_chat_id"}, {Name: "telegram_msg_id"}},
				DoUpdates: clause.AssignmentColumns([]string{"source_url", "title", "caption", "updated_at"}),
			}).Create(&sub).Error; err == nil {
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
			report.Message = fmt.Sprintf("استخراج انجام شد: %d ویدیو با لینک پخش استریم ثبت شد.", report.Extracted)
		} else if report.SkippedTooLarge > 0 {
			report.Message = fmt.Sprintf(
				"در پیش‌نمایش وب @%s تعداد %d ویدیوی حجیم (>۲۰ مگابایت) دیده شد که تلگرام لینک وب آن را محدود کرده است. برای استریم فایل‌های حجیم، ربات تلگرام را در سرور تنظیم و ادمین کانال کنید.",
				uname, report.SkippedTooLarge,
			)
		} else {
			report.Message = fmt.Sprintf("ویدیوی قابل استریم در آخرین پست‌های کانال @%s یافت نشد.", uname)
		}
	}

	return report, nil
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
