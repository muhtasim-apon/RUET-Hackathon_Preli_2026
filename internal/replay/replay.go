// Package replay plays a night file (the official Night 0 format) against a
// running service, the way the grader does, and diffs every answer.
package replay

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"reflect"
	"sort"
	"strings"
	"sync"
	"time"
)

type Night struct {
	Night      string     `json:"night"`
	Waves      []Wave     `json:"waves"`
	Deliveries []Delivery `json:"deliveries"`
}

type Wave struct {
	Kind  string  `json:"kind"`
	Order []int64 `json:"order"`
}

type Delivery struct {
	Event  map[string]any `json:"event"`
	Wave   string         `json:"wave"`
	Block  *int           `json:"block"`
	Status int            `json:"status"`
	Body   map[string]any `json:"body"`
}

type Outcome struct {
	Seq      int64
	Status   int
	Body     map[string]any
	Raw      string
	Ms       int64
	Problems []string
}

func Load(path string) (*Night, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var n Night
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	if err := dec.Decode(&n); err != nil {
		return nil, err
	}
	return &n, nil
}

// Run plays the night against base. sessionSuffix makes the session id unique
// so a night can be replayed many times against one server.
func Run(base string, n *Night, sessionSuffix string, stagger time.Duration) []Outcome {
	client := &http.Client{Timeout: 9 * time.Second}
	var outs []Outcome
	var mu sync.Mutex
	send := func(d Delivery) {
		ev := map[string]any{}
		for k, v := range d.Event {
			ev[k] = v
		}
		if sessionSuffix != "" {
			ev["session_id"] = fmt.Sprint(ev["session_id"]) + sessionSuffix
		}
		b, _ := json.Marshal(ev)
		t0 := time.Now()
		resp, err := client.Post(strings.TrimRight(base, "/")+"/decide", "application/json", bytes.NewReader(b))
		o := Outcome{Seq: seqOf(d.Event)}
		o.Ms = time.Since(t0).Milliseconds()
		if err != nil {
			o.Problems = append(o.Problems, "request error: "+err.Error())
		} else {
			rb, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			o.Status, o.Raw = resp.StatusCode, string(rb)
			dec := json.NewDecoder(bytes.NewReader(rb))
			dec.UseNumber()
			_ = dec.Decode(&o.Body)
			o.Problems = Diff(d.Status, d.Body, o.Status, o.Body)
		}
		mu.Lock()
		outs = append(outs, o)
		mu.Unlock()
	}

	i := 0
	for i < len(n.Deliveries) {
		d := n.Deliveries[i]
		if d.Wave == "ooo" && d.Block != nil {
			blk := *d.Block
			var group []Delivery
			for i < len(n.Deliveries) && n.Deliveries[i].Wave == "ooo" && n.Deliveries[i].Block != nil && *n.Deliveries[i].Block == blk {
				group = append(group, n.Deliveries[i])
				i++
			}
			order := []int64{}
			if blk < len(n.Waves) {
				order = n.Waves[blk].Order
			}
			bySeq := map[int64]Delivery{}
			for _, g := range group {
				bySeq[seqOf(g.Event)] = g
			}
			var wg sync.WaitGroup
			sent := map[int64]bool{}
			for _, s := range order {
				g, ok := bySeq[s]
				if !ok {
					continue
				}
				sent[s] = true
				wg.Add(1)
				go func(g Delivery) { defer wg.Done(); send(g) }(g)
				time.Sleep(stagger)
			}
			for _, g := range group { // anything not named in the order
				if !sent[seqOf(g.Event)] {
					wg.Add(1)
					go func(g Delivery) { defer wg.Done(); send(g) }(g)
				}
			}
			wg.Wait()
			continue
		}
		send(d)
		i++
	}
	sort.SliceStable(outs, func(a, b int) bool { return outs[a].Seq < outs[b].Seq })
	return outs
}

func seqOf(ev map[string]any) int64 {
	switch v := ev["seq"].(type) {
	case json.Number:
		i, _ := v.Int64()
		return i
	case float64:
		return int64(v)
	}
	return 0
}

// Diff compares every graded field: status, decision, reason_codes,
// matched_rules, actions, balance_after and each fact (explanation is free text).
func Diff(wantStatus int, want map[string]any, gotStatus int, got map[string]any) []string {
	var p []string
	if wantStatus != gotStatus {
		p = append(p, fmt.Sprintf("status: want %d got %d", wantStatus, gotStatus))
	}
	for _, k := range []string{"error", "decision", "reason_codes", "matched_rules", "actions", "balance_after"} {
		w, wok := want[k]
		g, gok := got[k]
		if wok != gok || !eq(w, g) {
			p = append(p, fmt.Sprintf("%s: want %s got %s", k, js(w), js(g)))
		}
	}
	wf, _ := want["facts"].(map[string]any)
	gf, _ := got["facts"].(map[string]any)
	for k, w := range wf {
		g, ok := gf[k]
		if !ok || !eq(w, g) {
			p = append(p, fmt.Sprintf("facts.%s: want %s got %s", k, js(w), js(g)))
		}
	}
	for k, g := range gf {
		if _, ok := wf[k]; !ok {
			p = append(p, fmt.Sprintf("facts.%s: unexpected %s", k, js(g)))
		}
	}
	if d, ok := want["decision"].(string); ok && d != "ACK" {
		if e, _ := got["explanation"].(string); e == "" {
			p = append(p, "explanation: empty")
		}
	}
	return p
}

func eq(a, b any) bool { return reflect.DeepEqual(norm(a), norm(b)) }

func norm(v any) any {
	b, _ := json.Marshal(v)
	var out any
	_ = json.Unmarshal(b, &out)
	return out
}

func js(v any) string {
	if v == nil {
		return "<absent>"
	}
	b, _ := json.Marshal(v)
	return string(b)
}
