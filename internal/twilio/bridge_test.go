package twilio

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestTwiMLEndpoint(t *testing.T) {
	b := NewBridge(Config{PublicHost: "https://example.test"})
	srv := httptest.NewServer(b.Handler())
	defer srv.Close()

	resp, err := http.Post(srv.URL+"/twiml", "application/x-www-form-urlencoded", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	buf := make([]byte, 1024)
	n, _ := resp.Body.Read(buf)
	body := string(buf[:n])
	if !strings.Contains(body, `<Stream`) {
		t.Fatalf("missing <Stream> in TwiML: %s", body)
	}
}

func TestMediaStreamRoundTrip(t *testing.T) {
	b := NewBridge(Config{PublicHost: "https://example.test"})
	srv := httptest.NewServer(b.Handler())
	defer srv.Close()

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/media"
	c, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 1*time.Second)
	defer cancel()

	c.WriteJSON(map[string]any{"event": "connected", "protocol": "Call", "version": "1.0.0"})
	c.WriteJSON(map[string]any{"event": "start", "start": map[string]any{
		"streamSid": "MZ1", "callSid": "CA1",
		"mediaFormat": map[string]any{"encoding": "audio/x-mulaw", "sampleRate": 8000, "channels": 1},
	}})
	payload := base64.StdEncoding.EncodeToString([]byte{0xff, 0xff, 0xff})
	c.WriteJSON(map[string]any{"event": "media", "streamSid": "MZ1", "media": map[string]any{
		"payload": payload, "track": "inbound", "chunk": "1", "timestamp": "0",
	}})

	select {
	case f := <-b.InboundPCM():
		if len(f.PCM16k) == 0 {
			t.Fatal("empty pcm")
		}
	case <-ctx.Done():
		t.Fatal("did not receive frame")
	}

	go b.SendUlaw([]byte{0x7f, 0x7f})
	_, msg, err := c.ReadMessage()
	if err != nil {
		t.Fatal(err)
	}
	var ev struct {
		Event string `json:"event"`
		Media struct{ Payload string }
	}
	json.Unmarshal(msg, &ev)
	if ev.Event != "media" || ev.Media.Payload == "" {
		t.Fatalf("unexpected outbound: %s", string(msg))
	}
}
