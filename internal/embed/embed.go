// Package embed is a client for OpenAI-compatible /embeddings endpoints:
// OpenAI, Azure OpenAI, Ollama, llama.cpp server, vLLM, TEI, LiteLLM.
package embed

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// Client embeds texts. QueryPrefix/DocPrefix support models that expect
// instructions such as e5's "query: " / "passage: ".
type Client struct {
	URL         string // base URL, e.g. http://localhost:11434/v1
	Model       string
	APIKey      string // sent as a Bearer token; for Azure set Header instead
	Header      string // optional "Name: value" auth header (e.g. "api-key: …")
	Dimensions  int    // sent when > 0 for models with adjustable output size
	QueryPrefix string
	DocPrefix   string
	Batch       int
	HTTP        *http.Client
}

type request struct {
	Model      string   `json:"model"`
	Input      []string `json:"input"`
	Dimensions int      `json:"dimensions,omitempty"`
}

type response struct {
	Data []struct {
		Index     int       `json:"index"`
		Embedding []float32 `json:"embedding"`
	} `json:"data"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

// Embed implements store.Embedder.
func (c *Client) Embed(ctx context.Context, texts []string, query bool) ([][]float32, error) {
	batch := c.Batch
	if batch <= 0 {
		batch = 64
	}
	prefix := c.DocPrefix
	if query {
		prefix = c.QueryPrefix
	}
	out := make([][]float32, 0, len(texts))
	for i := 0; i < len(texts); i += batch {
		part := texts[i:min(i+batch, len(texts))]
		in := make([]string, len(part))
		for j, t := range part {
			in[j] = prefix + t
		}
		vecs, err := c.call(ctx, in)
		if err != nil {
			return nil, err
		}
		out = append(out, vecs...)
	}
	return out, nil
}

func (c *Client) call(ctx context.Context, input []string) ([][]float32, error) {
	body, _ := json.Marshal(request{Model: c.Model, Input: input, Dimensions: c.Dimensions})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(c.URL, "/")+"/embeddings", bytes.NewReader(body))
	if err != nil {
		return nil, err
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
		hc = &http.Client{Timeout: 60 * time.Second}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("embeddings: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 256<<20))
	if err != nil {
		return nil, err
	}
	var r response
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, fmt.Errorf("embeddings: HTTP %d, unreadable body", resp.StatusCode)
	}
	if r.Error != nil {
		return nil, fmt.Errorf("embeddings: HTTP %d: %s", resp.StatusCode, r.Error.Message)
	}
	if resp.StatusCode/100 != 2 {
		return nil, fmt.Errorf("embeddings: HTTP %d", resp.StatusCode)
	}
	if len(r.Data) != len(input) {
		return nil, fmt.Errorf("embeddings: got %d vectors for %d inputs", len(r.Data), len(input))
	}
	out := make([][]float32, len(input))
	for _, d := range r.Data {
		if d.Index < 0 || d.Index >= len(out) || out[d.Index] != nil {
			return nil, fmt.Errorf("embeddings: bad index %d", d.Index)
		}
		out[d.Index] = d.Embedding
	}
	return out, nil
}
