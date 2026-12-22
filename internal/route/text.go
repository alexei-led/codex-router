package route

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/alexei-led/codex-router/internal/classifier"
	"github.com/alexei-led/codex-router/internal/config"
	"github.com/alexei-led/codex-router/internal/policy"
)

// reasonTexts are the reasons that need nothing from their decision. A glyph
// leads each text: ↑ stronger, ↓ cheaper, = stays, … waits, ! fault, ⏵ pin,
// ○ off. The hook and the panel show these strings, so one reason reads the
// same everywhere.
var reasonTexts = map[policy.Reason]string{
	policy.ReasonPinned:           "⏵ pinned this turn",
	policy.ReasonEscalation:       "↑ repeated failure, edit between",
	policy.ReasonHold:             "⏵ holding the escalated tier",
	policy.ReasonNoAdvice:         "! no classifier answer · tier kept",
	policy.ReasonUncertain:        "= classifier unsure · tier kept",
	policy.ReasonSameTier:         "= classifier agrees",
	policy.ReasonUpgrade:          "↑ stronger tier",
	policy.ReasonJump:             "↑ stronger tier",
	policy.ReasonUpgradePending:   "… up waits: needs more support",
	policy.ReasonDowngrade:        "↓ cheaper tier",
	policy.ReasonDowngradeHeld:    "… down waits: same task, no passed check since last switch",
	policy.ReasonDowngradePending: "… down waits: needs more support",
	policy.ReasonPaused:           "‖ routing paused",
	policy.ReasonManual:           "◐ model picked with /model",
	policy.ReasonFit:              "↑ context needs a larger window",
	policy.ReasonOutOfGroup:       "! route outside the group · request kept",
	policy.ReasonPassthrough:      "= request kept",
	policy.ReasonNoClassifier:     "○ classifier off · keeps Codex's model",
	policy.ReasonError:            "! classifier failed · not routed",
	ReasonContinue:                "= same turn",
}

// ReasonText is the words for a reason that needs nothing from its decision.
// A panel uses it for a decision whose engine sent no Why.
func ReasonText(r policy.Reason) (string, bool) {
	t, ok := reasonTexts[r]
	return t, ok
}

// whyText is the one-line reason the TUI and the hook show: the reason's own
// text, with the detail of the decision where the reason has one.
func whyText(d Decision, cfg config.Config, tokens int) string {
	route := d.Route.Model + " · " + string(d.Route.Effort)
	switch d.Reason {
	case ReasonUnavailable:
		return fmt.Sprintf("! preferred %s · %s unavailable; uses %s", d.Preferred.Model, d.Preferred.Effort, route)
	case ReasonAutoHold:
		return "⏵ auto holds route · " + d.AutoHold
	case policy.ReasonHold:
		return fmt.Sprintf("⏵ hold %s after escalation", plural(cfg.Effective(d.RoutingMode).EscalationHoldTurns, "turn", "turns"))
	case policy.ReasonFit:
		return fmt.Sprintf("↑ ~%s tokens need a larger window", kilo(tokens))
	case policy.ReasonOutOfGroup:
		return "! route outside " + d.Original.Model + "'s group · request kept"
	case ReasonActivityUp:
		return "↑ " + string(d.Activity) + " route stronger"
	case ReasonActivityDown:
		return "↓ " + string(d.Activity) + " route cheaper"
	case ReasonActivityPending:
		return "… activity route waits: switch not worth it yet"
	case ReasonObserved:
		return "= tool calls show " + string(d.Activity)
	case ReasonMode:
		return fmt.Sprintf("%s mode route", d.RoutingMode)
	case ReasonModePending:
		return fmt.Sprintf("… %s mode waits: needs more support", d.RoutingMode)
	}
	if t, ok := reasonTexts[d.Reason]; ok {
		return t
	}
	return string(d.Reason)
}

// supportSep separates the fragments of Support, as the line has always
// spelled them.
const supportSep = " · "

// supportParts is the evidence line's fragments: the support of the classifier
// answer this step used, against its bar, and the switch's uncached tokens. A
// fragment may itself hold the separator (a classifier's label can), so a
// reader that shows fragments must not split one apart again.
func supportParts(d Decision, a *classifier.Advice, cfg config.Config, tax int) []string {
	var parts []string
	if a != nil {
		parts = append(parts, adviceSupport(d, a, labelOr(cfg.Classifiers[cfg.Classifier].Label)))
	}
	if d.Reason == policy.ReasonEscalation {
		parts = append(parts, "no classifier needed")
	}
	if tax > 0 {
		parts = append(parts, fmt.Sprintf("switch ≈ %s uncached tokens", kilo(tax)))
	}
	return parts
}

// supportLine is the fragments as Support spells them: one string for the
// readers that show one line, the hook and a client older than SupportParts.
func supportLine(parts []string) string { return strings.Join(parts, supportSep) }

// adviceSupport is the support the policy weighed against its bar, as
// claude-model-router words it: "Jev gave stronger tiers 88% (needs 82%)".
// A tier move weighs the mass above or at and below; an activity move
// weighs the activity's probability. Without a bar it names the answer.
func adviceSupport(d Decision, a *classifier.Advice, name string) string {
	est := d.Estimate
	if est == nil || est.Threshold <= 0 {
		return fmt.Sprintf("%s gave %s %d%%", name, a.Choice, pct(a.Probabilities[a.Choice]))
	}
	var what string
	switch d.Reason {
	case policy.ReasonUpgrade, policy.ReasonJump, policy.ReasonUpgradePending:
		what = "stronger tiers"
	case policy.ReasonDowngrade, policy.ReasonDowngradeHeld, policy.ReasonDowngradePending:
		what = "cheaper tiers"
	case ReasonMode, ReasonModePending:
		what = "the mode's move"
	default:
		what = string(d.Activity)
		if a.Activity != nil {
			what = string(a.Activity.Choice)
		}
	}
	return fmt.Sprintf("%s gave %s %d%% (needs %d%%)", name, what, pct(est.Mass), pct(est.Threshold))
}

func labelOr(label string) string {
	if label == "" {
		return "classifier"
	}
	return label
}

// Thresholds of the cache finding: reuse below lowReusePct after a switch,
// once insightReplies replies give the figure weight (claude-model-router
// INSIGHT_REPLIES).
const (
	insightReplies = 20
	lowReusePct    = 70
)

// worth lists the session facts worth a look, most urgent first. Ported from
// claude-model-router's WORTH A LOOK where its rules map to a Codex session;
// its cost-share rules need per-cell prices and cross-session records.
func worth(s Snapshot) []Finding {
	var out []Finding
	add := func(k FindingKind, format string, args ...any) {
		out = append(out, Finding{Kind: k, Text: fmt.Sprintf(format, args...)})
	}
	if s.StateLost {
		add(FindingState, "state lost: saved pauses and pins unreadable; routing paused until resume")
	}
	if s.ProjectError != "" {
		add(FindingProject, "project file ignored: %s", s.ProjectError)
	}
	name, h := labelOr(s.ClassifierLabel), s.Classifier
	switch {
	case h.PausedUntil.After(s.At):
		add(FindingClassifier, "%s paused until %s: turns go unrouted", name, h.PausedUntil.Format(time.TimeOnly))
	case h.Failures > 0:
		add(FindingClassifier, "%s failed %s in a row: a failed turn goes unrouted", name, plural(h.Failures, "call", "calls"))
	}
	if s.Mode == ModeManual {
		add(FindingManual, "footer picked with /model: routing holds %s until resume", routeName(s.Footer))
	}
	if n := s.Stats.FitHeld; n > 0 {
		add(FindingContext, "context guard kept %s on a larger window", plural(n, "step", "steps"))
	}
	if len(s.Blocked) > 0 {
		add(FindingBlocked, "%s blocked: outside %s's group", strings.Join(s.Blocked, ", "), s.Baseline.Model)
	}
	if st := s.Stats; st.Replies >= insightReplies && st.Switches > 0 && st.CacheReusePct < lowReusePct {
		add(FindingCache, "cache reuse %d%% after %s; switches wrote %s uncached tokens",
			st.CacheReusePct, plural(st.Switches, "switch", "switches"), kilo(st.UncachedSwitchTokens))
	}
	return out
}

func routeName(r config.Route) string {
	if r.Effort == "" {
		return r.Model
	}
	return r.Model + " · " + string(r.Effort)
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

func pct(f float64) int { return int(math.Round(f * 100)) }

func kilo(n int) string {
	if n < 1000 {
		return strconv.Itoa(n)
	}
	return fmt.Sprintf("%dK", int(math.Round(float64(n)/1000)))
}
