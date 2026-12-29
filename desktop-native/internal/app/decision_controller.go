//go:build !js

package app

import (
	"errors"
	"strings"
	"time"

	"github.com/yetone/alma/desktop-native/internal/api"
	"github.com/yetone/alma/desktop-native/internal/i18n"
)

func decisionUnconfirmed() string {
	return i18n.T("decision.unconfirmed", "Submission unconfirmed. Check the pending request before retrying.")
}

// The root and Quick Chat use the same controller on the MyGo thread. Only
// immutable submission arguments and the connection cross into workers.
type decisionController struct {
	alerts   decisionAlerts
	focus    decisionFocus
	root     *App
	items    []api.DecisionItem
	current  string
	overview bool
	online   bool
	drafts   map[string]*decisionDraft

	instance   string
	revision   uint64
	connection *decisionConnection
}

type decisionDraft struct {
	selected   map[string]bool
	text       string
	expanded   bool
	cursor     int
	submitting bool
	problem    string
}

func (c *decisionController) active() *api.DecisionItem {
	for i := range c.items {
		if c.items[i].RequestID == c.current {
			return &c.items[i]
		}
	}
	return nil
}

func (c *decisionController) draft() *decisionDraft {
	if c.current == "" {
		return nil
	}
	if c.drafts == nil {
		c.drafts = make(map[string]*decisionDraft)
	}
	if c.drafts[c.current] == nil {
		// A default option is a hint, never consent.
		c.drafts[c.current] = &decisionDraft{selected: make(map[string]bool)}
	}
	return c.drafts[c.current]
}

func (c *decisionController) selectID(id string) {
	for _, item := range c.items {
		if item.RequestID == id {
			c.current, c.overview = id, false
			c.root.decisionQueueChanged()
			return
		}
	}
}

func (c *decisionController) move(delta int) {
	n := len(c.items)
	for i := range c.items {
		if c.items[i].RequestID == c.current {
			c.selectID(c.items[(i+delta%n+n)%n].RequestID)
			return
		}
	}
}

// Reconcile only authoritative snapshots. A dropped watch says nothing about
// which requests ended, so drafts survive reconnects to the same instance.
func (c *decisionController) apply(s api.DecisionSnapshot) {
	if s.InstanceID != c.instance || s.Revision < c.revision {
		return
	}
	drafts := make(map[string]*decisionDraft, len(s.Pending))
	for _, item := range s.Pending {
		if d := c.drafts[item.RequestID]; d != nil {
			if d.problem != "" {
				d.submitting = false
			}
			drafts[item.RequestID] = d
		}
	}
	c.items, c.drafts = s.Pending, drafts
	c.revision, c.online = s.Revision, true
	if c.active() == nil {
		c.current = ""
		if len(c.items) > 0 {
			c.current = c.items[0].RequestID
		}
	}
	if len(c.items) < 2 {
		c.overview = false
	}
	c.root.decisionQueueChanged()
}

func (c *decisionController) canSubmit() bool {
	item := c.active()
	return c.online && item != nil && !c.draft().submitting && (c.connection == nil || c.connection.live()) &&
		(item.ExpiresAt.IsZero() || time.Now().Before(item.ExpiresAt))
}

// Freeze the answer in display order. A stale option ID must invalidate the
// whole answer, even when another selection or the text would suffice.
func (c *decisionController) answer() ([]string, string, bool) {
	if !c.canSubmit() {
		return nil, "", false
	}
	item, d := c.active(), c.draft()
	text := strings.TrimSpace(d.text)
	var ids []string
	for _, option := range item.Options {
		if d.selected[option.ID] {
			ids = append(ids, option.ID)
		}
	}
	count := 0
	for _, selected := range d.selected {
		if selected {
			count++
		}
	}
	ok := count == len(ids) && (count > 0 || text != "") &&
		(item.MultiSelect || count <= 1) && (item.AllowFreeText || text == "")
	return ids, text, ok
}

func (c *decisionController) valid() bool {
	_, _, ok := c.answer()
	return ok
}

func (c *decisionController) submit(cancel bool) {
	conn := c.connection
	if conn == nil || !c.canSubmit() {
		return
	}
	var ids []string
	var text string
	if !cancel {
		var ok bool
		ids, text, ok = c.answer()
		if !ok {
			return
		}
	}
	id, d := c.current, c.draft()
	d.submitting, d.problem = true, ""
	c.focus.interacted = true
	c.root.decisionQueueChanged()
	go func() {
		err := conn.client.Submit(conn.ctx, id, ids, text, cancel)
		conn.post(func() {
			if c.connection != conn || !conn.live() || c.drafts[id] != d {
				return
			}
			// Success and conflict are terminal. Keep the lock until the
			// snapshot removes the item. An ambiguous failure keeps the draft
			// and allows retry only after a fresh snapshot confirms it pending.
			if err != nil && !errors.Is(err, api.ErrDecisionConflict) {
				d.problem = decisionUnconfirmed()
			}
			conn.refresh(0)
			c.root.decisionQueueChanged()
		})
	}()
}
