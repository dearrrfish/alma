//go:build !linux

package sidecar

import "context"

func (*Server) AttachDaemonDecisions(context.Context) {}
