package control

import (
	"slices"
	"testing"

	"github.com/alexei-led/codex-router/internal/route"
)

func TestEngineAndEffortCommandsRoundTripThroughSocket(t *testing.T) {
	h := newHandler()
	_, path := startServer(t, h)
	client := dial(t, path)
	commands := []route.Command{
		{Op: route.OpEngine, Session: sid("thread"), Engine: route.EngineShadow},
		{Op: route.OpEffort, Session: sid("thread"), EffortDelta: "up"},
	}
	for _, command := range commands {
		if err := client.Send(command); err != nil {
			t.Fatalf("send %s: %v", command.Op, err)
		}
	}
	if got := h.appliedCmds(); len(got) != len(commands) || !slices.EqualFunc(got, commands, func(a, b route.Command) bool {
		return a.Op == b.Op && a.Session == "thread" && a.Engine == b.Engine && a.EffortDelta == b.EffortDelta
	}) {
		t.Fatalf("applied commands = %+v, want %+v with the session translated", got, commands)
	}
}
