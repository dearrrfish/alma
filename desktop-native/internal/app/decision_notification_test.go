//go:build !js

package app

import (
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/egoist/mygo"
	"github.com/yetone/alma/desktop-native/internal/api"
)

func TestDecisionNotificationSettings(t *testing.T) {
	a := &App{}
	a.sw.win = new(mygo.Window)
	if !a.decisionReminderAt(a.sw.win) || a.decisionReminderAt(nil) || a.decisionReminderAt(new(mygo.Window)) {
		t.Fatal("only a focused surface with an in-app reminder should suppress the fallback")
	}
}

func TestDecisionNotificationBurst(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := newTestDecisionQueue(t)
		c.root.rc.parent = &App{} // no system wake hooks in the headless event loop
		// Mirror win.Update: timer callbacks enqueue work for the UI owner.
		posted := make(chan func(), 2)
		c.root.post = func(fn func()) { posted <- fn }
		drain := func() {
			synctest.Wait()
			if len(posted) != 1 {
				t.Fatalf("expected one posted callback, got %d", len(posted))
			}
			(<-posted)()
		}
		var sent []qwNtNotification
		var calls int
		deliver := func() {
			if c.collectAlerts(true, false) {
				n := c.takeAlert(func(api.DecisionItem) bool { return true }, func(id string, overview bool) bool {
					if id != "" || !overview {
						t.Errorf("unexpected batch target %q, overview=%v", id, overview)
					}
					calls++
					return true
				}, nil)
				sent = append(sent, n)
			}
		}
		c.apply(decisionSnapshot(1, "first"))
		if !c.collectAlerts(true, false) {
			t.Fatal("failed presentation must fall back to a notification")
		}
		c.scheduleAlert(deliver)
		time.Sleep(200 * time.Millisecond)
		c.apply(decisionSnapshot(2, "first", "second", "ended"))
		if c.collectAlerts(true, false) {
			t.Fatal("second arrival started another timer")
		}
		c.apply(decisionSnapshot(3, "first", "second"))
		time.Sleep(200 * time.Millisecond)
		drain()
		if len(sent) != 1 || !strings.Contains(sent[0].Message, "2") || len(sent[0].Actions) != 0 {
			t.Fatalf("burst did not coalesce live requests: %+v", sent)
		}
		c.items = c.items[1:]
		sent[0].OnClick()
		c.apply(decisionSnapshot(4, "unrelated"))
		sent[0].OnClick()
		if calls != 1 {
			t.Fatalf("stale batch opened unrelated queue: %d calls", calls)
		}
		// Late focus cancels even an already posted timer. Its callback must
		// leave the next burst's timer intact.
		if !c.collectAlerts(true, false) {
			t.Fatal("missing new burst")
		}
		c.scheduleAlert(func() { t.Fatal("cancelled alert fired") })
		time.Sleep(400 * time.Millisecond)
		c.collectAlerts(true, true)
		c.apply(decisionSnapshot(5, "next"))
		if !c.collectAlerts(true, false) {
			t.Fatal("cancelled timer blocked next burst")
		}
		fired := false
		c.scheduleAlert(func() { fired = true })
		drain()
		time.Sleep(400 * time.Millisecond)
		drain()
		if !fired {
			t.Fatal("stale callback suppressed next burst")
		}
	})
}

type decisionTestPanelState struct{ visible, focused bool }

func (p decisionTestPanelState) IsVisible() bool { return p.visible }
func (p decisionTestPanelState) IsFocused() bool { return p.focused }

func TestDecisionNotificationFocusDenied(t *testing.T) {
	c := newTestDecisionQueue(t)
	c.apply(decisionSnapshot(1, "a"))
	panel := decisionTestPanelState{visible: true}
	if !c.collectAlerts(true, decisionPanelActive(panel)) {
		t.Fatal("visible panel without activation swallowed the fallback")
	}
	panel.focused = true
	if c.collectAlerts(true, decisionPanelActive(panel)) {
		t.Fatal("focused decision panel would also send a notification")
	}
	panel.visible = false
	if decisionPanelActive(panel) {
		t.Fatal("hidden panel with stale focus was considered active")
	}
}

func TestDecisionNotificationPresentation(t *testing.T) {
	c := newTestDecisionQueue(t)
	c.apply(decisionSnapshot(1, "a"))
	if c.collectAlerts(true, true) || c.collectAlerts(true, false) {
		t.Fatal("successful popup or foreground reminder repeated after dismissal")
	}
	c.apply(decisionSnapshot(2, "a", "b"))
	if !c.collectAlerts(true, false) || c.collectAlerts(true, true) || c.collectAlerts(true, false) {
		t.Fatal("late focus did not suppress the scheduled alert")
	}
	c.apply(decisionSnapshot(3, "a", "b", "c"))
	if c.collectAlerts(false, false) || c.collectAlerts(true, false) {
		t.Fatal("enabling notifications replayed the queue")
	}
}

func TestDecisionNotificationActions(t *testing.T) {
	c := newTestDecisionQueue(t)
	c.apply(decisionSnapshot(1, "a"))
	c.collectAlerts(true, true)
	c.apply(decisionSnapshot(2, "a", "b"))
	c.items[1].Question = "private question"
	if !c.collectAlerts(true, false) {
		t.Fatal("second arrival was lost")
	}
	var opened, viewed []string
	available := true
	n := c.takeAlert(func(api.DecisionItem) bool { return available }, func(id string, overview bool) bool {
		if overview {
			t.Error("single arrival opened overview")
		}
		opened = append(opened, id)
		return true
	}, func(id string) bool {
		viewed = append(viewed, id)
		return true
	})
	if strings.Contains(n.Message, "private question") || n.OnDismiss != nil || len(n.Actions) != 1 || n.CTA == "" {
		t.Fatalf("unexpected content, dismissal or buttons: %+v", n)
	}
	if c.collectAlerts(true, false) || len(c.items) != 2 || c.current != "a" {
		t.Fatal("notification changed queue or replayed on refresh")
	}
	n.OnClick()
	n.OnAction(n.Actions[0].ID)
	available = false
	n.OnAction("source")
	n.OnAction("unknown")
	available = true
	c.online = false
	n.OnClick()
	n.OnAction("source")
	c.online = true
	c.items[1].ExpiresAt = time.Now().Add(-time.Second)
	n.OnClick()
	n.OnAction("source")
	c.items = c.items[:1]
	n.OnClick()
	n.OnAction("source")
	c.apply(decisionSnapshot(3, "b"))
	c.instance = "replacement"
	n.OnClick()
	n.OnAction("source")
	if len(opened) != 1 || opened[0] != "b" || len(viewed) != 1 || viewed[0] != "b" {
		t.Fatalf("unsafe target or fallback: opened=%v viewed=%v", opened, viewed)
	}
}
