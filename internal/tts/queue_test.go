package tts

import (
	"testing"
	"time"
)

func TestEnqueueDequeue(t *testing.T) {
	q := NewQueue(8)
	q.Enqueue([]byte{1, 2, 3})
	got := <-q.Out()
	if string(got) != string([]byte{1, 2, 3}) {
		t.Fatal("mismatch")
	}
}

func TestFlushDropsPending(t *testing.T) {
	q := NewQueue(8)
	q.Enqueue([]byte{1})
	q.Enqueue([]byte{2})
	q.Flush()
	select {
	case b := <-q.Out():
		t.Fatalf("expected no frames after flush, got %v", b)
	case <-time.After(20 * time.Millisecond):
	}
}

func TestEnqueueAfterFlushWorks(t *testing.T) {
	q := NewQueue(8)
	q.Enqueue([]byte{1})
	q.Flush()
	q.Enqueue([]byte{9})
	got := <-q.Out()
	if got[0] != 9 {
		t.Fatal("post-flush frame lost")
	}
}

func TestCloseStopsConsumer(t *testing.T) {
	q := NewQueue(2)
	q.Close()
	if _, ok := <-q.Out(); ok {
		t.Fatal("expected closed channel")
	}
}
