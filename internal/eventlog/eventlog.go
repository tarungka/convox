// Package eventlog persists structured debug events to Postgres asynchronously.
//
// Realtime call paths must NOT block on DB writes. Calls to Log() drop the
// event into a buffered channel; a background writer drains the channel into
// the events table in small batches. If the channel is full (DB is slow or
// down), the event is dropped and the drop is logged via slog — we'd rather
// lose visibility than introduce audio jitter.
//
// If no DSN is provided to New(), Log() becomes a no-op (still emits to slog
// for local debugging without Postgres).
package eventlog

import (
	"context"
	"encoding/json"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

type Event struct {
	TS     time.Time
	CallID string
	TurnID string
	Kind   string
	Data   map[string]any
}

type Logger struct {
	pool    *pgxpool.Pool
	queue   chan Event
	stopCh  chan struct{}
	doneCh  chan struct{}
	dropped atomic.Uint64
}

// Default is the package-level logger used by package functions Log / Close.
// Set it via Init() in main.
var Default *Logger

// Init constructs the default logger with the given DSN and stores it in
// Default. Safe to call with empty dsn (becomes no-op).
func Init(ctx context.Context, dsn string) error {
	l, err := New(ctx, dsn)
	if err != nil {
		return err
	}
	Default = l
	return nil
}

// Log writes via the Default logger. No-op if Default is nil.
func Log(callID, turnID, kind string, data map[string]any) {
	if Default == nil {
		return
	}
	Default.Log(callID, turnID, kind, data)
}

// Close shuts down the Default logger. No-op if nil.
func Close() error {
	if Default == nil {
		return nil
	}
	err := Default.Close()
	Default = nil
	return err
}

// New connects to Postgres and starts the background writer. If dsn is empty,
// returns a no-op logger that still emits to slog.
func New(ctx context.Context, dsn string) (*Logger, error) {
	l := &Logger{
		queue:  make(chan Event, 1024),
		stopCh: make(chan struct{}),
		doneCh: make(chan struct{}),
	}
	if dsn == "" {
		slog.Info("eventlog: no DSN, db logging disabled (slog only)")
		close(l.doneCh)
		return l, nil
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, err
	}
	cfg.MaxConns = 4
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, err
	}
	l.pool = pool
	go l.run()
	slog.Info("eventlog: writer started", "dsn_host", redactedHost(dsn))
	return l, nil
}

// Log enqueues an event. Non-blocking: drops on full queue.
func (l *Logger) Log(callID, turnID, kind string, data map[string]any) {
	if data == nil {
		data = map[string]any{}
	}
	e := Event{TS: time.Now(), CallID: callID, TurnID: turnID, Kind: kind, Data: data}
	// Always emit to slog for live tailing.
	slog.Info("event", "kind", kind, "call_id", callID, "turn_id", turnID, "data", data)
	if l.pool == nil {
		return
	}
	select {
	case l.queue <- e:
	default:
		n := l.dropped.Add(1)
		if n%100 == 1 {
			slog.Warn("eventlog: queue full, dropping events", "total_dropped", n)
		}
	}
}

func (l *Logger) Close() error {
	if l.pool == nil {
		return nil
	}
	close(l.stopCh)
	<-l.doneCh
	l.pool.Close()
	return nil
}

const insertSQL = `INSERT INTO events (ts, call_id, turn_id, kind, data) VALUES ($1, NULLIF($2,''), NULLIF($3,''), $4, $5)`

func (l *Logger) run() {
	defer close(l.doneCh)
	flushTick := time.NewTicker(200 * time.Millisecond)
	defer flushTick.Stop()
	batch := make([]Event, 0, 64)
	flush := func() {
		if len(batch) == 0 {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		// Simple sequential inserts — keeps things readable. Volume is
		// modest (low hundreds/sec at most).
		for _, e := range batch {
			b, _ := json.Marshal(e.Data)
			if _, err := l.pool.Exec(ctx, insertSQL, e.TS, e.CallID, e.TurnID, e.Kind, b); err != nil {
				slog.Error("eventlog: insert", "err", err, "kind", e.Kind)
			}
		}
		batch = batch[:0]
	}
	for {
		select {
		case <-l.stopCh:
			// Drain remaining queue.
			for {
				select {
				case e := <-l.queue:
					batch = append(batch, e)
				default:
					flush()
					return
				}
			}
		case e := <-l.queue:
			batch = append(batch, e)
			if len(batch) >= 64 {
				flush()
			}
		case <-flushTick.C:
			flush()
		}
	}
}

func redactedHost(dsn string) string {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil || cfg.ConnConfig == nil {
		return "?"
	}
	return cfg.ConnConfig.Host
}
