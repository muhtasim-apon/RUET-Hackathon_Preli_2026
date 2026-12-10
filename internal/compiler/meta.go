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
	"time"
)

// Meta calls Meta Model API's OpenAI-compatible Chat Completions endpoint
// (https://api.meta.ai/v1/chat/completions). Rate limits are per team and per
// model, so on 429/5xx it moves to the next configured model.
type Meta struct {
	key    string
	models []string
	effort string
	http   *http.Client
}

func NewMeta(key string, models []string, effort string) *Meta {
	return &Meta{key: key, models: models, effort: effort,
		http: &http.Client{Timeout: 7 * time.Second}}
}

// Warm opens the connection and checks the key once at boot.
func (m *Meta) Warm(ctx context.Context) error {
	_, err := m.Complete(ctx, SystemPrompt, "Rule text:\n"+warmText)
	return err
}

func (m *Meta) Name() string { return "meta:" + strings.Join(m.models, ",") }

type metaStatusErr struct {
	code int
	body string
}

func (e *metaStatusErr) Error() string { return fmt.Sprintf("meta HTTP %d: %s", e.code, e.body) }

func (m *Meta) Complete(ctx context.Context, system, user string) (string, error) {
	var lastErr error
	for _, model := range m.models {
		if ctx.Err() != nil {
			break
		}
		out, err := m.call(ctx, model, system, user)
		if err == nil {
			return out, nil
		}
		lastErr = err
		var se *metaStatusErr
		if errors.As(err, &se) && (se.code == 401 || se.code == 403) {
			break // bad key: other models will fail the same way
		}
	}
	if lastErr == nil {
		lastErr = errors.New("meta: no attempt made")
	}
	return "", lastErr
}

func (m *Meta) call(ctx context.Context, model, system, user string) (string, error) {
	body := map[string]any{
		"model": model,
		"messages": []any{
			map[string]any{"role": "system", "content": system},
			map[string]any{"role": "user", "content": user},
		},
		"max_tokens": 8000,
	}
	if m.effort != "" {
		body["reasoning_effort"] = m.effort
	}
	b, _ := json.Marshal(body)
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.meta.ai/v1/chat/completions", bytes.NewReader(b))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+m.key)
	resp, err := m.http.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	rb, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return "", &metaStatusErr{code: resp.StatusCode, body: trunc(string(rb), 300)}
	}
	var r struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(rb, &r); err != nil {
		return "", fmt.Errorf("meta: bad response: %v", err)
	}
	if len(r.Choices) == 0 || strings.TrimSpace(r.Choices[0].Message.Content) == "" {
		return "", errors.New("meta: empty response")
	}
	return r.Choices[0].Message.Content, nil
}
