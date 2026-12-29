package decision

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/yetone/alma/server-go/internal/idempotent"
	"golang.org/x/sys/unix"
)

type daemonTest struct {
	dir, name string
	loop      *httptest.Server
	desktop   *http.Client
	pid       atomic.Int32
	exit      *os.File
	stop      func()
}

func startDaemonTest(t *testing.T) *daemonTest {
	t.Helper()
	h := &daemonTest{dir: t.TempDir(), loop: httptest.NewUnstartedServer(nil)}
	t.Cleanup(func() { h.loop.Listener.Close() })
	if err := os.Chmod(h.dir, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ALMA_DECISION_DISCOVERY_FILE", filepath.Join(h.dir, "instance.json"))
	port := h.loop.Listener.Addr().(*net.TCPAddr).Port
	h.name = fmt.Sprintf("@alma.decisions.v1.%d.%d", os.Geteuid(), port)
	// A readable pipe models a pidfd becoming ready even when a passed
	// socket is still held open in another process.
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close(); w.Close() })
	h.exit = w
	h.pid.Store(int32(os.Getpid()))
	handler, stop, err := openDaemon(h.dir, port, func(c *net.UnixConn) (desktopPeer, error) {
		pid := h.pid.Load()
		if pid == 0 {
			return desktopPeer{}, errPeer
		}
		fd, err := unix.Dup(int(r.Fd()))
		return desktopPeer{pid: int(pid), fd: fd}, err
	})
	if err != nil {
		t.Fatal(err)
	}
	h.stop = stop
	h.loop.Config.Handler = handler
	h.loop.Start()
	t.Cleanup(h.loop.Close)
	t.Cleanup(stop)
	tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return new(net.Dialer).DialContext(ctx, "unix", h.name+".http")
	}}
	h.desktop = &http.Client{Transport: tr, Timeout: 3 * time.Second}
	t.Cleanup(tr.CloseIdleConnections)
	return h
}

func (h *daemonTest) connect(t *testing.T, line string) net.Conn {
	t.Helper()
	c, err := net.DialTimeout("unix", h.name, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	if err := c.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	_, _ = io.WriteString(c, line)
	return c
}

func (h *daemonTest) attach(t *testing.T, token string) (net.Conn, Discovery) {
	t.Helper()
	c := h.connect(t, fmt.Sprintf("%x\n", sha256.Sum256([]byte(token))))
	var ack [29]byte
	if _, err := io.ReadFull(c, ack[:]); err != nil {
		t.Fatal(err)
	}
	d, err := ReadDiscovery(h.dir)
	if err != nil || !d.Daemon || d.PID != os.Getpid() || d.Port != h.loop.Listener.Addr().(*net.TCPAddr).Port || string(ack[:]) != d.InstanceID+"\n" {
		t.Fatalf("ack/discovery mismatch: %v", err)
	}
	return c, d
}

func (h *daemonTest) removed(t *testing.T) {
	t.Helper()
	for end := time.Now().Add(3 * time.Second); time.Now().Before(end); {
		if _, err := os.Lstat(filepath.Join(h.dir, "instance.json")); os.IsNotExist(err) {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("discovery survived revocation")
}

func (h *daemonTest) call(ctx context.Context, client *http.Client, d Discovery, token, path, body string, headers http.Header) int {
	method := "GET"
	if body != "" {
		method = "POST"
	}
	req, err := http.NewRequestWithContext(ctx, method, h.loop.URL+path, strings.NewReader(body))
	if err != nil {
		return 0
	}
	for k, v := range headers {
		req.Header[k] = v
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("X-Alma-Decision-Instance", d.InstanceID)
	res, err := client.Do(req)
	if err != nil {
		return 0
	}
	defer res.Body.Close()
	if _, err := io.Copy(io.Discard, res.Body); err != nil {
		return 0
	}
	return res.StatusCode
}

func TestDaemonContendedLease(t *testing.T) {
	h := startDaemonTest(t)
	line := fmt.Sprintf("%x\n", sha256.Sum256([]byte("token")))
	const n = 12
	var wg sync.WaitGroup
	var clients [n]net.Conn
	var replies [n]string
	for i := range clients {
		clients[i] = h.connect(t, "")
	}
	for i, c := range clients {
		wg.Go(func() {
			_, _ = io.WriteString(c, line)
			var ack [29]byte
			n, err := io.ReadFull(c, ack[:])
			if os.IsTimeout(err) || n != 0 && n != len(ack) {
				t.Errorf("claim %d: %d bytes, %v", i, n, err)
			}
			replies[i] = string(ack[:n])
		})
	}
	wg.Wait()
	d, err := ReadDiscovery(h.dir)
	if err != nil {
		t.Fatal(err)
	}
	winners := 0
	for i, reply := range replies {
		if reply != "" {
			if reply != d.InstanceID+"\n" {
				t.Fatal("loser published discovery")
			}
			winners++
			clients[i].Close()
		}
	}
	if winners != 1 {
		t.Fatalf("acknowledged %d leases", winners)
	}
	h.removed(t)
}

func TestDaemonLifecycle(t *testing.T) {
	h := startDaemonTest(t)
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	loop := h.loop.Client()
	const pending = "/api/decisions/pending"
	const caps = "/api/decisions/capabilities"
	const secret = "desktop first"
	if h.call(ctx, loop, Discovery{}, "", caps, "", nil) != 503 {
		t.Fatal("idle daemon has capabilities")
	}
	c, d := h.attach(t, secret)
	if got := h.call(ctx, loop, d, d.AskToken, caps, "", http.Header{idempotent.Header: {"retry"}}); got != 400 {
		t.Fatalf("keyed adapter request: %d", got)
	}
	if h.call(ctx, loop, d, d.AskToken, caps, "", nil) != 200 {
		t.Fatal("adapter offline")
	}
	for _, path := range []string{pending, "/ws/decisions", "/api/decisions/id/answer", "/api/decisions/id/cancel"} {
		if h.call(ctx, loop, d, secret, path, "", nil) != 403 {
			t.Fatal("desktop route exposed on TCP", path)
		}
	}
	if h.call(ctx, h.desktop, d, secret, pending, "", http.Header{idempotent.Header: {""}}) != 400 || h.call(ctx, h.desktop, d, secret, pending, "", http.Header{"Origin": {"null"}}) != 403 || h.call(ctx, h.desktop, d, d.AskToken, pending, "", nil) != 401 {
		t.Fatal("desktop guards bypassed")
	}
	if h.call(ctx, h.desktop, d, secret, pending, "", nil) != 200 {
		t.Fatal("desktop snapshot unavailable")
	}
	ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(h.loop.URL, "http")+"/ws/decisions", &websocket.DialOptions{HTTPClient: h.desktop, HTTPHeader: http.Header{"Authorization": {"Bearer " + secret}, "X-Alma-Decision-Instance": {d.InstanceID}}})
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	ask := func() <-chan int {
		out := make(chan int, 1)
		go func() {
			out <- h.call(ctx, loop, d, d.AskToken, "/api/decisions/ask", `{"title":"private","question":"which?"}`, nil)
		}()
		return out
	}
	for _, action := range []string{"answer", "cancel", "revoke"} {
		result := ask()
		var ev Event
		for ev.Type != EventCreated {
			if err := wsjson.Read(ctx, ws, &ev); err != nil {
				t.Fatal(err)
			}
		}
		if action == "revoke" {
			c.Close()
			h.removed(t)
			if got := <-result; got != 503 {
				t.Fatalf("wait after revoke: %d", got)
			}
			if _, _, err := ws.Read(ctx); err == nil || ctx.Err() != nil {
				t.Fatalf("socket survived revoke: %v", err)
			}
			break
		}
		path := "/api/decisions/" + ev.RequestID + "/" + action
		if got := h.call(ctx, h.desktop, d, secret, path, `{"free_text":"ok"}`, nil); got != 204 {
			t.Fatalf("%s: %d", action, got)
		}
		if got := <-result; got != 200 {
			t.Fatalf("%s ask: %d", action, got)
		}
	}
	fresh, next := h.attach(t, "desktop next")
	if next.InstanceID == d.InstanceID || next.AskToken == d.AskToken || h.call(ctx, loop, next, d.AskToken, caps, "", nil) != 401 || h.call(ctx, h.desktop, next, secret, pending, "", nil) != 401 || h.call(ctx, h.desktop, next, "desktop next", pending, "", nil) != 200 {
		t.Fatal("rotation failed")
	}
	if _, err := fresh.Write([]byte("!")); err != nil {
		t.Fatal(err)
	}
	h.removed(t)
	_, _ = h.attach(t, "third")
	h.exit.Close()
	h.removed(t)
}

func TestDaemonRejectsAndShutsDown(t *testing.T) {
	h := startDaemonTest(t)
	line := fmt.Sprintf("%x\n", sha256.Sum256([]byte("token")))
	refused := func(line string) {
		t.Helper()
		c := h.connect(t, line)
		var b [1]byte
		if n, err := c.Read(b[:]); n != 0 || err == nil || os.IsTimeout(err) {
			t.Fatalf("expected disconnect: %d %v", n, err)
		}
		c.Close()
	}
	for _, bad := range []string{strings.ToUpper(line), strings.Repeat("0", 64) + "\n", line + "!", line[:64] + "\r\n", strings.Repeat("g", 64) + "\n"} {
		refused(bad)
	}
	h.pid.Store(0)
	refused(line)
	h.removed(t)
	h.pid.Store(int32(os.Getpid()))
	c, d := h.attach(t, "token")
	refused(line)
	for _, pid := range []int32{0, int32(os.Getpid() + 1)} {
		h.pid.Store(pid)
		if h.call(t.Context(), h.desktop, d, "token", "/api/decisions/pending", "", nil) != 0 {
			t.Fatal("unverified HTTP connection accepted")
		}
	}
	h.pid.Store(int32(os.Getpid()))
	if h.call(t.Context(), h.desktop, d, "token", "/api/decisions/pending", "", nil) != 200 {
		t.Fatal("lease preempted")
	}
	var wg sync.WaitGroup
	for range 12 {
		wg.Go(func() { h.call(t.Context(), h.loop.Client(), d, d.AskToken, "/api/decisions/capabilities", "", nil) })
	}
	wg.Go(h.stop)
	wg.Go(h.stop)
	wg.Go(func() { c.Close() })
	wg.Wait()
	h.removed(t)
	for _, suffix := range []string{"", ".http"} {
		if conn, err := net.Dial("unix", h.name+suffix); err == nil {
			conn.Close()
			t.Fatal("listener survived shutdown")
		}
	}
}
