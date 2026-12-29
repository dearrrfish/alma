# Adapted from dotnix pkgs/alma. Use the matching release for runtime resources,
# native Node modules and CLI. Build the desktop and both backends from this tree.
{ lib
, stdenv
, systemd
, fetchurl
, runCommand
, autoPatchelfHook
, binutils
, components
, dpkg
, glibc
, iproute2
, makeWrapper
, patchelf
, python3
, wrapGAppsHook3
, alsa-lib
, atk
, cairo
, ffmpeg_8
, fontconfig
, gdk-pixbuf
, glib
, gsettings-desktop-schemas
, gtk-layer-shell
, gtk3
, harfbuzz
, libayatana-appindicator
, libdbusmenu-gtk3
, libepoxy
, libglvnd
, libpulseaudio
, libsecret
, libsoup_3
, libX11
, libXext
, libXfixes
, libXScrnSaver
, libXtst
, lsof
, mesa
, pango
, procps
, webkitgtk_4_1
, xdg-utils
}:

if !(stdenv.hostPlatform.isLinux && stdenv.hostPlatform.isx86_64) then
  null
else
  let
    # The native window loads these libraries via dlopen instead of DT_NEEDED.
    desktopLibraries = [
      alsa-lib
      atk
      cairo
      ffmpeg_8
      fontconfig
      gdk-pixbuf
      glib
      gtk-layer-shell
      gtk3
      harfbuzz
      libayatana-appindicator
      libdbusmenu-gtk3
      libepoxy
      libglvnd
      libpulseaudio
      libsecret
      libsoup_3
      libX11
      libXext
      libXfixes
      libXScrnSaver
      libXtst
      mesa
      pango
      webkitgtk_4_1
    ];
    # Both launchers can attach to an existing backend. The stock and patched
    # servers share a version, and only daemons report execPath in /api/health.
    inherit (components) desktop server node version;
    guard = builtins.toFile "relay-guard.py" (builtins.replaceStrings
      [ "0.4.3080" "0\\.4\\.3080" ] [ version (lib.escapeRegex version) ]
      (builtins.readFile ./relay-guard.py));
    relayGuard = ''
      if [[ ! $ALMA_PORT =~ ^[1-9][0-9]{0,4}$ ]] || (( ALMA_PORT > 65535 )); then
        echo "Invalid ALMA_PORT" >&2
        exit 1
      fi
      if [[ ! -x $relayServer || ! -x $serverDir/runtime/alma-server || ! -f $serverDir/lib/server.mjs ]]; then
        echo 'Alma relay-only: incomplete server bundle' >&2
        exit 1
      fi
      export ALMA_API_URL="http://127.0.0.1:$ALMA_PORT"
      # fa6ClaimInfo can restart an installed daemon even on an empty port.
      ${python3}/bin/python3 -I ${guard} "$serverDir" ${systemd}/bin/systemctl ${iproute2}/bin/ss || exit 1
    '';
    relayWrapperArgs = ''
      almaWrapperArgs+=(
        --set ALMA_GO_SERVER 1
        --unset ALMA_SERVER_CMD
        --unset ALMA_SERVER_HOME
        --unset ALMA_GO_ROUTES
        --unset ALMA_GO_CHROME_RELAY_URL
        --unset ALMA_NODE_BIN
        --unset ALMA_NODE_SERVER
        --unset ALMA_NODE_PORT
        --unset ALMA_DAEMON
        --unset ALMA_DAEMON_BUNDLE
        --unset ALMA_DAEMON_PLATFORM
        --unset ALMA_NODE_CHROME_READ
        --unset ALMA_NODE_CHROME_LIVE
        --unset ALMA_NODE_CHROME_RELAY_TOOLS
        --set-default ALMA_PORT 23001
        --unset ALMA_NODE_RELAY_SYNC
        --unset ALMA_GO_MOBILE_RELAY_URL
        --unset ALMA_GO_RELAY_SYNC
        --run "serverDir=$out/libexec/alma/alma-server"
        --run "relayServer=$out/libexec/alma/alma-server/go/alma-server"
        --run ${lib.escapeShellArg relayGuard}
      )
    '';
    tools = lib.makeBinPath [
      libsecret
      lsof
      procps
      xdg-utils
    ];
  in
  stdenv.mkDerivation (finalAttrs: {
    pname = "alma-relay-only";
    inherit version;

    src = fetchurl {
      url = "https://github.com/yetone/alma-releases/releases/download/v${finalAttrs.version}/alma-${finalAttrs.version}-linux-amd64.deb";
      hash = "sha256-qqSwo97TEU+jEWNFXFoDhla07nAjZLZP446vMoDGIJw=";
    };

    nativeBuildInputs = [
      autoPatchelfHook
      dpkg
      makeWrapper
      (python3.withPackages (ps: [ ps.pyelftools ]))
      wrapGAppsHook3
    ];

    buildInputs = desktopLibraries ++ [
      stdenv.cc.cc.lib
      gsettings-desktop-schemas
    ];

    # Keep upstream's $ORIGIN RUNPATHs for bundled native modules (sharp,
    # onnxruntime) and make found in-bundle dependencies relocatable.
    autoPatchelfFlags = [
      "--preserve-origin"
      "--relativize-rpath"
    ];

    dontConfigure = true;
    dontBuild = true;
    # The bundle has many executable JS/shell files under libexec; wrap only
    # the two entry points explicitly in postFixup.
    dontWrapGApps = true;

    unpackPhase = ''
      runHook preUnpack
      dpkg-deb -x "$src" .
      runHook postUnpack
    '';

    installPhase = ''
      runHook preInstall

      bundleDir="$out/libexec/alma"
      mkdir -p "$bundleDir" "$out/bin" "$out/share"
      cp -a opt/alma/. "$bundleDir/"
      chmod -R u+w "$bundleDir"

      # Disable upstream's native/package/self updaters in the immutable store.
      rm -f "$bundleDir/app-update.yml" "$bundleDir/package-type"

      # utf-8-validate ships both glibc and musl prebuilds; NixOS uses glibc.
      rm -f "$bundleDir/alma-server/lib/node_modules/utf-8-validate/prebuilds/linux-x64/utf-8-validate.musl.node"

      cp -a usr/share/. "$out/share/"
      substituteInPlace "$out/share/applications/alma.desktop" \
        --replace-fail 'Exec=/opt/alma/alma %U' "Exec=$out/bin/alma-desktop %U"

      install -Dm644 "$bundleDir/THIRD_PARTY_NOTICES.md" \
        "$out/share/doc/alma/THIRD_PARTY_NOTICES.md"

      runHook postInstall
    '';

    preFixup = ''
      almaWrapperArgs=(
        --set ALMA_FA6_NO_CLI 1
        --set ALMA_HERDR_AUTOSTART 0
        --set ALMA_AUTO_UPDATE 0
        --unset ALMA_SERVER_VERSIONS
        --set ALMA_TOOL_APPROVAL ask
        --set ALMA_POSTHOG_KEY " "
        --suffix PATH : "${tools}"
      )

      ${relayWrapperArgs}# patchelf does not update DT_VERDEF when it moves .gnu.version_d
      # (bun then segfaults because DT_VERDEF points into .dynsym). Run after
      # autoPatchelfPostFixup, which is registered before preFixup.
      fixAlmaVerdef() {
        # VERIFY: patchelf moves the Go binary's dynamic table into a read-only
        # segment when adding RUNPATH. Restore it and patch only its interpreter.
        cp ${desktop}/bin/desktop-native "$out/libexec/alma/alma"
        chmod u+w "$out/libexec/alma/alma"
        patchelf --set-interpreter "${glibc}/lib/ld-linux-x86-64.so.2" "$out/libexec/alma/alma"
        python3 ${./fix-verdef.py} "$out/libexec/alma/alma-server/resources/bun/bun"
      }
      postFixupHooks+=(fixAlmaVerdef)
    '';

    postFixup = ''
      makeShellWrapper "$out/libexec/alma/alma" "$out/bin/alma-desktop" \
        "''${gappsWrapperArgs[@]}" "''${almaWrapperArgs[@]}" \
        --prefix LD_LIBRARY_PATH : "${lib.makeLibraryPath desktopLibraries}"

      makeShellWrapper "$out/libexec/alma/alma-server/resources/bun/bun" "$out/bin/alma" \
        "''${almaWrapperArgs[@]}" \
        --add-flag "$out/libexec/alma/alma-server/resources/cli/alma"
    '';

    postInstall = ''
      # The CLI's daemon install --bundle can select an arbitrary Node-only
      # bundle independently of ALMA_GO_SERVER. Keep this variant sidecar-only.
      substituteInPlace "$bundleDir/alma-server/resources/cli/alma" \
        --replace-fail "if (cmd === 'daemon') {" \
          "if (cmd === 'daemon') { console.error('Alma relay-only: use the bundled sidecar'); process.exit(1);"
      server="$bundleDir/alma-server/go/alma-server"
      install -m755 ${server}/bin/alma-server "$server"
      install -m755 ${server}/bin/alma-ask-human "$bundleDir/alma-server/go/"
        install -m644 ${node}/server.mjs ${node}/*.worker.js "$bundleDir/alma-server/lib/"
        grep -Fxq 'alma-server ${finalAttrs.version}' "$bundleDir/alma-server/VERSION"
      grep -aFq ALMA_RELAY_ONLY_V1 "$server"
      test "$(timeout 5s "$server" --relay-only)" = ALMA_RELAY_ONLY_V1
    '';

    passthru.relayServer = server;
    passthru.tests.smoke =
      runCommand "${finalAttrs.pname}-${finalAttrs.version}-smoke"
        {
          nativeBuildInputs = [
            binutils
            glibc.bin
            patchelf
          ];
        }
        ''
          set -eu

          export HOME="$(mktemp -d)"
          export XDG_CACHE_HOME="$HOME/.cache"
          export XDG_CONFIG_HOME="$HOME/.config"
          export XDG_DATA_HOME="$HOME/.local/share"
          export XDG_STATE_HOME="$HOME/.local/state"
          mkdir -p "$XDG_CACHE_HOME" "$XDG_CONFIG_HOME" "$XDG_DATA_HOME" "$XDG_STATE_HOME"

          pkg=${finalAttrs.finalPackage}
          bundle="$pkg/libexec/alma"
          wrapper="$pkg/bin/alma-desktop"
          cliWrapper="$pkg/bin/alma"

          test -x "$bundle/alma"
          test -z "$(patchelf --print-rpath "$bundle/alma")"
          test -x "$bundle/alma-server/go/alma-server"
          test -x "$bundle/alma-server/go/alma-ask-human"
            cmp "$bundle/alma-server/go/alma-ask-human" ${server}/bin/alma-ask-human
            cmp "$bundle/alma-server/lib/server.mjs" ${node}/server.mjs
          test -x "$bundle/alma-server/runtime/alma-server"
          test -L "$bundle/alma-server/runtime/node"
          test "$(readlink "$bundle/alma-server/runtime/node")" = "alma-server"
          test -x "$bundle/alma-server/resources/bun/bun"
          test -x "$bundle/alma-server/resources/uv/uv"
          test -x "$bundle/alma-server/resources/rtk/rtk"
          test -x "$bundle/alma-server/resources/lark-cli/lark-cli"
          test -x "$bundle/alma-server/resources/cli/alma"
          test -f "$bundle/alma-server/resources/cli/tui.mjs"
          test -f "$bundle/alma-server/lib/server.mjs"
          test -f "$bundle/alma-server/lib/tui.mjs"
          test -f "$bundle/THIRD_PARTY_NOTICES.md"
          test -f "$pkg/share/doc/alma/THIRD_PARTY_NOTICES.md"

          # Updaters are disabled in the store, and the musl prebuild is gone.
          test ! -e "$bundle/app-update.yml"
          test ! -e "$bundle/package-type"
          test ! -e "$bundle/alma-server/lib/node_modules/utf-8-validate/prebuilds/linux-x64/utf-8-validate.musl.node"

          # Launchers are generated wrappers, not store symlinks.
          test -x "$wrapper"
          test -x "$cliWrapper"
          test ! -L "$wrapper"
          test ! -L "$cliWrapper"
          grep -Fq "$bundle/alma" "$wrapper"
          grep -Fq "$bundle/alma-server/resources/bun/bun" "$cliWrapper"
          grep -Fq "$bundle/alma-server/resources/cli/alma" "$cliWrapper"

          # Normalize makeShellWrapper quoting for the relay-only package.
          tr -d "'" < "$wrapper" > "$HOME/wrapper.env"
          for launcher in "$wrapper" "$cliWrapper"; do
            grep -Fq "ALMA_GO_SERVER='1'" "$launcher"
            grep -Fq 'unset ALMA_SERVER_CMD' "$launcher"
            grep -Fq 'unset ALMA_GO_ROUTES' "$launcher"
          done
          export ALMA_GO_SERVER=0 ALMA_SERVER_CMD=/invalid ALMA_GO_ROUTES=off
          if "$cliWrapper" daemon install --bundle /invalid --dry-run 2> "$HOME/daemon.err"; then
            exit 1
          fi
          grep -Fq 'Alma relay-only: use the bundled sidecar' "$HOME/daemon.err"
          # Hold a foreign listener open throughout both launcher checks.
          ${python3}/bin/python - "$wrapper" "$cliWrapper" <<'PY'
          import os, socket, subprocess, sys
          with socket.socket() as listener:
              listener.bind(('127.0.0.1', 0))
              listener.listen()
              os.environ['ALMA_PORT'] = str(listener.getsockname()[1])
              for launcher, flag in zip(sys.argv[1:], ['--self-test', '--help']):
                  result = subprocess.run([launcher, flag], capture_output=True, timeout=10)
                  if result.returncode != 1 or b'stop the existing server' not in result.stderr:
                      raise SystemExit(f'foreign listener check failed: {result!r}')
          PY
          grep -aFq "ALMA_FA6_NO_CLI" "$bundle/alma"
          grep -Fq "ALMA_FA6_NO_CLI=1" "$HOME/wrapper.env"
          grep -Fq "ALMA_HERDR_AUTOSTART=0" "$HOME/wrapper.env"
          grep -Fq "ALMA_AUTO_UPDATE=0" "$HOME/wrapper.env"
          grep -Fq "ALMA_TOOL_APPROVAL=ask" "$HOME/wrapper.env"
          grep -aFq "ALMA_POSTHOG_KEY= " "$HOME/wrapper.env"
          grep -Fq 'PATH' "$wrapper"
          # Shell wrappers append PATH components individually.
          IFS=: read -r -a toolDirs <<< "${tools}"
          for dir in "''${toolDirs[@]}"; do
            grep -Fq "$dir" "$wrapper"
            grep -Fq "$dir" "$cliWrapper"
          done
          if grep -Fq 'LD_LIBRARY_PATH' "$cliWrapper"; then
            echo "CLI inherited desktop libraries" >&2
            exit 1
          fi

          desktop="$pkg/share/applications/alma.desktop"
          test -f "$desktop"
          grep -Fxq "Exec=$wrapper %U" "$desktop"
          grep -Fxq 'Icon=alma' "$desktop"
          test -f "$pkg/share/icons/hicolor/256x256/apps/alma.png"
          test -f "$pkg/share/icons/hicolor/512x512/apps/alma.png"

          # These dlopen targets do not appear in ldd output.
          grep -aFq 'LD_LIBRARY_PATH' "$wrapper"
          IFS=: read -r -a rpathDirs <<< "${lib.makeLibraryPath desktopLibraries}"
          for dir in "''${rpathDirs[@]}"; do
            test -d "$dir"
          done
          for soname in \
            libglib-2.0.so.0 libgobject-2.0.so.0 libgio-2.0.so.0 \
            libgdk-3.so.0 libgtk-3.so.0 libcairo.so.2 libgdk_pixbuf-2.0.so.0 \
            libwebkit2gtk-4.1.so.0 libjavascriptcoregtk-4.1.so.0 libsoup-3.0.so.0 \
            libatk-1.0.so.0 libepoxy.so.0 libfontconfig.so.1 libharfbuzz.so.0 \
            libpango-1.0.so.0 libpangocairo-1.0.so.0 libpangoft2-1.0.so.0 \
            libX11.so.6 libXext.so.6 libXfixes.so.3 libXss.so.1 libXtst.so.6 \
            libsecret-1.so.0 libpulse.so.0 libpulse-simple.so.0 libasound.so.2 \
            libEGL.so.1 libgtk-layer-shell.so.0 libayatana-appindicator3.so.1 \
            libdbusmenu-gtk3.so.4 libdbusmenu-glib.so.4 libavcodec.so.62; do
            found=0
            for dir in "''${rpathDirs[@]}"; do
              if [ -e "$dir/$soname" ]; then
                found=1
                break
              fi
            done
            if [ "$found" -ne 1 ]; then
              echo "alma RPATH does not resolve dlopen library $soname" >&2
              exit 1
            fi
          done

          # Every ELF in the bundle must be x86_64, use Nix's dynamic linker and
          # have no unresolved NEEDED dependencies.
          elfCount=0
          while IFS= read -r -d "" elf; do
            if ! readelf -h "$elf" >/dev/null 2>&1; then
              continue
            fi
            elfCount=$((elfCount + 1))
            machine="$(readelf -h "$elf" | sed -n 's/^ *Machine: *//p')"
            if [ "$machine" != "Advanced Micro Devices X86-64" ]; then
              echo "$elf has unexpected machine: $machine" >&2
              exit 1
            fi
            interp="$(readelf -l "$elf" 2>/dev/null | sed -n 's/.*Requesting program interpreter: \(.*\)]/\1/p')"
            if [ -n "$interp" ]; then
              case "$interp" in
                /nix/store/*) ;;
                *)
                  echo "$elf has non-store interpreter: $interp" >&2
                  exit 1
                  ;;
              esac
              test -x "$interp"
            fi
            if readelf -d "$elf" | grep -Fq "(NEEDED)"; then
              if ! "${glibc.bin}/bin/ldd" "$elf" > "$HOME/ldd.out" 2>&1; then
                echo "ldd failed for $elf" >&2
                cat "$HOME/ldd.out" >&2
                exit 1
              fi
              if grep -q 'not found' "$HOME/ldd.out"; then
                echo "unresolved dependency in $elf" >&2
                cat "$HOME/ldd.out" >&2
                exit 1
              fi
            fi
            if patchelf --print-needed "$elf" > "$HOME/needed.out" 2>/dev/null; then
              if grep -q 'libc\.musl' "$HOME/needed.out"; then
                echo "$elf depends on musl libc" >&2
                exit 1
              fi
            fi
            if patchelf --print-rpath "$elf" > "$HOME/rpath.out" 2>/dev/null; then
              case "$(cat "$HOME/rpath.out")" in
                *"/lib64"* | *"/opt/alma"* | *"/usr/lib"*)
                  echo "$elf has a non-Nix RPATH: $(cat "$HOME/rpath.out")" >&2
                  exit 1
                  ;;
              esac
            fi
          done < <(find "$bundle" -type f \( \
            -name '*.node' -o -name '*.so' -o -name '*.so.*' \
            -o -name 'alma' -o -name 'bun' -o -name 'uv' -o -name 'rtk' \
            -o -name 'lark-cli' -o -name 'alma-server' -o -name 'alma-ask-human' \) -print0 | sort -z)

          if [ "$elfCount" -lt 21 ]; then
            echo "expected at least 21 ELF files, found $elfCount" >&2
            exit 1
          fi

          # Upstream's non-graphical self-test starts the bundled sidecar on a
          # private loopback port inside the build sandbox (desktop-native/selftest.go).
          export ALMA_SELFTEST_DATA_DIR="$HOME/probe"
          timeout 120s "$wrapper" --self-test > "$HOME/report.json" || {
            cat "$HOME/report.json" >&2
            exit 1
          }
          grep -Fq '"ok": true' "$HOME/report.json"
          grep -Fq '"bundled": true' "$HOME/report.json"
          grep -Fq '"update": "nupdate: not a packaged native build"' "$HOME/report.json"
          grep -Fq '"status": 200' "$HOME/report.json"
          grep -Fq '"version": "${finalAttrs.version}"' "$HOME/report.json"

          grep -Fq "\"$bundle/alma-server/go/alma-server\"" "$HOME/report.json"
            cmp "$bundle/alma-server/go/alma-server" ${server}/bin/alma-server
          # Check the individual runtimes too.
          bunVersion="$("$bundle/alma-server/resources/bun/bun" --version)"
          case "$bunVersion" in
            [0-9]*.[0-9]*.[0-9]*) ;;
            *)
              echo "unexpected bun version: $bunVersion" >&2
              exit 1
              ;;
          esac

          uvVersion="$("$bundle/alma-server/resources/uv/uv" --version)"
          case "$uvVersion" in
            uv\ [0-9]*.[0-9]*.[0-9]*) ;;
            *)
              echo "unexpected uv version: $uvVersion" >&2
              exit 1
              ;;
          esac

          nodeVersion="$("$bundle/alma-server/runtime/alma-server" --version)"
          if [ "$nodeVersion" != "v24.24.0" ]; then
            echo "unexpected bundled node version: $nodeVersion" >&2
            exit 1
          fi

          goVersion="$("$bundle/alma-server/go/alma-server" --build-version)"
          if [ "$goVersion" != "${finalAttrs.version}" ]; then
            echo "unexpected Go server version: $goVersion" >&2
            exit 1
          fi

          # The CLI's --version asks a running Alma, so exercise --help instead.
          cliHelp="$("$cliWrapper" --help)"
          case "$cliHelp" in
            *"Usage:"*alma*) ;;
            *)
              echo "unexpected CLI help: $cliHelp" >&2
              exit 1
              ;;
          esac

          echo "alma smoke test passed: $elfCount ELF files checked"
          touch "$out"
        '';

    meta = {
      description = "AI agent harness and GUI client for herdr";
      homepage = "https://github.com/yetone/alma";
      license = lib.licenses.mit;
      sourceProvenance = [ lib.sourceTypes.binaryNativeCode ];
      mainProgram = "alma-desktop";
      platforms = [ "x86_64-linux" ];
    };
  })
