# livetalk — design spec

**Date:** 2026-05-09
**Status:** approved (brainstorming)
**Goal:** A realtime, low-latency conversational voice AI for inbound phone calls to a hair salon. Books, reschedules, cancels, and answers FAQs. Supports barge-in. Targets 500–800ms turn latency.

## Constraints

- **Domain:** single-tenant hair salon agent. Persona, prompt, and tools hardcoded for this business.
- **Language:** Go for the orchestrator. Python for the ML sidecar (only the model server).
- **Hardware:** RTX 3060, 12GB VRAM. Models must fit comfortably alongside each other.
- **Costs:** OpenAI (LLM) and Twilio (PSTN) are paid and accepted. Everything else is open source / self-hosted.
- **Concurrency:** v1 handles one call at a time. Architecture must not preclude multi-call later, but no extra complexity to support it now.
- **Latency target:** 500–800ms from caller's last word to first audio out, P50.

## Architecture

Two processes on one machine.

```
┌───────────── Go orchestrator (livetalkd) ──────────────┐
│  twilio.Bridge ↔ Twilio Media Streams (μ-law 8kHz ws)  │
│        ↓               ↑                               │
│   audio.Router    tts.Queue                            │
│        ↓               ↑                               │
│   turn.Manager   convo.Orchestrator → openai.Client    │
│                       ↕                                │
│                  tools.Registry ↔ calendar.Mock        │
│  gRPC client ──────────────────────────────┐           │
└────────────────────────────────────────────┼───────────┘
                                             │
┌──────── Python ML sidecar (mlserve.py) ────┴───────────┐
│  gRPC bidi-streaming server                            │
│   ├─ VadService  (Silero VAD, ONNX, CPU)               │
│   ├─ SttService  (faster-whisper "small", fp16 GPU)    │
│   └─ TtsService  (Kokoro 82M, GPU)                     │
└────────────────────────────────────────────────────────┘
```

**Key topology decisions**

- All conversation state lives in the Go process, in-memory. No Redis, no DB.
- Single Python process, single CUDA context. faster-whisper small fp16 (~500MB) + Kokoro fp16 (~165MB) + Silero (~30MB) ≈ 700MB on a 12GB card. Lots of headroom.
- gRPC bidi streaming for STT and TTS — opened at call start, closed at hangup.
- Sample rate hops: caller PCM resampled 8kHz → 16kHz before Whisper; agent PCM resampled 24kHz → 8kHz μ-law before Twilio. Both done in Go.
- Single-call concurrency. Multi-call is a v2 change (per-session model state in the sidecar + a session router in Go).

## Components

### Go (`livetalkd`)

| Component | Purpose | In | Out | Dependencies |
|---|---|---|---|---|
| `twilio.Bridge` | Owns the Twilio Media Streams ws. Codec transcode. | μ-law frames in | PCM 16kHz frames out; μ-law frames to Twilio | twilio webhook server |
| `audio.Router` | Fan inbound audio to VAD + STT. | PCM frames | gRPC sends to VAD and STT streams | `twilio.Bridge` |
| `turn.Manager` | Turn-taking + barge-in state machine. | VAD events, STT partials/finals | `TurnReady(transcript)`, `BargeIn` | none |
| `convo.Orchestrator` | Owns the conversation; drives OpenAI; pumps TTS. | `TurnReady`, `BargeIn` | text → TTS, tool calls → registry | `openai.Client`, `tools.Registry`, `tts.Queue` |
| `openai.Client` | Streaming chat completions wrapper. | history + tools | token stream + tool-call stream | OpenAI Go SDK |
| `tools.Registry` | Five booking tools as JSON-schema functions. | tool name + args | tool result | `calendar.Mock` |
| `calendar.Mock` | In-memory salon: 3 stylists, 4 services, slot map. | tool calls | availability / booking results | none |
| `tts.Queue` | FIFO of outbound audio frames; flushable on barge-in. | PCM frames from Kokoro | μ-law frames to `twilio.Bridge` | none |

State machine for `turn.Manager`:
```
Listening
  ──VAD speech_start──▶ CallerSpeaking
                         ──VAD speech_end (300ms silence)──▶ CallerEnded
                                                              ──STT final──▶ emit TurnReady → AgentSpeaking
AgentSpeaking
  ──VAD speech_start sustained 150ms──▶ emit BargeIn → CallerSpeaking
  ──TTS queue drained──▶ Listening
```

### Python (`mlserve.py`)

| Service | Model | Hardware | Streaming behavior |
|---|---|---|---|
| `VadService` | Silero VAD (ONNX) | CPU | 30ms PCM chunks in; emits `speech_start` / `speech_end` events. Threshold and min-silence-duration configurable. |
| `SttService` | faster-whisper "small" int8 | GPU | PCM chunks in; partials every ~300ms; final on demand. |
| `TtsService` | Kokoro 82M | GPU | text in (sentence at a time); 24kHz PCM frames out streaming; cancellable. |

Sidecar holds zero conversation state — restartable mid-call without losing context (Go reconnects).

## Data flow

### Normal turn

```
Caller speaks → Twilio μ-law 20ms frames → twilio.Bridge → PCM 16kHz
  → audio.Router fans to VAD stream + STT stream
VAD speech_end (300ms trailing silence) → turn.Manager requests STT final
STT final transcript → convo.Orchestrator
  → openai.Client streams (system prompt + history + tools)
  → first token ~200ms after request
Tokens accumulate into sentences → TtsService streams 24kHz PCM frames
  → resample to 8kHz μ-law → twilio.Bridge → caller hears reply
```

P50 turn-latency budget: VAD silence detection 300ms · STT finalize 50ms · OpenAI TTFT 200ms · Kokoro TTFB 100ms · transcode + transit 50ms · ≈ 700ms.

### Tool-using turn

OpenAI emits `tool_call` instead of speech. `tools.Registry` dispatches synchronously to `calendar.Mock`, returns result to `openai.Client`, which calls OpenAI a second time. The caller experiences ~300ms extra silence during the tool round-trip. Post-v1 optimization: emit a "let me check..." filler to TTS while the tool executes.

### Barge-in

```
State: AgentSpeaking, TTS frames flowing to caller
Caller starts talking → VAD speech_start
turn.Manager waits 150ms confirmation window (reject coughs/backchannels)
  → still speaking → emit BargeIn

convo.Orchestrator on BargeIn:
  1. ctx.Cancel() in-flight OpenAI stream
  2. tts.Queue.Flush()  — caller stops hearing agent within ~40ms
  3. cancel TTS request to mlserve
  4. truncate agent's partial reply in history with "[interrupted]" marker
  5. state → CallerSpeaking
```

The 150ms confirmation window is the single biggest tuning knob.

### Continuously-on services

- **STT runs continuously** during the entire call — even while the agent is speaking. Avoids start-up latency on barge-in.
- **VAD runs continuously** — only sees caller audio. We configure Twilio `<Stream track="inbound_track">` so the server only receives the caller's audio, never the agent's TTS played back. No echo cancellation needed.
- **OpenAI streaming is sentence-buffered** before going to TTS. Split on `.!?`, plus on `,` if a clause exceeds 8 words. Better Kokoro prosody.

## Error handling

### Recover silently

- Single STT partial drop — ignore, next supersedes.
- VAD jitter (rapid start/stop within 50ms) — debounced in `turn.Manager`.
- Single dropped Twilio frame — carry on.
- gRPC reconnect under 200ms — resume.

### Recover with filler phrase

Pre-recorded `assets/fillers/*.ulaw` files (already in Twilio wire format, zero transcode):
- `one_moment.ulaw` — used on ML sidecar disconnect / restart.
- `let_me_check.ulaw` — reserved for tool round-trip mask (post-v1).
- `apology_tech_issue.ulaw` — used before graceful hang-up.

Triggers:
- ML sidecar disconnect → play `one_moment`, reconnect in background. >3s no recovery → `apology` + hang up.
- OpenAI stream stalls >5s with no token → cancel, retry once. Second stall → filler + end turn.
- Tool error (e.g., booking collision) — feed error string back as tool result, let LLM recover conversationally.

### Fail the call gracefully

- OpenAI hard error after retry → `apology` + hang up.
- Twilio ws death → clean up, nothing to say to.
- Go panic → `recover()` at top of call goroutine, log, hang up.

### False-positive barge-in

Highest-frequency UX failure mode. Mitigation: 150ms voiced-confirmation window before triggering `BargeIn`. If still problematic in testing, raise to 200ms; backchannel classifier is a post-v1 addition.

## Testing

### Unit (Go)

- `turn.Manager` state machine — scripted VAD/STT event sequences, assert transitions and emitted events. Highest-leverage test surface.
- μ-law ↔ PCM transcode — round-trip known waveform, sample-accurate.
- `tools.Registry` + `calendar.Mock` — book / reschedule / cancel including double-book, unknown stylist, past datetime, malformed input.
- Sentence buffering — token-stream input, assert split points.

### Unit (Python)

- VAD on 30 curated short clips with labeled speech/silence boundaries.
- STT WER sanity check on 10-clip benchmark — regression detection only.

### Integration (no phone)

- WAV-replay harness feeds recorded audio through the bridge as if from Twilio. Three scenarios:
  1. Simple booking — assert mock calendar contains the booked appointment at end-of-call.
  2. Barge-in — overlap caller and agent audio at known timestamps, assert TTS queue flushed within 200ms.
  3. Tool failure — slot pre-booked; assert agent offers alternative.

### Manual (phone-in-the-loop)

Twilio dev number → ngrok → local `livetalkd`. Six-call script: simple book, vague request, reschedule, cancel, FAQ, intentional barge-in.

### Latency measurement

`livetalkd` logs per-turn spans with names: `vad_speech_end`, `stt_final`, `openai_first_token`, `tts_first_frame`, `twilio_first_frame_out`. `latency-report` CLI parses logs into P50/P95 table. Run after every audio-path change.

## Out of scope (v1)

- Multi-call concurrency.
- Real calendar backend (Google Calendar / Square Appointments).
- Outbound calling.
- Multi-tenant configuration.
- Persistent storage of conversations or transcripts.
- Echo cancellation (not needed — Twilio gives inbound-only audio).
- Voice cloning or custom TTS voices (use Kokoro defaults).
- Tool-call latency masking with filler audio (deferred).
- PII redaction in logs.
- HIPAA / PCI compliance.

## Open questions for plan-writing

- Which Kokoro voice variant? (default: `af_bella` — pick based on a quick listening test.)
- gRPC service definition shape — single `Run` bidi stream or three separate streams (VAD, STT, TTS)? Lean toward three separate streams for clarity, but a single multiplexed stream may be lower overhead.
- System prompt structure — single-block prompt vs. modular sections (persona, business facts, rules). Defer to plan stage with a short experiment.
- ngrok vs. cloudflared for local Twilio webhook tunnel during dev. (Probably ngrok — Twilio docs assume it.)
