// Package tts implements an outbound audio FIFO with mid-stream flush.
package tts

import "sync"

type Queue struct {
	mu     sync.Mutex
	out    chan []byte
	closed bool
}

// NewQueue creates a queue with the given buffer depth. Frames over capacity
// will block the producer (backpressure).
func NewQueue(capacity int) *Queue {
	return &Queue{out: make(chan []byte, capacity)}
}

func (q *Queue) Enqueue(frame []byte) {
	q.mu.Lock()
	if q.closed {
		q.mu.Unlock()
		return
	}
	ch := q.out
	q.mu.Unlock()
	ch <- frame
}

func (q *Queue) Out() <-chan []byte { return q.out }

// Flush drops everything currently buffered. The channel itself stays open so
// new frames after Flush are delivered normally.
func (q *Queue) Flush() {
	q.mu.Lock()
	defer q.mu.Unlock()
	for {
		select {
		case <-q.out:
		default:
			return
		}
	}
}

func (q *Queue) Close() {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed {
		return
	}
	q.closed = true
	close(q.out)
}
