//go:build !js

package app

import (
	"time"

	"github.com/egoist/mygo"

	"github.com/yetone/alma/desktop-native/internal/api"
	"github.com/yetone/alma/desktop-native/internal/i18n"
)

// Owned by the root UI thread. A request stays in the map across snapshot
// replays and reconnects. Only newly arrived requests enter the next burst.
type decisionAlerts struct {
	instance string
	pending  map[string]bool
	timer    *time.Timer
}

func (c *decisionController) alertLive() bool {
	return c.online && (c.connection == nil || c.connection.live())
}

func (c *decisionController) collectAlerts(enabled, presented bool) bool {
	s := &c.alerts
	if s.instance != c.instance {
		if s.timer != nil {
			s.timer.Stop()
		}
		*s = decisionAlerts{instance: c.instance}
	}
	next := make(map[string]bool, len(c.items))
	waiting := false
	for _, item := range c.items {
		id := item.RequestID
		if id == "" || decisionExpired(&item) {
			continue
		}
		queued, seen := s.pending[id]
		next[id] = enabled && !presented && (!seen || queued)
		waiting = waiting || next[id]
	}
	s.pending = next
	if !waiting && s.timer != nil {
		s.timer.Stop()
		s.timer = nil
	}
	return waiting && s.timer == nil && c.alertLive()
}

func (a *App) decisionPresented() bool {
	q := a.qw.qc
	return q != nil && q.decision && q.win != nil && !q.win.IsDestroyed() && decisionPanelActive(q.win)
}

// A compositor can show the panel but deny keyboard activation.
func decisionPanelActive(w interface {
	IsVisible() bool
	IsFocused() bool
}) bool {
	return w.IsVisible() && w.IsFocused()
}

// Settings also renders the reminder through w7SettingsPluginUI's toaster.
func (a *App) decisionReminderVisible() bool {
	return a.decisionReminderAt(mygo.FocusedWindow())
}

func (a *App) decisionReminderAt(w *mygo.Window) bool {
	if w == nil {
		return false
	}
	if w == a.win || w == a.sw.win {
		return !a.rcRemote() && (w == a.sw.win || !a.gwcHideChrome())
	}
	if q := a.qw.qc; q != nil && w == q.win {
		return !q.decision
	}
	for child := range a.nw.kids {
		if (child.win == w || child.sw.win == w) && !child.rcRemote() && (w == child.sw.win || !child.gwcHideChrome()) {
			return true
		}
	}
	return false
}

// Called after the root has attempted presentation. Check again at delivery
// because the native window may only become visible on a later frame.
func (a *App) decisionNotifyChanged() {
	a.menusTrayMenu()
	c := a.decisions
	if c == nil || a.win == nil || a.win.IsDestroyed() || a.menus.sys.quitting {
		return
	}
	ready := func() bool {
		return c.collectAlerts(a.decisionPrefs().notifications, a.decisionPresented() || a.decisionReminderVisible())
	}
	if ready() {
		c.scheduleAlert(func() {
			if !a.menus.sys.quitting && c.alertLive() && ready() {
				a.qwNtNotify(c.takeAlert(a.decisionSourceAvailable, a.decisionOpen, a.decisionOpenSource))
			}
		})
	}
}

func (c *decisionController) scheduleAlert(deliver func()) {
	a := c.root
	// Use a fixed window so a continuous stream cannot postpone delivery.
	var timer *time.Timer
	timer = time.AfterFunc(350*time.Millisecond, func() {
		a.update(func() {
			if a.decisions != c || c.alerts.timer != timer {
				return
			}
			c.alerts.timer = nil
			deliver()
		})
	})
	c.alerts.timer = timer
}

// Revalidate on click, including the service lifetime. A merged notification
// may open the overview only while a member of its original batch is live.
func (c *decisionController) alertItem(instance string, ids []string) *api.DecisionItem {
	if c.root.decisions != c || c.instance != instance || !c.alertLive() || c.root.menus.sys.quitting {
		return nil
	}
	for i := range c.items {
		item := &c.items[i]
		for _, id := range ids {
			if item.RequestID == id && !decisionExpired(item) {
				return item
			}
		}
	}
	return nil
}

func (c *decisionController) takeAlert(sourceAvailable func(api.DecisionItem) bool, open func(string, bool) bool, source func(string) bool) qwNtNotification {
	instance := c.instance
	var ids []string
	for id, queued := range c.alerts.pending {
		if queued {
			ids = append(ids, id)
			c.alerts.pending[id] = false
		}
	}
	// Keep agent-supplied questions and session details off the lock screen.
	n := qwNtNotification{
		Title:   i18n.T("decision.notificationTitle", "Decision requested"),
		Message: i18n.T("decision.notificationBody", "A decision is waiting for your answer."),
		CTA:     i18n.T("decision.answerNow", "Answer now"),
	}
	if len(ids) > 1 {
		n.Message = i18n.T("decision.notificationBatch", "New decisions ({{count}})", "count", len(ids))
		n.CTA = i18n.T("decision.openOverview", "Open overview")
	} else if item := c.alertItem(instance, ids); item != nil && sourceAvailable(*item) {
		n.Actions = []qwNtAction{{ID: "source", Label: i18n.T("decision.viewSession", "View session")}}
	}
	n.OnClick = func() {
		if item := c.alertItem(instance, ids); item != nil {
			if len(ids) > 1 {
				open("", true)
			} else {
				open(item.RequestID, false)
			}
		}
	}
	n.OnAction = func(action string) {
		if action != "source" || len(n.Actions) == 0 {
			return
		}
		if item := c.alertItem(instance, ids); item != nil && sourceAvailable(*item) {
			source(item.RequestID)
		}
	}
	return n
}
