//go:build !js

package app

import "github.com/egoist/mygo"

func (root *App) decisionCanRestoreFocus() bool {
	return !root.menus.sys.quitting && root.win != nil && !root.win.IsDestroyed() && root.decisionPrefs().restoreFocus
}

func (root *App) decisionCaptureFocus() {
	c, q := root.decisions, root.qw.qc
	if c == nil {
		return
	}
	f := &c.focus
	if q != nil && q.decision && q.win != nil && !q.win.IsDestroyed() && q.win.IsFocused() {
		return // repeated shortcut
	}
	f.clear()
	if q == nil || q.win == nil || q.win.IsDestroyed() || q.win.IsFocused() || !root.decisionCanRestoreFocus() {
		return
	}
	// Keep the exact window, including an extra conversation or Herdr host.
	// Its control/pane selection belongs to the window and may have changed.
	var target *mygo.Window
	for _, w := range mygo.Windows() {
		if w != q.win && !w.IsDestroyed() && w.IsFocused() {
			target = w
			break
		}
	}
	f.captureNative(q.win, target)
	if f.restore != nil {
		f.offBlur = q.win.OnBlur(f.clear)
		f.offClosed = q.win.OnClosed(f.clear)
	}
}

// Called immediately before Hide. Run the returned function synchronously
// afterwards, once the OS has had its first choice of successor.
func (root *App) decisionReleaseFocus() func() {
	c, q := root.decisions, root.qw.qc
	if c == nil {
		return nil
	}
	if c.focus.restore == nil || q == nil || q.win == nil || q.win.IsDestroyed() {
		c.focus.clear()
		return nil
	}
	panel := q.win
	focused := panel.IsVisible() && panel.IsFocused()
	return c.focus.release(len(c.items) > 0, focused, root.decisionCanRestoreFocus(), func() bool {
		return root.decisions == c && root.qw.qc == q && !q.decision && q.win == panel &&
			!panel.IsDestroyed() && !panel.IsVisible() && root.decisionCanRestoreFocus()
	})
}

func decisionTargetLive(w *mygo.Window) bool {
	return w != nil && !w.IsDestroyed() && w.IsVisible() && !w.IsMinimized()
}
