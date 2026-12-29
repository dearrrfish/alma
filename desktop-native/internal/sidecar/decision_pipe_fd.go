//go:build linux || darwin

package sidecar

import (
	"os"
	"os/exec"
)

// decisionChannelSupported is true on Linux and macOS, the two systems the
// server reads the inherited pipe on (server-go internal/decision
// parent_unix.go). Windows is off until a private inherited handle is
// verified there; the browser build starts no server.
const decisionChannelSupported = true

// decisionPipe makes the anonymous pipe and attaches its read end to cmd: the
// child reads the handshake from descriptor 3 (ALMA_DECISION_FD) and never
// holds the write end, so the lease ends when this process closes it or dies.
func decisionPipe(cmd *exec.Cmd) (*decisionLease, error) {
	token, err := newAnswerToken()
	if err != nil {
		return nil, err
	}
	r, w, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	lease := &decisionLease{token: token, read: r, write: w}
	fd := decisionFD(len(cmd.ExtraFiles))
	cmd.ExtraFiles = append(cmd.ExtraFiles, r)
	cmd.Env = append(cmd.Env, decisionFDEnv+"="+fd)
	return lease, nil
}
