package openaiclient

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tarungopal/livetalk/internal/tools"
)

func fakeStream(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(200)
	flusher := w.(http.Flusher)
	chunks := []string{
		`data: {"id":"x","choices":[{"delta":{"content":"Hello"}}]}`,
		`data: {"id":"x","choices":[{"delta":{"content":" there"}}]}`,
		`data: {"id":"x","choices":[{"finish_reason":"stop"}]}`,
		`data: [DONE]`,
	}
	for _, c := range chunks {
		w.Write([]byte(c + "\n\n"))
		flusher.Flush()
	}
}

func TestStreamTokens(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(fakeStream))
	defer srv.Close()
	c := New(Config{APIKey: "test", BaseURL: srv.URL, Model: "gpt-4o"})

	tokens := make(chan TokenEvent, 16)
	err := c.Stream(context.Background(), []Message{{Role: "user", Content: "hi"}}, []tools.Definition{}, tokens)
	if err != nil {
		t.Fatal(err)
	}
	close(tokens)

	var sb strings.Builder
	for tk := range tokens {
		sb.WriteString(tk.Text)
	}
	if got := sb.String(); got != "Hello there" {
		t.Fatalf("got %q want %q", got, "Hello there")
	}
}
