package audio

import (
	"testing"
	"time"
)

func TestRouterFansOut(t *testing.T) {
	r := NewRouter()
	a := r.Subscribe(8)
	b := r.Subscribe(8)
	r.Publish([]int16{1, 2, 3})

	wait := time.After(100 * time.Millisecond)
	for _, ch := range []chan []int16{a, b} {
		select {
		case got := <-ch:
			if len(got) != 3 {
				t.Fatalf("got %d samples", len(got))
			}
		case <-wait:
			t.Fatal("subscriber didn't receive")
		}
	}
}

func TestRouterDropsOnSlowConsumer(t *testing.T) {
	r := NewRouter()
	r.Subscribe(1)
	for i := 0; i < 10; i++ {
		r.Publish([]int16{int16(i)})
	}
}
