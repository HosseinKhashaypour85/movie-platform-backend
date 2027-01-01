package telegramarchive

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

type BotSettings struct {
	WelcomeText    string            `json:"welcome_text"`
	AutoPublish    bool              `json:"auto_publish"`
	AutoCleanTitle bool              `json:"auto_clean_title"`
	AutoFeatured   bool              `json:"auto_featured"`
	DefaultKind    string            `json:"default_kind"`
	CaptionFooter  string            `json:"caption_footer"`
	ExtraAdminIDs  []int64           `json:"extra_admin_ids"`
	SubAdminIDs    []int64           `json:"sub_admin_ids,omitempty"`
	GroupBindings  map[string]string `json:"group_bindings,omitempty"`
}

func defaultBotSettings() BotSettings {
	return BotSettings{
		WelcomeText: "🎬 ربات هوشمند آرشیو ابری گیت\n\n" +
			"هر فیلم، سریال، موزیک یا کتاب (PDF/EPUB) را اینجا یا در کانال فوروارد کنید.\n" +
			"می‌توانید ابتدا پوستر و توضیحات و سپس فایل فیلم را بفرستید تا خودکار به هم متصل شوند.\n\n" +
			"⚙️ برای شخصی‌سازی تنظیمات ربات دستور /settings را بزنید.",
		AutoPublish:    false,
		AutoCleanTitle: true,
		AutoFeatured:   false,
		DefaultKind:    "movie",
		CaptionFooter:  "",
		ExtraAdminIDs:  []int64{5511971794},
	}
}

func botSettingsPath() string {
	dir := strings.TrimSpace(os.Getenv("UPLOAD_DIR"))
	if dir == "" {
		dir = "/app/uploads"
	}
	return filepath.Join(dir, "bot_settings.json")
}

func loadBotSettings() BotSettings {
	def := defaultBotSettings()
	data, err := os.ReadFile(botSettingsPath())
	if err != nil {
		return def
	}
	var loaded BotSettings
	if err := json.Unmarshal(data, &loaded); err != nil {
		return def
	}
	if strings.TrimSpace(loaded.WelcomeText) == "" {
		loaded.WelcomeText = def.WelcomeText
	}
	if loaded.DefaultKind != "movie" && loaded.DefaultKind != "series" && loaded.DefaultKind != "music" && loaded.DefaultKind != "book" {
		loaded.DefaultKind = "movie"
	}
	return loaded
}

func (b *Bot) saveSettingsLocked() {
	path := botSettingsPath()
	_ = os.MkdirAll(filepath.Dir(path), 0o755)
	if data, err := json.MarshalIndent(b.settings, "", "  "); err == nil {
		_ = os.WriteFile(path, data, 0o644)
	}
}

func (b *Bot) getSettings() BotSettings {
	b.settingsMu.RLock()
	defer b.settingsMu.RUnlock()
	cp := b.settings
	cp.ExtraAdminIDs = append([]int64(nil), b.settings.ExtraAdminIDs...)
	cp.SubAdminIDs = append([]int64(nil), b.settings.SubAdminIDs...)
	if len(b.settings.GroupBindings) > 0 {
		cp.GroupBindings = make(map[string]string, len(b.settings.GroupBindings))
		for k, v := range b.settings.GroupBindings {
			cp.GroupBindings[k] = v
		}
	}
	return cp
}

func groupCategoryLabelFa(cat string) string {
	if strings.HasPrefix(cat, "custom:") {
		name := strings.TrimSpace(strings.TrimPrefix(cat, "custom:"))
		if name != "" {
			return "🏷 " + name
		}
	}
	switch cat {
	case "anime":
		return "🎌 انیمه"
	case "series":
		return "📺 سریال"
	case "movie":
		return "🎬 فیلم"
	case "music":
		return "🎵 موزیک"
	case "book":
		return "📚 کتاب"
	default:
		return "📂 خودکار"
	}
}

// resolveGroupCategory returns the explicit /bind category for the specific Forum Topic (or group),
// or auto-detects from the group's Telegram title.
func (b *Bot) resolveGroupCategory(chatID int64, threadID int, chatTitle string) string {
	s := b.getSettings()
	if s.GroupBindings != nil {
		if threadID > 0 {
			if bound, ok := s.GroupBindings[topicKey(chatID, threadID)]; ok && bound != "" {
				return bound
			}
		}
		if bound, ok := s.GroupBindings[strconv.FormatInt(chatID, 10)]; ok && bound != "" {
			return bound
		}
	}
	low := strings.ToLower(strings.TrimSpace(chatTitle))
	switch {
	case strings.Contains(low, "انیمه") || strings.Contains(low, "انيمه") || strings.Contains(low, "anime"):
		return "anime"
	case strings.Contains(low, "سریال") || strings.Contains(low, "سريال") || strings.Contains(low, "series"):
		return "series"
	case strings.Contains(low, "فیلم") || strings.Contains(low, "فيلم") || strings.Contains(low, "movie"):
		return "movie"
	case strings.Contains(low, "موزیک") || strings.Contains(low, "موزيك") || strings.Contains(low, "آهنگ") || strings.Contains(low, "music"):
		return "music"
	case strings.Contains(low, "کتاب") || strings.Contains(low, "رمان") || strings.Contains(low, "book"):
		return "book"
	default:
		return ""
	}
}

func groupBindKeyboard() map[string]any {
	return map[string]any{
		"inline_keyboard": [][]map[string]any{
			{
				{"text": "🎬 گروه فیلم", "callback_data": "grp:movie"},
				{"text": "📺 گروه سریال", "callback_data": "grp:series"},
			},
			{
				{"text": "🎌 گروه انیمه", "callback_data": "grp:anime"},
				{"text": "✏️ کاستوم (دلخواه)", "callback_data": "grp:custom"},
			},
			{
				{"text": "🎵 گروه موزیک", "callback_data": "grp:music"},
				{"text": "📚 گروه کتاب", "callback_data": "grp:book"},
			},
		},
	}
}

func (b *Bot) handleGroupBindCallback(ctx context.Context, cq *CallbackQuery, cat string) {
	if !b.isAdmin(cq.From.ID) {
		b.answerCallback(ctx, cq.ID, "⛔ تنظیم نوع گروه فقط در اختیار مدیر اصلی است")
		return
	}
	if cq.Message == nil {
		return
	}
	chatID := cq.Message.Chat.ID
	msgID := cq.Message.MessageID
	if cat == "custom" {
		b.setEditState(chatID, cq.From.ID, editState{SubID: 0, Field: "grp_custom_bind"})
		b.answerCallback(ctx, cq.ID, "نام دسته‌بندی را بنویسید")
		_ = b.sendMessage(ctx, chatID, "✏️ نام دسته‌بندی دلخواه برای این تاپیک/گروه را بنویسید و بفرستید (مثلاً: مستند، انیمیشن، فیلم کره‌ای، استندآپ و...):")
		return
	}
	if cat != "movie" && cat != "series" && cat != "anime" && cat != "music" && cat != "book" {
		b.answerCallback(ctx, cq.ID, "نوع نامعتبر")
		return
	}
	bindKey := topicKey(chatID, threadIDFromCtx(ctx))
	b.updateSettings(func(s *BotSettings) {
		if s.GroupBindings == nil {
			s.GroupBindings = make(map[string]string)
		}
		s.GroupBindings[bindKey] = cat
	})
	b.answerCallback(ctx, cq.ID, "نوع تاپیک/گروه ثبت شد ✅")
	txt := fmt.Sprintf(
		"✅ این بخش با موفقیت روی حالت «%s» قفل شد!\n\n"+
			"از این پس هر فایلی که ادمین‌ها در همین تاپیک/گروه بفرستند، به‌صورت خودکار با همین دسته‌بندی ثبت شده و برای تایید نهایی به پی‌وی مدیر اصلی ارسال می‌شود.",
		groupCategoryLabelFa(cat),
	)
	if msgID > 0 {
		_ = b.editMessageText(ctx, chatID, msgID, txt, nil)
	} else {
		_ = b.sendMessage(ctx, chatID, txt)
	}
}

func (b *Bot) updateSettings(fn func(s *BotSettings)) BotSettings {
	b.settingsMu.Lock()
	defer b.settingsMu.Unlock()
	fn(&b.settings)
	b.saveSettingsLocked()
	cp := b.settings
	cp.ExtraAdminIDs = append([]int64(nil), b.settings.ExtraAdminIDs...)
	return cp
}

func (b *Bot) isAdmin(userID int64) bool {
	if b.cfg.AdminIDs[userID] {
		return true
	}
	b.settingsMu.RLock()
	defer b.settingsMu.RUnlock()
	for _, id := range b.settings.ExtraAdminIDs {
		if id == userID {
			return true
		}
	}
	return false
}

func (b *Bot) allAdminIDs() []int64 {
	set := make(map[int64]bool)
	for id := range b.cfg.AdminIDs {
		set[id] = true
	}
	b.settingsMu.RLock()
	for _, id := range b.settings.ExtraAdminIDs {
		set[id] = true
	}
	b.settingsMu.RUnlock()
	out := make([]int64, 0, len(set))
	for id := range set {
		out = append(out, id)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

func (b *Bot) isSubAdmin(userID int64) bool {
	if userID <= 0 {
		return false
	}
	b.settingsMu.RLock()
	defer b.settingsMu.RUnlock()
	for _, id := range b.settings.SubAdminIDs {
		if id == userID {
			return true
		}
	}
	return false
}

var (
	reQuotedTitle  = regexp.MustCompile(`["«《]([^"»》]{2,80})["»》]`)
	reTitleNoise   = regexp.MustCompile(`(?i)(?:دانلود\s+فیلم|فایل\s+فیلم|فیلم\s+قدیمی|فیلم\s+سینمایی|ایرانی[_\s]قدیمی|عنوان\s+ویدیو\s*:?|نام\s+فیلم\s*:?|کیفیت\s+\S+|#\S+)`)
	reLeadingIcons = regexp.MustCompile(`^[^\p{L}\p{N}]+`)
)

// cleanMovieTitle extracts ONLY the clean movie name when AutoCleanTitle is enabled.
var (
	reForbiddenPrefix = regexp.MustCompile(`^(?:دانلود\s*)?(?:فایل\s*)?(?:فیلم\s*قدیمی|فیلم\s*کوتاه|فیلم\s*بزرگسالان|فیلم\s*ممنوعه|فیلم|ممنوعه|رمان)\s*[:：\-]?\s*`)
	reTitleQualityTag = regexp.MustCompile(`(?i)(?:\(\s*(?:2160p|4k|1080p|720p|480p|360p)\s*\)|\b(?:2160p|4k|1080p|720p|480p|360p)\b)`)
)

func cleanMovieTitle(raw string) string {
	s := stripForeignLinks(raw)
	if s == "" {
		return "بدون عنوان"
	}
	if m := reQuotedTitle.FindStringSubmatch(s); len(m) == 2 {
		q := strings.TrimSpace(stripEmojis(m[1]))
		if len([]rune(q)) >= 2 && q != "ممنوعه" && q != "فیلم ممنوعه" {
			return truncateRunes(q, 120)
		}
	}
	lines := strings.Split(s, "\n")
	for _, ln := range lines {
		cand := reForbiddenPrefix.ReplaceAllString(strings.TrimSpace(ln), "")
		cand = reTitleNoise.ReplaceAllString(cand, " ")
		cand = reTitleQualityTag.ReplaceAllString(cand, " ")
		cand = reLeadingIcons.ReplaceAllString(cand, "")
		cand = strings.Trim(cand, " \"'«»《》“”-–—|:،,.\t!؟?")
		cand = strings.Join(strings.Fields(cand), " ")
		if cand != "" && cand != "ممنوعه" && cand != "فیلم ممنوعه" && cand != "فیلم" && cand != "رمان" {
			return truncateRunes(cand, 120)
		}
	}
	return "بدون عنوان"
}

func onOffFa(v bool) string {
	if v {
		return "✅ فعال"
	}
	return "❌ غیرفعال"
}

func (b *Bot) settingsCardText() string {
	s := b.getSettings()
	admins := b.allAdminIDs()
	adminStrs := make([]string, 0, len(admins))
	for _, id := range admins {
		adminStrs = append(adminStrs, strconv.FormatInt(id, 10))
	}
	subStrs := make([]string, 0, len(s.SubAdminIDs))
	for _, id := range s.SubAdminIDs {
		subStrs = append(subStrs, strconv.FormatInt(id, 10))
	}
	subPreview := "ندارد"
	if len(subStrs) > 0 {
		subPreview = strings.Join(subStrs, " ، ")
	}
	footerPreview := s.CaptionFooter
	if footerPreview == "" {
		footerPreview = "ندارد"
	}
	pCount := b.pendingCount()
	return fmt.Sprintf(
		"⚙️ تنظیمات و شخصی‌سازی ربات گیت\n\n"+
			"⏳ در انتظار تأیید (pending): %d مورد\n"+
			"⚡ انتشار خودکار بدون تأیید: %s\n"+
			"🧹 پاکسازی خودکار عنوان (فقط اسم فیلم): %s\n"+
			"⭐ افزودن خودکار به کاروسل ویژه: %s\n"+
			"📂 نوع پیش‌فرض محتوا: %s\n"+
			"🏷 امضای خودکار توضیحات: %s\n"+
			"👥 ادمین‌های اصلی (تایید نهایی): %s\n"+
			"📤 شبه‌ادمین‌ها (فقط آپلود بدون تایید نهایی): %s",
		pCount,
		onOffFa(s.AutoPublish),
		onOffFa(s.AutoCleanTitle),
		onOffFa(s.AutoFeatured),
		kindLabelFa(s.DefaultKind),
		truncateRunes(footerPreview, 60),
		strings.Join(adminStrs, " ، "),
		subPreview,
	)
}

func (b *Bot) settingsCardKeyboard() map[string]any {
	s := b.getSettings()
	pCount := b.pendingCount()
	return map[string]any{
		"inline_keyboard": [][]map[string]any{
			{
				{"text": "⚡ انتشار خودکار: " + onOffFa(s.AutoPublish), "callback_data": "cfg:toggle_autopub"},
			},
			{
				{"text": "🧹 پاکسازی خودکار عنوان: " + onOffFa(s.AutoCleanTitle), "callback_data": "cfg:toggle_clean"},
			},
			{
				{"text": "⭐ ویژه کاروسل خودکار: " + onOffFa(s.AutoFeatured), "callback_data": "cfg:toggle_featured"},
			},
			{
				{"text": "📂 تغییر نوع پیش‌فرض (" + kindLabelFa(s.DefaultKind) + ")", "callback_data": "cfg:cycle_kind"},
			},
			{
				{"text": "📝 ویرایش پیام خوش‌آمد", "callback_data": "cfg:edit_welcome"},
				{"text": "🏷 ویرایش امضای توضیحات", "callback_data": "cfg:edit_footer"},
			},
			{
				{"text": "➕ افزودن ادمین اصلی", "callback_data": "cfg:add_admin"},
				{"text": "➖ حذف ادمین اصلی", "callback_data": "cfg:rem_admin"},
			},
			{
				{"text": "📤 افزودن شبه‌ادمین", "callback_data": "cfg:add_subadmin"},
				{"text": "🗑 حذف شبه‌ادمین", "callback_data": "cfg:rem_subadmin"},
			},
			{
				{"text": fmt.Sprintf("⏳ لیست pending (%d)", pCount), "callback_data": "cfg:list_pending"},
				{"text": fmt.Sprintf("✅ تأیید همگانی (%d)", pCount), "callback_data": "pub_all"},
			},
			{
				{"text": "🔄 بازگشت به پیش‌فرض", "callback_data": "cfg:reset"},
			},
		},
	}
}

func (b *Bot) handleSettingsCallback(ctx context.Context, cq *CallbackQuery, action string) {
	userID := cq.From.ID
	chatID := userID
	msgID := 0
	if cq.Message != nil {
		chatID = cq.Message.Chat.ID
		msgID = cq.Message.MessageID
	}

	switch action {
	case "open":
		b.answerCallback(ctx, cq.ID, "⚙️ تنظیمات ربات")
		_ = b.sendMessageWithMarkup(ctx, chatID, b.settingsCardText(), b.settingsCardKeyboard())
		return
	case "list_pending":
		b.answerCallback(ctx, cq.ID, "⏳ در حال دریافت لیست pending...")
		b.sendPendingList(ctx, chatID)
		return
	case "toggle_autopub":
		b.updateSettings(func(s *BotSettings) { s.AutoPublish = !s.AutoPublish })
		b.answerCallback(ctx, cq.ID, "به‌روزرسانی شد ✅")
	case "toggle_clean":
		b.updateSettings(func(s *BotSettings) { s.AutoCleanTitle = !s.AutoCleanTitle })
		b.answerCallback(ctx, cq.ID, "به‌روزرسانی شد ✅")
	case "toggle_featured":
		b.updateSettings(func(s *BotSettings) { s.AutoFeatured = !s.AutoFeatured })
		b.answerCallback(ctx, cq.ID, "به‌روزرسانی شد ✅")
	case "cycle_kind":
		order := []string{"movie", "series", "music", "book"}
		b.updateSettings(func(s *BotSettings) {
			next := "movie"
			for i, k := range order {
				if k == s.DefaultKind {
					next = order[(i+1)%len(order)]
					break
				}
			}
			s.DefaultKind = next
		})
		b.answerCallback(ctx, cq.ID, "نوع پیش‌فرض تغییر کرد ✅")
	case "edit_welcome":
		b.setEditState(chatID, userID, editState{SubID: 0, Field: "cfg_welcome"})
		b.answerCallback(ctx, cq.ID, "متن خوش‌آمد را بفرستید")
		_ = b.sendMessage(ctx, chatID, "📝 متن جدید پیام خوش‌آمدگویی (/start) را ارسال کنید:")
		return
	case "edit_footer":
		b.setEditState(chatID, userID, editState{SubID: 0, Field: "cfg_footer"})
		b.answerCallback(ctx, cq.ID, "متن امضا را بفرستید")
		_ = b.sendMessage(ctx, chatID, "🏷 متن امضا/فوتر خودکار توضیحات را بفرستید (برای حذف امضا کلمه «حذف» را بفرستید):")
		return
	case "add_admin":
		b.setEditState(chatID, userID, editState{SubID: 0, Field: "cfg_add_admin"})
		b.answerCallback(ctx, cq.ID, "آیدی عددی ادمین را بفرستید")
		_ = b.sendMessage(ctx, chatID, "👤 آیدی عددی تلگرام ادمین جدید را ارسال کنید (مثلاً 5511971794):")
		return
	case "rem_admin":
		b.setEditState(chatID, userID, editState{SubID: 0, Field: "cfg_rem_admin"})
		b.answerCallback(ctx, cq.ID, "آیدی عددی ادمین را بفرستید")
		_ = b.sendMessage(ctx, chatID, "🗑 آیدی عددی ادمینی که می‌خواهید از لیست ادمین‌های اضافه حذف شود را ارسال کنید:")
		return
	case "add_subadmin":
		b.setEditState(chatID, userID, editState{SubID: 0, Field: "cfg_add_subadmin"})
		b.answerCallback(ctx, cq.ID, "آیدی عددی شبه‌ادمین را بفرستید")
		_ = b.sendMessage(ctx, chatID, "📤 آیدی عددی تلگرام شبه‌ادمین (آپلودر) را ارسال کنید (دسترسی آپلود دارد ولی تایید نهایی فقط با شماست):")
		return
	case "rem_subadmin":
		b.setEditState(chatID, userID, editState{SubID: 0, Field: "cfg_rem_subadmin"})
		b.answerCallback(ctx, cq.ID, "آیدی عددی شبه‌ادمین را بفرستید")
		_ = b.sendMessage(ctx, chatID, "🗑 آیدی عددی شبه‌ادمینی که می‌خواهید حذف شود را ارسال کنید:")
		return
	case "reset":
		b.updateSettings(func(s *BotSettings) {
			curAdmins := append([]int64(nil), s.ExtraAdminIDs...)
			curSubs := append([]int64(nil), s.SubAdminIDs...)
			curBinds := s.GroupBindings
			*s = defaultBotSettings()
			s.ExtraAdminIDs = curAdmins
			s.SubAdminIDs = curSubs
			s.GroupBindings = curBinds
		})
		b.answerCallback(ctx, cq.ID, "تنظیمات به پیش‌فرض برگشت ✅")
	}

	if msgID > 0 {
		_ = b.editMessageText(ctx, chatID, msgID, b.settingsCardText(), b.settingsCardKeyboard())
	}
}
