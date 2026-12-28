// demo: a public demo page with a visit count in Postgres.
//
// Settings (environment variables):
//
//	DATABASE_URL     Postgres connection URI (required)
//	APP_ENV          environment name shown on the page (default development)
//	PUBLIC_BASE_URL  canonical URL of the page (default: none)
//	FLUSH_INTERVAL   time between two writes of the visit count (default 10s)
//	LOG_LEVEL        debug, info, warn or error (default info)
//	PORT             listen port (default 8080)
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// version is set by the build: -ldflags "-X main.version=<version>".
var version = "dev"

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: parseLevel(os.Getenv("LOG_LEVEL"))}))
	if err := run(log); err != nil {
		log.Error("exit", "err", err)
		os.Exit(1)
	}
}

func parseLevel(s string) slog.Level {
	var l slog.Level
	if err := l.UnmarshalText([]byte(strings.ToUpper(s))); err != nil {
		return slog.LevelInfo
	}
	return l
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func run(log *slog.Logger) error {
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		return errors.New("DATABASE_URL is not set")
	}
	port := envOr("PORT", "8080")
	every, err := time.ParseDuration(envOr("FLUSH_INTERVAL", "10s"))
	if err != nil || every < time.Second {
		return fmt.Errorf("FLUSH_INTERVAL %q: want a duration of 1s or more", os.Getenv("FLUSH_INTERVAL"))
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()

	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return errors.New("DATABASE_URL is not a valid Postgres URI")
	}
	cfg.MaxConns = 4
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return err
	}
	defer pool.Close()

	store := pgStore{pool: pool}
	ready := &atomic.Bool{}
	c := &counter{}
	srv := &server{
		store:   store,
		counter: c,
		env:     envOr("APP_ENV", "development"),
		baseURL: strings.TrimRight(os.Getenv("PUBLIC_BASE_URL"), "/"),
		version: version,
		ready:   ready,
	}
	httpSrv := &http.Server{
		Addr:              ":" + port,
		Handler:           srv.routes(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    16 << 10,
	}

	// Serve at once, so the liveness probe passes while the database starts. Readiness
	// waits for the migrations. No access log: the app does not log client addresses.
	errc := make(chan error, 1)
	go func() {
		log.Info("listening", "port", port, "version", version)
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errc <- err
		}
	}()

	stopFlush := make(chan struct{})
	flushDone := make(chan struct{})
	go func() {
		if !migrateUntilDone(ctx, pool, log) {
			close(flushDone)
			return
		}
		rctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		if err := c.Flush(rctx, store); err != nil { // read the total before the first page
			log.Warn("first read of the visit count failed", "err", err)
		}
		cancel()
		ready.Store(true)
		log.Info("migrations done, ready", "flush_interval", every.String())
		c.flushLoop(store, every, stopFlush, flushDone, log)
	}()

	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	log.Info("shutting down")
	shutCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	err = httpSrv.Shutdown(shutCtx)
	// Write the visits of the last requests before the pool closes.
	close(stopFlush)
	select {
	case <-flushDone:
	case <-time.After(6 * time.Second):
		log.Warn("last flush did not finish")
	}
	return err
}

// migrateUntilDone retries the migrations with a backoff until they succeed. On a new
// environment the database comes up some time after the pod. It returns false if ctx
// ends first.
func migrateUntilDone(ctx context.Context, pool *pgxpool.Pool, log *slog.Logger) bool {
	wait := time.Second
	for {
		err := migrate(ctx, pool, log)
		if err == nil {
			return true
		}
		log.Warn("migrations failed, will retry", "err", err, "in", wait.String())
		select {
		case <-ctx.Done():
			return false
		case <-time.After(wait):
		}
		if wait < 30*time.Second {
			wait *= 2
		}
	}
}
