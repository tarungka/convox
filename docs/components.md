# Components

Reference for every package, file, and Python module. Each entry covers: what it does, the public interface, dependencies, and any subtle behavior worth knowing.

## Go packages

```mermaid
flowchart TD
    main[cmd/livetalkd] --> twilio
    main --> audio
    main --> calendar
    main --> tools
    main --> tts
    main --> turn
    main --> convo
    main --> ml
    main --> openaiclient
    main --> latency
    main --> eventlog

    twilio --> audio
    twilio --> eventlog
    twilio --> latency

    convo --> openaiclient
    convo --> tools
    convo --> tts
    convo --> turn
    convo --> latency
    convo --> eventlog

    tools --> calendar
    ml --> mlpb
    openaiclient --> tools

    latency -.callback.-> eventlog
```

### `cmd/livetalkd` — the orchestrator binary

**File:** `cmd/livetalkd/main.go`

Wires every component together and runs the HTTP server. Reads env vars, dials mlserve, sets up the eventlog, starts the goroutines for `pumpInbound`, `pumpOutbound`, `pumpTurnEvents`, and the conversation orchestrator's `Run()`. Handles `SIGINT`/`SIGTERM` for graceful shutdown.

The functions `pumpInbound`, `pumpOutbound`, and `pumpTurnEvents` live here because they're the wiring glue, not reusable logic.

### `cmd/latency-report` — log-parsing CLI

Reads `latency_span` log lines from stdin and prints P50/P95 deltas between named spans. Used as a quick offline alternative to the SQL query. See [debugging.md](debugging.md).

### `internal/audio` — codec + fan-out

**Files:** `codec.go`, `router.go`

`PcmToUlaw(pcm []int16) []byte` — ITU-T G.711 μ-law encode.
`UlawToPcm(u []byte) []int16` — μ-law decode.
`Resample(in []int16, fromHz, toHz uint32) []int16` — linear interpolation. Adequate for voice (8/16/24 kHz hops); not audiophile.

`Router` — fan-out for inbound PCM frames. `NewRouter()`, `Subscribe(buf int) chan []int16`, `Publish(frame []int16)`. Drops on full subscribers (audio path latency > frame fidelity).

No external dependencies.

### `internal/calendar` — in-memory salon

**File:** `mock.go`

The mock backend. Three stylists (Maya, Jordan, Sam), four services (haircut, color, blowout, beard). 9–5 working hours, 30-minute slot grid, half-hour-aligned booking.

Methods: `ListServices`, `ListStylists`, `CheckAvailability(service, stylist, day) ([]time.Time, error)`, `Book(service, stylist, start, name, phone) (string, error)`, `Reschedule(id, newStart) error`, `Cancel(id) error`, `Get(id) (*Appointment, bool)`.

Single mutex over all state. `Reschedule` correctly excludes self when checking conflicts. `Cancel` is idempotent-ish (errors on second cancel).

To swap in a real backend later: replace this struct with one that satisfies the same method signatures, update `tools.Registry` to take an interface, done.

### `internal/convo` — conversation orchestrator

**File:** `orchestrator.go`

Owns the conversation. Subscribes to `turn.Manager` events. On `TurnReady`, runs the LLM/tool loop. On `BargeIn`, cancels the in-flight LLM, flushes TTS, marks history with `[interrupted]`.

```go
type Deps struct {
    LLM          LLM             // openaiclient or stub
    TTS          TTS             // ml.Client.Tts adapter or stub
    Tools        *tools.Registry
    Queue        *tts.Queue
    SystemPrompt string
    Voice        string
}
```

The TTS interface is intentionally simple (`Speak(ctx, text, voice) (<-chan []byte, <-chan error)`) so tests can substitute deterministic stubs.

**Empty-turn guard:** `handleTurn` early-returns if `userText` is empty after trimming. Prevents poisoning the history with `{"role": "user", "content": ""}` which OpenAI rejects with a 400.

**Tool loop:** The for-loop continues calling the LLM as long as the previous response contained tool calls. Each tool result is appended to history before the next LLM call.

**State sync with turn.Manager:** Currently absent — the orchestrator never calls `tm.AgentStartedSpeaking()`/`AgentFinishedSpeaking()`. This is a known bug. See [known-issues.md](known-issues.md).

### `internal/eventlog` — async Postgres writer

**File:** `eventlog.go`

Async writer with a 1024-deep buffered channel. Background goroutine batches inserts every 200 ms or 64 events. Drops on full channel; logs warning every 100 dropped events.

Public interface:
```go
eventlog.Init(ctx, dsn) error    // call once in main
eventlog.Log(callID, turnID, kind, data)   // hot-path, non-blocking
eventlog.Close() error           // graceful drain
```

`dsn = ""` → no-op (slog only). Useful for tests that don't want a DB.

The package also exports `Default *Logger` for callers that want a per-call logger; package-level `Log` uses `Default`.

### `internal/latency` — span markers

**File:** `latency.go`

Lightweight package emitting timing markers. Two atomic pointers hold the current call ID and turn ID; `Span(name)` writes a single slog line with both, plus optionally fires an emitter callback that `cmd/livetalkd` wires to `eventlog.Log`.

```go
latency.SetCall(callID)
latency.StartTurn() string         // returns new turn ID; sets current
latency.Span("openai_first_token") // emits log + event
```

The emitter callback exists to avoid an import cycle (`latency → eventlog`). Main wires it once.

### `internal/ml` — gRPC client

**File:** `client.go`

Client for `mlserve.proto`. Three methods, each returning channels for the streaming directions:
- `VadStream(ctx) (send func, recv chan, errc chan, err)`
- `SttStream(ctx) (sendAudio, requestFinal func, recv chan, errc chan, err)`
- `Tts(ctx, text, voice) (<-chan []byte, <-chan error)` — per-utterance, server streams.

Cancel by canceling `ctx`. Connection is `insecure.NewCredentials()` — fine because both processes run on localhost.

### `internal/mlpb` — generated gRPC stubs

`mlserve.pb.go` and `mlserve_grpc.pb.go` generated from `proto/mlserve.proto`. Committed to the repo so callers don't need protoc.

### `internal/openaiclient` — streaming chat-completions

**File:** `client.go`

Hand-rolled SSE client (no OpenAI SDK dep). `Stream(ctx, msgs, toolDefs, out chan TokenEvent) error` parses `data:` SSE lines, aggregates streaming tool-call fragments by index, and emits `TokenEvent{Text}`, `TokenEvent{ToolCall}`, `TokenEvent{Done}` to the channel.

Why hand-rolled? Three reasons: (1) we want minimal deps, (2) streaming SSE is 50 lines and easier to debug than an SDK abstraction, (3) we have full control over how partial tool-call fragments accumulate.

### `internal/tools` — function-calling registry

**File:** `registry.go`

Five tools, each as an OpenAI-compatible JSON-schema definition. `Definitions()` returns the array; `Dispatch(ctx, name, jsonArgs)` parses args and routes to the right `calendar.Mock` method.

Tool errors (e.g., `slot unavailable`) are returned as `{"error": "..."}` JSON to the LLM, with a nil Go error — so the LLM can recover conversationally. Genuine bugs (malformed JSON, bad date) bubble as Go errors.

The argument structs use explicit `json:"customer_name"` tags. Without them, snake-case JSON keys don't bind to camelCase Go fields and you silently book empty customer info.

### `internal/tts` — outbound frame queue

**File:** `queue.go`

FIFO of `[]byte` frames. `Enqueue` blocks the producer when full (backpressure). `Out()` returns the receive-only channel for `pumpOutbound`. `Flush()` drops everything currently buffered while keeping the channel open.

The mutex around `Enqueue`/`Flush` is intentional — `Flush` runs to completion before any concurrent `Enqueue` can append a new frame. This is what makes barge-in atomic from the caller's perspective.

### `internal/turn` — state machine

**File:** `manager.go`

Single goroutine (`Run()`) that owns the `state State` field. Receives events on `m.in chan any` (VAD events, STT events, `agentSpeaking{}`, `agentDone{}`). Emits `Event{Kind: TurnReady, Text}` and `Event{Kind: BargeIn}` on `m.out`.

Callers send events via:
```go
tm.OnVad(turn.VadEvent{Kind, Time})
tm.OnStt(turn.SttEvent{Final, Text, Time})
tm.AgentStartedSpeaking()
tm.AgentFinishedSpeaking()
```

The state diagram is in [architecture.md](architecture.md). The `BargeInConfirmMs` config knob (default 150 ms) is the most-tunable thing in the system.

### `internal/twilio` — Media Streams bridge

**File:** `bridge.go`

`Bridge` owns the websocket connection per call and exposes:
- `Handler() http.Handler` — multiplexed `/twiml` and `/media` endpoints.
- `InboundPCM() <-chan Frame` — inbound 16 kHz PCM frames decoded from μ-law.
- `SendUlaw(ulaw []byte) error` — write outbound media event.

TwiML response uses `track="inbound_track"` so Twilio sends *only* the caller's audio (not a mix with what we're sending back). This matters: it's why we don't need echo cancellation in the production wire path.

`serveMedia` is the long-lived goroutine per call. It reads JSON events, dispatches by `event` field. On `start` it captures the `streamSid` (used to address outbound media). On `stop` it returns and the deferred close fires.

## Python modules (in `ml/`)

### `mlserve.py` — gRPC server

Loads STT and TTS models once at startup; VAD is per-call. `MLServicer` implements all three RPC methods:

- `Vad(stream)` — instantiates a `SileroVad` per call (cheap, no model load), processes inbound chunks, writes `VadEvent`s to the response stream.
- `Stt(stream)` — per-call instance with a fresh buffer; reuses the warm `WhisperModel`. Audio chunks accumulate; `REQUEST_FINAL` triggers transcription and resets the buffer.
- `Tts(request, stream)` — single text in, multiple PCM chunks out. Cancellable via `context.cancelled()`.

### `vad.py` — Silero VAD

Stateful wrapper. 32 ms / 512-sample frames at 16 kHz. Hangover thresholds in frames (ms ÷ 32). Emits `speech_start` after `min_speech_ms` of voiced frames, `speech_end` after `min_silence_ms` of unvoiced.

The 512-sample frame size is non-negotiable for Silero v5; if you change it the model errors. (The original spec said 480; we corrected during implementation.)

### `stt.py` — faster-whisper wrapper

`WhisperStt(model_size, device, compute_type, language)`. `feed(pcm16)` appends to buffer; `partial()` runs a fast `beam_size=1` transcription on the current buffer; `finalize()` runs `beam_size=5` and resets the buffer.

Whisper is fundamentally chunk-based — there's no true incremental decoder. Partials work by re-running on the buffer; for short phone-style utterances this is fine.

The CUDA loader workaround: at module import time, `ctypes.CDLL` preloads `libcublas.so.12` and `libcudnn_ops.so.9` from `nvidia/cu*` Python packages. Without this, ctranslate2 fails to find them because PyTorch's CUDA-13 lib path doesn't help.

### `tts.py` — Kokoro wrapper

Thin wrapper over `kokoro.KPipeline`. `stream(text, voice, speed)` yields per-segment int16 numpy arrays at 24 kHz. Each segment is normalized to peak 28 000 (avoid 32 767 clipping).

### `local_mic.py` — local dev mic client

Speaks Twilio's Media Streams JSON protocol from a local mic via `sounddevice`. Two PortAudio callback streams (mic in, speaker out), one asyncio loop, one websocket. Mic frames go up; speaker frames come down through an `asyncio.Lock`-guarded byte buffer.

`audioop.lin2ulaw` / `ulaw2lin` from stdlib for transcoding. (Python 3.13 will deprecate `audioop`; replace with a 256-entry lookup table when that lands.)

## Test layout

| Test file | Validates |
|---|---|
| `internal/audio/codec_test.go` | μ-law round-trip accuracy, resampler length math. |
| `internal/audio/router_test.go` | Fan-out, drop-on-slow-consumer. |
| `internal/calendar/mock_test.go` | Book / reschedule / cancel, conflicts, unknown stylist. |
| `internal/convo/orchestrator_test.go` | Single-turn happy path with stub LLM and TTS. |
| `internal/eventlog/eventlog_test.go` | No-op behavior when DSN empty; non-blocking on full queue. |
| `internal/ml/client_test.go` | gRPC TTS round-trip via in-process bufconn. |
| `internal/openaiclient/client_test.go` | SSE parsing on canned chunks served by `httptest`. |
| `internal/tools/registry_test.go` | Tool definitions present, dispatch routes correctly. |
| `internal/tts/queue_test.go` | Enqueue/dequeue, flush drops, post-flush enqueue works. |
| `internal/turn/manager_test.go` | Normal turn, barge-in confirm window, blip rejection. |
| `internal/twilio/bridge_test.go` | TwiML XML, full media-stream round trip via real ws. |
| `tests/integration/booking_test.go` | End-to-end booking with stubs, asserts on calendar state. |
| `tests/integration/bargein_test.go` | Barge-in flushes the TTS queue. |
| `ml/tests/test_vad.py` | Speech vs silence detection on Kokoro-generated fixtures. |
| `ml/tests/test_stt.py` | "haircut" recognized in a hello-world clip. |
| `ml/tests/test_tts.py` | Streaming output is int16, length within bounds. |

The integration tests deliberately don't drive the full mlserve↔bridge↔router path — they inject `tm.OnVad` and `tm.OnStt` events directly. This is how the loop bug shipped (see [known-issues.md](known-issues.md)).
