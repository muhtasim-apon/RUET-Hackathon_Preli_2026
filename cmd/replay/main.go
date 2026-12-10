// Command replay plays a night file against a running service and diffs
// every answer field by field.
//
//	go run ./cmd/replay -night testdata/night0.json -base http://localhost:8080
package main

import (
	"flag"
	"fmt"
	"os"
	"time"

	"nightwatch/internal/replay"
)

func main() {
	night := flag.String("night", "testdata/night0.json", "night file")
	base := flag.String("base", "http://localhost:8080", "service base URL")
	runs := flag.Int("runs", 1, "how many times to replay (each with a fresh session id)")
	stagger := flag.Duration("stagger", 60*time.Millisecond, "delay between sends inside an out-of-order wave")
	flag.Parse()

	n, err := replay.Load(*night)
	if err != nil {
		fmt.Fprintln(os.Stderr, "load:", err)
		os.Exit(2)
	}
	failed := 0
	for r := 0; r < *runs; r++ {
		suffix := fmt.Sprintf("-r%d-%d", r, time.Now().UnixNano())
		for _, o := range replay.Run(*base, n, suffix, *stagger) {
			mark := "PASS"
			if len(o.Problems) > 0 {
				mark = "FAIL"
				failed++
			}
			fmt.Printf("[%s] seq=%d status=%d %dms %s\n", mark, o.Seq, o.Status, o.Ms, o.Raw)
			for _, p := range o.Problems {
				fmt.Printf("       - %s\n", p)
			}
		}
	}
	if failed > 0 {
		fmt.Printf("\n%d answer(s) differ\n", failed)
		os.Exit(1)
	}
	fmt.Println("\nall answers match")
}
