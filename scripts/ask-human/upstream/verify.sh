#!/bin/sh
# One entry point for the ask_human verification steps. It runs the existing
# scripts and test suites and nothing else: no install, no service activation,
# no paid model call and no operation on the daily Alma instance. Temporary
# copies live inside this directory and are removed on exit.
#
#   sh scripts/ask-human/upstream/verify.sh quick
#   sh scripts/ask-human/upstream/verify.sh full
#   sh scripts/ask-human/upstream/verify.sh full --candidate /nix/store/...-alma-relay-only-<v>
#   sh scripts/ask-human/upstream/verify.sh release --candidate /nix/store/...-alma-relay-only-<v>
#   sh scripts/ask-human/upstream/verify.sh <mode> --plan    # print the steps, run none
#
# Modes:
#   quick    version rules, decision translations, upstream preflight, same-release typecheck delta, the Go
#            decision suites (decision, decisionmcp, the server/relay/MCP/turns
#            decision tests, the decision contract, the desktop decision tests,
#            ordinary Quick Chat focus and sandboxed Quick Chat E2E),
#            the AST wiring check with its own negative tests, and the Node MCP
#            Vitest suite
#   full     quick plus the isolated P5 concurrency run, the P6 daemon round and
#            the P7 X11 and Wayland GUI rounds, each in its own namespace and
#            temp dir. The two Wayland rounds need a relay-only candidate: run
#            without --candidate they are skipped, and a skip is not a pass.
#   release  full against an explicit candidate: the candidate identity check
#            runs first, every GUI round then uses that package, and the items
#            no script can automate stay listed as pending.
#
# Toolchain:
#   go     `go` from PATH, else /nix/store/*-go-1.27.3/bin/go; ALMA_VERIFY_GO
#          pins an explicit binary. The Go steps use CGO_ENABLED=0 unless the
#          environment sets it, so quick needs no C compiler. A module that
#          refuses -mod=readonly is retried with -mod=mod in a copy under this
#          directory, so the checkout's go.mod and go.sum are never rewritten.
#   node   `node` and `pnpm`. A checkout without node_modules is not installed
#          into: the Node suite runs in a copy with an offline pnpm install.
#
# Exit codes:
#   0  every automated step of the mode passed
#   1  a step failed
#   2  bad usage
#   3  incomplete: a step was skipped, or manual verification is still pending.
#      A skip is never reported as a pass.
set -eu
here=$(CDPATH= cd -- "$(dirname "$0")" && pwd -P)
ask=$(CDPATH= cd -- "$here/.." && pwd -P)
repo=$(CDPATH= cd -- "$ask/../.." && pwd -P)
. "$ask/version.sh"

usage() {
    cat <<'EOF'
usage: verify.sh quick|full|release [--candidate PATH] [--plan]

  quick      version rules, decision translations, upstream preflight, typecheck delta, Go decision suites, Node MCP Vitest
  full       quick plus isolated concurrency, daemon, X11 and Wayland rounds
  release    full against an explicit candidate, plus the pending manual items
  --candidate  relay-only candidate store path; required for release and
               accepted by full, where the Wayland rounds need it
  --plan     print the steps of the mode and exit, running nothing
EOF
}

mode=
candidate=
plan=0
while [ $# -gt 0 ]; do
    case "$1" in
        quick|full|release) mode=$1 ;;
        --candidate)
            shift
            [ $# -gt 0 ] || { echo '--candidate needs a store path' >&2; exit 2; }
            candidate=$1
            ;;
        --candidate=*) candidate=${1#--candidate=} ;;
        --plan) plan=1 ;;
        -h|--help) usage; exit 0 ;;
        *) echo "unknown argument: $1" >&2; usage >&2; exit 2 ;;
    esac
    shift
done
[ -n "$mode" ] || { usage >&2; exit 2; }
if [ "$mode" = release ]; then
    [ -n "$candidate" ] || { echo 'release requires --candidate <relay-only store path>' >&2; exit 2; }
elif [ "$mode" = quick ]; then
    [ -z "$candidate" ] || { echo '--candidate is only for full and release' >&2; exit 2; }
fi

cgo=${CGO_ENABLED:-0}

# Print the Go binary to use: an explicit ALMA_VERIFY_GO, else `go` from PATH,
# else the Nix 1.27.3 toolchain desktop-native's go.mod requires.
go_bin() {
    if [ -n "${ALMA_VERIFY_GO:-}" ]; then
        printf '%s\n' "$ALMA_VERIFY_GO"
        return 0
    fi
    if command -v go >/dev/null 2>&1; then
        command -v go
        return 0
    fi
    for _candidate in /nix/store/*-go-1.27.3/bin/go; do
        if [ -x "$_candidate" ]; then
            printf '%s\n' "$_candidate"
            return 0
        fi
    done
    return 1
}

# daemon-linux.sh and concurrent.py call `go` by name, so put the resolved
# toolchain on PATH as well.
_go=$(go_bin || true)
if [ -n "$_go" ] && [ -x "$_go" ]; then
    _go_dir=$(dirname "$_go")
    case ":$PATH:" in
        *":$_go_dir:"*) ;;
        *) PATH="$_go_dir:$PATH" ;;
    esac
    export PATH
fi

passed=0 review=0 skipped=0 failed=0 manual=0
p5_dir=
work=
go_tmp=
cleanup() {
    [ -z "$go_tmp" ] || rm -rf -- "$go_tmp"
    [ -z "$work" ] || rm -rf -- "$work"
    [ -z "$p5_dir" ] || rm -rf -- "$p5_dir"
}
trap cleanup EXIT
trap 'exit 1' HUP INT TERM

# work_dir: a scratch directory inside this directory, created on first use so
# a plan or a run with nothing to copy leaves no directory behind.
work_dir() {
    if [ -z "$work" ]; then
        work=$(mktemp -d "$here/.verify-work-XXXXXX")
    fi
}

have_tool() {
    case "$1" in
        # An explicit ALMA_VERIFY_GO decides which Go runs, whatever it is named.
        go) _resolved=$(go_bin 2>/dev/null || true)
            [ -n "$_resolved" ] && [ -x "$_resolved" ] ;;
        # A relay-only candidate is a requirement of the Wayland rounds, not a
        # program on PATH; name it here so the skip says what is missing.
        candidate) [ -n "$candidate" ] ;;
        *) command -v "$1" >/dev/null 2>&1 ;;
    esac
}

missing_tools() {  # print the tools of $1 that are not available
    _missing=
    for _tool in $1; do
        have_tool "$_tool" || _missing="$_missing $_tool"
    done
    printf '%s' "$_missing"
}

# step <name> <tools> <command...>: run one verification step.
step() {
    _name=$1; _tools=$2; shift 2
    if [ "$plan" -eq 1 ]; then printf '%s\t%s\n' "$_name" "$*"; return 0; fi
    _missing=$(missing_tools "$_tools")
    if [ -n "$_missing" ]; then
        printf 'SKIP %s (missing:%s) — not verified\n' "$_name" "$_missing"
        skipped=$((skipped + 1))
        return 0
    fi
    printf 'RUN  %s\n' "$_name"
    if "$@"; then
        printf 'PASS %s\n' "$_name"
        passed=$((passed + 1))
    else
        printf 'FAIL %s\n' "$_name"
        failed=$((failed + 1))
    fi
}

# review_step <name> <tools> <command...>: a step whose exit 1 asks a human to
# look at the report it printed; any other non-zero status is a failure.
review_step() {
    _name=$1; _tools=$2; shift 2
    if [ "$plan" -eq 1 ]; then printf '%s\t%s\n' "$_name" "$*"; return 0; fi
    _missing=$(missing_tools "$_tools")
    if [ -n "$_missing" ]; then
        printf 'SKIP %s (missing:%s) — not verified\n' "$_name" "$_missing"
        skipped=$((skipped + 1))
        return 0
    fi
    printf 'RUN  %s\n' "$_name"
    _status=0
    "$@" || _status=$?
    case "$_status" in
        0) printf 'PASS %s\n' "$_name"; passed=$((passed + 1)) ;;
        1) printf 'REVIEW %s (predicted conflicts or sensitive changes: a human decides)\n' "$_name"
           review=$((review + 1)) ;;
        *) printf 'FAIL %s (exit %s)\n' "$_name" "$_status"; failed=$((failed + 1)) ;;
    esac
}

# t.TempDir uses GOTMPDIR before TMPDIR. Linux sun_path has 107 usable bytes.
go_test_dir() {
    [ -z "$go_tmp" ] || return 0
    go_tmp=$(mktemp -d "$repo/.ah-go-XXXXXXXX") || return 1
    _socket="$go_tmp/TestDecisionDaemonStopDuringHandshake4294967295/001/peer"
    if ( LC_ALL=C; [ "${#_socket}" -gt 107 ] ); then
        echo 'Repository path too long for Go sidecar Unix socket. Use a shorter checkout path.' >&2
        exit 1
    fi
}

go_in_module() (
    cd "$1" || exit 1
    shift
    export TMPDIR="$go_tmp" GOTMPDIR="$go_tmp" CGO_ENABLED="$cgo"
    "$_go" test "$@"
)

# run_go_test <module dir> <go test args...>: run one Go test invocation inside the
# checkout with -mod=readonly. Only a module that asks for a go.mod or go.sum
# update is retried, in a copy under this directory, with -mod=mod.
run_go_test() {
    _module=$1; shift
    work_dir || return 1
    go_test_dir || return 1
    _go=$(go_bin)
    _log="$work/go-test.log"
    if go_in_module "$repo/$_module" -mod=readonly "$@" >"$_log" 2>&1; then
        return 0
    fi
    if grep -q -e '^go: updates to go.mod needed' -e 'missing go.sum entry for module providing package' "$_log" &&
        ! grep -q -e '"Action":[ ]*"fail".*"Test":' -e '^--- FAIL:' "$_log"; then
        printf 'go: %s needs a go.mod or go.sum update; retrying in a copy with -mod=mod\n' "$_module"
        _copy="$work/mod-$(basename "$_module")"
        rm -rf -- "$_copy"
        if cp -R "$repo/$_module" "$_copy"; then
            if go_in_module "$_copy" -mod=mod "$@" >"$_log" 2>&1; then
                return 0
            fi
        fi
    fi
    cat "$_log"
    return 1
}

go_test() {
    run_go_test "$@" && cat "$_log"
}

# Keep target packages separate from Go flags. Check the successful attempt
# only, including when readonly required a module copy.
filtered_go() {
    _dir=$1; _timeout=$2; _pattern=$3; shift 3
    run_go_test "$_dir" -json -count=1 -timeout "$_timeout" -run "$_pattern" "$@" || return 1
    # The E2E invocation also supplies -tags and -exec, each with one value.
    if [ "$1" = -tags ]; then shift 4; fi
    python3 -B "$here/go_events.py" "$repo/$_dir" "$_log" "$_pattern" "$@" || {
        cat "$_log"
        return 1
    }
}

# wiring_check: the stdlib-only AST wiring check (wiring.go). It needs no
# module, so it never reads or rewrites the checkout's go.mod. It is built
# into the scratch directory and run as a binary because `go run` reports
# every non-zero exit as 1, which would hide the difference between a broken
# rule and an unreadable tree.
wiring_check() {
    work_dir
    _go=$(go_bin)
    if ! ( cd "$repo" && CGO_ENABLED=$cgo "$_go" build -o "$work/wiring" "$here/wiring.go" ); then
        return 1
    fi
    "$work/wiring" -root "$repo"
}

# node_mcp_vitest: the Node MCP suite. Without node_modules in the checkout it
# runs in a copy with an offline pnpm install instead of installing into the
# checkout.
node_mcp_vitest() {
    _entry=electron/mcp-client.test.ts
    if [ -x "$repo/node_modules/.bin/vitest" ]; then
        ( cd "$repo" && pnpm exec vitest run "$_entry" )
        return
    fi
    work_dir
    _copy="$work/node"
    rm -rf -- "$_copy"
    mkdir -p "$_copy"
    for _path in package.json pnpm-lock.yaml .npmrc vitest.config.ts tsconfig.json electron shared; do
        [ -e "$repo/$_path" ] || continue
        cp -R "$repo/$_path" "$_copy/" || return 1
    done
    echo 'node_modules is missing; running the Node suite in a copy with an offline install'
    _log="$work/node-install.log"
    # Keep pnpm and its scripts from walking up into this checkout. The install
    # is quiet unless it fails: the suite's own output is what this step reports.
    if ! ( cd "$_copy" && GIT_CEILING_DIRECTORIES="$_copy" \
        pnpm install --offline --frozen-lockfile --ignore-scripts ) >"$_log" 2>&1; then
        cat "$_log"
        return 1
    fi
    ( cd "$_copy" && GIT_CEILING_DIRECTORIES="$_copy" pnpm exec vitest run "$_entry" )
}

# gui_round <mode>: one isolated GUI round, against the candidate when one was
# given and against a package built from this tree otherwise.
gui_round() {
    if [ -n "$candidate" ]; then
        ALMA_GUI_CANDIDATE="$candidate" ALMA_GUI_MODE="$1" sh "$ask/gui-linux.sh"
    else
        ALMA_GUI_MODE="$1" sh "$ask/gui-linux.sh"
    fi
}

# What no mode does automatically: a host desktop, a real service or a paid
# model call is an operator decision, never part of this script.
manual_item() {  # manual_item <text>
    manual=$((manual + 1))
    if [ "$plan" -eq 1 ]; then printf 'manual\t%s\n' "$1"; else printf 'MANUAL PENDING %s\n' "$1"; fi
}

candidate_identity() {
    _release=$(alma_version_candidate_release "$candidate" "$repo") || return 1
    printf 'candidate %s is release %s\n' "$candidate" "$_release"
}

cd "$repo"

# --- quick ---------------------------------------------------------------
step version-rules 'sh awk sed grep python3' sh "$ask/test-version.sh"
step decision-locales-tests 'python3' python3 -B "$here/test_locales.py"
step decision-locales 'python3' python3 -B "$here/check_locales.py"
step upstream-preflight-tests 'python3 git' python3 "$here/test_preflight.py"
review_step upstream-preflight 'python3 git' python3 "$here/preflight.py"
step baseline-tests 'python3' python3 -B "$here/test_compare.py"
step baseline-typecheck 'python3 git node pnpm' python3 "$here/compare.py"
step go-decision-tests 'go' go_test server-go \
    -count=1 -timeout 300s ./internal/decision ./internal/decisionmcp
step go-decision-routes 'go python3' filtered_go server-go 300s Decision \
    ./internal/server ./internal/mobilerelay ./internal/teamhost \
    ./internal/mcpclient ./internal/turns ./cmd/alma-server
step go-decision-contract 'go' go_test server-go \
    -count=1 -timeout 600s -tags decisioncontract ./contract
step go-desktop-decision 'go' go_test desktop-native \
    -count=1 -timeout 600s ./internal/api ./internal/sidecar
step go-desktop-decision-app 'go python3' filtered_go desktop-native 600s Decision ./internal/app
step go-desktop-quickchat 'go python3' filtered_go desktop-native 600s '^TestA3QuickChatFocusOnce$' ./internal/app
step go-desktop-quickchat-e2e 'go python3 bwrap' filtered_go desktop-native 600s \
    '^TestE2EQwQuickChat$' -tags e2e -exec "sh $here/quickchat_e2e.sh" ./internal/app
step go-desktop-quickchat-fa5 'go python3 bwrap' filtered_go desktop-native 600s \
    '^TestE2EFa5QuickChat$' -tags e2e -exec "sh $here/quickchat_e2e.sh" ./internal/app
step go-wiring-ast 'go' wiring_check
step go-wiring-ast-tests 'go python3' sh "$here/test_wiring.sh"
step node-mcp-vitest 'node pnpm' node_mcp_vitest

# --- release: refuse a candidate that is not this release before running it ---
if [ "$mode" = release ]; then
    step candidate-identity 'sed awk python3' candidate_identity
fi

# --- full (and release) --------------------------------------------------
if [ "$mode" != quick ]; then
    p5_dir="$ask/.p5-verify-$$"
    [ "$plan" -eq 1 ] || rm -rf -- "$p5_dir"
    gui_tools='go bwrap nix-build rsync pnpm python3'
    # A candidate is unpacked with nix-store, so only ask for it when one is used.
    [ -z "$candidate" ] || gui_tools="$gui_tools nix-store"
    step concurrent-auto 'python3 go' env \
        ALMA_DECISION_DISCOVERY_FILE="$p5_dir/instance.json" \
        python3 "$ask/concurrent.py" --auto
    step daemon-linux 'go gcc bwrap' sh "$ask/daemon-linux.sh"
    step gui-x11 "$gui_tools" gui_round x11
    step gui-wayland "$gui_tools candidate" gui_round wayland
    step gui-wayland-deny "$gui_tools candidate" gui_round wayland-deny
fi

# --- release: what no script can automate --------------------------------
if [ "$mode" = release ]; then
    manual_item "host Hyprland global shortcut, portal registration, tray and notification behaviour"
    manual_item "physical key, desktop exit cleanup and the portal binding table after exit"
    manual_item "real clients (Claude Code, Codex, Herdr) and a paid model call"
    manual_item "formal Nix install, systemd user unit migration and rollback"
    manual_item "macOS and Windows"
fi

if [ "$plan" -eq 1 ]; then exit 0; fi

printf '\n%s: passed=%s review=%s skipped=%s failed=%s manual=%s\n' \
    "$mode" "$passed" "$review" "$skipped" "$failed" "$manual"
if [ "$failed" -gt 0 ]; then
    echo 'RESULT FAIL'
    exit 1
fi
if [ "$skipped" -gt 0 ] || [ "$manual" -gt 0 ]; then
    echo 'RESULT INCOMPLETE'
    [ "$skipped" -eq 0 ] || echo '  skipped steps are not verified'
    [ "$manual" -eq 0 ] || echo '  manual verification pending, not a release approval'
    exit 3
fi
if [ "$review" -gt 0 ]; then
    echo 'RESULT PASS (upstream report needs a human look)'
else
    echo 'RESULT PASS'
fi
