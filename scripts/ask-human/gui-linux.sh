#!/bin/sh
# Isolated X11 and Wayland GUI regression for a Linux x86_64 Nix install. It does not touch
# the running Alma, the user session, or the installed package.
set -eu
[ "$(uname -s)" = Linux ] && [ "$(uname -m)" = x86_64 ] || {
    echo 'requires Linux x86_64' >&2; exit 1
}
for tool in bwrap python3; do
    command -v "$tool" >/dev/null || { echo "missing $tool" >&2; exit 1; }
done
ROOT=$(CDPATH= cd -- "$(dirname "$0")/../.." && pwd)
. "$ROOT/scripts/ask-human/version.sh"
BASH_BIN=$(readlink -f "$(command -v bash)")
CORE_BIN=$(dirname "$(readlink -f "$(command -v cp)")")
SED_BIN=$(readlink -f "$(command -v sed)")
PY=$(readlink -f "$(command -v python3)")
VERSION=
if [ -z "${ALMA_GUI_CANDIDATE:-}" ]; then
    for tool in nix-build rsync pnpm; do
        command -v "$tool" >/dev/null || { echo "missing $tool" >&2; exit 1; }
    done
    GO=${ALMA_GUI_GO:-$(command -v go 2>/dev/null || true)}
    if [ -z "$GO" ]; then
        GO=$(ls /nix/store/*-go-1.27.3/bin/go 2>/dev/null | head -n 1 || true)
    fi
    [ -n "$GO" ] || { echo 'Go 1.27.3 not found; set ALMA_GUI_GO' >&2; exit 1; }
    BASE=${ALMA_GUI_BASE:-}
    if [ -z "$BASE" ]; then
        profile=/etc/profiles/per-user/$(id -un)/bin/alma-desktop
        [ -e "$profile" ] || profile=$(command -v alma-desktop 2>/dev/null || true)
        [ -n "$profile" ] || { echo 'set ALMA_GUI_BASE to an installed Alma package' >&2; exit 1; }
        BASE=$(dirname "$(dirname "$(readlink -f "$profile")")")
    fi
    for path in "$BASE/libexec/alma/alma" "$BASE/libexec/alma/alma-server/lib/server.mjs" \
        "$BASE/libexec/alma/alma-server/runtime/alma-server"; do
        [ -e "$path" ] || { echo "incomplete base package: $path" >&2; exit 1; }
    done
    # The daily regression builds from this tree, so the source package.json
    # names the release. It only bumps that version when the installed base
    # already carries it, keeping the deliberate upgrade simulation.
    if [ -n "${ALMA_GUI_VERSION:-}" ]; then
        alma_version_valid "$ALMA_GUI_VERSION" || {
            echo "invalid ALMA_GUI_VERSION: $ALMA_GUI_VERSION" >&2; exit 1
        }
        VERSION=$ALMA_GUI_VERSION
    else
        SOURCE_VERSION=$(alma_version_source "$ROOT") || exit 1
        BASE_VERSION=$(alma_version_bundle "$BASE") || exit 1
        VERSION=$(alma_version_daily "$SOURCE_VERSION" "$BASE_VERSION") || exit 1
    fi
fi
find_bin() {
    for path in /nix/store/*-"$1"-*/bin/"$2"; do
        [ -x "$path" ] && { printf '%s\n' "$path"; return; }
    done
    echo "missing $1 ($2)" >&2
    exit 1
}
mode=${ALMA_GUI_MODE:-x11}
case "$mode" in
    wayland|wayland-deny)
        : "${ALMA_GUI_CANDIDATE:?Wayland requires a relay-only candidate}"
        SWAY=${ALMA_GUI_SWAY:-$(find_bin sway-unwrapped sway)}
        WTYPE=${ALMA_GUI_WTYPE:-$(find_bin wtype wtype)}
        printf 'Sway %s\nwtype %s\n' "$SWAY" "$WTYPE"
        ;;
    x11) ;;
    *) exit 2 ;;
esac
test_path=$CORE_BIN
X11= XTST=
FONT=$(ls /nix/store/*-fontconfig-conf/etc/fonts/fonts.conf 2>/dev/null | head -n 1 || true)
[ -n "$FONT" ] || { echo 'missing fontconfig configuration' >&2; exit 1; }
pick_lib() {
    "$PY" - "$1" "$2" <<'PY'
import glob, sys
for path in glob.glob(f'/nix/store/*-{sys.argv[1]}-*/lib/{sys.argv[2]}'):
    with open(path, 'rb') as f:
        header = f.read(5)
    if header[:4] == b'\x7fELF' and header[4] == 2:
        print(path)
        break
else:
    raise SystemExit(f'missing 64-bit {sys.argv[2]}')
PY
}
if [ "$mode" = x11 ]; then
    XVFB=$(find_bin xvfb Xvfb)
    XWIN=$(find_bin xwininfo xwininfo)
    X11=$(pick_lib libx11 libX11.so.6)
    XTST=$(pick_lib libxtst libXtst.so.6)
    test_path="$CORE_BIN:$(dirname "$XVFB"):$(dirname "$XWIN")"
    set -- "$XVFB" "$XWIN" "$X11" "$XTST"
else
    set -- "$SWAY" "$WTYPE"
fi
# Run a complete relay-only output with the original launcher and guard.
if [ -n "${ALMA_GUI_CANDIDATE:-}" ]; then
    PKG=$(realpath -e "$ALMA_GUI_CANDIDATE")
    case "$PKG" in
        /nix/store/*-alma-relay-only-*) ;;
        *) echo 'ALMA_GUI_CANDIDATE must be a relay-only package in the Nix store' >&2; exit 1 ;;
    esac
    # A formal candidate has to be the release it claims: the store path name,
    # the deb resources and the source tree must all name the same version.
    VERSION=$(alma_version_candidate_release "$PKG" "$ROOT") || exit 1
    if [ -n "${ALMA_GUI_VERSION:-}" ]; then
        alma_version_match 'ALMA_GUI_VERSION' "$VERSION" "$ALMA_GUI_VERSION"
    fi
    grep -Fq relay-guard.py "$PKG/bin/alma-desktop"
    # A fresh /nix/store keeps the ancestors of the copied package root-owned
    # in this namespace. Bind dependencies at their original absolute paths.
    deps=$(nix-store -qR "$PKG" $(printf '%s\n' "$BASH_BIN" "$CORE_BIN" "$PY" "$FONT" "$@" | cut -d/ -f1-4))
    set -- --clearenv --dir /nix --dir /nix/store
    if [ "$mode" != x11 ]; then
        set -- "$@" --setenv SWAY "$SWAY" --setenv WTYPE "$WTYPE" --setenv ALMA_GUI_MODE "$mode"
    fi
    for dep in $deps; do
        case "$mode:$dep" in wayland-deny:*-gtk-layer-shell-*) continue ;; esac
        [ "$dep" = "$PKG" ] || set -- "$@" --ro-bind "$dep" "$dep"
    done
    exec bwrap --unshare-user --uid 0 --gid 0 --unshare-pid --unshare-net --cap-add CAP_NET_ADMIN --die-with-parent \
        "$@" --ro-bind /etc /etc --dir /bin --ro-bind "$BASH_BIN" /bin/sh --proc /proc --dev /dev \
        --tmpfs /tmp --tmpfs /work --ro-bind "$PKG" /pkg --ro-bind "$ROOT/scripts/ask-human" /repo/scripts/ask-human \
        --chdir /work --setenv PATH "$test_path" \
        --setenv HOME /work --setenv TMPDIR /work --setenv LANG C.UTF-8 --setenv XDG_CONFIG_HOME /work/config \
        --setenv XDG_DATA_HOME /work/share --setenv XDG_CACHE_HOME /work/cache --setenv XDG_STATE_HOME /work/state \
        --setenv NIX_BUILD_TOP /work --setenv ALMA_GUI_ISOLATED 1 --setenv ALMA_GUI_PRIVATE_LOOPBACK 1 \
        --setenv package "$PKG" --setenv client /repo/scripts/ask-human/concurrent.py --setenv out /work/result \
        --setenv ALMA_VERSION "$VERSION" --setenv X11 "$X11" --setenv Xtst "$XTST" --setenv FONTCONFIG_FILE "$FONT" \
        "$BASH_BIN" -euc '
cp -r /pkg "$package"
chmod -R go-w "$package"
. /repo/scripts/ask-human/version.sh
alma_version_check_binaries "$1" "$package" "$ALMA_VERSION"
exec "$1" /repo/scripts/ask-human/check-gui.py
' _ "$PY"
fi
STAGE=$(mktemp -d "$ROOT/scripts/ask-human/.gui-stage-XXXXXX")
SRC=$(mktemp -d "$ROOT/scripts/ask-human/.gui-src-XXXXXX")
cleanup() { rm -rf -- "$STAGE" "$SRC"; }
trap cleanup EXIT HUP INT TERM
if [ ! -f "$ROOT/bin/server.mjs" ]; then
    rsync -a --exclude=/.git --exclude=/.p7-run --exclude=/node_modules \
        --exclude=/.alma-snapshots --exclude=/scripts/ask-human/.gui-* \
        --exclude=/bin --exclude=/desktop-native/build "$ROOT/" "$SRC/"
    (
        cd "$SRC"
        GIT_CEILING_DIRECTORIES="$SRC" pnpm install --offline --frozen-lockfile --ignore-scripts
        GIT_CEILING_DIRECTORIES="$SRC" pnpm build:server
    )
    SERVER_BIN="$SRC/bin"
else
    SERVER_BIN="$ROOT/bin"
fi
cp "$SERVER_BIN/server.mjs" "$SERVER_BIN/"*.worker.js "$STAGE/"
(
    cd "$ROOT/server-go"
    CGO_ENABLED=0 "$GO" build -buildvcs=false -trimpath -ldflags="-s -w -X main.buildVersion=$VERSION" -o "$STAGE/alma-server" ./cmd/alma-server
    CGO_ENABLED=0 "$GO" build -buildvcs=false -trimpath -ldflags="-s -w -X main.buildVersion=$VERSION" -o "$STAGE/alma-ask-human" ./cmd/alma-ask-human
)
(
    cd "$ROOT/desktop-native"
    CGO_ENABLED=0 "$GO" build -buildvcs=false -trimpath -ldflags="-s -w -X github.com/egoist/mygo.packageName=Alma -X github.com/egoist/mygo.packageVersion=$VERSION -X github.com/egoist/mygo.packageIdentifier=com.yetone.alma -X github.com/egoist/mygo.packageURLSchemes=alma" \
        -o "$STAGE/alma" .
)
PKG=$(nix-build --option substitute false --no-out-link "$ROOT/scripts/ask-human/test-bundle.nix" \
    --argstr stage "$STAGE" --argstr version "$VERSION" --argstr base "$BASE" \
    --argstr shell "$(dirname "$(dirname "$BASH_BIN")")" \
    --argstr coreutils "$(dirname "$CORE_BIN")" \
    --argstr gnused "$(dirname "$(dirname "$SED_BIN")")")
bwrap --unshare-user --uid 0 --gid 0 --unshare-pid --unshare-net --cap-add CAP_NET_ADMIN --die-with-parent \
    --ro-bind /nix /nix --ro-bind /etc /etc --dir /bin --ro-bind "$BASH_BIN" /bin/sh \
    --proc /proc --dev /dev --tmpfs /tmp --tmpfs /work --tmpfs /bundle \
    --ro-bind "$PKG" /pkg --ro-bind "$ROOT/scripts/ask-human" /repo/scripts/ask-human \
    --chdir /work --clearenv \
    --setenv PATH "$CORE_BIN:$(dirname "$XVFB"):$(dirname "$XWIN"):$(dirname "$SED_BIN")" \
    --setenv HOME /work --setenv TMPDIR /work --setenv LANG C.UTF-8 \
    --setenv NIX_BUILD_TOP /work --setenv ALMA_GUI_ISOLATED 1 --setenv ALMA_GUI_PRIVATE_LOOPBACK 1 \
    --setenv package /bundle --setenv client /repo/scripts/ask-human/concurrent.py --setenv out /work/result \
    --setenv ALMA_VERSION "$VERSION" \
    --setenv X11 "$X11" --setenv Xtst "$XTST" --setenv FONTCONFIG_FILE "$FONT" \
    "$BASH_BIN" -euc '
cp -r /pkg/. /bundle/
chown -R 0:0 /bundle
chmod -R u+w /bundle
"$2" -i "/relay-guard.py/d; /^exec .*libexec\/alma\/alma\"/d" /bundle/bin/alma-desktop
printf "%s\n" "exec \"/bundle/libexec/alma/alma\" \"\$@\"" >> /bundle/bin/alma-desktop
chmod 555 /bundle/bin/alma-desktop
chmod -R go-w /bundle
. /repo/scripts/ask-human/version.sh
alma_version_check_binaries "$1" "$package" "$ALMA_VERSION"
exec "$1" /repo/scripts/ask-human/check-gui.py
' _ "$PY" "$SED_BIN"
