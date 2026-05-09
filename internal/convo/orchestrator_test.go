package convo

import (
	"context"
	"testing"
	"time"

	"github.com/tarungopal/livetalk/internal/calendar"
	"github.com/tarungopal/livetalk/internal/openaiclient"
	"github.com/tarungopal/livetalk/internal/tools"
	"github.com/tarungopal/livetalk/internal/tts"
	"github.com/tarungopal/livetalk/internal/turn"
)

type fakeLLM struct {
	replies []string
	idx     int
}

func (f *fakeLLM) Stream(ctx context.Context, msgs []openaiclient.Message, defs []tools.Definition, out chan<- openaiclient.TokenEvent) error {
	if f.idx >= len(f.replies) {
		f.idx = len(f.replies) - 1
	}
	for _, c := range f.replies[f.idx] {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		out <- openaiclient.TokenEvent{Text: string(c)}
	}
	out <- openaiclient.TokenEvent{Done: true}
	f.idx++
	return nil
}

type fakeTTS struct{}

func (fakeTTS) Speak(ctx context.Context, text, voice string) (<-chan []byte, <-chan error) {
	frames := make(chan []byte, 1)
	errs := make(chan error, 1)
	frames <- []byte(text)
	close(frames)
	close(errs)
	return frames, errs
}

func TestSimpleTurn(t *testing.T) {
	cal := calendar.NewMock()
	reg := tools.New(cal)
	q := tts.NewQueue(8)
	llm := &fakeLLM{replies: []string{"Hi! How can I help?"}}
	o := New(Deps{
		LLM: llm, TTS: fakeTTS{}, Tools: reg, Queue: q,
		SystemPrompt: "you are a salon receptionist",
	})

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	go o.Run(ctx)

	o.OnTurnReady(turn.Event{Kind: turn.TurnReady, Text: "hello"})

	select {
	case got := <-q.Out():
		if string(got) != "Hi! How can I help?" {
			t.Fatalf("got %q", got)
		}
	case <-ctx.Done():
		t.Fatal("no TTS output")
	}
}
