"""Local microphone client that talks Twilio Media Streams protocol to livetalkd.

Use for local development without Twilio. Streams your mic to livetalkd at 8kHz
mu-law mono and plays the agent's audio back through your speakers.

Setup (one-time):
  cd ml && source .venv/bin/activate && pip install -e ".[local]"
  # On Debian/Ubuntu you may also need: sudo apt install libportaudio2

Usage:
  python local_mic.py [ws://localhost:8080/media]

Press Ctrl+C to stop.
"""
from __future__ import annotations
import argparse
import asyncio
import audioop  # noqa: stdlib, deprecated in 3.13 but works on 3.12
import base64
import json
import queue
import sys

import numpy as np
import sounddevice as sd
import websockets

SAMPLE_RATE = 8000
FRAME_MS = 20
FRAME_SAMPLES = SAMPLE_RATE * FRAME_MS // 1000  # 160 samples per 20ms


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("url", nargs="?", default="ws://localhost:8080/media")
    ap.add_argument("--list-devices", action="store_true",
                    help="Print audio devices and exit")
    ap.add_argument("--input-device", type=int, default=None)
    ap.add_argument("--output-device", type=int, default=None)
    args = ap.parse_args()

    if args.list_devices:
        print(sd.query_devices())
        return

    asyncio.run(run(args))


async def run(args):
    out_q: queue.Queue[bytes] = queue.Queue()        # mic -> ws
    in_buf = bytearray()                              # ws -> speaker
    in_lock = asyncio.Lock()

    def mic_callback(indata, frames, time_info, status):
        if status:
            print(f"[mic] {status}", file=sys.stderr)
        pcm16 = (indata[:, 0] * 32767.0).astype(np.int16).tobytes()
        ulaw = audioop.lin2ulaw(pcm16, 2)
        out_q.put(ulaw)

    def speaker_callback(outdata, frames, time_info, status):
        if status:
            print(f"[spk] {status}", file=sys.stderr)
        wanted = frames * 2  # int16 bytes for mono
        # Drain what we can from the buffer; pad with silence.
        chunk = bytes(in_buf[:wanted])
        del in_buf[:wanted]
        if len(chunk) < wanted:
            chunk += b"\x00" * (wanted - len(chunk))
        outdata[:, 0] = np.frombuffer(chunk, dtype=np.int16).astype(np.float32) / 32767.0

    mic = sd.InputStream(
        samplerate=SAMPLE_RATE, channels=1, dtype="float32",
        callback=mic_callback, blocksize=FRAME_SAMPLES,
        device=args.input_device,
    )
    spk = sd.OutputStream(
        samplerate=SAMPLE_RATE, channels=1, dtype="float32",
        callback=speaker_callback, blocksize=FRAME_SAMPLES,
        device=args.output_device,
    )
    mic.start()
    spk.start()
    print(f"mic+speaker @ {SAMPLE_RATE}Hz; connecting to {args.url}", file=sys.stderr)

    try:
        async with websockets.connect(args.url, max_size=2**24) as ws:
            try:
                await ws.send(json.dumps({
                    "event": "connected", "protocol": "Call", "version": "1.0.0",
                }))
                await ws.send(json.dumps({
                    "event": "start",
                    "start": {
                        "streamSid": "MZ_LOCAL", "callSid": "CA_LOCAL",
                        "mediaFormat": {
                            "encoding": "audio/x-mulaw",
                            "sampleRate": SAMPLE_RATE, "channels": 1,
                        },
                    },
                }))
                print("connected. talk!", file=sys.stderr)

                send_task = asyncio.create_task(send_loop(ws, out_q))
                recv_task = asyncio.create_task(recv_loop(ws, in_buf, in_lock))
                try:
                    await asyncio.gather(send_task, recv_task)
                except asyncio.CancelledError:
                    pass
            finally:
                try:
                    await ws.send(json.dumps({"event": "stop", "streamSid": "MZ_LOCAL"}))
                except Exception:
                    pass
    except (ConnectionRefusedError, OSError) as e:
        print(f"\ncould not connect to {args.url}: {e}", file=sys.stderr)
        print("is livetalkd running? start it with:", file=sys.stderr)
        print("  OPENAI_API_KEY=sk-... go run ./cmd/livetalkd", file=sys.stderr)
        sys.exit(1)
    except websockets.exceptions.ConnectionClosed as e:
        print(f"\nlivetalkd closed the connection: {e}", file=sys.stderr)
    except KeyboardInterrupt:
        pass
    finally:
        mic.stop(); spk.stop()
        print("\nstopped.", file=sys.stderr)


async def send_loop(ws, out_q: queue.Queue):
    ts_ms = 0
    loop = asyncio.get_running_loop()
    while True:
        ulaw = await loop.run_in_executor(None, out_q.get)
        await ws.send(json.dumps({
            "event": "media", "streamSid": "MZ_LOCAL",
            "media": {
                "payload": base64.b64encode(ulaw).decode("ascii"),
                "track": "inbound", "chunk": "1", "timestamp": str(ts_ms),
            },
        }))
        ts_ms += FRAME_MS


async def recv_loop(ws, in_buf: bytearray, lock: asyncio.Lock):
    async for raw in ws:
        try:
            m = json.loads(raw)
        except Exception:
            continue
        if m.get("event") != "media":
            continue
        payload = m.get("media", {}).get("payload", "")
        try:
            ulaw = base64.b64decode(payload)
        except Exception:
            continue
        pcm16 = audioop.ulaw2lin(ulaw, 2)
        async with lock:
            in_buf.extend(pcm16)


if __name__ == "__main__":
    main()
