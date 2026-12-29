//go:build !js

package app

import (
	"context"
	"errors"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/yetone/alma/desktop-native/internal/api"
	"github.com/yetone/alma/desktop-native/internal/sidecar"
)

func newTestDecisionQueue(t *testing.T) *decisionController {
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	a := &App{ctx: ctx}
	a.decisions = &decisionController{root: a, instance: "one"}
	return a.decisions
}

func decisionSnapshot(revision uint64, ids ...string) api.DecisionSnapshot {
	s := api.DecisionSnapshot{InstanceID: "one", Revision: revision}
	for _, id := range ids {
		s.Pending = append(s.Pending, api.DecisionItem{RequestID: id, AllowFreeText: true,
			DefaultOptionID: "z", Options: []api.DecisionOption{{ID: "z"}, {ID: "a"}}})
	}
	return s
}

func TestDecisionControllerDraftsAndRevision(t *testing.T) {
	c := newTestDecisionQueue(t)
	c.apply(decisionSnapshot(2, "a", "b"))
	a := c.draft()
	if c.current != "a" || len(a.selected) != 0 || c.valid() {
		t.Fatal("default option was treated as an answer")
	}
	a.text, a.expanded, a.cursor = "draft", true, 1
	c.move(-1)
	b := c.draft()
	b.selected["a"] = true
	c.overview = true
	c.apply(decisionSnapshot(5, "a", "b", "c"))
	c.apply(decisionSnapshot(4))
	foreign := decisionSnapshot(6)
	foreign.InstanceID = "other"
	c.apply(foreign)
	c.selectID("missing")
	if c.current != "b" || c.draft() != b || !c.overview || len(c.items) != 3 {
		t.Fatal("arrival or stale response disturbed the active request")
	}
	c.apply(decisionSnapshot(6, "a"))
	if c.draft() != a || !a.expanded || a.cursor != 1 || a.text != "draft" || c.drafts["b"] != nil || c.overview {
		t.Fatal("terminal removal should preserve the other draft and collapse the list")
	}
	c.reset("other")
	foreign.Revision, foreign.Pending = 1, decisionSnapshot(1, "a").Pending
	c.apply(foreign)
	if c.draft() == a || c.draft().text != "" || !c.online {
		t.Fatal("draft or revision crossed instances")
	}
}

func TestDecisionControllerValidation(t *testing.T) {
	c := newTestDecisionQueue(t)
	c.apply(decisionSnapshot(1, "a"))
	item, d := c.active(), c.draft()
	d.text = " \t "
	if c.valid() {
		t.Fatal("blank answer")
	}
	d.text = "why"
	if !c.valid() {
		t.Fatal("explicit text is sufficient")
	}
	item.AllowFreeText = false
	d.selected["a"] = true
	if c.valid() {
		t.Fatal("unexpected free text")
	}
	d.text = ""
	d.selected["stale"] = true
	if c.valid() {
		t.Fatal("unknown option")
	}
	d.selected["stale"], d.selected["z"] = false, true
	if c.valid() {
		t.Fatal("multiple answers to a single-choice request")
	}
	item.MultiSelect = true
	if !c.valid() {
		t.Fatal("explicit multiple selections rejected")
	}
	item.ExpiresAt = time.Now().Add(-time.Second)
	if c.valid() || c.canSubmit() {
		t.Fatal("expired request allowed an answer or cancellation")
	}
}

// Tests drain posted callbacks as the UI thread. The client only runs inside
// the test bubble and never reads discovery, credentials or a real service.
type decisionFake struct {
	onEvent     func(uint64)
	reads       int
	results     chan api.DecisionSnapshot
	submissions []string
	failure     error
}

func (*decisionFake) InstanceID() string { return "one" }
func (f *decisionFake) Watch(ctx context.Context, refresh func(uint64)) error {
	f.onEvent = refresh
	<-ctx.Done()
	return ctx.Err()
}
func (f *decisionFake) Pending(ctx context.Context) (api.DecisionSnapshot, error) {
	f.reads++
	select {
	case s := <-f.results:
		return s, nil
	case <-ctx.Done():
		return api.DecisionSnapshot{}, ctx.Err()
	}
}
func (f *decisionFake) Submit(_ context.Context, id string, ids []string, text string, cancel bool) error {
	f.submissions = append(f.submissions, id, text)
	f.submissions = append(f.submissions, ids...)
	if cancel {
		f.submissions = append(f.submissions, "cancel")
	}
	return f.failure
}

func decisionFakeWatch(t *testing.T, c *decisionController) (*decisionFake, func()) {
	ctx, cancel := context.WithCancel(c.root.ctx)
	f := &decisionFake{results: make(chan api.DecisionSnapshot, 4)}
	ui := make(chan func(), 8)
	conn := &decisionConnection{ctx: ctx, cancel: cancel, attached: func() bool { return true },
		client: f, wake: make(chan struct{}, 1), post: func(fn func()) { ui <- fn }}
	c.connection = conn
	go conn.watch(c)
	synctest.Wait()
	return f, func() {
		synctest.Wait()
		for len(ui) > 0 {
			(<-ui)()
			synctest.Wait()
		}
	}
}

func TestDecisionControllerWatch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := newTestDecisionQueue(t)
		f, drain := decisionFakeWatch(t, c)
		if f.reads != 0 || f.onEvent == nil {
			t.Fatal("snapshot before subscription")
		}
		f.onEvent(0)
		synctest.Wait()
		for _, rev := range []uint64{2, 8, 7, 8} {
			f.onEvent(rev)
		}
		f.results <- decisionSnapshot(1, "stale")
		drain()
		if c.online || f.reads != 2 {
			t.Fatalf("published stale queue or failed to coalesce, reads=%d", f.reads)
		}
		f.results <- decisionSnapshot(8, "a")
		drain()
		if !c.online || c.current != "a" {
			t.Fatal("missed revision gap")
		}
		d := c.draft()
		d.text = "keep"
		f.onEvent(9)
		f.results <- decisionSnapshot(9)
		synctest.Wait() // callback queued but the UI has not run it yet
		old := c.connection
		old.cancel()
		c.disconnected(old)
		c.apply(decisionSnapshot(8, "stale"))
		if c.online || c.valid() || c.draft() != d {
			t.Fatal("offline queue became actionable below the last observed revision")
		}
		next, flush := decisionFakeWatch(t, c)
		next.onEvent(0)
		next.results <- decisionSnapshot(10, "a", "b")
		flush()
		drain()
		if !c.online || c.draft() != d || d.text != "keep" || len(c.items) != 2 {
			t.Fatal("late callback overwrote reconnect or lost draft")
		}
		c.connection.attached = func() bool { return false }
		c.submit(false)
		c.checkConnection(c.root.ctx, nil, "", sidecar.DecisionAccess{}, nil)
		flush()
		if len(next.submissions) != 0 || c.online || c.items != nil || c.drafts != nil || c.connection != nil {
			t.Fatal("revoked credential retained an actionable queue")
		}
	})
}

func TestDecisionControllerSubmission(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := newTestDecisionQueue(t)
		f, drain := decisionFakeWatch(t, c)
		s := decisionSnapshot(1, "a", "b")
		s.Pending[0].MultiSelect = true
		f.onEvent(0)
		f.results <- s
		drain()
		c.submit(false)
		d := c.draft()
		d.selected["a"], d.selected["z"], d.text = true, true, "  note  "
		f.failure = errors.New("lost response")
		c.submit(false)
		c.submit(true)
		c.move(1)
		drain()
		if !slices.Equal(f.submissions, []string{"a", "note", "z", "a"}) || !d.submitting || d.problem == "" || c.draft().submitting {
			t.Fatalf("wrong payload, duplicate or misplaced failure: %v", f.submissions)
		}
		f.results <- s
		drain()
		if d.submitting || d.text != "  note  " || c.current != "b" || f.reads != 2 {
			t.Fatal("fresh pending confirmation failed to restore the original draft")
		}
		f.failure = api.ErrDecisionConflict
		c.draft().text = "private"
		c.submit(true)
		c.submit(false)
		drain()
		if !slices.Equal(f.submissions[4:], []string{"b", "", "cancel"}) || !c.draft().submitting {
			t.Fatal("cancel carried answer data or allowed a duplicate")
		}
		s.Revision, s.Pending = 2, s.Pending[:1]
		f.results <- s
		drain()
		if c.current != "a" || c.draft() != d || c.drafts["b"] != nil || f.reads != 3 {
			t.Fatal("conflict did not reconcile the queue")
		}

		// A read already in flight when Submit succeeds cannot certify the
		// result. Only a subsequent read can retire the locked request.
		f.onEvent(3)
		synctest.Wait()
		f.failure = nil
		c.submit(false)
		drain()
		f.results <- decisionSnapshot(3, "a", "stale")
		drain()
		if !d.submitting || len(c.items) != 1 || f.reads != 5 {
			t.Fatal("pre-submit snapshot published after success")
		}
		f.results <- decisionSnapshot(4)
		drain()
		if c.active() != nil || c.current != "" || len(c.drafts) != 0 || len(f.submissions) != 11 {
			t.Fatal("successful retry failed to drain the queue exactly once")
		}
	})
}
