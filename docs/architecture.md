# Architecture

## Goals and constraints

- **Goal:** real-time, full-duplex voice conversation. Caller talks, agent responds in natural voice, the round trip from caller's last word to first audio out lands in 500–800ms (P50).
- **Constraints:**
  - Single-call concurrency in v1. The architecture must not preclude multi-call later.
  - Open source for STT, VAD, TTS (cost zero); paid for telephony (Twilio) and LLM (OpenAI) where self-hosting is materially worse.
  - One developer machine: 12-thread CPU, RTX 3060 with 12 GB VRAM. Models must fit alongside each other.
  - Conversation state and calendar data live in process memory. No Redis, no DB for state in v1.
  - Postgres is used only for **debug events** (eventlog), not for state.

## The two-process topology

We split the system across two processes to put each language where it's strongest:

```mermaid
flowchart LR
    PSTN((PSTN)) -.μ-law 8kHz.-> Twilio
    LocalMic[/local_mic.py/] -.μ-law 8kHz.-> WS

    subgraph LIVETALKD ["livetalkd (Go) — single binary"]
        Twilio -.Media Streams ws.-> WS[twilio.Bridge]
        WS --> Audio[audio.Router]
        Audio --> Turn[turn.Manager]
        Turn --> Convo[convo.Orchestrator]
        Convo <--> Tools[tools.Registry]
        Tools <--> Cal[(calendar.Mock)]
        Convo --> Q[tts.Queue]
        Q --> Out[pumpOutbound]
        Out --> WS
        Convo -.HTTPS SSE.-> OAI((OpenAI))
        WS & Audio & Turn & Convo -.async events.-> EvLog[eventlog]
    end

    subgraph MLSERVE ["mlserve (Python) — gRPC server"]
        VAD[Silero VAD]
        STT[faster-whisper]
        TTS[Kokoro]
    end

    Audio <-.gRPC.-> VAD
    Audio <-.gRPC.-> STT
    Convo <-.gRPC.-> TTS

    EvLog -.async writer.-> PG[(Postgres events)]
```

**Why two processes?**

- The ML stack (Whisper, Kokoro, Silero, PyTorch, CUDA) only ships well in Python. Wrapping it in Go means rebuilding tokenizers and CUDA loaders. Not worth it.
- Go is the right language for the orchestrator: streaming websocket I/O, channel-based concurrency, cheap goroutines per audio path. Python with asyncio could do it, but Go is more honest about realtime.
- gRPC bidi streaming between them gives low-latency message passing with proper backpressure and clean cancellation. Process boundary lets us restart either side without affecting the other.

## End-to-end audio path

This is the most important diagram in the system. Everything that follows depends on getting these sample-rate hops right.

```mermaid
flowchart LR
    subgraph IN ["Inbound (caller → agent)"]
        A1[μ-law 8kHz] --> A2[PCM 8kHz int16]
        A2 --> A3[PCM 16kHz int16]
        A3 --> A4[VAD] & A5[STT]
        A4 -.events.-> A6[turn.Manager]
        A5 -.partials/finals.-> A6
        A6 -->|TurnReady| A7[convo.Orchestrator]
    end

    A7 --> B7

    subgraph OUT ["Outbound (agent → caller)"]
        B7[OpenAI streaming] --> B6[sentence buffer]
        B6 --> B5[Kokoro TTS]
        B5 --> B4[PCM 24kHz int16]
        B4 --> B3[PCM 8kHz int16]
        B3 --> B2[μ-law 8kHz]
        B2 --> B1[Twilio media frame]
    end
```

**Sample rates and where they live:**
- Twilio gives us **μ-law at 8 kHz**, mono. We must speak this on the wire.
- Whisper expects **PCM 16 kHz** float32 (we feed int16 and convert internally).
- Silero VAD expects **PCM 16 kHz** int16 in 512-sample frames (32 ms each).
- Kokoro produces **PCM 24 kHz** int16.
- All resampling happens in Go (`internal/audio/codec.go`) so the Python sidecar has uniform input/output rates.

**Why μ-law on the wire?** Twilio's choice. It's a 2:1 compression of int16 PCM tuned for voice; perceptually fine. We pay 8-bit-precision tax but save bandwidth.

## Concurrency model

Go's design lets us run every audio path as a goroutine. There is **one goroutine per logical task**:

```mermaid
flowchart TD
    Main["main()"] --> SrvGoroutine[HTTP server goroutine]
    Main --> TurnRun["turn.Manager.Run"]
    Main --> ConvoRun["convo.Orchestrator.Run"]
    Main --> PumpIn[pumpInbound]
    Main --> PumpOut[pumpOutbound]
    Main --> PumpTurn[pumpTurnEvents]

    SrvGoroutine --> WSHandler[serveMedia per call]
    PumpIn --> VadGor[vad recv goroutine]
    PumpIn --> SttGor[stt recv goroutine]
```

**Channels do all the cross-goroutine plumbing:**
- `bridge.inbound chan Frame` (cap 64): Twilio → pumpInbound.
- `tts.Queue.out chan []byte` (cap 64): convo → pumpOutbound.
- `turn.Manager.in chan any`, `out chan Event`: VAD/STT events in, TurnReady/BargeIn out.
- gRPC streams have their own internal flow control.

**Backpressure rules:**
- `audio.Router.Publish` *drops* frames if a subscriber is full — we'd rather lose 20 ms of audio than stall the realtime path.
- `tts.Queue.Enqueue` *blocks* the producer (TTS) when full. TTS is downstream of the LLM which streams at human-readable speed; a slow Twilio is a real problem and we want to slow TTS in lockstep, not buffer megabytes.
- `eventlog.Log` *drops* on full — never blocks the realtime path. Dropped count is logged.
- `bridge.inbound` *blocks* the websocket reader if full. We have 1.3 s of buffer at 50 frames/s; if pumpInbound is slower than that, we have bigger problems.

## Why a state machine for turn-taking

Voice agents fail most visibly on turn-taking. The naive "wait for silence, transcribe, respond" is wrong. We need to handle:

1. The caller pausing mid-sentence (don't respond yet — but how long do you wait?).
2. The caller talking *over* the agent (barge-in: stop the agent immediately).
3. Backchannel grunts ("mhm", "uh-huh") that aren't real interruptions.
4. STT giving partial transcripts before the final.

The state machine in `internal/turn/manager.go` exists to make these decisions explicit:

```mermaid
stateDiagram-v2
    [*] --> Listening
    Listening --> CallerSpeaking: VAD speech_start
    CallerSpeaking --> CallerEnded: VAD speech_end
    CallerEnded --> Listening: STT final → emit TurnReady
    Listening --> AgentSpeaking: orchestrator.AgentStartedSpeaking()
    AgentSpeaking --> Listening: orchestrator.AgentFinishedSpeaking()
    AgentSpeaking --> CallerSpeaking: VAD speech_start sustained ≥150ms → emit BargeIn
```

The 150 ms confirmation window for barge-in is the key tuning knob. Too short → caller's "mhm" stops the agent; too long → caller feels the agent is deaf to interruption.

> ⚠️ **Known bug:** the AgentSpeaking transitions are wired in tests but not in production (`cmd/livetalkd/main.go`). Barge-in detection is currently dead in real calls. See [known-issues.md](known-issues.md).

## Why a separate `audio.Router`

The Bridge produces inbound PCM frames; multiple consumers want them:

1. The VAD stream (every frame, real-time).
2. The STT stream (every frame, real-time).
3. (Future) An echo-cancel module that needs both inbound and the recently-sent outbound.
4. (Future) A debug recorder that dumps audio to disk.

Putting this fan-out in `audio.Router` means new consumers don't touch the bridge. It also forces a clear contract: subscribers get frames as they arrive, dropping is acceptable, the router doesn't preserve ordering across drops.

## Why a separate `tts.Queue`

The orchestrator produces TTS audio frames as fast as Kokoro generates them. The pump-to-Twilio side runs at realtime (one 20 ms μ-law frame every 20 ms wall-clock). Decoupling them with a queue means:

- The orchestrator can push a whole utterance's worth of audio ahead, then move on to the next LLM call without blocking.
- Barge-in can flush the entire queue with one call: `q.Flush()`. The caller stops hearing the agent within ~40 ms of the flush.

## Why eventlog (Postgres) instead of just slog

slog is fine for tailing live, but it's terrible for the questions you ask after a call:
- "What did STT actually transcribe on turn 3?"
- "How many tool calls happened in this call?"
- "Are barge-ins firing within 200 ms of the VAD speech_start, or are they late?"
- "Show me every call where the agent started a new turn without any user speech." ← this is exactly what surfaced the recent loop bug.

A SQL table with `(call_id, turn_id, kind, ts, data jsonb)` answers all of these in one query. The async writer keeps the realtime path uncoupled from DB latency. See [debugging.md](debugging.md) for ready-made queries.

## Why mock the calendar

In v1 we want to focus on the voice stack. A real calendar (Google, Square Appointments) means OAuth, sandbox accounts, rate limits, time zones, edge cases that have nothing to do with voice. The mock has the same interface (`book_appointment`, `check_availability`, etc.); swapping in a real backend later is a single-package change.

## What is *not* part of v1

These were considered and explicitly deferred. See the original spec for full reasoning.

- Multi-call concurrency. Single Python sidecar, single conversation state in Go.
- Real calendar backend.
- Outbound calling (we only handle inbound).
- Persistent storage of call transcripts beyond the eventlog.
- Echo cancellation. The design assumed Twilio's inbound-only audio track. This breaks for the local mic dev path; see known-issues.
- Multi-tenancy / agent builder UI.
- HIPAA / PCI compliance.

## Latency budget

The 500–800 ms target decomposes roughly like this:

| Stage | Budget | Notes |
|---|---:|---|
| VAD silence-to-end-of-turn | ~300 ms | Forced wait — can't know caller is done sooner. |
| STT finalize | ~50 ms | faster-whisper small on GPU is very fast. |
| OpenAI TTFT | ~150–250 ms | Network + queue depth at OpenAI. |
| Kokoro TTS first frame | ~80–150 ms | First-segment latency. |
| Transcode + transit | ~50 ms | Resample, μ-law encode, websocket send. |
| **Total P50** | **~700 ms** | Reachable on a clean network. |

The `latency-report` CLI parses logs into this exact table for any call. See [debugging.md](debugging.md).
