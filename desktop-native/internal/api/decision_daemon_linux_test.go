package api

import (
	"context"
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
)

func TestDecisionDaemonPrivateTransport(t *testing.T) {
	var hits atomic.Int32
	trap := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1) }))
	defer trap.Close()
	bound := DecisionDiscovery{Instance: "ins_0123456789abcdef01234567", PID: os.Getpid(), Port: trap.Listener.Addr().(*net.TCPAddr).Port, Daemon: true}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "instance.json")
	t.Setenv("ALMA_DECISION_DISCOVERY_FILE", file)
	if err := os.WriteFile(file, []byte(fmt.Sprintf(`{"instance_id":%q,"pid":%d,"port":%d,"daemon":true}`, bound.Instance, bound.PID, bound.Port)), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewDecisionClient(trap.URL, "test"); err == nil {
		t.Fatal("daemon accepted over TCP")
	}
	if _, err := NewDaemonDecisionClient(trap.URL, "test", bound, nil); err == nil {
		t.Fatal("missing dialer accepted")
	}
	addr := fmt.Sprintf("@alma.test.%d.%d.http", os.Getpid(), bound.Port)
	ln, err := net.Listen("unix", addr)
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	srv := http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if "http://"+r.Host != trap.URL || r.Header.Get("Authorization") != "Bearer test" || r.Header.Get("X-Alma-Decision-Instance") != bound.Instance {
			t.Error("wrong authority or credential")
			return
		}
		calls.Add(1)
		switch r.URL.Path {
		case "/api/decisions/pending":
			fmt.Fprintf(w, `{"instance_id":%q,"revision":1,"pending":[]}`, bound.Instance)
		case "/ws/decisions":
			ws, e := websocket.Accept(w, r, nil)
			if e != nil {
				t.Error(e)
				return
			}
			defer ws.CloseNow()
			_ = ws.Write(r.Context(), websocket.MessageText, []byte(fmt.Sprintf(`{"instance_id":%q,"revision":1}`, bound.Instance)))
		default:
			http.Redirect(w, r, trap.URL, 307)
		}
	})}
	go srv.Serve(ln)
	defer srv.Close()
	dial := func(ctx context.Context, network, address string) (net.Conn, error) {
		if network != "tcp" || "http://"+address != trap.URL {
			t.Error("wrong dial authority")
		}
		return new(net.Dialer).DialContext(ctx, "unix", addr)
	}
	wrong := bound
	wrong.PID++
	if _, err := NewDaemonDecisionClient(trap.URL, "test", wrong, dial); err == nil {
		t.Fatal("wrong PID accepted")
	}
	wrong = bound
	wrong.Instance = "ins_aaaaaaaaaaaaaaaaaaaaaaaa"
	if _, err := NewDaemonDecisionClient(trap.URL, "test", wrong, dial); err == nil {
		t.Fatal("wrong instance accepted")
	}
	c, err := NewDaemonDecisionClient(trap.URL, "test", bound, dial)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if _, err = c.Pending(ctx); err != nil {
		t.Fatal(err)
	}
	var revision uint64
	_ = c.Watch(ctx, func(n uint64) { revision = n })
	if revision != 1 {
		t.Fatal("private WebSocket did not deliver update")
	}
	if c.Submit(ctx, "one", nil, "", true) == nil || calls.Load() != 3 {
		t.Fatal("unexpected redirect handling")
	}
	if err := srv.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err = c.Pending(ctx); err == nil {
		t.Fatal("missing socket accepted")
	}
	if c.Watch(ctx, func(uint64) { t.Error("unexpected refresh") }) == nil {
		t.Fatal("missing WS accepted")
	}
	if hits.Load() != 0 {
		t.Fatal("request escaped to TCP")
	}
}
