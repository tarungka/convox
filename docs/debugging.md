# Debugging

Most debugging happens through the Postgres `events` table. This document is a working set of queries that have answered real questions.

## Setup recap

If you haven't already:

```sql
-- migrations/001_events.sql is already applied; the schema is:
CREATE TABLE events (
  id      BIGSERIAL    PRIMARY KEY,
  ts      TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
  call_id TEXT,
  turn_id TEXT,
  kind    TEXT         NOT NULL,
  data    JSONB        NOT NULL DEFAULT '{}'::jsonb
);
```

Indexes on `(ts DESC)`, `call_id`, `turn_id`, `kind`, plus a GIN on `data`.

Connect:
```bash
PGPASSWORD=tarun psql -h localhost -U tarun -d livetalk
```

## Live tail (slog) vs queryable history (Postgres)

slog is fine while watching a single call live:
```bash
go run ./cmd/livetalkd 2>&1 | tee call.log | grep -E "kind=(turn_started|llm_response|barge_in|tool_)"
```

Postgres is the right tool when you ask post-hoc questions: "Why did this call wedge after turn 3?" "How often does barge-in fire?" "Is STT misrecognizing 'Maya' as 'Mia'?"

## The "show me the whole call" query

Most useful starting query — pick a recent call and walk through every event in order:

```sql
SELECT
  to_char(ts, 'HH24:MI:SS.MS') AS t,
  turn_id,
  kind,
  CASE
    WHEN data ? 'text'      THEN data->>'text'
    WHEN data ? 'user_text' THEN data->>'user_text'
    WHEN data ? 'name'      THEN data->>'name'
    ELSE data::text
  END AS detail
FROM events
WHERE call_id = (SELECT call_id FROM events ORDER BY id DESC LIMIT 1)
ORDER BY ts;
```

This trims `data` jsonb down to the most useful field per event kind. Reading top to bottom should look like a transcript of what the system thought was happening.

## Turn-level summary

There's a built-in view:

```sql
SELECT * FROM turn_summary
WHERE call_id = '<your call sid>'
ORDER BY started_at;
```

Returns one row per turn with `duration_ms`, total event count, and the ordered list of event kinds. Quick way to spot turns that are missing expected events (e.g., no `tts_first_frame` means TTS never emitted).

## Latency P50/P95 from SQL

The `latency_<span>` events let you compute timings without parsing logs:

```sql
WITH spans AS (
  SELECT
    turn_id,
    MAX(CASE WHEN kind = 'latency_vad_speech_end'         THEN ts END) AS t_vad_end,
    MAX(CASE WHEN kind = 'latency_stt_final'              THEN ts END) AS t_stt,
    MAX(CASE WHEN kind = 'latency_openai_first_token'     THEN ts END) AS t_oai,
    MAX(CASE WHEN kind = 'latency_tts_first_frame'        THEN ts END) AS t_tts,
    MAX(CASE WHEN kind = 'latency_twilio_first_frame_out' THEN ts END) AS t_out
  FROM events
  WHERE turn_id <> ''
  GROUP BY turn_id
), deltas AS (
  SELECT
    EXTRACT(EPOCH FROM (t_stt - t_vad_end)) * 1000 AS stt_finalize_ms,
    EXTRACT(EPOCH FROM (t_oai - t_stt))     * 1000 AS oai_ttft_ms,
    EXTRACT(EPOCH FROM (t_tts - t_oai))     * 1000 AS tts_first_ms,
    EXTRACT(EPOCH FROM (t_out - t_tts))     * 1000 AS twilio_send_ms,
    EXTRACT(EPOCH FROM (t_out - t_vad_end)) * 1000 AS total_turn_ms
  FROM spans
  WHERE t_vad_end IS NOT NULL AND t_out IS NOT NULL
)
SELECT
  percentile_disc(0.50) WITHIN GROUP (ORDER BY total_turn_ms)   AS p50_total,
  percentile_disc(0.95) WITHIN GROUP (ORDER BY total_turn_ms)   AS p95_total,
  percentile_disc(0.50) WITHIN GROUP (ORDER BY oai_ttft_ms)     AS p50_oai,
  percentile_disc(0.50) WITHIN GROUP (ORDER BY tts_first_ms)    AS p50_tts,
  count(*) AS n
FROM deltas;
```

## "Why did the agent stop responding?"

This was the actual debugging exercise that surfaced the empty-content bug.

```sql
-- Look for LLM errors (these get logged to slog but not directly to the
-- table; check for the absence of llm_response after turn_started):
SELECT t1.turn_id, t1.data->>'user_text' AS user_said
FROM events t1
WHERE t1.kind = 'turn_started'
  AND NOT EXISTS (
    SELECT 1 FROM events t2
    WHERE t2.turn_id = t1.turn_id AND t2.kind = 'llm_response'
  )
ORDER BY t1.ts DESC
LIMIT 10;
```

If the user_said is empty (`""`) — that's the bug we hit. If user_said has real content but no llm_response, OpenAI errored. Check stderr / `livetalkd.log` for the full error message.

## "Show me everything STT actually transcribed"

Useful when the agent is responding to something weird:

```sql
SELECT
  to_char(ts, 'HH24:MI:SS') AS t,
  turn_id,
  data->>'text' AS heard
FROM events
WHERE kind = 'stt_final' AND call_id = '<call_id>'
ORDER BY ts;
```

If you see "Hi, how can I help you?" in there as a heard utterance, that's the speaker-to-mic feedback loop. See the RCA in [known-issues.md](known-issues.md).

## "Did barge-in fire?"

```sql
SELECT
  call_id,
  count(*) FILTER (WHERE kind = 'barge_in') AS barge_ins,
  count(*) FILTER (WHERE kind = 'turn_started') AS turns
FROM events
WHERE ts > NOW() - INTERVAL '1 hour'
GROUP BY call_id
ORDER BY MAX(ts) DESC;
```

If `barge_ins = 0` for every call you've made while interrupting the agent, barge-in detection is dead. (This is currently the case in production wiring; see known-issues.)

## "What tool calls happened?"

```sql
SELECT
  to_char(ts, 'HH24:MI:SS') AS t,
  turn_id,
  data->>'name' AS tool,
  data->>'args' AS args
FROM events
WHERE kind = 'tool_call'
  AND call_id = '<call_id>'
ORDER BY ts;
```

To see what came back:

```sql
SELECT
  to_char(ts, 'HH24:MI:SS') AS t,
  turn_id,
  data->>'name' AS tool,
  data->>'result' AS result
FROM events
WHERE kind = 'tool_result' AND call_id = '<call_id>'
ORDER BY ts;
```

## "Loop detection" — the bug we shipped with

The smoking gun for the speaker-to-mic feedback loop is consecutive turns started without any obvious user gap, often with the previous agent response transcribed back as user text.

```sql
WITH ordered AS (
  SELECT
    id, ts, turn_id, data->>'user_text' AS user_text,
    LAG(ts) OVER (PARTITION BY call_id ORDER BY ts) AS prev_ts,
    LAG(data->>'user_text') OVER (PARTITION BY call_id ORDER BY ts) AS prev_user_text
  FROM events
  WHERE kind = 'turn_started'
)
SELECT
  to_char(ts, 'HH24:MI:SS') AS t,
  EXTRACT(EPOCH FROM (ts - prev_ts)) AS gap_s,
  user_text,
  '⤴ from previous turn → ' || COALESCE(prev_user_text, '') AS prev_was
FROM ordered
WHERE ts - prev_ts < INTERVAL '3 seconds'
ORDER BY ts DESC
LIMIT 20;
```

Turns starting <3 s after the previous one are suspicious during local-mic dev. If the `user_text` of one turn looks like the agent's previous utterance, you're in the feedback loop.

## "What was the longest gap in this call?"

Sometimes you want to find dead air or stalls.

```sql
WITH gaps AS (
  SELECT
    id, ts, kind,
    EXTRACT(EPOCH FROM (ts - LAG(ts) OVER (PARTITION BY call_id ORDER BY ts))) AS gap_s
  FROM events
  WHERE call_id = '<call_id>'
)
SELECT * FROM gaps WHERE gap_s > 1.0 ORDER BY gap_s DESC LIMIT 10;
```

A 5+ second gap between `stt_final` and `latency_openai_first_token` means OpenAI was slow or rate-limited.

## Adding a new event kind

When you instrument a new code path, the convention is:

1. Pick a snake_case `kind` that names the *thing that just happened*, not the function emitting it. e.g. `tool_call`, not `dispatch_tool`.
2. Put structured data in the `data` map — don't pack everything into the kind name.
3. Use `latency.CurrentCall()` and `latency.CurrentTurn()` for the IDs:
   ```go
   eventlog.Log(latency.CurrentCall(), latency.CurrentTurn(), "thing_happened",
       map[string]any{"key": "value"})
   ```
4. Document the new kind in [`data-flow.md`](data-flow.md) under "Event log: what gets recorded".

## Cleaning up old events

The events table grows ~50–200 rows per call. For dev that's nothing; if you accumulate millions, prune by date:

```sql
DELETE FROM events WHERE ts < NOW() - INTERVAL '7 days';
VACUUM events;
```

Or just truncate before a fresh debugging session:

```sql
TRUNCATE events RESTART IDENTITY;
```

## Checking the eventlog itself is healthy

If events stop showing up:

```sql
-- How recent is the most recent event?
SELECT MAX(ts), NOW() - MAX(ts) AS lag FROM events;
```

If the lag is more than a few seconds during an active call, the writer is dropping events (channel full) or the DB connection is slow. Look at livetalkd's stderr for `eventlog: queue full, dropping events` warnings.

## Logging during integration tests

Integration tests don't write to a real DB by default (no `DATABASE_URL` set). If you need to inspect events from a test run, set `DATABASE_URL` in the test environment, then query.
