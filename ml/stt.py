"""faster-whisper streaming-ish wrapper.

Whisper is fundamentally chunk-based — there is no true incremental decoder.
We accumulate audio in a buffer and on `finalize()` transcribe the buffer.
For partial transcripts we periodically transcribe the current buffer with a
faster decoding setting.
"""
from __future__ import annotations
import ctypes
import os
from typing import Optional
import numpy as np


def _preload_cuda_libs() -> None:
    """Preload CUDA 12 libs that ctranslate2 (used by faster-whisper) needs.

    The torch wheel ships cu13 libs, but ctranslate2 4.x links against cu12.
    The nvidia-cublas-cu12 / nvidia-cudnn-cu12 wheels provide the right .so
    files but the dynamic loader can't see them without LD_LIBRARY_PATH set.
    Preloading via ctypes.CDLL bypasses that.
    """
    venv_site = os.path.dirname(os.path.dirname(os.path.dirname(__file__)))
    candidates = [
        ("nvidia/cublas/lib", ["libcublas.so.12", "libcublasLt.so.12"]),
        ("nvidia/cudnn/lib", [
            "libcudnn.so.9",
            "libcudnn_ops.so.9",
            "libcudnn_cnn.so.9",
            "libcudnn_graph.so.9",
        ]),
        ("nvidia/cuda_nvrtc/lib", ["libnvrtc.so.12"]),
    ]
    # Search known site-packages locations.
    import sysconfig
    site_paths = [sysconfig.get_paths().get("purelib", "")]
    for sp in site_paths:
        if not sp:
            continue
        for subdir, libs in candidates:
            base = os.path.join(sp, subdir)
            if not os.path.isdir(base):
                continue
            for lib in libs:
                path = os.path.join(base, lib)
                if os.path.exists(path):
                    try:
                        ctypes.CDLL(path, mode=ctypes.RTLD_GLOBAL)
                    except OSError:
                        pass


_preload_cuda_libs()
from faster_whisper import WhisperModel  # noqa: E402


class WhisperStt:
    def __init__(self, model_size: str = "small",
                 device: str = "cuda",
                 compute_type: str = "float16",
                 language: str = "en"):
        self.model = WhisperModel(model_size, device=device, compute_type=compute_type)
        self.language = language
        self.buffer = np.zeros(0, dtype=np.int16)

    def feed(self, pcm16: np.ndarray) -> None:
        self.buffer = np.concatenate([self.buffer, pcm16])

    def reset(self) -> None:
        self.buffer = np.zeros(0, dtype=np.int16)

    def _transcribe(self, beam_size: int = 1) -> str:
        if len(self.buffer) == 0:
            return ""
        audio = self.buffer.astype(np.float32) / 32768.0
        segs, _info = self.model.transcribe(
            audio, beam_size=beam_size, language=self.language,
            vad_filter=False, condition_on_previous_text=False,
        )
        return "".join(s.text for s in segs).strip()

    def partial(self) -> str:
        return self._transcribe(beam_size=1)

    def finalize(self) -> str:
        text = self._transcribe(beam_size=5)
        self.reset()
        return text
