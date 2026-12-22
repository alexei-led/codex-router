package main

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/alexei-led/codex-router/internal/config"
	"github.com/alexei-led/codex-router/internal/policy"
	"github.com/alexei-led/codex-router/internal/route"
)

func TestReportIsBoundedAndOmitsSessionAndProviderDetails(t *testing.T) {
	now := time.Date(2026, time.December, 22, 10, 0, 0, 0, time.UTC)
	s := route.Snapshot{
		ThreadID:         "private-thread-identifier",
		EnginePreference: route.EngineAuto,
		RoutingMode:      config.ModeBalanced,
		ClassifierMedian: 123 * time.Millisecond,
		Stats: route.Stats{
			Replies:               120,
			CompletedReplies:      118,
			ProviderErrors:        1,
			ClientCanceled:        1,
			MissingCompletion:     2,
			Switches:              6,
			ModelSwitches:         2,
			EffortChanges:         4,
			RoutedPricedReplies:   116,
			BaselinePricedReplies: 112,
			PricedReplies:         110,
			RoutedUSD:             1.23,
			LastSentModel:         "private-model",
			LastSentEffort:        config.EffortHigh,
			LastServedModel:       "private-model",
		},
		Recent: []route.Decision{
			{ThreadID: "private-thread-identifier", Route: config.Route{Model: "private-model"}, Rewritten: true, Reason: policy.ReasonUpgrade},
			{ThreadID: "private-thread-identifier", Original: config.Route{Model: "private-model"}, Why: "private provider error detail", Reason: policy.ReasonError},
		},
	}
	var out bytes.Buffer
	if err := writeReport(&out, summarize(s, now, true)); err != nil {
		t.Fatal(err)
	}
	text := out.String()
	for _, private := range []string{"private-thread-identifier", "private-model", "private provider error detail"} {
		if strings.Contains(text, private) {
			t.Errorf("report includes sensitive field %q: %s", private, text)
		}
	}
	for _, want := range []string{`"engine": "auto"`, `"last_sent_model_alias": "model_1"`, `"last_sent_effort": "high"`, `"replies": 120`, `"model_switches": 2`, `"effort_changes": 4`, `"provider_errors": 1`, `"recent_rewrites": 1`} {
		if !strings.Contains(text, want) {
			t.Errorf("report is missing %s: %s", want, text)
		}
	}
}
