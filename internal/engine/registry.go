// Package engine runs the nights: one actor goroutine per session owns all of
// that night's state (sequencer, ledger, history, live ruleset).
package engine

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"nightwatch/internal/model"
	"nightwatch/internal/rules"
)

// RuleCompiler turns an English ruleset into a compiled one. It never fails:
// rules it cannot compile are returned with Compiled=false (decision D4).
type RuleCompiler interface {
	CompileRuleset(ctx context.Context, raw map[string]any) *rules.Ruleset
	// Refresh binds rules whose compilation finished after the reply budget.
	Refresh(rs *rules.Ruleset)
}

// Result is what the HTTP layer writes back.
type Result struct {
	Status int
	Body   []byte
}

// Registry maps session_id → actor.
type Registry struct {
	mu       sync.RWMutex
	sessions map[string]*Session
	comp     RuleCompiler
	log      *slog.Logger
	idleTTL  time.Duration
}

func NewRegistry(comp RuleCompiler, log *slog.Logger) *Registry {
	r := &Registry{sessions: map[string]*Session{}, comp: comp, log: log, idleTTL: 45 * time.Minute}
	go r.janitor()
	return r
}

// Submit routes a validated event to its night. SESSION_START creates the night.
func (r *Registry) Submit(ev *model.Event) Result {
	for attempt := 0; attempt < 2; attempt++ {
		s := r.get(ev.SessionID)
		if s == nil {
			if ev.Type != model.TSessionStart {
				return Result{400, model.ErrorBody(model.ErrUnknownSession)}
			}
			s = r.create(ev)
		}
		if res, ok := s.submit(ev); ok {
			return res
		}
		// actor was evicted between lookup and send; retry once
	}
	return Result{400, model.ErrorBody(model.ErrUnknownSession)}
}

func (r *Registry) get(id string) *Session {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.sessions[id]
}

func (r *Registry) create(ev *model.Event) *Session {
	r.mu.Lock()
	defer r.mu.Unlock()
	if s, ok := r.sessions[ev.SessionID]; ok {
		return s
	}
	s := newSession(ev, r.comp, r.log)
	r.sessions[ev.SessionID] = s
	go s.run()
	return s
}

// janitor evicts nights that have been idle for idleTTL to bound memory.
func (r *Registry) janitor() {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for range t.C {
		now := time.Now()
		r.mu.Lock()
		for id, s := range r.sessions {
			if now.Sub(s.lastActive()) > r.idleTTL {
				s.stop()
				delete(r.sessions, id)
			}
		}
		r.mu.Unlock()
	}
}

// Count returns the number of live nights (for /health diagnostics).
func (r *Registry) Count() int {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return len(r.sessions)
}
