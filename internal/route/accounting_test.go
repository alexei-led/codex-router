package route

import (
	"testing"
	"time"

	"github.com/alexei-led/codex-router/internal/config"
	"github.com/alexei-led/codex-router/internal/responses"
)

func TestReplyPricesRouteAndBaselineIndependently(t *testing.T) {
	usage := responses.Usage{InputTokens: 10_000, CachedInputTokens: 2_000, OutputTokens: 1_000}
	full := config.Price{Input: 2, CachedInput: 0.1, Output: 10}
	tests := []struct {
		name             string
		prices           map[string]config.Price
		routed, baseline int
		paired           int
		wantRoutedUSD    float64
		wantBaselineUSD  float64
	}{
		{"both priced", map[string]config.Price{"routed": full, "native": full}, 1, 1, 1, 0.0262, 0.0262},
		{"route only", map[string]config.Price{"routed": full}, 1, 0, 0, 0.0262, 0},
		{"baseline only", map[string]config.Price{"native": full}, 0, 1, 0, 0, 0.0262},
		{"neither priced", nil, 0, 0, 0, 0, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tally := newTally()
			tally.reply(Decision{Route: config.Route{Model: "routed", Effort: config.EffortHigh}}, usage, time.Time{}, tt.prices, "native")
			if tally.RoutedPricedReplies != tt.routed || tally.BaselinePricedReplies != tt.baseline || tally.PricedReplies != tt.paired {
				t.Fatalf("price coverage = route %d baseline %d paired %d", tally.RoutedPricedReplies, tally.BaselinePricedReplies, tally.PricedReplies)
			}
			if tally.RoutedUSD != tt.wantRoutedUSD || tally.BaselineUSD != tt.wantBaselineUSD {
				t.Fatalf("USD = route %g baseline %g, want %g/%g", tally.RoutedUSD, tally.BaselineUSD, tt.wantRoutedUSD, tt.wantBaselineUSD)
			}
		})
	}
}

func TestReplySeparatesEffortChangesFromModelSwitches(t *testing.T) {
	tally := newTally()
	prices := map[string]config.Price{}
	at := time.Time{}
	for _, route := range []config.Route{
		{Model: "same", Effort: config.EffortMedium},
		{Model: "same", Effort: config.EffortHigh},
		{Model: "other", Effort: config.EffortHigh},
	} {
		tally.reply(Decision{Route: route}, responses.Usage{InputTokens: 1}, at, prices, "")
	}
	if tally.EffortChanges != 1 || tally.ModelSwitches != 1 {
		t.Fatalf("observed transitions = %d effort, %d model, want 1 each", tally.EffortChanges, tally.ModelSwitches)
	}
}

func TestReplyCountsReturnAfterPhysicalModelDetour(t *testing.T) {
	tally := newTally()
	for _, model := range []string{"a", "b", "b", "a"} {
		tally.reply(Decision{Route: config.Route{Model: model, Effort: config.EffortHigh}}, responses.Usage{InputTokens: 1}, time.Time{}, nil, "")
	}
	if tally.ModelSwitches != 2 || tally.ModelReturns != 1 {
		t.Fatalf("model switches/returns = %d/%d, want 2/1", tally.ModelSwitches, tally.ModelReturns)
	}
}

func TestReplyUsesObservedServiceTierPrice(t *testing.T) {
	tally := newTally()
	price := config.Price{Input: 8, CachedInput: 0.4, Output: 40, ServiceTiers: map[string]float64{"fast": 2}}
	tally.reply(Decision{Route: config.Route{Model: "astra"}}, responses.Usage{InputTokens: 1_000}, time.Time{}, map[string]config.Price{"astra": price}, "", "fast")
	if tally.RoutedPricedReplies != 1 || tally.RoutedUSD != 0.016 || tally.LastServiceTier != "fast" {
		t.Fatalf("fast-tier price/accounting = %d replies, %g USD, tier %q", tally.RoutedPricedReplies, tally.RoutedUSD, tally.LastServiceTier)
	}
}

func TestReplyPricesDatedServedAliasAgainstCanonicalModel(t *testing.T) {
	tally := newTally()
	price := config.Price{Input: 8, CachedInput: 0.4, Output: 40}
	tally.reply(Decision{Route: config.Route{Model: "gpt-6.3-astra-2026-12-22"}}, responses.Usage{InputTokens: 1_000}, time.Time{}, map[string]config.Price{"gpt-6.3-astra": price}, "")
	if tally.RoutedPricedReplies != 1 || tally.RoutedUSD != 0.008 {
		t.Fatalf("dated served model price = %d replies, %g USD", tally.RoutedPricedReplies, tally.RoutedUSD)
	}
}

func TestReplyWithMissingInputUsageRemainsUnpriced(t *testing.T) {
	tally := newTally()
	price := config.Price{Input: 8, CachedInput: 0.4, Output: 40}
	tally.reply(Decision{Route: config.Route{Model: "gpt-6.3-astra"}}, responses.Usage{OutputTokens: 1_000}, time.Time{}, map[string]config.Price{"gpt-6.3-astra": price}, "")
	if tally.UsageUnavailableReplies != 1 || tally.RoutedPricedReplies != 0 || tally.RoutedUSD != 0 {
		t.Fatalf("missing usage accounting = unknown %d, priced %d, USD %g", tally.UsageUnavailableReplies, tally.RoutedPricedReplies, tally.RoutedUSD)
	}
}

func TestObservedReceiptTracksCompletedAndFailedAttempts(t *testing.T) {
	tally := newTally()
	for _, outcome := range []responses.Outcome{
		responses.OutcomeCompleted,
		responses.OutcomeProviderError,
		responses.OutcomeClientCanceled,
		responses.OutcomeUpstreamError,
		responses.OutcomeMissingCompletion,
	} {
		tally.observed(responses.Receipt{
			Sent: config.Route{Model: "gpt-6.2-astra", Effort: config.EffortHigh}, Outcome: outcome,
		}, "gpt-6.2-astra-2026-12-22")
	}
	if tally.CompletedReplies != 1 || tally.ProviderErrors != 1 || tally.ClientCanceled != 1 || tally.UpstreamErrors != 1 || tally.MissingCompletion != 1 {
		t.Fatalf("outcomes = %+v", tally.Stats)
	}
	if tally.LastSentModel != "gpt-6.2-astra" || tally.LastSentEffort != config.EffortHigh || tally.LastServedModel != "gpt-6.2-astra-2026-12-22" {
		t.Fatalf("last sent/served = %q/%q/%q", tally.LastSentModel, tally.LastSentEffort, tally.LastServedModel)
	}
}

func TestCopyDecisionClonesEngineProjections(t *testing.T) {
	movement, returnCost := 0.02, 0.01
	d := Decision{
		TableRoute:    &config.Route{Model: "table"},
		AutoRoute:     &config.Route{Model: "auto"},
		AutoMoveUSD:   &movement,
		AutoReturnUSD: &returnCost,
	}
	copy := copyDecision(d)
	copy.TableRoute.Model = "changed-table"
	copy.AutoRoute.Model = "changed-auto"
	*copy.AutoMoveUSD = 9
	*copy.AutoReturnUSD = 8
	if d.TableRoute.Model != "table" || d.AutoRoute.Model != "auto" || *d.AutoMoveUSD != movement || *d.AutoReturnUSD != returnCost {
		t.Fatalf("copy mutation changed original decision: %+v", d)
	}
}
