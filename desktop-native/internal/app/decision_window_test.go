//go:build !js

package app

import (
	"testing"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"github.com/yetone/alma/desktop-native/internal/api"
)

func decisionWindowFixture() (*App, *App, *qwQc) {
	r := New()
	child := New()
	child.qw.quick, child.qw.parent = true, r
	q := &qwQc{app: child}
	r.qw.qc = q
	r.decisions = &decisionController{root: r, online: true, current: "a", items: []api.DecisionItem{
		{RequestID: "a", Title: "First pending question", AllowFreeText: true, ExpiresAt: time.Now().Add(time.Minute)},
	}}
	return r, child, q
}

func TestDecisionWindowLifecycle(t *testing.T) {
	r, child, q := decisionWindowFixture()
	child.draft[""] = "unfinished chat"
	child.qw.focus = true
	q.click, q.appliedCT = true, true
	r.decisionQueueChanged()
	if child.decisions != r.decisions || !r.qw.decisionPending {
		t.Fatal("existing Quick Chat missed controller activation")
	}
	d := child.decisions.draft()
	d.text = "unfinished answer"
	seq := q.showSeq
	q.enterDecision(600, 400)
	q.enterDecision(900, 500)
	child.qwQcFocusSoon()
	if q.click || child.qw.focus || q.showSeq == seq || q.chatSize != (qwQcSize{600, 400}) {
		t.Fatal("mode switch lost saved geometry or allowed ambient mode or composer focus")
	}
	r.decisions.items = append(r.decisions.items, api.DecisionItem{RequestID: "b"})
	r.decisionQueueChanged()
	if !q.decision || r.qw.qc != q || r.decisions.current != "a" {
		t.Fatal("arrival replaced the active decision or window")
	}
	child.qwQcClose()
	if q.decision || !q.click || !q.appliedCT || q.closes != 0 || !r.qw.decisionPending {
		t.Fatal("close should dismiss the decision and restore chat preferences")
	}
	r.decisions.online = false
	r.decisionQueueChanged()
	r.decisions.online = true
	r.decisionQueueChanged()
	if q.decision || !r.qw.decisionPending || r.decisions.draft() != d || d.text != "unfinished answer" {
		t.Fatal("reconnect changed the dismissed queue or draft")
	}
	q.enterDecision(600, 400)
	r.decisions.items = nil
	r.decisionQueueChanged()
	if q.decision || r.qw.decisionPending || !q.click || child.draft[""] != "unfinished chat" {
		t.Fatal("queue drain failed to restore chat or reset presentation")
	}
	if r.decisionManual() {
		t.Fatal("empty queue intercepted ordinary Quick Chat")
	}
}

func TestDecisionWindowShortcutOwnership(t *testing.T) {
	// No backend or native display is needed to verify the dispatch before
	// the loading guard. An ordinary local shortcut would destroy the draft.
	for _, action := range []string{"global", "tray", "local"} {
		t.Run(action, func(t *testing.T) {
			r, child, q := decisionWindowFixture()
			switch action {
			case "global":
				extra := &App{}
				extra.nw.parent = r
				extra.palRun("toggle-quick-chat", "Quick Chat")
			case "tray":
				r.qwQcShow()
			case "local":
				child.qwQcShortcut()
			}
			if !r.qw.decisionPending || q.closes != 0 || r.qw.qc != q {
				t.Fatal("shortcut bypassed the root queue")
			}
		})
	}
}

func TestDecisionWindowView(t *testing.T) {
	r, child, q := decisionWindowFixture()
	r.decisionQueueChanged()
	child.draft[""] = "keep this composer draft"
	child.qw.focus = true
	q.enterDecision(600, 400)
	tt := ui.NewTester(child.qwQcView, 600, 400)
	tt.SetFocused(true)
	tt.Frame()
	if !tt.HasText("First pending question") || tt.HasText(child.draft[""]) || q.appliedCT {
		t.Fatal("panel did not isolate the decision card from ordinary Quick Chat")
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if q.decision || q.closes != 0 || child.draft[""] != "keep this composer draft" || len(r.decisions.items) != 1 {
		t.Fatal("Esc must hide and preserve the pending request and draft")
	}
}

func TestQuickChatOrdinaryAfterDecision(t *testing.T) {
	r, child, q := decisionWindowFixture()
	r.decisions.items = nil
	if r.decisionManual() {
		t.Fatal("empty queue intercepted chat")
	}
	child.qwQcFocusSoon()
	if !child.qwQcTakeFocus() || child.qwQcTakeFocus() {
		t.Fatal("ordinary composer must take focus exactly once")
	}
	late := child.panelCallback(func(*qwQc) { t.Fatal("closed chat was shown again") })
	if q.decisionClosing(&mygo.CloseEvent{}) {
		t.Fatal("ordinary window must save chat geometry")
	}
	late()
	child.qwQcShortcut()
	if q.closes != 1 || r.qw.decisionPending {
		t.Fatal("ordinary shortcut must close the chat")
	}
}

func TestDecisionWindowLateCallbacks(t *testing.T) {
	r, child, q := decisionWindowFixture()
	var posted []func()
	child.post = func(fn func()) { posted = append(posted, fn) }
	shown := 0
	show := child.panelCallback(func(*qwQc) { shown++ })
	show()
	child.qwQcFocusSoon()
	child.qwQcBlur()
	q.enterDecision(600, 400)
	show()
	posted[1]() // chat blur cannot dismiss a new decision
	if !q.decision || shown != 1 {
		t.Fatal("stale chat callback took over the decision")
	}
	child.qwQcBlur()
	child.decisionHide()
	show()
	posted[0]() // delayed composer focus after a complete mode cycle
	if child.qw.focus || shown != 1 {
		t.Fatal("a late chat callback survived a round trip")
	}
	q.enterDecision(600, 400)
	posted[2]()
	if !q.decision {
		t.Fatal("old blur dismissed the reopened decision")
	}
	child.qwQcBlur()
	posted[3]()
	if q.decision || q.closes != 0 {
		t.Fatal("current blur must hide the decision without destroying chat")
	}
	old := child.panelCallback(func(*qwQc) { shown++ })
	r.qw.qc = &qwQc{app: New()}
	old()
	if shown != 1 {
		t.Fatal("replaced panel accepted an old callback")
	}
}

func TestDecisionWindowNativeClose(t *testing.T) {
	r, child, q := decisionWindowFixture()
	child.draft[""] = "chat draft"
	q.enterDecision(600, 400)
	e := &mygo.CloseEvent{}
	if !q.decisionClosing(e) || !e.DefaultPrevented() || q.decision || child.draft[""] != "chat draft" {
		t.Fatal("native close must dismiss the decision and preserve chat")
	}
	q.enterDecision(600, 400)
	r.menus.sys.quitting = true
	e = &mygo.CloseEvent{}
	if !q.decisionClosing(e) || e.DefaultPrevented() {
		t.Fatal("quit must allow destruction and skip decision size persistence")
	}
}
