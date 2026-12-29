#!/bin/sh
# Version rules shared by the Linux regressions. Source this file; it only
# defines functions. Every rule works on strings or on small fixtures, so
# test-version.sh covers the current release, a future one and mismatched
# inputs without a Nix store, a built package or a Go toolchain.
#
# A formal candidate carries the release in three places that must agree: the
# source package.json the Go and Node servers are built from, the deb resources
# the Nix recipe unpacks (its alma-server VERSION file) and the candidate store
# path name. The daily regression builds from the source tree instead and
# by default bumps the patch only when source and base match.

# Is $1 a MAJOR.MINOR.PATCH version with decimal components?
alma_version_valid() {
    case "${1:-}" in
        ''|*[!0-9.]*) return 1 ;;
    esac
    _alma_rest=$1
    _alma_parts=0
    while :; do
        case "$_alma_rest" in
            *.*) _alma_part=${_alma_rest%%.*}; _alma_rest=${_alma_rest#*.}; _alma_more=1 ;;
            *) _alma_part=$_alma_rest; _alma_more=0 ;;
        esac
        case "$_alma_part" in
            ''|*[!0-9]*) return 1 ;;
        esac
        _alma_parts=$((_alma_parts + 1))
        [ "$_alma_more" -eq 1 ] || break
    done
    [ "$_alma_parts" -eq 3 ]
}

# Print the release after $1, the version a simulated upgrade presents.
alma_version_next() {
    alma_version_valid "$1" || { echo "invalid version: ${1:-<empty>}" >&2; return 1; }
    printf '%s\n' "$1" | awk -F. '{ printf "%s.%s.%d\n", $1, $2, $3 + 1 }'
}

# Print the top-level "version" of an Alma package.json.
alma_version_package_json() {
    [ -f "$1" ] || { echo "missing package.json: $1" >&2; return 1; }
    python3 -I - "$1" <<'PY'
import json
import re
import sys


def unique(pairs):
    result = dict(pairs)
    if len(result) != len(pairs):
        raise ValueError("duplicate JSON key")
    return result


try:
    with open(sys.argv[1], encoding="utf-8") as source:
        version = json.load(source, object_pairs_hook=unique)["version"]
    if not isinstance(version, str) or not re.fullmatch(r"[0-9]+(?:[.][0-9]+){2}", version):
        raise ValueError("invalid version")
    print(version)
except (KeyError, TypeError, ValueError, OSError) as error:
    sys.exit(f"cannot read top-level version from {sys.argv[1]} ({error})")
PY
}

# Print the version of the source tree at $1.
alma_version_source() {
    alma_version_package_json "$1/package.json"
}

# Print the release an installed or candidate bundle unpacks from its deb.
alma_version_bundle() {
    _alma_file=$1/libexec/alma/alma-server/VERSION
    [ -f "$_alma_file" ] || { echo "missing bundle VERSION file: $_alma_file" >&2; return 1; }
    _alma_value=$(sed -n '1s/^alma-server \([^ ]*\)$/\1/p' "$_alma_file")
    alma_version_valid "$_alma_value" || { echo "invalid version in $_alma_file: $_alma_value" >&2; return 1; }
    printf '%s\n' "$_alma_value"
}

# Print the version encoded in a relay-only candidate package path.
alma_version_candidate() {
    case "${1##*/}" in
        *-alma-relay-only-*) _alma_value=${1##*-alma-relay-only-} ;;
        *) echo "not a relay-only package: $1" >&2; return 1 ;;
    esac
    alma_version_valid "$_alma_value" || { echo "invalid candidate version in $1: $_alma_value" >&2; return 1; }
    printf '%s\n' "$_alma_value"
}

# Require two observations of the same release to agree.
alma_version_match() {  # label expected actual
    [ "$2" = "$3" ] && return 0
    echo "version mismatch: $1 is ${3:-<empty>}, expected $2" >&2
    return 1
}

# Print the release a formal candidate must have. Fail when its package path,
# its bundled resources or the source tree it was built from disagree.
alma_version_candidate_release() {  # candidate_root source_root
    _alma_release=$(alma_version_candidate "$1") || return 1
    _alma_resources=$(alma_version_bundle "$1") || return 1
    alma_version_match 'bundled resources' "$_alma_release" "$_alma_resources" || return 1
    _alma_built=$(alma_version_source "$2") || return 1
    alma_version_match 'source package.json' "$_alma_release" "$_alma_built" || return 1
    printf '%s\n' "$_alma_release"
}

# Run only inside the GUI namespace. Request an unbundled command without
# --allow-dev so the desktop reports App.Version() before starting any server.
alma_version_check_binaries() {  # python package expected
    _alma_app=$2/libexec/alma
    _alma_go=$("$_alma_app/alma-server/go/alma-server" --build-version) || return 1
    alma_version_match 'Go server' "$3" "$_alma_go" || return 1
    "$1" -I - "$_alma_app/alma" "$3" <<'PY'
import json
import os
import subprocess
import sys

exe, expected = sys.argv[1:]
env = dict(os.environ, ALMA_SERVER_CMD="version-probe")
env.pop("ALMA_VERSION", None)
probe = subprocess.run([exe, "--self-test"], env=env, capture_output=True, timeout=15)
if probe.returncode != 1:
    sys.exit(f"unexpected desktop version probe exit {probe.returncode}: {probe.stderr[:500]!r}")
report = json.loads(probe.stdout)
server = report.get("server", {})
if (report.get("exe") != exe or report.get("ok") is not False or not report.get("error")
        or server.get("source") != "ALMA_SERVER_CMD" or server.get("bundled") is not False
        or server.get("command") != [env["ALMA_SERVER_CMD"]] or "sandbox" in report):
    sys.exit(f"unexpected desktop probe report: {report.get('error')!r}")
actual = report.get("version")
if actual != expected:
    sys.exit(f"desktop version mismatch: got {actual!r}, expected {expected}")
print(f"PASS desktop and Go server version {expected}")
PY
}

# Print the release of a daily regression bundle: the source version, except
# when that already equals the installed base. This simulates a version
# difference without upgrading an existing installation.
alma_version_daily() {  # source_version base_version
    alma_version_valid "$1" || { echo "invalid source version: ${1:-<empty>}" >&2; return 1; }
    alma_version_valid "${2:-}" || { echo "invalid base version: ${2:-<empty>}" >&2; return 1; }
    if [ "$1" = "$2" ]; then
        alma_version_next "$1"
    else
        printf '%s\n' "$1"
    fi
}
