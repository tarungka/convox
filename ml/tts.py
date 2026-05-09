"""Kokoro TTS wrapper. Streams 24kHz int16 PCM frames as the model produces them."""
from __future__ import annotations
from typing import Iterator
import numpy as np
from kokoro import KPipeline


class KokoroTts:
    def __init__(self, lang_code: str = "a"):
        self.pipe = KPipeline(lang_code=lang_code)

    def stream(self, text: str, voice: str = "af_bella", speed: float = 1.0) -> Iterator[np.ndarray]:
        for seg in self.pipe(text, voice=voice, speed=speed):
            audio = seg.audio.detach().cpu().numpy()
            peak = float(np.max(np.abs(audio))) or 1.0
            audio16 = (audio / peak * 28000).astype(np.int16)
            yield audio16
