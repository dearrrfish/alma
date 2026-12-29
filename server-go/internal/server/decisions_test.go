package server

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

	"github.com/yetone/alma/server-go/internal/decision"
	"github.com/yetone/alma/server-go/internal/idempotent"
	"github.com/yetone/alma/server-go/internal/proxy"
	"github.com/yetone/alma/server-go/internal/router"
)

// decisionTestServer mounts the decision service on a real loopback
// listener: the ask endpoint clears the write deadline of the listener that
// served it, which an httptest recorder cannot do.
func decisionTestServer(t *testing.T, svc *decision.Service) *httptest.Server {
	t.Helper()
	s := &Server{cfg: Config{DataDir: t.TempDir()}, Decisions: svc}
	s.Registry = router.New("all")
	h := httptest.NewServer(s)
	t.Cleanup(h.Close)
	return h
}

type decisionReply struct {
	code int
	body string
	err  error
}

// decisionDo sends one request through the whole ServeHTTP path: the Origin
// Guard, the decision intercept and the service's own checks. Every caller
// names the instance it means to reach.
func decisionDo(ctx context.Context, h *httptest.Server, method, path, token, instance, body string, extra map[string]string) decisionReply {
	r, err := http.NewRequestWithContext(ctx, method, h.URL+path, strings.NewReader(body))
	if err != nil {
		return decisionReply{err: err}
	}
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	if instance != "" {
		r.Header.Set("X-Alma-Decision-Instance", instance)
	}
	for k, v := range extra {
		r.Header.Set(k, v)
	}
	res, err := h.Client().Do(r)
	if err != nil {
		return decisionReply{err: err}
	}
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	if err != nil {
		return decisionReply{err: err}
	}
	return decisionReply{code: res.StatusCode, body: string(data)}
}

// decisionMust is decisionDo for a call the test waits on itself.
func decisionMust(t *testing.T, h *httptest.Server, method, path, token, instance, body string, extra map[string]string) decisionReply {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	got := decisionDo(ctx, h, method, path, token, instance, body, extra)
	if got.err != nil {
		t.Fatalf("%s %s: %v", method, path, got.err)
	}
	return got
}

// decisionPending is the snapshot's request IDs in FIFO order.
func decisionPending(t *testing.T, h *httptest.Server, svc *decision.Service) []string {
	t.Helper()
	got := decisionMust(t, h, http.MethodGet, "/api/decisions/pending", svc.DesktopToken(), svc.InstanceID(), "", nil)
	if got.code != http.StatusOK {
		t.Fatalf("pending: %d %s", got.code, got.body)
	}
	var snap decision.Snapshot
	if err := json.Unmarshal([]byte(got.body), &snap); err != nil {
		t.Fatalf("pending: %v (%s)", err, got.body)
	}
	ids := make([]string, 0, len(snap.Pending))
	for _, it := range snap.Pending {
		ids = append(ids, it.RequestID)
	}
	return ids
}

func decisionWaitPending(t *testing.T, h *httptest.Server, svc *decision.Service, n int) []string {
	t.Helper()
	var ids []string
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); {
		if ids = decisionPending(t, h, svc); len(ids) == n {
			return ids
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("want %d pending, got %d", n, len(ids))
	return nil
}

// The whole decision path over the real server: a caller waits, the desktop
// reads the snapshot and answers, the caller gets the answer, and the
// answer is never handed out twice.
func TestDecisionsThroughServeHTTP(t *testing.T) {
	svc := decision.NewService()
	t.Cleanup(svc.Close)
	h := decisionTestServer(t, svc)
	ask, desktop, instance := svc.AskToken(), svc.DesktopToken(), svc.InstanceID()

	const question = `{"title":"ship it?","question":"which way?","options":[{"id":"yes","label":"yes"}],"timeout_sec":60}`
	waiting := make(chan decisionReply, 1)
	go func() {
		waiting <- decisionDo(t.Context(), h, http.MethodPost, "/api/decisions/ask", ask, instance, question, nil)
	}()
	id := decisionWaitPending(t, h, svc, 1)[0]

	// The asking credential cannot read the queue or answer for the person.
	if got := decisionMust(t, h, http.MethodGet, "/api/decisions/pending", ask, instance, "", nil); got.code != http.StatusUnauthorized {
		t.Fatalf("the ask token listed the queue: %d", got.code)
	}
	if got := decisionMust(t, h, http.MethodPost, "/api/decisions/"+id+"/answer", ask, instance, `{"selected_option_ids":["yes"]}`, nil); got.code != http.StatusUnauthorized {
		t.Fatalf("the ask token answered: %d", got.code)
	}
	// A request for another instance, or with no instance at all, is not
	// this desktop's to answer.
	if got := decisionMust(t, h, http.MethodGet, "/api/decisions/pending", desktop, "ins_000000000000000000000000", "", nil); got.code != http.StatusUnauthorized {
		t.Fatalf("a stale instance read the queue: %d", got.code)
	}
	if got := decisionMust(t, h, http.MethodGet, "/api/decisions/pending", desktop, "", "", nil); got.code != http.StatusUnauthorized {
		t.Fatalf("an unmarked request read the queue: %d", got.code)
	}
	// A web page is kept out before the decision service is reached.
	if got := decisionMust(t, h, http.MethodGet, "/api/decisions/pending", desktop, instance, "", map[string]string{"Origin": "https://evil.example"}); got.code != http.StatusForbidden {
		t.Fatalf("a web page reached the decision service: %d", got.code)
	}
	// A decision is never replayed: the idempotent layer would answer a
	// retry with the first run's answer.
	if got := decisionMust(t, h, http.MethodPost, "/api/decisions/ask", ask, instance, question, map[string]string{idempotent.Header: "k1"}); got.code != http.StatusBadRequest {
		t.Fatalf("a keyed decision was accepted: %d %s", got.code, got.body)
	}
	if ids := decisionPending(t, h, svc); len(ids) != 1 {
		t.Fatalf("a refused request entered the queue: %v", ids)
	}

	if got := decisionMust(t, h, http.MethodPost, "/api/decisions/"+id+"/answer", desktop, instance, `{"selected_option_ids":["yes"],"free_text":"go"}`, nil); got.code != http.StatusNoContent {
		t.Fatalf("answer: %d %s", got.code, got.body)
	}
	select {
	case got := <-waiting:
		if got.err != nil || got.code != http.StatusOK || !strings.Contains(got.body, `"status":"answered"`) || !strings.Contains(got.body, `"free_text":"go"`) {
			t.Fatalf("the waiting caller got %+v", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the caller was not released by the answer")
	}
	// The ended request is still remembered: a repeat is a conflict.
	if got := decisionMust(t, h, http.MethodPost, "/api/decisions/"+id+"/answer", desktop, instance, `{"selected_option_ids":["yes"]}`, nil); got.code != http.StatusConflict {
		t.Fatalf("a repeat answer: %d %s", got.code, got.body)
	}
	if got := decisionMust(t, h, http.MethodPost, "/api/decisions/dec_nobody/answer", desktop, instance, `{"selected_option_ids":["yes"]}`, nil); got.code != http.StatusNotFound {
		t.Fatalf("an unknown ID: %d %s", got.code, got.body)
	}
}

// A caller that goes away cancels its own request: the wait ends, the
// queue is empty again and nothing is left behind for the desktop.
func TestDecisionsCancelPropagatesThroughServeHTTP(t *testing.T) {
	svc := decision.NewService()
	t.Cleanup(svc.Close)
	h := decisionTestServer(t, svc)
	ask, desktop, instance := svc.AskToken(), svc.DesktopToken(), svc.InstanceID()

	caller, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan decisionReply, 1)
	go func() {
		done <- decisionDo(caller, h, http.MethodPost, "/api/decisions/ask", ask, instance, `{"title":"t","question":"q","timeout_sec":60}`, nil)
	}()
	id := decisionWaitPending(t, h, svc, 1)[0]
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("cancelling the caller left the wait running")
	}
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); {
		if ids := decisionPending(t, h, svc); len(ids) == 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if ids := decisionPending(t, h, svc); len(ids) != 0 {
		t.Fatalf("a disconnected caller left %v pending", ids)
	}
	// The answer arrives for a request that already ended: a conflict, and
	// the desktop refreshes its snapshot rather than answering the next one.
	if got := decisionMust(t, h, http.MethodPost, "/api/decisions/"+id+"/answer", desktop, instance, `{"free_text":"late"}`, nil); got.code != http.StatusConflict && got.code != http.StatusNotFound {
		t.Fatalf("a late answer: %d %s", got.code, got.body)
	}
}

// With no service mounted the decision paths are refused, never proxied to
// Node — the answer capability is the desktop's, and Node has none.
func TestDecisionsDisabledAreNotProxied(t *testing.T) {
	var mu sync.Mutex
	var asked []string
	node := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		asked = append(asked, r.Method+" "+r.URL.Path)
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(node.Close)
	s := &Server{cfg: Config{DataDir: t.TempDir()}}
	s.Registry = router.New("all")
	s.Proxy = proxy.New(func() string { return strings.TrimPrefix(node.URL, "http://") },
		func(context.Context) error { return nil })
	h := httptest.NewServer(s)
	t.Cleanup(h.Close)

	for _, path := range []string{"/api/decisions/ask", "/api/decisions/pending", "/api/decisions/dec_1/answer", "/api/decisions/dec_1/cancel", "/API/Decisions/pending"} {
		method := http.MethodPost
		if strings.HasSuffix(strings.ToLower(path), "pending") {
			method = http.MethodGet
		}
		got := decisionMust(t, h, method, path, "any", "ins_any", `{"title":"t","question":"q"}`, nil)
		if got.code != http.StatusServiceUnavailable {
			t.Fatalf("%s with no service: %d %s", path, got.code, got.body)
		}
		if !strings.Contains(got.body, "not running") {
			t.Fatalf("%s must say the service is off: %s", path, got.body)
		}
	}
	mu.Lock()
	proxied := append([]string(nil), asked...)
	mu.Unlock()
	if len(proxied) != 0 {
		t.Fatalf("a decision path reached Node: %v", proxied)
	}
	// The harness would have caught a leak: any other path does reach Node.
	if got := decisionMust(t, h, http.MethodGet, "/api/threads", "", "", "", nil); got.code != http.StatusOK {
		t.Fatalf("the control path was not proxied: %d %s", got.code, got.body)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(asked) != 1 || asked[0] != "GET /api/threads" {
		t.Fatalf("the control path: %v", asked)
	}
}

// The Node child never inherits the decision handshake: the desktop's
// capability is not the agent's, and a child holding the pipe open would
// keep the lease alive after this process let it go.
func TestDecisionChildEnvDropsTheHandshake(t *testing.T) {
	env := []string{
		"PATH=/bin",
		"ALMA_DECISION_FD=7",
		"ALMA_DECISION_DISCOVERY_FILE=/tmp/decisions.json",
		"ALMA_PORT=23001",
		"ALMA_DECISION_FD_EXTRA=keep",
	}
	got := decisionChildEnv(env)
	want := []string{"PATH=/bin", "ALMA_PORT=23001", "ALMA_DECISION_FD_EXTRA=keep"}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
	if len(env) != 5 || env[1] != "ALMA_DECISION_FD=7" {
		t.Fatalf("the input slice changed: %v", env)
	}
}
