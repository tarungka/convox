// Package twilio handles the inbound webhook (TwiML) and the Media Streams
// websocket. Decodes inbound μ-law to 16kHz PCM; encodes outbound 8kHz PCM
// (already-resampled) back to μ-law.
package twilio

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"

	"github.com/gorilla/websocket"
	"github.com/tarungopal/livetalk/internal/audio"
	"github.com/tarungopal/livetalk/internal/eventlog"
	"github.com/tarungopal/livetalk/internal/latency"
)

type Config struct {
	PublicHost string // e.g. https://abc.ngrok.app
}

type Frame struct {
	PCM16k    []int16
	Timestamp uint64
}

type Bridge struct {
	cfg       Config
	upgrader  websocket.Upgrader
	mu        sync.Mutex
	conn      *websocket.Conn
	streamSid string
	inbound   chan Frame
}

func NewBridge(c Config) *Bridge {
	return &Bridge{
		cfg:      c,
		upgrader: websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }},
		inbound:  make(chan Frame, 64),
	}
}

func (b *Bridge) InboundPCM() <-chan Frame { return b.inbound }

func (b *Bridge) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/twiml", b.serveTwiML)
	mux.HandleFunc("/media", b.serveMedia)
	return mux
}

func (b *Bridge) serveTwiML(w http.ResponseWriter, r *http.Request) {
	wsURL := "wss://" + trimScheme(b.cfg.PublicHost) + "/media"
	w.Header().Set("Content-Type", "text/xml")
	fmt.Fprintf(w, `<?xml version="1.0" encoding="UTF-8"?>
<Response>
  <Connect>
    <Stream url="%s" track="inbound_track"/>
  </Connect>
</Response>`, wsURL)
}

func trimScheme(u string) string {
	for _, p := range []string{"https://", "http://"} {
		if strings.HasPrefix(u, p) {
			return u[len(p):]
		}
	}
	return u
}

type incoming struct {
	Event     string    `json:"event"`
	Start     *startMsg `json:"start"`
	Media     *mediaMsg `json:"media"`
	StreamSid string    `json:"streamSid"`
}

type startMsg struct {
	StreamSid string `json:"streamSid"`
	CallSid   string `json:"callSid"`
}

type mediaMsg struct {
	Payload   string `json:"payload"`
	Timestamp string `json:"timestamp"`
	Track     string `json:"track"`
}

func (b *Bridge) serveMedia(w http.ResponseWriter, r *http.Request) {
	c, err := b.upgrader.Upgrade(w, r, nil)
	if err != nil {
		slog.Error("upgrade", "err", err)
		return
	}
	b.mu.Lock()
	b.conn = c
	b.mu.Unlock()
	defer func() {
		b.mu.Lock()
		b.conn = nil
		b.mu.Unlock()
		c.Close()
	}()
	for {
		_, msg, err := c.ReadMessage()
		if err != nil {
			return
		}
		var in incoming
		if err := json.Unmarshal(msg, &in); err != nil {
			continue
		}
		switch in.Event {
		case "start":
			if in.Start != nil {
				b.streamSid = in.Start.StreamSid
				latency.SetCall(in.Start.CallSid)
				eventlog.Log(in.Start.CallSid, "", "call_started",
					map[string]any{"stream_sid": in.Start.StreamSid})
			}
		case "media":
			if in.Media == nil {
				continue
			}
			payload, err := base64.StdEncoding.DecodeString(in.Media.Payload)
			if err != nil {
				continue
			}
			pcm8 := audio.UlawToPcm(payload)
			pcm16 := audio.Resample(pcm8, 8000, 16000)
			ts := uint64(0)
			fmt.Sscanf(in.Media.Timestamp, "%d", &ts)
			b.inbound <- Frame{PCM16k: pcm16, Timestamp: ts}
		case "stop":
			eventlog.Log(latency.CurrentCall(), "", "call_ended", nil)
			return
		}
	}
}

// SendUlaw writes outbound μ-law audio to Twilio. Caller must have already
// resampled to 8kHz and encoded to μ-law.
func (b *Bridge) SendUlaw(ulaw []byte) error {
	b.mu.Lock()
	c := b.conn
	sid := b.streamSid
	b.mu.Unlock()
	if c == nil {
		return fmt.Errorf("no active twilio connection")
	}
	out := map[string]any{
		"event": "media", "streamSid": sid,
		"media": map[string]any{"payload": base64.StdEncoding.EncodeToString(ulaw)},
	}
	return c.WriteJSON(out)
}
