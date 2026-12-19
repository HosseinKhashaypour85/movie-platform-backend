# Telegram Archive Bot

The bot uses Telegram long polling and is optional. When configured, approved Telegram user IDs can forward a media post or send a forwarded message with a title/caption. The bot stores a **pending submission** in `telegram_archive_submissions`; it does not publish catalog entries or make Telegram-hosted files playable by the app.

## Environment

```env
TELEGRAM_ARCHIVE_BOT_TOKEN=
TELEGRAM_ARCHIVE_ADMIN_IDS=123456789,987654321
TELEGRAM_ARCHIVE_API_BASE_URL=https://api.telegram.org
TELEGRAM_ARCHIVE_POLL_TIMEOUT=25s
```

Create the bot with BotFather, obtain admin Telegram numeric user IDs, then set the variables. If the token is empty, the bot is disabled. If a token is configured but admin IDs are missing/invalid, startup fails rather than running an unprotected ingestion bot.

## Intake workflow

- Forward a post containing a movie/series title and optionally caption, poster, video/document/audio or source URL.
- Prefix title with `فیلم:` or `سریال:` for explicit type. Series/episode keywords are heuristically detected otherwise.
- New submissions are saved as `pending`, deduplicated by Telegram chat + message ID, and acknowledged with an intake ID.
- Review the row in the admin workflow, enrich catalog metadata, connect a licensed media asset, then publish using existing catalog admin flows.

## Notes

This first version records Telegram `file_id` as source metadata only. Telegram file IDs are not playback URLs, and the bot does not download, transcode, or redistribute media. Production schema migration must include `telegram_archive_submissions` (AutoMigrate is only used outside production). Long polling requires outbound HTTPS access to api.telegram.org.
