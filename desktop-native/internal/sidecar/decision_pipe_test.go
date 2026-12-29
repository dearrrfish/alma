package sidecar

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// The fake server reads the private decision pipe the way the Go server does:
// the handshake line from ALMA_DECISION_FD, then it waits for EOF, which is
// the desktop letting go. /decision/fd reports what it got.
type fakeDecisionReport struct {
	FD   string `json:"fd"`
	Line string `json:"line"`
	EOF  bool   `json:"eof"`
	Err  string `json:"err"`
}

var fakeDecision struct {
	mu   sync.Mutex
	got  fakeDecisionReport
	line []byte
}

func init() {
	if os.Getenv("SIDECAR_FAKE_SERVER") != "1" {
		return
	}
	fakeDecision.got.FD = os.Getenv(decisionFDEnv)
	http.HandleFunc("/decision/fd", func(w http.ResponseWriter, r *http.Request) {
		fakeDecision.mu.Lock()
		out := fakeDecision.got
		out.Line = string(fakeDecision.line)
		fakeDecision.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(out)
	})
	n, err := parseFD(fakeDecision.got.FD)
	if err != nil {
		return
	}
	go func() {
		f := os.NewFile(uintptr(n), "decision")
		buf := make([]byte, 128)
		for {
			m, rerr := f.Read(buf)
			fakeDecision.mu.Lock()
			fakeDecision.line = append(fakeDecision.line, buf[:m]...)
			if rerr != nil {
				fakeDecision.got.EOF = true
				fakeDecision.got.Err = rerr.Error()
			}
			fakeDecision.mu.Unlock()
			if rerr != nil {
				return
			}
		}
	}()
}

func parseFD(s string) (int, error) {
	if s == "" {
		return 0, fmt.Errorf("no %s", decisionFDEnv)
	}
	n := 0
	for _, c := range s {
		if c < '0' || c > '9' {
			return 0, fmt.Errorf("%s = %q is not a descriptor number", decisionFDEnv, s)
		}
		n = n*10 + int(c-'0')
	}
	if n < 3 {
		return 0, fmt.Errorf("%s = %d is not an inherited descriptor", decisionFDEnv, n)
	}
	return n, nil
}

// decisionReport polls the fake server's report until want says it is there.
func decisionReport(t *testing.T, base string, want func(fakeDecisionReport) bool) fakeDecisionReport {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	var last fakeDecisionReport
	for time.Now().Before(deadline) {
		c := http.Client{Timeout: time.Second}
		resp, err := c.Get(base + "/decision/fd")
		if err == nil {
			_ = json.NewDecoder(resp.Body).Decode(&last)
			resp.Body.Close()
			if want(last) {
				return last
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("the fake server never reported %+v", last)
	return last
}

// fakeGoBundle builds a bundle directory holding the test binary as the Go
// server (go/alma-server), which is what the packaged app has. The program is
// a real file inside the bundle, not a symlink out of it: a link out of the
// bundle is what the desktop refuses.
func fakeGoBundle(t *testing.T, env ...string) *Launch {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bundle := filepath.Join(t.TempDir(), "alma-server")
	if err := os.MkdirAll(filepath.Join(bundle, "go"), 0o755); err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(bundle, "go", "alma-server")
	if err := os.Link(exe, program); err != nil {
		copyFile(t, exe, program)
	}
	t.Setenv("ALMA_FA6_NO_FIXPATH", "1")
	t.Setenv("ALMA_DATA_DIR", t.TempDir())
	stubFa6Daemon(t, fa6DaemonController{supported: func() bool { return false }})
	return &Launch{
		Name:      program,
		Env:       append([]string{"SIDECAR_FAKE_SERVER=1"}, env...),
		Bundled:   true,
		BundleDir: bundle,
		GoServer:  true,
		Source:    "bundle (Go): " + bundle,
	}
}

// copyFile copies from to to, keeping it executable: a hard link into a
// temporary directory can fail across filesystems.
func copyFile(t *testing.T, from, to string) {
	t.Helper()
	in, err := os.Open(from)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	out, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o755)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		t.Fatal(err)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
}

// resolveTo makes Resolve return l for the rest of the test.
func resolveTo(t *testing.T, l *Launch) {
	t.Helper()
	orig := resolveLaunch
	t.Cleanup(func() { resolveLaunch = orig })
	resolveLaunch = func() (*Launch, error) { return l, nil }
}

// The handshake is the token's SHA-256 as 64 lowercase hex digits and a
// newline; the plaintext never travels through the pipe.
func TestDecisionHandshakeLine(t *testing.T) {
	token, err := newAnswerToken()
	if err != nil {
		t.Fatal(err)
	}
	other, err := newAnswerToken()
	if err != nil {
		t.Fatal(err)
	}
	if len(token) != 26 || token == other {
		t.Fatalf("tokens %q and %q", token, other)
	}
	line := decisionHandshakeLine(token)
	if len(line) != 65 || line[64] != '\n' {
		t.Fatalf("line is %d bytes, want 64 hex digits and a newline: %q", len(line), line)
	}
	for _, c := range line[:64] {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			t.Fatalf("line is not lowercase hex: %q", line)
		}
	}
	sum := sha256.Sum256([]byte(token))
	if got := string(line[:64]); got != hex.EncodeToString(sum[:]) {
		t.Fatalf("line = %q, want the token's SHA-256", got)
	}
	if strings.Contains(string(line), token) {
		t.Fatal("the handshake carries the plaintext token")
	}
}

// clearEnv takes key out of this process's environment for the test.
func clearEnv(t *testing.T, key string) {
	t.Helper()
	if old, ok := os.LookupEnv(key); ok {
		t.Setenv(key, old)
	}
	if err := os.Unsetenv(key); err != nil {
		t.Fatal(err)
	}
}

// Only the bundled Go server this app starts itself may hold answer
// permission: Node, an ALMA_SERVER_CMD override, a daemon and anything that
// cannot be told apart start without it.
func TestDecisionDisabled(t *testing.T) {
	if !decisionChannelSupported {
		t.Skip("no private decision channel on this platform")
	}
	dir := t.TempDir()
	bundle := filepath.Join(dir, "alma-server")
	for _, p := range []string{filepath.Join(bundle, "go", "alma-server"), filepath.Join(dir, "outside", "alma-server")} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, nil, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(bundle, "go", "linked-alma-server")
	if err := os.Symlink(filepath.Join(dir, "outside", "alma-server"), link); err != nil {
		t.Fatal(err)
	}
	goServer := &Launch{Name: filepath.Join(bundle, "go", "alma-server"), Bundled: true, BundleDir: bundle, GoServer: true}
	with := func(f func(*Launch)) *Launch {
		l := *goServer
		f(&l)
		return &l
	}
	cases := []struct {
		name    string
		l       *Launch
		opts    Options
		env     map[string]string
		allowed bool
	}{
		{name: "bundled Go server", l: goServer, allowed: true},
		{name: "daemon mode off", l: goServer, env: map[string]string{"ALMA_DAEMON": "0"}, allowed: true},
		{name: "nothing to start", l: nil},
		{name: "Node server", l: with(func(l *Launch) { l.GoServer = false })},
		{name: "bundle without a Go server", l: with(func(l *Launch) { l.GoServer, l.GoMissing = false, true })},
		{name: "not packaged", l: with(func(l *Launch) { l.Bundled = false })},
		{name: "program outside the bundle", l: with(func(l *Launch) { l.Name = filepath.Join(dir, "outside", "alma-server") })},
		{name: "symlink out of the bundle", l: with(func(l *Launch) { l.Name = link })},
		{name: "program that is not there", l: with(func(l *Launch) { l.Name = filepath.Join(bundle, "go", "missing") })},
		{name: "bundle that is not there", l: with(func(l *Launch) { l.BundleDir = filepath.Join(dir, "gone") })},
		{name: "daemon argument", l: with(func(l *Launch) { l.Args = []string{"--daemon"} })},
		{name: "daemon in the launch env", l: with(func(l *Launch) { l.Env = []string{"ALMA_DAEMON=1"} })},
		{name: "daemon in the options env", l: goServer, opts: Options{Env: []string{"ALMA_DAEMON=true"}}},
		{name: "daemon in this process env", l: goServer, env: map[string]string{"ALMA_DAEMON": "yes"}},
		{name: "descriptor named by the launch env", l: with(func(l *Launch) { l.Env = []string{decisionFDEnv + "=9"} })},
		{name: "descriptor named by the options env", l: goServer, opts: Options{Env: []string{decisionFDEnv + "=9"}}},
		{name: "descriptor named by this process env", l: goServer, env: map[string]string{decisionFDEnv: "9"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			clearEnv(t, "ALMA_DAEMON")
			clearEnv(t, decisionFDEnv)
			for k, v := range c.env {
				t.Setenv(k, v)
			}
			why := decisionDisabled(c.l, c.opts)
			if c.allowed && why != "" {
				t.Fatalf("refused: %s", why)
			}
			if !c.allowed && why == "" {
				t.Fatal("allowed a server that must not hold answer permission")
			}
		})
	}
}

// The child inherits the pipe's read end as ALMA_DECISION_FD and reads the
// handshake there; the plaintext token stays in this process, and closing the
// write end is what takes the permission away.
func TestDecisionChannelGivesTheChildThePipe(t *testing.T) {
	if !decisionChannelSupported {
		t.Skip("no private decision channel on this platform")
	}
	clearEnv(t, "ALMA_DAEMON")
	clearEnv(t, decisionFDEnv)
	l := fakeGoBundle(t)
	port := freePort(t)
	var out bytes.Buffer
	opts := Options{DataDir: t.TempDir(), Output: &out}
	cmd := command(l, port, opts)
	lease, err := decisionChannel(cmd, l, opts)
	if err != nil {
		t.Fatal(err)
	}
	if lease == nil {
		t.Fatalf("no private channel: %s", decisionDisabled(l, opts))
	}
	token := lease.Token()
	if len(token) != 26 {
		t.Fatalf("token %q", token)
	}
	if len(cmd.ExtraFiles) != 1 {
		t.Fatalf("ExtraFiles has %d entries, want the one pipe", len(cmd.ExtraFiles))
	}
	want := decisionFDEnv + "=3"
	n := 0
	for _, kv := range cmd.Env {
		if strings.HasPrefix(kv, decisionFDEnv+"=") {
			n++
			if kv != want {
				t.Fatalf("%s = %q, want the descriptor number alone", decisionFDEnv, kv)
			}
		}
	}
	if n != 1 {
		t.Fatalf("%s appears %d times in the environment", decisionFDEnv, n)
	}
	if strings.Contains(strings.Join(cmd.Env, "\n"), token) {
		t.Fatal("the plaintext token is in the child's environment")
	}
	if strings.Contains(strings.Join(cmd.Args, " "), token) {
		t.Fatal("the plaintext token is on the child's command line")
	}

	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	lease.started()
	if err := lease.send(); err != nil {
		t.Fatalf("send: %v\n%s", err, out.String())
	}
	base := fmt.Sprintf("http://127.0.0.1:%d", port)
	report := decisionReport(t, base, func(r fakeDecisionReport) bool { return r.Line != "" })
	if report.FD != "3" {
		t.Fatalf("the child read %s = %q", decisionFDEnv, report.FD)
	}
	if wantLine := string(decisionHandshakeLine(token)); report.Line != wantLine {
		t.Fatalf("the child read %q, want the token's SHA-256 and a newline", report.Line)
	}
	if strings.Contains(report.Line, token) {
		t.Fatal("the pipe carried the plaintext token")
	}

	lease.Close()
	if lease.Token() != "" {
		t.Fatalf("the token outlived the lease: %q", lease.Token())
	}
	decisionReport(t, base, func(r fakeDecisionReport) bool { return r.EOF })
}

// The app's own Go server gets the token over the pipe, and Stop takes it
// away.
func TestStartWithHandsTheTokenToTheBundledGoServer(t *testing.T) {
	if !decisionChannelSupported {
		t.Skip("no private decision channel on this platform")
	}
	clearEnv(t, "ALMA_DAEMON")
	clearEnv(t, decisionFDEnv)
	resolveTo(t, fakeGoBundle(t))
	s, err := StartWith(context.Background(), Options{Port: freePort(t), DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Stop()
	token := s.DecisionAnswerToken()
	if len(token) != 26 {
		t.Fatalf("token %q", token)
	}
	report := decisionReport(t, s.BaseURL, func(r fakeDecisionReport) bool { return r.Line != "" })
	if report.Line != string(decisionHandshakeLine(token)) || report.FD != "3" {
		t.Fatalf("the server read %+v", report)
	}
	s.Stop()
	if got := s.DecisionAnswerToken(); got != "" {
		t.Fatalf("the token outlived Stop: %q", got)
	}
}

// A start that fails leaves no token behind: the lease ends with the child.
func TestStartFailureRevokesTheToken(t *testing.T) {
	if !decisionChannelSupported {
		t.Skip("no private decision channel on this platform")
	}
	clearEnv(t, "ALMA_DAEMON")
	clearEnv(t, decisionFDEnv)
	t.Run("the server exits at once", func(t *testing.T) {
		resolveTo(t, fakeGoBundle(t, "SIDECAR_FAKE_FAIL=boom"))
		var spawned *Server
		s, err := StartWith(context.Background(), Options{
			Port:    freePort(t),
			DataDir: t.TempDir(),
			OnSpawn: func(s *Server) { spawned = s },
		})
		if err == nil {
			s.Stop()
			t.Fatal("started a server that exits at once")
		}
		if spawned == nil {
			t.Fatal("OnSpawn was not called")
		}
		if got := spawned.DecisionAnswerToken(); got != "" {
			t.Fatalf("a server that never answered kept the token: %q", got)
		}
	})
	t.Run("the start is given up", func(t *testing.T) {
		resolveTo(t, fakeGoBundle(t, "SIDECAR_FAKE_HEALTHY_AFTER=30s"))
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		var spawned *Server
		var atSpawn string
		s, err := StartWith(ctx, Options{
			Port:    freePort(t),
			DataDir: t.TempDir(),
			OnSpawn: func(s *Server) {
				spawned = s
				atSpawn = s.DecisionAnswerToken()
			},
		})
		if err == nil {
			s.Stop()
			t.Fatal("started a server that never answers healthy")
		}
		if spawned == nil {
			t.Fatal("OnSpawn was not called")
		}
		if len(atSpawn) != 26 {
			t.Fatalf("the spawned server had no token: %q", atSpawn)
		}
		if got := spawned.DecisionAnswerToken(); got != "" {
			t.Fatalf("the token outlived the failed start: %q", got)
		}
	})
}

// A server that dies is started again with a fresh token: the lease of the
// old process ended with it.
func TestRespawnRotatesTheAnswerToken(t *testing.T) {
	if !decisionChannelSupported {
		t.Skip("no private decision channel on this platform")
	}
	clearEnv(t, "ALMA_DAEMON")
	clearEnv(t, decisionFDEnv)
	old := fa6Restarts
	fa6Restarts = []time.Duration{100 * time.Millisecond}
	t.Cleanup(func() { fa6Restarts = old })
	resolveTo(t, fakeGoBundle(t))
	s, err := StartWith(context.Background(), Options{Port: freePort(t), Attach: true, DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Stop()
	first := s.DecisionAnswerToken()
	if len(first) != 26 {
		t.Fatalf("token %q", first)
	}
	pid1 := strings.TrimSpace(fa6Get(s.BaseURL, "/fa6/pid"))
	if pid1 == "" {
		t.Fatal("no pid")
	}
	if r := decisionReport(t, s.BaseURL, func(r fakeDecisionReport) bool { return r.Line != "" }); r.Line != string(decisionHandshakeLine(first)) {
		t.Fatalf("the first server read %q", r.Line)
	}

	fa6Get(s.BaseURL, "/fa6/exit")
	deadline := time.Now().Add(20 * time.Second)
	var second string
	for time.Now().Before(deadline) {
		if pid2 := strings.TrimSpace(fa6Get(s.BaseURL, "/fa6/pid")); pid2 != "" && pid2 != pid1 {
			if tok := s.DecisionAnswerToken(); len(tok) == 26 && tok != first {
				second = tok
				break
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	if second == "" {
		t.Fatalf("the token was not rotated (first %q, now %q)", first, s.DecisionAnswerToken())
	}
	decisionReport(t, s.BaseURL, func(r fakeDecisionReport) bool { return r.Line == string(decisionHandshakeLine(second)) })
	s.Stop()
	if got := s.DecisionAnswerToken(); got != "" {
		t.Fatalf("the token outlived Stop: %q", got)
	}
}

// A server this app only attached to is someone else's process: it is never
// given answer permission, and there is no token to take.
func TestAttachedServerHasNoToken(t *testing.T) {
	if !decisionChannelSupported {
		t.Skip("no private decision channel on this platform")
	}
	exe := fa6Fake(t)
	stubFa6Daemon(t, fa6DaemonController{supported: func() bool { return false }})
	port := freePort(t)
	fa6Stray(t, exe, port)
	s, err := StartWith(context.Background(), Options{Port: port, Attach: true, DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Stop()
	if s.Owned {
		t.Fatal("started a server instead of attaching to the one that answers")
	}
	if got := s.DecisionAnswerToken(); got != "" {
		t.Fatalf("an attached server got a token: %q", got)
	}
	// A Node server this app starts itself (no bundled Go server) gets none
	// either.
	clearEnv(t, "ALMA_DAEMON")
	clearEnv(t, decisionFDEnv)
	resolveTo(t, &Launch{Name: exe, Env: []string{"SIDECAR_FAKE_SERVER=1"}, Source: "ALMA_SERVER_CMD"})
	n, err := StartWith(context.Background(), Options{Port: freePort(t), DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer n.Stop()
	if got := n.DecisionAnswerToken(); got != "" {
		t.Fatalf("a server started from an overridden command got a token: %q", got)
	}
	// Nor is a decision descriptor in its environment.
	node := &Launch{Name: exe, GoServer: false}
	cmd := command(node, 23001, Options{})
	if lease, err := decisionChannel(cmd, node, Options{}); err != nil || lease != nil {
		t.Fatalf("a Node server got a lease (%v, %v)", lease, err)
	}
	if len(cmd.ExtraFiles) != 0 || envNames(cmd.Env, decisionFDEnv) {
		t.Fatalf("a Node server was given the decision pipe: %v %v", cmd.ExtraFiles, cmd.Env)
	}
}
