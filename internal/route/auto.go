package route

import (
	"slices"

	"github.com/alexei-led/codex-router/internal/catalog"
	"github.com/alexei-led/codex-router/internal/classifier"
	"github.com/alexei-led/codex-router/internal/config"
	"github.com/alexei-led/codex-router/internal/cost"
	"github.com/alexei-led/codex-router/internal/policy"
)

func routePointer(route config.Route) *config.Route {
	if route.Model == "" {
		return nil
	}
	copy := route
	return &copy
}

func floatPointer(value float64) *float64 {
	return &value
}

type autoEconomics struct {
	cacheLossTokens int
	moveUSD         *float64
	returnUSD       *float64
	source          string
}

// autoProposal chooses a same-model effort before an ordinary, gated model
// upgrade. The table proposal remains the source of classifier evidence and
// policy state. Auto only changes the resolved physical route after that
// proposal has passed the existing gates.
func (e *Engine) autoProposal(st *step, incumbent running, table cell) (cell, autoEconomics) {
	if table.route.Model == "" {
		return table, autoEconomics{}
	}
	comparison, ordered := compareRoutes(st.cfg, table.route, incumbent.route)
	hard := table.reason == policy.ReasonJump || table.reason == policy.ReasonEscalation || table.reason == ReasonObserved
	if hard && (!ordered || comparison <= 0) {
		return holdAuto(st, table, incumbent, "hard move has no stronger declared destination"), autoEconomics{}
	}
	if table.route.Model == incumbent.route.Model {
		return table, autoEconomics{}
	}
	economics := e.autoEconomics(st, incumbent.route, table.route, table.advice)
	if hard {
		return table, economics
	}
	if ordered && comparison < 0 {
		if cheaperProposal(table.reason) && autoPaysBack(st, table.advice, economics) {
			return table, economics
		}
		return holdAuto(st, table, incumbent, "lower-capability move has no estimated payback"), economics
	}
	if !ordered {
		if cheaperProposal(table.reason) && autoPaysBack(st, table.advice, economics) {
			return table, economics
		}
		return holdAuto(st, table, incumbent, "destination capability is unordered"), economics
	}
	sameMode := table.tier == incumbent.tier && st.routeMode == incumbent.mode
	// A relabel to an equal or weaker destination supplies no new upgrade evidence.
	deferredOrder, comparable := compareRoutes(st.cfg, table.route, st.th.autoTarget)
	if sameMode && (table.reason == ReasonMode || table.reason == ReasonActivityUp) && comparable && deferredOrder <= 0 && e.autoFits(st, incumbent.route) {
		held := holdAuto(st, table, incumbent, "same-tier evidence retains the current route")
		held.state = table.state
		return held, economics
	}
	activityChange := sameMode && table.reason == ReasonMode && table.activity != incumbent.activity
	if table.reason != policy.ReasonUpgrade && table.reason != ReasonActivityUp && !activityChange {
		table.autoHold = "model move has non-upgrade evidence"
		return table, economics
	}
	currentEffort := resolvedEffort(st, incumbent.route)
	if incumbent.route.Model == "" || currentEffort == "" {
		table.autoHold = "current effort is unknown"
		return table, economics
	}

	steps := max(1, slices.Index(config.Tiers, table.tier)-slices.Index(config.Tiers, incumbent.tier))
	effort := currentEffort
	for range steps {
		next, ok := nextEffort(st, incumbent.route.Model, effort)
		if !ok || next == config.EffortMax {
			table.autoHold = "current model has no stronger automatic effort available"
			return table, economics
		}
		effort = next
	}
	autoRoute := config.Route{Model: incumbent.route.Model, Effort: effort}
	if autoRoute == incumbent.route {
		table.autoHold = "no stronger same-model effort is available"
		return table, economics
	}
	if !e.autoFits(st, autoRoute) {
		table.autoHold = "same-model effort is unsupported or exceeds the context limit"
		return table, economics
	}
	if economics.moveUSD != nil && *economics.moveUSD < 0 {
		table.autoHold = "model move is cheaper on estimated input cost"
		return table, economics
	}
	auto := table
	auto.route, auto.autoTarget = autoRoute, table.route
	return auto, economics
}

// autoFits checks the current model's advertised window even when the
// proposal changes only effort, since Table may have selected a larger model.
func (e *Engine) autoFits(st *step, r config.Route) bool {
	w, known := st.cat.Window(r.Model)
	return e.usable(st, r) && known && w > 0 && float64(st.tokens) <= float64(w)*st.policy.ContextFill
}

func holdAuto(st *step, table cell, incumbent running, reason string) cell {
	held := keepIncumbent(table, incumbent)
	held.state = st.th.state
	held.reason = ReasonAutoHold
	held.autoHold = reason
	return held
}

func cheaperProposal(reason policy.Reason) bool {
	return reason == policy.ReasonDowngrade || reason == ReasonActivityDown || reason == ReasonMode
}

func autoPaysBack(st *step, advice *classifier.Advice, economics autoEconomics) bool {
	if shortPhaseAccepted(st, advice) && economics.returnUSD != nil {
		return *economics.returnUSD < 0
	}
	return economics.moveUSD != nil && *economics.moveUSD < 0
}

func (e *Engine) autoEconomics(st *step, current, target config.Route, advice *classifier.Advice) autoEconomics {
	if current.Model == "" || target.Model == "" || st.tokens <= 0 {
		return autoEconomics{}
	}
	currentPrefix, currentWarm := e.ledger.WarmPrefix(st.th.id, current.Model, st.now)
	targetPrefix, _ := e.ledger.WarmPrefix(st.th.id, target.Model, st.now)
	currentPrefix = min(currentPrefix, st.tokens)
	targetPrefix = min(targetPrefix, st.tokens)
	cacheLoss := max(0, currentPrefix-targetPrefix)
	currentPrice, currentPriced := inputCost(st.cfg.Prices[current.Model], st.tokens, currentPrefix, st.req.ServiceTier)
	targetPrice, targetPriced := inputCost(st.cfg.Prices[target.Model], st.tokens, targetPrefix, st.req.ServiceTier)
	out := autoEconomics{cacheLossTokens: cacheLoss}
	if currentPriced && targetPriced {
		delta := targetPrice - currentPrice
		out.moveUSD = &delta
		out.source = "configured-input-price-one-step"
		if currentWarm && shortPhaseAccepted(st, advice) {
			afterSwitch := targetPrice
			returnCost, ok := inputCost(st.cfg.Prices[current.Model], st.tokens, currentPrefix, st.req.ServiceTier)
			stayCost, stayOK := inputCost(st.cfg.Prices[current.Model], st.tokens, st.tokens, st.req.ServiceTier)
			if ok && stayOK {
				baseline := currentPrice + stayCost
				roundTrip := afterSwitch + returnCost
				delta := roundTrip - baseline
				out.returnUSD = &delta
				out.source = "configured-input-price-short-phase-away-and-return"
			}
		}
	}
	return out
}

func (e *Engine) consultantPreview(st *step, incumbent running, table cell, economics autoEconomics) *cost.ConsultantPreview {
	consultant := st.cfg.Consultant.Limits()
	if !consultant.Enabled {
		return nil
	}
	preview := &cost.ConsultantPreview{}
	if st.req.ServiceTier != "" && st.req.ServiceTier != "default" && st.req.ServiceTier != "standard" {
		preview.Reason = "only Standard service-tier estimates are available"
		return preview
	}
	for _, model := range []string{incumbent.route.Model, table.route.Model} {
		price := st.cfg.Prices[model]
		if price.LongContextThreshold > 0 && st.tokens > price.LongContextThreshold {
			preview.Reason = "long-context pricing is not covered by the consultant preview"
			return preview
		}
	}
	currentWarm, currentWarmOK := e.ledger.WarmPrefix(st.th.id, incumbent.route.Model, st.now)
	targetWarm, _ := e.ledger.WarmPrefix(st.th.id, table.route.Model, st.now)
	adviserPrice := config.Price{
		Input: consultant.InputUSDPerM, CachedInput: consultant.InputUSDPerM, Output: consultant.OutputUSDPerM,
	}
	adviser := config.Route{Model: consultant.Model}
	targetOrder, targetOrdered := compareRoutes(st.cfg, table.route, incumbent.route)
	adviserOrder, adviserOrdered := compareRoutes(st.cfg, adviser, incumbent.route)
	shortReturn := shortPhaseAccepted(st, table.advice)
	var switchCost *float64
	if shortReturn && economics.returnUSD != nil {
		switchCost = economics.returnUSD
	}
	maxOutput := consultant.MaxOutputTokens
	packetChars := consultant.MaxPacketChars
	maxUSD := consultant.MaxUSD
	input := cost.ConsultantPreviewInput{
		WarmCurrent:     currentWarmOK && currentWarm > 0,
		NormalUpgrade:   table.reason == policy.ReasonUpgrade,
		Stronger:        targetOrdered && targetOrder > 0 && adviserOrdered && adviserOrder > 0,
		Compatible:      e.fits(st, table.route) && e.fits(st, adviser),
		Manual:          st.th.manual || st.th.nativePicked,
		Pinned:          st.pin != nil || st.th.turnPinned,
		Fallback:        table.reason == ReasonUnavailable || table.reason == policy.ReasonFit,
		ContextTokens:   st.tokens,
		CurrentWarm:     currentWarm,
		TargetWarm:      targetWarm,
		CurrentPrice:    st.cfg.Prices[incumbent.route.Model],
		TargetPrice:     st.cfg.Prices[table.route.Model],
		AdviserPrice:    adviserPrice,
		PacketChars:     packetChars,
		MaxOutputTokens: maxOutput,
		MaxUSD:          maxUSD,
		SwitchCostUSD:   switchCost,
	}
	*preview = cost.EstimateConsultantPreview(input)
	return preview
}

func inputCost(price config.Price, tokens, cachedTokens int, serviceTier string) (float64, bool) {
	multiplier := 1.0
	switch serviceTier {
	case "", "default", "standard":
	case "auto", "other":
		return 0, false
	default:
		var ok bool
		multiplier, ok = price.ServiceTiers[serviceTier]
		if !ok || multiplier <= 0 {
			return 0, false
		}
	}
	if price.LongContextThreshold > 0 && tokens > price.LongContextThreshold {
		if price.LongInput <= 0 || price.LongCachedInput <= 0 {
			return 0, false
		}
		return (float64(tokens-cachedTokens)*price.LongInput + float64(cachedTokens)*price.LongCachedInput) * multiplier / 1e6, true
	}
	if price.Input <= 0 || price.CachedInput <= 0 {
		return 0, false
	}
	return (float64(tokens-cachedTokens)*price.Input + float64(cachedTokens)*price.CachedInput) * multiplier / 1e6, true
}

func shortPhaseAccepted(st *step, advice *classifier.Advice) bool {
	if advice == nil || advice.Activity == nil || advice.Activity.Choice != config.ActivityOps || advice.Phase == nil {
		return false
	}
	phase := advice.Phase.Choice
	if phase != classifier.PhaseVerify && phase != classifier.PhaseReport {
		return false
	}
	phaseMass := advice.Phase.Probabilities[phase]
	activityMass := advice.Activity.Probabilities[config.ActivityOps]
	return phaseMass >= st.policy.ActivityMass && activityMass >= st.policy.ActivityMass &&
		phaseMass <= 1 && activityMass <= 1
}

func nextEffort(st *step, model string, from config.Effort) (config.Effort, bool) {
	at := slices.Index(config.Efforts, from)
	if at < 0 {
		return "", false
	}
	for _, effort := range config.Efforts[at+1:] {
		if effortSupported(st, model, effort) {
			return effort, true
		}
	}
	return "", false
}

func previousEffort(st *step, model string, from config.Effort) (config.Effort, bool) {
	at := slices.Index(config.Efforts, from)
	if at <= 0 {
		return "", false
	}
	for i := at - 1; i >= 0; i-- {
		if effortSupported(st, model, config.Efforts[i]) {
			return config.Efforts[i], true
		}
	}
	return "", false
}

func effortSupported(st *step, model string, effort config.Effort) bool {
	levels := st.cat.Models[model].ReasoningLevels
	return slices.ContainsFunc(levels, func(level catalog.ReasoningLevel) bool { return level.Effort == effort })
}

// applyTurnEffort applies an explicit one-turn adjustment after automatic
// selection, so the user's requested effort remains the final control.
func (e *Engine) applyTurnEffort(st *step, c cell) cell {
	if st.effortDelta == "" {
		return c
	}
	base := c.route
	if base.Model == "" {
		base = st.routeIn(c.mode, c.tier, c.activity)
	}
	base.Effort = resolvedEffort(st, base)
	if base.Effort == "" {
		c.autoHold = "current effort is unknown"
		return c
	}
	controlBase := base
	var next config.Effort
	var ok bool
	switch st.effortDelta {
	case "up":
		next, ok = nextEffort(st, base.Model, base.Effort)
	case "down":
		next, ok = previousEffort(st, base.Model, base.Effort)
	default:
		return c
	}
	if !ok {
		c.autoHold = "no supported effort in that direction"
		return c
	}
	base.Effort = next
	if !e.usable(st, base) || !e.fits(st, base) {
		c.autoHold = "adjusted route is not eligible for this request"
		return c
	}
	c.route, c.effortControl, c.effortBase = base, true, controlBase
	return c
}

func resolvedEffort(st *step, route config.Route) config.Effort {
	if route.Effort != "" {
		return route.Effort
	}
	return st.cat.Models[route.Model].DefaultEffort
}
