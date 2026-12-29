//go:build !js

package app

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"github.com/yetone/alma/desktop-native/internal/api"
)

// decisionApprovalPosts records what the approval card sends to the server.
func decisionApprovalPosts(t *testing.T) (*api.Client, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		got = append(got, r.Method+" "+r.URL.Path+" "+string(b))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, "{}")
	}))
	t.Cleanup(srv.Close)
	return api.NewClient(srv.URL), func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), got...)
	}
}

func decisionApprovalRequest(id string) api.ApprovalRequest {
	return api.ApprovalRequest{RequestID: id, Source: "bash", ThreadID: "t1", Title: "Allow Bash Command?",
		Message: "rm -rf build", Metadata: map[string]any{"toolCallId": "call-" + id}}
}

// decisionApprovalPanel is the real controller and card with a local sink at
// the HTTP boundary: no service, window or config is started.
func decisionApprovalPanel(t *testing.T, width int, items []api.DecisionItem, approvals []api.ApprovalRequest) (*ui.Tester, *decisionController, *App, func() []string) {
	t.Helper()
	client, posts := decisionApprovalPosts(t)
	root := &App{ctx: context.Background()}
	root.msgPend = &msgPendState{client: client, approvals: approvals,
		optimistic: map[string]api.ApprovalResponse{}, responding: map[string]bool{},
		reasonOpen: map[string]bool{}, reason: map[string]*string{}, drafts: map[string]*msgQDraft{},
		resolved: map[string]*msgQResolved{}, summaryIdx: map[string]int{}, qErr: map[string]string{},
		firstSeen: map[string]time.Time{}, decidedAt: map[string]time.Time{}, later: map[string]bool{}}
	root.threads = []api.Thread{{ID: "t1", Title: "Fix the build"}}
	dc := &decisionController{root: root, items: items, online: true}
	if len(items) > 0 {
		dc.current = items[0].RequestID
	} else if len(approvals) > 0 {
		dc.current = approvals[0].RequestID
	}
	root.decisions = dc
	child := &App{decisions: dc}
	child.qw.quick, child.qw.parent = true, root
	root.qw.qc = &qwQc{app: child, decision: true}
	tt := ui.NewTester(child.decisionView, width, 390)
	tt.SetFocused(true)
	tt.Frame()
	return tt, dc, root, posts
}

// The mixed queue: decisions of the service first, then the tool approvals
// waiting in the root. Navigation, drafts and the selection follow the queue,
// and a selection whose request ended elsewhere is dropped.
func TestDecisionApprovalQueue(t *testing.T) {
	root := &App{ctx: context.Background()}
	root.msgPend = &msgPendState{approvals: []api.ApprovalRequest{decisionApprovalRequest("r1"), decisionApprovalRequest("r1"), decisionApprovalRequest("")}}
	dc := &decisionController{root: root, instance: "one", online: true}
	root.decisions = dc
	dc.apply(decisionSnapshot(1, "a"))
	if got := strings.Join(dc.pendingIDs(), ","); got != "a,r1" {
		t.Fatalf("mixed queue order or duplicate: %q", got)
	}
	if dc.pendingTotal() != 2 || !dc.hasPending() || dc.draft() == nil {
		t.Fatal("pending decision lost its draft or count")
	}
	dc.move(1)
	if dc.current != "r1" || dc.active() != nil || dc.activeApproval() == nil || dc.draft() != nil {
		t.Fatalf("approval selected with a draft or wrong identity: %s %+v", dc.current, dc.draft())
	}
	dc.overview = true
	// A snapshot of the service never takes the selection from an approval.
	dc.apply(decisionSnapshot(2, "a", "b"))
	if dc.current != "r1" || !dc.overview {
		t.Fatalf("snapshot stole the selection: %s %v", dc.current, dc.overview)
	}
	dc.selectID("b")
	if dc.current != "b" || dc.overview {
		t.Fatal("overview row did not select the decision")
	}
	dc.selectID("r1")
	if dc.current != "r1" {
		t.Fatal("overview row did not select the approval")
	}
	// Answered in the chat or another window: the queue and its selection follow.
	root.msgPend.approvals = nil
	dc.settle()
	if dc.current != "a" || len(dc.pendingIDs()) != 2 {
		t.Fatalf("resolved approval stayed selected: %s %v", dc.current, dc.pendingIDs())
	}
	dc.selectID("r1")
	if dc.current != "a" {
		t.Fatal("ended approval remained selectable")
	}
	dc.items = nil
	dc.settle()
	if dc.current != "" || dc.hasPending() || dc.overview {
		t.Fatal("drained queue kept a selection")
	}
}

func TestDecisionApprovalBashOnly(t *testing.T) {
	acp := api.ApprovalRequest{RequestID: "a", Source: "acp", Metadata: map[string]any{"toolName": "Bash"}}
	root := &App{msgPend: &msgPendState{approvals: []api.ApprovalRequest{acp, {RequestID: "p", Source: "ptc"}}}}
	root.decisions = &decisionController{root: root}
	root.decisionApprovalsChanged()
	if root.qw.decisionPending || root.decisionManual() || root.decisionTrayLabel() != "" {
		t.Fatal("non-Bash approvals reached Quick Chat")
	}
	root.qw.qc = &qwQc{app: &App{}, decision: true}
	root.msgPend.approvals = append(root.msgPend.approvals, decisionApprovalRequest("r1"))
	root.decisionApprovalsChanged()
	if root.decisions.pendingTotal() != 1 || root.decisions.current != "r1" || root.decisionApprovalTaken(acp) {
		t.Fatal("mixed queue included ACP or suppressed its notification")
	}
}

// The approval keeps the chat's own card and answer path. No key of the
// panel answers it: only the card's buttons do, keyed by the request ID.
func TestDecisionApprovalViewKeys(t *testing.T) {
	items := []api.DecisionItem{decisionTestItem("A")}
	approvals := []api.ApprovalRequest{decisionApprovalRequest("r1")}
	tt, dc, root, posts := decisionApprovalPanel(t, 600, items, approvals)
	dc.selectID("r1")
	tt.Frame()
	if !tt.HasText("Run a command") || !tt.HasText("rm -rf build") || !tt.HasText("Fix the build") || !tt.HasText("Deny") {
		t.Fatalf("approval card missing: %v", tt.Texts())
	}
	if tt.HasText("Run every tool without asking from now on") || tt.HasText("Trust this project — stop asking for its tools") {
		t.Fatal("floating approval offered a global policy change")
	}
	if dc.draft() != nil || dc.drafts["r1"] != nil {
		t.Fatal("approval created a decision draft")
	}
	// Enter, Space and the digits submit MCP decisions only.
	for _, key := range []ui.Key{ui.KeyEnter, ui.KeySpace, ui.Key1, ui.Key9} {
		tt.Key(0, key)
	}
	if len(posts()) != 0 || len(root.msgPend.responding) != 0 || len(root.msgPend.approvals) != 1 {
		t.Fatalf("a key answered the approval: %v", posts())
	}
	if dc.current != "r1" {
		t.Fatalf("a key left the approval: %s", dc.current)
	}
	// The queue navigation still crosses kinds.
	tt.Key(ui.Cmd, ui.KeyRight)
	tt.Frame()
	if dc.current != "A" || !tt.HasText("Request A") {
		t.Fatalf("queue navigation failed: %s %v", dc.current, tt.Texts())
	}
	// A's free-text editor owns Cmd+Left (move to the beginning of the line).
	// Leave it with the header's previous-request button.
	if err := tt.Click("‹"); err != nil {
		t.Fatalf("%v %v", err, tt.Texts())
	}
	tt.Frame()
	if dc.current != "r1" || !tt.HasText("Run a command") {
		t.Fatalf("queue navigation back failed: %s", dc.current)
	}
	// Esc hides a still-pending approval without answering it.
	tt.Key(0, ui.KeyEscape)
	if root.qw.qc.decision || len(posts()) != 0 || len(root.msgPend.approvals) != 1 || dc.current != "r1" {
		t.Fatalf("Esc answered or destroyed the request: %v", posts())
	}
	root.qw.qc.enterDecision(600, 390)
	tt.Frame()
	// The card's own button answers the original request.
	if err := tt.Click("Deny"); err != nil {
		t.Fatalf("%v %v", err, tt.Texts())
	}
	decisionApprovalWait(t, func() bool { return len(posts()) == 1 })
	var body struct {
		RequestID string               `json:"requestId"`
		Response  api.ApprovalResponse `json:"response"`
	}
	post := posts()[0]
	payload, ok := strings.CutPrefix(post, "POST /api/handoff/tool-approvals ")
	if !ok || json.Unmarshal([]byte(payload), &body) != nil {
		t.Fatalf("unexpected request: %q", post)
	}
	if body.RequestID != "r1" || body.Response.Action != "deny" {
		t.Fatalf("answered the wrong request: %+v", body)
	}
	if len(root.msgPend.approvals) != 0 || dc.current != "A" || !root.qw.qc.decision {
		t.Fatalf("denial did not return to the remaining decision: %s", dc.current)
	}
}

// One request, one surface: the panel that raises for an approval is its
// announcement, so the thread's notification stays silent. A panel that
// cannot raise (no window, manual policy, a dismissed queue) notifies as it
// always did.
func TestDecisionApprovalNotifyOnce(t *testing.T) {
	t.Setenv("ALMA_NATIVE_PREFS", t.TempDir()+"/ui-prefs.json")
	root := &App{ctx: context.Background(), win: new(mygo.Window)}
	previous := decisionFocusedWindow
	t.Cleanup(func() { decisionFocusedWindow = previous })
	decisionFocusedWindow = func() *mygo.Window { return nil }
	root.msgPend = &msgPendState{}
	root.decisions = &decisionController{root: root, online: true}
	r := decisionApprovalRequest("r1")
	if !root.decisionRaiseNow() || !root.decisionApprovalTaken(r) {
		t.Fatal("auto presentation did not take the approval")
	}
	root.msgPend.approvals = append(root.msgPend.approvals, r)
	root.decisionApprovalsChanged()
	if !root.qw.decisionPending || root.decisions.current != r.RequestID {
		t.Fatal("root did not select and latch the arriving approval")
	}
	if root.decisionRaiseNow() || root.decisionApprovalTaken(r) {
		t.Fatal("a dismissed queue swallowed the notification")
	}
	root.qw.decisionPending = false
	root.qw.qc = &qwQc{app: &App{}, decision: true}
	if !root.decisionPanelOnScreen() || !root.decisionApprovalTaken(r) {
		t.Fatal("an on-screen panel did not take the approval")
	}
	root.qw.qc.win = new(mygo.Window) // the compositor has not shown it
	root.qw.qc.decision, root.qw.decisionPending = false, false
	root.win = nil // no window at all: nothing can raise
	if root.decisionRaiseNow() || root.decisionApprovalTaken(r) {
		t.Fatal("a panel that cannot raise took the approval")
	}
}

// Auto, manual, tray and the latch all count the mixed queue.
func TestDecisionApprovalPresentation(t *testing.T) {
	t.Setenv("ALMA_NATIVE_PREFS", t.TempDir()+"/ui-prefs.json")
	root := &App{ctx: context.Background(), win: new(mygo.Window)}
	approvals := []api.ApprovalRequest{decisionApprovalRequest("r1")}
	root.msgPend = &msgPendState{approvals: approvals}
	root.decisions = &decisionController{root: root} // the decision service is not connected
	if !root.decisions.canPresent() || !root.decisions.hasPending() {
		t.Fatal("an approval needs no decision service")
	}
	if !root.decisions.presentationTarget("r1", time.Now()) || !root.decisions.presentationTarget("", time.Now()) ||
		root.decisions.presentationTarget("missing", time.Now()) {
		t.Fatal("approval target resolution failed")
	}
	// A decision needs the service; its snapshot stays rejected while offline.
	root.decisions.items = []api.DecisionItem{{RequestID: "a", ExpiresAt: time.Now().Add(time.Minute)}}
	if root.decisions.presentationTarget("a", time.Now()) {
		t.Fatal("offline decision service accepted its own snapshot")
	}
	root.decisions.online = true
	if !root.decisions.presentationTarget("a", time.Now()) || !root.decisions.presentationTarget("r1", time.Now()) {
		t.Fatal("connected queue rejected a pending target")
	}
	root.decisions.items = nil
	if label := root.decisionTrayLabel(); label == "" || !strings.Contains(label, "1") {
		t.Fatalf("tray did not count the approval: %q", label)
	}
	root.qw.decisionPending = false
	root.decisionQueueChanged()
	if !root.qw.decisionPending {
		t.Fatal("approvals-only queue did not reach the panel latch")
	}
	if !root.decisionManual() {
		t.Fatal("the shortcut and tray could not restore an approval")
	}
	root.msgPend.approvals = nil
	if root.decisionManual() || root.decisionTrayLabel() != "" || root.decisions.hasPending() {
		t.Fatal("answered approval kept the queue, tray or shortcut")
	}
	root.decisionQueueChanged()
	if root.qw.decisionPending {
		t.Fatal("drained queue kept the raise latch")
	}
}

func decisionApprovalWait(t *testing.T, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatal("timed out waiting for the approval response")
}
