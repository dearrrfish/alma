//go:build !js

package app

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/egoist/mygo"
	"github.com/yetone/alma/desktop-native/internal/api"
)

func TestDecisionPopupPolicy(t *testing.T) {
	for _, tc := range []struct {
		policy string
		bg, fg bool
	}{{"", true, false}, {"other", true, false}, {"manual", false, false}, {"when-background", true, false}, {"always", true, true}} {
		get := func(k string, v any) bool {
			if k != "decisions.popupPolicy" {
				return false
			}
			*v.(*string) = tc.policy
			return true
		}
		p := readDecisionPreferences(get)
		if !p.notifications || !p.restoreFocus || !p.showBadge || p.auto(false, false) != tc.bg || p.auto(true, false) != tc.fg || p.auto(true, true) {
			t.Fatalf("policy %q: %+v", tc.policy, p)
		}
	}
	p := readDecisionPreferences(func(_ string, v any) bool { return json.Unmarshal([]byte("false"), v) == nil })
	if p.notifications || p.restoreFocus || p.showBadge || p.popupPolicy != "when-background" {
		t.Fatal("disabled preferences lost")
	}
}

func TestDecisionPopupProtectsFocusedWindow(t *testing.T) {
	root := &App{win: new(mygo.Window)}
	child := &App{win: new(mygo.Window), current: "thread"}
	root.nw.kids = map[*App]bool{child: true}
	always := decisionPreferences{popupPolicy: "always"}
	if !root.decisionAutoWith(child.win, always) || root.decisionAutoWith(new(mygo.Window), always) {
		t.Fatal("an idle chat and an unidentified editor need different treatment")
	}
	child.decisionEditing = true
	if root.decisionAutoWith(child.win, always) || !root.decisionAutoWith(root.win, always) {
		t.Fatal("focus guard ignored the active window")
	}
	child.decisionEditing = false
	child.draft = map[string]string{"thread": "unfinished"}
	if root.decisionAutoWith(child.win, always) {
		t.Fatal("draft interrupted")
	}
	child.draft = nil
	child.hds.shownPane = "hc:terminal"
	if root.decisionAutoWith(child.win, always) {
		t.Fatal("terminal interrupted")
	}
}

func TestDecisionPresentationRejectsExpired(t *testing.T) {
	now := time.Now()
	dc := &decisionController{online: true, current: "B", items: []api.DecisionItem{{RequestID: "A", ExpiresAt: now}, {RequestID: "B", ExpiresAt: now.Add(time.Minute)}}}
	if dc.presentationTarget("A", now) || dc.presentationTarget("missing", now) || !dc.presentationTarget("B", now) || !dc.presentationTarget("", now) {
		t.Fatal("stale action redirected")
	}
	dc.online = false
	if dc.presentationTarget("B", now) || dc.presentationTarget("", now) {
		t.Fatal("disconnected action accepted")
	}
}
