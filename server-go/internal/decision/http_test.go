package decision

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

func TestDecisionPaths(t *testing.T) {
	for _, p := range []string{"/ws/decisions?x=1", "/api/decisions", "/api/%64ecisions/ask", "//ws//decisions", "/a/../api/decisions/pending"} {
		if !IsPath(p) {
			t.Errorf("unreserved decision path %q", p)
		}
	}
	for _, p := range []string{"/api/decisions-extra", "/api/health?next=/ws/decisions", "/ws/threads"} {
		if IsPath(p) {
			t.Errorf("unrelated path %q", p)
		}
	}
}

func TestDecisionHTTP(t *testing.T) {
	s := NewService()
	h := httptest.NewServer(s)
	defer h.Close()
	defer s.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	const question = `{"title":"private","question":"which?"}`
	type reply struct {
		code int
		body string
	}
	do := func(ctx context.Context, path, token, body, header string) reply {
		method := "POST"
		if path == "pending" {
			method = "GET"
		}
		r, err := http.NewRequestWithContext(ctx, method, h.URL+"/api/decisions/"+path, strings.NewReader(body))
		if err != nil {
			return reply{}
		}
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("X-Alma-Decision-Instance", s.InstanceID())
		if header != "" {
			r.Header.Set(header, "untrusted")
		}
		res, err := h.Client().Do(r)
		if err != nil {
			return reply{}
		}
		defer res.Body.Close()
		data, err := io.ReadAll(res.Body)
		if err != nil || res.Header.Get("Cache-Control") != "no-store" {
			return reply{}
		}
		return reply{res.StatusCode, string(data)}
	}
	check := func(path, token, body, header string, want int) string {
		t.Helper()
		got := do(ctx, path, token, body, header)
		if got.code != want {
			t.Fatalf("%s: got %d, want %d", path, got.code, want)
		}
		return got.body
	}
	ask, desktop := s.AskToken(), s.DesktopToken()
	check("pending", "", "", "", 401)
	check("pending", ask, "", "", 401)
	check("ask", desktop, question, "", 401)
	check("ask", ask, `null`, "", 400)
	check("ask", ask, strings.Repeat("x", bodyLimit+1), "", 413)
	for _, header := range []string{"Origin", "Forwarded", "X-Forwarded-For", "Sec-Fetch-Site"} {
		check("pending", desktop, "", header, 403)
	}
	dial := func(token string) *websocket.Conn {
		conn, resp, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(h.URL, "http")+"/ws/decisions", &websocket.DialOptions{HTTPHeader: http.Header{"X-Alma-Decision-Instance": {s.InstanceID()}, "Authorization": {"Bearer " + token}}})
		if token == ask {
			if err == nil || resp == nil || resp.StatusCode != 401 {
				t.Fatal("ask token must not subscribe")
			}
			return nil
		}
		if err != nil {
			t.Fatal(err)
		}
		return conn
	}
	dial(ask)
	ws := dial(desktop)
	defer func() { ws.CloseNow() }()
	read := func(kind string) Event {
		var ev Event
		if err := wsjson.Read(ctx, ws, &ev); err != nil || ev.Type != kind {
			t.Fatalf("event %s: %v, got %s", kind, err, ev.Type)
		}
		return ev
	}
	result := make(chan reply, 1)
	go func() { result <- do(ctx, "ask", ask, question, "") }()
	ev := read(EventCreated)
	ws.CloseNow()
	ws = dial(desktop)
	var snapshot Snapshot
	if json.Unmarshal([]byte(check("pending", desktop, "", "", 200)), &snapshot) != nil || len(snapshot.Pending) != 1 || snapshot.Pending[0].RequestID != ev.RequestID || snapshot.Revision != ev.Revision || snapshot.InstanceID != ev.InstanceID {
		t.Fatal("snapshot mismatch after reconnect")
	}
	path := ev.RequestID + "/answer"
	const answer = `{"free_text":"preview"}`
	check(path, ask, answer, "", 401)
	check(ev.RequestID+"/cancel", ask, "", "", 401)
	check(path, desktop, "{}", "", 400)
	check(path, desktop, answer, "", 204)
	// The request has ended and is still remembered: a repeat submit is a
	// conflict, not an unknown request.
	check(path, desktop, answer, "", 409)
	check(ev.RequestID+"/cancel", desktop, "", "", 409)
	// An ID this instance never handed out stays unknown.
	check("dec_nobody/answer", desktop, answer, "", 404)
	check("dec_nobody/cancel", desktop, "", "", 404)
	if read(EventResolved).RequestID != ev.RequestID {
		t.Fatal("wrong target")
	}
	if r := <-result; r.code != 200 || !strings.Contains(r.body, `"free_text":"preview"`) {
		t.Fatal("missing answer")
	}
	go func() { result <- do(ctx, "ask", ask, question, "") }()
	id := read(EventCreated).RequestID
	check(id+"/cancel", desktop, "", "", 204)
	read(EventCancelled)
	if r := <-result; r.code != 200 || !strings.Contains(r.body, `"status":"cancelled"`) {
		t.Fatal("missing cancellation")
	}
	caller, disconnect := context.WithCancel(ctx)
	defer disconnect()
	go func() { result <- do(caller, "ask", ask, question, "") }()
	read(EventCreated)
	disconnect()
	if read(EventCancelled).PendingCount != 0 || (<-result).code != 0 {
		t.Fatal("caller disconnect left pending work")
	}
	go func() { result <- do(ctx, "ask", ask, question, "") }()
	read(EventCreated)
	s.Close()
	if (<-result).code != 503 {
		t.Fatal("shutdown should fail outstanding requests")
	}
	check("pending", desktop, "", "", 503)
}

// decisionServer is one isolated service behind a test listener.
type decisionServer struct {
	svc  *Service
	http *httptest.Server
}

// newDecisionServer starts a service with the given queue settings. The
// listener is real net/http, so the write deadline is the one a served
// request really has.
func newDecisionServer(t *testing.T, cfg Config) *decisionServer {
	t.Helper()
	s := newService(cfg)
	h := httptest.NewServer(s)
	t.Cleanup(func() {
		h.Close()
		s.Close()
	})
	return &decisionServer{svc: s, http: h}
}

type postResult struct {
	code int
	body string
	err  error
}

// post sends one request and returns the status and body of the reply. Every
// reply must be uncacheable.
func (d *decisionServer) post(ctx context.Context, token, path, body string) postResult {
	r, err := http.NewRequestWithContext(ctx, "POST", d.http.URL+"/api/decisions/"+path, strings.NewReader(body))
	if err != nil {
		return postResult{err: err}
	}
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("X-Alma-Decision-Instance", d.svc.InstanceID())
	res, err := d.http.Client().Do(r)
	if err != nil {
		return postResult{err: err}
	}
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	if err != nil {
		return postResult{err: err}
	}
	if got := res.Header.Get("Cache-Control"); got != "no-store" {
		return postResult{err: errNotNoStore(got)}
	}
	return postResult{code: res.StatusCode, body: string(data)}
}

type errNotNoStore string

func (e errNotNoStore) Error() string { return "Cache-Control " + string(e) + ", want no-store" }

// mustPost is post for a call the test waits on itself.
func (d *decisionServer) mustPost(t *testing.T, token, path, body string) postResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	got := d.post(ctx, token, path, body)
	if got.err != nil {
		t.Fatalf("%s: %v", path, got.err)
	}
	return got
}

// A body over the limit is refused with 413 and a hint the caller can act on:
// summarize and ask again. Nothing is enqueued.
func TestAskBodyTooLargeHintsAtSummarizing(t *testing.T) {
	d := newDecisionServer(t, Config{})
	got := d.mustPost(t, d.svc.AskToken(), "ask", strings.Repeat("x", bodyLimit+1))
	if got.code != http.StatusRequestEntityTooLarge {
		t.Fatalf("got %d, want 413", got.code)
	}
	var e errorBody
	if err := json.Unmarshal([]byte(got.body), &e); err != nil {
		t.Fatalf("a refusal must say what to do: %q (%v)", got.body, err)
	}
	if !strings.Contains(e.Hint, "summarize") || !strings.Contains(e.Error, "64 KiB") {
		t.Fatalf("a 413 must name the limit and suggest summarizing, got %+v", e)
	}
	if n := len(d.svc.queue.Pending().Pending); n != 0 {
		t.Fatalf("an oversized request entered the queue, pending %d", n)
	}
}

// A full queue refuses with 429 and leaves the waiting requests alone.
func TestAskQueueFull(t *testing.T) {
	d := newDecisionServer(t, Config{Capacity: 1})
	ask, desktop := d.svc.AskToken(), d.svc.DesktopToken()

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	first := make(chan postResult, 1)
	go func() { first <- d.post(ctx, ask, "ask", `{"title":"first","question":"q"}`) }()
	snap := waitPending(t, d.svc.queue, 1)

	got := d.mustPost(t, ask, "ask", `{"title":"second","question":"q"}`)
	if got.code != http.StatusTooManyRequests {
		t.Fatalf("a full queue answered %d, want 429", got.code)
	}
	var e errorBody
	if err := json.Unmarshal([]byte(got.body), &e); err != nil || e.Hint == "" {
		t.Fatalf("a 429 must say what to do: %q (%v)", got.body, err)
	}
	if n := len(d.svc.queue.Pending().Pending); n != 1 {
		t.Fatalf("a refused request changed the queue, pending %d", n)
	}
	// The request that was waiting is still answerable.
	if got := d.mustPost(t, desktop, snap.Pending[0].RequestID+"/answer", `{"free_text":"ok"}`); got.code != http.StatusNoContent {
		t.Fatalf("answer after a refusal: %d %s", got.code, got.body)
	}
	if res := <-first; res.err != nil || res.code != http.StatusOK || !strings.Contains(res.body, `"status":"answered"`) {
		t.Fatalf("the waiting caller got %+v", res)
	}
}

// A ResponseWriter that hides the writer under it, the way a middleware
// without Unwrap does.
type opaqueWriter struct{ http.ResponseWriter }

// A writer that cannot clear its write deadline cannot hold a long wait: the
// ask endpoint says so instead of enqueuing a request whose answer would be
// cut off minutes later.
func TestAskRefusesWhenTheWriteDeadlineCannotBeCleared(t *testing.T) {
	s := newService(Config{})
	defer s.Close()

	req := httptest.NewRequest("POST", "/api/decisions/ask", strings.NewReader(`{"title":"t","question":"q"}`))
	req.RemoteAddr = "127.0.0.1:54321"
	req.Host = "127.0.0.1:23001"
	req = req.WithContext(context.WithValue(req.Context(), http.LocalAddrContextKey,
		&net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 23001}))
	req.Header.Set("X-Alma-Decision-Instance", s.InstanceID())
	req.Header.Set("Authorization", "Bearer "+s.AskToken())

	rec := httptest.NewRecorder()
	s.ServeHTTP(opaqueWriter{rec}, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("got %d, want 503: %s", rec.Code, rec.Body)
	}
	if !strings.Contains(rec.Body.String(), "write deadline") {
		t.Fatalf("the refusal must name the reason: %s", rec.Body)
	}
	if n := len(s.queue.Pending().Pending); n != 0 {
		t.Fatalf("a request whose wait cannot be held entered the queue, pending %d", n)
	}
}

// The same request through a writer that does unwrap reaches the queue, so the
// check above rejects the missing deadline and not the wrapper itself.
func TestAskAcceptsAWriterThatUnwraps(t *testing.T) {
	s := newService(Config{})
	defer s.Close()

	req := httptest.NewRequest("POST", "/api/decisions/ask", strings.NewReader(`{"title":"t","question":"q","timeout_sec":1}`))
	req.RemoteAddr = "127.0.0.1:54321"
	req.Host = "127.0.0.1:23001"
	req = req.WithContext(context.WithValue(req.Context(), http.LocalAddrContextKey,
		&net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 23001}))
	req.Header.Set("X-Alma-Decision-Instance", s.InstanceID())
	req.Header.Set("Authorization", "Bearer "+s.AskToken())

	// httptest.ResponseRecorder cannot set a deadline, so the wrapper hands
	// the controller a writer that can: what matters here is that Unwrap is
	// followed at all.
	rec := httptest.NewRecorder()
	served := make(chan struct{})
	go func() {
		defer close(served)
		s.ServeHTTP(unwrappingWriter{rec, deadlineWriter{rec}}, req)
	}()
	id := pendingID(t, s.queue)
	if err := s.queue.Cancel(id); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	<-served
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"status":"cancelled"`) {
		t.Fatalf("the wait ended with %d %s", rec.Code, rec.Body)
	}
}

// unwrappingWriter is a middleware that exposes the writer under it.
type unwrappingWriter struct {
	http.ResponseWriter
	inner http.ResponseWriter
}

func (w unwrappingWriter) Unwrap() http.ResponseWriter { return w.inner }

// deadlineWriter is the writer that accepts a write deadline.
type deadlineWriter struct{ http.ResponseWriter }

func (deadlineWriter) SetWriteDeadline(time.Time) error { return nil }
