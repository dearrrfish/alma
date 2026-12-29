package decision

import (
	"context"
	"time"
)

// Escalation bounds.
const (
	// DefaultEscalationTimeout bounds one EscalationHook call.
	DefaultEscalationTimeout = 5 * time.Second
	// DefaultMaxEscalations bounds how many EscalationHook calls run at once.
	DefaultMaxEscalations = 4
)

// EscalationHook is told when a request expires unanswered, so an extension
// can pass it on — a phone notification, a system alert. It is optional:
// Config.Escalate may be nil, and the default does nothing.
//
// OnTimeout runs on its own goroutine, after the waiting caller has already
// been released with the timeout result. The context carries a deadline
// (Config.EscalationTimeout) and must be respected: the queue never waits for
// the hook, and a call that arrives while Config.MaxEscalations are already
// running is dropped rather than queued.
type EscalationHook interface {
	// OnTimeout reports that request expired unanswered.
	OnTimeout(ctx context.Context, request Request)
}

// EscalationFunc adapts a function to EscalationHook.
type EscalationFunc func(ctx context.Context, request Request)

// OnTimeout calls f.
func (f EscalationFunc) OnTimeout(ctx context.Context, request Request) { f(ctx, request) }

// NoEscalation is the hook that does nothing.
type NoEscalation struct{}

// OnTimeout does nothing.
func (NoEscalation) OnTimeout(context.Context, Request) {}

// escalate starts the hook for an expired item, if there is one and a slot is
// free. It never blocks: at the concurrency cap the call is dropped, because
// a notification must not hold up the queue.
func (q *Queue) escalate(item Item) {
	if q.hook == nil {
		return
	}
	select {
	case q.hookSlots <- struct{}{}:
	default:
		return
	}
	go func() {
		defer func() { <-q.hookSlots }()
		ctx, cancel := context.WithTimeout(context.Background(), q.hookWait)
		defer cancel()
		q.hook.OnTimeout(ctx, item.Request)
	}()
}
