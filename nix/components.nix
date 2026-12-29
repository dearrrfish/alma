{ pkgs, src }:
let
  inherit (builtins.fromJSON (builtins.readFile (src + "/package.json"))) version;
  go = args: pkgs.buildGoModule ({
    inherit version src;
    env.CGO_ENABLED = "0";
  } // args);
  pnpm = pkgs.pnpm_10;
in rec {
  inherit version;
  desktop = go {
    pname = "alma-desktop";
    modRoot = "desktop-native";
    vendorHash = "sha256-Nor9CPK2kI7hQo3SUEb0LFhdGyRon8HtAZYdA8POcs0=";
    subPackages = [ "." ];
    doCheck = false;
    ldflags = [
      "-s" "-w"
      "-X github.com/egoist/mygo.packageName=Alma"
      "-X github.com/egoist/mygo.packageVersion=${version}"
      "-X github.com/egoist/mygo.packageIdentifier=com.yetone.alma"
      "-X github.com/egoist/mygo.packageURLSchemes=alma"
    ];
  };
  server = go {
    pname = "alma-relay-server";
    patches = [ ./relay-only.patch ];
    modRoot = "server-go";
    # Mirror the MCP SDK's indirect dependency in the sandbox, as go mod tidy does.
    postPatch = ''
      if ! grep -q 'golang.org/x/oauth2 ' server-go/go.mod; then
        echo 'require golang.org/x/oauth2 v0.30.0 // indirect' >> server-go/go.mod
        echo 'golang.org/x/oauth2 v0.30.0 h1:dnDm7JmhM45NNpd8FDDeLhK6FwqbOf4MLCM9zb1BOHI=' >> server-go/go.sum
        echo 'golang.org/x/oauth2 v0.30.0/go.mod h1:B++QgG3ZKulg6sRPGD/mqlHQs5rB3Ml9erfeDY7xKlU=' >> server-go/go.sum
      fi
    '';
    vendorHash = "sha256-e/qga7lgcCU1DGd9z/O58tG4vE4Omes7CO7M4kZUh4M=";
    subPackages = [ "cmd/alma-server" "cmd/alma-ask-human" ];
    ldflags = [ "-s" "-w" "-X main.buildVersion=${version}" ];
  };
  pnpmDeps = pkgs.fetchPnpmDeps {
    pname = "alma-server";
    inherit version pnpm src;
    fetcherVersion = 3;
    hash = "sha256-tNcGkkoq1sNFCziholsHlF6vkhPuRzZQa3O+J8A1sp0=";
  };
  node = pkgs.stdenvNoCC.mkDerivation {
    pname = "alma-node-server";
    inherit version src pnpmDeps;
    nativeBuildInputs = [ pkgs.nodejs pnpm pkgs.pnpmConfigHook ];
    buildPhase = "pnpm build:server";
    installPhase = ''install -Dm644 -t "$out" bin/server.mjs bin/*.worker.js'';
  };
}
