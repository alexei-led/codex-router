package route

import (
	"cmp"
	"maps"
	"slices"
	"time"

	"github.com/alexei-led/codex-router/internal/classifier"
	"github.com/alexei-led/codex-router/internal/config"
	"github.com/alexei-led/codex-router/internal/cost"
	"github.com/alexei-led/codex-router/internal/responses"
)

// tally accumulates Stats; lastCell counts the replies in the strip's last
// cell, the token sums give the cache reuse, and tail holds the last
// SessionStrip replies' tiers, unmerged.
type tally struct {
	Stats
	lastCell      int
	cachedTokens  int
	inputTokens   int
	tail          []config.Tier
	lastRoute     config.Route
	hasLastRoute  bool
	priorRoute    config.Route
	hasPriorRoute bool
}

func newTally() tally {
	return tally{Stats: Stats{
		ByTier: map[config.Tier]int{}, ByActivity: map[config.Activity]int{}, RepliesPerCell: 1,
	}}
}

// switched records a route change and the uncached tokens it writes.
func (t *tally) switched(s Switch, tax int) {
	t.Switches++
	t.LastSwitch = &s
	t.UncachedSwitchTokens += tax
}

// reply records a routed reply. Each model's USD estimate is accumulated when
// its own price is available. Savings and extra cost need both prices.
func (t *tally) reply(d Decision, u responses.Usage, at time.Time, prices map[string]config.Price, native string, requestedTier ...string) {
	if t.Since.IsZero() {
		t.Since = at
	}
	t.Replies++
	t.ByTier[d.Tier]++
	if d.Activity != "" {
		t.ByActivity[d.Activity]++
	}
	t.push(d.Tier)
	t.tail = appendCapped(t.tail, d.Tier, SessionStrip)
	t.LastInputTokens = max(0, u.InputTokens)
	t.LastCachedTokens = min(max(0, u.CachedInputTokens), t.LastInputTokens)
	t.cachedTokens += t.LastCachedTokens
	t.inputTokens += t.LastInputTokens
	if t.inputTokens > 0 {
		t.CacheReusePct = t.cachedTokens * 100 / t.inputTokens
	}
	t.EligibleReplies++
	if u.InputTokens <= 0 {
		t.UsageUnavailableReplies++
	}
	serviceTier := ""
	if len(requestedTier) > 0 {
		serviceTier = requestedTier[0]
	}
	if serviceTier != "" {
		t.LastServiceTier = serviceTier
	}
	routedModel := priceModel(d.Route.Model, prices)
	routed, okR := prices[routedModel]
	baseline, okB := prices[native]
	pricedR := u.InputTokens > 0 && okR && completePriceFor(routed, u.InputTokens, serviceTier)
	pricedB := u.InputTokens > 0 && okB && completePriceFor(baseline, u.InputTokens, serviceTier)
	if pricedR {
		t.RoutedPricedReplies++
		t.RoutedUSD += cost.USDForTier(routed, u, serviceTier)
	}
	if pricedB {
		t.BaselinePricedReplies++
		t.BaselineUSD += cost.USDForTier(baseline, u, serviceTier)
	}
	if pricedR && pricedB {
		t.PricedReplies++
		spent, basis := cost.USDForTier(routed, u, serviceTier), cost.USDForTier(baseline, u, serviceTier)
		t.SavingsUSD += max(0, basis-spent)
		t.ExtraUSD += max(0, spent-basis)
	}
	if t.hasLastRoute && d.Route.Model != "" && t.lastRoute.Model != "" {
		if !samePhysicalModel(d.Route.Model, t.lastRoute.Model) {
			t.ModelSwitches++
			if t.hasPriorRoute && samePhysicalModel(d.Route.Model, t.priorRoute.Model) {
				t.ModelReturns++
			}
			t.priorRoute, t.hasPriorRoute = t.lastRoute, true
		} else if d.Route.Effort != t.lastRoute.Effort {
			t.EffortChanges++
		}
	}
	t.lastRoute, t.hasLastRoute = d.Route, d.Route.Model != ""
}

func samePhysicalModel(a, b string) bool { return sameModel(a, b) || sameModel(b, a) }

func priceModel(model string, prices map[string]config.Price) string {
	if _, ok := prices[model]; ok {
		return model
	}
	for candidate := range prices {
		if sameModel(candidate, model) {
			return candidate
		}
	}
	return model
}

func (t *tally) observed(receipt responses.Receipt, served string) {
	t.LastSentModel = receipt.Sent.Model
	t.LastSentEffort = receipt.Sent.Effort
	t.LastServedModel = served
	t.LastServiceTier = receipt.ServiceTier
	switch receipt.Outcome {
	case responses.OutcomeCompleted:
		t.CompletedReplies++
	case responses.OutcomeProviderError:
		t.ProviderErrors++
	case responses.OutcomeClientCanceled:
		t.ClientCanceled++
	case responses.OutcomeUpstreamError:
		t.UpstreamErrors++
	case responses.OutcomeMissingCompletion:
		t.MissingCompletion++
	}
}

func completePrice(p config.Price) bool { return p.Input > 0 && p.CachedInput > 0 && p.Output > 0 }

func completePriceFor(p config.Price, inputTokens int, serviceTier ...string) bool {
	tier := ""
	if len(serviceTier) > 0 {
		tier = serviceTier[0]
	}
	if tier != "" && tier != "default" && tier != "standard" {
		if _, ok := p.ServiceTiers[tier]; !ok {
			return false
		}
	}
	if p.LongContextThreshold > 0 && inputTokens > p.LongContextThreshold {
		return p.LongInput > 0 && p.LongCachedInput > 0 && p.LongOutput > 0
	}
	return completePrice(p)
}

// push adds a reply's tier to the strip. A cell holds RepliesPerCell replies
// and shows the last; past StripCells, pairs of cells merge.
func (t *tally) push(tier config.Tier) {
	if n := len(t.Strip); n > 0 && t.lastCell < t.RepliesPerCell {
		t.Strip[n-1] = tier
		t.lastCell++
		return
	}
	t.Strip = append(t.Strip, tier)
	t.lastCell = 1
	if len(t.Strip) <= StripCells {
		return
	}
	merged := make([]config.Tier, 0, StripCells)
	for i := 1; i < len(t.Strip); i += 2 {
		merged = append(merged, t.Strip[i])
	}
	if len(t.Strip)%2 == 1 {
		merged = append(merged, t.Strip[len(t.Strip)-1])
	}
	t.Strip = merged
	t.RepliesPerCell *= 2
}

// SnapshotFor returns one thread's snapshot; an unknown thread gets the
// home's state with no thread data.
func (e *Engine) SnapshotFor(threadID string) Snapshot {
	return e.withHealth(e.lockedSnapshot(threadID))
}

// withHealth adds what needs the classifier's health, read outside e.mu:
// the health itself and the findings worth a look.
func (e *Engine) withHealth(s Snapshot) Snapshot {
	s.Classifier, s.ClassifierOff = e.health(), e.ask == nil
	if s.ClassifierOff {
		s.ClassifierOffReason = e.askOff
	}
	s.Worth = worth(s)
	return s
}

func (e *Engine) lockedSnapshot(threadID string) Snapshot {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.snapshot(e.lookup(threadID), e.now())
}

// latest is the thread with the newest activity, the most recently used on
// a tie; nil before any thread's first step.
func (e *Engine) latest() *thread {
	var best *thread
	for el := e.lru.Front(); el != nil; el = el.Next() {
		th := el.Value.(*thread)
		if !th.lastActive.IsZero() && (best == nil || th.lastActive.After(best.lastActive)) {
			best = th
		}
	}
	return best
}

// mode is th's routing mode; a home pause covers every thread.
func (e *Engine) mode(th *thread) Mode {
	switch {
	case e.paused || th.paused:
		return ModePaused
	case th.manual:
		return ModeManual
	}
	return ModeOn
}

// snapshot copies th's state under e.mu; a nil th gives the home's state
// alone. Baseline is the route Codex sends without the router: the thread's
// first request, else the baseline tier's route.
func (e *Engine) snapshot(th *thread, now time.Time) Snapshot {
	cfg := e.cfg
	e.seq++
	s := Snapshot{
		Seq:                    e.seq,
		At:                     now,
		Mode:                   ModeOn,
		Baseline:               cfg.RouteFor(cfg.Baseline, ""),
		FooterSynced:           true,
		ClassifierLabel:        cfg.Classifiers[cfg.Classifier].Label,
		ClassifierModel:        cfg.Classifiers[cfg.Classifier].Model,
		ClassifierMedian:       median(e.latencies),
		Stats:                  newTally().Stats,
		EnginePreference:       EngineDefault,
		EnginePreferenceSource: SourceDefault,
	}
	cat := e.cat.Current()
	s.RoutingMode, s.RoutingModeSource = e.routingMode(th)
	s.Policy = cfg.Effective(s.RoutingMode)
	s.Routes = map[config.Tier]config.Route{}
	previewMode := s.RoutingMode
	if th != nil && th.pin != nil {
		previewMode = config.ModeBalanced
	}
	for _, t := range config.Tiers {
		s.Routes[t] = target(cfg, previewMode, t, "", "", levelsIn(cat))
	}
	var routeStep *step
	if th != nil && th.native.Model != "" {
		original := th.native
		if th.last != nil && !th.manual && !th.nativePicked {
			original = th.last.Original
		}
		tokens := th.approx
		measuredContext := th.measured && th.lastTotal > 0 && th.requestID != "" && th.observedRequestID == th.requestID
		if measuredContext {
			tokens = th.lastTotal
		}
		routeStep = &step{cfg: cfg, cat: cat, original: original, req: &responses.Request{Effort: original.Effort}, tokens: tokens, measuredContext: measuredContext, policy: s.Policy}
	}
	for _, activity := range append([]config.Activity{""}, config.Activities...) {
		for _, tier := range config.Tiers {
			cell := RouteCell{Tier: tier, Activity: activity, Source: routeSource(cfg, previewMode, tier, activity)}
			if routeStep == nil {
				cell.Route = target(cfg, previewMode, tier, activity, "", levelsIn(cat))
			} else {
				plan := e.planRoute(routeStep, previewMode, tier, activity)
				cell.Route, cell.Eligible = plan.route, plan.eligible
				cell.EligibilityKnown = routeStep.measuredContext
				if plan.preferred != plan.route {
					preferred := plan.preferred
					cell.Preferred = &preferred
				}
			}
			s.RouteCells = append(s.RouteCells, cell)
		}
	}
	if e.paused {
		s.Mode = ModePaused
	}
	s.StateLost = e.lost
	s.CatalogAvailable = len(cat.Models) > 0
	model := s.Baseline.Model
	if th != nil {
		s.ThreadID, s.Mode, s.ProjectError = th.id, e.mode(th), th.projectErr
		s.EnginePreference = th.engine
		if s.EnginePreference == "" {
			s.EnginePreference = EngineDefault
		} else {
			s.EnginePreferenceSource = SourceSession
		}
		s.PendingEffortDelta = th.effortDelta
		s.Recent, s.Stats = copyDecisions(th.recent), th.stats.copy()
		if th.pin != nil {
			p := *th.pin
			s.Pin = &p
		}
		if th.last != nil {
			d := copyDecision(*th.last)
			s.Last = &d
		}
		if th.native.Model != "" {
			s.Baseline, s.Footer, s.FooterSynced = th.native, th.footer, len(th.pending) == 0
			s.ApproxTokens = th.approx
			model = th.model
			if th.manual || th.nativePicked {
				model = th.native.Model
			} else if th.hasSent {
				model = th.sent.Model
			}
		}
	}
	if routeStep != nil {
		for _, tier := range config.Tiers {
			s.Routes[tier] = e.planRoute(routeStep, previewMode, tier, "").route
		}
	}
	s.Window, _ = cat.Window(model)
	s.Group, s.CurrentModelKnown = cat.GroupOf(model)
	currentKnown := s.CurrentModelKnown
	unknown := map[string]bool{}
	if model != "" && !currentKnown {
		unknown[model] = true
	}
	seen := map[string]bool{}
	for _, t := range config.Tiers {
		for _, a := range append([]config.Activity{""}, config.Activities...) {
			models := []string{cfg.RouteFor(t, a).Model}
			for _, mode := range config.RoutingModes {
				models = append(models, target(cfg, mode, t, a, "", levelsIn(cat)).Model)
			}
			for _, m := range models {
				if m == "" || seen[m] {
					continue
				}
				_, targetKnown := cat.GroupOf(m)
				switch {
				case !targetKnown:
					unknown[m] = true
				case currentKnown && !cat.Compatible(model, m):
					s.Blocked = append(s.Blocked, m)
				}
				seen[m] = true
			}
		}
	}
	for m := range unknown {
		s.CompatibilityUnknown = append(s.CompatibilityUnknown, m)
	}
	slices.Sort(s.Blocked)
	slices.Sort(s.CompatibilityUnknown)
	return s
}

func routeSource(cfg config.Config, mode config.RoutingMode, tier config.Tier, activity config.Activity) string {
	if _, source, ok := cfg.ModeTarget(mode, tier, activity); ok {
		return source
	}
	if activity != "" {
		if _, explicit := cfg.Activities[activity][tier]; explicit {
			return "explicit-activity"
		}
	}
	if _, ok := cfg.Preferred(mode, tier, activity); ok {
		return "built-in"
	}
	if activity != "" {
		return "inherited"
	}
	if mode == config.ModeBalanced {
		return "balanced"
	}
	return "mode-transform"
}

func (t *tally) copy() Stats {
	s := t.Stats
	s.ByTier = maps.Clone(t.ByTier)
	s.ByActivity = maps.Clone(t.ByActivity)
	s.Strip = slices.Clone(t.Strip)
	if t.LastSwitch != nil {
		ls := *t.LastSwitch
		s.LastSwitch = &ls
	}
	return s
}

// copyDecision is d with support fragments of its own. A decision that leaves
// the engine, published to a sink or read again in a later snapshot, must not
// share the slice the thread keeps: a consumer that edits what it was handed
// would otherwise change routing state.
func copyDecision(d Decision) Decision {
	d.SupportParts = slices.Clone(d.SupportParts)
	if d.Preferred != nil {
		p := *d.Preferred
		d.Preferred = &p
	}
	if d.TableRoute != nil {
		r := *d.TableRoute
		d.TableRoute = &r
	}
	if d.AutoRoute != nil {
		r := *d.AutoRoute
		d.AutoRoute = &r
	}
	if d.AutoMoveUSD != nil {
		v := *d.AutoMoveUSD
		d.AutoMoveUSD = &v
	}
	if d.AutoReturnUSD != nil {
		v := *d.AutoReturnUSD
		d.AutoReturnUSD = &v
	}
	if d.ConsultantAdviceUSD != nil {
		v := *d.ConsultantAdviceUSD
		d.ConsultantAdviceUSD = &v
	}
	if d.ConsultantIngestionUSD != nil {
		v := *d.ConsultantIngestionUSD
		d.ConsultantIngestionUSD = &v
	}
	if d.ConsultantTotalUSD != nil {
		v := *d.ConsultantTotalUSD
		d.ConsultantTotalUSD = &v
	}
	if d.ConsultantSwitchIncrementUSD != nil {
		v := *d.ConsultantSwitchIncrementUSD
		d.ConsultantSwitchIncrementUSD = &v
	}
	return d
}

// copyDecisions is copyDecision over a history; an empty history stays nil, so
// a thread without decisions still publishes Recent as null.
func copyDecisions(ds []Decision) []Decision {
	if len(ds) == 0 {
		return nil
	}
	out := make([]Decision, len(ds))
	for i, d := range ds {
		out[i] = copyDecision(d)
	}
	return out
}

// median is the middle latency, the mean of the two middle ones for an even
// count, and zero for none.
func median(ds []time.Duration) time.Duration {
	if len(ds) == 0 {
		return 0
	}
	s := slices.Clone(ds)
	slices.Sort(s)
	n := len(s)
	if n%2 == 1 {
		return s[n/2]
	}
	return (s[n/2-1] + s[n/2]) / 2
}

// alternatesKept is how many activity alternates a Reading lists.
const alternatesKept = 2

// reading is the display copy of the turn's classifier answer; nil without one.
func reading(a *classifier.Advice) *Reading {
	if a == nil {
		return nil
	}
	r := &Reading{Tiers: map[config.Tier]float64{}}
	if a.Phase != nil {
		r.Phase, r.PhaseP = a.Phase.Choice, a.Phase.Probabilities[a.Phase.Choice]
	}
	for _, t := range config.Tiers {
		if p, ok := a.Probabilities[classifier.Choice(t)]; ok {
			r.Tiers[t] = p
		}
	}
	if a.Activity == nil {
		return r
	}
	r.Activity = a.Activity.Choice
	r.ActivityP = a.Activity.Probabilities[r.Activity]
	for act, p := range a.Activity.Probabilities {
		if act != r.Activity && p > 0 {
			r.Alternates = append(r.Alternates, Share{Activity: act, P: p})
		}
	}
	slices.SortFunc(r.Alternates, func(x, y Share) int {
		if c := cmp.Compare(y.P, x.P); c != 0 {
			return c
		}
		return cmp.Compare(x.Activity, y.Activity)
	})
	r.Alternates = r.Alternates[:min(alternatesKept, len(r.Alternates))]
	return r
}
