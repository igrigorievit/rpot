// Команда rpot: serve — сервис; healthcheck — HEALTHCHECK-сабкоманда
// (в distroless нет shell/curl/python).
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"github.com/NYTimes/gziphandler"

	"github.com/igrigorievit/rpot/internal/admin"
	"github.com/igrigorievit/rpot/internal/cache"
	"github.com/igrigorievit/rpot/internal/canonical"
	"github.com/igrigorievit/rpot/internal/config"
	"github.com/igrigorievit/rpot/internal/proxy"
	"github.com/igrigorievit/rpot/internal/upstream"
	"github.com/igrigorievit/rpot/internal/warm"
)

func main() {
	cmd := "serve"
	if len(os.Args) > 1 {
		cmd = os.Args[1]
	}
	switch cmd {
	case "serve":
		serve()
	case "healthcheck":
		healthcheck()
	default:
		fmt.Fprintln(os.Stderr, "usage: rpot [serve|healthcheck]")
		os.Exit(2)
	}
}

// serve — сборка и запуск сервиса.
func serve() {
	cfg, err := config.New()
	if err != nil {
		fatal("config: %v", err)
	}
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))

	db, err := cache.Open(filepath.Join(config.DataDir, "cache.bbolt"), cfg.CacheSizeLimit)
	if err != nil {
		fatal("cache: %v", err)
	}
	defer func() { _ = db.Close() }()

	up := upstream.New(cfg.UpstreamURL)
	proxyHandler := proxy.New(proxy.Deps{
		TTLFor:       cfg.TTLFor,
		SWR:          cfg.SWRWindow,
		StaleOnError: cfg.StaleOnError,
		MaxEntry:     cfg.MaxEntry,
		Up:           up,
		Cache:        db,
		Clock:        canonical.RealClock,
		Log:          logger,
	})
	warmer := warm.New(cfg.Listen, logger)
	adminHandler := admin.New(db, up, warmer, logger)

	mux := http.NewServeMux()
	mux.Handle("/v2/", gziphandler.GzipHandler(proxyHandler))
	mux.Handle("/admin/", adminHandler)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json;charset=utf-8")
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"errors": []map[string]any{{"msg": "not found: service proxies GET /v2/* only", "type": 0}},
		})
	})

	srv := &http.Server{
		Addr:              cfg.Listen,
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}
	ln, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		fatal("listen: %v", err)
	}
	logger.Info("listening", "addr", cfg.Listen, "upstream", cfg.UpstreamURL)

	// Автопрогрев справочников: слушатель уже поднят, готовность сервиса
	// прогрева не ждёт; fresh-записи внутри прокси пропускаются.
	if cfg.WarmOnStart {
		warmer.Start()
	}

	errCh := make(chan error, 1)
	go func() { errCh <- srv.Serve(ln) }()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)

	select {
	case sig := <-sigCh:
		logger.Info("shutting down", "signal", sig.String())
	case err := <-errCh:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			fatal("serve: %v", err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		logger.Warn("shutdown incomplete", "err", err)
	}
}

// healthcheck — HEALTHCHECK: 0 при 200 от /admin/health на loopback.
func healthcheck() {
	listen := os.Getenv("RPOT_LISTEN")
	if listen == "" {
		listen = "0.0.0.0:8080"
	}
	_, portStr, err := net.SplitHostPort(listen)
	if err != nil {
		portStr = "8080"
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		fmt.Fprintln(os.Stderr, "healthcheck: bad RPOT_LISTEN port:", portStr)
		os.Exit(1)
	}
	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Get(fmt.Sprintf("http://127.0.0.1:%d/admin/health", port)) //nolint:gosec // G704: адрес фиксирован loopback; порт из RPOT_LISTEN и валидирован выше
	if err != nil {
		fmt.Fprintln(os.Stderr, "healthcheck:", err)
		os.Exit(1)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		fmt.Fprintf(os.Stderr, "healthcheck: status %d\n", resp.StatusCode)
		os.Exit(1)
	}
}

func fatal(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "rpot: "+format+"\n", args...)
	os.Exit(1)
}
