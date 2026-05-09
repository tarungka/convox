import numpy as np
from tts import KokoroTts

def test_generate_streaming():
    tts = KokoroTts(lang_code="a")
    chunks = []
    for chunk in tts.stream("Hello world.", voice="af_bella"):
        assert chunk.dtype == np.int16
        chunks.append(chunk)
    full = np.concatenate(chunks)
    assert 12000 <= len(full) <= 60000, f"length {len(full)}"

def test_voice_required():
    tts = KokoroTts(lang_code="a")
    chunks = list(tts.stream("Hi.", voice="af_bella"))
    assert len(chunks) > 0
