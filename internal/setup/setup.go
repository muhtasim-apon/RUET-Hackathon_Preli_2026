// Package setup builds the LLM provider chain from environment variables so
// the server and the offline tools use exactly the same configuration.
package setup

import (
	"bufio"
	"os"
	"strconv"
	"strings"
	"time"

	"nightwatch/internal/compiler"
)

// Providers returns the chain in order: Claude Haiku (primary) → Gemini
// (fallback). Nothing else. A provider is included only when its key is set.
func Providers() []compiler.Provider {
	var ps []compiler.Provider
	if k := strings.TrimSpace(os.Getenv("ANTHROPIC_API_KEY")); k != "" {
		ps = append(ps, compiler.NewClaude(k,
			Env("NW_CLAUDE_MODEL", "claude-haiku-5-5"),
			Env("NW_CLAUDE_EFFORT", "low"),
			Env("NW_CLAUDE_THINKING", "on") != "off"))
	}
	if keys := List(os.Getenv("GEMINI_API_KEYS")); len(keys) > 0 {
		ps = append(ps, compiler.NewGemini(keys,
			List(Env("GEMINI_MODEL", "gemini-4-hydrogen,gemini-3.8-flash,gemini-3.5-flash,gemini-3.5-flash-lite"))))
	}
	return ps
}

// Hedge is how long one provider may run before the next one also starts.
func Hedge() time.Duration {
	if ms, err := strconv.Atoi(Env("HEDGE_MS", "3000")); err == nil && ms > 0 {
		return time.Duration(ms) * time.Millisecond
	}
	return 3 * time.Second
}

func Env(k, def string) string {
	if v := strings.TrimSpace(os.Getenv(k)); v != "" {
		return v
	}
	return def
}

func List(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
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
