//go:build !js

package app

import (
	"time"

	"github.com/egoist/mygo"
)

func (p decisionPreferences) auto(foreground, editing bool) bool {
	if p.popupPolicy == "manual" {
		return false
	}
	return !foreground || (p.popupPolicy == "always" && !editing)
}

func (a *App) decisionAuto(w *mygo.Window) bool {
	return a.decisionAutoWith(w, a.decisionPrefs())
}

func (a *App) decisionAutoWith(w *mygo.Window, prefs decisionPreferences) bool {
	if w == nil {
		return prefs.auto(false, false)
	}
	var target *App
	if a.win == w {
		target = a
	} else {
		for child := range a.nw.kids {
			if child.win == w {
				target = child
				break
			}
		}
	}
	// An unidentified focused surface may own a settings field, modal or editor.
	// Terminal input is forwarded to the pane outside MyGo's TextInput.
	busy := target == nil || target.decisionEditing || target.draft[target.current] != "" ||
		target.renaming != "" || target.pal.open || target.rcRemote() || target.rc.sel != "" || target.hds.shownPane != ""
	return prefs.auto(true, busy)
}

// Reject stale actions without falling through to a different queue item.
// A tool approval needs no decision service and never expires.
func (dc *decisionController) presentationTarget(id string, now time.Time) bool {
	if dc == nil || dc.connection != nil && !dc.connection.live() {
		return false
	}
	for _, item := range dc.items {
		if dc.online && (id == "" || id == item.RequestID) && now.Before(item.ExpiresAt) {
			return true
		}
	}
	for _, r := range dc.approvalList() {
		if id == "" || id == r.RequestID {
			return true
		}
	}
	return false
}

func (a *App) decisionOpen(id string, overview bool) bool {
	root := a.nwRoot()
	dc := root.decisions
	if !dc.presentationTarget(id, time.Now()) || root.win == nil || root.win.IsDestroyed() || root.menus.sys.quitting {
		return false
	}
	if id != "" {
		dc.current = id
	}
	dc.overview = overview && len(dc.items) > 1
	return root.decisionManual()
}
