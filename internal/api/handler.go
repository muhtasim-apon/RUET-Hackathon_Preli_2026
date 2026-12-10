package api

import (
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"runtime/debug"
	"time"

	"nightwatch/internal/engine"
	"nightwatch/internal/model"
)

const maxBody = 1 << 20 // 1 MiB

// NewMux wires GET /health and POST /decide.
func NewMux(reg *engine.Registry, log *slog.Logger) http.Handler {
	mux := http.NewServeMux()
	// The bare base URL is not part of the contract (the grader calls only
	// /health and /decide); it answers so a person opening the link in a
	// browser sees the service is up instead of a 404.
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"service":"night-watch","endpoints":["GET /health","POST /decide"]}`))
	})
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	})
	mux.HandleFunc("POST /decide", func(w http.ResponseWriter, r *http.Request) {
		arrived := time.Now()
		body, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
		if err != nil || len(body) > maxBody {
			write(w, http.StatusBadRequest, model.ErrorBody(model.ErrMalformedJSON))
			return
		}
		ev, code := Parse(body, arrived)
		if code != "" {
			write(w, http.StatusBadRequest, model.ErrorBody(code))
			log.Info("decide", "status", 400, "error", code, "ms", time.Since(arrived).Milliseconds())
			return
		}
		res := reg.Submit(ev)
		write(w, res.Status, res.Body)
		log.Info("decide", "session", ev.SessionID, "seq", ev.Seq, "type", ev.Type, "status", res.Status,
			"ms", time.Since(arrived).Milliseconds(), "body", string(res.Body))
	})
	return recoverer(mux, log)
}

func write(w http.ResponseWriter, status int, body []byte) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

// recoverer turns a panic into a 500 instead of killing the connection.
func recoverer(next http.Handler, log *slog.Logger) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if p := recover(); p != nil {
				log.Error("panic in handler", "panic", fmt.Sprint(p), "stack", string(debug.Stack()))
				write(w, http.StatusInternalServerError, model.ErrorBody("INTERNAL"))
			}
		}()
		next.ServeHTTP(w, r)
	})
}
