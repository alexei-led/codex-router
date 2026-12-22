package consultant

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

	"github.com/alexei-led/codex-router/internal/config"
)

var (
	ErrDisabled         = errors.New("consultant is disabled")
	ErrQuestionRequired = errors.New("question is required")
	ErrBudget           = errors.New("estimated consultant cost exceeds the configured limit")
	ErrResponse         = errors.New("consultant returned an unusable response")
)

const maxReplyBytes = 128 << 10

// Usage is usage reported by the advice provider, when it supplies usage.
type Usage struct {
	InputTokens  int `json:"inputTokens"`
	OutputTokens int `json:"outputTokens"`
}

// Receipt reports request metadata and cost without advice text.
type Receipt struct {
	Model        string   `json:"model"`
	Status       string   `json:"status"`
	PacketChars  int      `json:"packetChars"`
	EstimatedUSD float64  `json:"estimatedUsd"`
	ActualUSD    *float64 `json:"actualUsd,omitempty"`
	Usage        *Usage   `json:"usage,omitempty"`
	Elapsed      string   `json:"elapsed"`
}

// Client sends one non-streaming Responses API call without tools.
type Client struct {
	cfg    config.ConsultantConfig
	key    string
	client *http.Client
	now    func() time.Time
}

// New builds a client with redirects disabled.
func New(cfg config.ConsultantConfig, key string, client *http.Client, now func() time.Time) (*Client, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if !cfg.Enabled {
		return nil, ErrDisabled
	}
	if cfg.KeyEnv != "" && key == "" {
		return nil, errors.New("consultant credential is unavailable")
	}
	cfg = cfg.Limits()
	if client == nil {
		client = http.DefaultClient
	}
	copy := *client
	copy.Timeout = time.Duration(cfg.TimeoutMs) * time.Millisecond
	copy.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	client = &copy
	if now == nil {
		now = time.Now
	}
	return &Client{cfg: cfg, key: key, client: client, now: now}, nil
}

// Advise sends explicit user material to the configured adviser.
func (c *Client) Advise(ctx context.Context, packet Packet) (string, Receipt, error) {
	text, chars, err := BuildPacket(c.cfg, packet)
	if err != nil {
		return "", Receipt{}, err
	}
	estimate := c.estimate(len(text)+len(instructions)+128, c.cfg.MaxOutputTokens)
	if estimate > c.cfg.MaxUSD {
		return "", Receipt{}, ErrBudget
	}
	payload, err := json.Marshal(map[string]any{
		"model":             c.cfg.Model,
		"store":             false,
		"tools":             []any{},
		"max_output_tokens": c.cfg.MaxOutputTokens,
		"input": []any{
			map[string]any{"role": "developer", "content": instructions},
			map[string]any{"role": "user", "content": text},
		},
	})
	if err != nil {
		return "", Receipt{}, ErrResponse
	}
	requestCtx, cancel := context.WithTimeout(ctx, time.Duration(c.cfg.TimeoutMs)*time.Millisecond)
	defer cancel()
	req, err := http.NewRequestWithContext(requestCtx, http.MethodPost, c.cfg.Endpoint, bytes.NewReader(payload))
	if err != nil {
		return "", Receipt{}, errors.New("consultant endpoint is invalid")
	}
	req.Header.Set("Content-Type", "application/json")
	if c.key != "" {
		req.Header.Set("Authorization", "Bearer "+c.key)
	}
	start := c.now()
	resp, err := c.client.Do(req)
	if err != nil {
		return "", Receipt{}, errors.New("consultant request failed")
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", Receipt{}, fmt.Errorf("consultant request failed with HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxReplyBytes+1))
	elapsed := c.now().Sub(start)
	if err != nil || len(raw) > maxReplyBytes {
		return "", Receipt{}, ErrResponse
	}
	var result response
	if err := json.Unmarshal(raw, &result); err != nil {
		return "", Receipt{}, ErrResponse
	}
	receipt := Receipt{Model: c.cfg.Model, Status: responseStatus(result.Status), PacketChars: chars, EstimatedUSD: estimate, Elapsed: elapsed.Round(time.Millisecond).String()}
	overBudget := false
	if result.Usage.InputTokens > 0 || result.Usage.OutputTokens > 0 {
		usage := Usage{InputTokens: result.Usage.InputTokens, OutputTokens: result.Usage.OutputTokens}
		actual := c.cost(usage.InputTokens, usage.OutputTokens)
		receipt.Usage, receipt.ActualUSD = &usage, &actual
		overBudget = actual > c.cfg.MaxUSD
	}
	if result.Status != "completed" {
		if result.Status == "" {
			receipt.Status = "unknown"
		}
		return "", receipt, ErrResponse
	}
	answer := result.text()
	if strings.TrimSpace(answer) == "" {
		receipt.Status = "empty"
		return "", receipt, ErrResponse
	}
	if overBudget {
		receipt.Status = "over-budget"
	} else {
		receipt.Status = "advice-ready"
	}
	return scrub(answer), receipt, nil
}

func responseStatus(status string) string {
	switch status {
	case "completed":
		return "completed"
	case "incomplete":
		return "incomplete"
	case "failed":
		return "failed"
	default:
		return "unknown"
	}
}

func (c *Client) estimate(inputBytes, outputTokens int) float64 {
	// Treat each UTF-8 byte as a token to bound dense code and non-English text.
	inputTokens := inputBytes
	return c.cost(inputTokens, outputTokens)
}

func (c *Client) cost(inputTokens, outputTokens int) float64 {
	return float64(inputTokens)*c.cfg.InputUSDPerM/1e6 + float64(outputTokens)*c.cfg.OutputUSDPerM/1e6
}

type response struct {
	Output []struct {
		Type    string `json:"type"`
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	} `json:"output"`
	Status string `json:"status"`
	Usage  struct {
		InputTokens  int `json:"input_tokens"`
		OutputTokens int `json:"output_tokens"`
	} `json:"usage"`
}

func (r response) text() string {
	var parts []string
	for _, item := range r.Output {
		if item.Type != "message" {
			continue
		}
		for _, part := range item.Content {
			if part.Type == "output_text" && part.Text != "" {
				parts = append(parts, part.Text)
			}
		}
	}
	return strings.Join(parts, "\n")
}
