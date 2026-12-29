#!/bin/sh
# Negative and positive checks for wiring.go: the checker passes on this tree,
# and it fails when a call is deleted, moved to the wrong side of another, or
# when upstream adds a symbol whose wiring is then required.
#
# The fixtures are copies of the files the rules read, taken into a scratch
# directory under this one and removed on exit, so the checkout is never
# touched. Mutations are anchored on code text, never on line numbers. The
# conditional Seal step is checked on a fixture written here instead of on the
# checkout, so those checks read the same once upstream declares and calls Seal.
#
#   sh scripts/ask-human/upstream/test_wiring.sh
#
# Needs sh, go and python3 (python3 only rewrites the copies).
set -eu
here=$(CDPATH= cd -- "$(dirname "$0")" && pwd -P)
ask=$(CDPATH= cd -- "$here/.." && pwd -P)
repo=$(CDPATH= cd -- "$ask/../.." && pwd -P)
tmp=$(mktemp -d "$here/.wiring-test-XXXXXX")
trap 'rm -rf -- "$tmp"' EXIT
trap 'exit 1' HUP INT TERM

go_bin() {
    if [ -n "${ALMA_VERIFY_GO:-}" ]; then
        printf '%s\n' "$ALMA_VERIFY_GO"
        return 0
    fi
    if command -v go >/dev/null 2>&1; then
        command -v go
        return 0
    fi
    for candidate in /nix/store/*-go-1.27.3/bin/go; do
        if [ -x "$candidate" ]; then
            printf '%s\n' "$candidate"
            return 0
        fi
    done
    return 1
}

go=$(go_bin) || { echo 'test_wiring: 找不到 go（可用 ALMA_VERIFY_GO 指定）' >&2; exit 2; }
[ -x "$go" ] || { echo "test_wiring: go 不可执行：$go" >&2; exit 2; }

failed=0
ok() { printf 'PASS %s\n' "$1"; }
bad() { printf 'FAIL %s\n' "$1" >&2; failed=1; }

# The checker is built once and run as a binary: `go run` reports every
# non-zero exit as 1, which would hide the difference between a broken rule
# (1) and an unreadable tree (2).
( cd "$repo" && CGO_ENABLED=0 "$go" build -o "$tmp/wiring" "$here/wiring.go" ) || {
    echo 'test_wiring: 编译 wiring.go 失败' >&2
    exit 2
}

# run_check <root> <out>: run the checker, print its exit code.
run_check() {
    _code=0
    "$tmp/wiring" -root "$1" >"$2" 2>&1 || _code=$?
    printf '%s' "$_code"
}

expect_text() {
    if grep -Fq -- "$2" "$3"; then ok "$1"; else bad "$1 (missing '$2')"; fi
}

expect_no_text() {
    if grep -Fq -- "$2" "$3"; then bad "$1 (found '$2')"; else ok "$1"; fi
}

# --- the real tree --------------------------------------------------------

code=$(run_check "$repo" "$tmp/real")
if [ "$code" = 0 ]; then ok 'the check passes on this tree'; else
    bad "the check passes on this tree (exit $code)"
    cat "$tmp/real" >&2
fi
expect_text 'every rule is reported' 'wiring: 20 条规则，0 条失败' "$tmp/real"

# --- a copy of the files the rules read -----------------------------------

copy="$tmp/tree"
for path in \
    server-go/internal/server/server.go \
    server-go/internal/server/decisions.go \
    server-go/internal/originguard/originguard.go \
    server-go/internal/teamhost/listener.go \
    server-go/internal/mobilerelay/responder.go \
    server-go/internal/mcpclient/bridge.go \
    server-go/internal/mcpclient/rpc.go \
    desktop-native/internal/sidecar/sidecar.go \
    desktop-native/internal/sidecar/decision_server.go \
    desktop-native/internal/app/qw_qc.go \
    desktop-native/internal/app/qw_a3.go \
    desktop-native/internal/app/decision_quickchat.go \
    desktop-native/internal/app/decision_window.go
do
    mkdir -p "$copy/$(dirname "$path")"
    cp "$repo/$path" "$copy/$path"
done

code=$(run_check "$copy" "$tmp/copy")
if [ "$code" = 0 ]; then ok 'the copy of the checked files passes too'; else
    bad "the copy of the checked files passes too (exit $code)"
    cat "$tmp/copy" >&2
fi

# mutate <file> <mode>: rewrite one copy. Anchored on the code text.
mutate() {
    python3 - "$1" "$2" <<'PY'
import re, sys

path, mode = sys.argv[1], sys.argv[2]
text = open(path, encoding='utf-8').read()

DECISIONS = re.compile(
    r'\tif s\.serveDecisions\(w, r\) \{\n\t\treturn[^\n]*\n\t\}\n')
REPLAY = re.compile(
    r'\tif idempotent\.Applies\(r\) && !internalPrefix\.MatchString\(r\.URL\.Path\) \{\n'
    r'\t\tidempotent\.Default\.Serve\(w, r, http\.HandlerFunc\(s\.serve\)\)\n'
    r'\t\treturn\n\t\}\n')

if mode == 'delete-decisions':
    out, n = DECISIONS.subn('', text, count=1)
elif mode == 'reorder-decisions':
    mine, replay = DECISIONS.search(text), REPLAY.search(text)
    assert mine and replay, 'anchors not found'
    out = text[:mine.start()] + replay.group(0) + mine.group(0) + text[replay.end():]
elif mode == 'add-seal-decl':
    out = text + '\nfunc Seal(w http.ResponseWriter, r *http.Request) bool { return false }\n'
elif mode == 'wire-seal':
    anchor = '\tif s.serveDecisions(w, r) {\n'
    assert anchor in text, 'anchor not found'
    out = text.replace(anchor, '\tif originguard.Seal(w, r) {\n\t\treturn\n\t}\n' + anchor, 1)
elif mode == 'wire-seal-first':
    anchor = '\tif originguard.Refuse(w, r) {\n'
    assert anchor in text, 'anchor not found'
    out = text.replace(anchor, '\tif originguard.Seal(w, r) {\n\t\treturn\n\t}\n' + anchor, 1)
elif mode == 'delete-decision-call':
    anchor = '\t\tcallCtx := ctx\n\t\tif m.isDecisionCall(serverName, toolName) {\n\t\t\tcallCtx = r.Context()\n\t\t}\n'
    assert anchor in text, 'anchor not found'
    out = text.replace(anchor, '', 1)
elif mode == 'delete-revoke':
    anchor = '\t\ts.revokeDecisionLocked()\n'
    assert anchor in text, 'anchor not found'
    out = text.replace(anchor, '', 1)
elif mode == 'delete-stop-decisions':
    anchor = '\ts.stopDecisionsLocked() // decision_server.go\n'
    assert anchor in text, 'anchor not found'
    out = text.replace(anchor, '', 1)
elif mode == 'delete-attach':
    out = text.replace('return attachServer(ctx, base, port, isDaemon), nil', 'return nil, nil', 1)
elif mode == 'delete-daemon-decisions':
    out = text.replace('s.AttachDaemonDecisions(ctx)', '', 1)
elif mode.startswith('drop-call-'):
    call = mode[len('drop-call-'):]
    anchor = '.' + call + '('
    assert anchor in text, 'anchor not found'
    out = text.replace(anchor, '.removed(', 1)
else:
    raise SystemExit('unknown mode: ' + mode)

assert out != text, 'mutation changed nothing'
open(path, 'w', encoding='utf-8').write(out)
PY
}

# --- deletion: the decision service drops out of ServeHTTP ----------------

mutate "$copy/server-go/internal/server/server.go" delete-decisions
code=$(run_check "$copy" "$tmp/delete")
if [ "$code" = 1 ]; then ok 'a deleted serveDecisions call is caught'; else
    bad "a deleted serveDecisions call is caught (exit $code)"
fi
expect_text 'the failure names the missing call' '缺少调用：*.serveDecisions' "$tmp/delete"
expect_text 'the failure names the rule' 'FAIL serve-http-order' "$tmp/delete"
expect_text 'the other rules still pass' 'PASS decision-key-refusal' "$tmp/delete"
cp "$repo/server-go/internal/server/server.go" "$copy/server-go/internal/server/server.go"

# --- wrong order: the replay layer moves ahead of the decisions ----------

mutate "$copy/server-go/internal/server/server.go" reorder-decisions
code=$(run_check "$copy" "$tmp/reorder")
if [ "$code" = 1 ]; then ok 'a replay layer moved before serveDecisions is caught'; else
    bad "a replay layer moved before serveDecisions is caught (exit $code)"
fi
expect_text 'the failure says it is an order problem' '次序错' "$tmp/reorder"
expect_text 'the order failure names serveDecisions' '*.serveDecisions' "$tmp/reorder"
cp "$repo/server-go/internal/server/server.go" "$copy/server-go/internal/server/server.go"

# --- the conditional Seal step, on a fixture of its own -------------------

# `originguard.Seal` is absent from the baseline and a later upstream adds it,
# so these checks never read the checkout: they run the serve-http-order rule
# alone on a fixture written here. The fixture carries the same call order and
# neither a Seal declaration nor a Seal call, so every answer below reads the
# same before and after upstream declares and calls Seal.
seal="$tmp/seal-fixture"
write_seal_fixture() {
    rm -rf -- "$seal"
    mkdir -p "$seal/server-go/internal/server" "$seal/server-go/internal/originguard"
    cat > "$seal/server-go/internal/originguard/originguard.go" <<'EOF'
package originguard

func Refuse(w http.ResponseWriter, r *http.Request) bool { return false }
EOF
    cat > "$seal/server-go/internal/server/server.go" <<'EOF'
package server

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if originguard.Refuse(w, r) {
		return
	}
	if s.serveDecisions(w, r) {
		return
	}
	if idempotent.Applies(r) && !internalPrefix.MatchString(r.URL.Path) {
		idempotent.Default.Serve(w, r, http.HandlerFunc(s.serve))
		return
	}
	s.serve(w, r)
}
EOF
}

run_rule() {  # run_rule <root> <out>: run the one rule, print its exit code
    _code=0
    "$tmp/wiring" -root "$1" -rule serve-http-order >"$2" 2>&1 || _code=$?
    printf '%s' "$_code"
}

write_seal_fixture
code=$(run_rule "$seal" "$tmp/seal-dormant-out")
if [ "$code" = 0 ]; then ok 'the fixture passes without a Seal declaration'; else
    bad "the fixture passes without a Seal declaration (exit $code)"
    cat "$tmp/seal-dormant-out" >&2
fi
expect_text 'the dormant Seal step says why it is not required' \
'note serve-http-order: Seal 未声明' "$tmp/seal-dormant-out"
expect_text 'one rule can be run on its own' 'wiring: 1 条规则，0 条失败' "$tmp/seal-dormant-out"

write_seal_fixture
mutate "$seal/server-go/internal/originguard/originguard.go" add-seal-decl
code=$(run_rule "$seal" "$tmp/seal-missing")
if [ "$code" = 1 ]; then ok 'a declared Seal makes its call required'; else
    bad "a declared Seal makes its call required (exit $code)"
fi
expect_text 'the newly required call is named' '缺少调用：originguard.Seal' "$tmp/seal-missing"
expect_no_text 'the Seal step is no longer dormant' 'note serve-http-order' "$tmp/seal-missing"

write_seal_fixture
mutate "$seal/server-go/internal/originguard/originguard.go" add-seal-decl
mutate "$seal/server-go/internal/server/server.go" wire-seal
code=$(run_rule "$seal" "$tmp/seal-wired")
if [ "$code" = 0 ]; then ok 'wiring Seal after Refuse satisfies the rule'; else
    bad "wiring Seal after Refuse satisfies the rule (exit $code)"
    cat "$tmp/seal-wired" >&2
fi

write_seal_fixture
mutate "$seal/server-go/internal/originguard/originguard.go" add-seal-decl
mutate "$seal/server-go/internal/server/server.go" wire-seal-first
code=$(run_rule "$seal" "$tmp/seal-early")
if [ "$code" = 1 ]; then ok 'a Seal call ahead of Refuse is an order failure'; else
    bad "a Seal call ahead of Refuse is an order failure (exit $code)"
fi
expect_text 'the early Seal call is reported as an order problem' '次序错' "$tmp/seal-early"
expect_text 'the order failure names the step it must follow' \
'originguard.Seal 必须排在 originguard.Refuse 之后' "$tmp/seal-early"

# --- deletion in two other areas -----------------------------------------

mutate "$copy/server-go/internal/mcpclient/bridge.go" delete-decision-call
code=$(run_check "$copy" "$tmp/mcp")
if [ "$code" = 1 ]; then ok 'a deleted decision cancellation branch is caught'; else
    bad "a deleted decision cancellation branch is caught (exit $code)"
fi
expect_text 'the MCP failure names the missing call' '缺少调用：*.isDecisionCall' "$tmp/mcp"
cp "$repo/server-go/internal/mcpclient/bridge.go" "$copy/server-go/internal/mcpclient/bridge.go"

mutate "$copy/desktop-native/internal/sidecar/decision_server.go" delete-revoke
code=$(run_check "$copy" "$tmp/sidecar")
if [ "$code" = 1 ]; then ok 'a deleted decision-token revocation is caught'; else
    bad "a deleted decision-token revocation is caught (exit $code)"
fi
expect_text 'the sidecar failure names the missing call' '缺少调用：*.revokeDecisionLocked' "$tmp/sidecar"
expect_text 'the failure names the cleanup rule' 'FAIL sidecar-decision-stop' "$tmp/sidecar"
expect_text 'the stop rule still passes' 'PASS sidecar-stop' "$tmp/sidecar"
cp "$repo/desktop-native/internal/sidecar/decision_server.go" "$copy/desktop-native/internal/sidecar/decision_server.go"

mutate "$copy/desktop-native/internal/sidecar/sidecar.go" delete-stop-decisions
code=$(run_check "$copy" "$tmp/sidecar-stop")
if [ "$code" = 1 ]; then ok 'a Stop that no longer ends the decisions is caught'; else
    bad "a Stop that no longer ends the decisions is caught (exit $code)"
fi
expect_text 'the Stop failure names the missing call' '缺少调用：*.stopDecisionsLocked' "$tmp/sidecar-stop"
expect_text 'the Stop failure names the rule' 'FAIL sidecar-stop' "$tmp/sidecar-stop"
cp "$repo/desktop-native/internal/sidecar/sidecar.go" "$copy/desktop-native/internal/sidecar/sidecar.go"

check_attach_edge() {
    path=desktop-native/internal/sidecar/$1.go
    mutate "$copy/$path" "$2"
    code=$(run_check "$copy" "$tmp/attach")
    if [ "$code" = 1 ]; then ok "a missing $3 is caught"; else
        bad "a missing $3 is caught (exit $code)"
    fi
    expect_text "the failure names $3" "缺少调用：$3" "$tmp/attach"
    expect_text "the failure names $4" "FAIL $4" "$tmp/attach"
    cp "$repo/$path" "$copy/$path"
}
check_attach_edge sidecar delete-attach attachServer sidecar-start
check_attach_edge decision_server delete-daemon-decisions '*.AttachDaemonDecisions' sidecar-decision-attach

# Break one Quick Chat edge at a time and verify the exact failing rule.
check_panel_edge() {
    path=desktop-native/internal/app/$1.go
    mutate "$copy/$path" "drop-call-$2"
    code=$(run_check "$copy" "$tmp/panel")
    if [ "$code" = 1 ]; then ok "a missing $2 is caught"; else
        bad "a missing $2 is caught (exit $code)"
    fi
    expect_text "the failure names $2" "缺少调用：*.$2" "$tmp/panel"
    expect_text "the failure names quickchat-$3" "FAIL quickchat-$3" "$tmp/panel"
    cp "$repo/$path" "$copy/$path"
}
check_panel_edge qw_qc decisionManual toggle
check_panel_edge qw_a3 decisionManual show
check_panel_edge qw_qc qwQcCreateHidden create
check_panel_edge decision_quickchat panelCallback capture
check_panel_edge decision_window qwQcCreateHidden decision
check_panel_edge qw_qc decisionClosing close
check_panel_edge decision_quickchat dismissDecision blur

# --- bad usage ------------------------------------------------------------

code=0
"$tmp/wiring" -root "$tmp/nowhere" >"$tmp/bad" 2>&1 || code=$?
if [ "$code" = 2 ]; then ok 'a missing tree is a read error, not a failed rule'; else
    bad "a missing tree is a read error, not a failed rule (exit $code)"
fi

if [ "$failed" -eq 0 ]; then
    echo 'wiring checks passed'
else
    echo 'wiring checks FAILED' >&2
    exit 1
fi
