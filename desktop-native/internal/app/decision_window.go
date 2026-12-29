//go:build !js

package app

import "github.com/egoist/mygo"

// decisionQueueChanged runs on the UI thread. Only the first snapshot of a
// nonempty queue may raise the panel. Blur, Esc, reconnect and later arrivals
// leave that opportunity spent until the queue drains.
func (a *App) decisionQueueChanged() {
	if a.qw.quick || a.nwExtra() || a.rc.parent != nil {
		return
	}
	if a.decisions != nil && a.win != nil {
		defer a.decisionNotifyChanged()
		a.invalidateAll()
		for child := range a.nw.kids {
			child.invalidateAll()
		}
		if panel := a.qw.qc; panel != nil && panel.win != nil && !panel.win.IsDestroyed() && !panel.decision {
			panel.win.Invalidate()
		}
	}
	q := a.qw.qc
	if q != nil {
		q.app.decisions = a.decisions
	}
	pending := a.decisions != nil && len(a.decisions.items) > 0
	first := pending && !a.qw.decisionPending
	a.qw.decisionPending = pending
	if q != nil && q.decision {
		if !pending {
			q.app.decisionHide()
		} else if q.win != nil {
			q.win.Invalidate()
		}
		return
	}
	if !first || !a.decisions.online || a.win == nil || a.win.IsDestroyed() || a.menus.sys.quitting {
		return
	}
	if !a.decisionAuto(mygo.FocusedWindow()) {
		return
	}
	if q != nil && q.win != nil && q.win.IsVisible() {
		return // even an unfocused ambient chat may have a draft
	}
	a.decisionShow()
}

// The shortcut and tray both restore pending decisions, including a queue
// dismissed earlier. Normal chat keeps its existing per-window owner.
func (a *App) decisionManual() bool {
	r := a.nwRoot()
	if r.decisions == nil || len(r.decisions.items) == 0 {
		return false
	}
	r.qw.decisionPending = true
	r.decisionShow()
	return true
}

func (a *App) decisionShow() {
	q := a.qw.qc
	if q == nil || q.win == nil || q.win.IsDestroyed() {
		q = a.qwQcCreateHidden()
		if q == nil {
			return
		}
	}
	if !q.decision {
		a.decisionCaptureFocus()
	}
	q.app.decisions = a.decisions
	q.enterDecision(q.win.Size())
	q.win.Invalidate()
	if !q.win.IsVisible() {
		q.win.Show()
	} else if !q.win.IsFocused() {
		q.win.Focus()
	}
}

// Snapshot only on entry. Repeated shortcuts and overview resizes must
// never replace the saved chat geometry or ambient preference.
func (q *qwQc) enterDecision(width, height int) {
	if q.decision {
		return
	}
	q.showSeq++
	q.decision = true
	q.app.qw.focus = false
	q.chatSize = qwQcSize{Width: width, Height: height}
	q.chatClick = q.click
	if q.click {
		q.setClick(false)
	}
}

// Keep both drafts in their owners. Release focus only while the panel
// still owns it and the original target can be verified.
func (a *App) decisionHide() {
	q := a.qwQcSelf()
	if q == nil || q.app != a || !q.decision {
		return
	}
	if a.qw.parent != nil && q.win != nil && !q.win.IsDestroyed() {
		if release := a.qw.parent.decisionReleaseFocus(); release != nil {
			defer release()
		}
	}
	q.showSeq++
	q.decision = false
	if q.win != nil && !q.win.IsDestroyed() {
		q.win.Hide()
		if s := q.chatSize; s.Width > 0 && s.Height > 0 {
			q.win.SetSize(s.Width, s.Height)
		}
	}
	if q.chatClick {
		q.setClick(true)
	}
}
