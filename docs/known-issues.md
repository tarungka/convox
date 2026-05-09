# Known issues

A running list of bugs and limitations that ship with the current `livetalk-v1` branch. Sorted by severity.

## 1. Local-mic feedback loop (high — affects dev)

**Symptom:** When using `local_mic.py` without headphones, the agent ends up in a runaway loop — saying "hi" produces a response that the agent transcribes from its own speakers and treats as a new user turn, ad infinitum.

**Root cause:** Two compounding factors.

1. **Acoustic coupling.** Speakers play the agent's voice; the open mic captures it. There is no echo cancellation in the audio pipeline. The original design spec assumed Twilio's `track="inbound_track"` would do server-side track separation — true for actual Twilio calls, false for `local_mic.py` which captures whatever the OS mic delivers.
2. **`turn.Manager` never enters `AgentSpeaking`.** Although the API exists (`tm.AgentStartedSpeaking()` / `AgentFinishedSpeaking()`), the orchestrator never calls them. Consequence: barge-in detection is dead, and the state machine treats every audio event during the agent's reply as a new user turn rather than an interruption.

See the full RCA at `~/.claude/plans/its-in-a-loop-async-avalanche.md` (created during the debugging session that surfaced this).

**Workaround today:** **Use headphones for local-mic dev.** Eliminates the acoustic coupling. The state-machine bug stays but is invisible without the feedback loop.

**Fix directions** (not yet implemented):

- Wire `tm` into `convo.Deps`. Call `tm.AgentStartedSpeaking()` when the first TTS frame is enqueued, `tm.AgentFinishedSpeaking()` when the queue drains. This re-enables barge-in.
- Add an "echo gate" to `audio.Router`: don't forward inbound frames to STT while `tts.Queue` has frames pending. Cheapest fix; blocks legitimate barge-in.
- Add real AEC (e.g., `webrtc-audio-processing` Python binding, or run `local_mic.py` through PulseAudio's `module-echo-cancel`). Most correct fix; nontrivial.

## 2. Empty STT finals (fixed in `ae0532e`, kept here for reference)

**Symptom:** Agent works for one or two turns, then OpenAI returns `400: messages[N].content expected a string, got null`, and every subsequent turn errors at the same index. Conversation is permanently broken until you restart livetalkd.

**Root cause:** `STT.finalize()` returns `""` for short blips of speech (or noise that VAD confirmed but Whisper didn't transcribe). The orchestrator appended this empty string to history as `{"role": "user", "content": ""}`. Go's `json:"content,omitempty"` then dropped the field entirely from the request, and OpenAI rejects user messages with no content. Once the empty entry was in history, every subsequent LLM call failed at that index.

**Fix:** `convo.Orchestrator.handleTurn` now `strings.TrimSpace(userText)` and returns early on empty, recording a `turn_skipped_empty` event. Commit `ae0532e`.

**Why it slipped past tests:** The integration tests inject `tm.OnStt` events with hand-written non-empty transcripts. Real Whisper on real noisy audio produces empty finals more often than tests anticipated.

## 3. Echo cancellation gap (medium — design assumption violated locally)

**Symptom:** Local dev sees the feedback loop above. Production calls through Twilio don't, but only because of Twilio-specific config.

**Root cause:** The design spec explicitly listed echo cancellation as out-of-scope, on the basis that Twilio Media Streams gives the server only the inbound caller track. That's correct for production, but it leaves the local-mic dev path without echo handling.

**Status:** No fix planned for v1. Workaround: use headphones, or accept that local dev requires a quiet single-direction setup. See above for fix directions.

## 4. AgentStartedSpeaking never called in production (medium — barge-in dead)

**Symptom:** Even with headphones eliminating the feedback loop, talking over the agent doesn't interrupt it. The agent finishes its sentence and only then notices the user spoke.

**Root cause:** `tm.AgentStartedSpeaking()` is called only in tests (`internal/turn/manager_test.go`, `tests/integration/bargein_test.go`). Neither the orchestrator nor `pumpOutbound` calls it during real audio playback. So the state machine never enters `AgentSpeaking`, and `handleVad`'s barge-in arm condition (`if m.state == AgentSpeaking`) is never satisfied.

**Status:** No fix yet. Conceptually simple — add `tm` to `convo.Deps`, call `AgentStartedSpeaking()` on first TTS enqueue, `AgentFinishedSpeaking()` when the queue empties.

**Why it slipped past tests:** The barge-in integration test calls `tm.AgentStartedSpeaking()` manually, which masks the production miss. There is no full audio-loop integration test that would exercise the actual orchestrator → tm wiring.

## 5. `audioop` deprecation (low — looms in 2026)

**Symptom:** `local_mic.py` prints a `DeprecationWarning` on startup. Will fail outright on Python 3.13+.

**Root cause:** `audioop` is removed from Python stdlib in 3.13. We use it for `lin2ulaw` / `ulaw2lin`.

**Workaround today:** None needed; we run on 3.12.

**Fix:** Replace with a 256-entry lookup table or a small ctypes wrapper around `libsndfile`. ~50 lines.

## 6. `pumpOutbound`'s `firstOfTurn` never resets (low — affects latency report only)

**Symptom:** The `latency_twilio_first_frame_out` span is emitted exactly once per livetalkd run, not once per turn.

**Root cause:** `firstOfTurn := true` is set once at the top of `pumpOutbound` and flipped to false on first frame. There's no signal indicating "new turn / new utterance" on the queue side, so it stays false forever.

**Fix idea:** Push a sentinel frame (e.g., empty `[]byte`) into the queue to mark turn boundaries; `pumpOutbound` resets `firstOfTurn` on receiving it. Or use a separate channel for turn boundaries.

**Impact:** Only the first turn's `twilio_first_frame_out` latency is captured. Other latency spans (`stt_final`, `openai_first_token`, `tts_first_frame`) are correctly per-turn.

## 7. `mlserve` model load is slow on cold cache (operational)

**Symptom:** First-ever `mlserve.py` start takes 30–60 s while it downloads:
- faster-whisper "small" model (~500 MB)
- Kokoro 82M weights (~165 MB)
- Silero VAD ONNX (~10 MB)
- Spacy `en_core_web_sm` for Kokoro (~12 MB)

**Workaround:** Cache is persistent. Subsequent starts are ~3 s.

## 8. No call recording / persistent transcript (intentional, but worth flagging)

The eventlog records `stt_final` and `llm_response` rows so you can reconstruct a conversation post-hoc, but raw audio is never recorded to disk. Compliance-sensitive deployments (e.g., HIPAA) would need recording support; that's explicitly out of scope for v1.

## 9. Hardcoded gRPC `insecure.NewCredentials()` (low — localhost only)

**Symptom:** mlserve and livetalkd talk over plaintext gRPC. Fine on localhost; would be a problem if either ran on a different host.

**Fix when needed:** Switch to mTLS or run them on the same host always.

## 10. Single-call concurrency (intentional)

The Python sidecar holds one VAD instance, one STT buffer, one TTS pipeline. The Go orchestrator has one `convo.Orchestrator`, one `tts.Queue`, one `turn.Manager`. There is no per-call session map.

**Fix when needed:** Hash by `streamSid` into a session map both sides; spawn per-call state on the start event; tear down on stop. This is a v2 effort, not a one-line change.

## 11. No retry on transient OpenAI errors (low)

The orchestrator logs `slog.Error("llm", ...)` and returns from `handleTurn`. There's no retry-with-backoff, no fallback to a canned message. The next turn starts fresh, but the current turn's user input is lost from a UX standpoint (no audio reply).

**Fix when needed:** Wrap `Stream(...)` in a retry that re-attempts up to twice with 100/500 ms delays for `5xx` and stream-stall errors. Treat `4xx` (like the empty-content bug) as non-retryable.

## 12. No graceful tool-error UX (low)

When a tool returns an error, we feed `{"error": "..."}` back to the LLM and rely on it to recover. Sometimes the LLM apologizes well; sometimes it gets confused. There's no second-line defense (e.g., "the booking system seems to be down — can I take a message?").

**Fix when needed:** Add a tool-failure threshold per turn; if too many tool calls fail, fall back to a hardcoded apology and end the call.

---

## How to file a new known issue

Add a section here when a bug is found but not yet fixed. Include:
- Symptom (what the user sees)
- Root cause (what's actually wrong)
- Status (workaround today / fix direction / why it slipped past tests)

If you fix one, leave the section in place but tag it with the fix commit and brief note. Future readers chasing similar symptoms benefit.
