#!/bin/sh
# Lightweight checks for the version rules behind the Linux regressions. Needs
# only sh, awk, sed, grep and python3: no Nix, Go, Node, bwrap or built package.
#
# Run from anywhere: sh scripts/ask-human/test-version.sh
set -eu
here=$(CDPATH= cd -- "$(dirname "$0")" && pwd -P)
repo=$(CDPATH= cd -- "$here/../.." && pwd -P)
. "$here/version.sh"
tmp=$(mktemp -d "${TMPDIR:-/tmp}/alma-version-XXXXXX")
trap 'rm -rf -- "$tmp"' EXIT
trap 'exit 1' HUP INT TERM

failed=0
ok() { printf 'PASS %s\n' "$1"; }
bad() { printf 'FAIL %s\n' "$1" >&2; failed=1; }

# expect_value <label> <expected> <actual>
expect_value() {
    if [ "$3" = "$2" ]; then ok "$1"; else bad "$1 (got '$3', want '$2')"; fi
}

# expect_fail <label> <command...>: the command must reject its input.
expect_fail() {
    _label=$1; shift
    if ( "$@" ) >/dev/null 2>&1; then bad "$_label (accepted)"; else ok "$_label"; fi
}

# expect_error <label> <command...>: rejected with an explanation on stderr.
expect_error() {
    _label=$1; shift
    if ( "$@" ) >"$tmp/out" 2>"$tmp/err"; then
        bad "$_label (accepted)"
    elif [ ! -s "$tmp/err" ]; then
        bad "$_label (rejected without a reason)"
    else
        ok "$_label"
    fi
}

# --- fixtures -------------------------------------------------------------

current=$(alma_version_source "$repo") || exit 1
future=$(alma_version_next "$current") || exit 1

# A source tree whose package.json also carries a nested "version" key.
mkdir -p "$tmp/src" "$tmp/store"
printf '%s\n' '{
  "name": "alma",
  "private": true,
  "version": "9.8.7",
  "scripts": {
    "version": "9.8.6"
  }
}' > "$tmp/src/package.json"

bundle() {  # bundle <root> <path version> [VERSION file version]
    mkdir -p "$1/libexec/alma/alma-server"
    printf 'alma-server %s\nnode v24.24.0\nabi 137\nplatform linux/amd64\n' \
        "${3:-$2}" > "$1/libexec/alma/alma-server/VERSION"
}
matching="$tmp/store/0123456789abcdefghijklmnopqrstuv-alma-relay-only-9.8.7"
stale="$tmp/store/0123456789abcdefghijklmnopqrstuv-alma-relay-only-9.8.6"
shipped="$tmp/store/0123456789abcdefghijklmnopqrstuv-alma-relay-only-$current"
upcoming="$tmp/store/0123456789abcdefghijklmnopqrstuv-alma-relay-only-$future"
bundle "$matching" 9.8.7
bundle "$stale" 9.8.6 9.8.7  # path says 9.8.6, resources say 9.8.7
bundle "$shipped" "$current"
bundle "$upcoming" "$future"

# --- format ---------------------------------------------------------------

for version in "$current" "$future" 1.2.3 0.0.0 10.20.30; do
    if alma_version_valid "$version"; then ok "accepts $version"; else bad "rejects $version"; fi
done
for version in '' 0.4 0.4.3091.1 0.4.3091. v0.4.3091 0.4.3091-rc1 '0.4.3091 ' \
    ' 0.4.3091' 0.4.x dev 0.4.3091+meta; do
    expect_fail "rejects '$version'" alma_version_valid "$version"
done

expect_value 'next patch of the current version' "$future" "$(alma_version_next "$current")"
expect_value 'next patch carries' 0.4.10 "$(alma_version_next 0.4.9)"
expect_value 'next patch keeps major and minor' 1.9.10 "$(alma_version_next 1.9.9)"
expect_error 'next patch rejects a bad version' alma_version_next dev

# --- readers --------------------------------------------------------------

expect_value 'reads the top-level package.json version' 9.8.7 "$(alma_version_source "$tmp/src")"
expect_value 'reads the repository version' "$current" "$(alma_version_source "$repo")"

printf '{\n  "name": "alma"\n}\n' > "$tmp/no-version.json"
printf '{\n  "version": "9.8.7",\n  "version": "9.8.6"\n}\n' > "$tmp/two-versions.json"
printf '{\n  "version": "dev"\n}\n' > "$tmp/bad-version.json"
expect_error 'package.json without a version' alma_version_package_json "$tmp/no-version.json"
expect_error 'package.json with two versions' alma_version_package_json "$tmp/two-versions.json"
expect_error 'package.json with an invalid version' alma_version_package_json "$tmp/bad-version.json"
expect_error 'missing package.json' alma_version_package_json "$tmp/absent.json"

printf '%s\n' '{"scripts":{"version":"dev"},"version":"1.2.3"}' > "$tmp/compact.json"
expect_value 'compact JSON with a nested version' 1.2.3 "$(alma_version_package_json "$tmp/compact.json")"
for input in '{"version":123}' '{"version":"1.2.3"' '{"version":"1.2.3\n"}' '{"scripts":{' ; do
    printf '%s\n' "$input" > "$tmp/invalid.json"
    expect_error 'invalid JSON or version type/format' alma_version_package_json "$tmp/invalid.json"
done
printf '{"scripts":{\n  "version": "1.2.3"\n}}\n' > "$tmp/nested.json"
expect_error 'nested version alone' alma_version_package_json "$tmp/nested.json"

expect_value 'reads a bundle VERSION file' 9.8.7 "$(alma_version_bundle "$matching")"
mkdir -p "$tmp/wrong-server/libexec/alma/alma-server"
printf 'alma-desktop 9.8.7\n' > "$tmp/wrong-server/libexec/alma/alma-server/VERSION"
expect_error 'bundle VERSION file of another binary' alma_version_bundle "$tmp/wrong-server"
mkdir -p "$tmp/empty-server/libexec/alma/alma-server"
printf '\n' > "$tmp/empty-server/libexec/alma/alma-server/VERSION"
expect_error 'bundle VERSION file without a version' alma_version_bundle "$tmp/empty-server"
expect_error 'missing bundle VERSION file' alma_version_bundle "$tmp/absent"

store=/nix/store/0123456789abcdefghijklmnopqrstuv
expect_value 'reads the candidate version' "$current" \
    "$(alma_version_candidate "$store-alma-relay-only-$current")"
expect_value 'reads a future candidate version' "$future" \
    "$(alma_version_candidate "$store-alma-relay-only-$future")"
expect_error 'candidate path without the relay-only name' \
    alma_version_candidate "$store-alma-$current"
expect_error 'candidate path with a suffixed version' \
    alma_version_candidate "$store-alma-relay-only-$current-extra"
expect_error 'candidate path with a bad version' \
    alma_version_candidate "$store-alma-relay-only-dev"

# --- matching -------------------------------------------------------------

expect_value 'equal versions match' ok "$(alma_version_match 'same' "$current" "$current" && echo ok)"
expect_error 'different versions are rejected' alma_version_match 'label' "$current" "$future"

# A formal candidate must agree with its resources and the source tree.
expect_value 'candidate agrees with its resources' 9.8.7 \
    "$(alma_version_candidate_release "$matching" "$tmp/src")"
expect_value 'current candidate agrees with the repository' "$current" \
    "$(alma_version_candidate_release "$shipped" "$repo")"
mkdir -p "$tmp/next-src"
printf '{\n  "version": "%s"\n}\n' "$future" > "$tmp/next-src/package.json"
expect_value 'future candidate agrees with a bumped source tree' "$future" \
    "$(alma_version_candidate_release "$upcoming" "$tmp/next-src")"
expect_error 'future candidate against the current source tree' \
    alma_version_candidate_release "$upcoming" "$repo"
expect_error 'candidate whose resources disagree' \
    alma_version_candidate_release "$stale" "$tmp/src"
mkdir -p "$tmp/older"
printf '{\n  "version": "9.8.6"\n}\n' > "$tmp/older/package.json"
expect_error 'candidate built from another source version' \
    alma_version_candidate_release "$matching" "$tmp/older"
expect_error 'candidate with a bad path version' \
    alma_version_candidate_release "$store-alma-relay-only-dev" "$tmp/src"

# --- daily regression and the deliberate upgrade simulation ---------------

expect_value 'daily regression takes the source version' "$current" \
    "$(alma_version_daily "$current" 0.0.1)"
expect_value 'daily regression takes a future source version' "$future" \
    "$(alma_version_daily "$future" "$current")"
expect_value 'daily regression bumps a version equal to the base' "$future" \
    "$(alma_version_daily "$current" "$current")"
expect_value 'older source stays unchanged against a newer base' "$current" \
    "$(alma_version_daily "$current" "$future")"
expect_error 'daily regression rejects a bad base version' alma_version_daily "$current" dev
expect_error 'daily regression rejects a bad source version' \
    alma_version_daily dev "$current"

# Compare the complete MyGo linker metadata with the formal build.
mygo_flags() {
    sed -n 's/.*-ldflags="\([^"]*mygo.packageVersion=[^"]*\)".*/\1/p' "$1" | sed 's/[$]VERSION/$version/g'
}
formal=$(mygo_flags "$here/build-relay-linux.sh")
case "$formal" in
    *'mygo.packageVersion=$version'*'mygo.packageIdentifier=com.yetone.alma'*)
        expect_value 'daily MyGo flags match the formal build' "$formal" "$(mygo_flags "$here/gui-linux.sh")" ;;
    *) bad 'missing formal desktop version or identifier' ;;
esac

# --- no script pins a release ---------------------------------------------

pattern='alma-relay-only-[0-9]|packageVersion=[0-9]|alma-server [0-9]|ALMA_VERSION[ =]+[0-9]|0\.4\.[0-9]'
pinned=
for file in "$here"/*.sh "$here"/*.py "$here"/*.nix; do
    case "${file##*/}" in test-version.sh) continue ;; esac
    hits=$(grep -nE "$pattern" "$file" || true)
    [ -z "$hits" ] || pinned="$pinned
${file##*/}: $hits"
done
if [ -n "$pinned" ]; then
    bad "scripts pin an Alma release:$pinned"
else
    ok 'no script pins an Alma release'
fi

[ "$failed" -eq 0 ] || { echo 'version rules FAILED' >&2; exit 1; }
echo 'version rules passed'
