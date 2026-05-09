"""mlserve: gRPC server exposing VAD, STT, TTS for livetalkd."""
import asyncio, logging, signal, os
from concurrent import futures
import grpc
import mlserve_pb2 as pb
import mlserve_pb2_grpc as pbg

log = logging.getLogger("mlserve")


class MLServicer(pbg.MLServicer):
    async def Vad(self, request_iterator, context):
        raise NotImplementedError

    async def Stt(self, request_iterator, context):
        raise NotImplementedError

    async def Tts(self, request, context):
        raise NotImplementedError


async def serve():
    addr = os.environ.get("MLSERVE_ADDR", "[::]:50051")
    server = grpc.aio.server()
    pbg.add_MLServicer_to_server(MLServicer(), server)
    server.add_insecure_port(addr)
    await server.start()
    log.info("mlserve listening on %s", addr)
    stop = asyncio.Event()
    loop = asyncio.get_event_loop()
    for sig in (signal.SIGINT, signal.SIGTERM):
        loop.add_signal_handler(sig, stop.set)
    await stop.wait()
    await server.stop(grace=2.0)


if __name__ == "__main__":
    logging.basicConfig(level=logging.INFO,
                        format="%(asctime)s %(name)s %(levelname)s %(message)s")
    asyncio.run(serve())
