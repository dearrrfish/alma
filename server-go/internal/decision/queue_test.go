package decision

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// --- test doubles -----------------------------------------------------------

// fakeClock is the injectable clock of Config.Now and Config.AfterFunc.
// Advance moves time and fires the timers it passes; Jump moves time alone,
// which is how a submission that lands before a lagging timer is tested.
type fakeClock struct {
	mu     sync.Mutex
	now    time.Time
	timers []*fakeTimer
}

type fakeTimer struct {
	at   time.Time
	fn   func()
	dead bool
}

func newFakeClock() *fakeClock {
	return &fakeClock{now: time.Date(2026, 12, 27, 1, 2, 3, 0, time.UTC)}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) AfterFunc(d time.Duration, f func()) func() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	t := &fakeTimer{at: c.now.Add(d), fn: f}
	c.timers = append(c.timers, t)
	return func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		if t.dead {
			return false
		}
		t.dead = true
		return true
	}
}

// Advance moves the clock forward and runs every timer it passes.
func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	due := make([]*fakeTimer, 0, len(c.timers))
	kept := c.timers[:0]
	for _, t := range c.timers {
		if t.dead {
			continue
		}
		if !t.at.After(c.now) {
			t.dead = true
			due = append(due, t)
			continue
		}
		kept = append(kept, t)
	}
	c.timers = kept
	c.mu.Unlock()
	sort.Slice(due, func(i, j int) bool { return due[i].at.Before(due[j].at) })
	for _, t := range due {
		t.fn()
	}
}

// Jump moves the clock forward without running any timer.
func (c *fakeClock) Jump(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// FireAll runs every live timer once without moving the clock. It is how a
// timer armed before the wall clock jumped backwards fires while its deadline
// is still ahead.
func (c *fakeClock) FireAll() {
	c.mu.Lock()
	due := make([]*fakeTimer, 0, len(c.timers))
	for _, t := range c.timers {
		if t.dead {
			continue
		}
		t.dead = true
		due = append(due, t)
	}
	c.mu.Unlock()
	for _, t := range due {
		t.fn()
	}
}

// Live counts the timers that are neither stopped nor fired. A terminal state
// must leave none behind.
func (c *fakeClock) Live() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, t := range c.timers {
		if !t.dead {
			n++
		}
	}
	return n
}

// recorder collects the events a queue publishes.
type recorder struct {
	ch chan Event

	mu     sync.Mutex
	events []Event
}

func newRecorder() *recorder {
	return &recorder{ch: make(chan Event, 4096)}
}

func (r *recorder) publish(ev Event) {
	r.mu.Lock()
	r.events = append(r.events, ev)
	r.mu.Unlock()
	r.ch <- ev
}

func (r *recorder) all() []Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]Event(nil), r.events...)
}

func (r *recorder) ofType(typ string) []Event {
	var out []Event
	for _, ev := range r.all() {
		if ev.Type == typ {
			out = append(out, ev)
		}
	}
	return out
}

func (r *recorder) ofRequest(id string) []Event {
	var out []Event
	for _, ev := range r.all() {
		if ev.RequestID == id {
			out = append(out, ev)
		}
	}
	return out
}

// next waits for the next published event.
func (r *recorder) next(t *testing.T) Event {
	t.Helper()
	select {
	case ev := <-r.ch:
		return ev
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for an event")
		return Event{}
	}
}

// waitFor reads events until one of the given type arrives.
func (r *recorder) waitFor(t *testing.T, typ string) Event {
	t.Helper()
	for {
		ev := r.next(t)
		if ev.Type == typ {
			return ev
		}
	}
}

// terminalEvent waits for the event that ended id. The event is published
// after the waiter is woken, so a waiter that has returned may still be a
// moment ahead of it.
func terminalEvent(t *testing.T, r *recorder, id string) Event {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		for _, ev := range r.ofRequest(id) {
			if ev.Type != EventCreated {
				return ev
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("no terminal event for %s: %v", id, r.all())
		}
		time.Sleep(time.Millisecond)
	}
}

// askResult is one Ask call's outcome, labelled so a concurrent test can tell
// which waiter got which answer.
type askResult struct {
	label string
	res   Result
	err   error
}

// startAsk runs one Ask on its own goroutine, the way an adapter blocks on it.
func startAsk(q *Queue, ctx context.Context, label string, req Request) <-chan askResult {
	out := make(chan askResult, 1)
	go func() {
		res, err := q.Ask(ctx, req)
		out <- askResult{label: label, res: res, err: err}
	}()
	return out
}

func waitResult(t *testing.T, ch <-chan askResult) askResult {
	t.Helper()
	select {
	case got := <-ch:
		return got
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for an Ask result")
		return askResult{}
	}
}

// waitPending waits until the queue holds n pending requests.
func waitPending(t *testing.T, q *Queue, n int) Snapshot {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		snap := q.Pending()
		if len(snap.Pending) == n {
			return snap
		}
		if time.Now().After(deadline) {
			t.Fatalf("queue holds %d pending, want %d", len(snap.Pending), n)
		}
		time.Sleep(time.Millisecond)
	}
}

// noTimers fails unless every timer of the clock has been stopped or fired.
func noTimers(t *testing.T, clk *fakeClock) {
	t.Helper()
	if n := clk.Live(); n != 0 {
		t.Fatalf("%d timers still armed after a terminal state", n)
	}
}

// pendingID waits for the one pending request and returns its ID.
func pendingID(t *testing.T, q *Queue) string {
	t.Helper()
	snap := waitPending(t, q, 1)
	return snap.Pending[0].RequestID
}

func testRequest(title string) Request {
	return Request{
		Title:         title,
		Question:      "Which one?",
		Options:       []Option{{ID: "preview", Label: "Preview"}, {ID: "apply", Label: "Apply"}},
		AllowFreeText: true,
		TimeoutSec:    300,
	}
}

// --- tests ------------------------------------------------------------------

func TestAskAnswer(t *testing.T) {
	clk := newFakeClock()
	rec := newRecorder()
	q := New(Config{InstanceID: "ins_test", Publish: rec.publish, Now: clk.Now, AfterFunc: clk.AfterFunc})
	defer q.Close()

	req := testRequest("Deploy?")
	req.Question = "Deploy to production?"
	req.Context = "rm -rf /tmp/x"
	req.SourceAgent = "claude-code"
	req.SessionID = "sess-1"
	done := startAsk(q, context.Background(), "a", req)

	created := rec.next(t)
	if created.Type != EventCreated || created.InstanceID != "ins_test" || created.Revision != 1 || created.PendingCount != 1 {
		t.Fatalf("created event %+v", created)
	}
	if len(created.RequestID) < 20 || !strings.HasPrefix(created.RequestID, "dec_") {
		t.Fatalf("request id %q is not an unguessable id", created.RequestID)
	}

	snap := q.Pending()
	if snap.InstanceID != "ins_test" || snap.Revision != 1 || len(snap.Pending) != 1 {
		t.Fatalf("snapshot %+v", snap)
	}
	item := snap.Pending[0]
	if item.RequestID != created.RequestID {
		t.Fatalf("snapshot id %q, event id %q", item.RequestID, created.RequestID)
	}
	if item.Title != "Deploy?" || item.Question != "Deploy to production?" || item.Context != "rm -rf /tmp/x" {
		t.Fatalf("snapshot item %+v", item)
	}
	if len(item.Options) != 2 || item.Options[0].ID != "preview" || item.Options[1].Label != "Apply" {
		t.Fatalf("options %+v", item.Options)
	}
	if item.SourceAgent != "claude-code" || item.SessionID != "sess-1" {
		t.Fatalf("source %+v", item)
	}
	if !item.AllowFreeText || item.MultiSelect || item.TimeoutSec != 300 {
		t.Fatalf("defaults %+v", item.Request)
	}
	if !item.CreatedAt.Equal(clk.Now()) || !item.ExpiresAt.Equal(clk.Now().Add(300*time.Second)) {
		t.Fatalf("window %v..%v", item.CreatedAt, item.ExpiresAt)
	}

	if err := q.Answer(item.RequestID, Answer{SelectedOptionIDs: []string{"preview"}, FreeText: "  请先生成脚本。  "}); err != nil {
		t.Fatalf("answer: %v", err)
	}
	got := waitResult(t, done)
	if got.err != nil || got.res.Status != StatusAnswered {
		t.Fatalf("result %+v", got)
	}
	noTimers(t, clk)
	if len(got.res.SelectedOptionIDs) != 1 || got.res.SelectedOptionIDs[0] != "preview" {
		t.Fatalf("selected %v", got.res.SelectedOptionIDs)
	}
	if got.res.FreeText != "请先生成脚本。" {
		t.Fatalf("free text %q", got.res.FreeText)
	}
	if !got.res.RespondedAt.Equal(clk.Now()) || got.res.RespondedAt.Location() != time.UTC {
		t.Fatalf("responded at %v", got.res.RespondedAt)
	}

	resolved := rec.next(t)
	if resolved.Type != EventResolved || resolved.Revision != 2 || resolved.PendingCount != 0 || resolved.RequestID != item.RequestID {
		t.Fatalf("resolved event %+v", resolved)
	}
	if after := q.Pending(); len(after.Pending) != 0 || after.Revision != 2 {
		t.Fatalf("snapshot after the answer %+v", after)
	}
	if err := q.Answer(item.RequestID, Answer{SelectedOptionIDs: []string{"apply"}}); !errors.Is(err, ErrConflict) {
		t.Fatalf("a second answer must be refused as a conflict, got %v", err)
	}
}

func TestResultJSON(t *testing.T) {
	at := time.Date(2026, 12, 27, 1, 2, 15, 987654321, time.UTC)
	for _, c := range []struct {
		name string
		res  Result
		want string
	}{
		{
			"answered",
			Result{Status: StatusAnswered, SelectedOptionIDs: []string{"preview"}, FreeText: "请先生成脚本。", RespondedAt: at},
			`{"status":"answered","selected_option_ids":["preview"],"free_text":"请先生成脚本。","responded_at":"2026-12-27T01:02:15Z"}`,
		},
		{
			"cancelled",
			Result{Status: StatusCancelled, RespondedAt: at},
			`{"status":"cancelled","selected_option_ids":[],"free_text":"","responded_at":"2026-12-27T01:02:15Z"}`,
		},
		{
			"timeout",
			Result{Status: StatusTimeout, SelectedOptionIDs: []string{"preview"}, RespondedAt: at},
			`{"status":"timeout","selected_option_ids":["preview"],"free_text":"","responded_at":"2026-12-27T01:02:15Z"}`,
		},
	} {
		got, err := json.Marshal(c.res)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if string(got) != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
}

// A person may skip the head: three requests, answered out of order, each
// waiter gets its own answer and the rest keep their place.
func TestAnswerInReverseOrder(t *testing.T) {
	rec := newRecorder()
	q := New(Config{Publish: rec.publish})
	defer q.Close()

	waits := map[string]<-chan askResult{}
	// One at a time, so the FIFO order under test is the order they entered.
	for i, name := range []string{"A", "B", "C"} {
		waits[name] = startAsk(q, context.Background(), name, testRequest(name))
		waitPending(t, q, i+1)
	}
	snap := waitPending(t, q, 3)
	for range 3 {
		rec.waitFor(t, EventCreated)
	}
	if len(rec.ofType(EventCreated)) != 3 {
		t.Fatalf("created events %v", rec.ofType(EventCreated))
	}
	byTitle := map[string]Item{}
	for _, item := range snap.Pending {
		byTitle[item.Title] = item
	}
	if err := q.Answer(byTitle["C"].RequestID, Answer{SelectedOptionIDs: []string{"apply"}}); err != nil {
		t.Fatalf("answer C: %v", err)
	}
	got := waitResult(t, waits["C"])
	if got.err != nil || got.res.Status != StatusAnswered || got.res.SelectedOptionIDs[0] != "apply" {
		t.Fatalf("C %+v", got)
	}
	// A and B are still waiting, in their original order.
	snap = q.Pending()
	if len(snap.Pending) != 2 || snap.Pending[0].Title != "A" || snap.Pending[1].Title != "B" {
		t.Fatalf("pending after C %+v", snap.Pending)
	}
	select {
	case got := <-waits["A"]:
		t.Fatalf("A returned while B and C were still pending: %+v", got)
	default:
	}
	if err := q.Answer(byTitle["A"].RequestID, Answer{FreeText: "先等一下"}); err != nil {
		t.Fatalf("answer A: %v", err)
	}
	got = waitResult(t, waits["A"])
	if got.res.Status != StatusAnswered || got.res.FreeText != "先等一下" || len(got.res.SelectedOptionIDs) != 0 {
		t.Fatalf("A %+v", got)
	}
	if err := q.Cancel(byTitle["B"].RequestID); err != nil {
		t.Fatalf("cancel B: %v", err)
	}
	got = waitResult(t, waits["B"])
	if got.res.Status != StatusCancelled || len(got.res.SelectedOptionIDs) != 0 || got.res.FreeText != "" {
		t.Fatalf("B %+v", got)
	}
	if n := len(q.Pending().Pending); n != 0 {
		t.Fatalf("pending %d", n)
	}
}

// 100 concurrent requests: every ID is unique, the snapshot shows them in the
// order they were enqueued, and every waiter gets its own answer.
func TestHundredConcurrentRequestsKeepEnqueueOrder(t *testing.T) {
	rec := newRecorder()
	q := New(Config{Publish: rec.publish})
	defer q.Close()

	const n = 100
	waits := make(map[string]<-chan askResult, n)
	for i := 0; i < n; i++ {
		title := fmt.Sprintf("q-%03d", i)
		waits[title] = startAsk(q, context.Background(), title, testRequest(title))
	}
	snap := waitPending(t, q, n)

	// Pending sees the committed revision before the lock-free callback runs.
	// Wait for each receipt, retaining the exact count and ordering checks.
	for range n {
		rec.waitFor(t, EventCreated)
	}
	created := rec.ofType(EventCreated)
	if len(created) != n {
		t.Fatalf("created events %d, want %d", len(created), n)
	}
	ids := map[string]bool{}
	for _, ev := range created {
		if ids[ev.RequestID] {
			t.Fatalf("duplicate request id %q", ev.RequestID)
		}
		ids[ev.RequestID] = true
	}
	// The revision of a created event is assigned under the same lock that
	// appends to the FIFO, so ordering by revision reconstructs the order the
	// requests actually entered the queue.
	enqueued := append([]Event(nil), created...)
	sort.Slice(enqueued, func(i, j int) bool { return enqueued[i].Revision < enqueued[j].Revision })
	for i, item := range snap.Pending {
		if item.RequestID != enqueued[i].RequestID {
			t.Fatalf("pending[%d] is %s, the queue took %s at that place", i, item.RequestID, enqueued[i].RequestID)
		}
	}
	if snap.Revision != n {
		t.Fatalf("revision %d after %d enqueues", snap.Revision, n)
	}
	titles := map[string]bool{}
	for _, item := range snap.Pending {
		titles[item.Title] = true
	}
	if len(titles) != n {
		t.Fatalf("%d distinct titles, want %d", len(titles), n)
	}

	// Answer each one with a text that names its own title: no waiter may
	// receive another request's answer.
	for _, item := range snap.Pending {
		if err := q.Answer(item.RequestID, Answer{FreeText: "re:" + item.Title}); err != nil {
			t.Fatalf("answer %s: %v", item.RequestID, err)
		}
	}
	for title, ch := range waits {
		got := waitResult(t, ch)
		if got.err != nil {
			t.Fatalf("%s: %v", title, got.err)
		}
		if got.label != title {
			t.Fatalf("waiter %s got label %s", title, got.label)
		}
		if got.res.Status != StatusAnswered || got.res.FreeText != "re:"+title {
			t.Fatalf("%s got %+v", title, got.res)
		}
	}
	if after := q.Pending(); len(after.Pending) != 0 || after.Revision != uint64(2*n) {
		t.Fatalf("snapshot after answering everything %+v", after)
	}
	if got := len(rec.ofType(EventResolved)); got != n {
		t.Fatalf("%d resolved events, want %d", got, n)
	}
}

func TestCapacityLimit(t *testing.T) {
	rec := newRecorder()
	q := New(Config{Capacity: 2, Publish: rec.publish})
	defer q.Close()

	waits := map[string]<-chan askResult{
		"one": startAsk(q, context.Background(), "one", testRequest("one")),
		"two": startAsk(q, context.Background(), "two", testRequest("two")),
	}
	snap := waitPending(t, q, 2)

	if _, err := q.Ask(context.Background(), testRequest("three")); !errors.Is(err, ErrFull) {
		t.Fatalf("a full queue must refuse, got %v", err)
	}
	if n := len(q.Pending().Pending); n != 2 {
		t.Fatalf("a refused request must not enter the queue, pending %d", n)
	}
	byTitle := map[string]Item{}
	for _, item := range snap.Pending {
		byTitle[item.Title] = item
	}
	if err := q.Cancel(byTitle["one"].RequestID); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	if got := waitResult(t, waits["one"]); got.res.Status != StatusCancelled {
		t.Fatalf("first %+v", got)
	}
	// A place freed by a cancel takes a new request, which joins the tail.
	third := startAsk(q, context.Background(), "three", testRequest("three"))
	snap = waitPending(t, q, 2)
	if snap.Pending[0].Title != "two" || snap.Pending[1].Title != "three" {
		t.Fatalf("the new request must join the tail, got %+v", snap.Pending)
	}
	if err := q.Cancel(snap.Pending[1].RequestID); err != nil {
		t.Fatalf("cancel third: %v", err)
	}
	if got := waitResult(t, third); got.res.Status != StatusCancelled {
		t.Fatalf("third %+v", got)
	}
	if err := q.Cancel(q.Pending().Pending[0].RequestID); err != nil {
		t.Fatalf("cancel second: %v", err)
	}
	if got := waitResult(t, waits["two"]); got.res.Status != StatusCancelled {
		t.Fatalf("second %+v", got)
	}
}

func TestDefaultCapacityIs128(t *testing.T) {
	clk := newFakeClock()
	q := New(Config{Now: clk.Now, AfterFunc: clk.AfterFunc})
	defer q.Close()
	waits := make([]<-chan askResult, 0, DefaultCapacity)
	for i := 0; i < DefaultCapacity; i++ {
		waits = append(waits, startAsk(q, context.Background(), fmt.Sprint(i), testRequest(fmt.Sprint(i))))
	}
	waitPending(t, q, DefaultCapacity)
	if _, err := q.Ask(context.Background(), testRequest("overflow")); !errors.Is(err, ErrFull) {
		t.Fatalf("request %d must be refused, got %v", DefaultCapacity+1, err)
	}
	q.Close()
	noTimers(t, clk)
	for i, ch := range waits {
		if got := waitResult(t, ch); !errors.Is(got.err, ErrClosed) {
			t.Fatalf("waiter %d: %+v", i, got)
		}
	}
}

func TestAnswerRejections(t *testing.T) {
	clk := newFakeClock()
	rec := newRecorder()
	q := New(Config{Publish: rec.publish, Now: clk.Now, AfterFunc: clk.AfterFunc})
	defer q.Close()

	req := testRequest("Pick")
	req.AllowFreeText = false
	done := startAsk(q, context.Background(), "a", req)
	id := pendingID(t, q)

	for _, c := range []struct {
		name string
		ans  Answer
	}{
		{"unknown option", Answer{SelectedOptionIDs: []string{"nope"}}},
		{"single select with two", Answer{SelectedOptionIDs: []string{"preview", "apply"}}},
		{"free text disabled", Answer{FreeText: "补充"}},
		{"free text added to an option", Answer{SelectedOptionIDs: []string{"preview"}, FreeText: "补充"}},
		{"nothing at all", Answer{}},
		{"blank text only", Answer{FreeText: "   "}},
	} {
		if err := q.Answer(id, c.ans); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v, want ErrInvalid", c.name, err)
		}
	}
	if n := len(q.Pending().Pending); n != 1 {
		t.Fatalf("a refused answer must leave the request pending, pending %d", n)
	}
	if got := len(rec.all()); got != 1 {
		t.Fatalf("a refused answer must publish nothing, events %v", rec.all())
	}
	if err := q.Answer(id, Answer{SelectedOptionIDs: []string{"apply"}}); err != nil {
		t.Fatalf("a legal answer: %v", err)
	}
	if got := waitResult(t, done); got.res.Status != StatusAnswered || got.res.SelectedOptionIDs[0] != "apply" {
		t.Fatalf("result %+v", got)
	}
}

func TestMultiSelectDeduplicates(t *testing.T) {
	q := New(Config{})
	defer q.Close()
	req := testRequest("Pick many")
	req.MultiSelect = true
	done := startAsk(q, context.Background(), "a", req)
	id := pendingID(t, q)
	if err := q.Answer(id, Answer{SelectedOptionIDs: []string{"apply", "preview", "apply", " preview "}}); err != nil {
		t.Fatalf("answer: %v", err)
	}
	got := waitResult(t, done)
	if len(got.res.SelectedOptionIDs) != 2 || got.res.SelectedOptionIDs[0] != "apply" || got.res.SelectedOptionIDs[1] != "preview" {
		t.Fatalf("selected %v", got.res.SelectedOptionIDs)
	}
}

// A submission that lands after the deadline is handled as a timeout: the
// answer is not delivered, the request leaves the queue and the waiter sees
// StatusTimeout, even when the timer has not fired yet.
func TestAnswerAfterDeadlineExpiresTheRequest(t *testing.T) {
	clk := newFakeClock()
	rec := newRecorder()
	var hookCalls atomic.Int32
	q := New(Config{
		Publish:   rec.publish,
		Now:       clk.Now,
		AfterFunc: clk.AfterFunc,
		Escalate:  EscalationFunc(func(context.Context, Request) { hookCalls.Add(1) }),
	})
	defer q.Close()

	req := testRequest("Late")
	req.TimeoutSec = 10
	req.DefaultOptionID = "preview"
	done := startAsk(q, context.Background(), "a", req)
	id := pendingID(t, q)

	clk.Jump(10 * time.Second) // past the deadline, timer not fired yet
	if err := q.Answer(id, Answer{SelectedOptionIDs: []string{"apply"}}); !errors.Is(err, ErrConflict) {
		t.Fatalf("a late answer must be refused as a conflict, got %v", err)
	}
	got := waitResult(t, done)
	if got.err != nil || got.res.Status != StatusTimeout {
		t.Fatalf("result %+v", got)
	}
	noTimers(t, clk)
	if len(got.res.SelectedOptionIDs) != 1 || got.res.SelectedOptionIDs[0] != "preview" {
		t.Fatalf("the timeout must report the default option, got %v", got.res.SelectedOptionIDs)
	}
	if len(rec.ofType(EventExpired)) != 1 || len(rec.ofType(EventResolved)) != 0 {
		t.Fatalf("events %v", rec.all())
	}
	waitFor(t, func() bool { return hookCalls.Load() == 1 })
	if n := len(q.Pending().Pending); n != 0 {
		t.Fatalf("pending %d", n)
	}
}

func TestCancel(t *testing.T) {
	clk := newFakeClock()
	rec := newRecorder()
	q := New(Config{Publish: rec.publish, Now: clk.Now, AfterFunc: clk.AfterFunc})
	defer q.Close()

	if err := q.Cancel("dec_nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cancel of an unknown id: %v", err)
	}
	done := startAsk(q, context.Background(), "a", testRequest("Cancel me"))
	id := pendingID(t, q)
	if err := q.Cancel(id); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	got := waitResult(t, done)
	if got.err != nil || got.res.Status != StatusCancelled {
		t.Fatalf("result %+v", got)
	}
	noTimers(t, clk)
	if len(got.res.SelectedOptionIDs) != 0 || got.res.FreeText != "" {
		t.Fatalf("a cancel carries no option and no text: %+v", got.res)
	}
	if !got.res.RespondedAt.Equal(clk.Now()) {
		t.Fatalf("responded at %v", got.res.RespondedAt)
	}
	if ev := rec.ofRequest(id); len(ev) != 2 || ev[1].Type != EventCancelled {
		t.Fatalf("events %+v", ev)
	}
	if err := q.Cancel(id); !errors.Is(err, ErrConflict) {
		t.Fatalf("a second cancel: %v", err)
	}
	// The timer must be gone: nothing fires after the deadline.
	clk.Advance(time.Hour)
	if len(rec.ofType(EventExpired)) != 0 {
		t.Fatalf("a cancelled request expired later: %v", rec.all())
	}
}

// A cancel that lands after the deadline ends the request as a timeout, so
// the status the waiter sees is still timeout.
func TestCancelAfterDeadlineExpiresTheRequest(t *testing.T) {
	clk := newFakeClock()
	rec := newRecorder()
	q := New(Config{Publish: rec.publish, Now: clk.Now, AfterFunc: clk.AfterFunc})
	defer q.Close()

	req := testRequest("Too late")
	req.TimeoutSec = 5
	done := startAsk(q, context.Background(), "a", req)
	id := pendingID(t, q)

	clk.Jump(6 * time.Second)
	if err := q.Cancel(id); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	if got := waitResult(t, done); got.res.Status != StatusTimeout {
		t.Fatalf("result %+v", got)
	}
	noTimers(t, clk)
	if len(q.Pending().Pending) != 0 {
		t.Fatalf("pending %v", q.Pending().Pending)
	}
}

func TestTimeoutReleasesTheWaiterBeforeTheHook(t *testing.T) {
	clk := newFakeClock()
	rec := newRecorder()
	started := make(chan Request, 1)
	release := make(chan struct{})
	deadline := make(chan bool, 1)
	hook := EscalationFunc(func(ctx context.Context, req Request) {
		_, has := ctx.Deadline()
		deadline <- has
		started <- req
		<-release
	})
	q := New(Config{
		Publish:           rec.publish,
		Now:               clk.Now,
		AfterFunc:         clk.AfterFunc,
		Escalate:          hook,
		EscalationTimeout: 30 * time.Second,
	})
	defer q.Close()

	req := testRequest("Expiring")
	req.TimeoutSec = 5
	req.DefaultOptionID = "apply"
	done := startAsk(q, context.Background(), "a", req)
	id := pendingID(t, q)

	clk.Advance(5 * time.Second)

	// The waiter is released while the hook is still blocked: a slow
	// extension never holds up a terminal state.
	got := waitResult(t, done)
	if got.err != nil || got.res.Status != StatusTimeout {
		t.Fatalf("result %+v", got)
	}
	noTimers(t, clk)
	if len(got.res.SelectedOptionIDs) != 1 || got.res.SelectedOptionIDs[0] != "apply" {
		t.Fatalf("the default option must come back, got %v", got.res.SelectedOptionIDs)
	}
	if got.res.FreeText != "" {
		t.Fatalf("a timeout carries no text: %q", got.res.FreeText)
	}
	if ev := rec.ofRequest(id); len(ev) != 2 || ev[1].Type != EventExpired || ev[1].PendingCount != 0 {
		t.Fatalf("events %+v", ev)
	}
	select {
	case got := <-started:
		if got.Title != "Expiring" || got.TimeoutSec != 5 {
			t.Fatalf("hook request %+v", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the escalation hook never ran")
	}
	if has := <-deadline; !has {
		t.Fatal("the hook context must carry a deadline")
	}
	close(release)
	if n := len(q.Pending().Pending); n != 0 {
		t.Fatalf("pending %d", n)
	}
}

func TestTimeoutWithoutDefaultOption(t *testing.T) {
	clk := newFakeClock()
	rec := newRecorder()
	q := New(Config{Publish: rec.publish, Now: clk.Now, AfterFunc: clk.AfterFunc})
	defer q.Close()

	req := testRequest("No default")
	req.TimeoutSec = 1
	req.Options = nil
	req.AllowFreeText = true
	done := startAsk(q, context.Background(), "a", req)
	pendingID(t, q)

	clk.Advance(time.Second)
	got := waitResult(t, done)
	if got.err != nil || got.res.Status != StatusTimeout {
		t.Fatalf("result %+v", got)
	}
	if len(got.res.SelectedOptionIDs) != 0 || got.res.FreeText != "" {
		t.Fatalf("a timeout without a default carries nothing: %+v", got.res)
	}
	raw, err := json.Marshal(got.res)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"selected_option_ids":[]`) {
		t.Fatalf("result json %s", raw)
	}
}

// The escalation hook has a concurrency cap: a call that arrives while the
// cap is full is dropped, and the queue never waits for it.
func TestEscalationConcurrencyCap(t *testing.T) {
	clk := newFakeClock()
	rec := newRecorder()
	entered := make(chan struct{}, 4)
	release := make(chan struct{})
	var calls atomic.Int32
	q := New(Config{
		Publish:           rec.publish,
		Now:               clk.Now,
		AfterFunc:         clk.AfterFunc,
		MaxEscalations:    1,
		EscalationTimeout: 30 * time.Second,
		Escalate: EscalationFunc(func(ctx context.Context, req Request) {
			calls.Add(1)
			entered <- struct{}{}
			<-release
		}),
	})
	defer q.Close()

	req := testRequest("Cap")
	req.TimeoutSec = 1
	first := startAsk(q, context.Background(), "1", req)
	pendingID(t, q)
	clk.Advance(time.Second)
	waitResult(t, first)
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the first hook never ran")
	}

	second := startAsk(q, context.Background(), "2", req)
	waitPending(t, q, 1)
	clk.Advance(time.Second)
	if got := waitResult(t, second); got.res.Status != StatusTimeout {
		t.Fatalf("second result %+v", got)
	}
	// The second hook is dropped, not queued behind the first.
	time.Sleep(50 * time.Millisecond)
	if n := calls.Load(); n != 1 {
		t.Fatalf("%d hook calls, want 1", n)
	}
	if n := len(q.Pending().Pending); n != 0 {
		t.Fatalf("pending %d", n)
	}
	close(release)
}

// A caller that disconnects cannot receive a result: its request leaves the
// queue, its timer stops and its event says it was cancelled.
func TestCallerDisconnect(t *testing.T) {
	clk := newFakeClock()
	rec := newRecorder()
	var hookCalls atomic.Int32
	q := New(Config{
		Publish:   rec.publish,
		Now:       clk.Now,
		AfterFunc: clk.AfterFunc,
		Escalate:  EscalationFunc(func(context.Context, Request) { hookCalls.Add(1) }),
	})
	defer q.Close()

	ctx, cancel := context.WithCancel(context.Background())
	done := startAsk(q, ctx, "a", testRequest("Gone"))
	id := pendingID(t, q)

	cancel()
	got := waitResult(t, done)
	if !errors.Is(got.err, context.Canceled) {
		t.Fatalf("a disconnected caller must get its own error, got %+v", got)
	}
	if got.res.Status != "" {
		t.Fatalf("a disconnected caller gets no result, got %+v", got.res)
	}
	noTimers(t, clk)
	if n := len(q.Pending().Pending); n != 0 {
		t.Fatalf("the request must leave the queue, pending %d", n)
	}
	ev := terminalEvent(t, rec, id)
	if ev.Type != EventCancelled || ev.PendingCount != 0 {
		t.Fatalf("event %+v", ev)
	}
	// The request is finished, not unknown: a submission names the ending it
	// missed rather than pretending it never existed.
	if err := q.Cancel(id); !errors.Is(err, ErrConflict) {
		t.Fatalf("cancel after the disconnect: %v", err)
	}
	// The timer is stopped: the deadline passes without an expiry.
	clk.Advance(time.Hour)
	if len(rec.ofType(EventExpired)) != 0 || hookCalls.Load() != 0 {
		t.Fatalf("a disconnected request expired later: %v, hooks %d", rec.all(), hookCalls.Load())
	}
	// The terminal record is short-lived: an hour later the ID is unknown
	// again, so the map cannot grow with every request ever answered.
	if err := q.Cancel(id); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cancel after the record expired: %v", err)
	}
}

// One request, many endings racing: the entry is finalized exactly once and
// the waiter receives exactly one outcome.
func TestFinalizeHappensOnce(t *testing.T) {
	for round := 0; round < 40; round++ {
		clk := newFakeClock()
		rec := newRecorder()
		q := New(Config{Publish: rec.publish, Now: clk.Now, AfterFunc: clk.AfterFunc})

		req := testRequest("Race")
		req.MultiSelect = true
		ctx, cancelCtx := context.WithCancel(context.Background())
		done := startAsk(q, ctx, "a", req)
		id := pendingID(t, q)

		var successes atomic.Int32
		var wg sync.WaitGroup
		race := []func(){
			func() {
				if q.Answer(id, Answer{SelectedOptionIDs: []string{"preview"}}) == nil {
					successes.Add(1)
				}
			},
			func() {
				if q.Answer(id, Answer{FreeText: "text"}) == nil {
					successes.Add(1)
				}
			},
			func() {
				if q.Cancel(id) == nil {
					successes.Add(1)
				}
			},
			func() { clk.Advance(time.Hour) },
			func() { cancelCtx() },
		}
		for _, fn := range race {
			wg.Add(1)
			go func(fn func()) {
				defer wg.Done()
				fn()
			}(fn)
		}
		wg.Wait()
		got := waitResult(t, done)

		if n := successes.Load(); n > 1 {
			t.Fatalf("round %d: %d endings succeeded, want at most 1", round, n)
		}
		terminalEvent(t, rec, id)
		terminal := 0
		for _, ev := range rec.ofRequest(id) {
			if ev.Type != EventCreated {
				terminal++
			}
		}
		if terminal != 1 {
			t.Fatalf("round %d: %d terminal events, want 1 (%v)", round, terminal, rec.all())
		}
		if n := len(q.Pending().Pending); n != 0 {
			t.Fatalf("round %d: pending %d", round, n)
		}
		noTimers(t, clk)
		if got.err != nil {
			if !errors.Is(got.err, context.Canceled) {
				t.Fatalf("round %d: unexpected error %v", round, got.err)
			}
		} else if got.res.Status == "" {
			t.Fatalf("round %d: an outcome without a status", round)
		}
		q.Close()
	}
}

func TestCloseReleasesEveryWaiter(t *testing.T) {
	clk := newFakeClock()
	rec := newRecorder()
	q := New(Config{Publish: rec.publish, Now: clk.Now, AfterFunc: clk.AfterFunc})

	waits := make([]<-chan askResult, 0, 3)
	for i := 0; i < 3; i++ {
		waits = append(waits, startAsk(q, context.Background(), fmt.Sprint(i), testRequest(fmt.Sprint(i))))
	}
	waitPending(t, q, 3)

	q.Close()
	noTimers(t, clk)
	for i, ch := range waits {
		if got := waitResult(t, ch); !errors.Is(got.err, ErrClosed) {
			t.Fatalf("waiter %d: %+v", i, got)
		}
	}
	snap := q.Pending()
	if len(snap.Pending) != 0 || snap.Revision != 4 {
		t.Fatalf("snapshot after close %+v", snap)
	}
	if _, err := q.Ask(context.Background(), testRequest("late")); !errors.Is(err, ErrClosed) {
		t.Fatalf("ask after close: %v", err)
	}
	if err := q.Answer("dec_any", Answer{FreeText: "x"}); !errors.Is(err, ErrClosed) {
		t.Fatalf("answer after close: %v", err)
	}
	if err := q.Cancel("dec_any"); !errors.Is(err, ErrClosed) {
		t.Fatalf("cancel after close: %v", err)
	}
	q.Close() // idempotent
	if got := len(rec.ofType(EventCancelled)); got != 3 {
		t.Fatalf("%d cancelled events, want 3", got)
	}
}

// Every timer is stopped by its terminal state: no expiry, no escalation hook
// and no event may fire afterwards.
func TestTimersStopAtTerminalState(t *testing.T) {
	clk := newFakeClock()
	rec := newRecorder()
	var hookCalls atomic.Int32
	q := New(Config{
		Publish:   rec.publish,
		Now:       clk.Now,
		AfterFunc: clk.AfterFunc,
		Escalate:  EscalationFunc(func(context.Context, Request) { hookCalls.Add(1) }),
	})

	req := testRequest("Answered")
	req.TimeoutSec = 30
	answered := startAsk(q, context.Background(), "a", req)
	id := pendingID(t, q)
	if err := q.Answer(id, Answer{SelectedOptionIDs: []string{"preview"}}); err != nil {
		t.Fatalf("answer: %v", err)
	}
	waitResult(t, answered)
	noTimers(t, clk)

	cancelled := startAsk(q, context.Background(), "b", req)
	waitPending(t, q, 1)
	if err := q.Cancel(q.Pending().Pending[0].RequestID); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	waitResult(t, cancelled)
	noTimers(t, clk)

	closed := startAsk(q, context.Background(), "c", req)
	waitPending(t, q, 1)
	q.Close()
	waitResult(t, closed)
	noTimers(t, clk)

	before := len(rec.all())
	clk.Advance(24 * time.Hour)
	if got := len(rec.all()); got != before {
		t.Fatalf("%d events after the deadlines passed, want %d: %v", got, before, rec.all())
	}
	if hookCalls.Load() != 0 {
		t.Fatalf("%d escalation hooks, want 0", hookCalls.Load())
	}
}

// A broadcast event names the request and counts the queue; it never carries
// the question, the context, the options or the reply.
func TestEventsCarryNoRequestContent(t *testing.T) {
	rec := newRecorder()
	q := New(Config{Publish: rec.publish})
	defer q.Close()

	req := testRequest("SECRET-TITLE")
	req.Question = "SECRET-QUESTION"
	req.Context = "SECRET-CONTEXT"
	req.Options = []Option{{ID: "SECRET-OPTION", Label: "SECRET-LABEL", Description: "SECRET-DESC"}}
	done := startAsk(q, context.Background(), "a", req)
	id := pendingID(t, q)
	if err := q.Answer(id, Answer{SelectedOptionIDs: []string{"SECRET-OPTION"}, FreeText: "SECRET-REPLY"}); err != nil {
		t.Fatalf("answer: %v", err)
	}
	waitResult(t, done)

	events := rec.all()
	if len(events) != 2 {
		t.Fatalf("events %v", events)
	}
	for _, ev := range events {
		raw, err := json.Marshal(ev)
		if err != nil {
			t.Fatal(err)
		}
		for _, secret := range []string{"SECRET-TITLE", "SECRET-QUESTION", "SECRET-CONTEXT", "SECRET-OPTION", "SECRET-LABEL", "SECRET-DESC", "SECRET-REPLY"} {
			if strings.Contains(string(raw), secret) {
				t.Fatalf("event leaks %s: %s", secret, raw)
			}
		}
		if ev.InstanceID == "" || ev.RequestID != id {
			t.Fatalf("event %+v", ev)
		}
	}
}

func TestInstancesDifferAndSnapshotIsIndependent(t *testing.T) {
	a := New(Config{})
	defer a.Close()
	b := New(Config{})
	defer b.Close()
	if a.Pending().InstanceID == b.Pending().InstanceID {
		t.Fatal("two queues must not share an instance id")
	}
	if a.Pending().InstanceID == "" {
		t.Fatal("an instance id must be generated")
	}
	snap := a.Pending()
	if snap.Pending == nil {
		t.Fatal("pending must marshal as an empty array, not null")
	}
	raw, err := json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"pending":[]`) || !strings.Contains(string(raw), `"revision":0`) {
		t.Fatalf("snapshot json %s", raw)
	}

	// A snapshot owns its option slice: a caller may edit what it was handed.
	req := testRequest("Owned")
	done := startAsk(a, context.Background(), "a", req)
	snap = waitPending(t, a, 1)
	snap.Pending[0].Options[0].Label = "MUTATED"
	if got := a.Pending().Pending[0].Options[0].Label; got != "Preview" {
		t.Fatalf("a snapshot edit reached the queue: %q", got)
	}
	if err := a.Cancel(a.Pending().Pending[0].RequestID); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	waitResult(t, done)
}

func TestAskRefusesAnInvalidRequest(t *testing.T) {
	q := New(Config{})
	defer q.Close()
	for _, c := range []struct {
		name string
		req  Request
	}{
		{"no title", Request{Question: "q", AllowFreeText: true}},
		{"blank question", Request{Title: "t", Question: "   ", AllowFreeText: true}},
		{"timeout too long", Request{Title: "t", Question: "q", AllowFreeText: true, TimeoutSec: MaxTimeoutSec + 1}},
		{"negative timeout", Request{Title: "t", Question: "q", AllowFreeText: true, TimeoutSec: -1}},
		{"free text disabled without options", Request{Title: "t", Question: "q"}},
		{"default option missing", Request{Title: "t", Question: "q", AllowFreeText: true, DefaultOptionID: "nope"}},
		{"duplicate option ids", Request{Title: "t", Question: "q", AllowFreeText: true, Options: []Option{{ID: "a", Label: "A"}, {ID: "a", Label: "B"}}}},
	} {
		if _, err := q.Ask(context.Background(), c.req); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v, want ErrInvalid", c.name, err)
		}
	}
	if n := len(q.Pending().Pending); n != 0 {
		t.Fatalf("a refused request entered the queue, pending %d", n)
	}
}

// waitFor polls a condition a bounded number of times.
func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition never became true")
		}
		time.Sleep(time.Millisecond)
	}
}

// Deadlines are wall-clock timestamps: the monotonic reading is stripped, so
// a deadline is compared against the wall clock rather than against the
// process's own uptime, which a sleeping machine pauses.
func TestDeadlinesCarryNoMonotonicReading(t *testing.T) {
	q := New(Config{}) // the real clock, which does carry a monotonic reading
	defer q.Close()

	done := startAsk(q, context.Background(), "a", testRequest("Wall clock"))
	item := waitPending(t, q, 1).Pending[0]
	for name, at := range map[string]time.Time{"created_at": item.CreatedAt, "expires_at": item.ExpiresAt} {
		if strings.Contains(at.String(), "m=") {
			t.Fatalf("%s carries a monotonic reading: %s", name, at)
		}
		if at.Location() != time.UTC {
			t.Fatalf("%s is not UTC: %s", name, at)
		}
	}
	if want := item.CreatedAt.Add(300 * time.Second); !item.ExpiresAt.Equal(want) {
		t.Fatalf("expires_at %s, want %s", item.ExpiresAt, want)
	}
	if err := q.Cancel(item.RequestID); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	got := waitResult(t, done)
	if strings.Contains(got.res.RespondedAt.String(), "m=") || got.res.RespondedAt.Location() != time.UTC {
		t.Fatalf("responded_at %s", got.res.RespondedAt)
	}
}

// The queue rechecks the wall clock once a second while requests wait, and
// stops when the queue empties: the recheck is a timer, so nothing to leak.
func TestWallClockRecheckRunsOnlyWhileRequestsWait(t *testing.T) {
	clk := newFakeClock()
	q := New(Config{Now: clk.Now, AfterFunc: clk.AfterFunc})
	defer q.Close()
	if n := clk.Live(); n != 0 {
		t.Fatalf("an idle queue armed %d timers", n)
	}

	req := testRequest("Waits")
	req.TimeoutSec = 300
	done := startAsk(q, context.Background(), "a", req)
	id := pendingID(t, q)
	// One deadline timer and one recheck.
	if n := clk.Live(); n != 2 {
		t.Fatalf("%d timers, want the deadline and the recheck", n)
	}
	for i := 0; i < 3; i++ {
		clk.Advance(time.Second)
		if n := clk.Live(); n != 2 {
			t.Fatalf("after %d seconds: %d timers, want the recheck armed again", i+1, n)
		}
	}
	if err := q.Cancel(id); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	waitResult(t, done)
	noTimers(t, clk)
}

// A machine that sleeps pauses the monotonic clock: timers that should have
// fired do not, while the wall clock moves on. The recheck catches up on its
// first tick after waking, even when the request's own timer never fired.
func TestWallClockRecheckExpiresAfterASleep(t *testing.T) {
	clk := newFakeClock()
	rec := newRecorder()
	q := New(Config{
		Publish: rec.publish,
		Now:     clk.Now,
		// Only the one-second recheck is armed: every longer timer is dropped,
		// so only the recheck can end the request.
		AfterFunc: func(d time.Duration, f func()) func() bool {
			if d > watchInterval {
				return func() bool { return false }
			}
			return clk.AfterFunc(d, f)
		},
	})
	defer q.Close()

	req := testRequest("Slept")
	req.TimeoutSec = 10
	done := startAsk(q, context.Background(), "a", req)
	id := pendingID(t, q)

	clk.Jump(11 * time.Second) // the machine slept; no timer fired
	clk.Advance(time.Second)   // the first recheck after waking catches up

	got := waitResult(t, done)
	if got.err != nil || got.res.Status != StatusTimeout {
		t.Fatalf("result %+v", got)
	}
	if !got.res.RespondedAt.Equal(clk.Now()) {
		t.Fatalf("responded_at %s, want the wall clock %s", got.res.RespondedAt, clk.Now())
	}
	if ev := rec.ofRequest(id); len(ev) != 2 || ev[1].Type != EventExpired {
		t.Fatalf("events %+v", ev)
	}
	if n := len(q.Pending().Pending); n != 0 {
		t.Fatalf("pending %d", n)
	}
}

// A timer armed before the wall clock jumped backwards fires while the
// deadline is still ahead: the request is armed again for the remainder
// instead of ending early.
func TestClockRollbackRearmsInsteadOfExpiring(t *testing.T) {
	clk := newFakeClock()
	rec := newRecorder()
	q := New(Config{Publish: rec.publish, Now: clk.Now, AfterFunc: clk.AfterFunc})
	defer q.Close()

	req := testRequest("Rollback")
	req.TimeoutSec = 10
	done := startAsk(q, context.Background(), "a", req)
	id := pendingID(t, q)

	clk.Jump(-30 * time.Second) // the wall clock steps back
	clk.FireAll()               // every armed timer fires, none of them due
	if n := len(rec.ofType(EventExpired)); n != 0 {
		t.Fatalf("%d expiries while the wall clock read before the deadline: %v", n, rec.all())
	}
	if n := len(q.Pending().Pending); n != 1 {
		t.Fatalf("a rollback ended the request early, pending %d", n)
	}
	// The deadline timer was armed again, alongside the recheck.
	if n := clk.Live(); n != 2 {
		t.Fatalf("%d timers after the rollback, want the deadline and the recheck", n)
	}

	// The deadline is the wall-clock instant it always was: 40 seconds after
	// the rollback, which is 10 seconds after the original enqueue.
	clk.Advance(39 * time.Second)
	if n := len(q.Pending().Pending); n != 1 {
		t.Fatalf("the request expired before its wall-clock deadline, pending %d", n)
	}
	clk.Advance(time.Second)
	got := waitResult(t, done)
	if got.err != nil || got.res.Status != StatusTimeout {
		t.Fatalf("result %+v", got)
	}
	if !got.res.RespondedAt.Equal(clk.Now()) {
		t.Fatalf("responded_at %s, want %s", got.res.RespondedAt, clk.Now())
	}
	noTimers(t, clk)
	if ev := rec.ofRequest(id); len(ev) != 2 || ev[1].Type != EventExpired {
		t.Fatalf("events %+v", ev)
	}
}

// An ID the queue has ended is a conflict; an ID it never handed out is
// unknown. The record is bounded by count, so a long-running queue cannot
// grow with every request ever answered.
func TestFinishedRequestsAreConflictsUntilEvicted(t *testing.T) {
	q := New(Config{TerminalCapacity: 2, TerminalTTL: time.Hour})
	defer q.Close()

	if err := q.Answer("dec_never", Answer{FreeText: "x"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("an ID this queue never handed out: %v, want ErrNotFound", err)
	}
	if err := q.Cancel("dec_never"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("an ID this queue never handed out: %v, want ErrNotFound", err)
	}

	ids := make([]string, 0, 3)
	for i := 0; i < 3; i++ {
		done := startAsk(q, context.Background(), fmt.Sprint(i), testRequest(fmt.Sprint(i)))
		id := pendingID(t, q)
		if err := q.Cancel(id); err != nil {
			t.Fatalf("cancel %d: %v", i, err)
		}
		waitResult(t, done)
		ids = append(ids, id)
	}
	for _, id := range ids[1:] {
		if err := q.Answer(id, Answer{FreeText: "late"}); !errors.Is(err, ErrConflict) {
			t.Fatalf("%s: %v, want ErrConflict", id, err)
		}
		if err := q.Cancel(id); !errors.Is(err, ErrConflict) {
			t.Fatalf("%s: %v, want ErrConflict", id, err)
		}
	}
	if err := q.Cancel(ids[0]); !errors.Is(err, ErrNotFound) {
		t.Fatalf("an evicted record must be unknown again: %v", err)
	}
}

// The record is short-lived as well: past its TTL the ID is unknown, so the
// queue forgets what it ended.
func TestFinishedRequestsAreForgottenAfterTheTTL(t *testing.T) {
	clk := newFakeClock()
	q := New(Config{Now: clk.Now, AfterFunc: clk.AfterFunc, TerminalTTL: 30 * time.Second})
	defer q.Close()

	done := startAsk(q, context.Background(), "a", testRequest("Forgotten"))
	id := pendingID(t, q)
	if err := q.Cancel(id); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	waitResult(t, done)

	if err := q.Answer(id, Answer{FreeText: "late"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("%v, want ErrConflict while the record is fresh", err)
	}
	clk.Advance(31 * time.Second)
	if err := q.Answer(id, Answer{FreeText: "later"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("%v, want ErrNotFound after the TTL", err)
	}
	noTimers(t, clk)
}

// Every ending — answered, cancelled, expired, disconnected, closed — leaves
// no goroutine behind: the recheck is a timer, and the escalation hook is
// bounded.
func TestLifecycleLeavesNoGoroutineBehind(t *testing.T) {
	before := runtime.NumGoroutine()
	clk := newFakeClock()
	q := New(Config{
		Now:       clk.Now,
		AfterFunc: clk.AfterFunc,
		Escalate:  EscalationFunc(func(context.Context, Request) {}),
	})

	// Answered.
	answered := startAsk(q, context.Background(), "a", testRequest("Answered"))
	if err := q.Answer(pendingID(t, q), Answer{FreeText: "ok"}); err != nil {
		t.Fatalf("answer: %v", err)
	}
	waitResult(t, answered)

	// Cancelled.
	cancelled := startAsk(q, context.Background(), "b", testRequest("Cancelled"))
	if err := q.Cancel(pendingID(t, q)); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	waitResult(t, cancelled)

	// Expired, with the hook running.
	req := testRequest("Expired")
	req.TimeoutSec = 5
	expired := startAsk(q, context.Background(), "c", req)
	pendingID(t, q)
	clk.Advance(5 * time.Second)
	waitResult(t, expired)

	// Disconnected.
	ctx, cancel := context.WithCancel(context.Background())
	gone := startAsk(q, ctx, "d", testRequest("Gone"))
	pendingID(t, q)
	cancel()
	waitResult(t, gone)

	// Closed with a waiter.
	closed := startAsk(q, context.Background(), "e", testRequest("Closed"))
	pendingID(t, q)
	q.Close()
	waitResult(t, closed)

	deadline := time.Now().Add(5 * time.Second)
	for {
		if n := runtime.NumGoroutine(); n <= before {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d goroutines after the lifecycle, %d before it", runtime.NumGoroutine(), before)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
