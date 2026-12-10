package compiler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Gemini calls the Gemini generateContent REST API (fallback provider). It
// rotates over the configured keys and models: a key that answers 429/403 is
// rested for a minute; a model that answers 404 is skipped.
type Gemini struct {
	keys    []string
	models  []string
	next    atomic.Uint64
	mu      sync.Mutex
	resting map[int]time.Time
	noThink sync.Map // model → true when thinkingConfig was rejected
	http    *http.Client
}

func NewGemini(keys, models []string) *Gemini {
	return &Gemini{keys: keys, models: models, resting: map[int]time.Time{},
		http: &http.Client{Timeout: 7 * time.Second}}
}

func (g *Gemini) Name() string { return "gemini" }

type gemStatusErr struct {
	code int
	body string
}

func (e *gemStatusErr) Error() string { return fmt.Sprintf("gemini HTTP %d: %s", e.code, e.body) }

func (g *Gemini) pickKey() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	n := len(g.keys)
	for i := 0; i < n; i++ {
		k := int(g.next.Add(1)-1) % n
		if until, ok := g.resting[k]; !ok || time.Now().After(until) {
			return k
		}
	}
	return int(g.next.Add(1)-1) % n
}

func (g *Gemini) rest(k int) {
	g.mu.Lock()
	g.resting[k] = time.Now().Add(time.Minute)
	g.mu.Unlock()
}

func (g *Gemini) Complete(ctx context.Context, system, user string) (string, error) {
	if len(g.keys) == 0 {
		return "", errors.New("no Gemini keys")
	}
	var lastErr error
	for _, model := range g.models {
		for try := 0; try < 3 && ctx.Err() == nil; try++ {
			k := g.pickKey()
			out, err := g.call(ctx, g.keys[k], model, system, user)
			if err == nil {
				return out, nil
			}
			lastErr = err
			var se *gemStatusErr
			if errors.As(err, &se) {
				switch {
				case se.code == 404:
					goto nextModel
				case se.code == 400 && strings.Contains(strings.ToLower(se.body), "thinking"):
					g.noThink.Store(model, true)
					continue
				case se.code == 429 || se.code == 403 || se.code == 401:
					g.rest(k)
					continue
				case se.code >= 500:
					continue
				}
				goto nextModel
			}
		}
	nextModel:
	}
	if lastErr == nil {
		lastErr = errors.New("gemini: no attempt made")
	}
	return "", lastErr
}

func (g *Gemini) call(ctx context.Context, key, model, system, user string) (string, error) {
	gen := map[string]any{"responseMimeType": "application/json"}
	if _, off := g.noThink.Load(model); !off {
		gen["thinkingConfig"] = map[string]any{"thinkingLevel": "low"}
	}
	body := map[string]any{
		"systemInstruction": map[string]any{"parts": []any{map[string]any{"text": system}}},
		"contents":          []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": user}}}},
		"generationConfig":  gen,
	}
	b, _ := json.Marshal(body)
	url := "https://generativelanguage.googleapis.com/v1beta/models/" + model + ":generateContent"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(b))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-goog-api-key", key)
	resp, err := g.http.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	rb, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return "", &gemStatusErr{code: resp.StatusCode, body: trunc(string(rb), 300)}
	}
	var r struct {
		Candidates []struct {
			Content struct {
				Parts []struct {
					Text    string `json:"text"`
					Thought bool   `json:"thought"`
				} `json:"parts"`
			} `json:"content"`
		} `json:"candidates"`
	}
	if err := json.Unmarshal(rb, &r); err != nil {
		return "", fmt.Errorf("gemini: bad response: %v", err)
	}
	var sb strings.Builder
	for _, c := range r.Candidates {
		for _, p := range c.Content.Parts {
			if !p.Thought {
				sb.WriteString(p.Text)
			}
		}
		break
	}
	if sb.Len() == 0 {
		return "", errors.New("gemini: empty response")
	}
	return sb.String(), nil
}
