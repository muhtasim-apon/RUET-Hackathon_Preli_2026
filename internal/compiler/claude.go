package compiler

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"
)

// Claude calls the Anthropic Messages API (primary provider).
type Claude struct {
	client   anthropic.Client
	model    string
	effort   string
	thinking bool
}

// NewClaude builds the provider. thinking=false disables adaptive thinking
// (allowed on Haiku 5.5 at effort high or below) for the lowest latency.
func NewClaude(apiKey, model, effort string, thinking bool) *Claude {
	return &Claude{
		client: anthropic.NewClient(option.WithAPIKey(apiKey), option.WithMaxRetries(1),
			option.WithRequestTimeout(6*time.Second)),
		model: model, effort: effort, thinking: thinking,
	}
}

func (c *Claude) Name() string { return "claude:" + c.model }

func (c *Claude) Complete(ctx context.Context, system, user string) (string, error) {
	p := anthropic.MessageNewParams{
		Model:     anthropic.Model(c.model),
		MaxTokens: 8000,
		System: []anthropic.TextBlockParam{{
			Text:         system,
			CacheControl: anthropic.CacheControlEphemeralParam{TTL: anthropic.CacheControlEphemeralTTLTTL1h},
		}},
		Messages: []anthropic.MessageParam{anthropic.NewUserMessage(anthropic.NewTextBlock(user))},
	}
	if !c.thinking {
		p.Thinking = anthropic.ThinkingConfigParamUnion{OfDisabled: &anthropic.ThinkingConfigDisabledParam{}}
	}
	if c.effort != "" {
		p.OutputConfig = anthropic.OutputConfigParam{Effort: anthropic.OutputConfigEffort(c.effort)}
	}
	resp, err := c.client.Messages.New(ctx, p)
	if err != nil {
		return "", err
	}
	var sb strings.Builder
	for _, b := range resp.Content {
		if t, ok := b.AsAny().(anthropic.TextBlock); ok {
			sb.WriteString(t.Text)
		}
	}
	if sb.Len() == 0 {
		return "", errors.New("empty response (stop_reason " + string(resp.StopReason) + ")")
	}
	return sb.String(), nil
}

// Warm writes the system prompt into the 1-hour prompt cache and opens the
// connection, so the first real compile is fast.
func (c *Claude) Warm(ctx context.Context) error {
	_, err := c.Complete(ctx, SystemPrompt, "Rule text:\n"+warmText)
	return err
}
