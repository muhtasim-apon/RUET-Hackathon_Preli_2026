// Package setup builds the LLM provider chain from environment variables so
// the server and the offline tools use exactly the same configuration.
package setup

import (
	"bufio"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode"

	"nightwatch/internal/compiler"
)

// Providers returns the chain. Default order (LLM_ORDER=meta,claude,gemini):
//   - Meta muse-ember-1.1: 22/22 on the rule corpus, ~1.7 s, 150 RPM, free
//     until 15 Dec, $149 credits after that;
//   - Claude Haiku 5.5: 22/22, ~1.3 s, but only a small paid balance, so it
//     is the hedge (starts on Meta failure or after HEDGE_MS);
//   - Gemini: last resort (free tier, 5 RPM per model).
//
// A provider is included only when its key is set.
func Providers() []compiler.Provider {
	byName := map[string]compiler.Provider{}
	if k := clean(os.Getenv("ANTHROPIC_API_KEY")); k != "" {
		byName["claude"] = compiler.NewClaude(k,
			Env("NW_CLAUDE_MODEL", "claude-haiku-5-5"),
			Env("NW_CLAUDE_EFFORT", "low"),
			Env("NW_CLAUDE_THINKING", "on") != "off")
	}
	if k := clean(os.Getenv("META_API_KEY")); k != "" {
		byName["meta"] = compiler.NewMeta(k,
			List(Env("META_MODEL", "muse-ember-1.1,muse-ember-1.0")),
			Env("META_EFFORT", "minimal"))
	}
	if keys := List(os.Getenv("GEMINI_API_KEYS")); len(keys) > 0 {
		byName["gemini"] = compiler.NewGemini(keys,
			List(Env("GEMINI_MODEL", "gemini-4-hydrogen,gemini-3.8-flash,gemini-3.5-flash,gemini-3.5-flash-lite")))
	}
	var ps []compiler.Provider
	for _, n := range List(Env("LLM_ORDER", "meta,claude,gemini")) {
		if p, ok := byName[strings.ToLower(n)]; ok {
			ps = append(ps, p)
			delete(byName, strings.ToLower(n))
		}
	}
	for _, n := range []string{"meta", "claude", "gemini"} { // anything not listed goes last
		if p, ok := byName[n]; ok {
			ps = append(ps, p)
		}
	}
	return ps
}

// Hedge is how long one provider may run before the next one also starts.
func Hedge() time.Duration {
	if ms, err := strconv.Atoi(Env("HEDGE_MS", "2500")); err == nil && ms > 0 {
		return time.Duration(ms) * time.Millisecond
	}
	return 2500 * time.Millisecond
}

func Env(k, def string) string {
	if v := strings.TrimSpace(os.Getenv(k)); v != "" {
		return v
	}
	return def
}

// clean strips whitespace, newlines and wrapping quotes that easily sneak in
// when a key is pasted into a dashboard.
func clean(s string) string {
	return strings.TrimFunc(s, func(r rune) bool {
		return unicode.IsSpace(r) || r == 34 || r == 39 || r == 96 // whitespace, " ' `
	})
}

func List(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = clean(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// LoadDotEnv sets KEY=VALUE pairs from a local file without overriding the
// real environment. A missing file is fine (production uses real env vars).
func LoadDotEnv(path string) {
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
