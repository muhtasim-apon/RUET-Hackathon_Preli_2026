// Command server runs the Night Watch fraud-decision service.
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

	"nightwatch/internal/api"
	"nightwatch/internal/compiler"
	"nightwatch/internal/engine"
	"nightwatch/internal/setup"
)

func main() {
	setup.LoadDotEnv(".env") // local development only; never committed
	log := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))

	// Chain (setup.Providers): Meta muse-ember-1.1 → Claude Haiku → Gemini. The
	// next provider starts as soon as one fails, or after HEDGE_MS if it is
	// still running; the first clean translation wins.
	providers := setup.Providers()
	comp := compiler.New(log, providers...)
	comp.SetHedge(setup.Hedge())
	comp.Warm(50 * time.Minute) // prompt cache TTL is 1 h
	if len(providers) == 0 {
		log.Error("no LLM provider configured: set META_API_KEY, ANTHROPIC_API_KEY and/or GEMINI_API_KEYS")
	}
	reg := engine.NewRegistry(comp, log)

	srv := &http.Server{
		Addr:              ":" + setup.Env("PORT", "8080"),
		Handler:           api.NewMux(reg, log),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	go func() {
		log.Info("listening", "addr", srv.Addr, "providers", comp.Providers(), "hedge", setup.Hedge().String())
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("server stopped", "err", err.Error())
			os.Exit(1)
		}
	}()

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)
	<-stop
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = srv.Shutdown(ctx)
}
