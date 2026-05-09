// Package convo owns the conversation: drives the LLM, dispatches tools,
// pumps TTS audio into the outbound queue, and reacts to barge-in.
package convo

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"sync"

	"github.com/tarungopal/livetalk/internal/eventlog"
	"github.com/tarungopal/livetalk/internal/latency"
	"github.com/tarungopal/livetalk/internal/openaiclient"
	"github.com/tarungopal/livetalk/internal/tools"
	"github.com/tarungopal/livetalk/internal/tts"
	"github.com/tarungopal/livetalk/internal/turn"
)

type LLM interface {
	Stream(ctx context.Context, msgs []openaiclient.Message,
		defs []tools.Definition, out chan<- openaiclient.TokenEvent) error
}

type TTS interface {
	Speak(ctx context.Context, text, voice string) (<-chan []byte, <-chan error)
}

type Deps struct {
	LLM          LLM
	TTS          TTS
	Tools        *tools.Registry
	Queue        *tts.Queue
	SystemPrompt string
	Voice        string
}

type Orchestrator struct {
	d         Deps
	mu        sync.Mutex
	history   []openaiclient.Message
	turnIn    chan turn.Event
	cancelLLM context.CancelFunc
}

func New(d Deps) *Orchestrator {
	if d.Voice == "" {
		d.Voice = "af_bella"
	}
	o := &Orchestrator{d: d, turnIn: make(chan turn.Event, 8)}
	o.history = []openaiclient.Message{{Role: "system", Content: d.SystemPrompt}}
	return o
}

func (o *Orchestrator) OnTurnReady(e turn.Event) { o.turnIn <- e }

func (o *Orchestrator) Run(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case ev := <-o.turnIn:
			switch ev.Kind {
			case turn.TurnReady:
				o.handleTurn(ctx, ev.Text)
			case turn.BargeIn:
				o.bargeIn()
			}
		}
	}
}

func (o *Orchestrator) bargeIn() {
	eventlog.Log(latency.CurrentCall(), latency.CurrentTurn(), "barge_in", nil)
	o.mu.Lock()
	cancel := o.cancelLLM
	o.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	o.d.Queue.Flush()
	o.mu.Lock()
	if n := len(o.history); n > 0 && o.history[n-1].Role == "assistant" {
		o.history[n-1].Content += " [interrupted]"
	}
	o.mu.Unlock()
}

func (o *Orchestrator) handleTurn(parent context.Context, userText string) {
	userText = strings.TrimSpace(userText)
	if userText == "" {
		// VAD-confirmed silence with no transcript. Don't poison the history
		// with an empty user message (OpenAI rejects null content).
		eventlog.Log(latency.CurrentCall(), "", "turn_skipped_empty", nil)
		return
	}
	turnID := latency.StartTurn()
	eventlog.Log(latency.CurrentCall(), turnID, "turn_started",
		map[string]any{"user_text": userText})
	ctx, cancel := context.WithCancel(parent)
	o.mu.Lock()
	o.cancelLLM = cancel
	o.history = append(o.history, openaiclient.Message{Role: "user", Content: userText})
	o.mu.Unlock()
	defer func() {
		o.mu.Lock()
		o.cancelLLM = nil
		o.mu.Unlock()
	}()

	for {
		tokens := make(chan openaiclient.TokenEvent, 32)
		var err error
		done := make(chan struct{})
		go func() {
			err = o.d.LLM.Stream(ctx, o.snapshotHistory(), o.d.Tools.Definitions(), tokens)
			close(tokens)
			close(done)
		}()

		var sb stringBuilder
		var calls []openaiclient.ToolCall
		firstToken := true
		for tk := range tokens {
			if tk.Text != "" {
				if firstToken {
					latency.Span("openai_first_token")
					firstToken = false
				}
				sb.WriteString(tk.Text)
			}
			if tk.ToolCall != nil {
				calls = append(calls, *tk.ToolCall)
			}
		}
		<-done
		if err != nil {
			slog.Error("llm", "err", err)
			return
		}

		text := sb.String()
		eventlog.Log(latency.CurrentCall(), latency.CurrentTurn(),
			"llm_response", map[string]any{"text": text, "tool_calls": len(calls)})
		assistantMsg := openaiclient.Message{Role: "assistant", Content: text}
		assistantMsg.ToolCalls = calls
		o.mu.Lock()
		o.history = append(o.history, assistantMsg)
		o.mu.Unlock()

		if text != "" {
			o.speak(ctx, text)
		}

		if len(calls) == 0 {
			return
		}

		for _, c := range calls {
			eventlog.Log(latency.CurrentCall(), latency.CurrentTurn(),
				"tool_call", map[string]any{"name": c.Function.Name, "args": c.Function.Arguments})
			result, err := o.d.Tools.Dispatch(ctx, c.Function.Name, json.RawMessage(c.Function.Arguments))
			if err != nil {
				result = `{"error":"` + err.Error() + `"}`
			}
			eventlog.Log(latency.CurrentCall(), latency.CurrentTurn(),
				"tool_result", map[string]any{"name": c.Function.Name, "result": result})
			o.mu.Lock()
			o.history = append(o.history, openaiclient.Message{
				Role: "tool", Name: c.Function.Name,
				Content: result, ToolCallID: c.ID,
			})
			o.mu.Unlock()
		}
	}
}

func (o *Orchestrator) speak(ctx context.Context, text string) {
	frames, errs := o.d.TTS.Speak(ctx, text, o.d.Voice)
	first := true
	for f := range frames {
		select {
		case <-ctx.Done():
			return
		default:
		}
		if first {
			latency.Span("tts_first_frame")
			first = false
		}
		o.d.Queue.Enqueue(f)
	}
	if e := <-errs; e != nil {
		slog.Error("tts", "err", e)
	}
}

func (o *Orchestrator) snapshotHistory() []openaiclient.Message {
	o.mu.Lock()
	defer o.mu.Unlock()
	out := make([]openaiclient.Message, len(o.history))
	copy(out, o.history)
	return out
}

type stringBuilder struct{ buf []byte }

func (s *stringBuilder) WriteString(t string) { s.buf = append(s.buf, t...) }
func (s *stringBuilder) String() string       { return string(s.buf) }
