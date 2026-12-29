package telegramarchive

import (
	"context"
	"fmt"
	"strconv"
	"strings"
)

type uploadSession struct {
	Kind        string // "movie" | "series" | "music" | "book"
	SeriesKey   string
	Season      int
	NextEpisode int
	PosterURL   string
	Caption     string
	Count       int
}

func (b *Bot) getUploadSession(userID int64) *uploadSession {
	b.modeMu.Lock()
	defer b.modeMu.Unlock()
	if b.uploadModes == nil {
		return nil
	}
	s := b.uploadModes[userID]
	if s == nil {
		return nil
	}
	cp := *s
	return &cp
}

func (b *Bot) setUploadSession(userID int64, s *uploadSession) {
	b.modeMu.Lock()
	defer b.modeMu.Unlock()
	if b.uploadModes == nil {
		b.uploadModes = make(map[int64]*uploadSession)
	}
	if s == nil {
		delete(b.uploadModes, userID)
		return
	}
	b.uploadModes[userID] = s
}

func (b *Bot) updateUploadSession(userID int64, fn func(s *uploadSession)) *uploadSession {
	b.modeMu.Lock()
	defer b.modeMu.Unlock()
	if b.uploadModes == nil || b.uploadModes[userID] == nil {
		return nil
	}
	fn(b.uploadModes[userID])
	cp := *b.uploadModes[userID]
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
	return map[string]any{
		"inline_keyboard": [][]map[string]any{
			{
				{"text": label, "callback_data": "mode:exit"},
				{"text": "🔄 تغییر نوع محتوا", "callback_data": "mode:menu"},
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
		b.clearEditState(userID)
		b.answerCallback(ctx, cq.ID, "انتخاب نوع محتوا")
		txt := "📤 ابتدا نوع محتوایی که می‌خواهید ارسال کنید را انتخاب کنید:"
		if msgID > 0 {
			_ = b.editMessageText(ctx, chatID, msgID, txt, uploadModePickerKeyboard())
		} else {
			_ = b.sendMessageWithMarkup(ctx, chatID, txt, uploadModePickerKeyboard())
		}

	case "exit":
		prev := b.getUploadSession(userID)
		b.setUploadSession(userID, nil)
		b.clearEditState(userID)
		b.answerCallback(ctx, cq.ID, "حالت دسته‌ای بسته شد ✅")
		summary := "✅ حالت ارسال دسته‌ای به پایان رسید."
		if prev != nil && prev.Kind == "series" && prev.SeriesKey != "" {
			summary = fmt.Sprintf("✅ ارسال سریال «%s» به پایان رسید (%d قسمت در این نوبت ثبت شد).\nهمه قسمت‌ها زیر یک سریال واحد در سایت و اپ در دسترس هستند.", prev.SeriesKey, prev.Count)
		}
		_ = b.sendMessageWithMarkup(ctx, chatID, summary, uploadModePickerKeyboard())

	case "movie", "music", "book":
		b.clearEditState(userID)
		b.setUploadSession(userID, &uploadSession{Kind: subAction, Season: 1, NextEpisode: 1})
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

	case "series":
		b.clearEditState(userID)
		b.answerCallback(ctx, cq.ID, "حالت ارسال سریال")
		txt, kb := b.buildSeriesModeMenu()
		if msgID > 0 {
			_ = b.editMessageText(ctx, chatID, msgID, txt, kb)
		} else {
			_ = b.sendMessageWithMarkup(ctx, chatID, txt, kb)
		}

	case "series_new":
		b.setEditState(userID, editState{SubID: 0, Field: "mode_series_name"})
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
		b.setUploadSession(userID, &uploadSession{
			Kind:        "series",
			SeriesKey:   sample.SeriesKey,
			Season:      season,
			NextEpisode: nextEp,
			PosterURL:   poster,
			Caption:     sample.Caption,
		})
		b.answerCallback(ctx, cq.ID, "آماده دریافت قسمت‌ها ✅")
		txt := fmt.Sprintf(
			"📺 حالت ارسال دسته‌ای سریال «%s» فعال شد!\n\n"+
				"🔢 قسمت بعدی: فصل %d، قسمت %d\n"+
				"📤 حالا تمام قسمت‌های سریال را پشت سر هم فوروارد کنید؛ همه به‌صورت خودکار و منظم زیر همین سریال ذخیره و منتشر می‌شوند.",
			sample.SeriesKey, season, nextEp,
		)
		if msgID > 0 {
			_ = b.editMessageText(ctx, chatID, msgID, txt, activeBatchKeyboard("series"))
		} else {
			_ = b.sendMessageWithMarkup(ctx, chatID, txt, activeBatchKeyboard("series"))
		}
	}
}
