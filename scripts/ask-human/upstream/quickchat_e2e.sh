#!/bin/sh
# go test -exec wrapper. The tests seed a fake provider, so even a loopback
# URL supplied by the caller must never reach the user's running server.
set -eu
base=${ALMA_GUI_BASE:-}
if [ -z "$base" ]; then
    desktop=$(command -v alma-desktop) || { echo 'set ALMA_GUI_BASE to a local Alma package' >&2; exit 1; }
    base=$(dirname "$(dirname "$(readlink -f "$desktop")")")
fi
server=$base/libexec/alma/alma-server
[ -x "$server/runtime/node" ] && [ -f "$server/lib/server.mjs" ] || {
    echo "missing Quick Chat E2E runtime in $server" >&2
    exit 1
}
binary=$1; shift
exec bwrap --unshare-user --unshare-net --unshare-pid --die-with-parent \
    --ro-bind /nix /nix --ro-bind /etc /etc --dev /dev --proc /proc --tmpfs /tmp \
    --ro-bind "$server" /server --ro-bind "$binary" /app.test --chdir /tmp --clearenv \
    --setenv HOME /tmp --setenv TMPDIR /tmp --setenv ALMA_DATA_DIR /tmp/data \
    --setenv ALMA_PORT 23571 --setenv ALMA_E2E_URL http://127.0.0.1:23571 \
    --setenv ALMA_E2E_SHOTS /tmp --setenv PATH /server/runtime \
    "$(readlink -f "$(command -v sh)")" -eu -c '
        /server/runtime/node /server/lib/server.mjs >server.log 2>&1 &
        pid=$!
        trap '\''kill "$pid" 2>/dev/null || true'\'' EXIT
        if ! /server/runtime/node -e "
            (async () => {
                for (let i = 0; i < 150; i++) {
                    const res = await fetch(process.env.ALMA_E2E_URL + \"/api/health\").catch(() => null)
                    if (res?.ok) return
                    await new Promise(resolve => setTimeout(resolve, 200))
                }
                process.exit(1)
            })()"; then
            while IFS= read -r line; do printf "%s\n" "$line"; done <server.log
            exit 1
        fi
        /app.test "$@"
    ' sh "$@"
