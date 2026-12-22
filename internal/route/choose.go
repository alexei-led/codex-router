package route

import (
	"cmp"
	"math"
	"slices"

	"github.com/alexei-led/codex-router/internal/classifier"
	"github.com/alexei-led/codex-router/internal/config"
	"github.com/alexei-led/codex-router/internal/cost"
	"github.com/alexei-led/codex-router/internal/facts"
	"github.com/alexei-led/codex-router/internal/policy"
)

// cell is a tier and the activity whose route runs at it, under a routing
// mode, with the policy's reason and next state. Ported from
// claude-model-router lib/route.mjs (routeTurn, decideCell) with taxes in
// uncached tokens.
type cell struct {
	tier               config.Tier
	activity           config.Activity
	mode               config.RoutingMode // the mode the cell's route is aimed with
	reason             policy.Reason
	state              policy.State
	estimate           *policy.Estimate
	advice             *classifier.Advice // the answer this step used, if any
	route              config.Route       // immutable physical pair; empty before resolution
	opsFloor           bool               // apply inherited-floor safety at every candidate tier
	engine             EnginePreference
	tableRoute         config.Route
	autoRoute          config.Route
	autoTarget         config.Route // Table destination deferred by a same-model upgrade
	autoHold           string
	effortControl      bool
	effortBase         config.Route
	autoCacheLoss      int
	autoMoveUSD        *float64
	autoReturnUSD      *float64
	autoEstimateSource string
	consultantPreview  *cost.ConsultantPreview
}

// running is the incumbent cell with its resolved route.
type running struct {
	tier     config.Tier
	activity config.Activity
	mode     config.RoutingMode
	route    config.Route
	floor    config.Activity // accepted semantic preference, separate from physical activity
}

// keepIncumbent also restores projection provenance: a rejected proposal must
// not reinterpret the activity of the physical pair that stayed.
func keepIncumbent(c cell, inc running) cell {
	c.tier, c.activity, c.mode, c.route = inc.tier, inc.activity, inc.mode, inc.route
	c.opsFloor = inc.floor != ""
	if c.opsFloor {
		c.activity = inc.floor
	}
	return c
}

// chooseForEngine shares one classifier answer. On failure Auto searches
// for a strictly stronger recovery independently of Table.
func (e *Engine) chooseForEngine(st *step, inc running, advice *classifier.Advice, midTurn bool) cell {
	table := e.choose(st, inc, advice, midTurn, false)
	if st.engine != EngineAuto && st.engine != EngineShadow && !st.cfg.Consultant.Enabled {
		return table
	}
	// Price the original goal and phase before Table projects them onto an activity.
	proposal := table
	if st.facts.Failure != nil && (st.engine == EngineAuto || st.engine == EngineShadow) {
		proposal = e.choose(st, inc, advice, midTurn, true)
	}
	proposal.advice = advice
	auto, economics := e.autoProposal(st, inc, proposal)
	auto.advice = table.advice
	var consultant *cost.ConsultantPreview
	if st.cfg.Consultant.Enabled && table.route.Model != inc.route.Model {
		consultant = e.consultantPreview(st, inc, proposal, economics)
	}
	tableRoute := table.route
	if tableRoute.Model == "" {
		tableRoute = st.routeIn(table.mode, table.tier, table.activity)
	}
	chosen := table
	switch st.engine {
	case EngineAuto:
		chosen = auto
	case EngineShadow:
		chosen = table
	}
	chosen.engine = st.engine
	chosen.tableRoute = tableRoute
	chosen.autoRoute = auto.route
	chosen.autoHold = auto.autoHold
	chosen.autoCacheLoss = economics.cacheLossTokens
	chosen.autoMoveUSD = economics.moveUSD
	chosen.autoReturnUSD = economics.returnUSD
	chosen.autoEstimateSource = economics.source
	chosen.consultantPreview = consultant
	if st.engine != EngineShadow && st.engine != EngineAuto {
		chosen.autoRoute = config.Route{}
		chosen.autoHold = ""
	}
	return chosen
}

// incumbent is the route in use: aimed with the mode it was chosen under, not
// the thread's mode now, so a mode change waits for a gate.
func (e *Engine) incumbent(st *step) running {
	th := st.th
	r := th.native
	if th.hasSent {
		r = th.sent
	}
	if expiredEffortControl(st) {
		r = th.effortBase
	}
	return running{tier: th.tier, activity: th.activity, mode: th.routeMode, route: r, floor: th.floor}
}

func expiredEffortControl(st *step) bool {
	return st.th.effortTurn != "" && st.th.effortTurn != st.meta.TurnID
}

func consumeEffortControl(st *step) {
	if st.first && st.effortDelta != "" && st.th.effortVersion == st.effortVersion {
		st.th.effortDelta = ""
	}
}

// downAllowed is the gate for a cheaper route on the same task: the dwell has
// passed since the last model change and a check passed since then.
func downAllowed(st *step) bool {
	th := st.th
	return th.requests-th.switchedAt.requests >= st.policy.MinDwellRequests && st.facts.Verified
}

// choose runs the policy for the turn's activity, then, when the tier stays
// but the route would change, a gate: the tier-switch gate when a routing
// mode aimed the target or the incumbent off the configured route, else the
// lateral rule for activities.
func (e *Engine) choose(st *step, inc running, advice *classifier.Advice, midTurn, strict bool) cell {
	cfg, p, th := st.cfg, st.policy, st.th
	raw := advice
	advice = effectiveAdvice(advice, p)
	opsFloor := raw != nil && raw.Activity != nil && raw.Activity.Choice == config.ActivityOps &&
		advice.Activity != nil && (advice.Activity.Choice == config.ActivityDebug || advice.Activity.Choice == config.ActivityCode)
	routeIn := func(mode config.RoutingMode, t config.Tier, a config.Activity) config.Route {
		return st.routeIn(mode, t, st.phaseActivity(mode, t, a, opsFloor))
	}
	down := downAllowed(st)
	act, accepted := chooseActivity(cfg, p, advice, inc, func(t config.Tier, a config.Activity) config.Route { return routeIn(st.routeMode, t, a) }, midTurn, down)
	nominated := false
	if opsFloor && !accepted {
		floor := advice.Activity.Choice
		candidate := routeIn(st.routeMode, inc.tier, floor)
		_, explicit := cfg.Activities[floor][inc.tier]
		explicit = explicit || cfg.ModeActivityDeclared(st.routeMode, inc.tier, floor)
		_, ordered := compareRoutes(cfg, candidate, inc.route)
		switch {
		case candidate == inc.route:
			// Equal physical pairs need no switch, but the preference must
			// follow reasoning/code if a later tier upgrade occurs.
			act = floor
		case explicit && !ordered && policy.SameTask(p, advice, midTurn):
			// Operator-declared phase preference is nomination evidence, not
			// a capability ranking. Lateral and mode gates still decide.
			act, nominated = floor, true
		default:
			// A rejected label must not remap the incumbent through a floor.
			opsFloor = false
		}
	}
	if !accepted && !opsFloor && inc.floor != "" && (advice == nil || policy.SameTask(p, advice, midTurn)) {
		act, opsFloor = inc.floor, true
		if advice != nil && advice.Activity != nil && advice.Activity.Choice == config.ActivityOps &&
			st.routeIn(st.routeMode, inc.tier, config.ActivityOps) == inc.route {
			// An accepted bounded phase supersedes the engineering intent
			// even when both currently resolve to the same physical pair.
			act, opsFloor = config.ActivityOps, false
		}
	}
	routeFor := func(t config.Tier) config.Route { return routeIn(st.routeMode, t, act) }
	var escalate func(config.Tier) (config.Tier, bool)
	// Auto needs a strictly stronger eligible route even when adjacent
	// generic tiers resolve to the same model and effort.
	search := strict || act != ""
	if !search {
		for _, mode := range []config.RoutingMode{st.routeMode, inc.mode} {
			for _, tier := range config.Tiers[max(0, slices.Index(config.Tiers, inc.tier)):] {
				if _, _, ok := cfg.ModeTarget(mode, tier, ""); ok {
					search = true
					break
				}
			}
			if search {
				break
			}
		}
	}
	if search {
		escalate = func(t config.Tier) (config.Tier, bool) {
			for _, up := range config.Tiers[slices.Index(config.Tiers, t)+1:] {
				r := routeFor(up)
				order, ordered := compareRoutes(cfg, r, inc.route)
				if strict && (!ordered || !e.fits(st, r)) {
					continue
				}
				if order > 0 || (!ordered && r != inc.route) {
					return up, true
				}
			}
			return "", false
		}
	}
	// Logical high cannot tier-escalate. Escape a weaker physical target to
	// balanced high only when that pair is eligible and strictly stronger.
	recovery := routeIn(config.ModeBalanced, config.TierHigh, act)
	physical := (st.routeMode == config.ModeCost || strict) && inc.tier == config.TierHigh &&
		recovery.Model != inc.route.Model && e.fits(st, recovery)
	if o, ordered := compareRoutes(cfg, recovery, inc.route); !ordered || o <= 0 {
		physical = false
	}
	if physical {
		escalate = func(config.Tier) (config.Tier, bool) { return config.TierHigh, true }
	}
	signature := ""
	if st.facts.Failure != nil {
		signature = st.facts.Failure.Signature
	}
	in := policy.Input{
		Policy: p, Baseline: cfg.Baseline, Incumbent: inc.tier, Advice: advice,
		FailureSignature: signature, MidTurn: midTurn, DownAllowed: down, Fresh: !th.measured, State: th.state,
		TaxTokens: func(t config.Tier) int { return e.ledger.SwitchTax(th.id, routeFor(t).Model, st.tokens, st.now) },
		Escalate:  escalate,
	}
	r := policy.Decide(in)
	c := cell{tier: r.Tier, activity: act, mode: st.routeMode, reason: r.Reason, state: r.State, estimate: r.Estimate, advice: advice, opsFloor: opsFloor}
	to := routeFor(r.Tier)
	c.route = to
	if physical && r.Reason == policy.ReasonEscalation {
		c.mode, c.route = config.ModeBalanced, recovery
		return c
	}
	if r.Tier != inc.tier || to == inc.route {
		return c
	}
	// A move is the mode's when its target or the incumbent sits off the
	// configured route, so a move back to balanced passes the gate too.
	base := routeIn(config.ModeBalanced, r.Tier, act)
	if to != base || inc.route != st.routeIn(config.ModeBalanced, inc.tier, inc.activity) {
		// A new phase-derived pair needs its own evidence even if the label
		// stayed the same. Existing floor intent and pure mode transforms
		// still use their ordinary mode gates.
		phaseChange := opsFloor && inc.floor != act && to != st.routeIn(st.routeMode, r.Tier, inc.activity)
		if nominated || phaseChange {
			move, reason, est := e.lateral(st, inc.route, to, advice.Activity.Probabilities[act], r.Reason == policy.ReasonHold)
			if !move {
				c = keepIncumbent(c, inc)
				c.reason, c.estimate = reason, est
				return c
			}
		}
		o, ok := modeOrder(cfg, to, inc.route)
		tax := e.ledger.SwitchTax(th.id, to.Model, st.tokens, st.now)
		move, reason, est := policy.Lateral(in, r, tax, ok && o < 0)
		switch {
		case move:
			reason = ReasonMode
		case reason == policy.ReasonUpgradePending || reason == policy.ReasonDowngradePending:
			reason = ReasonModePending
		}
		if move {
			c.reason, c.estimate = reason, est
			return c
		}
		// While the mode's move waits, the balanced pair still moves by
		// today's activity rule toward the mode's side, so quality never runs
		// weaker than balanced, nor cost stronger. Nothing else moves before
		// the gate: not quality down, not cost up, not a return to balanced.
		ob, okb := modeOrder(cfg, base, inc.route)
		toward := (st.routeMode == config.ModeQuality && ob > 0) || (st.routeMode == config.ModeCost && ob < 0)
		if ok && okb && toward && (ob > 0) == (o > 0) && !th.recovering {
			c.mode, c.route = config.ModeBalanced, base
			return e.activityMove(st, c, inc, base, act, advice, r.Reason == policy.ReasonHold)
		}
		c = keepIncumbent(c, inc)
		c.reason, c.estimate = reason, est
		return c
	}
	return e.activityMove(st, c, inc, to, act, advice, r.Reason == policy.ReasonHold)
}

// effectiveAdvice selects a phase-appropriate preference without changing the
// durable goal. Uncertain ops advice preserves a continuation's activity and
// uses the generic baseline on a fresh task; it cannot authorize a discount.
func effectiveAdvice(a *classifier.Advice, p config.Policy) *classifier.Advice {
	if a == nil || a.Activity == nil || !slices.Contains(config.Activities, a.Activity.Choice) {
		return a
	}
	goal := a.Activity.Choice
	act, mass := goal, 0.0
	accepted := false
	if a.Phase != nil {
		goalMass, phaseMass := a.Activity.Probabilities[goal], a.Phase.Probabilities[a.Phase.Choice]
		mass = min(goalMass, phaseMass)
		accepted = mass >= p.ActivityMass && goalMass <= 1 && phaseMass <= 1 &&
			!math.IsNaN(goalMass) && !math.IsNaN(phaseMass)
	}
	if accepted {
		switch a.Phase.Choice {
		case classifier.PhaseVerify, classifier.PhaseExecute:
			act = config.ActivityOps
		case classifier.PhaseReason:
			if goal == config.ActivityOps {
				act = config.ActivityDebug
			}
		case classifier.PhaseProduce:
			if goal == config.ActivityOps {
				act = config.ActivityCode
			}
		default:
			accepted = false
		}
	}
	if goal == config.ActivityOps && !accepted {
		act = config.ActivityUncertain
	}
	if act == goal {
		return a
	}
	copy := *a
	copy.Activity = &classifier.ActivityAdvice{Choice: act, Probabilities: map[config.Activity]float64{act: mass}}
	return &copy
}

// activityMove is today's same-tier rule: c's route to moves on the
// activity's probability mass, or the incumbent's pair stays.
func (e *Engine) activityMove(st *step, c cell, inc running, to config.Route, act config.Activity, advice *classifier.Advice, hold bool) cell {
	mass := 1.0 // returning to the base route needs no evidence
	if act != "" {
		mass = 0
		if advice != nil && advice.Activity != nil {
			mass = advice.Activity.Probabilities[act]
		}
	}
	move, reason, est := e.lateral(st, inc.route, to, mass, hold)
	if !move {
		c = keepIncumbent(c, inc)
	}
	c.reason, c.estimate = reason, est
	return c
}

// observedMove moves a turn up once its tool calls show an activity whose
// route, at the tier the context fits, is stronger than the running one. The
// tools are the evidence, so the move needs no classifier probability. Only
// up. It aims with the mode the running route was aimed with: a mode switched
// mid-turn moves the route only through the gate. Ported from lib/route.mjs
// observedMove.
func (e *Engine) observedMove(st *step, cur cell) cell {
	act := observedActivity(st.facts.Observed)
	// Command use alone does not establish an ops task or bounded phase.
	if act == config.ActivityOps || act == "" || act == cur.activity {
		return cur
	}
	from := cur.route
	if from.Model == "" {
		from = st.routeIn(cur.mode, cur.tier, cur.activity)
	}
	routeFor := func(t config.Tier) config.Route { return st.routeIn(cur.mode, t, act) }
	tier, fits := policy.FitTier(cur.tier, st.tokens, e.window(st, routeFor), st.policy.ContextFill)
	if r := routeFor(cur.tier); e.effortOnly(st, r) {
		tier, fits = cur.tier, true
	}
	if !fits {
		return cur
	}
	to := routeFor(tier)
	if o, ok := compareRoutes(st.cfg, to, from); !ok || o <= 0 {
		return cur
	}
	// Before a measured reply the size is an estimate: a smaller window
	// might overflow.
	if !st.th.measured && smallerWindow(st, to, from) {
		return cur
	}
	move, _, est := e.lateral(st, from, to, 1, false)
	if !move {
		return cur
	}
	cur.tier, cur.activity, cur.reason, cur.estimate, cur.route = tier, act, ReasonObserved, est, to
	cur.opsFloor = false
	return cur
}

func smallerWindow(st *step, a, b config.Route) bool {
	wa, okA := st.cat.Window(a.Model)
	wb, okB := st.cat.Window(b.Model)
	return okA && okB && wa < wb
}

// lateral decides a route change inside one tier. Up (or unordered) on
// evidence: mass must clear the upgrade bar for the switch tax. Down on
// economics: a cheaper route earns no tokens back, so it moves only when the
// switch writes nothing extra, or before the first measured reply. During an
// escalation hold only a stronger route is taken.
func (e *Engine) lateral(st *step, from, to config.Route, mass float64, hold bool) (bool, policy.Reason, *policy.Estimate) {
	o, ok := compareRoutes(st.cfg, to, from)
	stronger := ok && o > 0
	if hold && !stronger {
		return false, policy.ReasonHold, nil
	}
	p := st.policy
	tax := e.ledger.SwitchTax(st.th.id, to.Model, st.tokens, st.now)
	est := &policy.Estimate{TaxTokens: tax, Mass: mass, Streak: 1}
	if ok && o < 0 {
		if tax > 0 && st.th.measured {
			return false, ReasonActivityPending, est
		}
		return true, ReasonActivityDown, est
	}
	est.Threshold = policy.UpgradeBar(p, tax)
	if mass < est.Threshold {
		return false, ReasonActivityPending, est
	}
	return true, ReasonActivityUp, est
}

// chooseActivity is the activity a turn runs with. Without an activity
// answer the incumbent's stays. On a new task the answer applies at
// ActivityMass. On the same task (a review inside a turn, or a continuation
// prompt) a stronger route is taken at once, a cheaper one only at
// DowngradeMass once the dwell and a passed check allow it. The boolean says
// the proposed label was accepted, not merely equal to the incumbent label.
func chooseActivity(cfg config.Config, p config.Policy, a *classifier.Advice, inc running, routeFor func(config.Tier, config.Activity) config.Route, midTurn, down bool) (config.Activity, bool) {
	if a == nil || a.Activity == nil {
		return inc.activity, false
	}
	label := a.Activity.Choice
	if !slices.Contains(config.Activities, label) {
		if policy.SameTask(p, a, midTurn) {
			return inc.activity, false
		}
		return "", false
	}
	mass := a.Activity.Probabilities[label]
	if !policy.SameTask(p, a, midTurn) {
		if mass >= p.ActivityMass {
			return label, true
		}
		return "", false
	}
	o, ok := compareRoutes(cfg, routeFor(inc.tier, label), inc.route)
	if ok && o > 0 {
		return label, true
	}
	if ok && o < 0 && down && mass >= p.DowngradeMass {
		return label, true
	}
	return inc.activity, false
}

// compareRoutes orders two resolved routes by declared capability: 1 when a
// is stronger, -1 when weaker, 0 when equal, false when they do not order.
// Models use the highest tier whose base route runs them; the same model
// orders by effort. Tariffs are economics, not evidence of capability.
func compareRoutes(cfg config.Config, a, b config.Route) (int, bool) {
	if a.Model != b.Model {
		ra, rb := modelRank(cfg, a.Model), modelRank(cfg, b.Model)
		if ra < 0 || rb < 0 || ra == rb {
			return 0, false
		}
		return cmp.Compare(ra, rb), true
	}
	if a.Effort == b.Effort {
		return 0, true
	}
	ia, ib := slices.Index(config.Efforts, a.Effort), slices.Index(config.Efforts, b.Effort)
	if ia < 0 || ib < 0 {
		return 0, false
	}
	return cmp.Compare(ia, ib), true
}

func modelRank(cfg config.Config, model string) int {
	rank := -1
	for i, t := range config.Tiers {
		if cfg.Routes[t].Model == model {
			rank = i
		}
	}
	return rank
}

// resolve fills a route's empty effort with the one Codex sent.
func resolve(r config.Route, sent config.Effort) config.Route {
	if r.Effort == "" {
		r.Effort = sent
	}
	return r
}

// cellForModel is the tier and activity whose route runs r: an exact route
// first, then the model alone; base routes before activity overrides, the
// baseline tier first. Unknown models start on the baseline.
func cellForModel(cfg config.Config, r config.Route) (config.Tier, config.Activity) {
	order := []config.Tier{cfg.Baseline}
	for _, t := range config.Tiers {
		if t != cfg.Baseline {
			order = append(order, t)
		}
	}
	for _, exact := range []bool{true, false} {
		runs := func(c config.Route) bool { return c.Model == r.Model && (!exact || c.Effort == r.Effort) }
		for _, t := range order {
			if runs(cfg.Routes[t]) {
				return t, ""
			}
		}
		for _, t := range order {
			for _, a := range config.Activities {
				if _, ok := cfg.Activities[a][t]; ok && runs(cfg.RouteFor(t, a)) {
					return t, a
				}
			}
		}
	}
	return cfg.Baseline, ""
}

// observedActivity maps the turn's tool calls to the activity they show;
// reads and talk show none that could move a route up.
func observedActivity(o facts.Observed) config.Activity {
	switch o {
	case facts.ObservedCode:
		return config.ActivityCode
	case facts.ObservedDocs:
		return config.ActivityDocs
	case facts.ObservedOps:
		return config.ActivityOps
	}
	return ""
}

// label is the activity a decision shows: the applied one, else the
// classifier's routable answer.
func label(applied config.Activity, a *classifier.Advice) config.Activity {
	if applied != "" {
		return applied
	}
	if a != nil && a.Activity != nil && slices.Contains(config.Activities, a.Activity.Choice) {
		return a.Activity.Choice
	}
	return ""
}
