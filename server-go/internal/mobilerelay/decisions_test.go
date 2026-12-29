package mobilerelay

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestDecisionRelayBoundaries(t *testing.T) {
	var hits atomic.Int32
	local := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
	defer local.Close()
	addr := strings.TrimPrefix(local.URL, "http://")
	t.Run("legacy", func(t *testing.T) {
		relay := newMockRelay(t)
		c := startClient(t, ClientConfig{ServerURL: relay.srv.URL, ConnectCode: "c", LocalAddr: addr}, fastTiming)
		a := relay.accept(t)
		a.register(t, 2)
		waitState(t, c, "connected")
		a.sendJSON(t, "t", "hreq", "id", "request", "method", "POST", "path", "/api/decisions/ask")
		if a.nextJSON(t, "hres").Val("status") != 403.0 {
			t.Fatal("HTTP not refused")
		}
		a.nextJSON(t, "hend")
		a.sendJSON(t, "t", "wopen", "id", "events", "path", "/ws/decisions?x=1")
		if a.nextJSON(t, "werr").Val("message") != DecisionRefusal {
			t.Fatal("socket not refused")
		}
	})
	t.Run("shared-responder", func(t *testing.T) {
		relay := newMockRelay(t)
		c := startClient(t, ClientConfig{ServerURL: relay.srv.URL, ConnectCode: "code", E2E: true, LocalAddr: addr}, fastTiming)
		r := route(relay.accept(t))
		r.next(t, "register")
		r.a.sendJSON(t, "t", "registered", "proto", 3.0, "window", float64(1<<20))
		waitState(t, c, "connected")
		p := r.open(t, "tun1", "code", true)
		p.s.SendFrame(frameOf("t", "hreq", "id", "request", "method", "GET", "path", "/api/%64ecisions/pending"))
		f := p.next(t)
		if f.Val("t") != "hres" || f.Val("status") != 403.0 {
			t.Fatal("HTTP not refused")
		}
		if !strings.Contains(p.response(t), DecisionRefusal) {
			t.Fatal("missing refusal")
		}
		p.s.SendFrame(frameOf("t", "wopen", "id", "events", "path", "/ws/decisions"))
		f = p.next(t)
		if f.Val("t") != "werr" || f.Val("message") != DecisionRefusal {
			t.Fatal("socket not refused")
		}
	})
	if hits.Load() != 0 {
		t.Fatalf("forwarded %d decision requests", hits.Load())
	}
}
