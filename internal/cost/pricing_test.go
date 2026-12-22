package cost

import (
	"testing"
	"time"

	"github.com/alexei-led/codex-router/internal/config"
	"github.com/alexei-led/codex-router/internal/responses"
)

func TestUSDUsesConditionalLongContextRates(t *testing.T) {
	price := config.Price{
		Input: 8, CachedInput: 0.4, Output: 40,
		LongContextThreshold: 272_000, LongInput: 16, LongCachedInput: 0.8, LongOutput: 60,
	}
	tests := []struct {
		name  string
		usage responses.Usage
		want  float64
	}{
		{"short boundary", responses.Usage{InputTokens: 272_000, CachedInputTokens: 100_000, OutputTokens: 10_000}, 1.816},
		{"long context reprices whole response", responses.Usage{InputTokens: 272_001, CachedInputTokens: 100_000, OutputTokens: 10_000}, 3.432016},
		{"usage cache is bounded by input", responses.Usage{InputTokens: 100, CachedInputTokens: 200, OutputTokens: 100}, 0.00404},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := USD(price, tt.usage); got != tt.want {
				t.Fatalf("USD() = %g, want %g", got, tt.want)
			}
		})
	}
}

func TestWarmPrefixReadsWithoutChangingCache(t *testing.T) {
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	ledger := NewLedger(Cache{TTL: time.Minute, WarmMargin: time.Second})
	ledger.Observe("thread", "model", responses.Usage{InputTokens: 80_000}, now)
	for _, tc := range []struct {
		name   string
		thread string
		model  string
		at     time.Time
		want   int
		warm   bool
	}{
		{"warm candidate", "thread", "model", now.Add(30 * time.Second), 80_000, true},
		{"wrong model", "thread", "other", now.Add(30 * time.Second), 0, false},
		{"wrong thread", "other", "model", now.Add(30 * time.Second), 0, false},
		{"expired candidate", "thread", "model", now.Add(time.Minute), 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, warm := ledger.WarmPrefix(tc.thread, tc.model, tc.at)
			if got != tc.want || warm != tc.warm {
				t.Fatalf("WarmPrefix() = %d, %t, want %d, %t", got, warm, tc.want, tc.warm)
			}
		})
	}
}

func TestUSDLeavesIncompleteLongPriceUnknown(t *testing.T) {
	price := config.Price{Input: 8, CachedInput: 0.4, Output: 40, LongContextThreshold: 272_000}
	usage := responses.Usage{InputTokens: 272_001, OutputTokens: 1_000}
	if got := USD(price, usage); got != 0 {
		t.Fatalf("USD() = %g for incomplete long-context rates, want unknown zero", got)
	}
}

func TestUSDForTierUsesOnlyConfiguredRates(t *testing.T) {
	price := config.Price{
		Input: 8, CachedInput: 0.4, Output: 40,
		ServiceTiers: map[string]float64{"batch": 0.5, "fast": 2, "priority": 2},
	}
	usage := responses.Usage{InputTokens: 100_000, CachedInputTokens: 20_000, OutputTokens: 2_000}
	for _, tc := range []struct {
		name string
		tier string
		want float64
	}{
		{"standard", "", 0.728},
		{"fast", "fast", 1.456},
		{"OAuth fast alias", "priority", 1.456},
		{"batch", "batch", 0.364},
		{"unknown service tier", "flex", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := USDForTier(price, usage, tc.tier); got != tc.want {
				t.Fatalf("USDForTier() = %g, want %g", got, tc.want)
			}
		})
	}
}

func TestDefaultPricesApplyDocumentedLongContextRates(t *testing.T) {
	prices := config.Default().Prices
	for _, tc := range []struct {
		model string
		want  float64
	}{
		{"gpt-6-luna", 0.0544002},
		{"gpt-6.1-terra", 0.544002},
		{"gpt-6.2-sol", 1.088004},
		{"gpt-6.2-astra", 4.352016},
		{"gpt-6.3-astra", 4.352016},
	} {
		t.Run(tc.model, func(t *testing.T) {
			usage := responses.Usage{InputTokens: 272_001}
			if got := USD(prices[tc.model], usage); got != tc.want {
				t.Fatalf("USD() = %g, want %g", got, tc.want)
			}
		})
	}
}
