package audio

import "sync"

// Router fans out PCM frames to N subscribers. Slow subscribers drop frames
// rather than blocking the publisher (we'd rather lose a frame than stall the
// audio path).
type Router struct {
	mu   sync.RWMutex
	subs []chan []int16
}

func NewRouter() *Router { return &Router{} }

func (r *Router) Subscribe(buf int) chan []int16 {
	ch := make(chan []int16, buf)
	r.mu.Lock()
	r.subs = append(r.subs, ch)
	r.mu.Unlock()
	return ch
}

func (r *Router) Publish(frame []int16) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	for _, ch := range r.subs {
		select {
		case ch <- frame:
		default:
		}
	}
}

func (r *Router) Close() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, ch := range r.subs {
		close(ch)
	}
	r.subs = nil
}
