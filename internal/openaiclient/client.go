// Package openaiclient is a thin streaming wrapper around the OpenAI chat
// completions API for our voice agent. Hand-rolled SSE because we want
// minimal dependencies and full control over timing.
package openaiclient

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/tarungopal/livetalk/internal/tools"
)

type Config struct {
	APIKey, BaseURL, Model string
}

type Client struct {
	cfg  Config
	http *http.Client
}

func New(c Config) *Client {
	if c.BaseURL == "" {
		c.BaseURL = "https://api.openai.com"
	}
	if c.Model == "" {
		c.Model = "gpt-4o"
	}
	return &Client{cfg: c, http: &http.Client{}}
}

type Message struct {
	Role       string     `json:"role"`
	Content    string     `json:"content,omitempty"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
	Name       string     `json:"name,omitempty"`
}

type ToolCall struct {
	ID       string       `json:"id"`
	Type     string       `json:"type"`
	Function ToolCallFunc `json:"function"`
}

type ToolCallFunc struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type TokenEvent struct {
	Text     string
	ToolCall *ToolCall
	Done     bool
}

type chatReq struct {
	Model    string       `json:"model"`
	Messages []Message    `json:"messages"`
	Tools    []openAITool `json:"tools,omitempty"`
	Stream   bool         `json:"stream"`
}

type openAITool struct {
	Type     string           `json:"type"`
	Function tools.Definition `json:"function"`
}

func (c *Client) Stream(ctx context.Context, msgs []Message, toolDefs []tools.Definition, out chan<- TokenEvent) error {
	body := chatReq{Model: c.cfg.Model, Messages: msgs, Stream: true}
	for _, d := range toolDefs {
		body.Tools = append(body.Tools, openAITool{Type: "function", Function: d})
	}
	buf, _ := json.Marshal(body)
	req, _ := http.NewRequestWithContext(ctx, "POST", c.cfg.BaseURL+"/v1/chat/completions", bytes.NewReader(buf))
	req.Header.Set("Authorization", "Bearer "+c.cfg.APIKey)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		b, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("openai status %d: %s", resp.StatusCode, string(b))
	}
	return parseSSE(resp.Body, out)
}

type sseDelta struct {
	Choices []struct {
		Delta struct {
			Content   string     `json:"content"`
			ToolCalls []ToolCall `json:"tool_calls"`
		} `json:"delta"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
}

func parseSSE(r io.Reader, out chan<- TokenEvent) error {
	br := bufio.NewReader(r)
	pending := map[int]*ToolCall{}
	for {
		line, err := br.ReadString('\n')
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if payload == "[DONE]" {
			out <- TokenEvent{Done: true}
			return nil
		}
		var d sseDelta
		if err := json.Unmarshal([]byte(payload), &d); err != nil {
			continue
		}
		for _, ch := range d.Choices {
			if ch.Delta.Content != "" {
				out <- TokenEvent{Text: ch.Delta.Content}
			}
			for i, tc := range ch.Delta.ToolCalls {
				cur, ok := pending[i]
				if !ok {
					cur = &ToolCall{Type: "function"}
					pending[i] = cur
				}
				if tc.ID != "" {
					cur.ID = tc.ID
				}
				if tc.Function.Name != "" {
					cur.Function.Name = tc.Function.Name
				}
				cur.Function.Arguments += tc.Function.Arguments
			}
			if ch.FinishReason != "" {
				for _, tc := range pending {
					out <- TokenEvent{ToolCall: tc}
				}
				out <- TokenEvent{Done: true}
			}
		}
	}
}
