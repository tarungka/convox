// Package latency emits structured spans we can grep out of logs.
package latency

import (
	"crypto/rand"
	"encoding/hex"
	"log/slog"
	"sync/atomic"
	"time"
)

var current atomic.Pointer[string]

// StartTurn sets a fresh turn ID and returns it. Called when the orchestrator
// begins processing a user turn.
func StartTurn() string {
	id := newID()
	current.Store(&id)
	return id
}

// CurrentTurn returns the active turn ID, or "" if none.
func CurrentTurn() string {
	if p := current.Load(); p != nil {
		return *p
	}
	return ""
}

// Span emits a single log line. Use to mark important moments in a turn.
//
//	latency.Span("openai_first_token")
func Span(name string) {
	slog.Info("latency_span",
		"span", name, "turn_id", CurrentTurn(), "ts_ms", time.Now().UnixMilli())
}

func newID() string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return "t_" + hex.EncodeToString(b)
}
