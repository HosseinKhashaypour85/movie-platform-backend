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
	rePostBlock = regexp.MustCompile(`(?s)data-post="([^"/]+)/(\d+)"(.*?)(?:<div class="tgme_widget_message_wrap|$)`)
	reVideoSrc  = regexp.MustCompile(`<video[^>]+src="([^"]+)"`)
	reMsgText   = regexp.MustCompile(`(?s)<div class="tgme_widget_message_text[^"]*"[^>]*>(.*?)</div>`)
	reHTMLTags  = regexp.MustCompile(`<[^>]+>`)
	reDirectVid = regexp.MustCompile(`https?://[^\s"'<>]+\.(?:mp4|m3u8|mkv|webm)(?:\?[^\s"'<>]*)?`)
	rePageTitle = regexp.MustCompile(`(?s)<div class="tgme_channel_info_header_title"[^>]*>.*?<span[^>]*>(.*?)</span>`)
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

// extractChannelVideos fetches https://t.me/s/<username> (via Xray proxy when enabled)
// and extracts video posts & direct stream URLs into submissions with zero disk storage.
func (h *Handler) extractChannelVideos(ctx context.Context, ch *TelegramChannel) (int, string, error) {
	uname := strings.TrimPrefix(strings.TrimSpace(ch.Username), "@")
	if uname == "" {
		return 0, "", nil
	}

	previewURL := fmt.Sprintf("https://t.me/s/%s", url.PathEscape(uname))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, previewURL, nil)
	if err != nil {
		return 0, "", err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/124.0.0.0 Safari/537.36")

	resp, err := h.apiClient.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()

	bodyBytes, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return 0, "", err
	}
	pageHTML := string(bodyBytes)

	pageTitle := ""
	if m := rePageTitle.FindStringSubmatch(pageHTML); len(m) > 1 {
		pageTitle = strings.TrimSpace(html.UnescapeString(reHTMLTags.ReplaceAllString(m[1], "")))
	}

	matches := rePostBlock.FindAllStringSubmatch(pageHTML, -1)
	extracted := 0
	status := "pending"
	if ch.AutoPublish {
		status = "approved"
	}

	for _, m := range matches {
		if len(m) < 4 {
			continue
		}
		postUser := m[1]
		msgID, err := strconv.Atoi(m[2])
		if err != nil || msgID <= 0 {
			continue
		}
		block := m[3]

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
			extracted++
		}
	}

	return extracted, pageTitle, nil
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
