package tui

import (
	"github.com/alexei-led/codex-router/internal/config"
	"github.com/alexei-led/codex-router/internal/route"
)

type actionKind int

const (
	actNone   actionKind = iota
	actTab               // show view
	actSelect            // list row: select, then open
	actPin               // pin tier, or unpin it when pinned
	actUnpin             // clear the pin
	actMode              // set or clear the focused session's routing mode
	actEngine            // set the focused session's routing engine
	actEffort            // adjust or cancel the next effort
	actKey               // run the binding named key
	actClose             // close the open popover or help overlay
)

// action is what a click does.
type action struct {
	kind    actionKind
	tab     Tab
	session string
	tier    config.Tier
	mode    config.RoutingMode
	engine  route.EnginePreference
	delta   string
	key     string
}

// zone is a clickable span of one screen row, x0 inclusive, x1 exclusive, in
// the cell widths the canvas cuts lines by.
type zone struct {
	action action
	row    int
	x0, x1 int
}

// hit finds the action under the cell (x, y); the first zone wins.
func hit(zones []zone, x, y int) (action, bool) {
	for _, z := range zones {
		if z.row == y && x >= z.x0 && x < z.x1 {
			return z.action, true
		}
	}
	return action{}, false
}
