#!/bin/sh
# Run from the repository root. No host service, network, or keychain access.
set -eu
[ "$(uname -s)" = Linux ] && [ "$(id -u)" != 0 ] || exit 1
command -v bwrap >/dev/null
bundle=$(mktemp -d "$PWD/scripts/ask-human/.p6-XXXXXXXX")
trap 'rm -rf -- "$bundle"' EXIT
trap 'exit 1' HUP INT TERM
export GOWORK=off GOPROXY=off
(
    cd server-go
    go build -buildvcs=false -o "$bundle/alma-server/go/alma-server" ./cmd/alma-server
    go build -buildvcs=false -o "$bundle/adapter" ./cmd/alma-ask-human
)
(
    cd desktop-native
    go test -race -buildvcs=false -c -tags decisionbundle -o "$bundle/alma" ./internal/sidecar
)
# Only expose runtime libraries. Root here is the invoking user in a fresh namespace.
set --
for path in /nix /lib /lib64 /usr/lib /usr/lib64; do
    if [ -d "$path" ]; then set -- "$@" --ro-bind "$path" "$path"; fi
done
bwrap --unshare-user --uid 0 --gid 0 --unshare-pid --unshare-net --die-with-parent \
    "$@" --ro-bind "$bundle" /bundle --proc /proc --dev /dev --tmpfs /work --chdir /work \
    --clearenv --setenv HOME /work --setenv TMPDIR /work --setenv ALMA_DATA_DIR /work/data \
    --setenv ALMA_DAEMON_NO_KEYCHAIN 1 /bundle/alma -test.v \
    -test.run '^TestDecisionDaemonBundle$' -test.count 5 -test.timeout 90s
