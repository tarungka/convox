import numpy as np, soundfile as sf
from vad import SileroVad

def chunks(samples, chunk_ms=30, sr=16000):
    n = sr * chunk_ms // 1000
    for i in range(0, len(samples) - n, n):
        yield samples[i:i+n]

def test_detects_speech():
    samples, sr = sf.read("tests/fixtures/speech_1s.wav", dtype="int16")
    vad = SileroVad(threshold=0.3)
    events = []
    for c in chunks(samples):
        events.extend(vad.process(c))
    kinds = [e.kind for e in events]
    assert "speech_start" in kinds, f"events: {events}"

def test_silence_emits_no_start():
    samples, sr = sf.read("tests/fixtures/silence_1s.wav", dtype="int16")
    vad = SileroVad(threshold=0.5)
    events = []
    for c in chunks(samples):
        events.extend(vad.process(c))
    assert all(e.kind != "speech_start" for e in events)
