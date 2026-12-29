#!/bin/sh
# Build the opt-in minos package without activating a system generation.
set -eu
root=$(CDPATH= cd -- "$(dirname "$0")/../.." && pwd -P)
cd "$root"
. "$root/scripts/ask-human/version.sh"
work=$(mktemp -d "$root/.ask-human-build-XXXXXX")
trap 'rm -rf -- "$work"' EXIT
trap 'exit 1' HUP INT TERM
export GIT_CEILING_DIRECTORIES="$work" CGO_ENABLED=0
mkdir -p "$work/source" "$work/stage" "$work/src"
rsync -a --exclude=/.alma --exclude=/.git --exclude=/.alma-snapshots --exclude=/.ask-human-build-* \
    --exclude=/.pkg-run --exclude=/node_modules --exclude=/desktop-native/build \
    --exclude=/bin --exclude=/build --exclude='/.env*' "$root/" "$work/src/"
cd "$work/src"
version=$(alma_version_source "$PWD") || exit 1
export TMPDIR="$work" GOWORK=off
pnpm install --offline --frozen-lockfile --ignore-scripts
pnpm build:server
cp bin/server.mjs bin/*.worker.js "$work/stage/"
(cd desktop-native && go build -mod=mod -buildvcs=false -trimpath \
    -ldflags="-s -w -X github.com/egoist/mygo.packageName=Alma -X github.com/egoist/mygo.packageVersion=$version -X github.com/egoist/mygo.packageIdentifier=com.yetone.alma -X github.com/egoist/mygo.packageURLSchemes=alma" \
    -o "$work/stage/alma" .)
mv server-go "$work/source/"
cd "$work/source/server-go"
go mod tidy
go mod vendor
cd "$work"
out=$(nix-build --no-out-link --option substitute false -E '
  let pkgs = (builtins.getFlake "git+file:///dotnix").nixosConfigurations.minos.pkgs;
      p = pkgs.callPackage /etc/nixos/pkgs/alma/package.nix {
        relayOnly = true;
        askHuman = { source = ./source; stage = ./stage; };
      };
  in [ p p.tests.smoke ]')
# The recipe, not this script, names the candidate and picks the deb. Refuse a
# candidate whose path, resources or built version disagree with this tree.
pkg=$(printf '%s\n' "$out" | sed -n '1p')
[ -n "$pkg" ] || { echo 'nix-build returned no candidate package' >&2; exit 1; }
candidate=$(alma_version_candidate "$pkg") || exit 1
resources=$(alma_version_bundle "$pkg") || exit 1
alma_version_match 'candidate package name' "$version" "$candidate" || {
    echo 'update the candidate version in the Nix recipe to match package.json' >&2
    exit 1
}
alma_version_match 'bundled deb resources' "$version" "$resources"
smoke=$(printf '%s\n' "$out" | sed -n '2p')
case "$smoke" in
    /nix/store/*-alma-relay-only-"$version"-smoke) [ -f "$smoke" ] ;;
    *) echo 'missing or unexpected smoke output' >&2; exit 1 ;;
esac
lib="$pkg/libexec/alma/alma-server/lib"
for file in "$work/stage/server.mjs" "$work/stage/"*.worker.js; do
    cmp "$file" "$lib/${file##*/}"
done
alma_version_match 'current source' "$version" "$(alma_version_source "$root")"
printf '%s\n' "$out"
