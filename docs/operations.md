# Operations

How to run the stack — both for production-style PSTN calls and for local mic dev.

## System prerequisites

- Linux (tested on Ubuntu/Debian-derived).
- Go ≥ 1.22.
- Python 3.11+ (3.12 known good).
- An NVIDIA GPU with ≥ 8 GB VRAM. Tested on RTX 3060 12 GB.
- CUDA 12.x runtime (we preload CUDA-12 cublas/cudnn through `ctypes` in `ml/stt.py` because `ctranslate2` is built against CUDA 12 but PyTorch's wheel ships CUDA 13).
- Postgres 14+ (only if you want eventlog persistence).
- `protoc` for regenerating gRPC stubs.
- For local mic: `libportaudio2` system package, plus `sounddevice` and `websockets` Python packages (covered by the optional `[local]` extras).

## One-time setup

```bash
git clone <repo> && cd livetalk

# Go side
go mod download

# Python side
cd ml
python3.11 -m venv .venv     # or python3 if 3.11 unavailable; 3.12 works
source .venv/bin/activate
pip install -U pip
# ".[test]" + ".[local]" — first one for pytest, second for local_mic.py
pip install -r <(pip-compile pyproject.toml 2>/dev/null) sounddevice websockets pytest pytest-asyncio
# Or just install what we need:
pip install grpcio grpcio-tools protobuf numpy faster-whisper silero-vad kokoro \
            soundfile torch nvidia-cublas-cu12 nvidia-cudnn-cu12 scipy \
            sounddevice websockets pytest pytest-asyncio

cd ..
make proto          # generate gRPC stubs (Go and Python)

# Postgres (optional but recommended for debugging)
sudo -u postgres psql -c "CREATE ROLE tarun WITH LOGIN SUPERUSER PASSWORD 'tarun';"
sudo -u postgres createdb -O tarun livetalk
PGPASSWORD=tarun psql -h localhost -U tarun -d livetalk -f migrations/001_events.sql
```

## Environment variables

| Var | Required | Default | Purpose |
|---|---|---|---|
| `OPENAI_API_KEY` | yes | — | OpenAI auth for the LLM. |
| `PUBLIC_HOST` | only for Twilio | (empty) | Public hostname Twilio uses to reach `/twiml`. e.g. `https://abc.ngrok.app`. Not needed for local mic. |
| `MLSERVE_ADDR` | no | `localhost:50051` | gRPC address of the Python sidecar. |
| `LIVETALKD_ADDR` | no | `:8080` | HTTP server bind address for `/twiml` and `/media`. |
| `DATABASE_URL` | no | (empty) | When set, eventlog writes to Postgres. e.g. `postgres://tarun:tarun@localhost/livetalk?sslmode=disable`. Empty → slog-only. |
| `LOG_LEVEL` | no | `info` | (Reserved; not yet wired to slog level.) |

A starting `.env`:

```
OPENAI_API_KEY=sk-...
DATABASE_URL=postgres://tarun:tarun@localhost/livetalk?sslmode=disable
PUBLIC_HOST=https://your-id.ngrok.app
```

## Path A — Local mic (dev, no Twilio)

The fastest way to iterate without a phone call.

```mermaid
flowchart LR
    Mic[/your microphone/] -->|sounddevice| LocalMic[local_mic.py]
    LocalMic -->|ws Twilio protocol| livetalkd
    livetalkd <-->|gRPC| mlserve
    livetalkd -->|HTTPS| OpenAI
    livetalkd -->|inserts| Postgres[(events)]
    livetalkd -->|μ-law back| LocalMic
    LocalMic -->|sounddevice| Spk[/your speakers/]
```

Three terminals:

```bash
# Terminal 1 — ML sidecar (loads models, ~3s on warm cache)
cd ml && source .venv/bin/activate && python mlserve.py

# Terminal 2 — orchestrator
DATABASE_URL="postgres://tarun:tarun@localhost/livetalk?sslmode=disable" \
OPENAI_API_KEY=$OPENAI_API_KEY \
go run ./cmd/livetalkd

# Terminal 3 — your mic
cd ml && source .venv/bin/activate && python local_mic.py
```

**Wait for these markers:**
- mlserve: `mlserve listening on [::]:50051`
- livetalkd: `livetalkd listening addr=:8080` plus `eventlog: writer started`
- local_mic: `connected. talk!`

**Choosing a specific mic / speaker:**

```bash
python local_mic.py --list-devices
python local_mic.py --input-device 7 --output-device 0
```

> 🎧 **Use headphones.** Without them, the agent's voice from the speakers will be picked up by the open mic, transcribed by Whisper, and treated as a new user turn. This causes a runaway loop. See [known-issues.md](known-issues.md) for the full RCA.

## Path B — Real Twilio call

```mermaid
flowchart LR
    Phone[/caller's phone/] -->|PSTN| Twilio
    Twilio -->|HTTPS POST /twiml| Ngrok[ngrok tunnel]
    Ngrok -->|http| livetalkd
    livetalkd -->|TwiML XML| Twilio
    Twilio <-->|wss /media| Ngrok
    Ngrok <-->|ws| livetalkd
    livetalkd <-->|gRPC| mlserve
    livetalkd -->|HTTPS| OpenAI
```

Same three pieces, plus an ngrok tunnel:

```bash
# Terminal 1 — ML sidecar (same as above)
cd ml && source .venv/bin/activate && python mlserve.py

# Terminal 2 — ngrok tunnel
ngrok http 8080
# note the https://<id>.ngrok.app URL

# Terminal 3 — orchestrator (with PUBLIC_HOST set)
PUBLIC_HOST=https://<id>.ngrok.app \
DATABASE_URL="postgres://tarun:tarun@localhost/livetalk?sslmode=disable" \
OPENAI_API_KEY=$OPENAI_API_KEY \
go run ./cmd/livetalkd
```

**Twilio setup (one-time per number):**

1. Buy a phone number in the Twilio console.
2. Configure "A CALL COMES IN" → HTTP POST → `https://<id>.ngrok.app/twiml`.
3. Save.

When a call arrives, Twilio fetches the TwiML, sees the `<Stream>` directive, opens a websocket back to `/media`. From there the audio path is identical to the local-mic case.

## Verifying the stack is healthy

```bash
# 1. mlserve responds to a TTS smoke (small allocation).
# Run a Python REPL with the venv active:
python -c "
import grpc, mlserve_pb2 as pb, mlserve_pb2_grpc as pbg
ch = grpc.insecure_channel('localhost:50051')
client = pbg.MLStub(ch)
for r in client.Tts(pb.TtsRequest(text='Hello world.', voice='af_bella')):
    print('frame', len(r.samples), 'bytes')
    break
"

# 2. livetalkd's TwiML endpoint is alive.
curl -sX POST http://localhost:8080/twiml | head -5

# 3. Postgres connectivity from livetalkd.
PGPASSWORD=tarun psql -h localhost -U tarun -d livetalk -c "SELECT count(*) FROM events;"
```

## Common operational snags

### "no such file" when running mlserve
The Python venv hasn't activated. Run `source .venv/bin/activate` first; you'll see `(.venv)` in your prompt.

### "Library libcublas.so.12 is not found"
The `ctranslate2` library expects CUDA 12 libs; PyTorch ships CUDA 13. `ml/stt.py` preloads them via `ctypes`, but the dependency must exist in the venv. Install:
```bash
pip install nvidia-cublas-cu12 nvidia-cudnn-cu12
```
This is in `pyproject.toml` deps now; older venvs may need a manual install.

### `local_mic.py` can't find the mic
List devices and pick explicitly:
```bash
python local_mic.py --list-devices
python local_mic.py --input-device <N>
```
If the mic doesn't appear at all, install `libportaudio2`:
```bash
sudo apt install libportaudio2
```

### Agent gets stuck after a few turns
Check the events table for an `llm` ERROR row near where it stopped. The most common cause has been empty-content messages poisoning history; that's fixed in commit `ae0532e` but other history-shape bugs are possible. Query:
```sql
SELECT id, kind, data FROM events
WHERE call_id = '<your call_id>'
ORDER BY id DESC LIMIT 30;
```

### Ngrok tunnel resets between runs
ngrok's free tier rotates the public URL each time. Set `PUBLIC_HOST` from whatever ngrok prints, and update the Twilio webhook to match. Or pay for a reserved subdomain.

### Postgres "role does not exist"
You probably haven't created the `tarun` role yet. Re-run the one-time setup commands at the top.

## Latency reporting

After a call, dump the structured logs into the report CLI:

```bash
go run ./cmd/livetalkd 2>livetalkd.log
# ... call happens ...
grep latency_span livetalkd.log | go run ./cmd/latency-report
```

Sample output:
```
vad_speech_end -> stt_final: P50=53ms P95=120ms n=14
stt_final -> openai_first_token: P50=210ms P95=420ms n=14
openai_first_token -> tts_first_frame: P50=95ms P95=180ms n=14
tts_first_frame -> twilio_first_frame_out: P50=28ms P95=55ms n=14
vad_speech_end -> twilio_first_frame_out: P50=405ms P95=720ms n=14
```

For richer queries straight off the database, see [debugging.md](debugging.md).

## Stopping the stack

`Ctrl+C` in each terminal. The orchestrator handles `SIGINT`/`SIGTERM` gracefully: HTTP server drains for up to 5 s, eventlog flushes its queue, gRPC streams close. mlserve has the same handling. local_mic prints "stopped." and exits.
