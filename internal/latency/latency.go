// Package latency emits structured spans we can grep out of logs.
package latency

import (
	"crypto/rand"
	"encoding/hex"
	"log/slog"
	"sync/atomic"
	"time"
)

var (
	current     atomic.Pointer[string]
	currentCall atomic.Pointer[string]
)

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

// SetCall remembers the current call's identifier (e.g. Twilio CallSid).
func SetCall(id string) { currentCall.Store(&id) }

// CurrentCall returns the active call ID, or "".
func CurrentCall() string {
	if p := currentCall.Load(); p != nil {
		return *p
	}
	return ""
}

// Span emits a latency marker. Logged via slog AND persisted via eventlog so
// SQL queries on the events table can derive timings.
func Span(name string) {
	slog.Info("latency_span",
		"span", name, "turn_id", CurrentTurn(), "ts_ms", time.Now().UnixMilli())
	emit(name)
}

// emit is set by main wiring to avoid an import cycle latency -> eventlog.
var emit = func(name string) {}

// SetEmitter wires a callback that latency calls in addition to slog. Used by
// main to bridge into eventlog.
func SetEmitter(fn func(name string)) { emit = fn }

func newID() string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return "t_" + hex.EncodeToString(b)
}
