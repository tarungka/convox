// Command latency-report parses livetalkd structured logs and prints P50/P95
// timings for each phase of a turn, grouped by turn_id.
package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"sort"
)

type entry struct {
	Span   string `json:"span"`
	TurnID string `json:"turn_id"`
	TsMs   int64  `json:"ts_ms"`
}

func main() {
	r := bufio.NewScanner(os.Stdin)
	turns := map[string]map[string]int64{}
	for r.Scan() {
		var e entry
		if err := json.Unmarshal(r.Bytes(), &e); err != nil {
			continue
		}
		if e.Span == "" || e.TurnID == "" {
			continue
		}
		if turns[e.TurnID] == nil {
			turns[e.TurnID] = map[string]int64{}
		}
		turns[e.TurnID][e.Span] = e.TsMs
	}
	pairs := []struct{ from, to string }{
		{"vad_speech_end", "stt_final"},
		{"stt_final", "openai_first_token"},
		{"openai_first_token", "tts_first_frame"},
		{"tts_first_frame", "twilio_first_frame_out"},
		{"vad_speech_end", "twilio_first_frame_out"},
	}
	for _, p := range pairs {
		var deltas []int64
		for _, t := range turns {
			a, ok1 := t[p.from]
			b, ok2 := t[p.to]
			if !ok1 || !ok2 {
				continue
			}
			deltas = append(deltas, b-a)
		}
		if len(deltas) == 0 {
			fmt.Printf("%s -> %s: no data\n", p.from, p.to)
			continue
		}
		sort.Slice(deltas, func(i, j int) bool { return deltas[i] < deltas[j] })
		p50 := deltas[len(deltas)/2]
		p95 := deltas[(len(deltas)*95)/100]
		fmt.Printf("%s -> %s: P50=%dms P95=%dms n=%d\n", p.from, p.to, p50, p95, len(deltas))
	}
}
