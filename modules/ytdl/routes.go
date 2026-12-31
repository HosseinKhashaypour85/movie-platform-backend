package ytdl

import "github.com/go-chi/chi/v5"

func RegisterPublicRoutes(r chi.Router, h *Handler) {
	// YouTube via Xray
	r.Get("/youtube/search", h.YouTubeSearch)
	r.Get("/youtube/thumb", h.YouTubeThumb)
	r.Get("/youtube/info", h.YouTubeInfo)
	r.Get("/youtube/stream", h.YouTubeStream)

	// Universal Downloader via Xray
	r.Post("/downloader/resolve", h.DownloaderResolve)
	r.Get("/downloader/thumb", h.DownloaderThumb)
	r.Get("/downloader/download", h.DownloaderDownload)
}
