package sidecar

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"time"

	"golang.org/x/sys/unix"

	"github.com/yetone/alma/desktop-native/internal/api"
)

func decisionAddress(port int) string {
	return fmt.Sprintf("@alma.decisions.v1.%d.%d", os.Geteuid(), port)
}

// AttachDaemonDecisions is also used for the live settings handoff. A
// failed handshake must never prevent ordinary backend use.
func (s *Server) AttachDaemonDecisions(ctx context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.Daemon || s.Owned || s.stopping || s.decision.cancel != nil || ctx == nil || ctx.Err() != nil {
		return
	}
	if os.Getenv("ALMA_SERVER_CMD") != "" || s.Port < 1 || s.Port > 65535 || s.BaseURL != "http://127.0.0.1:"+strconv.Itoa(s.Port) {
		return
	}
	ctx, s.decision.cancel = context.WithCancel(ctx)
	go s.watchDecisionDaemon(ctx)
}

func (s *Server) watchDecisionDaemon(ctx context.Context) {
	for ctx.Err() == nil {
		l := acquireDecisionDaemon(ctx, s.BaseURL, s.Port)
		if l != nil {
			s.holdDecisionDaemon(l)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
}

func acquireDecisionDaemon(ctx context.Context, base string, port int) *daemonDecisionLease {
	// The daemon publishes discovery only after accepting our digest.
	attempt, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	control, peer, err := dialDecisionPeer(attempt, decisionAddress(port), 0)
	if err != nil {
		return nil
	}
	lease := handshakeDecisionDaemon(ctx, attempt, base, control, peer)
	if lease == nil {
		control.Close()
		peer.Close()
	}
	return lease
}

// The deadline covers only negotiation. The original pidfd remains open for
// the whole lease so even reuse of the same PID cannot authorize a new dial.
func handshakeDecisionDaemon(parent, attempt context.Context, base string, control *net.UnixConn, peer *decisionPeer) *daemonDecisionLease {
	stop := context.AfterFunc(attempt, func() { control.Close() })
	defer stop()
	token, err := newAnswerToken()
	if err != nil {
		return nil
	}
	line := decisionHandshakeLine(token)
	if n, err := control.Write(line); err != nil || n != len(line) {
		return nil
	}
	var reply [29]byte
	if _, err := io.ReadFull(control, reply[:]); err != nil {
		return nil
	}
	d, err := api.ReadDecisionDiscovery(base)
	if err != nil || !d.Daemon || d.PID != peer.pid || !bytes.Equal(reply[:], []byte(d.Instance+"\n")) || !decisionPeerLive(peer) || !decisionControlIdle(control) || !stop() || attempt.Err() != nil {
		return nil
	}
	ctx, cancel := context.WithCancel(parent)
	l := &daemonDecisionLease{ctx: ctx, cancel: cancel, control: control, bound: d, token: token}
	l.dial = func(request context.Context, network, address string) (net.Conn, error) {
		if network != "tcp" || "http://"+address != base || ctx.Err() != nil || !decisionPeerLive(peer) {
			return nil, api.ErrDecisionUnavailable
		}
		dialCtx, stopDial := context.WithCancel(request)
		defer stopDial()
		unlink := context.AfterFunc(ctx, stopDial)
		defer unlink()
		conn, httpPeer, err := dialDecisionPeer(dialCtx, decisionAddress(d.Port)+".http", d.PID)
		if err != nil {
			return nil, api.ErrDecisionUnavailable
		}
		defer httpPeer.Close()
		current, err := api.ReadDecisionDiscovery(base)
		if err != nil || current != d || ctx.Err() != nil || !decisionPeerLive(peer) || !decisionPeerLive(httpPeer) || !decisionControlIdle(control) {
			conn.Close()
			return nil, api.ErrDecisionUnavailable
		}
		// net/http detaches the dial context. Tie upgraded WebSockets and
		// in-flight HTTP connections directly to the lease as well.
		return &decisionConn{Conn: conn, stop: context.AfterFunc(ctx, func() { conn.Close() })}, nil
	}
	go func() {
		defer peer.Close()
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				current, err := api.ReadDecisionDiscovery(base)
				if err != nil || current != d || !decisionPeerLive(peer) {
					cancel()
					return
				}
			}
		}
	}()
	return l
}

// Fail closed if EOF or unexpected data is already queued while a new
// request races the control reader.
func decisionControlIdle(c *net.UnixConn) bool {
	raw, err := c.SyscallConn()
	if err != nil {
		return false
	}
	idle := false
	err = raw.Control(func(fd uintptr) {
		idle = decisionIdle(int(fd), unix.POLLIN|unix.POLLRDHUP, unix.Poll)
	})
	return err == nil && idle
}

type decisionConn struct {
	net.Conn
	stop func() bool
}

func (c *decisionConn) Close() error {
	c.stop()
	return c.Conn.Close()
}
