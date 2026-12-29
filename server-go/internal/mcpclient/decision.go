package mcpclient

import (
	"context"
	"path/filepath"

	"github.com/yetone/alma/server-go/internal/jsonx"
)

// The local decision Adapter is the one MCP server a call carries its Alma
// thread to (docs/ask-human-design.md, "调用链、时限与限额"): its ask_human
// gets params._meta.thread_id and, unlike every other call, the caller's
// abort. Everything else — a server only named alma-ask-human, a remote
// server, another tool on the Adapter — keeps the plain tools/call, so a
// thread id never leaves for a third-party service.
const (
	decisionAdapterName = "alma-ask-human"
	decisionToolName    = "ask_human"
)

// isDecisionAdapter reports whether name/cfg register the local decision
// Adapter: the registration name, and a stdio command that is an absolute
// path whose basename is alma-ask-human. A renamed registration, a relative
// or different command, or a config that also carries remote fields (url, a
// transport, a remote type) is not it, whatever it is called.
func isDecisionAdapter(name string, cfg *jsonx.Object) bool {
	if name != decisionAdapterName {
		return false
	}
	cmd, ok := cfg.Val("command").(string)
	if !ok || cmd == "" {
		return false
	}
	if !filepath.IsAbs(cmd) || filepath.Base(cmd) != decisionAdapterName {
		return false
	}
	// Mixed or remote configs are refused outright: the thread id goes to a
	// local stdio process, never to a URL and never when the transport is in
	// doubt.
	if cfg.Has("url") {
		return false
	}
	for _, key := range []string{"type", "transport"} {
		if cfg.Has(key) && cfg.Val(key) != "stdio" {
			return false
		}
	}
	return true
}

// isDecisionCall reports whether (serverName, toolName) is the local decision
// Adapter's ask_human: the one call whose cancellation reaches the Adapter.
func (m *Manager) isDecisionCall(serverName, toolName string) bool {
	if toolName != decisionToolName {
		return false
	}
	sv := m.get(serverName)
	return sv != nil && sv.decision
}

// setDecisionThread adds _meta.thread_id to a decision call's params, when
// the turn named a thread. An unknown thread is left out: the Adapter then
// shows a label only, never a guessed source.
func setDecisionThread(p *jsonx.Object, threadID string) {
	if threadID == "" {
		return
	}
	meta := jsonx.NewObject()
	meta.Set("thread_id", threadID)
	p.Set("_meta", meta)
}

type threadKey struct{}

// WithThreadID is ctx naming the Alma thread a decision call comes from: the
// real ThreadID of the Go turn (turns/mcp.go), not the session id the turn's
// model calls carry, which Node may synthesize. Only the decision Adapter's
// ask_human reads it (CallTool).
func WithThreadID(ctx context.Context, threadID string) context.Context {
	if threadID == "" {
		return ctx
	}
	return context.WithValue(ctx, threadKey{}, threadID)
}

// ThreadIDFrom is the thread WithThreadID named ("" for none).
func ThreadIDFrom(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	s, _ := ctx.Value(threadKey{}).(string)
	return s
}
