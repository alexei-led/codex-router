package route

import (
	"testing"

	"github.com/alexei-led/codex-router/internal/config"
)

func TestPassThroughCompactionClearsAwaitingAndKeepsLaterRoute(t *testing.T) {
	h := newHarness(t, testConfig())
	if err := h.engine.Apply(Command{Op: OpPin, Session: "th", Tier: config.TierLow}); err != nil {
		t.Fatal(err)
	}

	m := meta("th", "t1")
	first, firstOK := h.decide(req(medium, userMsg(secretPrompt)), m)
	wantRoute(t, first, firstOK, low)

	compact := compaction("th", "t1")
	h.engine.PassThrough(compact)
	h.reply(compact, medium.Model, 1000, 0)
	if got := h.engine.SnapshotFor("th").Stats.Replies; got != 0 {
		t.Fatalf("compaction reply counted as routed: replies = %d, want 0", got)
	}

	later := req(medium, userMsg(secretPrompt), call("c1", "ls"), result("c1", 0, "a.go"))
	rw, ok := h.decide(later, m)
	wantRoute(t, rw, ok, low)
	h.reply(m, rw.Model, 1000, 0)
	if got := h.engine.SnapshotFor("th").Stats.Replies; got != 1 {
		t.Fatalf("later user-step replies = %d, want 1", got)
	}
	if len(h.sink.Decisions()) != 2 {
		t.Fatalf("decisions = %d, want first and later user-step decisions", len(h.sink.Decisions()))
	}
}

func TestNativeUserStepPassThroughUpdatesContextWithoutCountingReply(t *testing.T) {
	h := newHarness(t, testConfig())
	h.apply(Command{Op: OpPin, Session: "th", Tier: config.TierLow})
	first := meta("th", "t1")
	first.RequestID = "r1"
	h.decide(req(medium, userMsg(secretPrompt)), first)
	h.reply(first, low.Model, 1000, 0)
	native := meta("th", "t2")
	native.RequestID = "r2"
	h.engine.PassThrough(native)
	h.reply(native, medium.Model, 4000, 1000)
	th := h.engine.lookup("th")
	if th.lastTotal != 4100 || !th.measured {
		t.Fatalf("native usage not observed: total %d measured %v", th.lastTotal, th.measured)
	}
	if got := h.engine.SnapshotFor("th").Stats.Replies; got != 1 {
		t.Fatalf("routed replies = %d, want 1", got)
	}
}
