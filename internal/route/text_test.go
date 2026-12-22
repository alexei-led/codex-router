package route

import (
	"testing"

	"github.com/alexei-led/codex-router/internal/config"
	"github.com/alexei-led/codex-router/internal/policy"
)

func TestWhyTextAddsTheDecisionsDetail(t *testing.T) {
	cfg := config.Default()
	tests := []struct {
		name string
		d    Decision
		want string
	}{
		{"hold names the turns", Decision{Reason: policy.ReasonHold, RoutingMode: config.ModeBalanced}, "⏵ hold 2 turns after escalation"},
		{"fit names the context", Decision{Reason: policy.ReasonFit}, "↑ ~90K tokens need a larger window"},
		{"out of group names the model", Decision{Reason: policy.ReasonOutOfGroup, Original: config.Route{Model: "gpt-6.2-sol"}}, "! route outside gpt-6.2-sol's group · request kept"},
		{"activity up names the activity", Decision{Reason: ReasonActivityUp, Activity: config.ActivityDebug}, "↑ debug route stronger"},
		{"activity down names the activity", Decision{Reason: ReasonActivityDown, Activity: config.ActivityDocs}, "↓ docs route cheaper"},
		{"observed names the activity", Decision{Reason: ReasonObserved, Activity: config.ActivityOps}, "= tool calls show ops"},
		{"mode names the mode", Decision{Reason: ReasonMode, RoutingMode: config.ModeCost}, "cost mode route"},
		{"mode pending names the mode", Decision{Reason: ReasonModePending, RoutingMode: config.ModeQuality}, "… quality mode waits: needs more support"},
		{"unknown code falls back to the code", Decision{Reason: "future-reason"}, "future-reason"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := whyText(tc.d, cfg, 90_000); got != tc.want {
				t.Errorf("whyText = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestSessionStateText(t *testing.T) {
	tests := []struct {
		name string
		s    SessionInfo
		want string
	}{
		{"on", SessionInfo{Mode: ModeOn}, "● on"},
		{"paused by mode", SessionInfo{Mode: ModePaused}, "‖ paused"},
		{"paused by attention", SessionInfo{Mode: ModeOn, Attention: AttentionPaused}, "‖ paused"},
		{"manual", SessionInfo{Mode: ModeManual, Attention: AttentionManual}, "◐ manual"},
		{"escalated keeps the word", SessionInfo{Mode: ModeOn, Tier: config.TierHigh, Attention: AttentionEscalation}, "↑ escalated"},
		{"state lost", SessionInfo{Attention: AttentionStateLost}, "! state lost"},
		{"unknown", SessionInfo{Attention: AttentionUnknown}, "? unknown"},
		{"a future flag is shown as sent", SessionInfo{Attention: "cache-cold"}, "? cache-cold"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.s.StateText(); got != tc.want {
				t.Errorf("StateText() = %q, want %q", got, tc.want)
			}
		})
	}
}
