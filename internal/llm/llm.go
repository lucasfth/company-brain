// Package llm is a minimal client for OpenAI-compatible chat completion
// endpoints: OpenAI, Azure OpenAI, Ollama, llama.cpp server, vLLM, LiteLLM.
package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// Client calls POST {URL}/chat/completions.
type Client struct {
	URL    string // base URL, e.g. http://localhost:11434/v1
	Model  string
	APIKey string // sent as a Bearer token; for Azure set Header instead
	Header string // optional "Name: value" auth header
	HTTP   *http.Client
}

type message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type request struct {
	Model       string    `json:"model"`
	Messages    []message `json:"messages"`
	Temperature float64   `json:"temperature"`
	MaxTokens   int       `json:"max_tokens"`
}

type response struct {
	Choices []struct {
		Message message `json:"message"`
	} `json:"choices"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

// Complete returns the assistant's reply to one system and one user message.
func (c *Client) Complete(ctx context.Context, system, user string) (string, error) {
	body, _ := json.Marshal(request{Model: c.Model, Temperature: 0, MaxTokens: 300,
		Messages: []message{{"system", system}, {"user", user}}})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(c.URL, "/")+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.APIKey)
	}
	if name, val, ok := strings.Cut(c.Header, ":"); ok {
		req.Header.Set(strings.TrimSpace(name), strings.TrimSpace(val))
	}
	hc := c.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 120 * time.Second}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return "", fmt.Errorf("llm: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", fmt.Errorf("llm: %w", err)
	}
	var r response
	if err := json.Unmarshal(raw, &r); err != nil {
		return "", fmt.Errorf("llm: status %d, unreadable response", resp.StatusCode)
	}
	if r.Error != nil {
		return "", fmt.Errorf("llm: status %d: %s", resp.StatusCode, r.Error.Message)
	}
	if resp.StatusCode != http.StatusOK || len(r.Choices) == 0 {
		return "", fmt.Errorf("llm: status %d, no answer", resp.StatusCode)
	}
	return r.Choices[0].Message.Content, nil
}

// Completer is anything that can answer like Client.
type Completer interface {
	Complete(ctx context.Context, system, user string) (string, error)
}

// Fallback tries each completer in order until one answers.
type Fallback []Completer

// Complete implements Completer.
func (f Fallback) Complete(ctx context.Context, system, user string) (string, error) {
	var errs []error
	for _, c := range f {
		out, err := c.Complete(ctx, system, user)
		if err == nil {
			return out, nil
		}
		errs = append(errs, err)
		if ctx.Err() != nil {
			break
		}
	}
	return "", errors.Join(errs...)
}
