// Command wasl runs the Wasl MVP-1 backend server.
package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/0x-70da/wasl/internal/api"
	"github.com/0x-70da/wasl/internal/matching"
	"github.com/0x-70da/wasl/internal/store"
	"github.com/0x-70da/wasl/internal/webhook"
)

func main() {
	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	if err := run(logger); err != nil {
		logger.Error("server_exit", "error", err)
		os.Exit(1)
	}
}

func run(logger *slog.Logger) error {
	addr := envString("WASL_ADDR", ":8080")
	dataPath := envString("WASL_DATA", "./data/state.json")
	apiKey := strings.TrimSpace(os.Getenv("WASL_API_KEY"))
	if apiKey == "" {
		return errors.New("WASL_API_KEY is required")
	}
	var pubKey []byte
	if raw := os.Getenv("WASL_DEVICE_PUBKEY"); raw != "" {
		parsed, err := api.ParseDevicePublicKey(raw)
		if err != nil {
			return err
		}
		pubKey = parsed
	}
	webhookURL := strings.TrimSpace(os.Getenv("WASL_WEBHOOK_URL"))
	webhookSecret := os.Getenv("WASL_WEBHOOK_SECRET")
	if (webhookURL == "") != (webhookSecret == "") {
		return errors.New("WASL_WEBHOOK_URL and WASL_WEBHOOK_SECRET must be set together")
	}

	st, err := store.Open(dataPath)
	if err != nil {
		return err
	}
	clock := matchingClock{}
	engine, err := matching.New(matching.Config{
		Clock:       clock,
		TagCooldown: envDuration("WASL_TAG_COOLDOWN", 24*time.Hour),
		TagMin:      1,
		TagMax:      envInt("WASL_TAG_MAX", 99),
		LateGrace:   envDuration("WASL_LATE_GRACE", 24*time.Hour),
	})
	if err != nil {
		return err
	}

	disp, err := webhook.New(webhook.Config{
		URL:          webhookURL,
		Secret:       webhookSecret,
		Schedule:     envSchedule("WASL_WEBHOOK_RETRY_SCHEDULE"),
		AllowPrivate: os.Getenv("WASL_ALLOW_PRIVATE_WEBHOOKS") == "1",
		IdlePoll:     envDuration("WASL_WEBHOOK_IDLE_POLL", time.Second),
	}, st)
	if err != nil {
		return err
	}

	allowed := splitCSV(os.Getenv("WASL_ALLOWED_SOURCE_PACKAGES"))
	srv, err := api.NewServer(api.Config{
		APIKey:                apiKey,
		DevicePubKey:          pubKey,
		AllowedSourcePackages: allowed,
		MaxAmount:             int64(envInt("WASL_MAX_AMOUNT_PIASTERS", 10_000_000)),
		Matcher:               engine,
		Dispatcher:            disp,
		Logger:                logger,
	}, st)
	if err != nil {
		return err
	}

	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	dispatchDone := make(chan struct{})
	go func() {
		defer close(dispatchDone)
		if webhookURL != "" {
			if err := disp.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
				logger.Error("webhook_dispatcher_error", "error", err)
			}
		}
	}()

	httpSrv := &http.Server{
		Addr:              addr,
		Handler:           srv,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		logger.Info("wasl_started", "addr", addr, "data", dataPath, "webhook_enabled", webhookURL != "")
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()

	select {
	case <-ctx.Done():
	case err := <-errCh:
		cancel()
		shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer shutdownCancel()
		_ = httpSrv.Shutdown(shutdownCtx)
		select {
		case <-dispatchDone:
		case <-shutdownCtx.Done():
		}
		return err
	}

	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer shutdownCancel()
	if err := httpSrv.Shutdown(shutdownCtx); err != nil {
		return err
	}
	select {
	case <-dispatchDone:
	case <-shutdownCtx.Done():
		logger.Warn("webhook_dispatcher_shutdown_timeout")
	}
	logger.Info("wasl_stopped")
	return nil
}

type matchingClock struct{}

func (matchingClock) Now() time.Time { return time.Now().UTC() }

func envString(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func envInt(key string, fallback int) int {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return fallback
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return fallback
	}
	return n
}

func envDuration(key string, fallback time.Duration) time.Duration {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return fallback
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return fallback
	}
	return d
}

func envSchedule(key string) []time.Duration {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return nil
	}
	parts := strings.Split(v, ",")
	out := make([]time.Duration, 0, len(parts))
	for _, p := range parts {
		d, err := time.ParseDuration(strings.TrimSpace(p))
		if err != nil {
			return nil
		}
		out = append(out, d)
	}
	if len(out) == 0 || out[0] != 0 {
		return nil
	}
	return out
}

func splitCSV(s string) []string {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if v := strings.TrimSpace(p); v != "" {
			out = append(out, v)
		}
	}
	return out
}
