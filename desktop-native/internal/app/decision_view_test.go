//go:build !js

package app

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/yetone/alma/desktop-native/internal/api"
)

// Keep the real controller's validation and submission lock, with a local
// sink at the HTTP boundary. There is no service, window or config to start.
type decisionViewSink struct {
	decisionClient
	results chan string
}

func (sink decisionViewSink) Submit(_ context.Context, id string, ids []string, text string, cancel bool) error {
	if cancel {
		sink.results <- id + " cancelled"
	} else {
		sink.results <- id + " " + strings.Join(ids, ",") + " " + text
	}
	return nil
}

func decisionTestPanel(width int, items ...api.DecisionItem) (*ui.Tester, *decisionController, chan string) {
	out := make(chan string, 8)
	root := &App{}
	dc := &decisionController{root: root, items: items, current: items[0].RequestID, online: true}
	root.decisions = dc
	dc.connection = &decisionConnection{ctx: context.Background(), attached: func() bool { return true },
		client: decisionViewSink{results: out}, post: func(func()) {}}
	child := &App{decisions: dc}
	child.qw.quick, child.qw.parent = true, root
	root.qw.qc = &qwQc{app: child, decision: true}
	tt := ui.NewTester(child.decisionView, width, 390)
	tt.Frame()
	return tt, dc, out
}

func decisionTestItem(id string) api.DecisionItem {
	return api.DecisionItem{RequestID: id, Title: "Request " + id, Question: "Proceed?", SourceAgent: "Agent " + id,
		AllowFreeText: true, ExpiresAt: time.Now().Add(2 * time.Minute)}
}

func decisionExpect(t *testing.T, results <-chan string, want string) {
	t.Helper()
	select {
	case got := <-results:
		if got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	case <-time.After(time.Second):
		t.Fatalf("missing %q", want)
	}
}

func TestDecisionViewOptionsAndText(t *testing.T) {
	item := decisionTestItem("A")
	item.Options = []api.DecisionOption{{ID: "a", Label: "Alpha"}, {ID: "b", Label: "Beta", Description: "Second choice"}}
	item.DefaultOptionID = "b"
	tt, dc, out := decisionTestPanel(600, item)
	d := dc.draft()
	if dc.valid() || !tt.HasText("Second choice") {
		t.Fatalf("initial card: %v, valid %v", tt.Texts(), dc.valid())
	}
	tt.Key(0, ui.KeyEnter)
	tt.Key(0, ui.Key2)
	if !d.selected["b"] || d.submitting {
		t.Fatalf("number key must only select: %+v", d)
	}
	tt.Key(0, ui.KeyUp)
	if d.cursor != 0 || !d.selected["b"] {
		t.Fatalf("navigation changed selection: %+v", d)
	}
	tt.Key(0, ui.KeySpace)
	if !d.selected["a"] || len(d.selected) != 1 {
		t.Fatalf("single selection: %+v", d)
	}
	tt.Key(0, ui.KeyTab)
	tt.TypeKey(0, ui.Key2, "2")
	if d.text != "2" || !d.selected["a"] {
		t.Fatalf("input leaked into options: %+v, %v", d, tt.Texts())
	}
	tt.Key(ui.Shift, ui.KeyTab)
	tt.Key(0, ui.Key2)
	tt.Key(0, ui.KeyEnter)
	decisionExpect(t, out, "A b 2")
	tt.Key(0, ui.Key1)
	if !d.submitting || !d.selected["b"] {
		t.Fatalf("submission lock failed: %+v", d)
	}
}

func TestDecisionViewIMEAndClipboard(t *testing.T) {
	tt, dc, out := decisionTestPanel(520, decisionTestItem("A"))
	d := dc.draft()
	tt.Type("draft")
	tt.Compose("ni", 2)
	tt.Key(0, ui.KeyEnter)
	if d.text != "draft" || d.submitting {
		t.Fatalf("candidate confirmed an answer or lost initial focus: %+v", d)
	}
	tt.Compose("", 0)
	tt.Type("你")
	tt.SetClipboard("one\ntwo\rthree\u2028four")
	tt.SetPaced(true)
	tt.Key(ui.Cmd, ui.KeyV)
	tt.Key(0, ui.KeyEnter)
	tt.SetPaced(false)
	tt.Frame()
	if d.text != "draft你one two three four" || d.submitting {
		t.Fatalf("paste should only edit one line: %+v", d)
	}
	tt.Key(0, ui.KeyEnter)
	decisionExpect(t, out, "A  draft你one two three four")
}

func TestDecisionViewOverviewAndDrafts(t *testing.T) {
	for _, width := range []int{440, 820} {
		a, b := decisionTestItem("A"), decisionTestItem("B")
		a.Context = "Read only context"
		tt, dc, _ := decisionTestPanel(width, a, b)
		tt.Type("first")
		tt.Key(ui.Cmd, ui.KeyRight)
		if dc.current != "A" {
			t.Fatal("editor navigation changed requests")
		}
		if err := tt.Click("Show context"); err != nil {
			t.Fatal(err, tt.Texts())
		}
		if err := tt.Click("1 / 2 pending"); err != nil {
			t.Fatal(err, tt.Texts())
		}
		if !dc.overview || !tt.HasText("Request B") {
			t.Fatalf("overview at %d: %v", width, tt.Texts())
		}
		if err := tt.Click("Request B"); err != nil {
			t.Fatal(err)
		}
		tt.Type("second")
		if dc.current != "B" || dc.draft().text != "second" || dc.draft().expanded {
			t.Fatalf("wrong draft after switch at %d: %s %+v", width, dc.current, dc.draft())
		}
		tt.Key(0, ui.KeyEscape)
		if dc.root.qw.qc.decision || dc.draft().submitting {
			t.Fatal("Escape should hide with no cancellation")
		}
		dc.root.qw.qc.decision = true
		if err := tt.Click("‹"); err != nil {
			t.Fatal(err)
		}
		if dc.current != "A" || dc.draft().text != "first" || !dc.draft().expanded || dc.drafts["B"].text != "second" {
			t.Fatalf("lost drafts at %d: %+v %+v", width, dc.drafts["A"], dc.drafts["B"])
		}
	}
}

func TestDecisionViewCompactHeader(t *testing.T) {
	a, b := decisionTestItem("A"), decisionTestItem("B")
	a.Question = strings.Repeat("Very long question. ", 120)
	_, dc, _ := decisionTestPanel(380, a, b)
	tt := ui.NewTester(dc.root.qw.qc.app.decisionView, 380, 250)
	tt.Frame()
	header, ok := tt.Find("1 / 2 pending")
	if !ok || header.Y < 0 || header.Y+header.H > 45 {
		t.Fatalf("header leaves the top band: %+v", header)
	}
	if err := tt.Click("1 / 2 pending"); err != nil {
		t.Fatal(err)
	}
	after, _ := tt.Find("1 / 2 pending")
	if after != header || tt.HasText("Very long question") || tt.HasText("Your answer") {
		t.Fatalf("card leaked through compact overview or moved header: %+v %+v", header, after)
	}
	for _, title := range []string{a.Title, b.Title} {
		rows := tt.FindAll(title)
		if len(rows) == 0 {
			t.Fatalf("missing %q", title)
		}
		for _, row := range rows {
			if row.Y < header.Y+header.H || row.Y+row.H > 250 {
				t.Fatalf("row %q outside body: %+v", title, row)
			}
		}
	}
}

func TestDecisionViewEscapeLocked(t *testing.T) {
	for _, expired := range []bool{true, false} {
		item := decisionTestItem("A")
		if expired {
			item.ExpiresAt = time.Now().Add(-time.Second)
		}
		tt, dc, _ := decisionTestPanel(380, item)
		d := dc.draft()
		d.submitting = !expired
		tt.Frame()
		tt.Key(0, ui.KeyEscape)
		if dc.root.qw.qc.decision || d.submitting != !expired || dc.current != "A" {
			t.Fatalf("Escape failed for expired=%v: %+v", expired, d)
		}
	}
}

func TestDecisionViewMultiAndQueue(t *testing.T) {
	a, b := decisionTestItem("A"), decisionTestItem("B")
	a.MultiSelect, a.AllowFreeText = true, false
	a.Options = []api.DecisionOption{{ID: "a", Label: "Alpha"}, {ID: "b", Label: "Beta"}}
	tt, dc, out := decisionTestPanel(600, a, b)
	tt.Key(0, ui.Key1)
	tt.Key(0, ui.KeyDown)
	tt.Key(0, ui.KeySpace)
	if len(dc.draft().selected) != 2 || dc.draft().submitting {
		t.Fatalf("multi-select: %+v", dc.draft())
	}
	tt.Key(ui.Cmd, ui.KeyRight)
	tt.Type("save me")
	if dc.current != "B" || dc.draft().text != "save me" {
		t.Fatalf("queue navigation: %s %+v", dc.current, dc.draft())
	}
	if err := tt.Click("Cancel request"); err != nil {
		t.Fatal(err)
	}
	decisionExpect(t, out, "B cancelled")
	if dc.drafts["A"].submitting || !dc.drafts["B"].submitting {
		t.Fatal("lock was applied to the wrong card")
	}
}
