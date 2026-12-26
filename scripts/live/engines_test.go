//go:build live

package live

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alexei-led/codex-router/internal/catalog"
	"github.com/alexei-led/codex-router/internal/classifier"
	"github.com/alexei-led/codex-router/internal/config"
	"github.com/alexei-led/codex-router/internal/proxy"
	"github.com/alexei-led/codex-router/internal/responses"
	"github.com/alexei-led/codex-router/internal/route"
)

const (
	luna  = "gpt-6-luna"
	terra = "gpt-6.1-terra"
	sol   = "gpt-6.2-sol"
)

// TestCodexEngines uses the installed Codex App Server, a real router proxy
// and synthetic Responses streams. It requires no provider credentials.
func TestCodexEngines(t *testing.T) {
	codex, err := exec.LookPath("codex")
	if err != nil {
		t.Skip("installed Codex CLI is required")
	}
	for _, tc := range []struct {
		engine route.EnginePreference
		want   config.Route
	}{
		{route.EngineTable, config.Route{Model: terra, Effort: config.EffortMedium}},
		{route.EngineShadow, config.Route{Model: terra, Effort: config.EffortMedium}},
		{route.EngineAuto, config.Route{Model: luna, Effort: config.EffortXHigh}},
	} {
		t.Run(string(tc.engine), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			catalog := &catalog.Store{}
			catalog.Set(smokeCatalog(t))
			cfg := config.Default()
			cfg.Baseline = config.TierLow
			cfg.Policy.UpgradeVotes = 1
			asker := &smokeAsker{}
			var logs bytes.Buffer
			log := slog.New(slog.NewTextHandler(&logs, nil))
			defer func() {
				if !t.Failed() && !bytes.Contains(logs.Bytes(), []byte("contextSource=measured-prefix")) {
					t.Error("the second turn did not reuse the measured context prefix")
				}
			}()
			eng := route.New(route.Deps{Config: cfg, Catalog: catalog, Classifier: asker, Logger: log})
			var sentMu sync.Mutex
			var sent []config.Route
			fixture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != "/responses" {
					http.NotFound(w, r)
					return
				}
				meta := responses.ParseMeta(r.Header)
				if responses.Classify(meta) != responses.KindUserStep {
					http.Error(w, "fixture supports main turn requests", http.StatusBadRequest)
					return
				}
				body, err := io.ReadAll(r.Body)
				if err != nil {
					http.Error(w, "fixture could not read request", http.StatusBadRequest)
					return
				}
				request, err := responses.Parse(body)
				if err != nil {
					http.Error(w, "fixture could not decode request", http.StatusBadRequest)
					return
				}
				sentMu.Lock()
				sent = append(sent, config.Route{Model: request.Model, Effort: request.Effort})
				seq := len(sent)
				sentMu.Unlock()
				smokeResponse(w, request.Model, seq)
			}))
			defer fixture.Close()
			srv := proxy.New(proxy.Options{Upstream: fixture.URL, Decider: eng, Observer: eng, Logger: log})
			port, err := srv.Listen()
			if err != nil {
				t.Fatal(err)
			}
			serveCtx, stopProxy := context.WithCancel(ctx)
			served := make(chan error, 1)
			go func() { served <- srv.Serve(serveCtx) }()
			defer func() {
				stopProxy()
				if err := <-served; err != nil {
					t.Error(err)
				}
			}()
			app := startSmokeApp(t, ctx, codex, port)
			var started struct {
				Thread struct{ ID string }
			}
			app.call(t, "thread/start", map[string]any{
				"model": luna, "modelProvider": "fixture", "ephemeral": true, "threadSource": "user",
				"approvalPolicy": "never", "sandbox": "read-only", "cwd": app.dir,
			}, &started)
			app.turn(t, started.Thread.ID, "Synthetic warm-up. Reply with ok.", config.EffortHigh)
			if err := eng.Apply(route.Command{Op: route.OpEngine, Session: started.Thread.ID, Engine: tc.engine}); err != nil {
				t.Fatal(err)
			}
			app.turn(t, started.Thread.ID, "Synthetic follow-up. Reply with ok.", config.EffortHigh)
			sentMu.Lock()
			defer sentMu.Unlock()
			if len(sent) != 2 || sent[0].Model != luna || sent[1] != tc.want || asker.calls.Load() != 2 {
				t.Fatalf("sent %v and classified %d times, want Luna then %v and one vote per turn", sent, asker.calls.Load(), tc.want)
			}
			if tc.engine == route.EngineShadow {
				snap := eng.SnapshotFor(started.Thread.ID)
				if snap.Last == nil || snap.Last.AutoRoute == nil || snap.Last.AutoRoute.Model != luna {
					t.Fatalf("Shadow did not report the Luna alternative: %+v", snap.Last)
				}
			}
			t.Logf("installed Codex routed %s/%s with %d classification calls for two turns", sent[1].Model, sent[1].Effort, asker.calls.Load())
		})
	}
}

type smokeAsker struct{ calls atomic.Int32 }

func (a *smokeAsker) Ask(context.Context, classifier.Input) (classifier.Advice, error) {
	choice := classifier.Choice(config.TierLow)
	if a.calls.Add(1) > 1 {
		choice = classifier.Choice(config.TierMedium)
	}
	return classifier.Advice{Choice: choice, Probabilities: map[classifier.Choice]float64{choice: .9}}, nil
}

func (*smokeAsker) Health() classifier.Health { return classifier.Health{} }

func smokeCatalog(t *testing.T) catalog.Catalog {
	t.Helper()
	models := make([]catalog.Model, 0, 3)
	for _, model := range []string{luna, terra, sol} {
		models = append(models, catalog.Model{
			Slug: model, CompHash: "synthetic", ContextWindow: 272_000, EffectivePercent: 95,
			DefaultEffort: config.EffortHigh, ReasoningLevels: []catalog.ReasoningLevel{
				{Effort: config.EffortMedium}, {Effort: config.EffortHigh}, {Effort: config.EffortXHigh},
			},
		})
	}
	body, err := json.Marshal(map[string]any{"models": models})
	if err != nil {
		t.Fatal(err)
	}
	c, err := catalog.Parse(body)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func smokeResponse(w http.ResponseWriter, model string, seq int) {
	w.Header().Set("Content-Type", "text/event-stream")
	id := fmt.Sprintf("msg_%d", seq)
	item := map[string]any{
		"id": id, "type": "message", "role": "assistant", "status": "completed",
		"content": []any{map[string]any{"type": "output_text", "text": "ok", "annotations": []any{}}},
	}
	response := map[string]any{
		"id": fmt.Sprintf("resp_%d", seq), "object": "response", "created_at": 0, "status": "completed", "model": model,
		"output": []any{item}, "usage": map[string]any{
			"input_tokens": 1200, "output_tokens": 1, "total_tokens": 1201,
			"input_tokens_details":  map[string]int{"cached_tokens": 800},
			"output_tokens_details": map[string]int{"reasoning_tokens": 0},
		},
	}
	for _, event := range []map[string]any{
		{"type": "response.output_item.added", "output_index": 0, "item": item},
		{"type": "response.output_text.delta", "output_index": 0, "content_index": 0, "item_id": id, "delta": "ok"},
		{"type": "response.output_item.done", "output_index": 0, "item": item},
		{"type": "response.completed", "response": response},
	} {
		body, _ := json.Marshal(event)
		_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event["type"], body)
	}
}

type smokeApp struct {
	dir string
	in  *json.Encoder
	out *json.Decoder
	id  int
}

type smokeMessage struct {
	ID     int             `json:"id,omitempty"`
	Method string          `json:"method,omitempty"`
	Params json.RawMessage `json:"params,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  json.RawMessage `json:"error,omitempty"`
}

func startSmokeApp(t *testing.T, ctx context.Context, codex string, port int) *smokeApp {
	t.Helper()
	dir := t.TempDir()
	settings := fmt.Sprintf(`model = %q
model_provider = "fixture"
[analytics]
enabled = false
[model_providers.fixture]
name = "Local fixture"
base_url = "http://127.0.0.1:%d/v1"
wire_api = "responses"
requires_openai_auth = false
supports_websockets = false
request_max_retries = 0
stream_max_retries = 0
`, luna, port)
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(settings), 0o600); err != nil {
		t.Fatal(err)
	}
	procCtx, kill := context.WithCancel(ctx)
	cmd := exec.CommandContext(procCtx, codex, "app-server", "--listen", "stdio://")
	cmd.Dir = dir
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "CODEX_HOME=" + dir, "LANG=en_US.UTF-8"}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		kill()
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		kill()
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		kill()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = in.Close()
		kill()
		_ = cmd.Wait()
		if t.Failed() && stderr.Len() != 0 {
			t.Log(stderr.String())
		}
	})
	app := &smokeApp{dir: dir, in: json.NewEncoder(in), out: json.NewDecoder(out)}
	var version struct{ UserAgent string }
	app.call(t, "initialize", map[string]any{
		"clientInfo":   map[string]string{"name": "router-live", "version": "0.16.0"},
		"capabilities": map[string]bool{"experimentalApi": true},
	}, &version)
	t.Logf("Codex App Server reports %s", version.UserAgent)
	if err := app.in.Encode(smokeMessage{Method: "initialized"}); err != nil {
		t.Fatal(err)
	}
	return app
}

func (a *smokeApp) call(t *testing.T, method string, params any, result any) {
	t.Helper()
	a.id++
	b, err := json.Marshal(params)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.in.Encode(smokeMessage{ID: a.id, Method: method, Params: b}); err != nil {
		t.Fatal(err)
	}
	for {
		var msg smokeMessage
		if err := a.out.Decode(&msg); err != nil {
			t.Fatalf("%s: %v", method, err)
		}
		if msg.ID != a.id || msg.Method != "" {
			continue
		}
		if len(msg.Error) != 0 {
			t.Fatalf("%s: %s", method, msg.Error)
		}
		if result != nil {
			if err := json.Unmarshal(msg.Result, result); err != nil {
				t.Fatal(err)
			}
		}
		return
	}
}

func (a *smokeApp) turn(t *testing.T, thread, prompt string, effort config.Effort) {
	t.Helper()
	a.call(t, "turn/start", map[string]any{
		"threadId": thread, "effort": effort,
		"input": []any{map[string]string{"type": "text", "text": prompt}},
	}, nil)
	for {
		var msg smokeMessage
		if err := a.out.Decode(&msg); err != nil {
			t.Fatal(err)
		}
		if msg.Method != "turn/completed" {
			continue
		}
		var end struct {
			Turn struct{ Status string }
		}
		if err := json.Unmarshal(msg.Params, &end); err != nil || end.Turn.Status != "completed" {
			t.Fatalf("turn did not complete: %s", msg.Params)
		}
		return
	}
}
