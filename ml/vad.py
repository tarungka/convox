"""Silero VAD wrapper exposing chunk-by-chunk speech start/end detection."""
from __future__ import annotations
from dataclasses import dataclass
from typing import List
import time
import numpy as np

import torch
from silero_vad import load_silero_vad


@dataclass
class VadEvent:
    kind: str          # "speech_start" or "speech_end"
    timestamp_ms: int


class SileroVad:
    """Stateful VAD operating on 16kHz int16 PCM chunks (any length).

    Internally it processes 30ms frames (480 samples). Maintains a hangover so
    we don't fire `speech_end` on every short pause.
    """

    # Silero v5 requires exactly 512 samples at 16kHz (32ms per frame).
    FRAME_SAMPLES = 512
    FRAME_MS = 32

    def __init__(self, threshold: float = 0.5,
                 min_silence_ms: int = 300,
                 min_speech_ms: int = 100):
        self.model = load_silero_vad()
        self.threshold = threshold
        self.min_silence_frames = max(1, min_silence_ms // self.FRAME_MS)
        self.min_speech_frames = max(1, min_speech_ms // self.FRAME_MS)
        self.in_speech = False
        self.silence_run = 0
        self.speech_run = 0
        self._t0 = time.monotonic()
        self._buf = np.zeros(0, dtype=np.int16)

    def _now_ms(self) -> int:
        return int((time.monotonic() - self._t0) * 1000)

    def process(self, pcm: np.ndarray) -> List[VadEvent]:
        events: List[VadEvent] = []
        self._buf = np.concatenate([self._buf, pcm])
        FRAME = self.FRAME_SAMPLES
        while len(self._buf) >= FRAME:
            frame = self._buf[:FRAME]
            self._buf = self._buf[FRAME:]
            t = torch.from_numpy(frame.astype(np.float32) / 32768.0)
            prob = float(self.model(t, 16000))
            voiced = prob >= self.threshold
            if voiced:
                self.speech_run += 1
                self.silence_run = 0
                if not self.in_speech and self.speech_run >= self.min_speech_frames:
                    self.in_speech = True
                    events.append(VadEvent("speech_start", self._now_ms()))
            else:
                self.silence_run += 1
                self.speech_run = 0
                if self.in_speech and self.silence_run >= self.min_silence_frames:
                    self.in_speech = False
                    events.append(VadEvent("speech_end", self._now_ms()))
        return events
