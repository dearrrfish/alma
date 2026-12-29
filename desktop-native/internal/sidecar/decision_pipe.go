package sidecar

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
)

// The private decision channel (docs/ask-human-design.md, 运行实例与权限).
//
// Only the person at this computer may answer an ask_human request, and only
// through the native app: the answer token is generated here, kept in this
// process's memory and nowhere else — not in an argument, an environment
// variable, a log line or the 0600 discovery file. A Go server this app starts
// itself is handed what it needs to verify an answer over a one-shot pipe it
// inherits (ExtraFiles, Linux and macOS): the write end carries one line — the
// token's SHA-256 as 64 lowercase hex digits and a newline — and then stays
// open for as long as answers are allowed. Closing it is the revocation: the
// server reads EOF when the app quits, stops the server, the server exits or
// the start failed.
//
// The pipe reaches exactly one process, the child this app forks, and only
// when that child is the bundled Go server: a Node server, an ALMA_SERVER_CMD
// override, a background daemon and a server that already answered all have a
// lifecycle this app does not own, so the lease could neither be handed to
// the right process nor end with it. Anything that cannot be told apart with
// certainty is refused (decisionDisabled); Windows is off until a private
// inherited handle is verified there.

// decisionFDEnv names the inherited pipe in the server's environment. Its
// value is the descriptor number and nothing else: no part of the token, in
// any form, ever travels through the environment.
const decisionFDEnv = "ALMA_DECISION_FD"

// decisionHandshakeLine is what the desktop writes into the pipe: the SHA-256
// of the answer token as 64 lowercase hex digits, then a newline (65 bytes).
// The server keeps the digest and compares it with the digest of the token an
// answer request presents, so the plaintext never leaves this process.
func decisionHandshakeLine(token string) []byte {
	sum := sha256.Sum256([]byte(token))
	line := make([]byte, 0, hex.EncodedLen(len(sum))+1)
	line = hex.AppendEncode(line, sum[:])
	return append(line, '\n')
}

// newAnswerToken returns a fresh answer token: crypto/rand's Text(), 128 bits
// of randomness in 26 base32 characters, and never empty.
func newAnswerToken() (string, error) {
	if t := rand.Text(); t != "" {
		return t, nil
	}
	return "", errors.New("decision: no answer token")
}

// decisionLease is this process's end of the private decision channel to one
// started server. The plaintext token lives in this struct and nowhere else,
// for the native decision controller to take by instance
// (Server.DecisionAnswerToken).
type decisionLease struct {
	mu     sync.Mutex
	token  string   // plaintext; "" once the lease ended
	read   *os.File // parent's copy of the child's read end, closed once it runs
	write  *os.File // the lease itself: closed to revoke
	closed bool
}

// Token is the plaintext answer token, or "" once the lease has ended.
func (l *decisionLease) Token() string {
	if l == nil {
		return ""
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.token
}

// started closes the parent's copy of the read end: the child holds it now,
// and keeping ours would only hold a descriptor open.
func (l *decisionLease) started() {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.read != nil {
		_ = l.read.Close()
		l.read = nil
	}
}

// send writes the handshake line and keeps the write end open as the lease. A
// write that fails (the child never took the pipe) ends the lease: the server
// cannot verify an answer, so it must not accept one.
func (l *decisionLease) send() error {
	if l == nil {
		return errors.New("decision: no private channel")
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed || l.write == nil {
		return errors.New("decision: private channel closed")
	}
	if _, err := l.write.Write(decisionHandshakeLine(l.token)); err != nil {
		l.closeLocked()
		return err
	}
	return nil
}

// Close ends the lease: the token is forgotten and the write end closed, so
// the server reads EOF and stops accepting answers. It is idempotent, and safe
// to call on a nil lease.
func (l *decisionLease) Close() {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.closeLocked()
}

func (l *decisionLease) closeLocked() {
	l.closed = true
	l.token = ""
	for _, f := range []*os.File{l.write, l.read} {
		if f != nil {
			_ = f.Close()
		}
	}
	l.write, l.read = nil, nil
}

// decisionChannel decides whether the server about to start may hold answer
// permission, and if so gives it the inherited pipe (decision_pipe_unix.go).
// A nil lease with no error means the channel does not apply here: the server
// starts as usual, without the ability to accept answers.
//
// It returns a nil lease when the platform has no private channel at all.
func decisionChannel(cmd *exec.Cmd, l *Launch, opts Options) (*decisionLease, error) {
	if why := decisionDisabled(l, opts); why != "" {
		return nil, nil
	}
	return decisionPipe(cmd)
}

// decisionDisabled says why the server about to start must not be given the
// private decision channel, or "" when it may. Everything it cannot tell
// apart with certainty is refused: this is a permission, and a wrong guess
// would hand answer rights to a process whose lifecycle the app does not own.
func decisionDisabled(l *Launch, opts Options) string {
	switch {
	case !decisionChannelSupported:
		return "no private channel on this platform"
	case l == nil:
		return "nothing to start"
	case !l.GoServer || l.GoMissing:
		// Node alone, a launcher script, or ALMA_SERVER_CMD: the server in
		// front of the decision service is not the one this app packaged.
		return "not the bundled Go server"
	case !l.Bundled:
		return "not the packaged server"
	case !inBundle(l.Name, l.BundleDir):
		return "the program is outside the app bundle"
	case isDaemonLaunch(l, opts):
		return "a background daemon"
	case envNames(os.Environ(), decisionFDEnv), envNames(l.Env, decisionFDEnv), envNames(opts.Env, decisionFDEnv):
		return "the environment already names " + decisionFDEnv
	}
	return ""
}

// inBundle reports whether the program name is inside the bundle directory:
// the packaged server and nothing else gets the pipe. Both sides are resolved
// first, so a symlink inside the bundle that points out of it — and a program
// that is not there at all — is refused. The bundle's own path may be reached
// through a symlink; the packaged Go server is BundleDir/go/alma-server
// (GoServerPath), which resolves inside the resolved bundle.
func inBundle(name, dir string) bool {
	if name == "" || dir == "" {
		return false
	}
	program, err := filepath.EvalSymlinks(name)
	if err != nil {
		return false
	}
	bundle, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return false
	}
	return strings.HasPrefix(program, bundle+string(filepath.Separator))
}

// isDaemonLaunch reports whether the child would run as a background daemon,
// which outlives the app and so cannot be held to a lease that ends with it.
func isDaemonLaunch(l *Launch, opts Options) bool {
	for _, a := range l.Args {
		if strings.TrimSpace(a) == "--daemon" {
			return true
		}
	}
	for _, env := range [][]string{l.Env, opts.Env} {
		for _, kv := range env {
			if k, v, ok := strings.Cut(kv, "="); ok && k == "ALMA_DAEMON" && truthyEnv(v) {
				return true
			}
		}
	}
	return truthyEnv(os.Getenv("ALMA_DAEMON"))
}

// truthyEnv matches the server's own reading of ALMA_DAEMON (server-go
// cmd/alma-server parseArgs): "1", "true" and "yes" start a daemon.
func truthyEnv(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes":
		return true
	}
	return false
}

// envNames reports whether env sets key.
func envNames(env []string, key string) bool {
	for _, kv := range env {
		if k, _, ok := strings.Cut(kv, "="); ok && k == key {
			return true
		}
	}
	return false
}

// decisionFD is the descriptor the child reads the handshake from:
// ExtraFiles[i] is 3+i in the child.
func decisionFD(extra int) string {
	return strconv.Itoa(3 + extra)
}
