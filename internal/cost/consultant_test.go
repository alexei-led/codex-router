package cost

import (
	"testing"

	"github.com/alexei-led/codex-router/internal/config"
)

func TestEstimateConsultantPreview(t *testing.T) {
	price := config.Price{Input: 8, CachedInput: 0.4, Output: 40}
	base := ConsultantPreviewInput{
		WarmCurrent: true, NormalUpgrade: true, Stronger: true, Compatible: true,
		ContextTokens: 200_000, CurrentWarm: 180_000,
		CurrentPrice: price, TargetPrice: price,
		AdviserPrice: config.Price{Input: 2, CachedInput: 0.1, Output: 10},
		PacketChars:  12_000, MaxOutputTokens: 1_500, MaxUSD: 0.3,
	}
	for _, tc := range []struct {
		name   string
		change func(*ConsultantPreviewInput)
		want   bool
	}{
		{name: "warm affordable upgrade", want: true},
		{name: "cold current model", change: func(in *ConsultantPreviewInput) { in.WarmCurrent = false }},
		{name: "manual route", change: func(in *ConsultantPreviewInput) { in.Manual = true }},
		{name: "pinned turn", change: func(in *ConsultantPreviewInput) { in.Pinned = true }},
		{name: "fallback route", change: func(in *ConsultantPreviewInput) { in.Fallback = true }},
		{name: "incompatible target", change: func(in *ConsultantPreviewInput) { in.Compatible = false }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := base
			if tc.change != nil {
				tc.change(&in)
			}
			got := EstimateConsultantPreview(in)
			if got.Eligible != tc.want || got.Reason == "" {
				t.Fatalf("preview = %+v, want eligible=%t and a reason", got, tc.want)
			}
		})
	}
}
