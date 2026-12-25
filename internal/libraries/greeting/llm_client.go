package greeting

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

const (
	// maxTokens leaves room for MaxRunes characters and stops a rambling model.
	maxTokens = 48
	// maxResponseBytes bounds how much of a completion response is read.
	maxResponseBytes = 64 << 10
)

// LLMClient calls an OpenAI-compatible chat completions endpoint, normally a
// llama.cpp llama-server on the same host.
type LLMClient struct {
	url        string
	model      string
	apiKey     string
	httpClient *http.Client
}

// NewLLMClient builds a client for the server at baseURL. A non-empty apiKey is
// sent as a bearer token.
func NewLLMClient(baseURL, model, apiKey string, timeout time.Duration) *LLMClient {
	return &LLMClient{
		url:        baseURL + "/v1/chat/completions",
		model:      model,
		apiKey:     apiKey,
		httpClient: &http.Client{Timeout: timeout},
	}
}

type completionMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type completionRequest struct {
	Model       string              `json:"model"`
	Messages    []completionMessage `json:"messages"`
	MaxTokens   int                 `json:"max_tokens"`
	Temperature float64             `json:"temperature"`
	Stream      bool                `json:"stream"`
}

type completionResponse struct {
	Choices []struct {
		Message completionMessage `json:"message"`
	} `json:"choices"`
}

// Complete returns the model's raw reply. Errors never include the response
// body, which could echo chat into the logs, or the API key.
func (c *LLMClient) Complete(ctx context.Context, system, user string) (string, error) {
	reply, err := c.complete(ctx, system, user)
	if err != nil {
		return "", c.redact(err)
	}
	return reply, nil
}

// redact removes the API key from an error. net/http and encoding/json quote
// parts of a malformed response, so a server that echoes the key could
// otherwise put it in the logs.
func (c *LLMClient) redact(err error) error {
	if c.apiKey == "" || !strings.Contains(err.Error(), c.apiKey) {
		return err
	}
	// Not wrapped: the original error still holds the key.
	return errors.New(strings.ReplaceAll(err.Error(), c.apiKey, "[redacted]"))
}

func (c *LLMClient) complete(ctx context.Context, system, user string) (string, error) {
	body, err := json.Marshal(completionRequest{
		Model:       c.model,
		Messages:    []completionMessage{{Role: "system", Content: system}, {Role: "user", Content: user}},
		MaxTokens:   maxTokens,
		Temperature: 0.7,
	})
	if err != nil {
		return "", fmt.Errorf("llm: marshal request: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url, bytes.NewReader(body))
	if err != nil {
		return "", fmt.Errorf("llm: build request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if c.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.apiKey)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("llm: request: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("llm: status %d", resp.StatusCode)
	}
	var out completionResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxResponseBytes)).Decode(&out); err != nil {
		return "", fmt.Errorf("llm: decode response: %w", err)
	}
	if len(out.Choices) == 0 {
		return "", errors.New("llm: response has no choices")
	}
	return out.Choices[0].Message.Content, nil
}
