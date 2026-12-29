# 在 Alma、Claude Code 和 Codex 中使用 ask_human

`alma-ask-human` 是本机 stdio MCP 服务。每个客户端自行启动一份，所有提问共用同一个 Alma Go 服务的待办队列。详见[设计](ask-human-design.md)和[验收记录](ask-human-plan.md)。

**当前可验证范围**　原生 Quick Chat 已接入决策队列、设置、通知与来源入口。请使用包含本次改动的桌面与服务端构建。工具出现在列表中只说明协议初始化成功。支持 Linux 或 macOS 打包桌面自启 Go 服务，也支持 Linux 同包受管理 daemon。两种模式均需已鉴权的桌面 WebSocket 在线。普通附着、macOS daemon、仅 Node、Windows 及远程主机暂不可用。请勿向正在使用的服务注入测试凭据。

## Quick Chat 里的原生 Bash 审批

包含此改动的原生桌面会把本机待批的 Bash 命令与 MCP 提问放在同一面板。默认在 Alma 位于后台时弹出。按 Esc 暂存后，可从托盘或 Quick Chat 快捷键恢复。使用标题栏箭头在请求之间切换。核对来源和命令后，选择拒绝、填写拒绝理由、仅在此对话允许或允许一次。英文界面的最右侧 Allow 表示允许一次。

面板直接回复原审批请求。自动放行的命令没有待办，项目受信任或全局自动批准时可能看不到卡片。项目和全局授权入口留在主会话。原生用户提问、ACP、Herdr CLI 和远程连接沿用原流程。

## Linux 后台服务

桌面、服务和 Adapter 需一并更新。实际可执行文件应位于同一安装根目录的 `alma` 和 `alma-server/go/alma-server`。双端检查 root 所有权、祖先目录、可执行文件和活进程。禁止组或其他用户可写的路径，唯一例外是 root:nixbld、权限 1775 的 `/nix/store`。用户目录中的开发构建不能直接获得 daemon 作答权。内核需支持 `SO_PEERPIDFD`，并允许读取对端 `/proc/<pid>/exe`。不要设置 `ALMA_SERVER_CMD` 或手工复制发现文件。

打开受信任桌面后自动申请租约。关闭桌面会终止等待，重新打开将创建新实例。遇到不可用时，先检查上述条件、数据目录和版本，再用 `sh scripts/ask-human/daemon-linux.sh` 做隔离验证。需要验证真实桌面窗口时运行 `sh scripts/ask-human/gui-linux.sh`；它从当前源码构建临时 Nix 包并在独立 X11 会话中测试，不替换日常安装。具体依赖见[回归说明](../scripts/ask-human/README.md)。

## 构建与检查

在仓库根目录运行以下命令。独立构建不会注册工具或启动桌面。

```bash
cd server-go
go build -o ../build/ask-human/alma-ask-human ./cmd/alma-ask-human
go test -race ./internal/decision/... ./internal/decisionmcp/...
go test -tags decisioncontract -count=1 -timeout 120s ./contract
```

最后一条会自行编译并启动隔离的 Go 主进程，用临时 HOME、数据目录、MCP 配置和动态回环端口模拟桌面与父子管道。它使用 Alma Go MCP Manager 和独立 stdio 客户端。它不启动真实外部 Agent，不验证键盘和窗口焦点。

打包时 `almapack` 默认把两个二进制放在同一目录。`ALMA_PACK_GO_SERVER=0` 关闭两者。下面为默认安装示例，实际配置前请替换为本机绝对路径。Linux AppImage 的临时挂载路径可能变化，建议把同版本独立构建放在固定位置。开发构建可使用 `build/ask-human/alma-ask-human` 的绝对路径。

| 平台 | 示例路径 |
| --- | --- |
| Linux | `/opt/alma/alma-server/go/alma-ask-human` |
| macOS | `/Applications/Alma.app/Contents/Resources/alma-server/go/alma-ask-human` |
| Windows | `%LOCALAPPDATA%\Programs\Alma\alma-server\go\alma-ask-human.exe`，仅打包，尚无私有通道 |

## 注册客户端

将示例合并到现有配置中，保留其他服务器。命令字段填可执行文件，不经 shell，无需传入任何访问凭据。

### Alma MCP Servers

在设置的 MCP Servers 页添加 stdio 服务，名称使用 `alma-ask-human`，命令填绝对路径，参数留空。对应 `mcp.json` 片段如下。

```json
{
  "mcpServers": {
    "alma-ask-human": {
      "command": "/opt/alma/alma-server/go/alma-ask-human",
      "args": []
    }
  }
}
```

真实 Go turn 的线程 ID 通过每次调用的 `_meta.thread_id` 传递。使用其他注册名、相对路径、带 `url` 的混合配置或远程服务将失去这项关联。共享进程不能用固定环境变量绑定某个线程。工具调用预算为 600 秒。

### Claude Code

项目 `.mcp.json` 示例，`timeout` 以毫秒计。首次载入时检查项目的 MCP 信任提示。在 `/mcp` 确认服务连接和工具列表。

```json
{
  "mcpServers": {
    "alma-ask-human": {
      "type": "stdio",
      "command": "/opt/alma/alma-server/go/alma-ask-human",
      "args": [],
      "timeout": 600000
    }
  }
}
```

### Codex

将以下内容合并到 `~/.codex/config.toml`。`tool_timeout_sec` 以秒计，默认调用预算可能短于决策等待时间。在 `/mcp` 检查 `ask_human`。

```toml
[mcp_servers.alma-ask-human]
command = "/opt/alma/alma-server/go/alma-ask-human"
args = []
tool_timeout_sec = 600
env_vars = ["HC_TERMINAL_ID", "HERDR_PANE_ID"]
```

### 本机 Herdr 与自定义数据目录

需要启动 CLI 的终端和 Adapter 都能看到对应的来源变量。优先取调用元数据中的线程，其次是 `HC_TERMINAL_ID`（统一为一个 `hc:` 前缀），再取 `HERDR_PANE_ID`。客户端可能过滤环境变量，缺失时保留可选展示提示。不要猜测线程 ID，也不要在多个会话共用的配置中写死 Pane。来源提示不能证明身份。

默认发现文件在 Linux 的 `$XDG_CONFIG_HOME/alma/decisions/instance.json`（通常是 `~/.config/alma/decisions/instance.json`），macOS 的 `~/Library/Application Support/alma/decisions/instance.json`。使用自定义目录时在该服务的 `env` 指定 `ALMA_DATA_DIR`。也可设置 `ALMA_DECISION_DISCOVERY_FILE` 为明确的绝对路径，指定后无回退。目录和文件必须归当前用户所有，权限分别为 0700、0600。不要复制或打印发现文件内容。Adapter 每次调用重新读取，禁用 HTTP 代理及重定向。

## 可选项目指引

只在希望优先使用快速决策的项目加入以下文本。保留原有权限检查，避免同一问题在会话工具和 MCP 里同时提问。

### CLAUDE.md

```text
需要用户决定方案或补充无法从项目中取得的信息时，优先调用 alma-ask-human 的 ask_human。提供简短问题、稳定的选项 ID 和必要上下文，不发送凭据。仅在 status 为 answered 时采用明确回复。取消、超时和调用失败均停止依赖该决定的操作，保留原有权限审批。
```

### AGENTS.md

```text
遇到影响范围、不可逆操作或产品取舍需要人工判断时，用 ask_human 提问一次。给出可比较的选择，在 context 放必要的脱敏摘要。工具不可用时先核对待办再回到会话询问。不得把默认选项、超时或取消当成授权。
```

## 提醒和操作

在设置的通用页选择弹窗方式。默认仅在后台弹出，也可选择始终弹出或手动打开。编辑和 Herdr 输入期间保留原焦点。通知、数量角标与答后归还焦点分别可关。Esc 暂存，使用 Quick Chat 热键或托盘重新打开。数字选项需按 Enter 提交。通知正文打开对应问题，多条合并时打开概览。查看会话只对可定位的本地来源开放。

## 隔离验证

从仓库根目录运行，目标目录须尚不存在。

```bash
ALMA_DECISION_DISCOVERY_FILE="$(pwd -P)/scripts/ask-human/.p5-auto/instance.json" \
  python3 scripts/ask-human/concurrent.py --auto
```

自动模式使用真实服务、两个独立适配器和模拟桌面。真人验证需单独启动隔离桌面，按[脚本说明](../scripts/ask-human/README.md)准备专用发现文件，再执行[手测清单 M1–M10](ask-human-plan.md)。不要复制日常实例的发现文件。看不到弹窗时先检查前台、编辑状态和手动模式，再试托盘与热键。系统若拒绝激活，请检查通知权限。来源跳转缺失时确认线程已加载或本地 Herdr 窗格在线。

## 验收、排障和卸载

有待办时，使用 Quick Chat 全局快捷键（默认 Ctrl/Cmd+Shift+Space）或托盘中的 Quick Chat 恢复决策。Alma 在前台时默认不自动弹窗。切换请求不清除草稿。Esc、关闭窗口和失焦会暂存，只有“取消请求”才会返回取消结果。

- 点击计数查看队列。宽度不足 680 个逻辑像素时列表占用卡片区域，选择请求后恢复单卡片。选项区用数字键选择，方向键移动，空格切换，Enter 确认。纯文本问题直接输入，输入框内数字照常输入。
- 使用 Ctrl/Cmd+左右方向键切换请求，Ctrl/Cmd+L 展开概览。编辑时保留系统文本导航，可用标题栏按钮切换。
- 从仓库根目录执行以下命令，用独立的 Go 服务和 MCP 子进程验证桌面 API。此测试不会显示窗口。

```bash
cd desktop-native
go test -tags decisioncontract -race -count=1 -timeout 120s -run TestDecision ./internal/api
go test -race -run TestDecision ./internal/app
```

在支持的平台分别从三个客户端发起一次调用。用不同标题和选项区分 A、B，先回答 B，确认 A 仍阻塞。再测试取消、超时及退出客户端。下例为工具参数。

```json
{"title":"选择预览格式","question":"希望先看哪种预览？","options":[{"id":"diff","label":"差异"},{"id":"summary","label":"摘要"}],"timeout_sec":300}
```

- `answered` 才代表人工提交。`cancelled` 表示显式取消。`timeout` 可能携带建议选项，不代表授权。客户端取消、服务中断和权限错误不产生人工结果。连接失败后先检查待办，避免重复提问。
- 等待范围暂定 1–540 秒，默认 300 秒。传入进度令牌时每 15 秒报告进度，固定时限的客户端仍会超时。正文超过 64 KiB 时摘要后再问。队列满 128 项时等待已有请求结束。
- 工具可见但报告不可用时，依次检查桌面版本、启动方式、桌面连接、发现文件权限和客户端环境。服务尚在启动时等待健康检查完成。不要通过放宽文件权限或转发回环端口解决。
- 卸载时仅移除对应客户端的 `alma-ask-human` 条目并重启其 MCP 连接。独立构建可移除自行生成的二进制，打包文件随应用管理。不要删除 Alma 数据目录。
