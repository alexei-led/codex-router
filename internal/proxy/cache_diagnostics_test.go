package proxy

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/alexei-led/codex-router/internal/responses"
)

type receiptReceiver chan observation

func (r receiptReceiver) Observe(meta responses.Meta, model string, usage responses.Usage, status int) {
	r <- observation{meta: meta, served: model, usage: usage, status: status}
}

func TestCacheDiagnosticReportsOnlyShapeAndKeepsNativeReasoning(t *testing.T) {
	up := sseUpstream(t, evCompleted)
	decider := &passRecorder{}
	h := startProxy(t, up.url(), func(o *Options) {
		o.CacheDiagnostics = true
		o.Decider = decider
	})
	const prefix = `{"model":"gpt-6-luna","prompt_cache_key":"cache-key-private","reasoning":{"experimental":{"persistent":{"deadline":"24h"}}},"input":[{"type":"message","content":"private-context"}`
	for _, body := range []string{
		prefix + `]}`,
		prefix + `,{"type":"private-tool-type","output":"private-tool-result"}]}`,
	} {
		postResponses(t, h, []byte(body))
		if got := string(up.last(t).body); got != body {
			t.Fatal("a persistent reasoning request changed upstream")
		}
	}
	if decider.decides != 0 || len(decider.passed) != 2 {
		t.Fatalf("persistent requests reached the decider: decides=%d passthrough=%d", decider.decides, len(decider.passed))
	}
	type diagnostic struct {
		Change string `json:"first_changed_field"`
		Kind   string `json:"input_item_type"`
		Prefix int    `json:"common_prefix_items"`
		Cached int    `json:"cached_input_tokens"`
	}
	var reports []diagnostic
	for line := range strings.SplitSeq(h.logs.String(), "\n") {
		if !strings.Contains(line, `"msg":"cache-shape"`) {
			continue
		}
		for _, private := range []string{"private-", "th-1", "turn-1", "gpt-6-luna"} {
			if strings.Contains(line, private) {
				t.Fatalf("cache diagnostic contains private data: %s", line)
			}
		}
		var report diagnostic
		if err := json.Unmarshal([]byte(line), &report); err != nil {
			t.Fatal(err)
		}
		reports = append(reports, report)
	}
	if len(reports) != 2 || reports[0].Change != "first_sample" {
		t.Fatalf("cache diagnostics = %+v, want two observations", reports)
	}
	last := reports[1]
	if last.Change != "input" || last.Kind != "other" || last.Prefix != 1 || last.Cached != wantUsage.CachedInputTokens {
		t.Fatalf("cache diagnostic = %+v, want one shared item and a sanitized change", last)
	}
}

func TestReplyReceiptDistinguishesProviderFailureFromMissingCompletion(t *testing.T) {
	for _, tc := range []struct {
		name    string
		status  int
		stream  string
		outcome responses.Outcome
		retry   int64
	}{
		{"rate limited", http.StatusTooManyRequests, "overloaded", responses.OutcomeProviderError, 3000},
		{"provider failed event", http.StatusOK, "data: {\"type\":\"response.failed\"}\n\n", responses.OutcomeProviderError, 0},
		{"stream ended without completion", http.StatusOK, evCreated, responses.OutcomeMissingCompletion, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			up := newUpstream(t, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Retry-After", "3")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.stream))
			})
			obs := make(receiptReceiver, 2)
			h := startProxy(t, up.url(), func(o *Options) { o.Observer = obs })
			resp, body := postResponses(t, h, requestBody)
			if resp.StatusCode != tc.status || string(body) != tc.stream || up.hits.Load() != 1 {
				t.Fatalf("reply = %d %q, upstream requests = %d", resp.StatusCode, body, up.hits.Load())
			}
			// When upstream supplies Content-Length the client can read all
			// bytes before the proxy records a missing or failed completion.
			select {
			case got := <-obs:
				if got.meta.Receipt == nil || got.meta.Receipt.Outcome != tc.outcome || got.meta.Receipt.RetryAfterMillis != tc.retry {
					t.Fatalf("observation = %+v, want %s (retry %d ms)", got, tc.outcome, tc.retry)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("proxy did not report the terminal outcome")
			}
		})
	}
}
