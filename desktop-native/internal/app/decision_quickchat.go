package app

import (
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

// The shared panel has one chat to restore and one generation of UI callbacks.
type decisionPanel struct {
	decision  bool
	chatSize  qwQcSize
	chatClick bool
	showSeq   uint64
}

// Capture the owner and generation before scheduling. Checking the mode alone
// would accept a late callback after a complete chat → decision → chat cycle.
func (a *App) panelCallback(fn func(*qwQc)) func() {
	q := a.qwQcSelf()
	if q == nil || q.app != a {
		return func() {}
	}
	seq := q.showSeq
	return func() {
		if a.qwQcSelf() == q && q.showSeq == seq && (q.win == nil || !q.win.IsDestroyed()) {
			fn(q)
		}
	}
}

func (q *qwQc) showChat() {
	q.showSeq++
	q.app.qw.parent.hbCaptureThen(q.app.panelCallback(func(q *qwQc) {
		if q.win == nil || q.decision {
			return
		}
		q.win.Show()
		q.win.Focus()
		q.app.qwQcFocusSoon()
	}))
}

func (a *App) decisionBlur(chat func(*qwQc)) {
	a.update(a.panelCallback(func(q *qwQc) {
		if q.win != nil && q.win.IsFocused() {
			return
		}
		if !a.dismissDecision() && q.win != nil {
			chat(q)
		}
	}))
}

func (a *App) dismissDecision() bool {
	if q := a.qwQcSelf(); q != nil && q.app == a && q.decision {
		a.decisionHide()
		return true
	}
	return false
}

// Never persist the decision layout as the chat size, even on quit.
func (q *qwQc) decisionClosing(e *mygo.CloseEvent) bool {
	if !q.decision {
		q.showSeq++ // cancel capture before the native close completes
		return false
	}
	if !q.app.qw.parent.menus.sys.quitting {
		e.PreventDefault()
		q.app.decisionHide()
	}
	return true
}

// A local shortcut can switch modes in this frame. Dispatch it before
// processing chat keys so it cannot also close or clear the composer.
func (a *App) decisionPanelView(c *ui.Context, q *qwQc) bool {
	if q == nil || !q.decision {
		a.w8QcKeys(c)
	}
	if q != nil && q.decision {
		a.decisionView(c)
		return true
	}
	return false
}

func (a *App) qwQcShortcut() {
	if p := a.qw.parent; p != nil && p.decisionManual() {
		return
	}
	a.qwQcClose()
}
