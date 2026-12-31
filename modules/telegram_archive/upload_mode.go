package telegramarchive

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

var (
	qualityRegex = regexp.MustCompile(`(?i)\b(2160p|4k|1080p|720p|480p|360p|240p|uhd|fhd|hd)\b`)
	age18Regex   = regexp.MustCompile(`(?i)(18\+|21\+|24\+|25\+|\+18|\+21|\+24|\+25|بزرگسال|محدودیت\s*سنی|ممنوعه|اروتیک)`)
)

func detectAgeRating(raw string) string {
	if age18Regex.MatchString(raw) {
		return "18+"
	}
	return "16+"
}

func normalizeQuality(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	switch s {
	case "2160p", "4k", "uhd":
		return "4K"
	case "1080p", "1080", "fhd", "fullhd":
		return "1080p"
	case "720p", "720":
		return "720p"
	case "480p", "480":
		return "480p"
	case "360p", "360":
		return "360p"
	case "240p", "240":
		return "240p"
	case "hd":
		return "HD"
	default:
		if s == "" {
			return "HD"
		}
		return strings.ToUpper(s)
	}
}

func detectQuality(raw string) string {
	m := qualityRegex.FindStringSubmatch(raw)
	if len(m) >= 2 {
		return normalizeQuality(m[1])
	}
	return "HD"
}

func qualityRank(q string) int {
	switch normalizeQuality(q) {
	case "4K":
		return 60
	case "1080p":
		return 50
	case "720p":
		return 40
	case "HD":
		return 35
	case "480p":
		return 30
	case "360p":
		return 20
	case "240p":
		return 10
	default:
		return 25
	}
}

func normalizeAgeRating(raw string) string {
	s := strings.ToUpper(strings.TrimSpace(raw))
	switch s {
	case "G", "ALL", "همه", "کودک":
		return "G"
	case "7+", "7", "۷+":
		return "7+"
	case "12+", "12", "۱۲+", "13+":
		return "12+"
	case "16+", "16", "۱۶+", "15+":
		return "16+"
	case "18+", "18", "۱۸+":
		return "18+"
	default:
		return "16+"
	}
}

type uploadSession struct {
	Kind           string // "movie" | "series" | "music" | "book"
	IsAnime        bool
	SeriesKey      string
	Season         int
	CurrentEpisode int
	NextEpisode    int
	SameEpisode    bool
	AgeRating      string
	PosterURL      string
	Caption        string
	Count          int
}

func chatUserKey(chatID, userID int64) string {
	return fmt.Sprintf("%d:%d", chatID, userID)
}

func (b *Bot) getUploadSession(chatID, userID int64) *uploadSession {
	b.modeMu.Lock()
	defer b.modeMu.Unlock()
	if b.uploadModes == nil {
		return nil
	}
	s := b.uploadModes[chatUserKey(chatID, userID)]
	if s == nil {
		return nil
	}
	cp := *s
	return &cp
}

func (b *Bot) setUploadSession(chatID, userID int64, s *uploadSession) {
	b.modeMu.Lock()
	defer b.modeMu.Unlock()
	if b.uploadModes == nil {
		b.uploadModes = make(map[string]*uploadSession)
	}
	key := chatUserKey(chatID, userID)
	if s == nil {
		delete(b.uploadModes, key)
		return
	}
	b.uploadModes[key] = s
}

func (b *Bot) updateUploadSession(chatID, userID int64, fn func(s *uploadSession)) *uploadSession {
	b.modeMu.Lock()
	defer b.modeMu.Unlock()
	key := chatUserKey(chatID, userID)
	if b.uploadModes == nil || b.uploadModes[key] == nil {
		return nil
	}
	fn(b.uploadModes[key])
	cp := *b.uploadModes[key]
	return &cp
}

func uploadModePickerKeyboard() map[string]any {
	return map[string]any{
		"inline_keyboard": [][]map[string]any{
			{
				{"text": "🎬 ارسال فیلم", "callback_data": "mode:movie"},
				{"text": "📺 ارسال سریال (دسته‌ای)", "callback_data": "mode:series"},
			},
			{
				{"text": "🎌 ارسال انیمه (دسته‌ای)", "callback_data": "mode:anime"},
			},
			{
				{"text": "🎵 ارسال موزیک", "callback_data": "mode:music"},
				{"text": "📚 ارسال کتاب", "callback_data": "mode:book"},
			},
			{
				{"text": "⚙️ تنظیمات و شخصی‌سازی ربات", "callback_data": "cfg:open"},
			},
		},
	}
}

func activeBatchKeyboard(kind string) map[string]any {
	label := "🏁 پایان حالت ارسال دسته‌ای"
	if kind == "series" {
		label = "🏁 پایان ارسال سریال"
	}
	rows := [][]map[string]any{}
	if kind == "series" {
		rows = append(rows, []map[string]any{
			{"text": "🔞 تغییر رده سنی", "callback_data": "mode:age_menu"},
		})
	}
	rows = append(rows, []map[string]any{
		{"text": label, "callback_data": "mode:exit"},
		{"text": "🔄 تغییر نوع محتوا", "callback_data": "mode:menu"},
	})
	return map[string]any{
		"inline_keyboard": rows,
	}
}

func seriesBatchEpisodeKeyboard(currentEp int, ageRating string) map[string]any {
	if currentEp <= 0 {
		currentEp = 1
	}
	return map[string]any{
		"inline_keyboard": [][]map[string]any{
			{
				{"text": fmt.Sprintf("➕ کیفیت دیگر برای قسمت %d", currentEp), "callback_data": "mode:same_ep"},
				{"text": fmt.Sprintf("⏭ قسمت بعدی (%d)", currentEp+1), "callback_data": "mode:next_ep"},
			},
			{
				{"text": fmt.Sprintf("🔞 رده سنی (%s)", normalizeAgeRating(ageRating)), "callback_data": "mode:age_menu"},
				{"text": "🏁 پایان ارسال سریال", "callback_data": "mode:exit"},
			},
		},
	}
}

func ageRatingPickerKeyboard() map[string]any {
	return map[string]any{
		"inline_keyboard": [][]map[string]any{
			{
				{"text": "👶 همه سنین (G)", "callback_data": "mode:age:G"},
				{"text": "🧒 بالای ۷ سال (7+)", "callback_data": "mode:age:7+"},
			},
			{
				{"text": "🧑 بالای ۱۲ سال (12+)", "callback_data": "mode:age:12+"},
				{"text": "🎬 بالای ۱۶ سال (16+)", "callback_data": "mode:age:16+"},
			},
			{
				{"text": "🔞 بالای ۱۸ سال (18+)", "callback_data": "mode:age:18+"},
			},
		},
	}
}

func (b *Bot) buildSeriesModeMenu() (string, map[string]any) {
	existing := b.listExistingSeries(0)
	rows := make([][]map[string]any, 0, len(existing)+3)
	rows = append(rows, []map[string]any{
		{"text": "➕ شروع سریال جدید (وارد کردن نام)", "callback_data": "mode:series_new"},
	})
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
				"text":          fmt.Sprintf("📺 ادامه «%s» (از فصل %d قسمت %d)", s.SeriesKey, sec, nextEp),
				"callback_data": fmt.Sprintf("mode:series_pick:%d", s.SampleID),
			},
		})
	}
	rows = append(rows, []map[string]any{
		{"text": "🔙 بازگشت به منوی انتخاب نوع", "callback_data": "mode:menu"},
	})
	text := "📺 حالت ارسال دسته‌ای سریال\n\n" +
		"ابتدا نام سریال جدید را ثبت کنید یا یکی از سریال‌های موجود را انتخاب کنید.\n" +
		"پس از انتخاب، می‌توانید پوستر و سپس تمام قسمت‌ها را پشت سر هم فوروارد کنید تا همه زیر یک سریال واحد ثبت شوند:"
	return text, map[string]any{"inline_keyboard": rows}
}

func (b *Bot) handleModeCallback(ctx context.Context, cq *CallbackQuery, parts []string) {
	userID := cq.From.ID
	chatID := userID
	msgID := 0
	if cq.Message != nil {
		chatID = cq.Message.Chat.ID
		msgID = cq.Message.MessageID
	}
	subAction := parts[1]

	switch subAction {
	case "menu":
		b.clearEditState(chatID, userID)
		b.answerCallback(ctx, cq.ID, "انتخاب نوع محتوا")
		txt := "📤 ابتدا نوع محتوایی که می‌خواهید ارسال کنید را انتخاب کنید:"
		if msgID > 0 {
			_ = b.editMessageText(ctx, chatID, msgID, txt, uploadModePickerKeyboard())
		} else {
			_ = b.sendMessageWithMarkup(ctx, chatID, txt, uploadModePickerKeyboard())
		}

	case "exit":
		prev := b.getUploadSession(chatID, userID)
		b.setUploadSession(chatID, userID, nil)
		b.clearEditState(chatID, userID)
		b.answerCallback(ctx, cq.ID, "حالت دسته‌ای بسته شد ✅")
		summary := "✅ حالت ارسال دسته‌ای به پایان رسید."
		if prev != nil && prev.Kind == "series" && prev.SeriesKey != "" {
			summary = fmt.Sprintf("✅ ارسال «%s» به پایان رسید (%d قسمت در این نوبت ثبت شد).", prev.SeriesKey, prev.Count)
		}
		_ = b.sendMessageWithMarkup(ctx, chatID, summary, uploadModePickerKeyboard())

	case "movie", "music", "book":
		b.clearEditState(chatID, userID)
		b.setUploadSession(chatID, userID, &uploadSession{Kind: subAction, Season: 1, NextEpisode: 1})
		b.answerCallback(ctx, cq.ID, "حالت "+kindLabelFa(subAction)+" فعال شد ✅")
		txt := fmt.Sprintf(
			"✅ حالت ارسال روی «%s» تنظیم شد.\n\n"+
				"حالا می‌توانید پیام اول (پوستر و توضیحات) و پیام دوم (فایل) را بفرستید تا دقیقاً در بخش %s ثبت شود.",
			kindLabelFa(subAction), kindLabelFa(subAction),
		)
		if msgID > 0 {
			_ = b.editMessageText(ctx, chatID, msgID, txt, activeBatchKeyboard(subAction))
		} else {
			_ = b.sendMessageWithMarkup(ctx, chatID, txt, activeBatchKeyboard(subAction))
		}

	case "anime":
		b.clearEditState(chatID, userID)
		b.setEditState(chatID, userID, editState{SubID: 0, Field: "mode_anime_name"})
		b.answerCallback(ctx, cq.ID, "نام انیمه را بفرستید")
		_ = b.sendMessage(ctx, chatID, "🎌 نام انیمه جدید را بنویسید (مثلاً: اتک آن تایتان):")

	case "series":
		b.clearEditState(chatID, userID)
		b.answerCallback(ctx, cq.ID, "حالت ارسال سریال")
		txt, kb := b.buildSeriesModeMenu()
		if msgID > 0 {
			_ = b.editMessageText(ctx, chatID, msgID, txt, kb)
		} else {
			_ = b.sendMessageWithMarkup(ctx, chatID, txt, kb)
		}

	case "series_new":
		b.setEditState(chatID, userID, editState{SubID: 0, Field: "mode_series_name"})
		b.answerCallback(ctx, cq.ID, "نام سریال را بفرستید")
		_ = b.sendMessage(ctx, chatID, "📺 نام سریال جدید را بنویسید (مثلاً: پوست شیر):")

	case "series_pick":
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
		var latest Submission
		_ = b.db.Where("kind = ? AND series_key = ?", "series", sample.SeriesKey).
			Order("season_number DESC, episode_number DESC").
			First(&latest).Error
		season := latest.SeasonNumber
		if season <= 0 {
			season = 1
		}
		nextEp := latest.EpisodeNumber + 1
		if nextEp <= 0 {
			nextEp = 1
		}
		poster := resolvePosterFromNote(sample.AdminNote)
		if poster == "" {
			poster = resolvePosterFromNote(latest.AdminNote)
		}
		age := normalizeAgeRating(sample.AgeRating)
		b.setUploadSession(chatID, userID, &uploadSession{
			Kind:           "series",
			SeriesKey:      sample.SeriesKey,
			Season:         season,
			CurrentEpisode: latest.EpisodeNumber,
			NextEpisode:    nextEp,
			AgeRating:      age,
			PosterURL:      poster,
			Caption:        sample.Caption,
		})
		b.answerCallback(ctx, cq.ID, "آماده دریافت قسمت‌ها ✅")
		txt := fmt.Sprintf(
			"📺 حالت ارسال دسته‌ای سریال «%s» فعال شد!\n\n"+
				"🔢 قسمت بعدی: فصل %d، قسمت %d\n"+
				"🔞 رده سنی: %s\n"+
				"🎞 چندکیفیتی خودکار: اگر برای یک قسمت چند کیفیت (480p / 720p / 1080p) بفرستید، همه زیر همان قسمت قرار می‌گیرند.\n\n"+
				"📤 حالا قسمت‌ها را پشت سر هم فوروارد کنید:",
			sample.SeriesKey, season, nextEp, age,
		)
		if msgID > 0 {
			_ = b.editMessageText(ctx, chatID, msgID, txt, activeBatchKeyboard("series"))
		} else {
			_ = b.sendMessageWithMarkup(ctx, chatID, txt, activeBatchKeyboard("series"))
		}

	case "age_menu":
		b.answerCallback(ctx, cq.ID, "انتخاب رده سنی")
		txt := "🔞 رده سنی این سریال را انتخاب کنید (روی تمام قسمت‌های بعدی اعمال می‌شود):"
		if msgID > 0 {
			_ = b.editMessageText(ctx, chatID, msgID, txt, ageRatingPickerKeyboard())
		} else {
			_ = b.sendMessageWithMarkup(ctx, chatID, txt, ageRatingPickerKeyboard())
		}

	case "age":
		if len(parts) < 3 {
			return
		}
		age := normalizeAgeRating(parts[2])
		sess := b.updateUploadSession(chatID, userID, func(s *uploadSession) {
			s.AgeRating = age
		})
		b.answerCallback(ctx, cq.ID, "رده سنی "+age+" ثبت شد ✅")
		seriesName := ""
		if sess != nil {
			seriesName = sess.SeriesKey
		}
		txt := fmt.Sprintf(
			"✅ «%s» با رده سنی «%s» آماده دریافت است!\n\n"+
				"۱) اگر پوستر و توضیحات دارید، اول عکس پوستر را بفرستید تا روی همه قسمت‌ها اعمال شود.\n"+
				"۲) تمام قسمت‌ها و کیفیت‌های مختلف (480p / 720p / 1080p) را پشت سر هم فوروارد کنید.\n"+
				"🎞 اگر چند فایل مربوط به یک قسمت باشند، خودکار زیر همان قسمت به عنوان کیفیت‌های مختلف ثبت می‌شوند!",
			seriesName, age,
		)
		if msgID > 0 {
			_ = b.editMessageText(ctx, chatID, msgID, txt, activeBatchKeyboard("series"))
		} else {
			_ = b.sendMessageWithMarkup(ctx, chatID, txt, activeBatchKeyboard("series"))
		}

	case "same_ep":
		sess := b.updateUploadSession(chatID, userID, func(s *uploadSession) {
			if s.CurrentEpisode <= 0 {
				s.CurrentEpisode = 1
			}
			s.SameEpisode = true
		})
		if sess == nil {
			b.answerCallback(ctx, cq.ID, "جلسه ارسال فعال نیست")
			return
		}
		b.answerCallback(ctx, cq.ID, fmt.Sprintf("فایل بعدی به قسمت %d اضافه می‌شود ✅", sess.CurrentEpisode))
		_ = b.sendMessageWithMarkup(
			ctx,
			chatID,
			fmt.Sprintf("🎞 فایل بعدی که بفرستید به عنوان کیفیت جدید برای «فصل %d، قسمت %d» سریال «%s» ثبت می‌شود.", sess.Season, sess.CurrentEpisode, sess.SeriesKey),
			activeBatchKeyboard("series"),
		)

	case "next_ep":
		sess := b.updateUploadSession(chatID, userID, func(s *uploadSession) {
			s.SameEpisode = false
			if s.NextEpisode <= s.CurrentEpisode {
				s.NextEpisode = s.CurrentEpisode + 1
			}
		})
		if sess == nil {
			b.answerCallback(ctx, cq.ID, "جلسه ارسال فعال نیست")
			return
		}
		b.answerCallback(ctx, cq.ID, fmt.Sprintf("آماده دریافت قسمت %d ✅", sess.NextEpisode))
		_ = b.sendMessageWithMarkup(
			ctx,
			chatID,
			fmt.Sprintf("⏭ آماده دریافت «فصل %d، قسمت %d» سریال «%s» (رده سنی %s).", sess.Season, sess.NextEpisode, sess.SeriesKey, normalizeAgeRating(sess.AgeRating)),
			activeBatchKeyboard("series"),
		)
	}
}
