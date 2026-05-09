package eventlog

import (
	"context"
	"testing"
	"time"
)

func TestNoOpLogger(t *testing.T) {
	l, err := New(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	// Should not panic or block.
	l.Log("call1", "turn1", "test_event", map[string]any{"k": "v"})
}

func TestNoOpDoesNotBlock(t *testing.T) {
	l, _ := New(context.Background(), "")
	defer l.Close()
	done := make(chan struct{})
	go func() {
		for i := 0; i < 10000; i++ {
			l.Log("c", "t", "k", nil)
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("no-op Log blocked")
	}
}
