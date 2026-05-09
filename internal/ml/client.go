// Package ml is the gRPC client to the Python mlserve sidecar.
package ml

import (
	"context"
	"io"

	pb "github.com/tarungopal/livetalk/internal/mlpb"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

type Client struct {
	conn *grpc.ClientConn
	api  pb.MLClient
}

func Dial(addr string) (*Client, error) {
	cc, err := grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return nil, err
	}
	return NewWithConn(cc), nil
}

func NewWithConn(cc *grpc.ClientConn) *Client {
	return &Client{conn: cc, api: pb.NewMLClient(cc)}
}

func (c *Client) Close() error { return c.conn.Close() }

// VadStream returns send and receive sides; caller closes send when done.
func (c *Client) VadStream(ctx context.Context) (
	send func([]byte, uint64) error,
	recv <-chan *pb.VadEvent,
	errc <-chan error,
	err error,
) {
	stream, err := c.api.Vad(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	rch := make(chan *pb.VadEvent, 32)
	ech := make(chan error, 1)
	go func() {
		defer close(rch)
		defer close(ech)
		for {
			ev, err := stream.Recv()
			if err == io.EOF {
				return
			}
			if err != nil {
				ech <- err
				return
			}
			rch <- ev
		}
	}()
	send = func(pcm []byte, ts uint64) error {
		return stream.Send(&pb.PcmChunk{Samples: pcm, SampleRate: 16000, TimestampMs: ts})
	}
	return send, rch, ech, nil
}

// SttStream — long-lived bidi for partials and finals.
func (c *Client) SttStream(ctx context.Context) (
	sendAudio func([]byte, uint64) error,
	requestFinal func() error,
	recv <-chan *pb.SttResponse,
	errc <-chan error,
	err error,
) {
	stream, err := c.api.Stt(ctx)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	rch := make(chan *pb.SttResponse, 32)
	ech := make(chan error, 1)
	go func() {
		defer close(rch)
		defer close(ech)
		for {
			r, err := stream.Recv()
			if err == io.EOF {
				return
			}
			if err != nil {
				ech <- err
				return
			}
			rch <- r
		}
	}()
	sendAudio = func(pcm []byte, ts uint64) error {
		return stream.Send(&pb.SttRequest{
			Payload: &pb.SttRequest_Audio{
				Audio: &pb.PcmChunk{Samples: pcm, SampleRate: 16000, TimestampMs: ts},
			},
		})
	}
	requestFinal = func() error {
		return stream.Send(&pb.SttRequest{
			Payload: &pb.SttRequest_Control{
				Control: &pb.SttControl{Kind: pb.SttControl_REQUEST_FINAL},
			},
		})
	}
	return sendAudio, requestFinal, rch, ech, nil
}

// Tts — per-utterance request, server streams 24kHz PCM frames. Cancel by
// cancelling the context.
func (c *Client) Tts(ctx context.Context, text, voice string) (<-chan []byte, <-chan error) {
	frames := make(chan []byte, 32)
	errc := make(chan error, 1)
	go func() {
		defer close(frames)
		defer close(errc)
		stream, err := c.api.Tts(ctx, &pb.TtsRequest{Text: text, Voice: voice})
		if err != nil {
			errc <- err
			return
		}
		for {
			f, err := stream.Recv()
			if err == io.EOF {
				return
			}
			if err != nil {
				errc <- err
				return
			}
			frames <- f.Samples
		}
	}()
	return frames, errc
}
