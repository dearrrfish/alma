//go:build !js

package app

import (
	"testing"

	"github.com/egoist/mygo/ui"
	"github.com/yetone/alma/desktop-native/internal/api"
)

func TestDecisionViewRepeatGuard(t *testing.T) {
	// ui.Tester sends fresh presses even with KeyDown held. Exercise the
	// platform Repeat bit directly at the same HandleInput boundary.
	s := &decisionViewState{}
	for _, control := range []decisionControl{decisionChoices, decisionEditor, decisionAction} {
		keys := s.keys(control)
		for _, key := range []ui.Key{ui.KeyEnter, ui.KeyEscape, ui.KeySpace, ui.Key1, ui.KeyDown, ui.KeyRight} {
			event := ui.InputEvent{Kind: ui.InputKeyDown, Key: key, Repeat: true}
			if key == ui.KeyRight {
				event.Mods = ui.Cmd
			}
			if !keys(event) && (key == ui.KeyEnter || key == ui.KeyEscape) {
				t.Fatalf("repeat leaked to default handler: %v %v", control, key)
			}
			if s.pending.Kind != 0 {
				t.Fatalf("repeated action queued: %+v", s.pending)
			}
		}
	}
}

func TestDecisionViewStaleEvents(t *testing.T) {
	a, b := decisionTestItem("A"), decisionTestItem("B")
	b.Options = []api.DecisionOption{{ID: "allow", Label: "Allow"}}
	tt, dc, _ := decisionTestPanel(500, a, b)
	tt.Type("first")
	tt.SetPaced(true)
	tt.Key(0, ui.KeyEnter)
	dc.selectID("B")
	dc.draft().text = "second"
	tt.SetPaced(false)
	tt.Frame()
	if dc.draft().submitting || dc.drafts["A"].submitting || dc.draft().text != "second" {
		t.Fatal("key crossed a request boundary")
	}
	tt.SetPaced(true)
	tt.Key(0, ui.Key1)
	tt.SetFocused(false)
	tt.SetPaced(false)
	tt.Frame()
	tt.SetFocused(true)
	if len(dc.draft().selected) != 0 {
		t.Fatal("focus loss replayed a stale option event")
	}
	tt.Key(0, ui.Key1)
	if !dc.draft().selected["allow"] {
		t.Fatal("option focus did not recover")
	}
}

func TestDecisionViewBatchedEditorEnter(t *testing.T) {
	tt, dc, out := decisionTestPanel(600, decisionTestItem("A"))
	tt.Type("previous")
	tt.SetPaced(true)
	tt.Key(ui.Cmd, ui.KeyA)
	tt.Type("latest")
	tt.Key(0, ui.KeyEnter)
	tt.SetPaced(false)
	tt.Frame()
	decisionExpect(t, out, "A  latest")
	if dc.draft().text != "latest" {
		t.Fatalf("wrong submitted draft: %q", dc.draft().text)
	}
}

func TestDecisionViewScopedShortcuts(t *testing.T) {
	a, b := decisionTestItem("A"), decisionTestItem("B")
	a.Options = []api.DecisionOption{{ID: "a", Label: "Alpha"}}
	tt, dc, _ := decisionTestPanel(520, a, b)
	tt.Key(ui.Cmd, ui.KeyO)
	if !tt.HasText("Reported source") {
		t.Fatal("source details missing")
	}
	tt.Key(ui.Cmd, ui.KeyL)
	if !dc.overview || !tt.HasText("Request B") {
		t.Fatal("overview did not open")
	}
	tt.Key(ui.Cmd, ui.KeyL)
	tt.Key(0, ui.KeyTab)
	tt.Type("123")
	tt.Key(ui.Cmd, ui.KeyL)
	if dc.overview || dc.draft().text != "123" {
		t.Fatal("compact editor failed to reclaim focus or leaked shortcut")
	}
}
