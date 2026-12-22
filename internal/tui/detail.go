package tui

import (
	"fmt"
	"slices"
	"strings"

	"github.com/alexei-led/codex-router/internal/route"
)

const (
	contextCells = 10
	// stripSuffixWidth leaves room for `  4 replies per cell` after the strip.
	stripSuffixWidth = 22
)

// chip is the band's state word as a reversed block.
func chip(text string, r role) seg {
	return seg{text: " " + text + " ", role: r, bold: true, reverse: true}
}

// title is the session's name and home, the first line of its detail.
func (c *canvas) title(v view) {
	st := v.fleet
	if st == nil {
		return
	}
	s, ok := st.focused()
	if !ok {
		return
	}
	h, _ := st.homeOf(s.Home)
	left := []seg{bold(strings.TrimPrefix(s.Label, h.home.Name+" · "))}
	right := []seg{dim(h.home.Name + sep + shortID(s.Home))}
	if m := v.snap.RoutingMode; m != "" && !v.loading {
		right = append([]seg{dim(string(m) + " (" + string(v.snap.RoutingModeSource) + ")" + sep)}, right...)
	}
	if !v.disconnected && !v.loading && !v.snap.FooterSynced {
		right = append(right, col(roleWarn, sep+"footer not synced"))
	}
	c.split(left, right)
}

func shortID(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

// detail is the focused session: why it runs the model it runs, and how the
// session is going.
func (c *canvas) detail(v view) {
	c.title(v)
	s := v.snap
	switch {
	case v.loading:
		c.add(dim(" loading the session…"))
		return
	case v.disconnected:
		segs := []seg{col(roleWarn, " ✕ disconnected"), dim(" · retrying")}
		if !s.At.IsZero() {
			segs = append(segs, dim(" · last snapshot "+s.At.Format("15:04:05")))
		}
		c.add(segs...)
	case v.fleet != nil && v.fleet.ended:
		c.add(col(roleWarn, " ■ ended"), dim(" · the session's router exited"))
	}
	c.band(s)
	c.pinRow(s)
	c.candidateRows(s)
	c.effortRow(s)
	c.provenanceRow(s)
	c.sessionRows(s)
	c.contextRows(s)
	c.notes(s)
	c.recent(s)
}

func (c *canvas) provenanceRow(s route.Snapshot) {
	stats := s.Stats
	if stats.LastSentModel == "" && stats.LastServedModel == "" {
		return
	}
	var detail []seg
	if stats.LastSentModel != "" {
		detail = append(detail, plain("sent "+stats.LastSentModel))
		if stats.LastSentEffort != "" {
			detail = append(detail, dim(" · effort sent "+string(stats.LastSentEffort)))
		}
	}
	if stats.LastServedModel != "" {
		role := roleNone
		if stats.LastSentModel != "" && stats.LastSentModel != stats.LastServedModel {
			role = roleWarn
		}
		detail = append(detail, col(role, " · response model "+stats.LastServedModel))
	}
	c.add(append([]seg{kv("Last reply")}, detail...)...)
}

func (c *canvas) candidateRows(s route.Snapshot) {
	if s.Last == nil {
		return
	}
	if s.Last.TableRoute == nil && s.Last.AutoRoute == nil && s.Last.AutoHold == "" &&
		!s.Last.ConsultantEligible && s.Last.ConsultantReason == "" {
		return
	}
	var parts [][]seg
	if s.Last.TableRoute != nil {
		parts = append(parts, []seg{plain("Table "), dim(routeText(*s.Last.TableRoute))})
	}
	if s.Last.AutoRoute != nil {
		parts = append(parts, []seg{plain("Auto "), dim(routeText(*s.Last.AutoRoute))})
	}
	if s.Last.AutoHold != "" {
		parts = append(parts, []seg{col(roleWarn, "held · "+s.Last.AutoHold)})
	}
	if s.Last.AutoCacheLossTokens > 0 {
		parts = append(parts, []seg{dim("estimated cache loss " + fmtTokens(s.Last.AutoCacheLossTokens) + " tokens")})
	}
	if s.Last.AutoMoveUSD != nil {
		parts = append(parts, []seg{dim("move delta " + signedUSD(*s.Last.AutoMoveUSD) + " vs staying")})
	}
	if s.Last.AutoReturnUSD != nil {
		parts = append(parts, []seg{dim("return delta " + signedUSD(*s.Last.AutoReturnUSD))})
	}
	if s.Last.AutoEstimateSource != "" {
		parts = append(parts, []seg{dim("estimate " + s.Last.AutoEstimateSource)})
	}
	if s.Last.ConsultantEligible {
		consult := []seg{plain("consultant preview ")}
		if s.Last.ConsultantTotalUSD != nil {
			consult = append(consult, dim(dollars(*s.Last.ConsultantTotalUSD)))
		}
		if s.Last.ConsultantSwitchIncrementUSD != nil {
			consult = append(consult, dim(" · switch increment "+signedUSD(*s.Last.ConsultantSwitchIncrementUSD)))
		}
		parts = append(parts, consult)
	} else if s.Last.ConsultantReason != "" {
		parts = append(parts, []seg{dim("consultant skipped · " + s.Last.ConsultantReason)})
	}
	c.flow(kv("Compare"), parts...)
}

func (c *canvas) effortRow(s route.Snapshot) {
	c.add(kv("Effort"),
		clickable(plain("[+] up"), action{kind: actEffort, delta: "up"}), plain("  "),
		clickable(plain("[-] down"), action{kind: actEffort, delta: "down"}), plain("  "),
		clickable(dim("[=] cancel"), action{kind: actEffort, delta: "cancel"}),
		dim(" · next turn"))
	if s.PendingEffortDelta != "" {
		c.add(kv("Queued"), plain(s.PendingEffortDelta), dim(" · next turn"))
	}
}

// band is the decision: the state chip, the activity and the route, the
// reason against the edge, then the evidence.
func (c *canvas) band(s route.Snapshot) {
	var chipSeg seg
	var text, right []seg
	var evidence [][]seg
	switch {
	case s.StateLost:
		chipSeg = chip("STATE LOST", roleWarn)
		text = []seg{plain("routing paused until you resume")}
		right = []seg{dim("P resumes the home")}
	case s.Mode == route.ModeManual:
		chipSeg = chip("MANUAL", roleWarn)
		text = []seg{plain("footer picked with /model · routing holds "), bold(routeText(s.Footer))}
		right = []seg{dim("space resumes")}
	case s.Mode == route.ModePaused:
		chipSeg = chip("PAUSED", roleMuted)
		text = []seg{plain("every request goes to " + routeText(s.Baseline) + " unchanged")}
		right = []seg{dim("space resumes")}
	case s.Pin != nil:
		chipSeg = chip(s.Pin.Meter(), tierRole[*s.Pin])
		text = []seg{plain("pinned → "), bold(routeText(s.Routes[*s.Pin]))}
		right = []seg{dim("next turn only")}
	case s.ClassifierOff:
		chipSeg = chip("PINS ONLY", roleWarn)
		text = []seg{plain("requests keep "), bold(routeText(s.Baseline))}
		evidence = [][]seg{{col(roleWarn, "○ "+classifierName(s)+" off")}}
		if s.ClassifierOffReason != "" {
			evidence = append(evidence, []seg{plain(s.ClassifierOffReason)})
		}
		evidence = append(evidence, []seg{dim("pin a tier with p")})
	case s.Last != nil:
		chipSeg, text, right, evidence = c.decision(s, turnDecision(s.Recent, *s.Last))
	default:
		chipSeg = chip("WAITING", roleMuted)
		text = []seg{dim("no routed request yet · baseline " + routeText(s.Baseline))}
	}
	lead := []seg{chipSeg, plain(" ")}
	c.split(append(lead, text...), right)
	if gap := c.width - segsWidth(lead) - segsWidth(text) - segsWidth(right); len(right) > 0 && gap < 1 {
		c.add(append([]seg{plain(strings.Repeat(" ", segsWidth(lead)))}, right...)...)
	}
	if len(evidence) > 0 {
		c.flowWrap(plain(strings.Repeat(" ", segsWidth(lead))), evidence...)
	}
}

// decision draws the engine's last decision: the tier chip, the activity and
// route, the reason, and the classifier's support against its bar.
func (c *canvas) decision(s route.Snapshot, d route.Decision) (seg, []seg, []seg, [][]seg) {
	kept := slices.Contains(keptReasons, d.Reason)
	chipSeg := chip(d.Tier.Meter(), tierRole[d.Tier])
	if kept {
		chipSeg = chip("KEPT", roleMuted)
	}
	var text []seg
	if a := activityOf(d); a != "" {
		text = append(text, col(roleActivity, a), plain(" → "))
	}
	text = append(text, bold(routeText(d.Route)))
	if kept {
		text = append(text, dim(" · "+whyOf(d)))
		return chipSeg, text, nil, supportSegs(s, d)
	}
	right := []seg{plain(whyOf(d))}
	return chipSeg, text, right, supportSegs(s, d)
}

func activityOf(d route.Decision) string {
	if r := d.Reading; r != nil && r.Activity != "" {
		return string(r.Activity)
	}
	return string(d.Activity)
}

// supportSegs is the evidence line: the classifier's answer for the tier
// against the policy's bar, then the engine's own support text, a fragment at
// a time so the line is punctuated and wrapped here.
func supportSegs(s route.Snapshot, d route.Decision) [][]seg {
	var parts [][]seg
	if r := d.Reading; r != nil {
		if p, ok := r.Tiers[d.Tier]; ok {
			parts = append(parts, []seg{plain(fmt.Sprintf("%s %s %s", classifierName(s), d.Tier.Meter(), percent(p)))})
		}
	}
	if r := d.Reading; r != nil && r.Phase != "" {
		goal, effective := string(r.Activity), string(d.EffectiveActivity)
		if goal == "" {
			goal = "unknown"
		}
		if effective == "" {
			effective = "base"
		}
		parts = append(parts, []seg{plain(fmt.Sprintf("goal %s · phase %s · route activity %s", goal, r.Phase, effective))})
	}
	for _, p := range supportFragments(d) {
		parts = append(parts, []seg{plain(p)})
	}
	return parts
}

// supportFragments is d's evidence as the engine sent it. An engine older than
// SupportParts sends Support alone, and that is one fragment, whole: it may
// hold the separator inside a fragment (a classifier's label can), so it is
// never split here. A fragment wider than the band is wrapped when it is drawn,
// so an older engine's long support still reaches the panel entire.
func supportFragments(d route.Decision) []string {
	if len(d.SupportParts) > 0 {
		return d.SupportParts
	}
	if d.Support != "" {
		return []string{d.Support}
	}
	return nil
}

// pinRow is the tier buttons, low to high. The running tier is marked ▶, the
// pinned one reversed.
func (c *canvas) pinRow(s route.Snapshot) {
	segs := []seg{plain(fmt.Sprintf(" %-*s", labelWidth-2, "Pin"))}
	c.anchors["pin"] = anchor{row: len(c.out), x: segsWidth(segs) + 1}
	// The buttons name their tier while the row fits; a narrow panel keeps the
	// meters so the strongest tier is never cut off.
	names := labelWidth
	for _, t := range tierOrder {
		names += cells(" " + t.Meter() + " " + string(t) + "  ")
	}
	named := names <= c.width
	for _, t := range tierOrder {
		pinned := s.Pin != nil && *s.Pin == t
		running := s.Last != nil && s.Last.Tier == t && s.Mode == route.ModeOn && s.Pin == nil &&
			!s.ClassifierOff && !slices.Contains(keptReasons, s.Last.Reason)
		lead, label := " ", ""
		if running {
			lead = "▶"
		}
		if named {
			label = " " + string(t)
		}
		text := lead + t.Meter() + label + "  "
		b := seg{text: text, role: tierRole[t], reverse: pinned, bold: pinned || running}
		segs = append(segs, clickable(b, action{kind: actPin, tier: t}))
	}
	c.split(segs, []seg{dim("next turn only")})
}

// sessionRows is the session's summary and its strip of routed replies.
func (c *canvas) sessionRows(s route.Snapshot) {
	st := s.Stats
	lead := label("Session")
	if st.Replies == 0 {
		c.add(lead, dim("no routed replies yet"))
		return
	}
	saved := [][]seg{pricingCoverage(st)}
	if pricingComplete(st) {
		saved = savedParts(st, "")
	}
	parts := [][]seg{{plain(plural(st.Replies, "reply", "replies"))}, {plain(plural(st.Switches, "switch", "switches"))}}
	c.flow(lead, append(parts, saved...)...)
	room := c.width - labelWidth - stripSuffixWidth
	cells := st.Strip
	if len(cells) > room {
		cells = cells[len(cells)-room:]
	}
	line := []seg{plain(strings.Repeat(" ", labelWidth))}
	for _, t := range cells {
		line = append(line, col(tierRole[t], t.Bar()))
	}
	if st.RepliesPerCell > 0 {
		unit := "replies"
		if st.RepliesPerCell == 1 {
			unit = "reply"
		}
		line = append(line, dim(fmt.Sprintf("  %d %s per cell", st.RepliesPerCell, unit)))
	}
	c.add(line...)
}

// contextRows are the context window and the cache, side by side when they fit.
func (c *canvas) contextRows(s route.Snapshot) {
	var ctx, cache []seg
	if s.Window <= 0 {
		ctx = []seg{label("Context"), dim("window unknown")}
	} else {
		pct := min(s.ApproxTokens*100/s.Window, 100)
		ctx = []seg{label("Context"), plain(bar(pct, contextCells) + fmt.Sprintf(" %d%%  ", pct)), dim(fmt.Sprintf("%s / %s", fmtTokens(s.ApproxTokens), fmtTokens(s.Window)))}
		if s.Footer.Model != "" {
			ctx = append(ctx, dim(" "+s.Footer.Model))
		}
	}
	st := s.Stats
	switch {
	case st.Replies == 0:
	case st.LastInputTokens <= 0:
		cache = []seg{bold("Cache"), plain(fmt.Sprintf("  %d%% this session", st.CacheReusePct))}
	default:
		cache = []seg{bold("Cache"), plain(fmt.Sprintf("  %d%% last reply", st.LastCachedTokens*100/st.LastInputTokens)), dim(fmt.Sprintf(" · %d%% session", st.CacheReusePct))}
	}
	if cache == nil {
		c.add(ctx...)
		return
	}
	if segsWidth(ctx)+6+segsWidth(cache) <= c.width {
		c.add(append(append(ctx, plain("      ")), cache...)...)
		return
	}
	c.add(ctx...)
	cache[1].text = strings.TrimLeft(cache[1].text, " ")
	c.add(append([]seg{label("Cache")}, cache[1:]...)...)
}

// findingHint names where a finding is changed.
var findingHint = map[route.FindingKind]string{
	route.FindingClassifier: "see Policy",
	route.FindingManual:     "space resumes",
	route.FindingContext:    "see Policy",
	route.FindingBlocked:    "see Policy",
	route.FindingCache:      "see Policy",
	route.FindingState:      "P resumes the home",
}

// notes is what the engine says is worth a look, a line for each finding.
func (c *canvas) notes(s route.Snapshot) {
	for i, f := range s.Worth {
		text := f.Text
		if hint := findingHint[f.Kind]; hint != "" {
			text += sep + hint
		}
		lead := plain(strings.Repeat(" ", labelWidth))
		if i == 0 {
			lead = label("Notes")
		}
		c.wrapped(lead, text, plain(""))
	}
}

// recentShown bounds the Recent block.
const recentShown = 5

// recent lists the last decisions, newest first, so each turn in the strip
// can be traced to its route and reason.
func (c *canvas) recent(s route.Snapshot) {
	for n, g := range recentGroups(s.Recent, recentShown) {
		lead := plain(strings.Repeat(" ", labelWidth))
		if n == 0 {
			lead = label("Recent")
		}
		d := g.decision
		mark := col(tierRole[d.Tier], fmt.Sprintf("%-7s", d.Tier.Meter()))
		if slices.Contains(keptReasons, d.Reason) {
			mark = dim(fmt.Sprintf("%-7s", "kept"))
		}
		segs := []seg{lead, dim(d.At.Format("15:04") + "  "), mark, plain(routeText(d.Route)), dim(sep + whyOf(d))}
		if g.steps > 1 {
			segs = append(segs, dim(fmt.Sprintf(" · +%d steps", g.steps-1)))
		}
		c.add(segs...)
	}
}

// turnDecision is d with the reason, reading and support of its turn's
// first decision when d only carries the turn on (a later step keeps the
// route the turn chose; its own reason says nothing new).
func turnDecision(recent []route.Decision, d route.Decision) route.Decision {
	if d.Reason != route.ReasonContinue {
		return d
	}
	for i := len(recent) - 1; i >= 0; i-- {
		h := recent[i]
		if h.TurnID != d.TurnID || h.Reason == route.ReasonContinue {
			continue
		}
		if h.Route == d.Route {
			d.Reason, d.Why, d.Reading = h.Reason, h.Why, h.Reading
			d.Support, d.SupportParts = h.Support, h.SupportParts
		}
		break
	}
	return d
}

// recentGroup is consecutive decisions of one turn on one route.
type recentGroup struct {
	decision route.Decision
	steps    int
}

// recentGroups folds recent, newest first, into at most n groups: the steps
// of a turn that kept its route are one row with the turn's own reason.
func recentGroups(recent []route.Decision, n int) []recentGroup {
	var out []recentGroup
	for i := len(recent) - 1; i >= 0; i-- {
		d := recent[i]
		if k := len(out) - 1; k >= 0 && d.TurnID != "" && out[k].decision.TurnID == d.TurnID && out[k].decision.Route == d.Route {
			out[k].steps++
			if out[k].decision.Reason == route.ReasonContinue {
				out[k].decision = d
			}
			continue
		}
		if len(out) == n {
			break
		}
		out = append(out, recentGroup{decision: d, steps: 1})
	}
	return out
}
