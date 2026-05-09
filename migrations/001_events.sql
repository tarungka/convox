-- 001_events.sql — schema for livetalkd debug event log

CREATE TABLE IF NOT EXISTS events (
  id      BIGSERIAL    PRIMARY KEY,
  ts      TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
  call_id TEXT,
  turn_id TEXT,
  kind    TEXT         NOT NULL,
  data    JSONB        NOT NULL DEFAULT '{}'::jsonb
);

CREATE INDEX IF NOT EXISTS idx_events_ts        ON events(ts DESC);
CREATE INDEX IF NOT EXISTS idx_events_call_id   ON events(call_id);
CREATE INDEX IF NOT EXISTS idx_events_turn_id   ON events(turn_id);
CREATE INDEX IF NOT EXISTS idx_events_kind      ON events(kind);
CREATE INDEX IF NOT EXISTS idx_events_data_gin  ON events USING GIN (data);

-- Useful debugging views.

CREATE OR REPLACE VIEW turn_summary AS
SELECT
  call_id,
  turn_id,
  MIN(ts) AS started_at,
  MAX(ts) AS ended_at,
  EXTRACT(EPOCH FROM (MAX(ts) - MIN(ts))) * 1000 AS duration_ms,
  COUNT(*) AS event_count,
  ARRAY_AGG(kind ORDER BY ts) AS event_kinds
FROM events
WHERE turn_id IS NOT NULL
GROUP BY call_id, turn_id
ORDER BY MIN(ts) DESC;
