package tui

import (
	"slices"
	"testing"

	"github.com/alexei-led/codex-router/internal/route"
)

func TestEngineAndEffortControlsSendSessionCommands(t *testing.T) {
	tests := []struct {
		name string
		tab  Tab
		keys []string
		want route.Command
	}{
		{"shadow engine", TabPolicy, []string{"e", "2"}, route.Command{Op: route.OpEngine, Session: testSession, Engine: route.EngineShadow}},
		{"auto engine", TabPolicy, []string{"e", "3"}, route.Command{Op: route.OpEngine, Session: testSession, Engine: route.EngineAuto}},
		{"clear engine override", TabPolicy, []string{"e", "4"}, route.Command{Op: route.OpEngine, Session: testSession, Engine: route.EngineDefault}},
		{"raise next effort", TabSessions, []string{"+"}, route.Command{Op: route.OpEffort, Session: testSession, EffortDelta: "up"}},
		{"lower next effort", TabSessions, []string{"-"}, route.Command{Op: route.OpEffort, Session: testSession, EffortDelta: "down"}},
		{"cancel next effort", TabSessions, []string{"="}, route.Command{Op: route.OpEffort, Session: testSession, EffortDelta: "cancel"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m, f := connected(t, fixture())
			m.tab = tt.tab
			pressAll(m, tt.keys...)
			if got := f.sentCmds(); !slices.Equal(got, []route.Command{tt.want}) {
				t.Fatalf("sent %+v, want %+v", got, tt.want)
			}
		})
	}
}
