package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"movie-platform/internal/cache"
	"movie-platform/internal/config"
	"movie-platform/internal/database"
	"movie-platform/internal/httpx"
	"movie-platform/internal/middleware"
	"movie-platform/modules/admin"
	"movie-platform/modules/ads"
	"movie-platform/modules/auth"
	"movie-platform/modules/catalog"
	"movie-platform/modules/direct"
	"movie-platform/modules/engagement"
	"movie-platform/modules/feed"
	"movie-platform/modules/games"
	"movie-platform/modules/library"
	"movie-platform/modules/livetv"
	"movie-platform/modules/media"
	"movie-platform/modules/notifications"
	"movie-platform/modules/sms"
	telegramarchive "movie-platform/modules/telegram_archive"
	"movie-platform/modules/users"
	"movie-platform/modules/watch_history"
	"movie-platform/modules/watchparty"
	"movie-platform/modules/ytdl"

	"github.com/go-chi/chi/v5"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	cfg, err := config.Load()
	if err != nil {
		logger.Error("configuration failed", "error", err)
		os.Exit(1)
	}

	db, err := database.Open(cfg)
	if err != nil {
		logger.Error("database failed", "error", err)
		os.Exit(1)
	}
	sqlDB, err := db.DB()
	if err != nil {
		logger.Error("database pool failed", "error", err)
		os.Exit(1)
	}
	defer sqlDB.Close()

	redisCache := cache.NewFromEnv(logger)
	defer redisCache.Close()

	if cfg.Environment != "production" {
		if err := db.AutoMigrate(
			&users.User{},
			&auth.Session{},
			&sms.OTP{},
			&sms.SMSLog{},
			&ads.Campaign{},
			&ads.Event{},
			&media.Asset{},
			&media.Subtitle{},
			&media.SubtitleJob{},
			&media.TranscodeJob{},
			&notifications.Notification{},
			&watch_history.WatchHistory{},
			&watch_history.EpisodeWatchHistory{},
			&catalog.Genre{},
			&catalog.Movie{},
			&catalog.Series{},
			&catalog.Season{},
			&catalog.Episode{},
			&engagement.Favorite{},
			&engagement.Rating{},
			&admin.AuditLog{},
			&watchparty.WatchRoom{},
			&watchparty.WatchRoomMember{},
			&watchparty.WatchRoomState{},
			&telegramarchive.TelegramChannel{},
			&telegramarchive.Submission{},
			&library.Book{},
			&library.MusicTrack{},
			&direct.DirectMessage{},
		); err != nil {
			logger.Error("migration failed", "error", err)
			os.Exit(1)
		}
	}

	otpService, _, err := sms.LoadOTPServiceFromEnv(db, string(cfg.JWTSecret))
	if err != nil {
		logger.Error("faraz sms configuration failed", "error", err)
		os.Exit(1)
	}
	if otpService != nil {
		logger.Info("faraz sms otp authentication enabled")
	}

	telegramCfg, err := telegramarchive.LoadConfig()
	if err != nil {
		logger.Error("telegram archive configuration failed", "error", err)
		os.Exit(1)
	}

	userRepo := users.NewRepository(db)
	userHandler := users.NewHandler(db, otpService)
	authHandler := auth.NewHandler(auth.NewService(userRepo, auth.NewSessionRepository(db), cfg, otpService))
	historyHandler := watch_history.NewHandler(watch_history.NewService(watch_history.NewRepository(db)))
	catalogHandler := catalog.NewHandler(catalog.NewService(catalog.NewRepository(db)))
	engagementHandler := engagement.NewHandler(engagement.NewService(engagement.NewRepository(db)))
	adminHandler := admin.NewHandler(db)
	adsHandler := ads.NewHandler(db)
	mediaHandler := media.NewHandler(db)
	s3Presigner, err := media.NewS3PresignerFromEnv()
	if err != nil {
		logger.Error("object storage configuration failed", "error", err)
		os.Exit(1)
	}
	uploadHandler := media.NewUploadHandler(db, s3Presigner)
	playbackHandler, err := media.NewPlayback(db)
	if err != nil {
		logger.Error("playback configuration failed", "error", err)
		os.Exit(1)
	}
	notificationHandler := notifications.NewHandler(db)
	telegramArchiveHandler := telegramarchive.NewHandler(db, telegramCfg)
	libraryHandler := library.NewHandler(db)
	directHandler := direct.NewHandler(db)
	feedHandler := feed.NewHandler(db)
	gamesHandler := games.NewHandler()
	ytdlHandler := ytdl.NewHandlerFromEnv()
	liveTvHandler, err := livetv.NewHandlerFromEnv()
	if err != nil {
		logger.Error("live tv proxy configuration failed", "error", err)
		os.Exit(1)
	}
	if liveTvHandler.ProxyEnabled() {
		logger.Info("live tv xray proxy enabled")
	}

	wpConfig := watchparty.LoadConfig()
	wpBroadcaster := watchparty.NewInMemoryBroadcaster()
	wpRepo := watchparty.NewRepository(db, wpConfig)
	wpService := watchparty.NewService(wpRepo, wpConfig, db, wpBroadcaster, catalog.NewRepository(db), playbackHandler, logger)
	wpHandler := watchparty.NewHandler(wpService, logger)
	wpHub := watchparty.NewWSHub(wpService, logger, wpConfig, wpBroadcaster, cfg.AllowedOrigins)
	wpLiveHub := watchparty.NewLiveHub()

	router := chi.NewRouter()
	router.Use(
		middleware.RequestID,
		middleware.Recover(logger),
		middleware.SecurityHeaders,
		middleware.RateLimit(120, time.Minute),
		middleware.CORS(cfg.AllowedOrigins),
	)

	router.Get("/", func(w http.ResponseWriter, r *http.Request) {
		httpx.JSON(w, http.StatusOK, map[string]string{"service": "movie-platform-api", "status": "running"})
	})
	router.Get("/health/live", func(w http.ResponseWriter, r *http.Request) {
		httpx.JSON(w, http.StatusOK, map[string]string{"status": "alive"})
	})
	router.Get("/health/ready", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if err := sqlDB.PingContext(ctx); err != nil {
			httpx.Error(w, http.StatusServiceUnavailable, "not_ready", "dependencies unavailable")
			return
		}
		httpx.JSON(w, http.StatusOK, map[string]string{"status": "ready"})
	})

	router.Route("/internal/v1", func(r chi.Router) {
		r.Use(middleware.BodyLimit(1<<20), middleware.Timeout(15*time.Second))
		media.RegisterWorkerRoutes(r, mediaHandler)
	})

	router.Route("/api/v1", func(r chi.Router) {
		r.Use(redisCache.Middleware)
		// Long-lived streaming, large uploads, WebSockets, and Xray proxy routes without 1MB/15s limit.
		library.RegisterUploadRoutes(r, libraryHandler, cfg.JWTSecret, cfg.JWTIssuer)
		games.RegisterProxyRoutes(r, gamesHandler)
		ytdl.RegisterPublicRoutes(r, ytdlHandler)
		livetv.RegisterPublicRoutes(r, liveTvHandler)
		telegramarchive.RegisterPublicRoutes(r, telegramArchiveHandler)
		watchparty.RegisterLiveRoutes(r, wpLiveHub)
		direct.RegisterWSRoutes(r, directHandler, cfg.JWTSecret, cfg.JWTIssuer)

		r.Group(func(std chi.Router) {
			std.Use(middleware.BodyLimit(1<<20), middleware.Timeout(15*time.Second))
			auth.RegisterRoutes(std, authHandler)
			catalog.RegisterRoutes(std, catalogHandler)
			ads.RegisterPublicRoutes(std, adsHandler)
			media.RegisterPublicRoutes(std, mediaHandler)
			engagement.RegisterPublicRoutes(std, engagementHandler)
			library.RegisterPublicRoutes(std, libraryHandler)
			feed.RegisterPublicRoutes(std, feedHandler)
			games.RegisterPublicRoutes(std, gamesHandler)

			std.Group(func(protected chi.Router) {
				protected.Use(middleware.Auth(cfg.JWTSecret, cfg.JWTIssuer))
				admin.RegisterRoutes(protected, adminHandler)
				ads.RegisterAdminRoutes(protected, adsHandler)
				media.RegisterAdminRoutes(protected, mediaHandler)
				media.RegisterUploadRoutes(protected, uploadHandler)
				notifications.RegisterAdminRoutes(protected, notificationHandler)
				telegramarchive.RegisterAdminRoutes(protected, telegramArchiveHandler)
				library.RegisterAdminRoutes(protected, libraryHandler)
				watchparty.RegisterAdminLiveRoutes(protected, wpLiveHub)
			})

			std.Group(func(p chi.Router) {
				p.Use(middleware.Auth(cfg.JWTSecret, cfg.JWTIssuer))
				users.RegisterRoutes(p, userHandler)
				media.RegisterPlaybackRoutes(p, playbackHandler)
				watch_history.RegisterRoutes(p, historyHandler)
				notifications.RegisterUserRoutes(p, notificationHandler)
				engagement.RegisterProtectedRoutes(p, engagementHandler)
				watchparty.RegisterRoutes(p, wpHandler)
				watchparty.RegisterWebSocketRoute(p, wpHub)
				direct.RegisterProtectedRoutes(p, directHandler)
				telegramarchive.RegisterProtectedRoutes(p, telegramArchiveHandler)
			})
		})
	})

	stop, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	if telegramCfg.Token != "" {
		bot := telegramarchive.NewBot(db, telegramCfg)
		go bot.Run(stop)
	}

	server := &http.Server{
		Addr:              ":" + cfg.Port,
		Handler:           router,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       180 * time.Second,
		WriteTimeout:      180 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    1 << 20,
	}
	go func() {
		logger.Info("server starting", "addr", server.Addr)
		if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("server failed", "error", err)
			os.Exit(1)
		}
	}()

	// Warm high-traffic Redis caches right after startup so the very first visitor gets instant HITs.
	if redisCache.Enabled() {
		go func() {
			time.Sleep(3 * time.Second)
			warmClient := &http.Client{Timeout: 30 * time.Second}
			warmPaths := []string{
				"/api/v1/games",
				"/api/v1/telegram/catalog",
				"/api/v1/books",
				"/api/v1/music",
				"/api/v1/feed",
				"/api/v1/live-tv/channels",
			}
			for _, p := range warmPaths {
				resp, err := warmClient.Get("http://127.0.0.1:" + cfg.Port + p)
				if err == nil {
					_ = resp.Body.Close()
				}
			}
			logger.Info("redis cache warmup completed")
		}()
	}

	<-stop.Done()

	ctx, done := context.WithTimeout(context.Background(), 10*time.Second)
	defer done()
	if err := server.Shutdown(ctx); err != nil {
		logger.Error("shutdown failed", "error", err)
	}
}
