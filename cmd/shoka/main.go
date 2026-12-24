// Command shoka (書架) は SMB 上の電子書籍をユーザー毎に OPDS で配信するサーバー。
package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/negineri/shoka/internal/auth"
	"github.com/negineri/shoka/internal/config"
	"github.com/negineri/shoka/internal/cors"
	"github.com/negineri/shoka/internal/crypto"
	"github.com/negineri/shoka/internal/db"
	"github.com/negineri/shoka/internal/device"
	"github.com/negineri/shoka/internal/library"
	"github.com/negineri/shoka/internal/opds"
	"github.com/negineri/shoka/internal/web"
)

// version はリリースビルド時に -ldflags "-X main.version=..." で埋め込む。
var version = "dev"

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "-version", "--version", "version":
			fmt.Println("shoka " + version)
			return
		case "-h", "-help", "--help":
			fmt.Println("shoka " + version + ": multi-user OPDS server for e-books on SMB shares.\nConfiguration is read from environment variables; see README.md.")
			return
		}
	}
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	logger, err := newLogger(cfg.LogLevel)
	if err != nil {
		return err
	}
	slog.SetDefault(logger)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := os.MkdirAll(cfg.DataDir, 0o750); err != nil {
		return err
	}
	database, err := db.Open(ctx, filepath.Join(cfg.DataDir, "shoka.db"))
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	defer database.Close()

	box, err := crypto.New(cfg.SecretKey)
	if err != nil {
		return err
	}
	authStore := auth.NewStore(database)
	lib, err := library.NewService(library.Options{
		Store:        library.NewStore(database),
		Box:          box,
		DataDir:      cfg.DataDir,
		Workers:      cfg.ScanWorkers,
		AllowedHosts: cfg.SMBAllowedHosts,
		Logger:       logger,

		PageCacheMaxBytes: int64(cfg.PageCacheMaxMB) << 20,
		PrefetchPages:     cfg.PagePrefetch,
		PrefetchParallel:  cfg.PagePrefetchParallel,
	})
	if err != nil {
		return err
	}
	// DB を閉じる前に先読みジョブを止める (defer は逆順に実行される)。
	defer lib.Close()

	handler, err := newHandler(cfg, database, authStore, lib, box, logger)
	if err != nil {
		return err
	}
	srv := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
		// 大きなファイルのダウンロードがあるため WriteTimeout は設定しない。
	}

	go lib.Run(ctx, cfg.ScanInterval)
	go purgeSessions(ctx, authStore, logger)

	errc := make(chan error, 1)
	go func() {
		logger.Info("listening", "version", version, "addr", cfg.ListenAddr, "base_url", cfg.BaseURL.String())
		errc <- srv.ListenAndServe()
	}()
	select {
	case err := <-errc:
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
	case <-ctx.Done():
		logger.Info("shutting down")
		sctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		return srv.Shutdown(sctx)
	}
	return nil
}

func newLogger(levelName string) (*slog.Logger, error) {
	var level slog.Level
	if err := level.UnmarshalText([]byte(levelName)); err != nil {
		return nil, fmt.Errorf("LOG_LEVEL: %w", err)
	}
	return slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level})), nil
}

// newHandler は管理画面・OPDS カタログ・端末接続 API を組み立てる。
func newHandler(cfg *config.Config, database *sql.DB, authStore *auth.Store, lib *library.Service,
	box *crypto.Box, logger *slog.Logger) (http.Handler, error) {
	sessions := &auth.Sessions{Store: authStore, Secure: cfg.SecureCookies(), TTL: cfg.SessionTTL}
	oidcHandler := &auth.OIDC{
		Config: auth.OIDCConfig{
			Issuer:        cfg.OIDCIssuer,
			ClientID:      cfg.OIDCClientID,
			ClientSecret:  cfg.OIDCClientSecret,
			RedirectURL:   cfg.URL("/auth/callback"),
			Scopes:        cfg.OIDCScopes,
			AllowedEmails: cfg.AllowedEmails,
			AllowedGroups: cfg.AllowedGroups,
			GroupsClaim:   cfg.GroupsClaim,
		},
		Store:    authStore,
		Sessions: sessions,
		Box:      box,
		Logger:   logger,
	}
	basic := &auth.BasicAuth{
		Store:      authStore,
		Limiter:    auth.NewRateLimiter(20, 10*time.Minute),
		TrustProxy: cfg.TrustProxyHeaders,
		Realm:      "Shoka",
		Logger:     logger,
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		if err := database.PingContext(r.Context()); err != nil {
			http.Error(w, "db unavailable", http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte("ok"))
	})
	corsPolicy := &cors.Policy{Origins: cfg.CORSAllowedOrigins}
	(&opds.Handler{Lib: lib, BaseURL: cfg.BaseURL.String(), Title: "Shoka", Logger: logger,
		CORS: corsPolicy}).Register(mux, basic.Wrap)
	devices := device.NewStore()
	(&device.API{Store: devices, BaseURL: cfg.BaseURL.String(), Limiter: auth.NewRateLimiter(30, 10*time.Minute),
		TrustProxy: cfg.TrustProxyHeaders, Logger: logger, CORS: corsPolicy}).Register(mux)
	webHandler := &web.Handler{Auth: authStore, Lib: lib, Sessions: sessions, OIDC: oidcHandler,
		BaseURL: cfg.BaseURL.String(), Logger: logger,
		Devices: devices, DeviceLimiter: auth.NewRateLimiter(10, 10*time.Minute)}
	if err := webHandler.Register(mux); err != nil {
		return nil, err
	}
	return web.SecurityHeaders(accessLog(logger, mux)), nil
}

// purgeSessions は ctx が終わるまで期限切れのセッションを定期的に削除する。
func purgeSessions(ctx context.Context, store *auth.Store, logger *slog.Logger) {
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if err := store.PurgeExpiredSessions(ctx); err != nil {
				logger.Warn("purge sessions", "err", err)
			}
		}
	}
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (s *statusRecorder) WriteHeader(code int) {
	s.status = code
	s.ResponseWriter.WriteHeader(code)
}

func accessLog(logger *slog.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		logger.Debug("request", "method", r.Method, "path", r.URL.Path, "status", rec.status, "elapsed", time.Since(start))
	})
}
