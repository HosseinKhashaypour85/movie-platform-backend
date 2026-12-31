package ytdl

import "github.com/go-chi/chi/v5"

func RegisterPublicRoutes(r chi.Router, h *Handler) {
	// YouTube via Xray (both /youtube/* and DPI-safe /video/* aliases)
	r.Get("/youtube/search", h.YouTubeSearch)
	r.Get("/youtube/thumb", h.YouTubeThumb)
	r.Get("/youtube/info", h.YouTubeInfo)
	r.Get("/youtube/stream", h.YouTubeStream)

	r.Get("/video/search", h.YouTubeSearch)
	r.Get("/video/thumb", h.YouTubeThumb)
	r.Get("/video/info", h.YouTubeInfo)
	r.Get("/video/stream", h.YouTubeStream)

	// Universal Downloader via Xray
	r.Post("/downloader/resolve", h.DownloaderResolve)
	r.Get("/downloader/thumb", h.DownloaderThumb)
	r.Get("/downloader/download", h.DownloaderDownload)
}
