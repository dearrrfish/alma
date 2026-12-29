package decision

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

const bodyLimit = 64 << 10

// Service owns one listener's capabilities. Give only the ask token to an adapter.
type Service struct {
	queue        *Queue
	askToken     string
	desktopToken string
	desktopHash  [32]byte
	connected    int
	mux          *http.ServeMux
	mu           sync.Mutex
	subs         map[chan Event]struct{}
}

// NewService starts the decision service: two fresh random bearer tokens and
// a queue with the default limits.
func NewService() *Service { return newService(Config{}) }

// newService is NewService with queue settings a test can tighten. Publish is
// always the service's own, so every event reaches its subscribers.
func newService(cfg Config) *Service {
	s := &Service{askToken: rand.Text(), desktopToken: rand.Text(), mux: http.NewServeMux(), subs: make(map[chan Event]struct{})}
	s.desktopHash = sha256.Sum256([]byte(s.desktopToken))
	cfg.Publish = s.publish
	s.queue = New(cfg)
	s.mux.HandleFunc("GET /api/decisions/capabilities", func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		online := s.connected > 0 && s.subs != nil
		s.mu.Unlock()
		respond(w, map[string]any{"version": 1, "instance_id": s.InstanceID(), "desktop_online": online, "max_timeout_sec": MaxTimeoutSec}, nil)
	})
	s.mux.HandleFunc("POST /api/decisions/ask", s.ask)
	s.mux.HandleFunc("GET /api/decisions/pending", func(w http.ResponseWriter, r *http.Request) { respond(w, s.queue.Pending(), nil) })
	s.mux.HandleFunc("POST /api/decisions/{id}/answer", s.answer)
	s.mux.HandleFunc("POST /api/decisions/{id}/cancel", s.cancel)
	s.mux.HandleFunc("GET /ws/decisions", s.events)
	return s
}

func (s *Service) AskToken() string     { return s.askToken }
func (s *Service) DesktopToken() string { return s.desktopToken }

func (s *Service) InstanceID() string { return s.queue.instanceID }

// IsPath reserves the namespace even when decisions are disabled.
func IsPath(p string) bool {
	// Forwarding layers can supply a raw request target, including a query.
	p, _, _ = strings.Cut(p, "?")
	if decoded, err := url.PathUnescape(p); err == nil {
		p = decoded
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	p = path.Clean(strings.ReplaceAll(p, "\\", "/"))
	for _, prefix := range []string{"/api/decisions", "/ws/decisions"} {
		if len(p) >= len(prefix) && strings.EqualFold(p[:len(prefix)], prefix) && (len(p) == len(prefix) || p[len(prefix)] == '/') {
			return true
		}
	}
	return false
}

func (s *Service) Close() {
	s.mu.Lock()
	for ch := range s.subs {
		close(ch)
	}
	s.subs = nil
	s.mu.Unlock()
	s.queue.Close()
}

// Mount directly on the loopback listener before any replay or proxy middleware.
func (s *Service) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	peer, err := netip.ParseAddrPort(r.RemoteAddr)
	local, ok := r.Context().Value(http.LocalAddrContextKey).(interface{ String() string })
	if err != nil || !peer.Addr().IsLoopback() || !ok || local.String() != r.Host || !strings.HasPrefix(r.Host, "127.0.0.1:") || r.URL.IsAbs() || r.URL.RawQuery != "" || r.URL.RawPath != "" {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	for key := range r.Header {
		k := strings.ToLower(key)
		if k == "origin" || k == "forwarded" || k == "x-real-ip" || strings.HasPrefix(k, "x-forwarded-") || strings.HasPrefix(k, "sec-fetch-") {
			w.WriteHeader(http.StatusForbidden)
			return
		}
	}
	token, bearer := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	got := sha256.Sum256([]byte(token))
	want := s.desktopHash
	if r.URL.Path == "/api/decisions/ask" || r.URL.Path == "/api/decisions/capabilities" {
		want = sha256.Sum256([]byte(s.askToken))
	}
	if !bearer || len(r.Header.Values("Authorization")) != 1 || subtle.ConstantTimeCompare(got[:], want[:]) != 1 || len(r.Header.Values("X-Alma-Decision-Instance")) != 1 || r.Header.Get("X-Alma-Decision-Instance") != s.InstanceID() {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	s.mu.Lock()
	closed := s.subs == nil || (s.desktopToken == "" && s.connected == 0 && r.URL.Path == "/api/decisions/ask")
	s.mu.Unlock()
	if closed {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	s.mux.ServeHTTP(w, r)
}

// ask validates, enqueues and blocks until the request ends.
//
// The write deadline is cleared first: a decision may wait minutes, and a
// listener that set a server-wide WriteTimeout would otherwise cut the answer
// off just as it arrives. A writer that cannot drop its deadline cannot hold
// the wait at all, so that is reported instead of being ignored — the wait
// would fail later, silently, after the caller had already committed to it.
func (s *Service) ask(w http.ResponseWriter, r *http.Request) {
	if err := http.NewResponseController(w).SetWriteDeadline(time.Time{}); err != nil {
		fail(w, http.StatusServiceUnavailable, "the write deadline of this listener cannot be cleared",
			"long waits are not available on this listener")
		return
	}
	body, ok := readBody(w, r)
	if !ok {
		return
	}
	req, err := ParseRequest(body)
	if err != nil {
		respond(w, nil, err)
		return
	}
	result, err := s.queue.Ask(r.Context(), req)
	respond(w, result, err)
}

func (s *Service) answer(w http.ResponseWriter, r *http.Request) {
	body, ok := readBody(w, r)
	if !ok {
		return
	}
	var answer Answer
	if json.Unmarshal(body, &answer) != nil {
		fail(w, http.StatusBadRequest, "the answer body must be a JSON object",
			`send {"selected_option_ids":["..."],"free_text":"..."}`)
		return
	}
	respond(w, nil, s.queue.Answer(r.PathValue("id"), answer))
}

func (s *Service) cancel(w http.ResponseWriter, r *http.Request) {
	respond(w, nil, s.queue.Cancel(r.PathValue("id")))
}

// readBody reads one request body within bodyLimit and writes the failure
// response itself. A body that is too large is answered with a hint to
// summarize, because the caller that sent it can shorten it and ask again.
func readBody(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, bodyLimit))
	if err == nil {
		return body, true
	}
	var large *http.MaxBytesError
	if errors.As(err, &large) {
		fail(w, http.StatusRequestEntityTooLarge,
			fmt.Sprintf("the request body is larger than %d KiB", bodyLimit>>10),
			"summarize the context and send a shorter question")
		return nil, false
	}
	fail(w, http.StatusBadRequest, "the request body cannot be read", "")
	return nil, false
}

// errorBody is what an error response carries: what went wrong, and where it
// helps, what to do about it. It never repeats a title, a question, a command
// or a reply.
type errorBody struct {
	Error string `json:"error"`
	Hint  string `json:"hint,omitempty"`
}

func fail(w http.ResponseWriter, status int, msg, hint string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(errorBody{Error: msg, Hint: hint})
}

func respond(w http.ResponseWriter, value any, err error) {
	switch {
	case err == nil && value == nil:
		w.WriteHeader(http.StatusNoContent)
	case err == nil:
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(value)
	case errors.Is(err, ErrInvalid):
		fail(w, http.StatusBadRequest, err.Error(), "correct the field the message names and send it again")
	case errors.Is(err, ErrConflict):
		fail(w, http.StatusConflict, ErrConflict.Error(),
			"the request has already ended and the answer was not delivered: read the pending snapshot again")
	case errors.Is(err, ErrNotFound):
		fail(w, http.StatusNotFound, ErrNotFound.Error(), "read the pending snapshot again")
	case errors.Is(err, ErrFull):
		fail(w, http.StatusTooManyRequests, ErrFull.Error(),
			"wait for a pending request to end and send the question again")
	default:
		fail(w, http.StatusServiceUnavailable, "the decision service cannot take this request", "")
	}
}

// Disconnect lagging readers so they resync from a snapshot on reconnect.
func (s *Service) publish(event Event) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for ch := range s.subs {
		select {
		case ch <- event:
		default:
			delete(s.subs, ch)
			close(ch)
		}
	}
}

func (s *Service) events(w http.ResponseWriter, r *http.Request) {
	ch := make(chan Event, 32)
	s.mu.Lock()
	if s.subs == nil || len(s.subs) >= 16 {
		s.mu.Unlock()
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	s.subs[ch] = struct{}{}
	s.mu.Unlock()
	defer func() { s.mu.Lock(); delete(s.subs, ch); s.mu.Unlock() }()
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer conn.CloseNow()
	s.mu.Lock()
	s.connected++
	s.mu.Unlock()
	defer func() { s.mu.Lock(); s.connected--; s.mu.Unlock() }()
	ctx := conn.CloseRead(r.Context())
	for {
		select {
		case <-ctx.Done():
			return
		case ev, ok := <-ch:
			if !ok {
				return
			}
			writeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
			err := wsjson.Write(writeCtx, conn, ev)
			cancel()
			if err != nil {
				return
			}
		}
	}
}
