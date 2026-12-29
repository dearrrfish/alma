//go:build !js

package app

// The Quick Chat panel's mixed queue: the MCP decisions of the local
// decision service (decision_*.go) next to the native tool approvals the
// root already watches (messages_pending.go). An approval keeps its own
// identity, card and answer path — the panel only navigates it, keyed by the
// server's request ID, so a key that submits a decision can never allow a
// command and the server is answered exactly as the chat would answer it.

import (
	"strings"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"github.com/yetone/alma/desktop-native/internal/api"
	"github.com/yetone/alma/desktop-native/internal/i18n"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

// ACP may also name its tool Bash. Only native Bash requests enter the panel.
func decisionBashApproval(r api.ApprovalRequest) bool {
	return r.Source == "bash" && r.RequestID != ""
}

// approvalList is the root's pending Bash approvals. The watcher's list is
// the only copy: a reconnect replaces it and a request decided in the chat,
// in another window or on a phone drops out of it, so the queue can neither
// keep a stale entry nor show one twice.
func (c *decisionController) approvalList() []api.ApprovalRequest {
	if c == nil || c.root == nil || c.root.msgPend == nil || c.root.client != nil && c.root.client.Remote {
		return nil
	}
	list := c.root.msgPend.approvals
	if len(list) == 0 {
		return nil
	}
	out := make([]api.ApprovalRequest, 0, len(list))
	seen := make(map[string]bool, len(list))
	for _, r := range list {
		if !decisionBashApproval(r) || seen[r.RequestID] {
			continue
		}
		seen[r.RequestID] = true
		out = append(out, r)
	}
	return out
}

// approvalFor is the pending tool approval with that request ID.
func (c *decisionController) approvalFor(id string) *api.ApprovalRequest {
	if id == "" {
		return nil
	}
	list := c.approvalList()
	for i := range list {
		if list[i].RequestID == id {
			return &list[i]
		}
	}
	return nil
}

// activeApproval is the tool approval the panel shows: nil while an MCP
// decision is selected, or nothing is pending.
func (c *decisionController) activeApproval() *api.ApprovalRequest {
	if c == nil || c.active() != nil {
		return nil
	}
	return c.approvalFor(c.current)
}

// itemFor is the pending MCP decision with that request ID.
func (c *decisionController) itemFor(id string) *api.DecisionItem {
	if c == nil || id == "" {
		return nil
	}
	for i := range c.items {
		if c.items[i].RequestID == id {
			return &c.items[i]
		}
	}
	return nil
}

// pendingIDs is the mixed queue in display order: the decision service's
// snapshot first, then the tool approvals waiting in the root.
func (c *decisionController) pendingIDs() []string {
	if c == nil {
		return nil
	}
	approvals := c.approvalList()
	if len(c.items) == 0 && len(approvals) == 0 {
		return nil
	}
	ids := make([]string, 0, len(c.items)+len(approvals))
	for i := range c.items {
		if id := c.items[i].RequestID; id != "" {
			ids = append(ids, id)
		}
	}
	for i := range approvals {
		ids = append(ids, approvals[i].RequestID)
	}
	return ids
}

// pendingTotal is how many requests wait, decisions and approvals together.
func (c *decisionController) pendingTotal() int { return len(c.pendingIDs()) }

// hasPending reports whether anything waits for the user at all.
func (c *decisionController) hasPending() bool { return c.pendingTotal() > 0 }

// canPresent reports whether the queue can be shown: the decision service is
// connected, or a tool approval waits — an approval needs no service.
func (c *decisionController) canPresent() bool {
	return c != nil && (c.online || len(c.approvalList()) > 0)
}

// keepCurrent holds a selection that is still pending and picks the first
// entry otherwise. A snapshot of the decision service never takes the
// selection away from an approval the user is looking at.
func (c *decisionController) keepCurrent() {
	ids := c.pendingIDs()
	for _, id := range ids {
		if id == c.current {
			return
		}
	}
	c.current = ""
	if len(ids) > 0 {
		c.current = ids[0]
	}
}

// settle drops a selection that ended elsewhere — answered in the chat, in
// another window or on a phone — and clears an empty queue.
func (c *decisionController) settle() {
	c.keepCurrent()
	if c.pendingTotal() < 2 {
		c.overview = false
	}
}

// decisionApprovalsChanged is the root's notice that the tool approvals
// waiting changed. Quick Chat and secondary windows watch for themselves and
// own no queue.
func (a *App) decisionApprovalsChanged() {
	if a == nil || a.qw.quick || a.decisions == nil {
		return
	}
	a.decisionQueueChanged()
}

// decisionFocusedWindow is mygo.FocusedWindow; a test replaces it to exercise
// the auto policy without a display.
var decisionFocusedWindow = mygo.FocusedWindow

// decisionRaiseNow reports whether the panel may raise for a queue that just
// became nonempty. Blur, Esc, a reconnect and later arrivals leave that
// opportunity spent until the queue drains.
func (a *App) decisionRaiseNow() bool {
	if a.qw.quick || a.nwExtra() || a.rc.parent != nil || a.qw.decisionPending {
		return false
	}
	if a.win == nil || a.win.IsDestroyed() || a.menus.sys.quitting {
		return false
	}
	if !a.decisionAuto(decisionFocusedWindow()) {
		return false
	}
	// Even an unfocused ambient chat may have a draft in it.
	q := a.qw.qc
	return q == nil || q.win == nil || !q.win.IsVisible()
}

// decisionPanelOnScreen reports whether the panel presents the queue where
// the user can see it. A panel the compositor refused to show does not
// count: a notification is then the only way to learn of the request.
func (a *App) decisionPanelOnScreen() bool {
	q := a.qw.qc
	if q == nil || !q.decision {
		return false
	}
	return q.win == nil || !q.win.IsDestroyed() && q.win.IsVisible()
}

// decisionApprovalTaken reports whether the panel takes this approval, so
// the thread's notification does not announce the same request a second
// time: the panel is on screen for the queue, or the auto policy is about to
// raise it for this arrival. A dismissed panel notifies as it did before.
func (a *App) decisionApprovalTaken(r api.ApprovalRequest) bool {
	if !decisionBashApproval(r) {
		return false
	}
	root := a.nwRoot()
	if root.decisions == nil || root.client != nil && root.client.Remote {
		return false
	}
	if root.decisionPanelOnScreen() {
		return true
	}
	// ux31ApprovalShown runs before msgHandoffApply inserts this request.
	// decisionRaiseNow checks the same latch decisionQueueChanged consumes.
	return root.decisionRaiseNow()
}

// decisionApprovalView draws the selected tool approval with the chat's own
// card (msgApprovalCard) and answers it through the chat's own path
// (msgRespondApproval), keyed by the server's request ID. The panel binds no
// key of its own to it: Enter, Space and the digits submit MCP decisions
// only, so holding a key down can never allow a command.
func (a *App) decisionApprovalView(c *ui.Context, p *theme.Palette, r *api.ApprovalRequest, s *decisionViewState) {
	card := ui.Column(c.Key("approval")).Grow(1).MinWidth(0).Focusable().
		Label(i18n.T("activity.needsApproval", "Needs your OK")).HandleInput(s.keys(decisionAction))
	if s.focus {
		card.Focus()
		s.focus = false
	}
	card.Children(func() {
		ui.Scroll(c.Key("approval-body")).Grow(1).MinHeight(0).Children(func() {
			a.msgApprovalCardWithPolicy(c, p, r, false)
		})
	})
}

// decisionApprovalSource names where a held call comes from: its thread's
// title when the chat is known, else the request's own source.
func (a *App) decisionApprovalSource(r *api.ApprovalRequest) string {
	if r == nil {
		return ""
	}
	if r.ThreadID != "" {
		for i := range a.threads {
			if a.threads[i].ID != r.ThreadID {
				continue
			}
			if t := strings.TrimSpace(a.threads[i].Title); t != "" {
				return t
			}
			break
		}
	}
	if s := strings.TrimSpace(r.Source); s != "" {
		return s
	}
	return i18n.T("decision.unknown", "Unknown source")
}

// msgApprovalOverviewLabel is the approval's one-line entry in the panel's
// overview: the words its card leads with.
func msgApprovalOverviewLabel(r *api.ApprovalRequest) string { return msgApprovalAction(r) }
