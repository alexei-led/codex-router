package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alexei-led/codex-router/internal/config"
)

func TestConsultCommandUsesOnlyExplicitInputAndSeparateCredential(t *testing.T) {
	var userText string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer adviser-key" {
			t.Errorf("request did not use separate adviser credential")
		}
		var request struct {
			Tools []any `json:"tools"`
			Store bool  `json:"store"`
			Input []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"input"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Errorf("decode consult request: %v", err)
			return
		}
		if len(request.Input) > 1 {
			userText = request.Input[1].Content
		}
		if len(request.Tools) != 0 || request.Store {
			t.Errorf("request was not tool-less and non-storing")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"Inspect the pricing inputs."}]}],"usage":{"input_tokens":90,"output_tokens":12}}`)
	}))
	defer server.Close()
	cfg := config.Default()
	cfg.Consultant = config.ConsultantConfig{
		Enabled: true, Endpoint: server.URL, Model: "adviser", KeyEnv: "ADVISER_KEY",
		MaxUSD: 0.3, InputUSDPerM: 2, OutputUSDPerM: 10,
	}
	encoded, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(configPath, encoded, 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr strings.Builder
	if code := run(context.Background(), []string{"--config", configPath, "consult"}, []string{"ADVISER_KEY=adviser-key"}, strings.NewReader(`{"question":"Review this","evidence":"token=private-token-value123"}`), &stdout, &stderr); code != exitOK {
		t.Fatalf("consult exit = %d, stderr = %s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "untrusted, not attached") || !strings.Contains(stdout.String(), "Inspect the pricing inputs.") {
		t.Fatalf("unexpected advice output: %q", stdout.String())
	}
	if strings.Contains(userText, "private-token-value123") || !strings.Contains(userText, "[REDACTED]") {
		t.Fatalf("credential was not masked from adviser packet: %q", userText)
	}
	if !strings.Contains(stderr.String(), `"status":"advice-ready"`) || !strings.Contains(stderr.String(), `"actualUsd"`) {
		t.Fatalf("receipt is missing outcome and usage: %q", stderr.String())
	}
}

func TestConsultCommandIsDisabledByDefault(t *testing.T) {
	var stdout, stderr strings.Builder
	configPath := filepath.Join(t.TempDir(), "missing-config.json")
	if code := run(context.Background(), []string{"--config", configPath, "consult"}, nil, strings.NewReader(`{"question":"Review this"}`), &stdout, &stderr); code != exitError {
		t.Fatalf("consult exit = %d, want disabled error", code)
	}
	if stdout.Len() != 0 || strings.Contains(stderr.String(), "adviser") {
		t.Fatalf("disabled consult emitted data: stdout=%q stderr=%q", stdout.String(), stderr.String())
	}
}

func TestConsultCommandDoesNotFollowRedirectWithCredential(t *testing.T) {
	calledTarget := false
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calledTarget = true }))
	defer target.Close()
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	defer source.Close()
	cfg := config.Default()
	cfg.Consultant = config.ConsultantConfig{
		Enabled: true, Endpoint: source.URL, Model: "adviser", KeyEnv: "ADVISER_KEY",
		MaxUSD: 1, InputUSDPerM: 1, OutputUSDPerM: 1,
	}
	encoded, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(configPath, encoded, 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr strings.Builder
	code := run(context.Background(), []string{"--config", configPath, "consult"}, []string{"ADVISER_KEY=adviser-key"}, strings.NewReader(`{"question":"Review this"}`), &stdout, &stderr)
	if code != exitError || calledTarget {
		t.Fatalf("consult exit=%d, redirect target called=%t, stderr=%q", code, calledTarget, stderr.String())
	}
}
