package turn

import (
	"testing"
	"time"
)

func collect(ch <-chan Event, n int, timeout time.Duration) []Event {
	var got []Event
	deadline := time.After(timeout)
	for len(got) < n {
		select {
		case e := <-ch:
			got = append(got, e)
		case <-deadline:
			return got
		}
	}
	return got
}

func TestNormalTurn(t *testing.T) {
	m := NewManager(Config{BargeInConfirmMs: 150})
	go m.Run()
	defer m.Stop()

	m.OnVad(VadEvent{Kind: SpeechStart, Time: 0})
	m.OnVad(VadEvent{Kind: SpeechEnd, Time: 1000})
	m.OnStt(SttEvent{Final: true, Text: "hello there", Time: 1050})

	ev := collect(m.Events(), 1, 500*time.Millisecond)
	if len(ev) != 1 || ev[0].Kind != TurnReady || ev[0].Text != "hello there" {
		t.Fatalf("unexpected events: %+v", ev)
	}
}

func TestBargeInTriggersAfterConfirmWindow(t *testing.T) {
	m := NewManager(Config{BargeInConfirmMs: 100})
	go m.Run()
	defer m.Stop()

	m.OnVad(VadEvent{Kind: SpeechStart, Time: 0})
	m.OnVad(VadEvent{Kind: SpeechEnd, Time: 500})
	m.OnStt(SttEvent{Final: true, Text: "hi", Time: 550})
	_ = collect(m.Events(), 1, 500*time.Millisecond)
	m.AgentStartedSpeaking()

	m.OnVad(VadEvent{Kind: SpeechStart, Time: 1000})
	time.Sleep(150 * time.Millisecond)

	ev := collect(m.Events(), 1, 200*time.Millisecond)
	if len(ev) != 1 || ev[0].Kind != BargeIn {
		t.Fatalf("expected BargeIn, got %+v", ev)
	}
}

func TestBargeInRejectedIfShortBlip(t *testing.T) {
	m := NewManager(Config{BargeInConfirmMs: 200})
	go m.Run()
	defer m.Stop()

	m.OnVad(VadEvent{Kind: SpeechStart, Time: 0})
	m.OnVad(VadEvent{Kind: SpeechEnd, Time: 500})
	m.OnStt(SttEvent{Final: true, Text: "hi", Time: 550})
	_ = collect(m.Events(), 1, 500*time.Millisecond)
	m.AgentStartedSpeaking()

	m.OnVad(VadEvent{Kind: SpeechStart, Time: 1000})
	m.OnVad(VadEvent{Kind: SpeechEnd, Time: 1050})
	time.Sleep(250 * time.Millisecond)

	ev := collect(m.Events(), 1, 50*time.Millisecond)
	if len(ev) != 0 {
		t.Fatalf("expected no events, got %+v", ev)
	}
}
