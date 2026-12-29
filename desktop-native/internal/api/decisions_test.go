//go:build linux || darwin

package api

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

func TestDecisionClientBoundary(t *testing.T) {
	const instance = "ins_0123456789abcdef01234567"
	token := rand.Text()
	var hits atomic.Int32
	sink := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
	defer sink.Close()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token || r.Header.Get("X-Alma-Decision-Instance") != instance || r.URL.RawQuery != "" {
			t.Error("missing or misplaced capability")
			w.WriteHeader(401)
			return
		}
		switch r.URL.Path {
		case "/api/decisions/pending":
			fmt.Fprint(w, `{"instance_id":"old","revision":1,"pending":[]}`)
		case "/api/decisions/one/answer":
			var a struct {
				IDs  []string `json:"selected_option_ids"`
				Text string   `json:"free_text"`
			}
			if json.NewDecoder(r.Body).Decode(&a) != nil || len(a.IDs) != 1 || a.IDs[0] != "x" || a.Text != "note" {
				t.Error("answer did not survive the wire")
			}
			w.WriteHeader(204)
		case "/api/decisions/one/cancel":
			w.WriteHeader(409)
		case "/api/decisions/two/answer":
			http.Redirect(w, r, sink.URL, 307)
		case "/ws/decisions":
			ws, err := websocket.Accept(w, r, nil)
			if err != nil {
				t.Error(err)
				return
			}
			defer ws.CloseNow()
			for _, id := range []string{instance, "stale"} {
				if err := wsjson.Write(r.Context(), ws, map[string]any{"instance_id": id, "revision": 4}); err != nil {
					t.Error(err)
					return
				}
			}
		default:
			t.Error("unexpected path")
			w.WriteHeader(404)
		}
	}))
	defer s.Close()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "instance.json")
	t.Setenv("ALMA_DECISION_DISCOVERY_FILE", file)
	data := fmt.Sprintf(`{"instance_id":%q,"port":%d,"pid":%d}`, instance, s.Listener.Addr().(*net.TCPAddr).Port, os.Getpid())
	if err := os.WriteFile(file, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	for _, base := range []string{sink.URL, "https://example.invalid", s.URL + "/other"} {
		if _, err := NewDecisionClient(base, token); err == nil {
			t.Fatal("wrong listener accepted")
		}
	}
	if _, err := NewDecisionClient(s.URL, ""); err == nil {
		t.Fatal("empty token accepted")
	}
	c, err := NewDecisionClient(s.URL, token)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if _, err := c.Pending(ctx); err == nil {
		t.Fatal("cross-instance snapshot accepted")
	}
	if err := c.Submit(ctx, "one", []string{"x"}, "note", false); err != nil {
		t.Fatal(err)
	}
	if err := c.Submit(ctx, "one", nil, "", true); err != ErrDecisionConflict {
		t.Fatal("missing conflict")
	}
	for _, id := range []string{"two", "../one", "", ".."} {
		if err := c.Submit(ctx, id, nil, "note", false); err == nil {
			t.Error("unsafe submission succeeded")
		}
	}
	if hits.Load() != 0 {
		t.Fatal("redirect followed")
	}
	var revisions []uint64
	if err := c.Watch(ctx, func(rev uint64) { revisions = append(revisions, rev) }); err == nil || len(revisions) != 2 || revisions[0] != 0 || revisions[1] != 4 {
		t.Fatalf("wrong refresh sequence %v", revisions)
	}
	if err := os.Chmod(file, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := NewDecisionClient(s.URL, token); err == nil {
		t.Fatal("public discovery file accepted")
	}
}
