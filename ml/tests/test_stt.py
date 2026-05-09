import soundfile as sf
from stt import WhisperStt

def test_transcribes_hello():
    samples, sr = sf.read("tests/fixtures/hello.wav", dtype="int16")
    stt = WhisperStt(model_size="small", device="cuda", compute_type="float16")
    stt.feed(samples)
    text = stt.finalize()
    text_lc = text.lower()
    assert "haircut" in text_lc, f"transcript: {text!r}"
