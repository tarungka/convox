// Package integration provides a WAV-replay test harness that drives
// twilio.Bridge as if it were Twilio.
package integration

import (
	"encoding/base64"
	"encoding/binary"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/tarungopal/livetalk/internal/audio"
)

func ConnectMedia(t *testing.T, srv *httptest.Server) *websocket.Conn {
	t.Helper()
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/media"
	c, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	c.WriteJSON(map[string]any{"event": "connected"})
	c.WriteJSON(map[string]any{"event": "start", "start": map[string]any{
		"streamSid": "MZ_TEST", "callSid": "CA_TEST",
	}})
	return c
}

// ReplayWav reads a 16-bit 8kHz mono WAV and sends it as Twilio media events
// at realtime pacing.
func ReplayWav(t *testing.T, c *websocket.Conn, path string) {
	t.Helper()
	pcm := readWav8k(t, path)
	ulaw := audio.PcmToUlaw(pcm)
	const frame = 160 // 20ms @ 8kHz
	tsMs := 0
	for i := 0; i < len(ulaw); i += frame {
		end := i + frame
		if end > len(ulaw) {
			end = len(ulaw)
		}
		payload := base64.StdEncoding.EncodeToString(ulaw[i:end])
		c.WriteJSON(map[string]any{"event": "media", "streamSid": "MZ_TEST", "media": map[string]any{
			"payload": payload, "track": "inbound",
			"chunk": "1", "timestamp": strconv.Itoa(tsMs),
		}})
		tsMs += 20
		time.Sleep(20 * time.Millisecond)
	}
}

func readWav8k(t *testing.T, path string) []int16 {
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(b) < 44 {
		t.Fatal("wav too short")
	}
	data := b[44:]
	pcm := make([]int16, len(data)/2)
	for i := range pcm {
		pcm[i] = int16(binary.LittleEndian.Uint16(data[2*i : 2*i+2]))
	}
	return pcm
}
