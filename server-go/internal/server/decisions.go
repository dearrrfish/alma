package server

import (
	"net/http"
	"strings"

	"github.com/yetone/alma/server-go/internal/decision"
	"github.com/yetone/alma/server-go/internal/httpx"
	"github.com/yetone/alma/server-go/internal/idempotent"
)

// DecisionGroup is the ALMA_GO_ROUTES group the ask_human decision service
// lives under: switching it off leaves the capability off entirely, and
// nothing of it is proxied to Node instead.
const DecisionGroup = "decisions"

// decisionEnv is what the app that started this server hands it to reach
// the desktop's private pipe, and the path a test isolates discovery to.
// Neither may reach Node: the desktop's answer capability is not the
// agent's, and a child that inherits the variable would hold the pipe open.
var decisionEnv = []string{"ALMA_DECISION_FD", "ALMA_DECISION_DISCOVERY_FILE"}

// decisionChildEnv drops the decision handshake from the Node child's
// environment.
func decisionChildEnv(env []string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		drop := false
		for _, key := range decisionEnv {
			if strings.HasPrefix(kv, key+"=") {
				drop = true
				break
			}
		}
		if !drop {
			out = append(out, kv)
		}
	}
	return out
}

// decisionOffMessage is the refusal of a decision path while no service is
// mounted. It says the capability is off here rather than pretending the
// route does not exist, so an adapter stops instead of waiting on Node.
const decisionOffMessage = "The ask-human decision service is not running on this server"

// decisionKeyMessage refuses an idempotency key on a decision path: the
// replay layer would answer a retry with the first run's answer, and a
// decision's caller must never be handed a cached reply.
const decisionKeyMessage = "Decision requests cannot carry " + idempotent.Header + ": an answer is never replayed"

// serveDecisions answers the ask_human decision paths itself and reports
// whether it did.
//
// It runs after the Origin Guard, which keeps web pages out, and before the
// idempotent replay layer: a decision waits minutes and needs the caller's
// own context and the listener's writer, both of which that layer takes
// away (it replays from a recorder that hides the writer a long wait has to
// clear its deadline on, and it runs the first call with
// context.WithoutCancel). A keyed request is refused here rather than
// served once and replayed.
//
// A decision path is never proxied to Node. When no service is mounted — a
// disabled group, no active lease, no private pipe from
// the app that started this server, or a platform without the handshake —
// the request is refused with that reason.
func (s *Server) serveDecisions(w http.ResponseWriter, r *http.Request) bool {
	if !decision.IsPath(r.URL.Path) {
		return false
	}
	if len(r.Header.Values(idempotent.Header)) != 0 {
		httpx.Error(w, r, http.StatusBadRequest, decisionKeyMessage)
		return true
	}
	if s.Decisions == nil {
		httpx.Error(w, r, http.StatusServiceUnavailable, decisionOffMessage)
		return true
	}
	s.Decisions.ServeHTTP(w, r)
	return true
}
