package ml

import (
	"context"
	"net"
	"testing"

	pb "github.com/tarungopal/livetalk/internal/mlpb"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"
)

type fakeServer struct {
	pb.UnimplementedMLServer
}

func (f *fakeServer) Tts(req *pb.TtsRequest, stream pb.ML_TtsServer) error {
	frame := &pb.PcmChunk{Samples: []byte("audio"), SampleRate: 24000}
	return stream.Send(frame)
}

func TestTtsRoundTrip(t *testing.T) {
	lis := bufconn.Listen(1024 * 1024)
	srv := grpc.NewServer()
	pb.RegisterMLServer(srv, &fakeServer{})
	go srv.Serve(lis)
	defer srv.Stop()

	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return lis.DialContext(ctx)
		}),
		grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	c := NewWithConn(conn)
	frames, errs := c.Tts(context.Background(), "hello", "af_bella")
	got := <-frames
	if string(got) != "audio" {
		t.Fatalf("got %q", got)
	}
	if err := <-errs; err != nil {
		t.Fatalf("err: %v", err)
	}
}
