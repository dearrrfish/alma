package sidecar

import "context"

// The Server's decision state and the methods that end it live here, not in
// sidecar.go: the server's own lifecycle file names them once (one field, one
// call in Stop) and stays as it was.

// decState is every decision channel one Server can hold: the daemon watch
// and its lease (decision_daemon.go), and the private pipe lease of a server
// this app started itself (decision_pipe.go). One field in Server holds all
// three, under s.mu like the rest of the running process.
type decState struct {
	cancel context.CancelFunc // the daemon watch, decision_daemon_linux.go
	daemon *daemonDecisionLease
	pipe   *decisionLease
}

// attachServer is the server StartWith returns when a backend already answers
// (fa6_claim.go). A daemon may hold answer permission for the app; a failed
// handshake never prevents ordinary backend use.
func attachServer(ctx context.Context, base string, port int, daemon bool) *Server {
	s := &Server{BaseURL: base, Port: port, Daemon: daemon, settled: true}
	s.AttachDaemonDecisions(ctx)
	return s
}

// stopDecisionsLocked ends every decision channel this server holds: the
// daemon watch is cancelled and its control connection closed, so the daemon
// drops the lease, and the private pipe lease is revoked when no process is
// left to stop (fa6Stop revokes it otherwise). s.mu is held.
func (s *Server) stopDecisionsLocked() {
	if s.decision.cancel != nil {
		s.decision.cancel()
	}
	if l := s.decision.daemon; l != nil {
		l.control.Close()
		s.decision.daemon = nil
	}
	if s.cmd == nil || s.cmd.Process == nil {
		s.revokeDecisionLocked()
	}
}

// DecisionAnswerToken is the plaintext answer token of the server this app
// started, for the native decision controller to answer ask_human requests as
// the person at this computer. It lives in memory only and is never written to
// disk, a command line, an environment variable or a log.
//
// It is empty whenever the private decision channel is not in use — a server
// this app attached to (another Alma, a daemon), a Node server, an
// ALMA_SERVER_CMD override, a platform without the channel — and once the
// lease has ended: stopped, exited, or failed to start.
func (s *Server) DecisionAnswerToken() string {
	s.mu.Lock()
	l := s.decision.pipe
	s.mu.Unlock()
	return l.Token()
}

// revokeDecisionLocked ends the private decision channel of the running
// server: the token is forgotten and the pipe closed, so the server stops
// accepting answers. s.mu is held.
func (s *Server) revokeDecisionLocked() {
	if s.decision.pipe != nil {
		s.decision.pipe.Close()
		s.decision.pipe = nil
	}
}
