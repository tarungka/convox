package integration

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/tarungopal/livetalk/internal/calendar"
	"github.com/tarungopal/livetalk/internal/convo"
	"github.com/tarungopal/livetalk/internal/openaiclient"
	"github.com/tarungopal/livetalk/internal/tools"
	"github.com/tarungopal/livetalk/internal/tts"
	"github.com/tarungopal/livetalk/internal/turn"
	"github.com/tarungopal/livetalk/internal/twilio"
)

// stubLLM emits a tool call to book_appointment and a confirmation message.
type stubLLM struct {
	scripted []string
}

func (s *stubLLM) Stream(ctx context.Context, msgs []openaiclient.Message,
	defs []tools.Definition, out chan<- openaiclient.TokenEvent) error {
	if len(s.scripted) == 0 {
		return nil
	}
	step := s.scripted[0]
	s.scripted = s.scripted[1:]
	if step == "BOOK" {
		out <- openaiclient.TokenEvent{ToolCall: &openaiclient.ToolCall{
			ID: "c1", Type: "function",
			Function: openaiclient.ToolCallFunc{
				Name:      "book_appointment",
				Arguments: `{"service":"haircut","stylist":"Maya","datetime":"2026-05-12T15:00:00Z","customer_name":"Tarun","customer_phone":"+15551234567"}`,
			}}}
		out <- openaiclient.TokenEvent{Done: true}
		return nil
	}
	for _, c := range step {
		out <- openaiclient.TokenEvent{Text: string(c)}
	}
	out <- openaiclient.TokenEvent{Done: true}
	return nil
}

type stubTTS struct{}

func (stubTTS) Speak(ctx context.Context, text, voice string) (<-chan []byte, <-chan error) {
	f := make(chan []byte, 1)
	e := make(chan error, 1)
	f <- []byte(text)
	close(f)
	close(e)
	return f, e
}

func TestBookingHappyPath(t *testing.T) {
	cal := calendar.NewMock()
	reg := tools.New(cal)
	q := tts.NewQueue(16)
	llm := &stubLLM{scripted: []string{"BOOK", "Booked. See you Tuesday."}}
	bridge := twilio.NewBridge(twilio.Config{PublicHost: "https://test"})
	srv := httptest.NewServer(bridge.Handler())
	defer srv.Close()

	tm := turn.NewManager(turn.Config{BargeInConfirmMs: 150})
	go tm.Run()
	defer tm.Stop()

	o := convo.New(convo.Deps{
		LLM: llm, TTS: stubTTS{}, Tools: reg, Queue: q,
		SystemPrompt: "test prompt",
	})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	go o.Run(ctx)

	c := ConnectMedia(t, srv)
	defer c.Close()
	go ReplayWav(t, c, "../fixtures/audio/book_haircut.wav")

	go func() {
		for range bridge.InboundPCM() {
		}
	}()

	tm.OnVad(turn.VadEvent{Kind: turn.SpeechStart, Time: 0})
	tm.OnVad(turn.VadEvent{Kind: turn.SpeechEnd, Time: 4000})
	tm.OnStt(turn.SttEvent{
		Final: true,
		Text:  "I'd like a haircut with Maya next Tuesday at 3pm. Tarun. 5551234567.",
		Time:  4050,
	})

	go func() {
		for ev := range tm.Events() {
			o.OnTurnReady(ev)
		}
	}()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if !slotIsFree(cal, 2026, 5, 12, 15, 0) {
			drained := drain(q.Out(), 200*time.Millisecond)
			if !strings.Contains(strings.Join(drained, ""), "Booked") {
				t.Fatalf("missing confirmation, got: %v", drained)
			}
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("appointment not booked within deadline")
}

// slotIsFree returns true if Maya has the specified slot free for haircut.
func slotIsFree(c *calendar.Mock, y, mo, d, h, m int) bool {
	day := time.Date(y, time.Month(mo), d, 0, 0, 0, 0, time.UTC)
	slots, _ := c.CheckAvailability("haircut", "Maya", day)
	want := time.Date(y, time.Month(mo), d, h, m, 0, 0, time.UTC)
	for _, s := range slots {
		if s.Equal(want) {
			return true
		}
	}
	return false
}

func drain(ch <-chan []byte, d time.Duration) []string {
	var out []string
	deadline := time.After(d)
	for {
		select {
		case b, ok := <-ch:
			if !ok {
				return out
			}
			out = append(out, string(b))
		case <-deadline:
			return out
		}
	}
}
