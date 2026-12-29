# ask_human 隔离回归

## minos 上的 relay-only 候选包

需要 `/dotnix` 的 minos flake、支持 `askHuman` 参数的 `/etc/nixos/pkgs/alma` 配方、Python 3、Go 1.27.3、Node 24、pnpm 离线缓存及 Nix 构建依赖。在仓库根目录运行 `sh scripts/ask-human/build-relay-linux.sh`。它在临时副本中构建桌面、Node 服务和 workers，整理 Go 模块并生成 vendor，随后由 Nix 应用中继补丁并编译后端和 Adapter。运行时和其他资源取自固定哈希的同版本 deb。pnpm 使用离线冻结锁文件安装。Go 模块、Nix flake 输入或 deb 可能联网。脚本要求 Nix 同时返回同版本 smoke 文件，并逐字节比对包内 Node 服务和每个 worker 与本轮产物。最后两行依次为候选包和 smoke 路径。

版本由 Python 3 解析临时副本 `package.json` 的顶层 `version`，拒绝重复键，格式须为三段十进制数字，并写入桌面构建的 `packageVersion`。构建结束后脚本核对候选包路径、deb 的 `alma-server/VERSION` 与源码版本一致；若 Nix 配方里的候选版本尚未同步到新版本，脚本会指出该差异并失败，此时需先更新 `/etc/nixos/pkgs/alma` 中的候选版本和 deb 哈希。

将输出中以 `-alma-relay-only-<版本>` 结尾的包路径传给 `ALMA_GUI_CANDIDATE`，运行 `ALMA_GUI_CANDIDATE="$pkg" sh scripts/ask-human/gui-linux.sh`，其中 `pkg` 是该路径。测试在私有网络和 Xvfb 下按原路径复制候选包，保留启动器和守卫，不接入用户 systemd。构建不激活系统，也不创建长期 GC 根。

## Wayland 隔离验收

指定上面的候选包路径 `pkg`。需要 Nix store 中有 `sway-unwrapped` 和 `wtype`。若同时存在多个版本，可通过 `ALMA_GUI_SWAY` 和 `ALMA_GUI_WTYPE` 指定 store 中的 `bin/sway` 和 `bin/wtype` 绝对路径，脚本会打印实际选择。候选模式直接使用包内程序，无需指定已安装基础包。两轮分别在独立的无头 Sway 中运行，禁用 XWayland，清空宿主环境，不连接用户总线。虚拟键盘仅连接隔离的 Wayland socket。

```sh
ALMA_GUI_CANDIDATE="$pkg" ALMA_GUI_MODE=wayland sh scripts/ask-human/gui-linux.sh
ALMA_GUI_CANDIDATE="$pkg" ALMA_GUI_MODE=wayland-deny sh scripts/ask-human/gui-linux.sh
```

`wayland` 检查 layer-shell 键盘请求、真实 Adapter 收到选择、回答后外部 GTK 输入框继续接收按键。`wayland-deny` 在命名空间内省略 gtk-layer-shell，使用 Sway 的 `no_focus` 和 `focus_on_window_activation none` 模拟拒绝激活。验证外部输入未被截走、通过合成器手动选窗后可回答、切到第三个应用并取消请求后焦点保留。两种模式都检查退出撤销与重开轮换。宿主 Hyprland、门户快捷键、托盘和通知需另验。

## P6 · Linux daemon

从仓库根目录以普通用户运行 `sh scripts/ask-human/daemon-linux.sh`。需要 Go 1.27.3、GCC、两个模块的依赖缓存、支持 `SO_PEERPIDFD` 的 Linux、bubblewrap 和可用的非特权用户命名空间。该脚本在独立用户、进程及网络命名空间中，以只读安装目录和内存数据目录运行。内部 UID 0 仅映射到当前用户，无需 sudo。端口 35482 只存在于隔离网络中。

五轮测试均通过才算成功。每轮运行真实 daemon、两个先后启动的 stdio Adapter 以及加载原生 sidecar 的桌面测试进程。验证真实内核身份检查、私有 WS 和 HTTP、公开端口拒绝、回答、重连轮换与撤销。该测试不启动系统桌面、systemd 或外部 Agent。

## P7 · 隔离 Nix GUI

从仓库根目录运行 `sh scripts/ask-human/gui-linux.sh`。需要 Linux x86_64、Go 1.27.3、Node 依赖缓存、pnpm、rsync、nix-build、bubblewrap、支持 `SO_PEERPIDFD` 的内核、Xvfb、xwininfo 和 64 位 X11/XTest 库。脚本从当前源码构建 Go 与 Node 服务、生成临时 Nix 包，在独立用户、进程和网络命名空间内的 Xvfb 中运行真实 daemon、Adapter 和桌面。它不会启动或修改正在使用的 Alma、systemd 或真实 MCP 配置。

验证默认后台自动弹窗、双 Adapter 反序作答、队列清空隐藏、桌面退出撤销租约并清理发现文件、重开获得新实例。测试包在隔离命名空间中复制为 root 属主副本，测试启动器绕过正式 relay-only 守卫；正式 Nix 安装、systemd、Wayland、macOS/Windows 与真实客户端仍需人工验收。

### 版本约定

版本只从被测对象读取，脚本中不固定任何发布号。

- 日常回归（不带 `ALMA_GUI_CANDIDATE`）默认取源码 `package.json` 的版本。仅在与基础包同版时递增补丁号。源码落后于基础包时保留源码版本。模拟只改变测试包呈现的版本，不验证旧服务迁移。桌面与正式构建一样注入 MyGo 的 `packageName=Alma`、`packageIdentifier=com.yetone.alma`、`packageURLSchemes=alma` 和动态 `packageVersion`。桌面、Go 服务、测试包 `VERSION` 首行和 `ALMA_VERSION` 使用同一目标版本。
- 正式候选包（带 `ALMA_GUI_CANDIDATE`）要求候选包路径中的版本、deb 资源里的 `alma-server/VERSION` 和源码 `package.json` 三者一致，任一不符即退出，不运行候选包。
- `ALMA_GUI_VERSION` 可显式指定日常回归的版本，指定后跳过自动递增，允许与基础包同版。候选模式下它必须与候选版本相同，即使基础包同版也不递增。

两种模式都在 bwrap 内、启动 GUI 前核对 Go 服务的 `--build-version` 和桌面 `--self-test` 报告的 `mygo.App.Version()`。探针清除桌面子进程的 `ALMA_VERSION`，指定 `ALMA_SERVER_CMD=version-probe`，利用自检在启动外部服务前拒绝该命令的行为读取 JSON。脚本检查预期的拒绝状态和版本字段，版本为空或不一致就终止。正式候选包的启动器和守卫仍由后续 GUI 测试执行。

```bash
sh scripts/ask-human/test-version.sh
```

该轻量测试只需 `sh`、`awk`、`sed`、`grep` 和 `python3`，不需要 Nix、Go、Node 或已构建的包。它用当前版本、下一个补丁号和固定样例覆盖格式校验、三处版本读取、候选包一致性、日常回归的升级模拟，并检查各脚本不再固定发布号。全部 `PASS` 且退出码为 0 表示通过。

### 并排测试的安全要求

不要在宿主环境中只隔离 `HOME` 或 `ALMA_DATA_DIR` 就启动测试包桌面。桌面会按 `XDG_CONFIG_HOME`（默认 `$HOME/.config`）寻找 `systemd/user/alma-server.service`；若测试包版本或路径与日常安装不同，它可能尝试改写该单元并调用 `systemctl --user daemon-reload`。并排验证必须同时隔离 `HOME`、`XDG_CONFIG_HOME`、`XDG_CACHE_HOME`、`XDG_DATA_HOME` 和 `XDG_RUNTIME_DIR`（或继续使用 bwrap 的独立命名空间），并且只通过独立命名的临时 systemd 单元启动测试 daemon。即使隔离了 `XDG_RUNTIME_DIR`，也应在开始前确认现有单元文件内容和日常进程 PID，结束后核对未被改动。

## P5 · 双客户端回归

从仓库根目录运行。需要 Linux 或 macOS、Python 3.9+（仅标准库）、满足 `server-go/go.mod` 的 Go 工具链、C 编译器和已缓存的 Go 模块。把 `go`、`gcc` 放入 `PATH`。构建禁用模块下载、VCS 信息和工作区覆盖。构建缓存随本轮删除，首次编译可能需要几分钟。

## 自动回归

```bash
ALMA_DECISION_DISCOVERY_FILE="$(pwd -P)/scripts/ask-human/.p5-auto/instance.json" \
  python3 scripts/ask-human/concurrent.py --auto
```

`--auto` 要求 `.p5-auto` 尚不存在。并行跑时每轮使用独立名称，例如 `.p5-ci-2`。脚本独占创建 0700 目录，启动真实 `alma-server`，核对发布的 PID、实例、回环端口、服务健康状态和在线能力。模拟桌面通过匿名管道交付随机作答凭据的 SHA-256 校验值，用桌面身份打开 `/ws/decisions` 并查询 `pending`。作答凭据只保存在内存，两个 `alma-ask-human` 进程各自通过指定发现文件获得提问权。

1. 等 A 入队再发 B，确认快照顺序为 A、B 且请求 ID 不同。先答 B，检查 B 的结果、A 的 `ping` 和原请求 ID，重复提交 B 须返回 409。再答 A，确认队列清空。两端分别核对 JSON-RPC ID、文本 JSON、结构化结果、状态、选项、空文本、UTC 时间区间及返回顺序。
2. 等短超时请求真实入队，确认至少两秒后返回 `timeout` 和默认建议。验证 MCP 单项取消与桌面显式取消，向未知 ID 作答和取消均须返回 404，原待办仍可处理。
3. 关闭 A 的 stdin，确认只有 B 仍在队列且响应 `ping`。强制断开 B 后确认队列为空。

四组 `PASS` 且退出码为 0 表示通过。构建失败时检查工具链、`GOMODCACHE` 和 `server-go` 的依赖是否已准备好。脚本隐藏子进程输出和原始协议内容。自动模式覆盖协议和进程行为，真人键盘、焦点、全屏及通知体验参见 [P5 手动清单](../../docs/ask-human-plan.md)。

## 默认手测

需要事先通过独立的原生桌面父进程拉起专用 Go 实例。给该桌面与服务设置独立的 `HOME`、XDG 目录、`ALMA_DATA_DIR`、空闲回环端口和下述同一发现路径。先由操作者在仓库内准备本人所有的 0700 专用目录 `.p5-manual`，由该实例发布 0600 的 `instance.json`。保持已认证的桌面在线，确认队列为空。脚本检查路径、权限、发现字段和非默认端口。操作者负责确认发现文件来自本轮隔离桌面。禁止复制宿主发现文件或复用日常实例。

```bash
ALMA_DECISION_DISCOVERY_FILE="$(pwd -P)/scripts/ask-human/.p5-manual/instance.json" \
  python3 scripts/ask-human/concurrent.py
```

在该桌面看到 A 后回车，确认同时有 A、B 后再回车。先选 B 并提交，等终端确认 B 已返回、A 仍等待后再选 A 并提交。每题从入队起限时 120 秒。最后确认列表为空后回车。手测依靠操作者核对真实入队与清空，脚本自动检查两端结果和 A 的阻塞状态。提问凭据没有查询队列、作答、撤销权限。只有现成 daemon、附着桌面或缺少独立父子通道时，请用 `--auto` 验证协议。手测结束后由启动方关闭专用桌面和服务并回收其目录。

## 隔离和拒绝检查

两种模式均要求显式设置 `ALMA_DECISION_DISCOVERY_FILE`，只接受 `scripts/ask-human/.p5-<名称>/instance.json` 的规范绝对路径，名称使用英文字母、数字、`_` 或 `-`。服务与适配器使用仓库内独立工作目录和白名单环境，不继承代理、宿主凭据和默认配置。正常退出、异常、Ctrl+C 或 SIGTERM 会回收自建进程和临时目录。手动模式保留外部桌面及其发现文件。

以下两条都应在构建前提示缺少显式路径并以非零状态退出。

```bash
env -u ALMA_DECISION_DISCOVERY_FILE python3 scripts/ask-human/concurrent.py
env -u ALMA_DECISION_DISCOVERY_FILE python3 scripts/ask-human/concurrent.py --auto
```
