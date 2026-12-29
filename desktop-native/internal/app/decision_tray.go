//go:build !js

package app

import (
	"fmt"

	"github.com/egoist/mygo"

	"github.com/yetone/alma/desktop-native/internal/i18n"
)

func (a *App) decisionTrayLabel() string {
	if a.decisions == nil || !a.decisions.hasPending() {
		return ""
	}
	return a.decisions.trayLabel(a.decisionPrefs().showBadge)
}

func (c *decisionController) trayLabel(showBadge bool) string {
	count := 0
	for i := range c.items {
		if !decisionExpired(&c.items[i]) {
			count++
		}
	}
	// Tool approvals wait with no timeout, so they all count.
	count += len(c.approvalList())
	if count == 0 {
		return ""
	}
	label := i18n.T("decision.trayPending", "Pending decisions")
	if showBadge {
		label += fmt.Sprintf(" (%d)", count)
	}
	return label
}

// decisionTrayKey is the tray menu key suffix of the pending-decisions entry:
// the menu is rebuilt when the entry appears, changes count or goes away.
func (a *App) decisionTrayKey() string {
	if label := a.decisionTrayLabel(); label != "" {
		return "+" + label
	}
	return ""
}

// decisionTrayTip appends the pending-decisions count to the tray tooltip.
func (a *App) decisionTrayTip(tip string) string {
	if label := a.decisionTrayLabel(); label != "" {
		return tip + " • " + label
	}
	return tip
}

// decisionTrayItems puts the pending-decisions entry right after Quick Chat
// and leaves the rest of the tray menu as it was.
func (a *App) decisionTrayItems(items []*mygo.MenuItem) []*mygo.MenuItem {
	label := a.decisionTrayLabel()
	if label == "" {
		return items
	}
	at := min(len(items), 2)
	out := make([]*mygo.MenuItem, 0, len(items)+1)
	out = append(out, items[:at]...)
	out = append(out, &mygo.MenuItem{Label: label, Click: func(*mygo.MenuItem, *mygo.Window) {
		a.update(a.decisionTrayOpen)
	}})
	return append(out, items[at:]...)
}

func (a *App) decisionTrayOpen() {
	a.decisionOpen("", true)
}
