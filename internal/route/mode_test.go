package route

import (
	"testing"

	"github.com/alexei-led/codex-router/internal/config"
)

const (
	sol  = "gpt-6.2-sol"
	luna = "gpt-6-luna"
)

func TestTargetGenericLadder(t *testing.T) {
	cfg := legacyConfig()
	all := func(string) []config.Effort { return nil }
	r := func(m string, e config.Effort) config.Route { return config.Route{Model: m, Effort: e} }
	cases := []struct {
		tier     config.Tier
		activity config.Activity
		cost     config.Route
		balanced config.Route
		quality  config.Route
	}{
		{config.TierMicro, "", r(luna, config.EffortMedium), r(luna, config.EffortMedium), r(luna, config.EffortMedium)},
		{config.TierLow, "", r(luna, config.EffortMedium), r(luna, config.EffortHigh), r(luna, config.EffortXHigh)},
		{config.TierMedium, "", r(luna, config.EffortHigh), r(sol, config.EffortMedium), r(sol, config.EffortHigh)},
		{config.TierMedium, config.ActivityDebug, r(luna, config.EffortHigh), r(sol, config.EffortHigh), r(sol, config.EffortXHigh)},
		{config.TierHigh, "", r(sol, config.EffortMedium), r(sol, config.EffortHigh), r(sol, config.EffortXHigh)},
		{config.TierHigh, config.ActivityDebug, r(sol, config.EffortMedium), r(sol, config.EffortHigh), r(sol, config.EffortXHigh)},
	}
	for _, tc := range cases {
		for mode, want := range map[config.RoutingMode]config.Route{
			config.ModeCost: tc.cost, config.ModeBalanced: tc.balanced, config.ModeQuality: tc.quality, "": tc.balanced,
		} {
			if got := target(cfg, mode, tc.tier, tc.activity, config.EffortMedium, all); got != want {
				t.Errorf("%q %s/%s = %+v, want %+v", mode, tc.tier, tc.activity, got, want)
			}
		}
	}
}

func TestExplicitModeTargetsOverrideTransformsAndKeepBalancedPinRoute(t *testing.T) {
	cfg := legacyConfig()
	cfg.Prices = nil
	cost := config.Route{Model: sol, Effort: config.EffortHigh}
	code := config.Route{Effort: config.EffortXHigh}
	cfg.Modes[config.ModeCost] = config.ModeConfig{
		Routes: map[config.Tier]*config.Route{config.TierMedium: &cost},
		Activities: map[config.Activity]map[config.Tier]*config.Route{
			config.ActivityCode: {config.TierMedium: &code},
		},
	}
	all := func(string) []config.Effort { return nil }
	if got := target(cfg, config.ModeCost, config.TierMedium, "", config.EffortMedium, all); got != cost {
		t.Fatalf("explicit cost tier = %+v, want %+v", got, cost)
	}
	wantCode := config.Route{Model: sol, Effort: config.EffortXHigh}
	if got := target(cfg, config.ModeCost, config.TierMedium, config.ActivityCode, config.EffortMedium, all); got != wantCode {
		t.Fatalf("sparse activity target = %+v, want %+v", got, wantCode)
	}
	balanced := target(cfg, config.ModeBalanced, config.TierMedium, "", config.EffortMedium, all)
	if want := (config.Route{Model: sol, Effort: config.EffortMedium}); balanced != want {
		t.Fatalf("balanced pin route = %+v, want %+v", balanced, want)
	}
}

func TestTargetLevelsAndPrices(t *testing.T) {
	only := func(m string, efforts ...config.Effort) func(string) []config.Effort {
		return func(model string) []config.Effort {
			if model == m {
				return efforts
			}
			return nil
		}
	}
	unpriced := legacyConfig()
	unpriced.Prices = nil
	sameModel := legacyConfig()
	sameModel.Routes[config.TierLow] = config.Route{Model: sol, Effort: config.EffortLow}
	emptyEffort := legacyConfig()
	emptyEffort.Routes[config.TierMedium] = config.Route{Model: sol}
	emptyUnpriced := emptyEffort
	emptyUnpriced.Prices = nil
	pricierBelow := legacyConfig()
	pricierBelow.Prices[luna] = config.Price{Input: 3, Output: 1}
	cases := []struct {
		name   string
		cfg    config.Config
		mode   config.RoutingMode
		tier   config.Tier
		sent   config.Effort
		levels func(string) []config.Effort
		want   config.Route
	}{
		{"quality without xhigh moves up a tier", legacyConfig(), config.ModeQuality, config.TierLow, "", only(luna, config.EffortLow, config.EffortMedium, config.EffortHigh), config.Route{Model: sol, Effort: config.EffortMedium}},
		{"quality without xhigh at high stays", legacyConfig(), config.ModeQuality, config.TierHigh, "", only(sol, config.EffortMedium, config.EffortHigh), config.Route{Model: sol, Effort: config.EffortHigh}},
		{"quality skips an unsupported level upward", legacyConfig(), config.ModeQuality, config.TierMedium, "", only(sol, config.EffortMedium, config.EffortXHigh), config.Route{Model: sol, Effort: config.EffortXHigh}},
		{"cost projects onto the current level: no move", legacyConfig(), config.ModeCost, config.TierHigh, "", only(sol, config.EffortLow, config.EffortHigh), config.Route{Model: sol, Effort: config.EffortHigh}},
		{"cost never raises effort", legacyConfig(), config.ModeCost, config.TierHigh, "", only(sol, config.EffortLow, config.EffortXHigh), config.Route{Model: sol, Effort: config.EffortHigh}},
		{"cost falls to the highest lower level", legacyConfig(), config.ModeCost, config.TierHigh, "", only(sol, config.EffortLow), config.Route{Model: sol, Effort: config.EffortLow}},
		{"cost at low effort stays: the floor", sameModel, config.ModeCost, config.TierLow, "", nil, config.Route{Model: sol, Effort: config.EffortLow}},
		{"cost never lands on micro", sameModel, config.ModeCost, config.TierMedium, "", nil, config.Route{Model: sol, Effort: config.EffortLow}},
		{"unpriced models use the effort lever", unpriced, config.ModeCost, config.TierMedium, "", nil, config.Route{Model: sol, Effort: config.EffortLow}},
		{"a pricier lower model uses the effort lever", pricierBelow, config.ModeCost, config.TierMedium, "", nil, config.Route{Model: sol, Effort: config.EffortLow}},
		{"an empty effort gets no effort lever in quality", emptyEffort, config.ModeQuality, config.TierMedium, config.EffortLow, nil, config.Route{Model: sol, Effort: config.EffortHigh}},
		{"an empty effort ignores a sent effort the router wrote", emptyEffort, config.ModeQuality, config.TierMedium, config.EffortHigh, nil, config.Route{Model: sol, Effort: config.EffortHigh}},
		{"an empty effort above the next tier's stays in quality", emptyEffort, config.ModeQuality, config.TierMedium, config.EffortXHigh, nil, config.Route{Model: sol, Effort: config.EffortXHigh}},
		{"an empty effort keeps the model lever in cost", emptyEffort, config.ModeCost, config.TierMedium, config.EffortHigh, nil, config.Route{Model: luna, Effort: config.EffortHigh}},
		{"an empty effort in cost without the model lever keeps the pair", emptyUnpriced, config.ModeCost, config.TierMedium, config.EffortHigh, nil, config.Route{Model: sol, Effort: config.EffortHigh}},
		{"an effort off the ladder in cost keeps the pair", emptyUnpriced, config.ModeCost, config.TierMedium, "ultra", nil, config.Route{Model: sol, Effort: "ultra"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			levels := tc.levels
			if levels == nil {
				levels = func(string) []config.Effort { return nil }
			}
			if got := target(tc.cfg, tc.mode, tc.tier, "", tc.sent, levels); got != tc.want {
				t.Errorf("target = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestTargetDoesNotCompound(t *testing.T) {
	noEfforts := legacyConfig()
	for tier, r := range noEfforts.Routes {
		noEfforts.Routes[tier] = config.Route{Model: r.Model}
	}
	all := func(string) []config.Effort { return nil }
	for name, cfg := range map[string]config.Config{"defaults": legacyConfig(), "no efforts": noEfforts} {
		for _, mode := range config.RoutingModes {
			for _, tier := range config.Tiers {
				for _, sent := range config.Efforts {
					first := target(cfg, mode, tier, "", sent, all)
					// The settings writer mirrors the route into Codex, so
					// the next request sends the routed effort.
					if again := target(cfg, mode, tier, "", first.Effort, all); again != first {
						t.Errorf("%s %s %s sent %s: %+v, then %+v", name, mode, tier, sent, first, again)
					}
				}
			}
		}
	}
}

func TestQualityDoesNotImplicitlyProjectToMax(t *testing.T) {
	cfg := legacyConfig()
	cfg.Routes[config.TierLow] = config.Route{Model: luna, Effort: config.EffortXHigh}
	for _, levels := range [][]config.Effort{nil, {config.EffortHigh, config.EffortXHigh, config.EffortMax}} {
		got := target(cfg, config.ModeQuality, config.TierLow, "", "", func(string) []config.Effort { return levels })
		if want := cfg.Routes[config.TierMedium]; got != want {
			t.Errorf("quality with levels %v = %v, want %v", levels, got, want)
		}
	}
}
