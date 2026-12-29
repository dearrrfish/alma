"""Check the native 0.4.3080 daemon before either launcher can claim it."""

import filecmp
import json
import os
from pathlib import Path
import re
import stat
import subprocess
import sys

NAME = "alma-server.service"
SERVER = "go/alma-server"
NODE = "runtime/alma-server"
SCRIPT = "lib/server.mjs"
STORE = r"/nix/store/[0-9abcdfghijklmnpqrsvwxyz]{32}-alma-relay-only-0\.4\.3080/libexec/alma/alma-server"


def require(condition):
    if not condition:
        raise ValueError


def trusted(bundle, current):
    # Never run a candidate's version/marker probe. Store optimisation can
    # also hardlink equal files across distinct output paths.
    require(re.fullmatch(STORE, str(bundle)))
    for name in (SERVER, NODE, SCRIPT):
        path = bundle / name
        reference = current / name
        require(path.resolve(strict=True) == path and path.is_file())
        require(name == SCRIPT or os.access(path, os.X_OK))
        require(path.samefile(reference) or filecmp.cmp(path, reference, shallow=False))


def desktop_paths(entries, home):
    # NixOS expands ${XDG_STATE_HOME}/nix/profile/bin to this inert entry
    # in sessions started before XDG_STATE_HOME is set. Reject a real target.
    allowed = set()
    if "/nix/profile/bin" in entries:
        i = entries.index("/nix/profile/bin")
        require(entries[i - 1] == f"{home}/.nix-profile/bin")
        require(entries[i + 1 : i + 2] == [f"{home}/.local/state/nix/profile/bin"])
        require(not present(Path("/nix/profile/bin")))
        allowed.add("/nix/profile/bin")

    # Nix makeBinaryWrapper encodes the suffix and separator as adjacent
    # NUL-terminated strings. Trust only the current system's two launchers,
    # never an arbitrary store directory or a wrapper selected by the unit.
    for name, packages in (
        (
            "Hyprland",
            ("binutils-wrapper", "hyprland-guiutils", "pciutils", "pkgconf-wrapper"),
        ),
        ("noctalia", ("git-minimal",)),
    ):
        launcher = Path("/run/current-system/sw/bin") / name
        if not launcher.is_file() or launcher.stat().st_size > 131072:
            continue
        pattern = ":".join(
            rf"/nix/store/[0-9abcdfghijklmnpqrsvwxyz]{{32}}-{pkg}-[0-9][a-zA-Z0-9._+=-]*/bin"
            for pkg in packages
        )
        match = re.search(
            rb"\x00(" + pattern.encode() + rb")\x00:\x00PATH\x00", launcher.read_bytes()
        )
        if match:
            allowed.update(match[1].decode().split(":"))
    return allowed


def check_path(value, bundle, home):
    # MergePath prepends the bundled runtime, merges login and desktop PATH,
    # then adds these defaults, removing duplicates. Never evaluate shell text.
    entries = value.split(":")
    defaults = {f"{home}/{d}/bin" for d in (".local", ".bun", ".cargo")}
    defaults.update(("/usr/local/bin", "/usr/bin", "/bin"))
    require(entries[0] == f"{bundle}/runtime" and defaults <= set(entries))
    require(len(entries) == len(set(entries)))
    # makeShellWrapper appends four tools whose store hashes may differ
    # between generations. Read only that verified bundle's literal suffixes.
    wrapper = bundle.parents[2] / "bin/alma-desktop"
    require(wrapper.resolve(strict=True) == wrapper and wrapper.is_file())
    tools = re.findall(
        r"^    PATH=\$PATH'(/nix/store/[0-9abcdfghijklmnpqrsvwxyz]{32}-(?:libsecret|lsof|procps|xdg-utils)-[0-9.]+/bin)'$",
        wrapper.read_text(),
        re.M,
    )
    require(len(tools) == 4)
    allowed = defaults.union(tools, desktop_paths(entries, home))
    allowed.update(
        entry
        for entry in os.environ["PATH"].split(":")
        if entry.startswith((f"{home}/", "/nix/store/"))
    )
    allowed.update(
        (
            f"{home}/.nix-profile/bin",
            f"{home}/.local/state/nix/profile/bin",
            "/run/current-system/sw/bin",
            "/run/wrappers/bin",
            "/nix/var/nix/profiles/default/bin",
            f"/etc/profiles/per-user/{home.name}/bin",
        )
    )
    for entry in entries[1:]:
        require(re.fullmatch(r"(/[\w.+@=-]+)+", entry) and ".." not in entry.split("/"))
        require(entry in allowed)


def check_unit(unit, current, port, home):
    info = unit.lstat()
    require(stat.S_ISREG(info.st_mode) and info.st_uid == os.getuid())
    require(not info.st_mode & 0o022 and info.st_size <= 65536)
    text = unit.read_bytes().decode()
    start = re.search(rf'^ExecStart="({STORE})/{SERVER}" ', text, re.M)
    path = re.search(r'^Environment="PATH=([^"\n]+)"$', text, re.M)
    require(start and path and re.fullmatch(r"(/[\w.-]+)+", str(home)))
    bundle = Path(start[1])
    data = unit.parents[2] / "alma"
    require(re.fullmatch(r"(/[\w.-]+)+", str(data)))

    # desktop-native/internal/daemon/daemon.go RenderSystemdUnit, with
    # sidecar.buildDaemonSpecFromLaunch's sorted, closed environment.
    expected = f"""[Unit]
Description=Alma Background Server
After=network-online.target

[Service]
Type=simple
WorkingDirectory={home}
ExecStart="{bundle}/{SERVER}" "serve" "--daemon" "--port" "{port}" "--data-dir" "{data}"
Environment="ALMA_APP_PATH={bundle}"
Environment="ALMA_DAEMON=1"
Environment="ALMA_DATA_DIR={data}"
Environment="ALMA_KEYCHAIN_SERVICE=com.yetone.alma"
Environment="ALMA_NATIVE_BUNDLE=1"
Environment="ALMA_NODE_BIN={bundle}/{NODE}"
Environment="ALMA_NODE_SERVER={bundle}/{SCRIPT}"
Environment="ALMA_PORT={port}"
Environment="ALMA_RESOURCES_PATH={bundle}/resources"
Environment="ALMA_TOOL_APPROVAL=ask"
Environment="ALMA_VERSION=0.4.3080"
Environment="HOME={home}"
Environment="PATH={path[1]}"
Restart=on-failure
RestartSec=3
StandardOutput=append:{data}/logs/daemon.log
StandardError=append:{data}/logs/daemon.log

[Install]
WantedBy=default.target
"""
    require(text == expected)
    trusted(bundle, current)
    check_path(path[1], bundle, home)
    argv = [
        f"{bundle}/{SERVER}",
        "serve",
        "--daemon",
        "--port",
        port,
        "--data-dir",
        str(data),
    ]
    env = re.findall(r'^Environment="(.*)"$', expected, re.M)
    return argv, env


def present(path):
    try:
        path.lstat()
    except FileNotFoundError:
        return False
    return True


def properties(busctl, interface, keys):
    # busctl emits one typed JSON object per property. Never log property
    # contents or parse systemctl's lossy shell-like rendering of argv/env.
    rows = subprocess.check_output(
        [
            busctl,
            "--user",
            "--json=short",
            "get-property",
            "org.freedesktop.systemd1",
            "/org/freedesktop/systemd1/unit/alma_2dserver_2eservice",
            f"org.freedesktop.systemd1.{interface}",
            *keys,
        ],
        stderr=subprocess.DEVNULL,
        timeout=5,
    ).splitlines()
    return {key: json.loads(row)["data"] for key, row in zip(keys, rows, strict=True)}


def check_manager(systemctl, unit, spec):
    for name in (NAME, "alma-.service", "service"):
        require(not present(unit.parent / (name + ".d")))
    runtime = Path(f"/run/user/{os.getuid()}")
    roots = {runtime, Path(os.environ.get("XDG_RUNTIME_DIR") or runtime)}
    if not any(
        present(root / sock) for root in roots for sock in ("systemd/private", "bus")
    ):
        # An installed fragment can acquire overrides anywhere on the unit
        # search path. Only the standalone sidecar can run offline.
        require(spec is None)
        return
    # Ask systemd to load even inactive services before querying their object.
    state = subprocess.run(
        [systemctl, "--user", "show", "--property=LoadState", NAME],
        capture_output=True,
        timeout=5,
    )
    if spec is None:
        require(state.stdout == b"LoadState=not-found\n")
        return
    require(state.returncode == 0 and state.stdout == b"LoadState=loaded\n")
    busctl = Path(systemctl).with_name("busctl")
    metadata = dict(
        Id=NAME,
        LoadState="loaded",
        FragmentPath=str(unit),
        DropInPaths=[],
        NeedDaemonReload=False,
    )
    require(properties(busctl, "Unit", metadata) == metadata)
    argv, env = spec
    expected = dict(
        Type="simple",
        WorkingDirectory=str(Path.home()),
        Restart="on-failure",
        RestartUSec=3000000,
        StandardOutput="append",
        StandardError="append",
        Environment=env,
        RootDirectory="",
        RootImage="",
    )
    for key in (
        "ExecConditionEx",
        "ExecStartPreEx",
        "ExecStartPostEx",
        "ExecStopEx",
        "ExecStopPostEx",
        "ExecReloadEx",
        "EnvironmentFiles",
        "PassEnvironment",
        "UnsetEnvironment",
        "ExecSearchPath",
        "BindPaths",
        "BindReadOnlyPaths",
        "TemporaryFileSystem",
    ):
        expected[key] = []
    loaded = properties(busctl, "Service", ["ExecStartEx", *expected])
    (start,) = loaded.pop("ExecStartEx")
    # Ex fields preserve command flags. Remaining entries are runtime stats.
    require(start[:3] == [argv[0], argv, []] and loaded == expected)


def check_listener(ss, current, port):
    rows = subprocess.check_output(
        [ss, "-H", "-lntp", f"sport = :{port}"], text=True, timeout=5
    ).splitlines()
    if not rows:
        return
    require(len(rows) == 1)
    fields = rows[0].split(None, 5)
    require(len(fields) == 6 and fields[3] == f"127.0.0.1:{port}")
    owner = re.fullmatch(
        r'users:\(\("alma-server",pid=(\d+),fd=\d+\)\)', fields[5].strip()
    )
    require(owner)
    proc = Path("/proc") / owner[1]
    require(proc.stat().st_uid == os.getuid())
    exe = (proc / "exe").readlink()
    require(exe == exe.parent.parent / SERVER)
    trusted(exe.parent.parent, current)
    require((proc / "exe").samefile(exe))


if __name__ == "__main__":
    current, systemctl, ss = sys.argv[1:]
    home = Path(os.environ["HOME"])
    port = os.environ["ALMA_PORT"]
    unit = (
        Path(os.environ.get("XDG_CONFIG_HOME", "").strip() or home / ".config")
        / "systemd/user"
        / NAME
    )
    error = f"unmanaged {NAME}"
    try:
        spec = check_unit(unit, Path(current), port, home) if present(unit) else None
        check_manager(systemctl, unit, spec)
        error = f"stop the existing server on port {port} before starting Alma"
        check_listener(ss, Path(current), port)
    except (OSError, ValueError, KeyError, TypeError, subprocess.SubprocessError):
        sys.exit(f"Alma relay-only: {error}")
