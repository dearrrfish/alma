//go:build !js

package app

import (
	"slices"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/yetone/alma/desktop-native/internal/api"
	"github.com/yetone/alma/desktop-native/internal/herdr"
)

func TestDecisionSessionIdentity(t *testing.T) {
	threads := []api.Thread{{ID: "thread-1", Title: "project"}, {ID: "thread-2", Title: "project"}}
	state := herdr.State{Connected: true, Live: true, HerdrOnline: true}
	state.Snapshot.Panes = []herdr.Pane{
		{ID: "p1", Title: "project", Agent: "claude", SessionID: "old-session"},
		{ID: "hc:p1", Title: "project", Agent: "codex", SessionID: "new-session"},
		{ID: "hc:t3", Title: "project", Agent: "claude"},
	}
	for _, tc := range []struct{ agent, id, want string }{
		{"Alma", "thread-2", "thread-2"}, {"", "thread-1", "thread-1"},
		{"Claude Code", "p1", herdr.PaneRoute(herdr.LocalHostID, "p1")},
		{"Codex", "hc:p1", herdr.PaneRoute(herdr.LocalHostID, "hc:p1")},
		{"", "hc:t3", herdr.PaneRoute(herdr.LocalHostID, "hc:t3")},
		{"Alma", "hc:t3", ""}, {"claude", "project", ""}, {"", "old-session", ""},
		{"", "t3", ""}, {"", "hc:hc:t3", ""}, {"", "", ""}, {"", "hc:", ""},
		{"", "unknown", ""}, {"", "https://example.com", ""}, {"", sessionLink("thread-2"), ""},
		{"", "/agents/local/p1", ""}, {"", "thread-1\nrm", ""}, {"", "thread-1; open .", ""},
	} {
		item := api.DecisionItem{SessionID: tc.id, SourceAgent: tc.agent}
		if got := decisionSourceRoute(item, threads, state); got != tc.want {
			t.Errorf("%q/%q: got %q, want %q", tc.agent, tc.id, got, tc.want)
		}
	}
}

func TestDecisionSessionRejectsStalePane(t *testing.T) {
	item := api.DecisionItem{SessionID: "hc:t1"}
	for _, change := range []func(*herdr.State){
		func(s *herdr.State) { s.Live = false },
		func(s *herdr.State) { s.Connected = false },
		func(s *herdr.State) { s.HerdrOnline = false },
		func(s *herdr.State) { s.Snapshot.Panes = nil },
		func(s *herdr.State) { s.Snapshot.Panes[0].Sleeping = true },
		func(s *herdr.State) { s.Snapshot.Panes[0].Disconnected = &herdr.PaneDisconnected{} },
		func(s *herdr.State) { s.Snapshot.Panes = append(s.Snapshot.Panes, s.Snapshot.Panes[0]) },
	} {
		state := herdr.State{Connected: true, Live: true, HerdrOnline: true}
		state.Snapshot.Panes = []herdr.Pane{{ID: item.SessionID}}
		if decisionSourceRoute(item, nil, state) == "" {
			t.Fatal("live pane missing")
		}
		change(&state)
		if route := decisionSourceRoute(item, nil, state); route != "" {
			t.Errorf("stale or ambiguous pane resolved to %q", route)
		}
	}
	item.SessionID = "collision"
	state := herdr.State{Connected: true, Live: true, HerdrOnline: true}
	state.Snapshot.Panes = []herdr.Pane{{ID: item.SessionID}}
	if decisionSourceRoute(item, []api.Thread{{ID: item.SessionID}}, state) != "" {
		t.Fatal("ambiguous local ID")
	}
}

func TestDecisionSessionRecheck(t *testing.T) {
	item := decisionTestItem("A")
	item.SessionID = "thread"
	tt, dc, _ := decisionTestPanel(540, item)
	a := dc.root
	a.threads = []api.Thread{{ID: item.SessionID}}
	tt.Frame()
	if !a.decisionSourceAvailable(item) || !tt.HasText("View session") {
		t.Fatalf("loaded thread missing: %v", tt.Texts())
	}
	a.threads = nil
	tt.Frame()
	if a.decisionOpenSource("A") || a.decisionSourceAvailable(item) || tt.HasText("View session") || !tt.HasText("Source session unavailable") {
		t.Fatal("deleted thread remains selectable")
	}
	a.threads = []api.Thread{{ID: item.SessionID}}
	dc.online = false
	if a.decisionOpenSource("A") {
		t.Fatal("stale offline action")
	}
	dc.online = true
	dc.items[0].ExpiresAt = time.Now().Add(-time.Minute)
	if a.decisionSourceAvailable(dc.items[0]) || a.decisionOpenSource("A") || a.decisionOpenSource("missing") || a.current != "" || dc.current != "A" {
		t.Fatal("stale ID changed conversation or pending selection")
	}
}

func TestDecisionSessionReminder(t *testing.T) {
	other, local := decisionTestItem("A"), decisionTestItem("B")
	other.SessionID, local.SessionID = "first", "second"
	_, dc, _ := decisionTestPanel(540, other, local)
	a := dc.root
	a.threads = []api.Thread{{ID: "first"}, {ID: "second"}}
	a.current = "second"
	var draft string
	var focus bool
	tt := ui.NewTester(func(c *ui.Context) {
		p := a.palette(c)
		in := ui.TextInput(c.Key("editor"), &draft)
		if !focus {
			in.Focus()
			focus = true
		}
		a.decisionReminder(c, p)
		a.decisionBadge(c, p, "second")
	}, 640, 400)
	dc.items = nil
	tt.Frame()
	tt.Type("draft")
	dc.items = []api.DecisionItem{other, local}
	tt.Frame()
	tt.Type(" preserved")
	if draft != "draft preserved" || dc.current != "A" || a.current != "second" || !tt.HasText("Answer here") || !tt.HasText("Open overview") || !slices.Contains(tt.Texts(), "1") {
		t.Fatalf("arrival: draft %q, texts %v", draft, tt.Texts())
	}
	dc.items = []api.DecisionItem{other}
	tt.Frame()
	if tt.HasText("Answer here") || !tt.HasText("Answer now") || slices.Contains(tt.Texts(), "1") {
		t.Fatalf("other thread: %v", tt.Texts())
	}
	dc.items = nil
	tt.Frame()
	if tt.HasText("Answer now") || tt.HasText("Open overview") {
		t.Fatal("empty queue retained a reminder")
	}
}
