//go:build !js

package app

import (
	"strings"
	"time"
	"unicode"

	"github.com/egoist/mygo/ui"
	"github.com/yetone/alma/desktop-native/internal/api"
	"github.com/yetone/alma/desktop-native/internal/herdr"
	"github.com/yetone/alma/desktop-native/internal/i18n"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

// Only the local sidecar's already running store can identify a pane. Store()
// would start a connection on demand, even for an untrusted source hint.
func (a *App) decisionHerdrState() herdr.State {
	if a.hds.reg != nil && a.hdsHerdrOn() {
		if store := a.hds.reg.Running(herdr.LocalHostID); store != nil {
			return store.State()
		}
	}
	return herdr.State{}
}

// Both HERDR_PANE_ID and the adapter's hc:<HC_TERMINAL_ID> are snapshot
// primary keys. Never strip the namespace or guess from a title or agent.
func decisionSourceRoute(item api.DecisionItem, threads []api.Thread, state herdr.State) string {
	id := item.SessionID
	if id == "" || id == "hc:" || strings.ContainsAny(id, `/\?#`) || strings.IndexFunc(id, unicode.IsSpace) >= 0 || strings.IndexFunc(id, unicode.IsControl) >= 0 {
		return ""
	}
	var route string
	if !strings.HasPrefix(id, "hc:") {
		for i := range threads {
			if threads[i].ID == id {
				route = threads[i].ID
				break
			}
		}
	}
	for i := range state.Snapshot.Panes {
		pane := &state.Snapshot.Panes[i]
		if pane.ID != id {
			continue
		}
		if route != "" || !state.Live || !state.Connected || !state.HerdrOnline || pane.Sleeping || pane.Disconnected != nil || strings.EqualFold(item.SourceAgent, "Alma") {
			return ""
		}
		route = herdr.PaneRoute(herdr.LocalHostID, pane.ID)
	}
	return route
}

func (a *App) decisionRoute(item api.DecisionItem) string {
	if a == nil || a.rcRemote() || a.gd1IsClientOnly() || decisionExpired(&item) {
		return ""
	}
	var threads []api.Thread
	if a.hdsAlmaOn() {
		threads = a.threads
	}
	return decisionSourceRoute(item, threads, a.decisionHerdrState())
}

func (a *App) decisionSourceAvailable(item api.DecisionItem) bool {
	return a.decisionRoute(item) != ""
}

// Called only on an explicit card or notification action. Re-resolve both
// the request and the local destination, leaving the draft and queue intact.
func (a *App) decisionOpenSource(id string) bool {
	dc := a.decisions
	if dc == nil || id == "" {
		return false
	}
	item := dc.alertItem(dc.instance, []string{id})
	if item == nil {
		return false
	}
	route := a.decisionRoute(*item)
	if route == "" || a.win == nil || a.win.IsDestroyed() {
		return false
	}
	if q := a.qw.qc; q != nil && q.decision {
		dc.focus.clear()
		q.app.decisionHide()
	}
	if a.rc.sel != "" || a.rc.pending != "" {
		a.rcPick(herdr.LocalHostID, true)
	}
	a.navigate(route)
	if _, _, pane := herdr.AgentsRoute(route); pane {
		a.ntFollowAgent(route)
	} else {
		a.ntFollowThread(route)
	}
	a.menusShowWindow()
	return true
}

func (a *App) decisionReminder(c *ui.Context, p *theme.Palette) {
	if a.rcRemote() {
		return
	}
	root := a.nwRoot()
	if a.qw.parent != nil {
		root = a.qw.parent.nwRoot()
	}
	dc := root.decisions
	if dc == nil || len(dc.items) == 0 || !dc.alertLive() || root.decisionPresented() {
		return
	}
	current := ""
	if !n4Ctx.settings && !a.qw.quick && a.rc.sel == "" {
		current = a.cvRoute()
	}
	var local, total int
	var id string
	for i := range dc.items {
		item := &dc.items[i]
		if item.RequestID == "" || decisionExpired(item) {
			continue
		}
		total++
		if !item.ExpiresAt.IsZero() {
			c.After(time.Until(item.ExpiresAt))
		}
		if total == 1 {
			id = item.RequestID
		}
		if current != "" && root.decisionRoute(*item) == current {
			local++
			if local == 1 {
				id = item.RequestID
			}
		}
	}
	if total == 0 {
		return
	}
	ui.Overlay(c, func() {
		row := ui.Row(c.Key("decision-reminder")).Absolute().Top(48).End(16).Gap(4).Padding(4).Radius(radiusMd).Background(p.Card).Border(1, p.Border)
		row.Children(func() {
			if local > 0 {
				label := i18n.T("decision.answerHere", "Answer here")
				if qwShareButton(c.Key(id), p, true, true, nil, label, false).Clicked() {
					root.decisionOpen(id, false)
				}
			}
			if local == 0 || total > 1 {
				label := i18n.T("decision.answerNow", "Answer now")
				if total > 1 {
					label = i18n.T("decision.openOverview", "Open overview")
				}
				if root.decisionPrefs().showBadge {
					label += " · " + itoa(total)
				}
				if qwShareButton(c.Key("queue"), p, false, true, nil, label, false).Clicked() {
					if total > 1 {
						root.decisionOpen("", true)
					} else {
						root.decisionOpen(id, false)
					}
				}
			}
		})
	})
}

func (a *App) decisionBadge(c *ui.Context, p *theme.Palette, route string) {
	if a.rcRemote() {
		return
	}
	root := a.nwRoot()
	dc := root.decisions
	if dc == nil || len(dc.items) == 0 || !dc.alertLive() || !root.decisionPrefs().showBadge {
		return
	}
	_, pane, _ := herdr.AgentsRoute(route)
	count := 0
	for _, item := range dc.items {
		if item.RequestID != "" && (item.SessionID == route || item.SessionID == pane) && root.decisionRoute(item) == route {
			count++
		}
	}
	if count > 0 {
		ui.Text(c, itoa(count)).Shrink(0).FontSize(textXs).Padding(1, 5).Radius(radiusSm).Background(p.Primary).TextColor(p.PrimaryForeground).
			Tooltip(i18n.T("decision.pending", "pending"))
	}
}
