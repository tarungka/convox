// Command livetalkd is the orchestrator process: it accepts Twilio Media Streams,
// drives the conversation with OpenAI, dispatches tool calls into the mock
// calendar, and streams TTS audio back to the caller.
package main

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/tarungopal/livetalk/internal/audio"
	"github.com/tarungopal/livetalk/internal/calendar"
	"github.com/tarungopal/livetalk/internal/convo"
	"github.com/tarungopal/livetalk/internal/eventlog"
	"github.com/tarungopal/livetalk/internal/latency"
	"github.com/tarungopal/livetalk/internal/ml"
	pb "github.com/tarungopal/livetalk/internal/mlpb"
	"github.com/tarungopal/livetalk/internal/openaiclient"
	"github.com/tarungopal/livetalk/internal/tools"
	"github.com/tarungopal/livetalk/internal/tts"
	"github.com/tarungopal/livetalk/internal/turn"
	"github.com/tarungopal/livetalk/internal/twilio"
)

const SystemPrompt = `You are the receptionist for Curl & Co, a hair salon with three stylists: Maya (haircut, color, blowout), Jordan (haircut, color, blowout), and Sam (haircut, beard).

Services and durations: haircut (30 min), color (90 min), blowout (30 min), beard trim (15 min). Hours are 9am to 5pm, every day.

When booking, gather: service, stylist preference, day and time, customer name, and phone number. Confirm details back before calling book_appointment.

Speak naturally and conversationally. Keep responses short — one or two sentences usually. If a tool returns an error, recover gracefully and offer alternatives.`

func main() {
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	slog.SetDefault(logger)

	mlAddr := envOr("MLSERVE_ADDR", "localhost:50051")
	addr := envOr("LIVETALKD_ADDR", ":8080")
	// PUBLIC_HOST is only needed when Twilio fetches /twiml. For local-mic dev
	// (cmd/../ml/local_mic.py) it can be omitted.
	publicHost := envOr("PUBLIC_HOST", "")
	openAIKey := mustEnv("OPENAI_API_KEY")
	dbURL := os.Getenv("DATABASE_URL") // optional; if empty, eventlog is no-op

	if err := eventlog.Init(context.Background(), dbURL); err != nil {
		slog.Error("eventlog init", "err", err)
		os.Exit(1)
	}
	defer eventlog.Close()
	latency.SetEmitter(func(name string) {
		eventlog.Log(latency.CurrentCall(), latency.CurrentTurn(),
			"latency_"+name, nil)
	})

	mlc, err := ml.Dial(mlAddr)
	if err != nil {
		slog.Error("dial mlserve", "err", err)
		os.Exit(1)
	}
	defer mlc.Close()

	cal := calendar.NewMock()
	reg := tools.New(cal)
	queue := tts.NewQueue(64)
	llm := openaiclient.New(openaiclient.Config{APIKey: openAIKey, Model: "gpt-4o"})
	bridge := twilio.NewBridge(twilio.Config{PublicHost: publicHost})
	router := audio.NewRouter()

	tm := turn.NewManager(turn.Config{BargeInConfirmMs: 150})
	go tm.Run()

	mlAdapter := newMLAdapter(mlc)
	o := convo.New(convo.Deps{
		LLM: llm, TTS: mlAdapter, Tools: reg, Queue: queue,
		SystemPrompt: SystemPrompt, Voice: "af_bella",
	})

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	go o.Run(ctx)
	go pumpInbound(ctx, bridge, router, mlc, tm)
	go pumpOutbound(ctx, queue, bridge)
	go pumpTurnEvents(ctx, tm, o)

	srv := &http.Server{Addr: addr, Handler: bridge.Handler(), ReadHeaderTimeout: 5 * time.Second}
	slog.Info("livetalkd listening", "addr", addr)
	go func() { _ = srv.ListenAndServe() }()
	<-ctx.Done()
	shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutCtx)
}

func envOr(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}

func mustEnv(k string) string {
	v := os.Getenv(k)
	if v == "" {
		slog.Error("missing env", "var", k)
		os.Exit(1)
	}
	return v
}

func pumpInbound(ctx context.Context, br *twilio.Bridge, r *audio.Router, mlc *ml.Client, tm *turn.Manager) {
	sendVad, vadCh, _, err := mlc.VadStream(ctx)
	if err != nil {
		slog.Error("vad stream", "err", err)
		return
	}
	sendStt, requestFinal, sttCh, _, err := mlc.SttStream(ctx)
	if err != nil {
		slog.Error("stt stream", "err", err)
		return
	}

	go func() {
		for ev := range vadCh {
			kind := turn.SpeechStart
			kindStr := "vad_speech_start"
			if ev.Kind == pb.VadEvent_SPEECH_END {
				kind = turn.SpeechEnd
				kindStr = "vad_speech_end"
				latency.Span("vad_speech_end")
			}
			eventlog.Log(latency.CurrentCall(), latency.CurrentTurn(),
				kindStr, map[string]any{"ts_ms": ev.TimestampMs})
			tm.OnVad(turn.VadEvent{Kind: kind, Time: ev.TimestampMs})
			if ev.Kind == pb.VadEvent_SPEECH_END {
				_ = requestFinal()
			}
		}
	}()
	go func() {
		for r := range sttCh {
			kindStr := "stt_partial"
			if r.IsFinal {
				kindStr = "stt_final"
				latency.Span("stt_final")
			}
			eventlog.Log(latency.CurrentCall(), latency.CurrentTurn(),
				kindStr, map[string]any{"text": r.Text, "ts_ms": r.TimestampMs})
			tm.OnStt(turn.SttEvent{Final: r.IsFinal, Text: r.Text, Time: r.TimestampMs})
		}
	}()

	for {
		select {
		case <-ctx.Done():
			return
		case f := <-br.InboundPCM():
			b := pcm16ToBytes(f.PCM16k)
			_ = sendVad(b, f.Timestamp)
			_ = sendStt(b, f.Timestamp)
			r.Publish(f.PCM16k)
		}
	}
}

func pumpOutbound(ctx context.Context, q *tts.Queue, br *twilio.Bridge) {
	firstOfTurn := true
	for f := range q.Out() {
		select {
		case <-ctx.Done():
			return
		default:
		}
		pcm := bytesToPcm16(f)
		pcm8 := audio.Resample(pcm, 24000, 8000)
		ulaw := audio.PcmToUlaw(pcm8)
		const frameSize = 160
		for i := 0; i < len(ulaw); i += frameSize {
			end := i + frameSize
			if end > len(ulaw) {
				end = len(ulaw)
			}
			if firstOfTurn {
				latency.Span("twilio_first_frame_out")
				firstOfTurn = false
			}
			_ = br.SendUlaw(ulaw[i:end])
			time.Sleep(20 * time.Millisecond)
		}
		// Reset between TTS frames; new turns produce gaps that the queue
		// drain naturally bracket. This is approximate — first-frame-out
		// will mark the first chunk after each gap.
	}
}

func pumpTurnEvents(ctx context.Context, tm *turn.Manager, o *convo.Orchestrator) {
	for {
		select {
		case <-ctx.Done():
			return
		case ev := <-tm.Events():
			o.OnTurnReady(ev)
		}
	}
}

func pcm16ToBytes(s []int16) []byte {
	b := make([]byte, len(s)*2)
	for i, v := range s {
		b[2*i] = byte(v)
		b[2*i+1] = byte(v >> 8)
	}
	return b
}

func bytesToPcm16(b []byte) []int16 {
	n := len(b) / 2
	out := make([]int16, n)
	for i := 0; i < n; i++ {
		out[i] = int16(b[2*i]) | int16(b[2*i+1])<<8
	}
	return out
}

type mlAdapter struct{ c *ml.Client }

func newMLAdapter(c *ml.Client) *mlAdapter { return &mlAdapter{c: c} }

func (a *mlAdapter) Speak(ctx context.Context, text, voice string) (<-chan []byte, <-chan error) {
	return a.c.Tts(ctx, text, voice)
}
