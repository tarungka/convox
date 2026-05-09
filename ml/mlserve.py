"""mlserve: gRPC server exposing VAD, STT, TTS for livetalkd."""
import asyncio, logging, signal, os
import numpy as np
import grpc
import mlserve_pb2 as pb
import mlserve_pb2_grpc as pbg

from vad import SileroVad
from stt import WhisperStt
from tts import KokoroTts

log = logging.getLogger("mlserve")


def _bytes_to_pcm16(b: bytes) -> np.ndarray:
    return np.frombuffer(b, dtype=np.int16)


def _pcm16_to_bytes(a: np.ndarray) -> bytes:
    return a.astype(np.int16).tobytes()


class MLServicer(pbg.MLServicer):
    def __init__(self, stt: WhisperStt, tts: KokoroTts):
        self.stt_template = stt
        self.tts = tts

    async def Vad(self, request_iterator, context):
        vad = SileroVad()
        async for chunk in request_iterator:
            events = vad.process(_bytes_to_pcm16(chunk.samples))
            for e in events:
                kind = pb.VadEvent.SPEECH_START if e.kind == "speech_start" else pb.VadEvent.SPEECH_END
                await context.write(pb.VadEvent(kind=kind, timestamp_ms=e.timestamp_ms))

    async def Stt(self, request_iterator, context):
        # Per-call instance, sharing the warm model weights from stt_template.
        local = WhisperStt.__new__(WhisperStt)
        local.model = self.stt_template.model
        local.language = self.stt_template.language
        local.buffer = np.zeros(0, dtype=np.int16)
        async for req in request_iterator:
            kind = req.WhichOneof("payload")
            if kind == "audio":
                local.feed(_bytes_to_pcm16(req.audio.samples))
            elif kind == "control":
                if req.control.kind == pb.SttControl.REQUEST_FINAL:
                    text = local.finalize()
                    await context.write(pb.SttResponse(text=text, is_final=True))
                elif req.control.kind == pb.SttControl.RESET:
                    local.reset()

    async def Tts(self, request, context):
        for chunk in self.tts.stream(request.text, voice=request.voice or "af_bella"):
            if context.cancelled():
                return
            await context.write(pb.PcmChunk(samples=_pcm16_to_bytes(chunk), sample_rate=24000))


async def serve():
    addr = os.environ.get("MLSERVE_ADDR", "[::]:50051")
    log.info("loading models...")
    stt = WhisperStt(model_size="small", device="cuda", compute_type="float16")
    tts = KokoroTts(lang_code="a")
    log.info("models loaded")
    server = grpc.aio.server()
    pbg.add_MLServicer_to_server(MLServicer(stt, tts), server)
    server.add_insecure_port(addr)
    await server.start()
    log.info("mlserve listening on %s", addr)
    stop = asyncio.Event()
    loop = asyncio.get_event_loop()
    for sig in (signal.SIGINT, signal.SIGTERM):
        loop.add_signal_handler(sig, stop.set)
    await stop.wait()
    log.info("stopping...")
    await server.stop(grace=2.0)


if __name__ == "__main__":
    logging.basicConfig(level=logging.INFO,
                        format="%(asctime)s %(name)s %(levelname)s %(message)s")
    asyncio.run(serve())
