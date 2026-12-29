#!/bin/sh
# Lightweight checks for the verify.sh scheduling: which steps each mode plans,
# what it refuses, that a skipped step is never reported as a pass, and how the
# Go steps validate filtered runs. The final real quick uses the full toolchain.
#
#   sh scripts/ask-human/upstream/test_verify.sh
set -eu
here=$(CDPATH= cd -- "$(dirname "$0")" && pwd -P)
ask=$(CDPATH= cd -- "$here/.." && pwd -P)
repo=$(CDPATH= cd -- "$ask/../.." && pwd -P)
. "$ask/version.sh"
verify="$here/verify.sh"
tmp=$(mktemp -d "$here/.verify-test-XXXXXX")
trap 'rm -rf -- "$tmp"' EXIT
trap 'exit 1' HUP INT TERM

failed=0
ok() { printf 'PASS %s\n' "$1"; }
bad() { printf 'FAIL %s\n' "$1" >&2; failed=1; }

# plan <mode> [extra args...]: the step names the mode schedules, in order.
plan() {
    _mode=$1; shift
    sh "$verify" "$_mode" --plan "$@" | awk -F'\t' '$1 != "manual" { print $1 }'
}

expect_lines() {  # expect_lines <label> <expected newline list> <actual>
    if [ "$3" = "$2" ]; then ok "$1"; else bad "$1 (got '$3', want '$2')"; fi
}

# expect_status <label> <expected code> <command...>: check the exit code and
# that stderr carries a reason when the call is refused.
expect_status() {
    _label=$1; _want=$2; shift 2
    _got=0
    "$@" >"$tmp/out" 2>"$tmp/err" || _got=$?
    if [ "$_got" != "$_want" ]; then
        bad "$_label (exit $_got, want $_want)"
    elif [ "$_want" != 0 ] && [ ! -s "$tmp/err" ]; then
        bad "$_label (refused without a reason)"
    else
        ok "$_label"
    fi
}

# expect_text <label> <pattern> <file>: the pattern must be in the file.
expect_text() {
    if grep -Fq -- "$2" "$3"; then ok "$1"; else bad "$1 (missing '$2')"; fi
}

expect_no_text() {
    if grep -Fq -- "$2" "$3"; then bad "$1 (found '$2')"; else ok "$1"; fi
}

# expect_absent <label> <dir> <pattern>: no path of that directory may match the
# unquoted pattern.
expect_absent() {
    _found=
    for _path in "$2"/$3; do
        [ -e "$_path" ] || continue
        _found="$_found $_path"
    done
    if [ -n "$_found" ]; then bad "$1 (found$_found)"; else ok "$1"; fi
}

quick_steps='version-rules
decision-locales-tests
decision-locales
upstream-preflight-tests
upstream-preflight
baseline-tests
baseline-typecheck
go-decision-tests
go-decision-routes
go-decision-contract
go-desktop-decision
go-desktop-decision-app
go-desktop-quickchat
go-desktop-quickchat-e2e
go-desktop-quickchat-fa5
go-wiring-ast
go-wiring-ast-tests
node-mcp-vitest'

full_steps="$quick_steps
concurrent-auto
daemon-linux
gui-x11
gui-wayland
gui-wayland-deny"

# --- usage ----------------------------------------------------------------

expect_status 'no mode is refused' 2 sh "$verify"
expect_status 'an unknown mode is refused' 2 sh "$verify" slow
expect_status 'release without a candidate is refused' 2 sh "$verify" release
expect_status '--candidate outside full and release is refused' 2 sh "$verify" quick --candidate /nix/store/x

# --- plans ----------------------------------------------------------------

expect_lines 'quick plans the version rules, the preflight and the Go and Node decision suites' \
"$quick_steps" "$(plan quick)"

expect_lines 'full plans quick plus the isolated concurrency, daemon, X11 and Wayland rounds' \
"$full_steps" "$(plan full)"

current=$(alma_version_source "$repo")
future=$(alma_version_next "$current")
mkdir -p "$tmp/store/0123456789abcdefghijklmnopqrstuv-alma-relay-only-$current/libexec/alma/alma-server"
printf 'alma-server %s\nnode v24.24.0\n' "$current" \
    > "$tmp/store/0123456789abcdefghijklmnopqrstuv-alma-relay-only-$current/libexec/alma/alma-server/VERSION"
shipped="$tmp/store/0123456789abcdefghijklmnopqrstuv-alma-relay-only-$current"
stale="$tmp/store/0123456789abcdefghijklmnopqrstuv-alma-relay-only-$future"
mkdir -p "$stale/libexec/alma/alma-server"
printf 'alma-server %s\n' "$future" > "$stale/libexec/alma/alma-server/VERSION"

expect_lines 'full accepts a candidate for its Wayland rounds' \
"$full_steps" "$(plan full --candidate "$shipped")"

release_plan=$(sh "$verify" release --candidate "$shipped" --plan)
expect_lines 'release plans the quick steps, the candidate check and the full rounds' \
"$quick_steps
candidate-identity
concurrent-auto
daemon-linux
gui-x11
gui-wayland
gui-wayland-deny" "$(printf '%s\n' "$release_plan" | awk -F'\t' '$1 != "manual" { print $1 }')"
expect_lines 'release marks the manual items instead of running them' \
'5' "$(printf '%s\n' "$release_plan" | awk -F'\t' '$1 == "manual"' | wc -l | tr -d ' ')"
sh "$verify" release --candidate "$shipped" --plan >"$tmp/plan-order"
expect_text 'the candidate check runs before the rounds that use the candidate' \
'candidate-identity' "$tmp/plan-order"
expect_no_text 'the wayland rounds are no longer a manual item' \
'Wayland rounds:' "$tmp/plan-order"
for mode in quick full release; do
    _args=; [ "$mode" != release ] || _args="--candidate $shipped"
    # shellcheck disable=SC2086
    sh "$verify" "$mode" --plan $_args >"$tmp/plan"
    expect_no_text "$mode plans no host desktop, service or paid call" 'hyprctl' "$tmp/plan"
    expect_no_text "$mode plans no systemctl" 'systemctl' "$tmp/plan"
    expect_no_text "$mode plans no model call" 'alma chat' "$tmp/plan"
done

# --- a skipped step is not a pass -----------------------------------------

# A PATH with only the shell tools of this test: no git, no Go, no Node, no
# bwrap and no nix-build. ALMA_VERIFY_GO pins the Go binary to a path that is
# not executable, so the Go steps skip instead of reaching for the Nix store.
mkdir -p "$tmp/bin"
for tool in sh dirname sed awk grep python3 mktemp rm cat tr wc env cut cp mkdir basename; do
    ln -s "$(command -v "$tool")" "$tmp/bin/$tool"
done
missing_go="$tmp/bin/no-go-here"

status=0
env PATH="$tmp/bin" ALMA_VERIFY_GO="$missing_go" sh "$verify" quick >"$tmp/skip" 2>&1 || status=$?
expect_lines 'a skipped step makes the run incomplete' 3 "$status"
expect_text 'the skipped upstream step is named' 'SKIP upstream-preflight' "$tmp/skip"
expect_text 'the skip says it is not verified' 'not verified' "$tmp/skip"
expect_no_text 'the skipped step is not reported as a pass' 'PASS upstream-preflight' "$tmp/skip"
expect_text 'missing tools skip the baseline' 'SKIP baseline-typecheck' "$tmp/skip"
expect_no_text 'missing tools never pass the baseline' 'PASS baseline-typecheck' "$tmp/skip"
expect_text 'a missing Go toolchain skips the Go steps' 'SKIP go-decision-tests (missing: go)' "$tmp/skip"
expect_text 'a missing Go toolchain skips the AST wiring check' 'SKIP go-wiring-ast (missing: go)' "$tmp/skip"
expect_text 'a missing Go toolchain skips the wiring negative tests too' \
'SKIP go-wiring-ast-tests (missing: go)' "$tmp/skip"
expect_no_text 'no wiring check is reported as a pass without a toolchain' 'PASS go-wiring-ast' "$tmp/skip"
expect_text 'a missing Node toolchain skips the Node suite' 'SKIP node-mcp-vitest (missing: node pnpm)' "$tmp/skip"
expect_no_text 'no Go suite is reported as a pass without a toolchain' 'PASS go-' "$tmp/skip"
expect_text 'the run does not claim a pass' 'RESULT INCOMPLETE' "$tmp/skip"
expect_text 'translation fixtures run without Go or Node' 'PASS decision-locales-tests' "$tmp/skip"
expect_text 'real translations run without Go or Node' 'PASS decision-locales' "$tmp/skip"
expect_text 'the steps that could run still passed' 'PASS version-rules' "$tmp/skip"

# full without a candidate cannot run the Wayland rounds: they skip, they never
# pass, and the skip names the candidate they need.
status=0
env PATH="$tmp/bin" ALMA_VERIFY_GO="$missing_go" sh "$verify" full >"$tmp/full-skip" 2>&1 || status=$?
expect_lines 'full without a candidate is incomplete' 3 "$status"
expect_text 'the Wayland rounds skip when no candidate is given' \
'SKIP gui-wayland (missing:' "$tmp/full-skip"
expect_text 'the Wayland skip names the candidate it needs' \
'candidate)' "$tmp/full-skip"
expect_no_text 'no Wayland round is reported as a pass' 'PASS gui-wayland' "$tmp/full-skip"
expect_text 'the isolated rounds that cannot run here are skipped too' 'SKIP daemon-linux' "$tmp/full-skip"
expect_absent 'the run leaves no temporary copy behind' "$here" '.verify-work-*'

# --- the Go toolchain -----------------------------------------------------

# The real Go toolchain, for the fake go below to hand the subcommands it does
# not imitate to.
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
real_go=$(go_bin || true)

# A fake go that refuses -mod=readonly the way a module needing a go.mod update
# does, and succeeds inside the workspace copy. It records every call, so the
# test can see the checkout was tried first and the copy second. Only `go test`
# is imitated: every other subcommand, `go build` of the AST wiring check
# included, runs the real toolchain, so this fake says nothing about steps that
# never touch a module.
cat > "$tmp/fake-go" <<EOF
#!/bin/sh
printf '%s\t%s\n' "\$PWD" "\$*" >> "\$FAKE_GO_LOG"
case "\$1" in
    test)
        case "\$TMPDIR" in "$repo"/.ah-go-*) ;; *) exit 1 ;; esac
        [ "\$GOTMPDIR" = "\$TMPDIR" ] && [ -d "\$TMPDIR" ] || exit 1
        printf '%s\n' "\$TMPDIR" >> "\$FAKE_GO_LOG.dirs" ;;
    *) exec "$real_go" "\$@" ;;
esac
case "\$PWD" in
    */.verify-work-*/mod-*)
        case " \$* " in
            *' -json '*) exec python3 "$tmp/events.py" "\$@" ;;
            *) echo 'ok  fake copy'; exit 0 ;;
        esac ;;
esac
echo 'go: updates to go.mod needed; to update it:' >&2
echo '	go mod tidy' >&2
exit 1
EOF
chmod +x "$tmp/fake-go"
# Generate only events for the requested packages, after the readonly retry.
cat > "$tmp/events.py" <<'PY'
import json, os, pathlib, sys

args = sys.argv
pattern = args[args.index('-run') + 1]
module = pathlib.Path('go.mod').read_text().split()[1]
case = os.getenv('FAKE_CASE')
for target in (arg for arg in args if arg.startswith('./')):
    pkg = module + target[1:]
    name = 'TestDecisionExample' if pattern == 'Decision' else pattern.strip('^$')
    def emit(action, test=None):
        event = dict(Package=pkg, Action=action)
        if test:
            event['Test'] = test
        print(json.dumps(event))
    if case == 'missing' and target == './internal/server':
        continue
    emit('start')
    if case == 'missing' and target == './internal/turns':
        emit('pass')  # package-only success (no tests to run)
        continue
    if case == 'nonzero' and target == './internal/server':
        print('invalid JSON')
    if case == 'missing' and target == './internal/teamhost':
        emit('pass', 'TestOther')
    elif case == 'missing' and target == './internal/app':
        if pattern == 'Decision':
            emit('skip', name)
        elif 'A3' in name:
            emit('pass', 'TestDecisionOther')
        elif 'Qw' in name:
            emit('pass', name + '/child')
        else:
            emit('pass', name)
            emit('fail', name)
    else:
        emit('pass', name)
    emit('pass')
if case == 'nonzero' and 'A3' in pattern:
    sys.exit(1)
PY
# The fake toolchain emits events without starting a test binary.
ln -s "$(command -v sh)" "$tmp/bin/bwrap"
: > "$tmp/fake-go.log"
status=0
env PATH="$tmp/bin" ALMA_VERIFY_GO="$tmp/fake-go" FAKE_GO_LOG="$tmp/fake-go.log" \
    sh "$verify" quick >"$tmp/retry" 2>&1 || status=$?
expect_lines 'the run still ends incomplete because of the other skips' 3 "$status"
expect_text 'a module that needs a go.mod update is retried in a copy' \
'needs a go.mod or go.sum update; retrying in a copy with -mod=mod' "$tmp/retry"
expect_text 'the retried Go step passes' 'PASS go-decision-tests' "$tmp/retry"
expect_no_text 'the retry never reports a failure for that step' 'FAIL go-decision-tests' "$tmp/retry"
if grep -F -- '-mod=readonly' "$tmp/fake-go.log" | grep -Fq "$repo/server-go"; then
    ok 'the checkout is tried with -mod=readonly first'
else
    bad 'the checkout is tried with -mod=readonly first'
fi
if grep -F -- '-mod=mod' "$tmp/fake-go.log" | grep -Fq 'mod-server-go'; then
    ok 'the retry runs with -mod=mod in a copy under this directory'
else
    bad 'the retry runs with -mod=mod in a copy under this directory'
fi
expect_absent 'the retry copy is removed when the run ends' "$here" '.verify-work-*'

expect_text 'filtered routes pass after the retry' 'PASS go-decision-routes' "$tmp/retry"
expect_text 'the filtered app passes after the retry' 'PASS go-desktop-decision-app' "$tmp/retry"
expect_text 'the isolated E2E filter runs with its tag' '-tags e2e -exec sh' "$tmp/fake-go.log"
for scenario in missing nonzero; do
    status=0
    env PATH="$tmp/bin" ALMA_VERIFY_GO="$tmp/fake-go" FAKE_GO_LOG="$tmp/fake-go.log" \
        FAKE_CASE="$scenario" sh "$verify" quick >"$tmp/$scenario" 2>&1 || status=$?
    expect_lines "$scenario fails even with other skips" 1 "$status"
    expect_text "$scenario marks the run failed" 'RESULT FAIL' "$tmp/$scenario"
    if grep -Fxq 'FAIL go-desktop-quickchat' "$tmp/$scenario"; then
        ok "$scenario fails the focus step"
    else
        bad "$scenario did not fail the focus step"
    fi
done
while IFS= read -r scratch; do
    if [ -e "$scratch" ]; then bad "Go scratch directory survived exit: $scratch"; fi
done < "$tmp/fake-go.log.dirs"
expect_text 'a missing route package is named' '/internal/server,' "$tmp/missing"
expect_text 'a package pass alone is insufficient' '/internal/turns' "$tmp/missing"
expect_text 'malformed Go JSON is rejected' 'FAIL go-decision-routes' "$tmp/nonzero"
expect_text 'an unrelated test cannot satisfy a route package' '/internal/teamhost' "$tmp/missing"
expect_text 'one passing package cannot hide another missing package' 'FAIL go-decision-routes' "$tmp/missing"
expect_text 'all skipped tests fail despite a package pass' 'FAIL go-desktop-decision-app' "$tmp/missing"
expect_text 'a subtest alone cannot satisfy the E2E filter' 'FAIL go-desktop-quickchat-e2e' "$tmp/missing"
expect_text 'a failure event overrides passes' 'FAIL go-desktop-quickchat-fa5' "$tmp/missing"
expect_no_text 'no missing or skipped app test passes' 'PASS go-desktop-quickchat' "$tmp/missing"
expect_text 'other valid steps still run after failure' 'PASS go-desktop-quickchat-fa5' "$tmp/nonzero"

# --- release identity -----------------------------------------------------

# release runs the full rounds too, so these checks use the same reduced PATH:
# the candidate check runs, the isolated rounds skip, and the manual items stay
# pending. Nothing here needs a Nix store, a display or a built package.
status=0
env PATH="$tmp/bin" ALMA_VERIFY_GO="$missing_go" \
    sh "$verify" release --candidate "$shipped" >"$tmp/release" 2>&1 || status=$?
expect_lines 'a matching candidate leaves the skipped rounds and the manual items' 3 "$status"
expect_text 'the candidate identity check passes' 'PASS candidate-identity' "$tmp/release"
expect_text 'the release run lists what a human must still verify' 'MANUAL PENDING' "$tmp/release"
expect_text 'the release run does not approve the release' 'not a release approval' "$tmp/release"
expect_text 'the candidate rounds are the full ones' 'SKIP gui-x11' "$tmp/release"
expect_text 'the release run reports the skipped rounds' 'skipped steps are not verified' "$tmp/release"

status=0
env PATH="$tmp/bin" ALMA_VERIFY_GO="$missing_go" \
    sh "$verify" release --candidate "$stale" >"$tmp/stale" 2>&1 || status=$?
expect_lines 'a candidate built from another source version fails' 1 "$status"
expect_text 'the stale candidate is a failure, not a skip' 'FAIL candidate-identity' "$tmp/stale"
expect_text 'the failure names the mismatch' 'version mismatch' "$tmp/stale"

status=0
env PATH="$tmp/bin" ALMA_VERIFY_GO="$missing_go" \
    sh "$verify" release --candidate "$tmp/store/0123456789abcdefghijklmnopqrstuv-alma-$current" \
    >"$tmp/shape" 2>&1 || status=$?
expect_lines 'a package that is not relay-only fails' 1 "$status"
expect_text 'the wrong package shape is a failure' 'not a relay-only package' "$tmp/shape"

# --- the real quick mode --------------------------------------------------

status=0
sh "$verify" quick >"$tmp/quick" 2>&1 || status=$?
case "$status" in
    0) expect_text 'quick passes on this tree' 'RESULT PASS' "$tmp/quick" ;;
    3) bad "quick skipped a step here: $(grep '^SKIP' "$tmp/quick" | head -n 1)" ;;
    *) bad "quick failed (exit $status): $(grep '^FAIL' "$tmp/quick" | head -n 1)" ;;
esac
if [ "$status" != 0 ]; then cat "$tmp/quick" >&2; fi
for item in go-decision-routes go-desktop-decision-app go-desktop-quickchat go-desktop-quickchat-e2e go-desktop-quickchat-fa5; do
    if grep -Fxq "PASS $item" "$tmp/quick"; then
        ok "the real quick run executes $item"
    else
        bad "the real quick run missed $item"
    fi
done
expect_text 'quick compares the same-release type diagnostics' 'PASS baseline-typecheck' "$tmp/quick"
expect_text 'the real quick run executes the Go decision suites' 'PASS go-decision-tests' "$tmp/quick"
expect_text 'the real quick run executes the desktop decision suites' 'PASS go-desktop-decision' "$tmp/quick"
expect_text 'the real quick run executes the AST wiring check' 'PASS go-wiring-ast' "$tmp/quick"
expect_text 'the real quick run executes the wiring negative tests' 'PASS go-wiring-ast-tests' "$tmp/quick"
expect_text 'the real quick run executes the Node MCP suite' 'PASS node-mcp-vitest' "$tmp/quick"
expect_absent 'the real quick run leaves no temporary copy behind' "$here" '.verify-work-*'

[ "$failed" -eq 0 ] || { echo 'verify scheduling FAILED' >&2; exit 1; }
echo 'verify scheduling passed'
