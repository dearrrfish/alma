package decision

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"slices"
	"sync"
	"time"
)

// Queue is the authoritative decision queue of one server instance. Requests
// wait in FIFO order; each one ends exactly once — answered, cancelled,
// expired, or released by a shutdown — and the person may skip the head and
// answer another request first.
//
// Every terminal path shares the same shape: check the state under the lock,
// take the entry out of the queue and the map, bump the revision, then stop
// the timer, wake the waiter, publish the event and start the escalation hook
// outside the lock. Nothing waits for a network, a UI or an extension hook
// while holding the lock.
//
// Deadlines are wall-clock instants: ExpiresAt carries no monotonic reading,
// so a comparison against the clock the queue reads is a comparison of
// timestamps. While anything waits, one timer rechecks the wall clock every
// second, which is what catches a deadline a sleeping machine let pass; a
// timer that fires after the wall clock jumped backwards arms itself again
// instead of expiring a request early.
type Queue struct {
	capacity    int
	publish     func(Event)
	instanceID  string
	now         func() time.Time
	afterFunc   func(time.Duration, func()) func() bool
	hook        EscalationHook
	hookWait    time.Duration
	hookSlots   chan struct{}
	terminalCap int
	terminalTTL time.Duration

	mu       sync.Mutex
	closed   bool
	entries  map[string]*entry
	order    []*entry // FIFO: entries in the order they were enqueued
	revision uint64
	// watchOn is the wall-clock recheck; watchGen invalidates a callback of
	// a timer that has already been replaced or stopped.
	watchOn   bool
	watchGen  uint64
	watchStop func() bool
	// terminal remembers recently ended IDs, bounded and short-lived, so a
	// repeated submission is told the request is finished (ErrConflict)
	// rather than unknown (ErrNotFound).
	terminal  map[string]time.Time
	terminalQ []string

	emitMu sync.Mutex
}

// entry is one pending request.
type entry struct {
	item  Item
	done  chan outcome // buffered 1, so ending a request never blocks
	timer func() bool  // stops the deadline timer; nil once taken
}

// outcome is what the waiter of one request receives: a result, or the error
// that ended the wait without one.
type outcome struct {
	result Result
	err    error
}

// New starts a queue. Capacity 0 is DefaultCapacity; Publish, Now, AfterFunc
// and Escalate may all be nil.
func New(cfg Config) *Queue {
	q := &Queue{
		capacity:    cfg.Capacity,
		publish:     cfg.Publish,
		instanceID:  cfg.InstanceID,
		now:         cfg.Now,
		afterFunc:   cfg.AfterFunc,
		hook:        cfg.Escalate,
		hookWait:    cfg.EscalationTimeout,
		terminalCap: cfg.TerminalCapacity,
		terminalTTL: cfg.TerminalTTL,
		entries:     map[string]*entry{},
		terminal:    map[string]time.Time{},
	}
	if q.capacity <= 0 {
		q.capacity = DefaultCapacity
	}
	if q.terminalCap <= 0 {
		q.terminalCap = DefaultTerminalCapacity
	}
	if q.terminalTTL <= 0 {
		q.terminalTTL = DefaultTerminalTTL
	}
	if q.instanceID == "" {
		q.instanceID = newInstanceID()
	}
	if q.now == nil {
		q.now = time.Now
	}
	if q.afterFunc == nil {
		q.afterFunc = func(d time.Duration, f func()) func() bool {
			return time.AfterFunc(d, f).Stop
		}
	}
	if q.hookWait <= 0 {
		q.hookWait = DefaultEscalationTimeout
	}
	slots := cfg.MaxEscalations
	if slots <= 0 {
		slots = DefaultMaxEscalations
	}
	q.hookSlots = make(chan struct{}, slots)
	return q
}

// Ask enqueues req and waits for its terminal state: a person's answer, an
// explicit cancel, the deadline, the caller going away or the queue shutting
// down.
//
// It returns ErrInvalid for a request that breaks the contract, ErrFull when
// Capacity requests already wait, ErrClosed after Close, and ctx.Err() when
// the caller disconnects first — a caller that is gone cannot receive a
// result, so its request is cancelled and removed. A nil error carries a
// Result whose Status is StatusAnswered, StatusCancelled or StatusTimeout.
func (q *Queue) Ask(ctx context.Context, req Request) (Result, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	req = req.sanitized()
	if err := req.Validate(); err != nil {
		return Result{}, err
	}
	seconds := req.TimeoutSec
	if seconds <= 0 {
		seconds = DefaultTimeoutSec
	}
	wait := time.Duration(seconds) * time.Second
	req.TimeoutSec = seconds
	item := cloneItem(Item{Request: req, RequestID: newRequestID()})

	q.mu.Lock()
	if q.closed {
		q.mu.Unlock()
		return Result{}, ErrClosed
	}
	if len(q.entries) >= q.capacity {
		q.mu.Unlock()
		return Result{}, ErrFull
	}
	if err := ctx.Err(); err != nil {
		q.mu.Unlock()
		return Result{}, err
	}
	now := q.now()
	deadline := now.Add(wait)
	item.CreatedAt, item.ExpiresAt = wallClock(now), wallClock(deadline)
	e := &entry{item: item, done: make(chan outcome, 1)}
	q.entries[item.RequestID] = e
	q.order = append(q.order, e)
	q.revision++
	rev := q.revision
	count := len(q.entries)
	q.mu.Unlock()
	q.emit(Event{Type: EventCreated, Revision: rev, RequestID: item.RequestID, PendingCount: count})

	// The timer is armed outside the lock and only then claimed under it, so
	// an answer that lands first cannot leave a live timer behind. The
	// wall-clock recheck is armed alongside it.
	q.rearm(e, deadline.Sub(q.now()))
	q.armWatchdog()

	select {
	case out := <-e.done:
		return out.result, out.err
	case <-ctx.Done():
		// The caller is gone: nobody can receive a result, so the request
		// leaves the queue and its timer is stopped.
		q.disconnect(item.RequestID, ctx.Err())
		return Result{}, ctx.Err()
	}
}

// Pending is the FIFO snapshot the desktop reads: the instance ID, the
// revision and every waiting request with its ID and deadline. The returned
// items own their option slices and may be read freely.
func (q *Queue) Pending() Snapshot {
	q.mu.Lock()
	defer q.mu.Unlock()
	items := make([]Item, 0, len(q.order))
	for _, e := range q.order {
		items = append(items, cloneItem(e.item))
	}
	return Snapshot{InstanceID: q.instanceID, Revision: q.revision, Pending: items}
}

// Answer submits a person's answer for id.
//
// It returns ErrInvalid for an answer that breaks the contract (the request
// stays pending), ErrConflict when the request is finished — a repeated
// submit, a request already cancelled or expired, or a deadline that passed
// before the submission landed, in which case the request expires as a
// timeout and the answer is not delivered — ErrNotFound for an ID this queue
// does not know, and ErrClosed after Close. The answer is never handed to
// another request.
func (q *Queue) Answer(id string, ans Answer) error {
	q.mu.Lock()
	e := q.entries[id]
	if e == nil {
		err := q.goneLocked(id)
		q.mu.Unlock()
		return err
	}
	now := q.now()
	if !now.Before(e.item.ExpiresAt) {
		// The deadline came first: the request ends as a timeout and the
		// submission is refused, never handed to another request.
		stops, rev, count := q.removeLocked(e)
		q.mu.Unlock()
		q.finish(e, stops, rev, count, outcome{result: timeoutResult(e.item, now)}, EventExpired, true)
		return ErrConflict
	}
	normalized, err := e.item.Request.normalizeAnswer(ans)
	if err != nil {
		q.mu.Unlock()
		return err
	}
	stops, rev, count := q.removeLocked(e)
	q.mu.Unlock()
	q.finish(e, stops, rev, count, outcome{result: Result{
		Status:            StatusAnswered,
		SelectedOptionIDs: normalized.SelectedOptionIDs,
		FreeText:          normalized.FreeText,
		RespondedAt:       wallClock(now),
	}}, EventResolved, false)
	return nil
}

// Cancel is the person's explicit cancel of id: the waiter ends with
// StatusCancelled and empty option and text fields.
//
// It returns ErrConflict when the request is already finished, ErrNotFound
// for an ID this queue does not know and ErrClosed after Close. A cancel that
// lands after the deadline ends the request as a timeout instead, which still
// leaves nothing pending, so it reports no error.
func (q *Queue) Cancel(id string) error {
	q.mu.Lock()
	e := q.entries[id]
	if e == nil {
		err := q.goneLocked(id)
		q.mu.Unlock()
		return err
	}
	now := q.now()
	if !now.Before(e.item.ExpiresAt) {
		stops, rev, count := q.removeLocked(e)
		q.mu.Unlock()
		q.finish(e, stops, rev, count, outcome{result: timeoutResult(e.item, now)}, EventExpired, true)
		return nil
	}
	stops, rev, count := q.removeLocked(e)
	q.mu.Unlock()
	q.finish(e, stops, rev, count, outcome{result: cancelledResult(now)}, EventCancelled, false)
	return nil
}

// Close shuts the queue down: every waiting request is released with
// ErrClosed, its timer is stopped, and later calls report ErrClosed. Close is
// idempotent. An escalation hook already running is not waited for; each call
// is bounded by Config.EscalationTimeout.
func (q *Queue) Close() {
	q.mu.Lock()
	if q.closed {
		q.mu.Unlock()
		return
	}
	q.closed = true
	closing := q.order
	q.order = nil
	q.entries = map[string]*entry{}
	q.terminal = map[string]time.Time{}
	q.terminalQ = nil
	type released struct {
		e    *entry
		stop func() bool
	}
	list := make([]released, 0, len(closing))
	for _, e := range closing {
		list = append(list, released{e: e, stop: e.timer})
		e.timer = nil
	}
	watch := q.disarmWatchdogLocked()
	q.revision++
	rev := q.revision
	q.mu.Unlock()
	if watch != nil {
		watch()
	}
	for i, r := range list {
		if r.stop != nil {
			r.stop()
		}
		r.e.done <- outcome{err: ErrClosed}
		q.emit(Event{
			Type:         EventCancelled,
			Revision:     rev,
			RequestID:    r.e.item.RequestID,
			PendingCount: len(list) - i - 1,
		})
	}
}

// expire ends id as a timeout, the deadline having passed.
//
// It rechecks the deadline rather than trusting the timer: after the wall
// clock jumps backwards a timer armed before the jump fires while the
// deadline is still ahead, and then it is armed again for the remainder
// instead of ending the request early.
func (q *Queue) expire(id string) {
	q.mu.Lock()
	e := q.entries[id]
	if e == nil {
		q.mu.Unlock()
		return
	}
	now := q.now()
	if now.Before(e.item.ExpiresAt) {
		remaining := e.item.ExpiresAt.Sub(now)
		e.timer = nil // this timer has fired
		q.mu.Unlock()
		q.rearm(e, remaining)
		return
	}
	stops, rev, count := q.removeLocked(e)
	q.mu.Unlock()
	q.finish(e, stops, rev, count, outcome{result: timeoutResult(e.item, now)}, EventExpired, true)
}

// disconnect ends id for a caller that went away: the request leaves the
// queue and its timer stops, and the caller — which is gone — gets no result.
// A deadline that had already passed still ends it as a timeout.
func (q *Queue) disconnect(id string, err error) {
	q.mu.Lock()
	e := q.entries[id]
	if e == nil {
		q.mu.Unlock()
		return
	}
	now := q.now()
	expired := !now.Before(e.item.ExpiresAt)
	stops, rev, count := q.removeLocked(e)
	q.mu.Unlock()
	if expired {
		q.finish(e, stops, rev, count, outcome{result: timeoutResult(e.item, now)}, EventExpired, true)
		return
	}
	q.finish(e, stops, rev, count, outcome{err: err}, EventCancelled, false)
}

// removeLocked takes e out of the queue and the map and bumps the revision.
// The caller holds q.mu and has already checked the state it cares about. The
// returned functions stop the timers this ending obsoletes, and are called
// outside the lock.
func (q *Queue) removeLocked(e *entry) (stops []func() bool, rev uint64, count int) {
	delete(q.entries, e.item.RequestID)
	for i, other := range q.order {
		if other == e {
			q.order = slices.Delete(q.order, i, i+1)
			break
		}
	}
	if stop := e.timer; stop != nil {
		e.timer = nil
		stops = append(stops, stop)
	}
	q.revision++
	q.rememberLocked(e.item.RequestID)
	if len(q.entries) == 0 {
		if watch := q.disarmWatchdogLocked(); watch != nil {
			stops = append(stops, watch)
		}
	}
	return stops, q.revision, len(q.entries)
}

// finish does the work of a terminal state that must happen outside the lock:
// stop the timers, wake the waiter, publish the event, then start the
// escalation hook. Releasing the waiter comes first, so a slow hook never
// delays an answer or a timeout.
func (q *Queue) finish(e *entry, stops []func() bool, rev uint64, count int, out outcome, eventType string, escalate bool) {
	for _, stop := range stops {
		if stop != nil {
			stop()
		}
	}
	e.done <- out
	if eventType != "" {
		q.emit(Event{
			Type:         eventType,
			Revision:     rev,
			RequestID:    e.item.RequestID,
			PendingCount: count,
		})
	}
	if escalate {
		q.escalate(e.item)
	}
}

// goneLocked is the error for an ID that is not pending: a conflict when the
// queue still remembers ending it, closed after Close, and unknown otherwise.
func (q *Queue) goneLocked(id string) error {
	if q.closed {
		return ErrClosed
	}
	if q.rememberedLocked(id) {
		return ErrConflict
	}
	return ErrNotFound
}

// rememberLocked records that id has ended, keeping the record set bounded in
// both count and age. An evicted ID is unknown again.
func (q *Queue) rememberLocked(id string) {
	now := q.now()
	q.pruneTerminalLocked(now)
	q.terminal[id] = now
	q.terminalQ = append(q.terminalQ, id)
	for len(q.terminalQ) > q.terminalCap {
		old := q.terminalQ[0]
		q.terminalQ = q.terminalQ[1:]
		delete(q.terminal, old)
	}
}

// rememberedLocked reports whether id ended recently enough to be told apart
// from an ID this queue never handed out.
func (q *Queue) rememberedLocked(id string) bool {
	if q.terminal == nil {
		return false
	}
	q.pruneTerminalLocked(q.now())
	_, ok := q.terminal[id]
	return ok
}

// pruneTerminalLocked drops the records whose TTL has passed. They are kept
// in the order they were added, so the oldest sit at the front.
func (q *Queue) pruneTerminalLocked(now time.Time) {
	for len(q.terminalQ) > 0 {
		id := q.terminalQ[0]
		at, ok := q.terminal[id]
		if ok && now.Sub(at) < q.terminalTTL {
			return
		}
		q.terminalQ = q.terminalQ[1:]
		delete(q.terminal, id)
	}
}

// rearm arms the deadline timer of e and claims it under the lock, so a
// request that ends while the timer is being armed leaves nothing behind.
func (q *Queue) rearm(e *entry, d time.Duration) {
	stop := q.afterFunc(d, func() { q.expire(e.item.RequestID) })
	q.mu.Lock()
	live := q.entries[e.item.RequestID] == e
	if live {
		e.timer = stop
	}
	q.mu.Unlock()
	if !live {
		stop()
	}
}

// watchInterval is how often the wall clock is rechecked while requests wait.
const watchInterval = time.Second

// armWatchdog arms the wall-clock recheck if requests are waiting and it is
// not already armed. It runs on the queue's own clock, so a test drives it
// with the same fake clock, and it starts no goroutine, so nothing can leak.
func (q *Queue) armWatchdog() {
	q.mu.Lock()
	if q.closed || len(q.entries) == 0 || q.watchOn {
		q.mu.Unlock()
		return
	}
	q.watchOn = true
	gen := q.watchGen
	q.mu.Unlock()
	stop := q.afterFunc(watchInterval, func() { q.tick(gen) })
	q.mu.Lock()
	live := q.watchOn && q.watchGen == gen && len(q.entries) > 0 && !q.closed
	if live {
		q.watchStop = stop
	}
	q.mu.Unlock()
	if !live {
		stop()
	}
}

// disarmWatchdogLocked stops the recheck; the caller holds q.mu and calls the
// returned function outside it.
func (q *Queue) disarmWatchdogLocked() func() bool {
	if !q.watchOn {
		return nil
	}
	q.watchOn = false
	q.watchGen++
	stop := q.watchStop
	q.watchStop = nil
	return stop
}

// tick is one wall-clock recheck. Every request whose deadline has passed
// ends as a timeout here, whether or not its own timer fired: a machine that
// slept pauses the monotonic clock and leaves timers behind, so the first
// check after it wakes catches up. The next check is armed again while
// requests still wait, and only then.
func (q *Queue) tick(gen uint64) {
	q.mu.Lock()
	if !q.watchOn || q.watchGen != gen {
		q.mu.Unlock()
		return
	}
	q.watchOn = false
	q.watchGen++
	q.watchStop = nil
	if q.closed || len(q.entries) == 0 {
		q.mu.Unlock()
		return
	}
	now := q.now()
	due := make([]*entry, 0, 4)
	for _, e := range q.order {
		if !now.Before(e.item.ExpiresAt) {
			due = append(due, e)
		}
	}
	type expired struct {
		e     *entry
		stops []func() bool
		rev   uint64
		count int
	}
	list := make([]expired, 0, len(due))
	for _, e := range due {
		stops, rev, count := q.removeLocked(e)
		list = append(list, expired{e: e, stops: stops, rev: rev, count: count})
	}
	q.mu.Unlock()
	for _, x := range list {
		q.finish(x.e, x.stops, x.rev, x.count, outcome{result: timeoutResult(x.e.item, now)}, EventExpired, true)
	}
	q.armWatchdog()
}

// wallClock is the timestamp form the queue stores and compares: UTC, with
// the monotonic reading removed, so two instants are compared as wall-clock
// timestamps rather than by the process's own uptime.
func wallClock(t time.Time) time.Time {
	return t.UTC().Round(0)
}

// emit publishes one event. It is never called with q.mu held; emitMu only
// serializes callbacks. Consumers order updates by revision. Publish itself
// must not block.
func (q *Queue) emit(ev Event) {
	if q.publish == nil {
		return
	}
	ev.InstanceID = q.instanceID
	q.emitMu.Lock()
	q.publish(ev)
	q.emitMu.Unlock()
}

// cancelledResult is the outcome of an explicit cancel: no option, no text.
func cancelledResult(now time.Time) Result {
	return Result{
		Status:            StatusCancelled,
		SelectedOptionIDs: []string{},
		FreeText:          "",
		RespondedAt:       wallClock(now),
	}
}

// timeoutResult is the outcome of a deadline that passed unanswered: the
// default option when the request named one, and no text. A default is a
// suggestion, not an authorization.
func timeoutResult(item Item, now time.Time) Result {
	selected := []string{}
	if item.DefaultOptionID != "" {
		selected = []string{item.DefaultOptionID}
	}
	return Result{
		Status:            StatusTimeout,
		SelectedOptionIDs: selected,
		FreeText:          "",
		RespondedAt:       wallClock(now),
	}
}

func cloneItem(item Item) Item {
	options := make([]Option, len(item.Options))
	copy(options, item.Options)
	item.Options = options
	return item
}

// newRequestID returns an unguessable ID: 144 random bits, base64url.
func newRequestID() string {
	var b [18]byte
	rand.Read(b[:])
	return "dec_" + base64.RawURLEncoding.EncodeToString(b[:])
}

// newInstanceID names one queue, so a desktop that meets a new instance resets
// its revision and its drafts.
func newInstanceID() string {
	var b [12]byte
	rand.Read(b[:])
	return "ins_" + hex.EncodeToString(b[:])
}
