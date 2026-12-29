# Local integration fixture. The runtime and wrapper come from an installed Nix package.
{ base, stage, shell, coreutils, gnused, version }:
assert builtins.match "[0-9]+[.][0-9]+[.][0-9]+" version != null;
builtins.derivation {
  name = "alma-decision-test-${version}";
  system = builtins.currentSystem;
  builder = "${builtins.storePath shell}/bin/bash";
  PATH = "${builtins.storePath coreutils}/bin:${builtins.storePath gnused}/bin";
  runtime = builtins.storePath base;
  src = builtins.path { path = /. + stage; name = "alma-decision-binaries"; };
  args = [ "-euc" ''
    app="$out/libexec/alma"
    server="$app/alma-server"
    mkdir -p "$out/bin" "$server/go" "$server/lib"
    install -m755 "$src/alma" "$app/alma"
    install -m755 "$src/alma-server" "$src/alma-ask-human" "$server/go/"
    # The Go servers were built from this tree; refuse a bundle that claims
    # another release than the binaries it ships.
    [[ $("$src/alma-server" --build-version) == "${version}" ]]
    original="$runtime/libexec/alma/alma-server"
    for dir in runtime resources; do ln -s "$original/$dir" "$server/$dir"; done
    ln -s "$original/lib/node_modules" "$server/lib/node_modules"
    cp "$original/lib/package.json" "$server/lib/"
    cp "$src/server.mjs" "$src/"*.worker.js "$server/lib/"
    sed '1s/.*/alma-server ${version}/' "$original/VERSION" > "$server/VERSION"
    [[ $(head -n 1 "$server/VERSION") == "alma-server ${version}" ]]
    sed "s|$runtime/libexec/alma/alma\"|$app/alma\"|g" "$runtime/bin/alma-desktop" > "$out/bin/alma-desktop"
    grep_path="$app/alma"
    [[ $(tail -1 "$out/bin/alma-desktop") == *"$grep_path"* ]]
    chmod 755 "$out/bin/alma-desktop"
  '' ];
}
