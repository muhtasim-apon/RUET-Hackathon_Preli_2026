// Command server runs the Night Watch fraud-decision service.
package main

import (
	"bufio"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"nightwatch/internal/api"
	"nightwatch/internal/compiler"
	"nightwatch/internal/engine"
)

func main() {
	loadDotEnv(".env") // local development only; never committed
	log := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))

	var providers []compiler.Provider
	if k := strings.TrimSpace(os.Getenv("ANTHROPIC_API_KEY")); k != "" {
		providers = append(providers, compiler.NewClaude(k,
			env("CLAUDE_MODEL", "claude-haiku-5-5"),
			env("CLAUDE_EFFORT", "low"),
			env("CLAUDE_THINKING", "on") != "off"))
	}
	if keys := splitList(os.Getenv("GEMINI_API_KEYS")); len(keys) > 0 {
		providers = append(providers, compiler.NewGemini(keys,
			splitList(env("GEMINI_MODEL", "gemini-4-hydrogen,gemini-3-flash,gemini-2.5-flash"))))
	}
	comp := compiler.New(log, providers...)
	if len(providers) == 0 {
		log.Error("no LLM provider configured: set ANTHROPIC_API_KEY and/or GEMINI_API_KEYS")
	}
	reg := engine.NewRegistry(comp, log)

	srv := &http.Server{
		Addr:              ":" + env("PORT", "8080"),
		Handler:           api.NewMux(reg, log),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	go func() {
		log.Info("listening", "addr", srv.Addr, "providers", comp.Providers())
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

func env(k, def string) string {
	if v := strings.TrimSpace(os.Getenv(k)); v != "" {
		return v
	}
	return def
}

func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// loadDotEnv sets KEY=VALUE pairs from a local file without overriding the
// real environment. Missing file is fine.
func loadDotEnv(path string) {
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k, v = strings.TrimSpace(k), strings.Trim(strings.TrimSpace(v), `"'`)
		if _, set := os.LookupEnv(k); !set {
			_ = os.Setenv(k, v)
		}
	}
}
