//go:build !linux && !darwin

package sidecar

import "os/exec"

// decisionChannelSupported is false here: the server reads the private
// decision pipe on Linux and macOS only, Windows hands a child an inherited
// handle by a different mechanism that is not verified yet, and the browser
// build starts no server at all. The decision channel stays off, so no server
// is ever given answer permission it cannot be held to.
const decisionChannelSupported = false

// decisionPipe is never reached: decisionDisabled refuses every launch when
// decisionChannelSupported is false.
func decisionPipe(*exec.Cmd) (*decisionLease, error) {
	return nil, nil
}
