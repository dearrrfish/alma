package sidecar

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/yetone/alma/desktop-native/internal/api"
)

func TestDecisionDaemonTrust(t *testing.T) {
	dir := os.ModeDir | 0755
	store := os.ModeDir | os.ModeSticky | 0775
	if !trustedDecisionNode("/opt", dir, 0, 0, false) || !trustedDecisionNode("/opt/alma", 0555, 0, 0, true) {
		t.Fatal("trusted root package rejected")
	}
	for _, mode := range []os.FileMode{dir | 0020, dir | 0002, store, os.ModeSymlink | 0777, 0755} {
		if trustedDecisionNode("/nix/store/pkg", mode, 0, 0, false) {
			t.Fatal("unsafe ancestor accepted")
		}
	}
	for _, mode := range []os.FileMode{0644, 0775, 0757, dir, os.ModeSymlink | 0555} {
		if trustedDecisionNode("/opt/alma", mode, 0, 0, true) {
			t.Fatal("unsafe executable accepted")
		}
	}
	if trustedDecisionNode("/opt", dir, 1, 0, false) || trustedDecisionNode("/opt/alma", 0755, 1, 0, true) || trustedDecisionNode("/nix/store", store, 0, 0, false) || trustedDecisionBinary("/proc/self/exe", "/proc/self/exe") || decisionBundlePeer(os.Getpid()) {
		t.Fatal("untrusted installation accepted")
	}
	if g, err := user.LookupGroup("nixbld"); err == nil {
		gid, err := strconv.ParseUint(g.Gid, 10, 32)
		if err != nil || !trustedDecisionNode("/nix/store", store, 0, uint32(gid), false) || trustedDecisionNode("/nix/store/a", store, 0, uint32(gid), false) || trustedDecisionNode("/nix/store", store, 1, uint32(gid), false) {
			t.Fatal("incorrect Nix exception")
		}
	}
	if path, err := os.Readlink("/proc/self/exe"); err == nil && trustedDecisionBinary(path, "/proc/self/exe") && trustedDecisionBinary(path, "/proc/self/status") {
		t.Fatal("different inode accepted")
	}
}

func decisionTestSocket(t *testing.T) (*net.UnixConn, net.Conn) {
	t.Helper()
	ln, err := net.Listen("unix", filepath.Join(t.TempDir(), "peer"))
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	conn, err := net.Dial("unix", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	other, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { other.Close() })
	return conn.(*net.UnixConn), other
}

func TestDecisionDaemonPeer(t *testing.T) {
	conn, _ := decisionTestSocket(t)
	if fd, err := decisionPeerFD(conn, os.Getpid()+1); err == nil {
		fd.Close()
		t.Fatal("wrong peer PID accepted")
	}
	fd, err := decisionPeerFD(conn, os.Getpid())
	if err != nil {
		t.Skip("SO_PEERPIDFD unavailable")
	}
	if !decisionPeerLive(fd) {
		t.Fatal("peer not live")
	}
	fd.Close()
	if decisionPeerLive(fd) {
		t.Fatal("stale pidfd accepted")
	}
	for _, suffix := range []string{"", ".http"} {
		name := fmt.Sprintf("@alma.test.%d.%d%s", os.Getpid(), time.Now().UnixNano(), suffix)
		ln, err := net.Listen("unix", name)
		if err != nil {
			t.Fatal(err)
		}
		defer ln.Close()
		if _, _, err := dialDecisionPeer(t.Context(), name, os.Getpid()); err == nil {
			t.Fatal("same-user test executable trusted")
		}
		c, err := ln.Accept()
		if err != nil {
			t.Fatal(err)
		}
		c.SetReadDeadline(time.Now().Add(time.Second))
		var b [1]byte
		n, err := c.Read(b[:])
		c.Close()
		if n != 0 || err != io.EOF {
			t.Fatal("wrote before verification")
		}
	}
}

func decisionTestDiscovery(t *testing.T) (*Server, api.DecisionDiscovery) {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	name := filepath.Join(dir, "instance.json")
	t.Setenv("ALMA_DECISION_DISCOVERY_FILE", name)
	d := api.DecisionDiscovery{Instance: "ins_0123456789abcdef01234567", PID: os.Getpid(), Port: 32123, Daemon: true}
	return &Server{Daemon: true, BaseURL: "http://127.0.0.1:32123", Port: d.Port}, d
}

func publishDecisionTestDiscovery(t *testing.T, d api.DecisionDiscovery) {
	t.Helper()
	name := os.Getenv("ALMA_DECISION_DISCOVERY_FILE")
	data, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, data, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestDecisionDaemonEligibility(t *testing.T) {
	s, d := decisionTestDiscovery(t)
	if decisionAddress(d.Port) != fmt.Sprintf("@alma.decisions.v1.%d.32123", os.Geteuid()) {
		t.Fatal("incorrect abstract socket name")
	}
	t.Setenv("ALMA_SERVER_CMD", "override")
	s.AttachDaemonDecisions(t.Context())
	if s.decision.cancel != nil {
		t.Fatal("override attached")
	}
	t.Setenv("ALMA_SERVER_CMD", "")
	for _, other := range []*Server{{BaseURL: s.BaseURL, Port: d.Port}, {BaseURL: s.BaseURL, Port: d.Port, Owned: true, Daemon: true}, {BaseURL: "https://remote", Port: d.Port, Daemon: true}} {
		other.AttachDaemonDecisions(t.Context())
		if other.decision.cancel != nil {
			t.Fatal("non-local or ordinary attach accepted")
		}
	}
	s.Stop()
	s.AttachDaemonDecisions(t.Context())
	if s.decision.cancel != nil {
		t.Fatal("restarted after Stop")
	}
}

// Exercise the protocol after transport verification using a private socket
// pair. The real peer checks above reject this unpackaged test executable.
func decisionTestHandshake(t *testing.T, ctx context.Context, s *Server, d api.DecisionDiscovery, reply string) (*daemonDecisionLease, net.Conn) {
	t.Helper()
	conn, other := decisionTestSocket(t)
	peer, err := decisionPeerFD(conn, 0)
	if err != nil {
		t.Skip("SO_PEERPIDFD unavailable")
	}
	t.Cleanup(func() { peer.Close() })
	attempt, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	result := make(chan *daemonDecisionLease, 1)
	go func() { result <- handshakeDecisionDaemon(ctx, attempt, s.BaseURL, conn, peer) }()
	other.SetDeadline(time.Now().Add(3 * time.Second))
	line := make([]byte, 65)
	if _, err := io.ReadFull(other, line); err != nil {
		t.Fatal(err)
	}
	publishDecisionTestDiscovery(t, d)
	if _, err := io.WriteString(other, reply+"\n"); err != nil {
		t.Fatal(err)
	}
	l := <-result
	if l != nil {
		t.Cleanup(l.cancel)
		if !bytes.Equal(line, decisionHandshakeLine(l.token)) {
			t.Fatal("invalid handshake digest")
		}
	}
	return l, other
}

func waitDecisionAccess(t *testing.T, s *Server, want bool) DecisionAccess {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		a := s.DecisionAccess()
		if (a.lease != nil) == want {
			return a
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("lease transition timed out")
	return DecisionAccess{}
}

func TestDecisionDaemonDiscoveryChanges(t *testing.T) {
	s, d := decisionTestDiscovery(t)
	other := d
	other.PID++
	child := d
	child.Daemon = false
	moved := d
	moved.Port++
	for _, wrong := range []api.DecisionDiscovery{other, child, moved} {
		if bad, _ := decisionTestHandshake(t, t.Context(), s, wrong, d.Instance); bad != nil {
			t.Fatal("unbound discovery accepted")
		}
	}
	l, remote := decisionTestHandshake(t, t.Context(), s, d, d.Instance)
	if l == nil {
		t.Fatal("no lease")
	}
	go s.holdDecisionDaemon(l)
	access := waitDecisionAccess(t, s, true)
	publishDecisionTestDiscovery(t, other)
	if _, err := access.Client(s.BaseURL); err == nil {
		t.Fatal("new PID accepted")
	}
	if _, err := remote.Read(make([]byte, 1)); err != io.EOF {
		t.Fatal("discovery replacement did not revoke")
	}
	waitDecisionAccess(t, s, false)
}

func TestDecisionDaemonReconnect(t *testing.T) {
	s, d := decisionTestDiscovery(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	s.decision.cancel = cancel
	if bad, _ := decisionTestHandshake(t, ctx, s, d, "ins_aaaaaaaaaaaaaaaaaaaaaaaa"); bad != nil {
		t.Fatal("wrong instance accepted")
	}
	old, remote := decisionTestHandshake(t, ctx, s, d, d.Instance)
	if old == nil {
		t.Fatal("handshake rejected")
	}
	go s.holdDecisionDaemon(old)
	first := waitDecisionAccess(t, s, true)
	if s.DecisionAnswerToken() != "" {
		t.Fatal("daemon token exposed through pipe path")
	}
	if _, err := first.Client(s.BaseURL); err != nil {
		t.Fatal(err)
	}
	remote.Close()
	waitDecisionAccess(t, s, false)
	next, remote := decisionTestHandshake(t, ctx, s, d, d.Instance)
	if next == nil || next.token == old.token {
		t.Fatal("no token rotation")
	}
	go s.holdDecisionDaemon(next)
	second := waitDecisionAccess(t, s, true)
	if first == second {
		t.Fatal("same lease identity after reconnect")
	}
	if _, err := first.Client(s.BaseURL); err == nil {
		t.Fatal("stale lease revived")
	}
	if _, err := old.dial(ctx, "tcp", "127.0.0.1:32123"); err == nil {
		t.Fatal("revoked dial accepted")
	}
	if _, err := next.dial(ctx, "tcp", "localhost:32123"); err == nil {
		t.Fatal("wrong host accepted")
	}
	s.Stop()
	waitDecisionAccess(t, s, false)
	if _, err := remote.Read(make([]byte, 1)); err != io.EOF {
		t.Fatal("Stop left lease open")
	}
	if _, err := second.Client(s.BaseURL); err == nil {
		t.Fatal("Stop left client active")
	}
}

func TestDecisionDaemonStopDuringHandshake(t *testing.T) {
	s, d := decisionTestDiscovery(t)
	conn, remote := decisionTestSocket(t)
	peer, err := decisionPeerFD(conn, d.PID)
	if err != nil {
		t.Skip("SO_PEERPIDFD unavailable")
	}
	defer peer.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	s.decision.cancel = cancel
	result := make(chan *daemonDecisionLease, 1)
	go func() { result <- handshakeDecisionDaemon(ctx, ctx, s.BaseURL, conn, peer) }()
	remote.SetDeadline(time.Now().Add(2 * time.Second))
	if _, err := io.ReadFull(remote, make([]byte, 65)); err != nil {
		t.Fatal(err)
	}
	s.Stop()
	if _, err := remote.Read(make([]byte, 1)); err != io.EOF || <-result != nil {
		t.Fatal("Stop did not interrupt pending handshake")
	}
}

// An untrusted same-UID listener sees no digest, including on retry. Keep
// the name reserved for the entire test, including the cancellation window.
func TestDecisionDaemonRetryUntilCancel(t *testing.T) {
	t.Setenv("ALMA_SERVER_CMD", "")
	port := 10000 + os.Getpid()%50000
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: decisionAddress(port), Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	s := &Server{BaseURL: fmt.Sprintf("http://127.0.0.1:%d", port), Port: port, Daemon: true}
	defer s.Stop()
	s.AttachDaemonDecisions(ctx)
	s.AttachDaemonDecisions(ctx)
	for range 2 {
		listener.SetDeadline(time.Now().Add(3 * time.Second))
		c, err := listener.AcceptUnix()
		if err != nil {
			t.Fatal(err)
		}
		c.SetReadDeadline(time.Now().Add(time.Second))
		n, err := c.Read(make([]byte, 1))
		c.Close()
		if n != 0 || err != io.EOF || s.DecisionAccess() != (DecisionAccess{}) {
			t.Fatal("unverified peer received a handshake or lease")
		}
	}
	cancel()
	listener.SetDeadline(time.Now().Add(1200 * time.Millisecond))
	if c, err := listener.AcceptUnix(); err == nil {
		c.Close()
		t.Fatal("retried after context cancellation")
	} else if e, ok := err.(net.Error); !ok || !e.Timeout() {
		t.Fatal(err)
	}
}

func TestDecisionDaemonCancelDuringHandoff(t *testing.T) {
	s, d := decisionTestDiscovery(t)
	ctx, cancel := context.WithCancel(t.Context())
	l, remote := decisionTestHandshake(t, ctx, s, d, d.Instance)
	if l == nil {
		t.Fatal("no lease")
	}
	cancel()
	s.holdDecisionDaemon(l)
	if _, err := remote.Read(make([]byte, 1)); err != io.EOF || s.DecisionAccess() != (DecisionAccess{}) {
		t.Fatal("late lease published")
	}
}
