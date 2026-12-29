//go:build !js

package app

import (
	"context"
	"sync/atomic"
	"time"

	"github.com/yetone/alma/desktop-native/internal/api"
	"github.com/yetone/alma/desktop-native/internal/sidecar"
)

// BackendContext ends when the root closes, even during an attach or handoff.
func (a *App) BackendContext() context.Context { return a.ctx }

// StartDecisions is called only by the native root after publishing the
// sidecar. The holder can change on daemon handoff, and supervision can
// replace the credential without replacing the server pointer.
func (a *App) StartDecisions(holder *atomic.Pointer[sidecar.Server]) {
	if a.decisions != nil || a.ctx.Err() != nil {
		return
	}
	c := &decisionController{root: a}
	a.decisions = c
	ctx, post := a.ctx, a.win.Post
	check := func() {
		if ctx.Err() != nil {
			return
		}
		// The panel presents the root's pending tool approvals next to the
		// service's decisions, so their watcher cannot wait for a sidebar
		// (decision_approvals.go). Starting it is idempotent.
		a.msgPending()
		server := holder.Load()
		var base string
		var access sidecar.DecisionAccess
		if server != nil && a.client != nil && !a.client.Remote {
			// The holder can publish a starting server before its port settles.
			// Connect publishes the final local URL on this thread.
			base, access = a.client.Base, server.DecisionAccess()
		}
		c.checkConnection(ctx, post, base, access, func() bool {
			return server != nil && holder.Load() == server && server.DecisionAccess() == access &&
				a.client != nil && !a.client.Remote && a.client.Base == base
		})
	}
	check()
	go func() {
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				post(check)
			}
		}
	}()
}

type decisionClient interface {
	InstanceID() string
	Watch(context.Context, func(uint64)) error
	Pending(context.Context) (api.DecisionSnapshot, error)
	Submit(context.Context, string, []string, string, bool) error
}

// One connection per Watch attempt. Its identity fences already-posted UI
// work, even if a new watch uses the same instance and request IDs.
type decisionConnection struct {
	ctx      context.Context
	cancel   context.CancelFunc
	post     func(func())
	attached func() bool // UI thread only
	client   decisionClient
	wake     chan struct{}
	revision atomic.Uint64
	forced   atomic.Uint64
}

func (conn *decisionConnection) live() bool {
	return conn.ctx.Err() == nil && conn.attached()
}

func (c *decisionController) checkConnection(ctx context.Context, post func(func()), base string, access sidecar.DecisionAccess, attached func() bool) {
	if old := c.connection; old != nil {
		if !old.attached() {
			old.cancel()
			c.connection = nil
			c.reset("")
		} else if old.ctx.Err() == nil || c.online {
			return // let disconnected publish the offline transition first
		}
	}
	if access == (sidecar.DecisionAccess{}) || base == "" {
		return
	}
	watchCtx, cancel := context.WithCancel(ctx)
	conn := &decisionConnection{ctx: watchCtx, cancel: cancel, post: post, attached: attached, wake: make(chan struct{}, 1)}
	c.connection = conn
	go func() {
		defer func() {
			cancel()
			post(func() { c.disconnected(conn) })
		}()
		client, err := access.Client(base)
		if err != nil || watchCtx.Err() != nil {
			return
		}
		conn.client = client
		post(func() {
			if c.connection == conn && conn.live() && c.instance != client.InstanceID() {
				c.reset(client.InstanceID())
			}
		})
		conn.watch(c)
	}()
}

func (c *decisionController) reset(instance string) {
	c.instance, c.revision, c.online = instance, 0, false
	c.items, c.current, c.overview, c.drafts = nil, "", false, nil
	c.root.decisionQueueChanged()
}

func (c *decisionController) disconnected(conn *decisionConnection) {
	if c.connection != conn || c.root.ctx.Err() != nil {
		return
	}
	if !conn.attached() {
		c.connection = nil
		c.reset("")
		return
	}
	// A gap noticed just before disconnect still bounds the next snapshot
	// from this instance, even if Pending never completed.
	if conn.client != nil && conn.client.InstanceID() == c.instance {
		c.revision = max(c.revision, conn.revision.Load())
	}
	if c.online {
		c.online = false
		for _, d := range c.drafts {
			if d.submitting {
				d.problem = decisionUnconfirmed()
			}
		}
		c.root.decisionQueueChanged()
	}
}

// Watch only signals invalidations. Keep the highest event revision and one
// wakeup while Pending runs. Forced reads (connect and submit) also fence a
// snapshot already in flight, even when the queue revision is unchanged.
func (conn *decisionConnection) refresh(revision uint64) {
	if revision == 0 {
		conn.forced.Add(1)
	} else {
		for prev := conn.revision.Load(); ; prev = conn.revision.Load() {
			if revision <= prev {
				return
			}
			if conn.revision.CompareAndSwap(prev, revision) {
				break
			}
		}
	}
	select {
	case conn.wake <- struct{}{}:
	default:
	}
}

func (conn *decisionConnection) watch(c *decisionController) {
	go func() {
		_ = conn.client.Watch(conn.ctx, conn.refresh)
		conn.cancel()
	}()
	for {
		select {
		case <-conn.ctx.Done():
			return
		case <-conn.wake:
		}
		seq, minimum := conn.forced.Load(), conn.revision.Load()
		snapshot, err := conn.client.Pending(conn.ctx)
		if err != nil || snapshot.InstanceID != conn.client.InstanceID() || snapshot.Revision < minimum {
			return // rediscover and subscribe again on the next tick
		}
		conn.post(func() {
			if c.connection == conn && conn.live() && seq == conn.forced.Load() && snapshot.Revision >= conn.revision.Load() {
				c.apply(snapshot)
			}
		})
	}
}
