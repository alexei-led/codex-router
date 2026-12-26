package route

import (
	"context"
	"fmt"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alexei-led/codex-router/internal/catalog"
	"github.com/alexei-led/codex-router/internal/classifier"
	"github.com/alexei-led/codex-router/internal/config"
	"github.com/alexei-led/codex-router/internal/policy"
	"github.com/alexei-led/codex-router/internal/responses"
)

func autoEngine(t *testing.T, cfg config.Config, ask *gatedAsker) *Engine {
	t.Helper()
	cat, err := catalog.Parse([]byte(testCatalog))
	if err != nil {
		t.Fatal(err)
	}
	store := &catalog.Store{}
	store.Set(cat)
	return New(Deps{Config: cfg, Catalog: store, Classifier: ask})
}

type gatedAsker struct {
	calls   atomic.Int32
	started chan struct{}
	release chan struct{}
}

func (a *gatedAsker) Ask(ctx context.Context, _ classifier.Input) (classifier.Advice, error) {
	if a.calls.Add(1) == 1 {
		close(a.started)
		select {
		case <-a.release:
		case <-ctx.Done():
			return classifier.Advice{}, ctx.Err()
		}
	}
	return tier(config.TierHigh, 1), nil
}

func TestAutoAllowsPricedDowngradeAndRestoresHeldTier(t *testing.T) {
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	cfg := testConfig()
	cfg.Prices = map[string]config.Price{
		medium.Model: {Input: 10, CachedInput: 2, Output: 20},
		low.Model:    {Input: 1, CachedInput: 0.1, Output: 2},
	}
	cat, err := catalog.Parse([]byte(testCatalog))
	if err != nil {
		t.Fatal(err)
	}
	store := &catalog.Store{}
	store.Set(cat)
	e := New(Deps{Config: cfg, Catalog: store, Now: func() time.Time { return now }})
	e.ledger.Observe("th", medium.Model, responses.Usage{InputTokens: 100_000}, now)
	st := &step{th: &thread{id: "th"}, cfg: cfg, cat: cat, req: &responses.Request{}, tokens: 100_000, now: now}
	inc := running{tier: config.TierMedium, route: medium}
	table := cell{tier: config.TierLow, route: low, reason: policy.ReasonDowngrade, state: policy.State{Turn: 5}}

	chosen, economics := e.autoProposal(st, inc, table)
	if chosen.route != low || chosen.tier != config.TierLow || chosen.autoHold != "" || economics.moveUSD == nil || *economics.moveUSD >= 0 {
		t.Fatalf("priced downgrade = route %v tier %s hold %q estimate %v", chosen.route, chosen.tier, chosen.autoHold, economics.moveUSD)
	}

	cfg.Prices[low.Model] = config.Price{Input: 30, CachedInput: 2, Output: 30}
	st.cfg = cfg
	st.th.state = policy.State{Turn: 4}
	chosen, _ = e.autoProposal(st, inc, table)
	if chosen.route != medium || chosen.tier != config.TierMedium || chosen.autoHold == "" || chosen.state.Turn != 4 {
		t.Fatalf("uneconomic downgrade = route %v tier %s hold %q state %+v", chosen.route, chosen.tier, chosen.autoHold, chosen.state)
	}
}

func TestEffortQueuedDuringClassifierCallAppliesToNextTurn(t *testing.T) {
	ask := &gatedAsker{started: make(chan struct{}), release: make(chan struct{})}
	cfg := testConfig()
	e := autoEngine(t, cfg, ask)
	if err := e.Apply(Command{Op: OpEffort, Session: "th", EffortDelta: "down"}); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct {
		rewrite responses.Rewrite
		ok      bool
	}, 1)
	go func() {
		rewrite, ok := e.Decide(context.Background(), req(medium, userMsg(secretPrompt)), meta("th", "t1"))
		done <- struct {
			rewrite responses.Rewrite
			ok      bool
		}{rewrite, ok}
	}()
	select {
	case <-ask.started:
	case <-time.After(time.Second):
		t.Fatal("classifier did not start")
	}
	before := e.lookup("th").epoch
	if err := e.Apply(Command{Op: OpEffort, Session: "th", EffortDelta: "up"}); err != nil {
		t.Fatal(err)
	}
	if e.lookup("th").epoch != before {
		t.Fatal("queuing a next-turn effort cancelled the current turn")
	}
	close(ask.release)
	result := <-done
	wantRoute(t, result.rewrite, result.ok, high)
	if snapshot := e.Snapshot(); snapshot.PendingEffortDelta != "up" {
		t.Fatalf("queued effort after current turn = %q", snapshot.PendingEffortDelta)
	}

	rewrite, ok := e.Decide(context.Background(), req(high, userMsg(secretPrompt), userMsg("next turn")), meta("th", "t2"))
	wantRoute(t, rewrite, ok, config.Route{Model: high.Model, Effort: config.EffortXHigh})
	if snapshot := e.Snapshot(); snapshot.PendingEffortDelta != "" {
		t.Fatalf("effort did not clear after its turn: %q", snapshot.PendingEffortDelta)
	}
}

func (a *gatedAsker) Health() classifier.Health { return classifier.Health{} }

func TestClassifierOffAppliesEffortOnceAndRestoresItsBase(t *testing.T) {
	cfg := testConfig()
	cat, err := catalog.Parse([]byte(testCatalog))
	if err != nil {
		t.Fatal(err)
	}
	store := &catalog.Store{}
	store.Set(cat)
	e := New(Deps{Config: cfg, Catalog: store})
	if err := e.Apply(Command{Op: OpEffort, Session: "th", EffortDelta: "up"}); err != nil {
		t.Fatal(err)
	}

	rewrite, ok := e.Decide(context.Background(), req(medium, userMsg(secretPrompt)), meta("th", "t1"))
	wantRoute(t, rewrite, ok, debug)
	if snapshot := e.Snapshot(); !snapshot.ClassifierOff || snapshot.PendingEffortDelta != "" {
		t.Fatalf("classifier-off snapshot after adjustment = off %v pending %q", snapshot.ClassifierOff, snapshot.PendingEffortDelta)
	}

	e.SettingsUpdated("th", debug)
	rewrite, ok = e.Decide(context.Background(), req(debug, userMsg(secretPrompt), userMsg("continue")), meta("th", "t1"))
	wantUnchanged(t, rewrite, ok)
	rewrite, ok = e.Decide(context.Background(), req(debug, userMsg(secretPrompt), userMsg("new turn")), meta("th", "t2"))
	wantRoute(t, rewrite, ok, medium)
	rewrite, ok = e.Decide(context.Background(), req(debug, userMsg(secretPrompt), userMsg("new turn"), call("tool", "ls"), result("tool", 0, "ok")), meta("th", "t2"))
	wantRoute(t, rewrite, ok, medium)
	if !e.Resumed("th", debug) {
		t.Fatal("reconnect treated expired effort as a manual pick")
	}
	// The app server still echoes the adjusted settings if the restore write failed.
	rewrite, ok = e.Decide(t.Context(), req(debug, userMsg(secretPrompt), userMsg("new turn"), userMsg("retry restore")), meta("th", "t3"))
	wantRoute(t, rewrite, ok, medium)
}

func TestPinTakesPrecedenceAndKeepsQueuedEffort(t *testing.T) {
	cfg := testConfig()
	cat, err := catalog.Parse([]byte(testCatalog))
	if err != nil {
		t.Fatal(err)
	}
	store := &catalog.Store{}
	store.Set(cat)
	e := New(Deps{Config: cfg, Catalog: store})
	for _, command := range []Command{
		{Op: OpEffort, Session: "th", EffortDelta: "up"},
		{Op: OpPin, Session: "th", Tier: config.TierHigh},
	} {
		if err := e.Apply(command); err != nil {
			t.Fatal(err)
		}
	}
	rewrite, ok := e.Decide(context.Background(), req(medium, userMsg(secretPrompt)), meta("th", "t1"))
	wantRoute(t, rewrite, ok, high)
	if snapshot := e.Snapshot(); snapshot.PendingEffortDelta != "up" {
		t.Fatalf("pin consumed queued effort: %q", snapshot.PendingEffortDelta)
	}
	rewrite, ok = e.Decide(context.Background(), req(medium, userMsg(secretPrompt), userMsg("after pin")), meta("th", "t2"))
	wantRoute(t, rewrite, ok, config.Route{Model: high.Model, Effort: config.EffortXHigh})
}

func TestAutoRetainsEffortOnRepeatedTierAndUsesConsultantDefaults(t *testing.T) {
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	cfg := testConfig()
	cfg.Prices = map[string]config.Price{
		medium.Model: {Input: 1, CachedInput: 0.1, Output: 1},
		high.Model:   {Input: 10, CachedInput: 1, Output: 10},
	}
	cfg.Consultant = config.ConsultantConfig{Enabled: true, Model: high.Model, MaxUSD: 10, InputUSDPerM: 0.1, OutputUSDPerM: 0.1}
	cat, err := catalog.Parse([]byte(testCatalog))
	if err != nil {
		t.Fatal(err)
	}
	e := New(Deps{Config: cfg})
	e.ledger.Observe("th", medium.Model, responses.Usage{InputTokens: 100_000}, now)
	st := &step{th: &thread{id: "th"}, cfg: cfg, cat: cat, req: &responses.Request{}, tokens: 100_000, now: now, policy: cfg.Policy, original: medium}
	st.th.autoTarget = high
	inc := running{tier: config.TierHigh, route: debug}
	table := cell{tier: config.TierHigh, route: high, reason: ReasonMode, state: policy.State{Turn: 4, Votes: []policy.Vote{{Tier: config.TierHigh}}}}
	chosen, _ := e.autoProposal(st, inc, table)
	if chosen.route != inc.route || chosen.state.Turn != 4 || len(chosen.state.Votes) != 1 {
		t.Fatalf("repeated tier moved: %+v", chosen)
	}
	table.activity = config.ActivityDebug
	inc.route.Effort = config.EffortXHigh
	if relabeled, _ := e.autoProposal(st, inc, table); relabeled.route != inc.route {
		t.Fatalf("relabel moved route: %v", relabeled.route)
	}
	table.route.Effort = config.EffortMedium
	if weaker, _ := e.autoProposal(st, inc, table); weaker.route != inc.route {
		t.Fatalf("weaker target raised route: %v", weaker.route)
	}
	table.route.Effort = config.EffortXHigh
	if changed, _ := e.autoProposal(st, inc, table); changed.route != table.route {
		t.Fatalf("new debug target was held: %+v", changed)
	}
	inc.tier = config.TierMedium
	table.reason = policy.ReasonUpgrade
	preview := e.consultantPreview(st, inc, table, autoEconomics{})
	if preview == nil || !preview.Eligible {
		t.Fatalf("preview with default limits = %+v", preview)
	}
}

func TestEngineDispatchAndRepeatedEvidence(t *testing.T) {
	for _, tc := range []struct {
		engine EnginePreference
		want   config.Route
	}{
		{EngineTable, high}, {EngineShadow, high}, {EngineAuto, debug},
	} {
		t.Run(string(tc.engine), func(t *testing.T) {
			cfg := testConfig()
			h := newHarness(t, cfg)
			h.apply(Command{Op: OpEngine, Session: "th", Engine: tc.engine})
			h.asker.script(answer(tier("medium", 1)), answer(tier("high", .94)), answer(tier("high", .94)), answer(tier("high", .94)))
			items := []responses.Item{userMsg(secretPrompt)}
			m := meta("th", "t1")
			h.decide(req(medium, items...), m)
			h.reply(m, medium.Model, 50_000, 0)
			for n := 2; n <= 4; n++ {
				items = append(items, userMsg("continue"))
				h.decide(req(medium, items...), meta("th", fmt.Sprintf("t%d", n)))
				if n >= 3 && h.last().Route != tc.want {
					t.Fatalf("turn %d: got %+v, want %v", n, h.last(), tc.want)
				}
			}
			d := h.last()
			if tc.engine != EngineTable && (d.TableRoute == nil || d.AutoRoute == nil) {
				t.Fatalf("missing engine comparison: %+v", d)
			}
			if h.asker.Calls() != 4 {
				t.Fatalf("classifier calls = %d, want 4", h.asker.Calls())
			}
		})
	}
}

func TestShadowSelectionDoesNotCancelInFlightTableDecision(t *testing.T) {
	ask := &gatedAsker{started: make(chan struct{}), release: make(chan struct{})}
	e := autoEngine(t, testConfig(), ask)
	done := make(chan bool, 1)
	go func() {
		_, ok := e.Decide(context.Background(), req(medium, userMsg(secretPrompt)), meta("th", "t1"))
		done <- ok
	}()
	select {
	case <-ask.started:
	case <-time.After(time.Second):
		t.Fatal("classifier did not start")
	}
	if err := e.Apply(Command{Op: OpEngine, Session: "th", Engine: EngineShadow}); err != nil {
		t.Fatal(err)
	}
	close(ask.release)
	if !<-done {
		t.Fatal("switching to Shadow abandoned the in-flight Table decision")
	}
}

func TestAutoKeepsTableRouteWhenCurrentModelCannotFit(t *testing.T) {
	cfg := testConfig()
	cat, err := catalog.Parse([]byte(testCatalog))
	if err != nil {
		t.Fatal(err)
	}
	e := New(Deps{Config: cfg})
	st := &step{th: &thread{id: "th"}, cfg: cfg, cat: cat, req: &responses.Request{}, original: high, tokens: 300_000, policy: cfg.Policy}
	inc := running{tier: config.TierLow, route: low}
	table := cell{tier: config.TierHigh, route: high, reason: policy.ReasonUpgrade}
	chosen, _ := e.autoProposal(st, inc, table)
	if chosen.route != high {
		t.Fatalf("Auto replaced fitting destination with %+v", chosen.route)
	}
}

func TestAutoLeavesMaxEffortToTheUser(t *testing.T) {
	cfg := testConfig()
	cat, err := catalog.Parse([]byte(testCatalog))
	if err != nil {
		t.Fatal(err)
	}
	m := cat.Models[medium.Model]
	m.ReasoningLevels = append(m.ReasoningLevels, catalog.ReasoningLevel{Effort: config.EffortMax})
	cat.Models[medium.Model] = m
	e := New(Deps{Config: cfg})
	inc := running{tier: config.TierMedium, route: config.Route{Model: medium.Model, Effort: config.EffortXHigh}}
	st := &step{th: &thread{id: "th"}, cfg: cfg, cat: cat, req: &responses.Request{}, original: inc.route, tokens: 10_000, policy: cfg.Policy}
	table := cell{tier: config.TierHigh, route: high, reason: policy.ReasonUpgrade}
	if chosen, _ := e.autoProposal(st, inc, table); chosen.route != table.route {
		t.Fatalf("Auto picked %v, want %v", chosen.route, table.route)
	}
	st.effortDelta = "up"
	if chosen := e.applyTurnEffort(st, cell{route: inc.route}); chosen.route.Effort != config.EffortMax {
		t.Fatalf("explicit effort up picked %v, want max", chosen.route)
	}
}

func TestEffortExpiryWithInheritedRouteKeepsBaseForWholeTurn(t *testing.T) {
	cfg := testConfig()
	cfg.Routes[config.TierMedium] = config.Route{Model: medium.Model}
	cfg.Policy.ReviewEveryRequests = 0
	h := newHarness(t, cfg)
	a := tier(config.TierMedium, 1)
	h.asker.script(answer(a), answer(continuing(a, 1)))
	h.apply(Command{Op: OpEffort, Session: "th", EffortDelta: "up"})
	items := []responses.Item{userMsg(secretPrompt)}
	h.decide(req(medium, items...), meta("th", "t1"))
	if d := h.last(); d.Route != debug {
		t.Fatalf("adjustment = %+v", d)
	}
	items = append(items, userMsg("continue"))
	m := meta("th", "t2")
	h.decide(req(debug, items...), m)
	if d := h.last(); d.Route != medium {
		t.Fatalf("first restored step = %+v", d)
	}
	items = append(items, call("read", "ls"), result("read", 0, "ok"))
	h.decide(req(debug, items...), m)
	if d := h.last(); d.Route != medium {
		t.Fatalf("later restored step = %+v", d)
	}
}

func TestClassifierOffEffortTurnDoesNotEscalate(t *testing.T) {
	cfg := testConfig()
	h := newHarness(t, cfg, func(d *Deps) { d.Classifier = nil })
	h.apply(Command{Op: OpEffort, Session: "th", EffortDelta: "up"})
	items := []responses.Item{userMsg(secretPrompt)}
	m := meta("th", "t1")
	h.decide(req(medium, items...), m)
	items = repeatedCheck(items, "fixed")
	h.decide(req(medium, items...), m)
	if d := h.last(); d.Route != debug {
		t.Fatalf("classifier-off turn changed route: %+v", d)
	}
}

func TestUnsupportedEffortAfterExpiryKeepsRestoredRoute(t *testing.T) {
	cfg := testConfig()
	base := config.Route{Model: medium.Model, Effort: config.EffortXHigh}
	cfg.Routes[config.TierMedium] = base
	h := newHarness(t, cfg, func(d *Deps) { d.Classifier = nil })
	h.apply(Command{Op: OpEffort, Session: "th", EffortDelta: "down"})
	items := []responses.Item{userMsg(secretPrompt)}
	h.decide(req(base, items...), meta("th", "t1"))
	if d := h.last(); d.Route != debug {
		t.Fatalf("first adjustment = %+v", d)
	}
	h.apply(Command{Op: OpEffort, Session: "th", EffortDelta: "up"})
	items = append(items, userMsg("continue"))
	m := meta("th", "t2")
	h.decide(req(debug, items...), m)
	items = append(items, call("read", "ls"), result("read", 0, "ok"))
	h.decide(req(debug, items...), m)
	if d := h.last(); d.Route != base {
		t.Fatalf("restored route = %+v", d)
	}
}

func TestReviewDoesNotUndoEffortWithinTurn(t *testing.T) {
	cfg := testConfig()
	cfg.Policy.ReviewEveryRequests = 1
	h := newHarness(t, cfg)
	a := tier(config.TierMedium, 1)
	h.asker.script(answer(a), answer(continuing(a, 1)), answer(continuing(a, 1)))
	items := []responses.Item{userMsg(secretPrompt)}
	h.decide(req(medium, items...), meta("th", "t1"))
	h.reply(meta("th", "t1"), medium.Model, 1000, 0)
	h.apply(Command{Op: OpEffort, Session: "th", EffortDelta: "down"})
	items = append(items, userMsg("continue"))
	m := meta("th", "t2")
	h.decide(req(medium, items...), m)
	adjusted := config.Route{Model: medium.Model, Effort: config.EffortLow}
	if d := h.last(); d.Route != adjusted {
		t.Fatalf("adjustment = %+v", d)
	}
	items = append(items, call("read", "ls"), result("read", 0, "ok"))
	h.decide(req(medium, items...), m)
	h.engine.reviews.Wait()
	items = append(items, call("more", "ls"), result("more", 0, "ok"))
	h.decide(req(medium, items...), m)
	if d := h.last(); d.Route != adjusted {
		t.Fatalf("review undid adjustment: %+v", d)
	}
}

func TestExpiredEffortDoesNotOverrideManualOrPausedRoute(t *testing.T) {
	for _, action := range []string{"manual", "pause", "pause-pending"} {
		t.Run(action, func(t *testing.T) {
			h := newHarness(t, testConfig(), func(d *Deps) { d.Classifier = nil })
			h.apply(Command{Op: OpEffort, Session: "th", EffortDelta: "up"})
			items := []responses.Item{userMsg(secretPrompt)}
			h.decide(req(medium, items...), meta("th", "t1"))
			h.engine.SettingsUpdated("th", debug)
			next := medium
			if action == "manual" {
				next = low
				h.engine.SettingsUpdated("th", next)
			} else {
				h.apply(Command{Op: OpPause, Session: "th"})
			}
			h.apply(Command{Op: OpResume, Session: "th"})
			items = append(items, userMsg("resume"))
			if action == "pause-pending" {
				rw, ok := h.decide(req(debug, items...), meta("th", "t2"))
				wantRoute(t, rw, ok, medium)
				return
			}
			rw, ok := h.decide(req(next, items...), meta("th", "t2"))
			wantUnchanged(t, rw, ok)
			if d := h.last(); d.Route != next {
				t.Fatalf("stale adjustment restored %+v, want %v", d.Route, next)
			}
		})
	}
}

func TestAutoSameTierHoldPreservesHigherTierVotes(t *testing.T) {
	cfg := testConfig()
	cfg.Policy.JumpConfidence = .99
	cfg.Policy.ReviewEveryRequests = 0
	h := newHarness(t, cfg)
	h.apply(Command{Op: OpEngine, Session: "th", Engine: EngineAuto})
	h.asker.script(answer(tier("low", 1)), answer(tier("medium", .94)), answer(tier("medium", .94)), answer(tier("high", .94)), answer(tier("high", .94)))
	items := []responses.Item{userMsg(secretPrompt)}
	incoming := low
	for n := 1; n <= 5; n++ {
		if n > 1 {
			items = append(items, userMsg("continue"))
		}
		m := meta("th", fmt.Sprintf("t%d", n))
		h.decide(req(incoming, items...), m)
		d := h.last()
		if n == 3 && (d.Tier != config.TierMedium || d.Route.Model != low.Model) {
			t.Fatalf("effort-first upgrade = %+v", d)
		}
		if n == 5 && d.Tier != config.TierHigh {
			t.Fatalf("consecutive high votes lost: %+v", d)
		}
		incoming = d.Route
		h.reply(m, d.Route.Model, 1000, 500)
	}
}

func TestObservedEditDoesNotCancelEffortDown(t *testing.T) {
	cfg := config.Default()
	h := newHarness(t, cfg)
	h.asker.script(answer(tier("medium", 1)))
	h.apply(Command{Op: OpEffort, Session: "th", EffortDelta: "down"})
	native := cfg.Routes[config.TierMedium]
	m := meta("th", "turn")
	h.decide(req(native, userMsg(secretPrompt)), m)
	adjusted := h.last().Route
	if adjusted.Effort != config.EffortLow {
		t.Fatalf("adjustment = %v", adjusted)
	}
	h.decide(req(native, userMsg(secretPrompt), editGo("edit"), edited("edit")), m)
	if got := h.last().Route; got != adjusted {
		t.Fatalf("edit changed %v to %v", adjusted, got)
	}
}

func TestEffortExpiresWithoutFooterEcho(t *testing.T) {
	cfg := config.Default()
	h := newHarness(t, cfg)
	native := config.Route{Model: sol, Effort: config.EffortMedium}
	a := tier("medium", 1)
	h.asker.script(answer(a), answer(continuing(a, 1)), answer(continuing(a, 1)))
	items := []responses.Item{userMsg(secretPrompt)}
	for i, want := range []config.Effort{config.EffortMedium, config.EffortHigh, config.EffortMedium} {
		if i == 1 {
			h.apply(Command{Op: OpEffort, Session: "th", EffortDelta: "up"})
		}
		m := meta("th", strconv.Itoa(i))
		h.decide(req(native, items...), m)
		if got := h.last().Route; got.Model != terra || got.Effort != want {
			t.Fatalf("turn %d got %v, want Terra %s", i, got, want)
		}
		h.reply(m, terra, 10000, 0)
		items = append(items, userMsg("continue"))
	}
}

func TestClassifierOffEffortUsesRestoredModel(t *testing.T) {
	for _, action := range []string{"pick", "pause"} {
		t.Run(action, func(t *testing.T) {
			h := newHarness(t, testConfig(), func(d *Deps) { d.Classifier = nil })
			h.apply(Command{Op: OpPin, Session: "th", Tier: config.TierHigh})
			h.decide(req(medium, userMsg(secretPrompt)), meta("th", "t1"))
			h.engine.SettingsUpdated("th", high)
			native := medium
			if action == "pick" {
				native = config.Route{Model: luna, Effort: config.EffortHigh}
				h.engine.SettingsUpdated("th", native)
			} else {
				h.apply(Command{Op: OpPause, Session: "th"})
			}
			h.apply(Command{Op: OpResume, Session: "th"})
			h.apply(Command{Op: OpEffort, Session: "th", EffortDelta: "down"})
			rw, ok := h.decide(req(native, userMsg(secretPrompt), userMsg("continue")), meta("th", "t2"))
			if !ok || rw.Model != native.Model || rw.Effort == native.Effort {
				t.Fatalf("effort after %s = %+v", action, rw)
			}
		})
	}
}

func TestClassifierOffContextFixIgnoresCostProjection(t *testing.T) {
	cfg := config.Default()
	cfg.Mode = config.ModeCost
	h := newHarness(t, cfg, func(d *Deps) { d.Classifier = nil })
	big := req(low, userMsg(secretPrompt))
	big.Bytes = 4 * 300_000
	rw, ok := h.decide(big, meta("th", "t1"))
	wantRoute(t, rw, ok, cfg.Routes[cfg.Baseline])
}

func TestEngineRecoveryComparison(t *testing.T) {
	cfg := config.Default()
	cfg.Mode = config.ModeCost
	stronger := config.Route{Model: luna, Effort: config.EffortHigh}
	for engine, want := range map[EnginePreference]config.Route{EngineShadow: low, EngineAuto: stronger} {
		t.Run(string(engine), func(t *testing.T) {
			h := newHarness(t, cfg)
			h.apply(Command{Op: OpEngine, Session: "th", Engine: engine})
			h.asker.script(answer(tier("micro", 1)))
			m := meta("th", "t1")
			items := []responses.Item{userMsg(secretPrompt)}
			h.decide(req(low, items...), m)
			h.decide(req(low, repeatedCheck(items, "retry")...), m)
			d := h.last()
			if d.Reason != policy.ReasonEscalation || d.Route != want || d.TableRoute == nil || *d.TableRoute != low || d.AutoRoute == nil || *d.AutoRoute != stronger || h.asker.Calls() != 1 {
				t.Fatalf("recovery = %+v", d)
			}
		})
	}
}

func TestAutoDeferredTargetAcrossCompactionAndGrowth(t *testing.T) {
	cfg := config.Default()
	h := newHarness(t, cfg)
	h.apply(Command{Op: OpEngine, Session: "th", Engine: EngineAuto})
	h.asker.script(answer(tier("low", 1)), answer(tier("medium", .94)), answer(tier("medium", .94)), answer(tier("medium", .94)))
	r := cfg.Routes[config.TierLow]
	var items []responses.Item
	for _, turn := range []string{"a", "b", "c"} {
		items = append(items, userMsg(turn))
		m := meta("th", turn)
		h.decide(req(r, items...), m)
		r = h.last().Route
		h.reply(m, r.Model, 10000, 0)
	}
	if r.Model != luna || h.last().Tier != config.TierMedium {
		t.Fatalf("expected effort upgrade, got %+v", h.last())
	}
	m := meta("th", "d")
	h.decide(req(r, userMsg("summary")), m)
	if got := h.last().Route; got != r {
		t.Errorf("compaction changed %v to %v", r, got)
	}
	big := req(r, userMsg("summary"), call("read", "ls"), result("read", 0, "ok"))
	big.Bytes = 4 * 300_000
	h.decide(big, m)
	if got := h.last().Route; got != cfg.Routes[config.TierMedium] {
		t.Fatalf("context growth chose %v", got)
	}
}

func TestFailedReplacementWriteDoesNotReviveExpiredEffort(t *testing.T) {
	h := newHarness(t, testConfig(), func(d *Deps) { d.Classifier = nil })
	h.apply(Command{Op: OpEffort, Session: "th", EffortDelta: "up"})
	h.decide(req(medium, userMsg("a")), meta("th", "a"))
	h.engine.SettingsUpdated("th", debug)
	h.apply(Command{Op: OpPin, Session: "th", Tier: config.TierHigh})
	h.decide(req(debug, userMsg("a"), userMsg("b")), meta("th", "b"))
	rw, ok := h.decide(req(debug, userMsg("a"), userMsg("b"), userMsg("c")), meta("th", "c"))
	wantRoute(t, rw, ok, high)
}

func TestAutoUpgradeAfterSameModelDowngrade(t *testing.T) {
	cfg := config.Default()
	cfg.Mode = config.ModeCost
	mode := cfg.Modes[config.ModeCost]
	mode.Activities = map[config.Activity]map[config.Tier]*config.Route{config.ActivityDebug: {config.TierMedium: {Model: terra, Effort: config.EffortXHigh}}}
	cfg.Modes[config.ModeCost] = mode
	h := newHarness(t, cfg)
	h.apply(Command{Op: OpEngine, Session: "th", Engine: EngineAuto})
	r := cfg.Routes[config.TierLow]
	var items []responses.Item
	for i, activity := range []config.Activity{config.ActivityDebug, config.ActivityExplore, config.ActivityDebug, config.ActivityDebug, config.ActivityDebug} {
		a := withActivity(tier("medium", 1), activity, 1)
		h.asker.script(answer(continuing(a, 0)))
		items = append(items, userMsg(strconv.Itoa(i)))
		m := meta("th", strconv.Itoa(i))
		h.decide(req(r, items...), m)
		r = h.last().Route
		h.reply(m, r.Model, 1000, 0)
		if i == 0 && (r.Model != luna || r.Effort != config.EffortXHigh) {
			t.Fatalf("initial Auto upgrade = %v", r)
		}
		if i == 1 && r.Effort != config.EffortHigh {
			t.Fatalf("expected effort downgrade, got %v", r)
		}
	}
	if r.Effort != config.EffortXHigh {
		t.Fatalf("stale deferral blocked upgrade: %v", r)
	}
}

func TestLateEffortEchoDuringRestore(t *testing.T) {
	h := newHarness(t, testConfig(), func(d *Deps) { d.Classifier = nil })
	h.apply(Command{Op: OpEffort, Session: "th", EffortDelta: "up"})
	h.decide(req(medium, userMsg("a")), meta("th", "a"))
	h.decide(req(medium, userMsg("a"), userMsg("b")), meta("th", "b"))
	h.engine.SettingsUpdated("th", debug)
	if !h.engine.Resumed("th", debug) {
		t.Fatal("late echo caused manual hold")
	}
	rw, ok := h.decide(req(debug, userMsg("a"), userMsg("b"), userMsg("c")), meta("th", "c"))
	wantRoute(t, rw, ok, medium)
}

func TestQualityFallbackDoesNotUpgradeOnWeakerVote(t *testing.T) {
	cfg := config.Default()
	cfg.Mode = config.ModeQuality
	h := newHarness(t, cfg)
	h.apply(Command{Op: OpEngine, Session: "th", Engine: EngineAuto})
	h.asker.script(answer(withActivity(tier("medium", .94), config.ActivityExplore, .9)), answer(continuing(withActivity(tier("low", 1), config.ActivityExplore, .9), 1)))
	h.decide(req(cfg.Routes[config.TierLow], userMsg("a")), meta("th", "a"))
	r := h.last().Route
	if r.Model != luna || r.Effort != config.EffortXHigh {
		t.Fatalf("initial = %v", r)
	}
	h.reply(meta("th", "a"), luna, 10000, 0)
	h.decide(req(r, userMsg("a"), userMsg("b")), meta("th", "b"))
	if got := h.last().Route; got != r {
		t.Fatalf("weaker vote moved %v to %v", r, got)
	}
}

func TestVetoedReviewDoesNotDeferTheNextUpgrade(t *testing.T) {
	cfg := config.Default()
	cfg.Policy.ReviewEveryRequests = 1
	h := newHarness(t, cfg)
	h.apply(Command{Op: OpEngine, Session: "th", Engine: EngineAuto})
	h.apply(Command{Op: OpEffort, Session: "th", EffortDelta: "down"})
	explore := withActivity(tier("high", .94), config.ActivityExplore, 1)
	diagnose := continuing(withActivity(tier("high", .94), config.ActivityDebug, 1), 1)
	h.asker.script(answer(explore), answer(diagnose), answer(diagnose), answer(diagnose))
	r := cfg.Routes[config.TierMedium]
	items := []responses.Item{userMsg("a")}
	for _, id := range []string{"one", "two", "three"} {
		h.decide(req(r, items...), meta("th", "a"))
		h.engine.reviews.Wait()
		if h.last().Route != r {
			t.Fatalf("adjustment lost: %v", h.last().Route)
		}
		items = append(items, call(id, "ls"), result(id, 0, "ok"))
	}
	h.decide(req(r, append(items, userMsg("continue"))...), meta("th", "b"))
	if got := h.last().Route; got.Model != terra || got.Effort != config.EffortXHigh {
		t.Fatalf("next upgrade = %v", got)
	}
}

func TestConsecutiveEffortChangesWithPendingFooter(t *testing.T) {
	h := newHarness(t, testConfig(), func(d *Deps) { d.Classifier = nil })
	h.apply(Command{Op: OpEffort, Session: "th", EffortDelta: "up"})
	h.decide(req(medium, userMsg("a")), meta("th", "a"))
	h.engine.SettingsUpdated("th", debug)
	h.apply(Command{Op: OpEffort, Session: "th", EffortDelta: "down"})
	h.decide(req(debug, userMsg("a"), userMsg("b")), meta("th", "b"))
	h.decide(req(debug, userMsg("a"), userMsg("b"), userMsg("c")), meta("th", "c"))
	if !h.engine.Resumed("th", debug) {
		t.Fatal("previously acknowledged effort became a manual pick")
	}
	rw, ok := h.decide(req(debug, userMsg("a"), userMsg("b"), userMsg("c"), userMsg("d")), meta("th", "d"))
	wantRoute(t, rw, ok, medium)
	h.engine.SettingsUpdated("th", medium)
	if h.engine.Resumed("th", debug) {
		t.Fatal("actual user pick ignored after successful restore")
	}
}

func TestUnsyncedEffortDoesNotOverrideLaterSelection(t *testing.T) {
	h := newHarness(t, testConfig())
	h.asker.script(answer(mediumTier), answer(mediumTier), answer(mediumTier))
	h.apply(Command{Op: OpEffort, Session: "th", EffortDelta: "up"})
	h.decide(req(medium, userMsg("a")), meta("th", "a"))
	h.decide(req(medium, userMsg("a"), userMsg("b")), meta("th", "b"))
	rw, ok := h.decide(req(debug, userMsg("a"), userMsg("b"), userMsg("c")), meta("th", "c"))
	wantUnchanged(t, rw, ok)
	if h.engine.SnapshotFor("th").Mode != ModeManual {
		t.Fatal("manual selection not detected")
	}
}

func TestNativeEffortIsNotAnAcknowledgedWrite(t *testing.T) {
	h := newHarness(t, config.Default(), func(d *Deps) { d.Classifier = nil })
	items := []responses.Item{userMsg("a")}
	h.apply(Command{Op: OpPin, Session: "th", Tier: config.TierLow})
	h.decide(req(low, items...), meta("th", "a"))
	h.apply(Command{Op: OpEffort, Session: "th", EffortDelta: "down"})
	items = append(items, userMsg("b"))
	h.decide(req(low, items...), meta("th", "b"))
	h.apply(Command{Op: OpPin, Session: "th", Tier: config.TierHigh})
	items = append(items, userMsg("c"))
	h.decide(req(low, items...), meta("th", "c"))
	rw, ok := h.decide(req(low, append(items, userMsg("d"))...), meta("th", "d"))
	wantUnchanged(t, rw, ok)
}

func TestInheritedEffortRestoresAfterDefaultEcho(t *testing.T) {
	cfg := testConfig()
	implicit := config.Route{Model: medium.Model}
	cfg.Routes[config.TierMedium] = implicit
	h := newHarness(t, cfg)
	h.asker.script(answer(mediumTier), answer(mediumTier))
	h.apply(Command{Op: OpEffort, Session: "th", EffortDelta: "up"})
	base := config.Route{Model: medium.Model, Effort: config.EffortLow}
	h.decide(req(base, userMsg("a")), meta("th", "a"))
	h.engine.SettingsUpdated("th", implicit)
	rw, ok := h.decide(req(medium, userMsg("a"), userMsg("b")), meta("th", "b"))
	wantRoute(t, rw, ok, base)
}

func TestReconnectBeforePinWriteAcknowledgement(t *testing.T) {
	h := newHarness(t, testConfig())
	h.apply(Command{Op: OpPin, Session: "th", Tier: config.TierLow})
	h.decide(req(medium, userMsg("a")), meta("th", "a"))
	h.engine.SettingsUpdated("th", low)
	h.apply(Command{Op: OpPin, Session: "th", Tier: config.TierHigh})
	h.decide(req(low, userMsg("a"), userMsg("b")), meta("th", "b"))
	if !h.engine.Resumed("th", low) {
		t.Fatal("previous footer became manual while pin write was pending")
	}
}

func TestRepeatedEffortEchoWithoutNotification(t *testing.T) {
	h := newHarness(t, testConfig(), func(d *Deps) { d.Classifier = nil })
	h.apply(Command{Op: OpEffort, Session: "th", EffortDelta: "up"})
	items := []responses.Item{userMsg("a")}
	h.decide(req(medium, items...), meta("th", "a"))
	for _, id := range []string{"b", "c"} {
		items = append(items, userMsg(id))
		rw, ok := h.decide(req(debug, items...), meta("th", id))
		wantRoute(t, rw, ok, medium)
	}
}
