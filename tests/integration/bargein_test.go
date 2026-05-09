package integration

import (
	"context"
	"testing"
	"time"

	"github.com/tarungopal/livetalk/internal/calendar"
	"github.com/tarungopal/livetalk/internal/convo"
	"github.com/tarungopal/livetalk/internal/openaiclient"
	"github.com/tarungopal/livetalk/internal/tools"
	"github.com/tarungopal/livetalk/internal/tts"
	"github.com/tarungopal/livetalk/internal/turn"
)

// slowLLM emits one character per 50ms so we have time to barge in.
type slowLLM struct{ text string }

func (s *slowLLM) Stream(ctx context.Context, msgs []openaiclient.Message,
	defs []tools.Definition, out chan<- openaiclient.TokenEvent) error {
	for _, c := range s.text {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
			out <- openaiclient.TokenEvent{Text: string(c)}
			time.Sleep(50 * time.Millisecond)
		}
	}
	out <- openaiclient.TokenEvent{Done: true}
	return nil
}

func TestBargeInFlushesQueue(t *testing.T) {
	cal := calendar.NewMock()
	reg := tools.New(cal)
	q := tts.NewQueue(64)
	llm := &slowLLM{text: "this is a long-winded reply that we will interrupt soon"}

	tm := turn.NewManager(turn.Config{BargeInConfirmMs: 100})
	go tm.Run()
	defer tm.Stop()

	o := convo.New(convo.Deps{
		LLM: llm, TTS: stubTTS{}, Tools: reg, Queue: q,
		SystemPrompt: "test",
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	go o.Run(ctx)
	go func() {
		for ev := range tm.Events() {
			o.OnTurnReady(ev)
		}
	}()

	tm.OnVad(turn.VadEvent{Kind: turn.SpeechStart, Time: 0})
	tm.OnVad(turn.VadEvent{Kind: turn.SpeechEnd, Time: 800})
	tm.OnStt(turn.SttEvent{Final: true, Text: "hello", Time: 850})

	time.Sleep(100 * time.Millisecond)
	tm.AgentStartedSpeaking()

	tm.OnVad(turn.VadEvent{Kind: turn.SpeechStart, Time: 1100})
	time.Sleep(150 * time.Millisecond)

	deadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) {
		if len(q.Out()) == 0 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("queue not flushed after barge-in (depth=%d)", len(q.Out()))
}
