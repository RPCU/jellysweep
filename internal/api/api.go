package api

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"time"

	"charm.land/log/v2"
	"github.com/gin-contrib/gzip"
	"github.com/gin-contrib/sessions"
	"github.com/gin-contrib/sessions/cookie"
	"github.com/gin-gonic/gin"

	"github.com/jon4hz/jellysweep/internal/api/auth"
	"github.com/jon4hz/jellysweep/internal/api/handler"
	"github.com/jon4hz/jellysweep/internal/config"
	"github.com/jon4hz/jellysweep/internal/database"
	"github.com/jon4hz/jellysweep/internal/engine"
	"github.com/jon4hz/jellysweep/internal/static"
)

type Server struct {
	cfg          *config.Config
	db           database.DB
	ginEngine    *gin.Engine
	engine       *engine.Engine
	authProvider auth.AuthProvider
}

func New(ctx context.Context, cfg *config.Config, db database.DB, e *engine.Engine, debug bool) (*Server, error) {
	if cfg == nil {
		return nil, fmt.Errorf("config is required")
	}

	authProvider, err := auth.NewProvider(ctx, cfg, cfg.Gravatar, db)
	if err != nil {
		return nil, fmt.Errorf("failed to create auth provider: %w", err)
	}

	if !debug {
		gin.SetMode(gin.ReleaseMode)
	}

	ginEngine := gin.Default()
	if cfg.TrustedProxies != nil {
		if err := ginEngine.SetTrustedProxies(cfg.TrustedProxies); err != nil {
			return nil, fmt.Errorf("failed to set trusted proxies: %w", err)
		}
	}

	return &Server{
		cfg:          cfg,
		db:           db,
		ginEngine:    ginEngine,
		authProvider: authProvider,
		engine:       e,
	}, nil
}

func (s *Server) setupSession() {
	store := cookie.NewStore([]byte(s.cfg.SessionKey))
	store.Options(sessions.Options{
		Path:     "/",
		MaxAge:   s.cfg.SessionMaxAge,
		HttpOnly: true,
		Secure:   s.cfg.SecureCookies,
		SameSite: http.SameSiteLaxMode,
	})
	s.ginEngine.Use(sessions.Sessions("jellysweep_session", store))
}

func (s *Server) setupRoutes() error {
	s.setupSession()

	h := handler.New(s.engine, s.cfg)

	staticSub, err := fs.Sub(static.StaticFS, "static")
	if err != nil {
		return fmt.Errorf("failed to create static FS sub: %w", err)
	}
	s.ginEngine.Group("/static", func(c *gin.Context) {
		static.SetCacheHeaders(c.Writer.Header(), c.Param("filepath"), c.Query("v"))
	}).StaticFS("/", http.FS(staticSub))

	s.ginEngine.GET("/health", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"status": "ok"})
	})

	// Serve robots.txt from root
	s.ginEngine.GET("/robots.txt", func(c *gin.Context) {
		data, err := static.StaticFS.ReadFile("static/robots.txt")
		if err != nil {
			c.Status(http.StatusNotFound)
			return
		}
		c.Data(http.StatusOK, "text/plain", data)
	})

	s.ginEngine.GET("/login", h.Login)

	// Auth routes
	s.ginEngine.POST("/auth/jellyfin/login", s.authProvider.Login)
	s.ginEngine.GET("/auth/oidc/callback", s.authProvider.Callback)
	s.ginEngine.GET("/auth/oidc/login", s.authProvider.Login)

	protected := s.ginEngine.Group("/")
	protected.Use(s.authProvider.RequireAuth())

	protected.GET("/", h.Home)
	protected.GET("/logout", h.Logout)

	// API routes
	api := protected.Group("/api")
	api.GET("/me", h.Me)
	api.GET("/media", h.GetMediaItems)
	api.POST("/media/:id/request-keep", h.RequestKeepMedia)
	api.GET("/library/items", h.BrowseLibrary)
	api.GET("/library/:jellyfinId/image", h.LibraryImage)
	api.POST("/library/:jellyfinId/request-delete", h.RequestDeletion)
	api.GET("/deletion-requests", h.GetMyDeletionRequests)
	api.POST("/deletion-requests/:id/cancel", h.CancelDeletionRequest)
	api.POST("/library/:jellyfinId/request-keep", h.RequestKeep)
	api.GET("/library-keeps", h.GetMyLibraryKeeps)
	api.POST("/library-keeps/:id/cancel", h.CancelLibraryKeep)

	// Image cache route
	api.GET("/images/cache", h.ImageCache)

	// WebPush routes
	if s.cfg.WebPush != nil && s.cfg.WebPush.Enabled {
		webpushHandler := handler.NewWebPushHandler(s.engine.GetWebPushClient())
		api.GET("/webpush/vapid-key", webpushHandler.GetVAPIDKey)
		api.GET("/webpush/status", webpushHandler.GetSubscriptionStatus)
		api.POST("/webpush/subscribe", webpushHandler.Subscribe)
		api.POST("/webpush/unsubscribe", webpushHandler.UnsubscribeByEndpoint)
	}

	return nil
}

func (s *Server) setupAdminRoutes() {
	adminGroup := s.ginEngine.Group("/admin")
	adminGroup.Use(s.authProvider.RequireAuth(), s.authProvider.RequireAdmin())

	h := handler.NewAdmin(s.engine, s.cfg)

	// Admin panel page
	adminGroup.GET("", h.AdminPanel)
	adminGroup.GET("/", h.AdminPanel)

	// Scheduler panel page
	adminGroup.GET("/scheduler", h.SchedulerPanel)

	// History panel page
	adminGroup.GET("/history", h.HistoryPanel)

	// Admin API routes
	adminAPI := adminGroup.Group("/api")
	adminAPI.POST("/keep-requests/:id/accept", h.AcceptKeepRequest)
	adminAPI.POST("/keep-requests/:id/decline", h.DeclineKeepRequest)
	adminAPI.GET("/deletion-requests", h.GetDeletionRequests)
	adminAPI.POST("/deletion-requests/:id/accept", h.AcceptDeletionRequest)
	adminAPI.POST("/deletion-requests/:id/decline", h.DeclineDeletionRequest)
	adminAPI.GET("/library-keeps", h.GetLibraryKeeps)
	adminAPI.POST("/library-keeps/:id/accept", h.AcceptLibraryKeep)
	adminAPI.POST("/library-keeps/:id/forever", h.AcceptLibraryKeepForever)
	adminAPI.POST("/library/:jellyfinId/keep-forever", h.KeepForever)
	adminAPI.POST("/library-keeps/:id/decline", h.DeclineLibraryKeep)
	adminAPI.POST("/library-keeps/:id/end", h.EndLibraryKeep)
	adminAPI.POST("/media/:id/keep", h.MarkMediaAsProtected)
	adminAPI.POST("/media/:id/delete", h.MarkMediaAsUnkeepable)
	adminAPI.POST("/media/:id/keep-forever", h.MarkMediaAsKeepForever)

	adminAPI.GET("/keep-requests", h.GetKeepRequests)
	adminAPI.GET("/media", h.GetAdminMediaItems)

	// Scheduler management endpoints
	adminAPI.GET("/scheduler/jobs", h.GetSchedulerJobs)
	adminAPI.POST("/scheduler/jobs/:id/run", h.RunSchedulerJob)
	adminAPI.POST("/scheduler/jobs/:id/enable", h.EnableSchedulerJob)
	adminAPI.POST("/scheduler/jobs/:id/disable", h.DisableSchedulerJob)
	adminAPI.GET("/scheduler/cache/stats", h.GetSchedulerCacheStats)
	adminAPI.POST("/scheduler/cache/clear", h.ClearSchedulerCache)

	// History endpoints
	adminAPI.GET("/history", h.GetHistory)

	// User management endpoints
	adminAPI.GET("/users", h.GetAllUsers)
	adminAPI.PUT("/users/:id/permissions", h.UpdateUserPermissions)
}

func (s *Server) setupPluginRoutes() error {
	if s.cfg.APIKey == "" {
		return fmt.Errorf("API key is required for plugin routes")
	}
	pluginAPI := s.ginEngine.Group("/plugin")

	tokenAuth := auth.NewAPIKeyProvider(s.cfg.APIKey)
	pluginAPI.Use(tokenAuth.RequireAuth())

	h := handler.NewPlugin(s.engine)

	pluginAPI.GET("/health", h.GetHealth)
	pluginAPI.POST("/check", h.CheckMediaItem)
	pluginAPI.GET("/leaving", h.GetLeaving)
	pluginAPI.GET("/library/:jellyfinId", h.GetTitle)
	pluginAPI.POST("/library/:jellyfinId/request-delete", h.RequestDeletion)
	pluginAPI.POST("/library/:jellyfinId/request-keep", h.RequestKeep)

	return nil
}

// Handler wires all middleware and routes and returns the resulting HTTP
// handler. Run serves it; tests drive the real route table through it.
func (s *Server) Handler() (http.Handler, error) {
	s.ginEngine.Use(gin.Recovery())
	s.ginEngine.Use(gzip.Gzip(gzip.DefaultCompression))

	if err := s.setupRoutes(); err != nil {
		return nil, fmt.Errorf("failed to setup routes: %w", err)
	}
	if err := s.setupPluginRoutes(); err != nil {
		log.Warn("Plugin routes not enabled", "error", err)
	}
	s.setupAdminRoutes()

	return s.ginEngine, nil
}

func (s *Server) Run(ctx context.Context) error {
	handler, err := s.Handler()
	if err != nil {
		return err
	}

	srv := &http.Server{
		Addr:              s.cfg.Listen,
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
	}

	// Shutdown gracefully when context is cancelled
	go func() {
		<-ctx.Done()
		log.Info("shutting down API server...")
		// Use a fresh timeout context since ctx is already cancelled.
		shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		if err := srv.Shutdown(shutdownCtx); err != nil {
			log.Error("API server forced to shutdown", "error", err)
		}
	}()

	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("API server error: %w", err)
	}
	return nil
}
