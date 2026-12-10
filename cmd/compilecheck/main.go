// Command compilecheck runs the live LLM compiler over a corpus of rule texts
// with hand-written expected translations and reports accuracy and latency.
//
//	go run ./cmd/compilecheck -corpus testdata/rules_corpus.json
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"nightwatch/internal/compiler"
	"nightwatch/internal/rules"
	"nightwatch/internal/setup"
)

type item struct {
	Text     string `json:"text"`
	When     any    `json:"when"`
	Decision string `json:"decision"`
	Reason   string `json:"reason"`
	Freeze   bool   `json:"freeze"`
	Stop     bool   `json:"stop"`
}

func main() {
	corpus := flag.String("corpus", "testdata/rules_corpus.json", "corpus file")
	par := flag.Int("par", 6, "parallel compiles")
	only := flag.String("only", "", "use only this provider prefix (meta, claude, gemini)")
	verbose := flag.Bool("v", false, "log compiler activity")
	pick := flag.String("pick", "", "comma-separated 1-based item numbers to run (default all)")
	flag.Parse()

	setup.LoadDotEnv(".env")
	var logOut io.Writer = io.Discard
	if *verbose {
		logOut = os.Stderr
	}
	log := slog.New(slog.NewTextHandler(logOut, nil))
	providers := setup.Providers()
	if *only != "" {
		var keep []compiler.Provider
		for _, p := range providers {
			if strings.HasPrefix(p.Name(), *only) {
				keep = append(keep, p)
			}
		}
		providers = keep
	}
	comp := compiler.New(log, providers...)
	comp.SetHedge(setup.Hedge())
	fmt.Println("providers:", comp.Providers())

	b, err := os.ReadFile(*corpus)
	if err != nil {
		panic(err)
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var items []item
	if err := dec.Decode(&items); err != nil {
		panic(err)
	}
	if *pick != "" {
		var sel []item
		for _, p := range strings.Split(*pick, ",") {
			var n int
			if _, err := fmt.Sscan(strings.TrimSpace(p), &n); err == nil && n >= 1 && n <= len(items) {
				sel = append(sel, items[n-1])
			}
		}
		items = sel
	}

	type res struct {
		i   int
		ok  bool
		ms  int64
		msg string
		src string
	}
	out := make([]res, len(items))
	sem := make(chan struct{}, *par)
	var wg sync.WaitGroup
	for i, it := range items {
		wg.Add(1)
		go func(i int, it item) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			ctx, cancel := context.WithTimeout(context.Background(), 6500*time.Millisecond)
			defer cancel()
			t0 := time.Now()
			cr, err := comp.CompileText(ctx, it.Text)
			r := res{i: i, ms: time.Since(t0).Milliseconds()}
			if err != nil {
				r.msg = "ERROR " + err.Error()
				out[i] = r
				return
			}
			r.src = cr.Source
			want, _ := rules.ParseNode(it.When)
			var probs []string
			if canon(want) != canon(cr.When) {
				gb, _ := json.Marshal(cr.When.ToJSON())
				probs = append(probs, "when: got "+string(gb))
			}
			if cr.Decision != it.Decision || cr.Reason != it.Reason || cr.Freeze != it.Freeze || cr.Stop != it.Stop {
				probs = append(probs, fmt.Sprintf("outcome: got %s/%s freeze=%v stop=%v", cr.Decision, cr.Reason, cr.Freeze, cr.Stop))
			}
			if len(cr.Issues) > 0 {
				probs = append(probs, "issues: "+strings.Join(cr.Issues, " | "))
			}
			r.ok = len(probs) == 0 || (len(probs) == 1 && strings.HasPrefix(probs[0], "issues:"))
			r.msg = strings.Join(probs, "\n        ")
			out[i] = r
		}(i, it)
	}
	wg.Wait()
	pass := 0
	var lat []int64
	for _, r := range out {
		mark := "FAIL"
		if r.ok {
			mark = "PASS"
			pass++
		}
		lat = append(lat, r.ms)
		fmt.Printf("[%s] #%02d %5dms %-24s %s\n", mark, r.i+1, r.ms, r.src, trunc(items[r.i].Text, 70))
		if r.msg != "" {
			fmt.Printf("        %s\n", r.msg)
		}
	}
	sort.Slice(lat, func(a, b int) bool { return lat[a] < lat[b] })
	fmt.Printf("\n%d/%d correct   p50=%dms  max=%dms\n", pass, len(items), lat[len(lat)/2], lat[len(lat)-1])
}

func trunc(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// canon is an order-insensitive canonical form: children of all/any sorted,
// single-child groups unwrapped, unknown.* facts unified, numbers normalized.
func canon(n *rules.Node) string {
	switch n.Kind {
	case "all", "any":
		if len(n.Kids) == 1 {
			return canon(n.Kids[0])
		}
		parts := make([]string, 0, len(n.Kids))
		for _, k := range n.Kids {
			parts = append(parts, canon(k))
		}
		sort.Strings(parts)
		return n.Kind + "[" + strings.Join(parts, ",") + "]"
	case "not":
		return "not(" + canon(n.Kids[0]) + ")"
	}
	fact := n.Fact
	if strings.HasPrefix(fact, "unknown.") {
		fact = "unknown.*"
	}
	v := ""
	if n.Op != "is_missing" {
		b, _ := json.Marshal(n.Value)
		var x any
		_ = json.Unmarshal(b, &x)
		b, _ = json.Marshal(x)
		v = string(b)
	}
	return fact + " " + n.Op + " " + v
}
