# Data flow

Three flows matter. If you understand these, you understand 90% of the runtime behaviour.

## Flow 1 — Normal turn (caller asks a simple question)

```mermaid
sequenceDiagram
    autonumber
    participant Caller
    participant Twilio as Twilio / local_mic
    participant Bridge as twilio.Bridge
    participant Router as audio.Router
    participant ML as mlserve (VAD/STT)
    participant TM as turn.Manager
    participant Orch as convo.Orchestrator
    participant LLM as OpenAI
    participant Q as tts.Queue

    Caller->>Twilio: speaks "what time do you open"
    loop every 20ms
        Twilio->>Bridge: media event (μ-law 8kHz, 160 bytes)
        Bridge->>Router: PCM 16kHz frame (320 samples)
        Router->>ML: VAD chunk
        Router->>ML: STT chunk
    end
    ML->>TM: speech_start
    Note over TM: state ← CallerSpeaking
    Caller-->>Twilio: 300ms of silence
    ML->>TM: speech_end
    Note over TM: state ← CallerEnded
    Bridge->>ML: REQUEST_FINAL (via STT control)
    ML->>TM: stt_final "what time do you open"
    Note over TM: state ← Listening<br/>emit TurnReady
    TM->>Orch: TurnReady{text}
    Orch->>LLM: stream(history + tools)
    LLM-->>Orch: "We're open 9 to 5 every day."
    loop per sentence
        Orch->>ML: TTS request
        ML-->>Orch: 24kHz PCM frames
        Orch->>Q: enqueue frames
    end
    Q-->>Bridge: pumpOutbound dequeues, μ-law encodes
    Bridge-->>Twilio: media events back
    Twilio-->>Caller: caller hears reply
```

**Latency markers along this path** (these are the spans the eventlog records):

| Span | Where in the trace |
|---|---|
| `vad_speech_end` | Step 7, when VAD reports end of speech |
| `stt_final` | Step 9, when transcript is finalized |
| `openai_first_token` | Step 11, when LLM streams the first token |
| `tts_first_frame` | Step 14, when Kokoro produces its first PCM chunk |
| `twilio_first_frame_out` | Step 16, when first μ-law frame goes back to Twilio |

The interesting deltas:
- `vad_speech_end → stt_final` ≈ STT finalize cost (~50 ms with small fp16 on GPU)
- `stt_final → openai_first_token` ≈ network + OpenAI TTFT (~200 ms)
- `openai_first_token → tts_first_frame` ≈ sentence-buffer wait + Kokoro first-segment (~100 ms)
- `tts_first_frame → twilio_first_frame_out` ≈ resample + queue depth (~30 ms)

## Flow 2 — Tool-using turn (caller wants to book)

```mermaid
sequenceDiagram
    autonumber
    participant Caller
    participant Orch as convo.Orchestrator
    participant LLM as OpenAI
    participant Tools as tools.Registry
    participant Cal as calendar.Mock

    Caller->>Orch: TurnReady{"book a haircut Tuesday at 3 with Maya, Tarun, 555-1234"}
    Orch->>LLM: stream(history + tool defs)
    LLM-->>Orch: tool_call(book_appointment, {service, stylist, datetime, name, phone})
    Note over Orch: append assistant msg with tool_call to history
    Orch->>Tools: Dispatch("book_appointment", args)
    Tools->>Cal: Book(service, stylist, time, ...)
    Cal-->>Tools: appointment_id "appt_abc"
    Tools-->>Orch: {"appointment_id": "appt_abc"}
    Note over Orch: append tool result to history
    Orch->>LLM: stream again (history now has tool result)
    LLM-->>Orch: "Booked. See you Tuesday at 3."
    Note over Orch: speak the confirmation
```

Two LLM calls per tool-using turn. The caller experiences the extra ~300 ms during the tool round trip; v1 just lets that gap exist. A future optimization is to play a "let me check..." filler from `assets/fillers/let_me_check.ulaw` while the tool runs.

**Tool error handling.** If `Dispatch` returns a non-nil Go error, the orchestrator wraps it as `{"error": "..."}` and feeds that back to the LLM as the tool result. The LLM is expected to recover conversationally ("oh, that just got booked — how about 3:30?"). This is why `calendar.Mock.Book` returns a clear `slot unavailable` error on conflict instead of panicking.

## Flow 3 — Barge-in (caller interrupts agent)

```mermaid
sequenceDiagram
    autonumber
    participant Caller
    participant Bridge as twilio.Bridge
    participant ML as mlserve (VAD)
    participant TM as turn.Manager
    participant Orch as convo.Orchestrator
    participant LLM as OpenAI
    participant Q as tts.Queue

    Note over TM: state = AgentSpeaking
    Caller->>Bridge: starts talking (overlap)
    Bridge->>ML: PCM frames
    ML->>TM: speech_start
    Note over TM: arm 150ms confirmation timer
    alt sustained speech (real interruption)
        Caller->>Bridge: keeps talking past 150ms
        Note over TM: timer fires
        TM->>Orch: BargeIn
        Orch->>LLM: ctx.Cancel()
        Orch->>Q: Flush()
        Note over Q: caller stops hearing agent within ~40ms
        Note over Orch: history.last.Content += " [interrupted]"
        Note over TM: state ← CallerSpeaking
    else short blip (cough / "mhm")
        Caller->>Bridge: <150ms then silence
        ML->>TM: speech_end before timer fires
        Note over TM: cancel timer, no BargeIn emitted
    end
```

**The 150 ms confirmation window** is the single most important tunable in the system. The default is in `cmd/livetalkd/main.go`:

```go
tm := turn.NewManager(turn.Config{BargeInConfirmMs: 150})
```

- Below 100 ms: false positives from coughs and backchannels.
- Above 250 ms: caller feels the agent is deaf to interruption.

**What gets reset on barge-in:**
1. The in-flight LLM HTTP stream is canceled via `ctx.Cancel()` — TCP RST, OpenAI stops billing tokens.
2. `tts.Queue.Flush()` empties the outbound buffer. The next 20 ms tick will play silence.
3. The cancel propagates into Kokoro's gRPC stream — pending audio chunks stop generating.
4. The assistant's last message in history gets `[interrupted]` appended so the LLM knows on the next turn that it didn't finish.

**What does NOT get reset:**
- Tool side effects. If a `book_appointment` already succeeded, the booking stays. The barge-in might mean the caller wants to cancel — that's a follow-up turn.
- The eventlog. `barge_in` is recorded as its own event so you can post-hoc analyze how often it fires and what triggered it.

> ⚠️ **Known bug** (see [known-issues.md](known-issues.md)): the orchestrator never calls `tm.AgentStartedSpeaking()` in production, so the state machine never enters AgentSpeaking, so the barge-in detector never arms. The barge-in flow above is what *should* happen and is what the integration test exercises by calling `tm.AgentStartedSpeaking()` manually.

## Continuous-on services

This is a non-obvious property worth flagging:

```mermaid
gantt
    title What runs continuously vs per-turn
    dateFormat X
    axisFormat %s
    section Continuous (per call)
    twilio.Bridge ws read         :0, 10
    audio.Router publish          :0, 10
    VAD gRPC stream               :0, 10
    STT gRPC stream               :0, 10
    pumpOutbound (drains queue)   :0, 10
    section Per turn
    LLM streaming HTTP            :2, 4
    Kokoro TTS gRPC stream        :3, 6
    tools.Dispatch                :3, 4
```

VAD and STT run for the entire duration of a call, even while the agent is speaking. This is so:
- The moment a barge-in is confirmed, we already have an STT transcript ready.
- We don't pay STT startup cost on every turn.

The downside: STT will transcribe the agent's own voice if it leaks back into the mic (the local-mic feedback bug). Production Twilio side-steps this with `track="inbound_track"` so the server only ever sees the caller's audio.

## Sentence buffering

LLM tokens stream in fast (think "we" → " 're" → " open" → " 9" → " to" → " 5"), but Kokoro's TTS produces noticeably better prosody on full sentences than on fragments. So the orchestrator buffers tokens and only flushes a chunk to TTS when:

- A sentence-terminating punctuation arrives (`.`, `!`, `?`).
- A `,` arrives and the clause has been more than 8 words.

This is in `convo.Orchestrator.handleTurn`. The 8-word threshold is heuristic; adjust if Kokoro's prosody deteriorates on long clauses.

## Where state lives

| State | Process | Lifetime | Notes |
|---|---|---|---|
| Conversation history (`history []Message`) | Go orchestrator | per call (in-memory) | Wiped on call end. No persistence. |
| Calendar bookings (`calendar.Mock.appointments`) | Go | per process restart | In-memory; restart = empty calendar. |
| Turn state machine (`turn.Manager.state`) | Go | per call | Single global instance in v1. |
| Current turn ID (`latency.current`) | Go | per turn | Atomic pointer; set per `latency.StartTurn()`. |
| VAD internal state | Python | per call | Fresh `SileroVad` per gRPC stream. |
| STT buffer | Python | per call | Fresh per gRPC stream, shares warm model. |
| Kokoro pipeline | Python | process-wide | Stateless across calls; loaded once. |
| Event log | Postgres | persistent | Async writer; survives restarts. |

## Event log: what gets recorded

These event kinds land in the `events` table during a call. Reading them in order reconstructs the trace.

| Kind | Emitted by | Data fields | Use to debug |
|---|---|---|---|
| `call_started` | bridge | `stream_sid` | Confirm call wired up; ties to Twilio's CallSid. |
| `call_ended` | bridge | — | End of call boundary. |
| `vad_speech_start` | pumpInbound | `ts_ms` | Caller began talking. |
| `vad_speech_end` | pumpInbound | `ts_ms` | Caller paused; turn close imminent. |
| `stt_partial` | pumpInbound | `text`, `ts_ms` | Live transcription mid-utterance. |
| `stt_final` | pumpInbound | `text`, `ts_ms` | Transcript locked in for this turn. |
| `turn_started` | orchestrator | `user_text` | New turn entered handleTurn. |
| `turn_skipped_empty` | orchestrator | — | STT final was empty/whitespace; turn dropped. |
| `llm_response` | orchestrator | `text`, `tool_calls` | LLM completed; about to speak or tool-call. |
| `tool_call` | orchestrator | `name`, `args` | LLM requested a function call. |
| `tool_result` | orchestrator | `name`, `result` | Function returned; about to feed back to LLM. |
| `barge_in` | orchestrator | — | Caller interrupted; queue flushed, LLM canceled. |
| `latency_<span>` | latency package | — | Mirrors `latency.Span()` calls. |

See [debugging.md](debugging.md) for queries that turn these rows into useful answers.
