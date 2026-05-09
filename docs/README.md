# livetalk documentation

Realtime, low-latency conversational voice AI for an inbound phone agent (hair salon "Curl & Co"). Two processes — a Go orchestrator (`livetalkd`) and a Python ML sidecar (`mlserve`) — connected by gRPC, fronted by Twilio Media Streams (or a local mic for dev), driving OpenAI for the LLM brain.

## Read in this order

| Doc | What it covers |
|---|---|
| [architecture.md](architecture.md) | The system at a glance — process topology, audio path, why each piece exists. Read first. |
| [components.md](components.md) | Each Go package and Python module: purpose, interface, dependencies. |
| [data-flow.md](data-flow.md) | Sequence diagrams for the three flows that matter — normal turn, tool-using turn, barge-in. |
| [operations.md](operations.md) | How to run the stack — both Twilio (production) and local-mic (dev) paths, env vars, deps. |
| [debugging.md](debugging.md) | Querying the Postgres events table, common SQL recipes, what each event kind means. |
| [known-issues.md](known-issues.md) | Active bugs and limitations — the echo-loop RCA, the missing `AgentStartedSpeaking` wiring, etc. |

For the historical design and planning artifacts, see [`superpowers/`](superpowers/):
- [`superpowers/specs/2026-05-09-livetalk-design.md`](superpowers/specs/2026-05-09-livetalk-design.md) — original design spec
- [`superpowers/plans/2026-05-09-livetalk-v1.md`](superpowers/plans/2026-05-09-livetalk-v1.md) — task-by-task implementation plan

## What this thing is, in 60 seconds

A caller dials a phone number. They want to book a haircut. The agent answers in a natural voice, asks the right questions, calls real functions to check stylist availability and book the slot, then confirms. Total round-trip latency from the caller's last word to first audio out: target P50 of 500–800ms.

```mermaid
flowchart LR
    Caller[Caller phone] -->|μ-law 8kHz| Twilio
    Twilio -->|Media Streams ws| livetalkd
    livetalkd <-->|gRPC bidi| mlserve
    livetalkd <-->|HTTPS streaming| OpenAI
    livetalkd -->|inserts| Postgres[(Postgres events)]

    subgraph livetalkd["livetalkd (Go)"]
        bridge[twilio.Bridge]
        turn[turn.Manager]
        convo[convo.Orchestrator]
        tools[tools.Registry]
        cal[(calendar.Mock)]
    end

    subgraph mlserve["mlserve (Python)"]
        vad[Silero VAD]
        stt[faster-whisper]
        tts[Kokoro TTS]
    end
```

## Project layout

```
livetalk/
├── cmd/
│   ├── livetalkd/          # main orchestrator binary
│   └── latency-report/     # log-parsing CLI for P50/P95 timings
├── internal/
│   ├── audio/              # μ-law transcode, sample-rate conversion, fan-out router
│   ├── calendar/           # in-memory mock salon (3 stylists, 4 services)
│   ├── convo/              # conversation orchestrator (LLM + tools + TTS pump)
│   ├── eventlog/           # async Postgres event writer for debug visibility
│   ├── latency/            # span markers for turn-by-turn timing
│   ├── ml/                 # gRPC client for mlserve
│   ├── mlpb/               # generated gRPC stubs
│   ├── openaiclient/       # streaming chat-completions client
│   ├── tools/              # OpenAI function-calling tool registry
│   ├── tts/                # outbound audio frame queue (FIFO + flush)
│   ├── turn/               # turn-taking state machine (TurnReady, BargeIn)
│   └── twilio/             # Twilio Media Streams websocket bridge + TwiML
├── ml/
│   ├── mlserve.py          # Python gRPC server entry
│   ├── vad.py stt.py tts.py
│   ├── local_mic.py        # local dev: speaks Twilio protocol from your mic
│   └── tests/              # pytest fixtures + tests
├── tests/
│   ├── integration/        # WAV-replay end-to-end tests
│   └── fixtures/audio/     # test WAV files
├── proto/mlserve.proto     # gRPC service definition
├── migrations/001_events.sql  # Postgres schema
└── docs/                   # you are here
```

## Tech stack

| Layer | Choice | Why |
|---|---|---|
| Telephony | Twilio Media Streams | Only viable PSTN path with reasonable cost; widely used. |
| Local dev mic | Custom Python client speaking Twilio protocol | Skips Twilio for offline dev, lets you talk to the agent from your laptop. |
| Audio transport | μ-law 8kHz over websocket (Twilio's wire format) | What Twilio gives us; we resample server-side. |
| VAD | Silero v5 (ONNX) | Open source, fast, runs on CPU. |
| STT | faster-whisper (small, fp16) on GPU | Best open ASR/latency tradeoff at this size. |
| LLM | OpenAI GPT-4o (streaming) | Best time-to-first-token; mature tool calling. |
| TTS | Kokoro 82M (GPU) | Open source, fast, good quality. |
| Orchestrator language | Go | Best for streaming I/O concurrency. |
| ML inference language | Python | Where the ML ecosystem lives. |
| Inter-process | gRPC bidi streaming | Low-latency, well-supported in both Go and Python. |
| Event log | Postgres (jsonb) | Async writer; survives restarts; SQL is the right tool for debug. |

## Status

v1 implementation complete (commit history on `livetalk-v1` branch). All Go packages have tests passing; Python ML services have pytest fixtures; integration tests cover happy-path booking and barge-in.

Two known production issues — see [known-issues.md](known-issues.md):
1. Local mic without echo cancellation creates an audio feedback loop.
2. Turn manager never enters `AgentSpeaking` in production wiring, so barge-in detection is currently dead.
