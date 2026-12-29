package sidecar

import (
	"context"
	"net"

	"github.com/yetone/alma/desktop-native/internal/api"
)

// DecisionAccess is an immutable snapshot. Comparing it fences reconnects,
// including a second lease from the very same daemon instance. Never unwrap a
// daemon credential into DecisionAnswerToken (the inherited pipe's TCP path).
type DecisionAccess struct {
	pipe  *decisionLease
	lease *daemonDecisionLease
}

func (s *Server) DecisionAccess() DecisionAccess {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopping {
		return DecisionAccess{}
	}
	if s.Owned && !s.Daemon {
		return DecisionAccess{pipe: s.decision.pipe}
	}
	if l := s.decision.daemon; l != nil && l.ctx.Err() == nil {
		return DecisionAccess{lease: l}
	}
	return DecisionAccess{}
}

func (a DecisionAccess) Client(base string) (*api.DecisionClient, error) {
	if l := a.lease; l != nil {
		if l.ctx.Err() != nil {
			return nil, api.ErrDecisionUnavailable
		}
		return api.NewDaemonDecisionClient(base, l.token, l.bound, l.dial)
	}
	return api.NewDecisionClient(base, a.pipe.Token())
}

type daemonDecisionLease struct {
	ctx     context.Context
	cancel  context.CancelFunc
	token   string
	bound   api.DecisionDiscovery
	dial    func(context.Context, string, string) (net.Conn, error)
	control net.Conn
}

func (s *Server) holdDecisionDaemon(l *daemonDecisionLease) {
	defer l.cancel()
	defer l.control.Close()
	s.mu.Lock()
	if s.stopping || l.ctx.Err() != nil || s.decision.daemon != nil {
		s.mu.Unlock()
		return
	}
	s.decision.daemon = l
	s.mu.Unlock()
	// A byte, EOF, or any other error ends this lease. Cancellation also
	// interrupts this read when the daemon keeps the channel open.
	stop := context.AfterFunc(l.ctx, func() { l.control.Close() })
	var b [1]byte
	_, _ = l.control.Read(b[:])
	stop()
	l.cancel()
	s.mu.Lock()
	if s.decision.daemon == l {
		s.decision.daemon = nil
	}
	s.mu.Unlock()
}
