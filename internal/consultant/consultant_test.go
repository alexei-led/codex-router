package consultant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alexei-led/codex-router/internal/config"
)

func TestBuildPacketMasksCapsAndRequiresQuestion(t *testing.T) {
	cfg := config.ConsultantConfig{MaxPacketChars: 75}
	packet, chars, err := BuildPacket(cfg, Packet{
		Question: "Review this key sk-12345678901234567890",
		Evidence: "token=topsecretvalue123 and safe evidence",
	})
	if err != nil {
		t.Fatal(err)
	}
	if chars > cfg.MaxPacketChars || strings.Contains(packet, "sk-12345678901234567890") || strings.Contains(packet, "topsecretvalue123") {
		t.Fatalf("packet is not safely bounded and masked: chars=%d", chars)
	}
	if !strings.Contains(packet, "Untrusted evidence") {
		t.Fatal("evidence was not labelled untrusted")
	}
	if _, _, err := BuildPacket(cfg, Packet{Evidence: "only evidence"}); !errors.Is(err, ErrQuestionRequired) {
		t.Fatalf("empty question error = %v", err)
	}
}

func TestAdviseSendsToollessBoundedRequestAndReportsUsage(t *testing.T) {
	var got struct {
		Model           string `json:"model"`
		Store           bool   `json:"store"`
		Tools           []any  `json:"tools"`
		MaxOutputTokens int    `json:"max_output_tokens"`
		Input           []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"input"`
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer separate-key" {
			t.Errorf("authorization header was not the configured consultant key")
		}
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Errorf("decode request: %v", err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"Check the cache accounting path."}]}],"usage":{"input_tokens":100,"output_tokens":20}}`))
	}))
	defer server.Close()
	cfg := config.ConsultantConfig{
		Enabled: true, Endpoint: server.URL, Model: "adviser", KeyEnv: "ADVISER_KEY",
		TimeoutMs: 1000, MaxPacketChars: 256, MaxOutputTokens: 200,
		MaxUSD: 1, InputUSDPerM: 1, OutputUSDPerM: 2,
	}
	client, err := New(cfg, "separate-key", server.Client(), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	answer, receipt, err := client.Advise(context.Background(), Packet{Question: "Review the cost estimate", Evidence: "route fixture"})
	if err != nil {
		t.Fatal(err)
	}
	if answer != "Check the cache accounting path." || receipt.Status != "advice-ready" || receipt.Usage == nil || receipt.Usage.InputTokens != 100 {
		t.Fatalf("answer/receipt = %q, %+v", answer, receipt)
	}
	if got.Model != "adviser" || got.Store || len(got.Tools) != 0 || got.MaxOutputTokens != 200 || len(got.Input) != 2 {
		t.Fatalf("request was not tool-less and bounded: %+v", got)
	}
	if !strings.Contains(got.Input[1].Content, "Untrusted evidence") {
		t.Fatal("explicit evidence missing from user request")
	}
}

func TestAdviseRejectsOverBudgetBeforeRequest(t *testing.T) {
	called := false
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true }))
	defer server.Close()
	cfg := config.ConsultantConfig{
		Enabled: true, Endpoint: server.URL, Model: "adviser", TimeoutMs: 1000,
		MaxPacketChars: 256, MaxOutputTokens: 1000, MaxUSD: 0.000001,
		InputUSDPerM: 10, OutputUSDPerM: 10,
	}
	client, err := New(cfg, "", server.Client(), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = client.Advise(context.Background(), Packet{Question: "Review a change"})
	if !errors.Is(err, ErrBudget) || called {
		t.Fatalf("Advise error=%v, request called=%t", err, called)
	}
}

func TestAdviseDoesNotExposeProviderBodyOnFailure(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "private provider diagnostic", http.StatusUnauthorized)
	}))
	defer server.Close()
	cfg := config.ConsultantConfig{
		Enabled: true, Endpoint: server.URL, Model: "adviser", TimeoutMs: 1000,
		MaxPacketChars: 256, MaxOutputTokens: 100, MaxUSD: 1,
		InputUSDPerM: 1, OutputUSDPerM: 1,
	}
	client, err := New(cfg, "", server.Client(), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = client.Advise(context.Background(), Packet{Question: "Review a change"})
	if err == nil || strings.Contains(err.Error(), "private provider diagnostic") {
		t.Fatalf("provider body leaked in error: %v", err)
	}
}

func TestAdviseDoesNotFollowRedirectsToAnotherEndpoint(t *testing.T) {
	calledTarget := false
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calledTarget = true }))
	defer target.Close()
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusFound)
	}))
	defer source.Close()
	cfg := config.ConsultantConfig{
		Enabled: true, Endpoint: source.URL, Model: "adviser", TimeoutMs: 1000,
		MaxPacketChars: 256, MaxOutputTokens: 100, MaxUSD: 1,
		InputUSDPerM: 1, OutputUSDPerM: 1,
	}
	client, err := New(cfg, "secret", source.Client(), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = client.Advise(context.Background(), Packet{Question: "Review a change"})
	if err == nil || calledTarget {
		t.Fatalf("redirect err=%v, target called=%t", err, calledTarget)
	}
}

func TestAdviseRejectsPartialResponsesAndKeepsUsageReceipt(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"status":"incomplete","output":[{"type":"message","content":[{"type":"output_text","text":"partial advice"}]}],"usage":{"input_tokens":100,"output_tokens":20}}`))
	}))
	defer server.Close()
	cfg := config.ConsultantConfig{
		Enabled: true, Endpoint: server.URL, Model: "adviser", TimeoutMs: 1000,
		MaxPacketChars: 256, MaxOutputTokens: 100, MaxUSD: 1,
		InputUSDPerM: 1, OutputUSDPerM: 1,
	}
	client, err := New(cfg, "", server.Client(), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	answer, receipt, err := client.Advise(context.Background(), Packet{Question: "Review a change"})
	if !errors.Is(err, ErrResponse) || answer != "" || receipt.Status != "incomplete" || receipt.Usage == nil {
		t.Fatalf("Advise = %q, %+v, %v", answer, receipt, err)
	}
}
