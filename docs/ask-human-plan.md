# ask_human 实施计划与验证记录

[设计与接口契约](ask-human-design.md) · 基线 `0b332a312` · 更新于 2026-12-29

**当前进度**　minos 第 597 代已安装 `0.4.3188`（`c15ad277d`），已确认物理快捷键和 MCP 提问回传。P8 在独立候选桌面完成三轮真人审批，未部署到日常安装。

**此前记录（2026-12-28）**　P4 已接入桌面。P5 双进程隔离回归通过。2026-12-27 的全量回归已完成与基线的失败集合对照，未见本次新增功能回归；剩余失败主要来自基线、环境限制和运行时长。M10 在 Linux X11 候选包上分轮通过，M1–M9 仍需逐项真机核对。P6/P7 已在 minos 系统代 596 验证正式 0.4.3091 daemon 附着、MCP 入队撤销及 Hyprland 动作。物理按键、退出自动清理与完整回滚待测。macOS daemon 和 Windows 作答保持禁用，Windows 工作暂缓。本轮 `verify.sh full --candidate` 退出 0，22 项通过，另有 1 项上游预检待人工复核。参见[操作指南](ask-human.md)与[脚本说明](../scripts/ask-human/README.md)。

## P8 · Quick Chat 原生 Bash 审批（2026-12-29）

- [x] 本机 Bash 审批与 MCP 提问共享桌面面板，原生卡片按请求 ID 回传。保留自动批准和受信任项目策略。
- [x] 覆盖导航、Esc、单次授权、来源过滤和通知去重。桌面单测在 `desktop-native` 执行 `CGO_ENABLED=0 go test -count=1 -run '^(TestDecision|TestUx31|TestMenusTray|TestQwQc|TestQuickChat)' ./internal/app`。
- [x] 真人在候选版 Hyprland 浮窗复核。让 Alma 退到后台，在隔离且需要审批的会话里连续三次调用 `kill -l INT && date +%s%N`。依次点 Deny、Allow、Deny。核对仅第二次有标准输出、三条记录都附有审批结果、队列清空。
- [ ] 从主窗口或其他已授权客户端处理请求，确认浮窗同步移除。

2026-12-29 11:48 PST，Linux x86_64，基于 `c15ad277d` 的未提交桌面改动。隔离网络和数据，保留安装包原始启动守卫，使用本地模拟模型触发原生 Bash。Sway 默认后台策略下，原版第一条待批未打开浮层，候选版模拟点击三轮通过。Hyprland 独立实例设 `decisions.popupPolicy=always`，Wayland 事件确认真人点击三个浮层，原生服务依次回传 `deny → allow_once → deny`。工具输出和持久化状态确认仅第二次执行，最终待批列表为空。临时验收程序运行后已清理。

桌面定向测试通过，Linux 跳过一项 macOS 圆角测试。`go vet ./internal/app` 和 `GOOS=js GOARCH=wasm go build -o /dev/null .` 通过。全包 WebAssembly 构建受 `cmd/streambench/cpu_unix.go` 的 `Getrusage` 限制。

## 维护约定

- 本页维护进度和证据，设计文档维护对外行为。行为变化同步更新设计及其变更记录。任务编号保持稳定，追加任务可用 P2a 等子编号。
- 每次推进更新页首进度、对应复选框和验证记录。记录提交或 PR、运行环境、实际命令、结果和未覆盖项。仅在通过对应验收后勾选，阻塞项写明原因和下一步。
- 所列路径为拟议改动，优先新增独立文件。主干只放生命周期和路由接线。按 P0 → P1 → P2/P3 → P4 → P5 推进，接口稳定后协议与桌面可并行。每个阶段可单独审查。
- 初估核心实现、测试与文档 5–9 个工程日，跨平台真机验证另计约 2–3 日。应用内卡片、系统权限和通知适配的增量在 P0 后重估。

## P0 · 明确接入边界

- [ ] 确认打包和开发环境实际启动的 Go 主服务、真实端口发现、实例选择和版本探测。验证 Node 休眠、仅 Node 模式、Go 路由关闭时的行为。`pnpm serve` 单独启动 Node，不能用于证明 Go 路由生效。
- [ ] 核对 [请求入口](../server-go/internal/server/server.go#L3120)、Origin Guard、Relay/LAN 转发及共享 WS 订阅范围。确定提问与作答的凭据传递、权限隔离、轮换和撤销方案。无法限制订阅者时使用受保护的独立 WS 路径。记录选型与负向测试。
- [ ] 验证标准 MCP Go SDK 与仓库 Go 版本、stdio 并发、`notifications/cancelled`、EOF 的兼容性。检查 [Alma 工具调用时限](../server-go/internal/mcpclient/manager.go#L34)、CLI 超时及中间 HTTP 超时。确定可支持的时长、队列容量、正文大小和错误返回。
- [ ] 验证 Herdr 两代终端标识是否传到 Adapter，定位 Alma Thread 与 Herdr Pane 映射。核对多窗口焦点判断、Wayland 支持、通知动作和快捷键冲突。
- [x] 核查内置 Agent 多 Thread 是否复用 stdio、`tools/call` 的 `_meta.thread_id` 透传或内建直连桥接，确定与 `userquestion` 的共存边界。
- [ ] 核查父子通道，确定内存 `answer_token`、仅提问权限的发现文件或 `0600` UDS 及 `ALMA_DECISION_DISCOVERY_FILE`。
- [x] 核查 `http.Server.WriteTimeout`、`ResponseWriter.Unwrap()`、目标 MCP Go SDK 并发分发与取消、`notifications/progress` 续期。
- [ ] 核查 macOS `NonactivatingPanel` 全屏切换行为、Quick Chat 与主窗口同进程及单一 Store。

**验收**　将选定的鉴权与端口发现方式、限额、取消链路和平台降级回填设计。明确哪些客户端和系统已实测，无法验证的项保留在本页。

<a id="p0-evidence"></a>

### P0 核查记录 · 2026-12-26

按上方顺序编号。勾选表示已完成该项的源码核查，运行证据不足或仍需设计决定的保留待办。详细选型见[设计文档](ask-human-design.md)。

| 项 | 证据与结论 | 尚需验证或处理 |
| --- | --- | --- |
| 01 启动 | 本机 Linux x86_64，Wayland。回环 23001 的健康响应显示 Go 与应用均为 0.4.3080、daemon 开启。运行文件为打包的 go/alma-server。桌面与服务为同一父进程下的独立进程。待办 GET 返回 404。[sidecar](../desktop-native/internal/sidecar/sidecar_launch.go#L92) 允许覆盖命令，打包可关闭 Go。[lazyRouteStarted](../server-go/internal/server/lazy.go#L519) 未登记组不要求启动 Node。[路由组](../server-go/internal/router/router.go#L238) 关闭会落到未知路由或代理路径。 | 未切换正在使用的服务。待隔离启动 Go、仅 Node、休眠及禁用路由实例，验证能力探测、端口冲突、重启轮换和禁止代理。 |
| 02 安全 | 健康端点同源 200、外域 403，仅证明现有 Origin Guard。手机端可接收共享线程流，采用受保护的独立 WS。见 [phoneproof](../server-go/internal/mobilerelay/phoneproof.go) 与 [Relay](../server-go/internal/mobilerelay/responder.go#L610)。 | P1 负测提问权列队或代答、无凭据、旧实例、错误来源、Relay/LAN/Team、WS 未授权握手和幂等头。 |
| 03 SDK 与限制 | 本机 Nix Go 1.26.10。候选 SDK v1.3.0 的 [go.mod](https://github.com/modelcontextprotocol/go-sdk/blob/v1.3.0/go.mod) 要求 1.23。仓库尚未引入。Codex 0.177.4 和 Claude Code 2.1.347 安装包存在相应配置名。建议两者总时限均设 600 秒。暂拟 1–540 秒、默认 300、128 项、64 KiB、队满 429。 | 未安装依赖、编译 SDK 或运行真实工具。隔离验证同进程并发、逐 ID 取消、EOF 全取消、进度有无 token、短超时、300 秒及上界。记录客户端先断开的情况后再冻结上限。 |
| 04 Herdr 与桌面 | [会话解析](../server-go/internal/herdrtranscript/agysession.go#L155) 支持两代 ID。本机 Wayland 门户 GlobalShortcuts v1，通知服务报告 actions、activation-token。参考 [通知动作](../desktop-native/internal/app/hdn_notify.go#L52)、[多窗口判断](../desktop-native/internal/app/nt_route.go)、[输入快捷键](../desktop-native/internal/app/ux15_keys.go#L148) 和 [编辑器快捷键](../desktop-native/internal/app/settings_keybindings.go#L60)。 | 未取得真实 Adapter 子进程证据。分别验证旧 Herdr 和 herdr-core 中两种 CLI 的环境继承与回跳。门户能力不保证焦点切换成功，实测归 M6–M10。 |
| 05 内置调用 | [Go turn](../server-go/internal/turns/mcp.go#L207) 与 [Node](../electron/mcp-client.ts#L820) 有 session 上下文。[Manager](../server-go/internal/mcpclient/manager.go#L867) 复用服务连接，stdio 未传线程元数据。选专用 Adapter 逐调用传真正的线程 ID，按场景与旧工具共存。 | P2 增加两线程交错测试及 Node 桥中止传播测试。禁止把进程级环境当作共享 Adapter 的每调用来源。 |
| 06 凭据 | [启动命令](../desktop-native/internal/sidecar/sidecar.go#L170) 未见专用父子通道。选仅提问权限的 0600 发现文件、强制隔离变量、桌面作答凭据只驻内存。父子模式新增私有管道。 | daemon 附着没有直接父子关系。需确认是否允许通过身份核验后的本机私有 IPC 授权附着桌面。无法核验时禁用，不把作答权写进发现文件。 |
| 07 长等待 | [主服务](../server-go/cmd/alma-server/main.go#L412) 无全局写时限。[幂等 recorder](../server-go/internal/idempotent/idempotent.go#L107) 不支持 Unwrap 且去除取消。须排除决策路径，显式清除写时限。SDK 普通调用异步、取消通知抢先处理、支持发送进度。Alma 固定计时器不重置，Claude 每服务总时限不因进度延长，Codex 不假定续期。 | P1 实际路由断连和超时竞争测试，P2 实测 SDK 分发、进度与 EOF。此行勾选仅表示源码与计时语义已核查。 |
| 08 窗口 | [创建函数](../desktop-native/internal/app/qw_qc.go#L118) 同进程创建子 App，独立 Connect。决策 Store 拟由根窗口单独持有。Darwin Panel 使用非激活样式和跨 Spaces 标志，Show 与 Focus 跳过主应用激活。 | Linux 无法验证 macOS 全屏实际切换及归还键盘。M8 在 macOS 真机测试，失败降级通知。 |

**本机复核命令**　仅探测现有服务与桌面能力，不绑定快捷键或发送通知。

```bash
git rev-parse --short HEAD
git --no-optional-locks status --short --untracked-files=all
ps -C alma-server -C alma -o pid,ppid,comm
for origin in http://127.0.0.1:23001 https://example.invalid; do
  curl --noproxy '*' --max-time 2 -sS -H "Origin: $origin" -o /dev/null -w '%{http_code}\n' http://127.0.0.1:23001/api/health
done
busctl --user --auto-start=no introspect org.freedesktop.portal.Desktop /org/freedesktop/portal/desktop org.freedesktop.portal.GlobalShortcuts
busctl --user --auto-start=no call org.freedesktop.Notifications /org/freedesktop/Notifications org.freedesktop.Notifications GetCapabilities
```

**主服务接线范围**　父子模式使用私有管道。Linux daemon 附着授权已在 P6 获批，无法可靠核验时保持禁用。暂按 540 秒上限开发，客户端实测后复核。原工期未包含附着授权。

## P1 · Go 队列与本地接口

拟新增 `server-go/internal/decision/` 下的 `types.go`、`validation.go`、`queue.go`、`service.go`、`http.go`、`auth.go`、`events.go`、`escalation.go` 及测试。由 `server-go/internal/server/decisions.go` 接线，`server.go` 负责初始化与关闭。契约测试放入 `server-go/contract/ct_decisions_test.go`。

- [x] 按设计实现字段和答案校验、队列上限、唯一 ID、FIFO 快照及版本号。默认值只在字段缺省时应用，保留显式 `false`。
- [x] 实现带缓冲的等待通道和唯一终结路径，覆盖超时、取消、断连、服务退出。注入可控时钟和空的超时扩展钩子。
- [x] 注册四个 HTTP 接口与生命周期事件。正文、凭据和回复不进入广播与日志。确保等待不被中间件无意缓存、重放或提前终止。
- [x] 增加并发、反序作答、重复提交、取消与到期竞争、未授权访问、超限、关停及重连测试。
- [x] 清除 `/api/decisions/ask` 写超时，补墙钟校时、ANSI/控制字符/Bidi 清洗及 200、409、413、429 单测。

**验收**　100 个并发请求 ID 唯一，按实际入队顺序展示。并发终结每项只成功一次，队列、映射、计时器和等待任务归零。`go test -race` 通过。提问凭据无法列出队列或代答，非法来源无法访问。

## P2 · MCP Adapter 与分发

拟新增 `server-go/internal/decisionmcp/`、`server-go/cmd/alma-ask-human/main.go`。按需更新 `server-go/go.mod`、`go.sum` 与 `desktop-native/cmd/almapack/` 的打包逻辑。

- [x] 完成初始化、`tools/list`、`tools/call`、输入输出 Schema、结构化结果与兼容文本。把每个 MCP 请求关联到独立的可取消 HTTP 调用。
- [x] 支持单进程多调用和多进程共享队列。取消指定调用不影响其他请求。stdio EOF 取消所属的全部请求。验证连接失败、版本不符、服务重启不会生成假回答或重复入队。
- [ ] 打包独立可执行文件，核验各平台路径、可执行权限和从 GUI 启动时的环境。仅使用最小必要的本机访问权限。
- [x] 在 `docs/ask-human.md` 提供 Alma MCP Servers、Claude Code、Codex 的可复制配置和 Herdr 环境说明。使用真实打包路径示例及占位符，工具超时须覆盖决策时限与传输余量。不得写入真实用户配置。
- [x] 实现发现文件重读、`ALMA_DECISION_DISCOVERY_FILE`、`notifications/progress` 及 `SIGINT`/`SIGTERM` 在途调用取消。
- [x] 在 `docs/ask-human.md` 提供 `CLAUDE.md` 和 `AGENTS.md` 引导片段与工具优先场景。

**验收**　两个独立 stdio 客户端各自发现 `ask_human` 并收到对应结果。主动取消、杀掉测试客户端和服务断开均能释放等待。三种客户端的加载与调用分别记录，模拟结果不能替代真实客户端证据。

## P3 · Quick Chat 决策视图

新增 `desktop-native/internal/api/decisions*.go` 和 `desktop-native/internal/app/decision*.go`，仅在 `main.go`、`app.go`、`qw_qc.go`、`qw_a3.go`、`w8_shell.go` 接线。独立 WS 无需接入共享 `events.go`。

- [x] 建立唯一桌面呈现控制器。初次连接、重连、版本缺口和提交冲突同步快照。去重多窗口推送，拒绝旧响应覆盖新状态。
- [x] 在原窗口增加 `decision` 模式，跳过普通聊天的 Hummingbird 捕获、点击穿透、输入聚焦和 Esc 销毁行为。退出时恢复聊天草稿、原尺寸和设置。
- [x] 实现单卡片、按需展开概览、小屏覆盖列表、倒计时、限高上下文和单行输入。每项按 `request_id` 保存草稿。多项显示位置与总数，单项隐藏导航。
- [x] 完成数字键、方向键、多选、Tab、Enter、Esc 和队列切换。处理 IME、自动重复、焦点变化和异步提交。禁止默认授权、无效提交及跨卡片误提交。
- [x] 纯文本默认聚焦输入框，`1`–`9` 只选中，多行粘贴转空格并阻止误提交。

**验收**　按下方 M1–M5 验证。窗口数不随队列增长，普通聊天和决策输入互不污染。重连和多个 Alma 窗口不会引发重复弹窗。

## P4 · 前台策略、通知与焦点

已新增 `decision_presentation.go`、`decision_notification.go`、`decision_tray.go`、`decision_session.go`、`decision_settings.go`、`decision_focus*.go`。按需接入 `menus_tray.go`、`settings_general.go`、会话视图及 `desktop-native/internal/i18n/locales/`。优先沿用现有 MyGo API。

- [x] 落地三种弹窗策略及设置。前台当前会话复用卡片或 Herdr 轻量入口，其他会话显示角标和应用内提醒。编辑期间保护原输入焦点。
- [x] 通知主体按 ID 直达决策，次级按钮查看来源。实现突发合并、过期检查、关闭不取消、托盘数量和全局热键恢复。自动弹窗成功时抑制重复通知。
- [x] 保存呼出前的目标，仅在仍有焦点归还责任时恢复。覆盖 Alma 控件、Herdr Pane、外部应用和用户主动切走。系统拒绝激活时提供手动入口。
- [x] 解析来源，缺失或无效映射时禁用跳转。验证同一会话多请求、不同 Agent 同名项目和来源已关闭的行为。

**待验收**　M6–M10 仍需分别记录 macOS、Windows、Linux X11、Wayland 的运行结果和限制。以上勾选仅记录代码和无窗口测试。交叉编译只证明构建成功。

**2026-12-27 验证**　Linux amd64，Go 1.27.3，Pango。无窗口测试改用 UI 队列消费计时回调，补测已投递回调失效、后续批次和设置页重复提醒。在 `desktop-native` 运行 `go test -race -count=20 -run TestDecisionNotification ./internal/app` 通过。`go test -p 3 -race -count=3 -run 'TestDecision|TestQwQc|TestQuickChat|TestLocalesInSync' -timeout=150s ./internal/app ./internal/api ./internal/sidecar ./internal/i18n`、API 的 `decisioncontract` 竞态、`go vet ./internal/api ./internal/app`、`go build -o /dev/null .` 均通过。决策 Go 文件 gofmt 检查无输出。桌面全量超时前列出的 app 7 项和 nupdate 3 项失败，在独立源码副本及 `0b332a312` 同条件定向重跑均复现，超时原因未确认。

## P5 · 交付与回归

- [x] 新增 `scripts/ask-human/concurrent.py` 及运行说明。启动两个独立 MCP 子进程，以不同选项标记请求 A/B，等待二者真实入队，提示先答 B、再答 A。断言 B 返回后 A 仍阻塞，最终双方 JSON、状态、时间和队列清空正确。异常退出回收自建进程。
- [x] 增加取消、超时、断连和未知请求用例。区分自动化协议测试与真人键盘、焦点验收。使用隔离的 HOME、数据目录和回环端口，保持已有会话、真实 MCP 配置与服务不变。
- [x] 执行下列检查并保留结果，补齐安装、配置、手测、卸载和故障排查说明。检查最终差异，不提交编译产物、凭据和测试数据。
- [x] `scripts/ask-human/concurrent.py` 强制指定 `ALMA_DECISION_DISCOVERY_FILE`，禁止回退宿主实例。
- [ ] 执行 M3 粘贴和初始焦点、M8 macOS 全屏检查。

### 回归命令

全量测试在独立源码副本执行，设置 Git 向上查找边界和临时 HOME。契约测试使用隔离服务，桌面端端到端测试明确连接 Go 主端口。构建产物放在项目内隔离构建目录，结束后清理自建临时产物。

```bash
# 仓库根目录
pnpm typecheck
pnpm exec vitest run
pnpm build:server
pnpm build:web

# Go 主服务和 MCP Adapter
(
  cd server-go
  go test -race ./internal/decision/... ./internal/decisionmcp/...
  go test -tags decisioncontract ./contract
  go test ./internal/server/...
  go test ./...
  go build -o ../build/ask-human/ ./cmd/alma-server ./cmd/alma-ask-human
)
sh server-go/scripts/contract.sh go

# 原生桌面
(
  cd desktop-native
  go test ./internal/app/... ./internal/api/...
  go test ./...
  go build -o ../build/ask-human/ .
)

# 已启动隔离服务与对应桌面后
python3 scripts/ask-human/concurrent.py
git diff --check
```

### 手动验收清单

| ID | 操作 | 预期 | 结果 |
| --- | --- | --- | --- |
| M1 | 同时从两个客户端提问，追加第三条 | 单窗口从 `1 / 2` 更新到 `1 / 3`，无抢焦点和自动增宽 | 待测 |
| M2 | A 输入草稿，切到 B 再展开列表，先答 B | B 独立返回，A 仍等待且保留草稿，摘要与顺序正确 | 待测 |
| M3 | 纯文本提问、多行粘贴、数字键、多选、中文候选、长按 Enter | 纯文本初始聚焦输入框，粘贴换行转空格且不提交，输入框数字正常，候选确认不提交，按键不穿透，选项和文本正确 | 待测 |
| M4 | Esc 后新增请求，再用全局热键或托盘呼出 | 无取消或重复弹出，角标更新，恢复草稿。显式取消仅影响目标 | 待测 |
| M5 | UI 断线重连、调用方退出、短超时与默认选项 | UI 重连恢复，调用方退出清理，超时状态始终为 `timeout` | 待测 |
| M6 | 三种策略下分别聚焦当前会话、其他会话、设置页和外部 IDE | 呈现符合设计，默认 Alma 前台免弹，输入不中断 | 待测 |
| M7 | 点击非队首通知、过期通知、查看会话及关闭通知 | 定位准确，过期不误跳，主窗口打开正确来源，关闭保持等待 | 待测 |
| M8 | 回答最后一项，再测主动切到其他应用、全屏及虚拟桌面 | macOS 全屏不切屏，自动收起并尽力归还焦点，尊重用户切换，平台限制有记录 | 待测 |
| M9 | 普通 Quick Chat 写草稿、切换决策再返回，打开多个 Alma 窗口 | 草稿、尺寸和点击穿透偏好保留，决策不触发屏幕捕获或重复显示 | 待测 |
| M10 | Alma、Herdr Claude Code、Herdr Codex 各自真实调用 | 三者可发现工具并收到正确结果，能定位已映射会话，未知来源安全降级 | Linux X11 候选包分轮通过，见下方实测记录 |

### M10 实测记录（2026-12-28，Linux x86_64）

使用 P7 无头 Sway 回归通过的 relay-only 0.4.3091 候选包（Nix store 路径前缀 `xplmzygp`），桌面自启 Go 服务，隔离 HOME、XDG、Xvfb 和 D-Bus。通过真实模型调用，使用 XTest 在原生 Quick Chat 选择并按 Enter，逐项核对客户端返回值。三次成功调用均为 `answered`。

| 客户端 | 回传选项 | 来源验证 |
| --- | --- | --- |
| Alma `run`（仓库 CLI 加 `ws`，本机网关） | `aa` | 卡片与 Go turn 的线程 ID 一致。点击 View session 后，主窗口标题切到对应 M10 测试线程。 |
| Herdr Claude Code | `cb` | 复测时卡片显示 `hc:t15`，与实际窗格一致。已核对 MCP 原始结果。 |
| Herdr Codex 0.177.4 | `xb` | 卡片显示 `hc:t19`，与实际窗格一致。已核对客户端最终回执。 |

Claude 首轮返回 `Alma decisions unavailable`。当时健康检查成功、发现文件存在，但 `desktop_online=false`，主线程阻塞在门户总线调用。改用独立 D-Bus 后，先核实 `/api/decisions/capabilities` 的 `desktop_online=true` 再提问，原 Claude 窗格复测通过。不要只凭发现文件或工具列表判定就绪。

真实模型调用时，隔离桌面未连接日常 Herdr，两张卡片均显示 Source session unavailable，未开放跳转。

同日另用隔离 Xvfb 桌面接入本机 Herdr Core，打开空白 Claude Code 和 Codex 窗格。由独立 stdio Adapter 传入已核实的 `HC_TERMINAL_ID`，没有再次请求模型。点击 View session 后，主界面先定位到 `target / Map-Cloud-47`（`hc:t1b`），再切到 `target / Map-Cedar-82`（`hc:t1c`），分别收到 `answered` 和选项 `Cloud47`、`Cedar82`。第三题 `Closed47` 等待期间关闭 Claude 窗格，同一卡片的 View session 变为 Source session unavailable，待答数仍为 1，提交后 Adapter 收到 `answered` 和 `Closed47`，角标清空。测试窗格、工作区和桌面已关闭，发现文件已撤销。

以上分轮覆盖真实模型回传和真实窗格跳转。尚未在正式 systemd 单元或宿主 Wayland 上连跑上述流程。

## P6 · Linux daemon 私有作答租约

- [x] 2026-12-27 09:43:42（America/Los_Angeles）批准。双向核验进程和安装身份，私有控制连接绑定单个桌面，禁用未核验的附着。
- [x] 桌面启动与设置切换接入，私有 HTTP/WS 校验实例、PID 和作答权限。Adapter 按发现文件核对运行模式。
- [x] 验证竞争、撤销、重连轮换、旧凭据拒绝和自启兼容。隔离测试运行真实 daemon 与 Adapter，桌面通过测试进程加载原生 sidecar 和 API。
- [ ] 正式 Nix 包与 systemd 用户服务联合验证，覆盖桌面退出、热切换、服务重启和 M1–M10。已完成日常安装替换和部分联调，范围见 P7。

## P7 · 隔离 Nix 桌面与真机验收

- [x] 从当前源码构建 Linux Nix 测试包，保留生产身份校验，在隔离 X11 桌面验证默认后台弹窗、双 Adapter 反序作答、清空隐藏、桌面退出撤销租约和重开轮换。
- [x] 交付 `scripts/ask-human/gui-linux.sh`，自动构建、在独立用户/进程/网络命名空间与 Xvfb 中运行并清理临时文件。
- [ ] 正式 Nix 安装包与 systemd 用户服务联合验证，覆盖桌面退出、热切换、服务重启和 M1–M10。正式包和用户单元均已切换至 0.4.3091。完整矩阵尚未在正式环境重跑。
- [x] Linux X11 候选包的真实 Alma、Herdr Claude Code、Herdr Codex 调用及窗格跳转，见 M10。
- [ ] 宿主 Wayland 快捷键激活与退出清理、macOS 全屏与虚拟桌面、Windows 作答。

2026-12-28，minos，Hyprland 0.57.0。候选桌面退出后 `hyprctl globalshortcuts` 仍有一条 `alma:Ctrl+Shift+Space`，且运行中的绑定表没有该组合键。按授权重启 `xdg-desktop-portal-hyprland.service` 后复查为 `none`。这是本次清理，尚未证明下次退出会自动撤销。

`/dotnix/users/yjin/minos.nix` 增加主机级绑定，仅在 Alma 与 Hyprland 均启用时生成。Home Manager 离线求值及 Lua 文件构建成功。完整 Lua 编译成功，独立加载全部 145 条 `hl.bind` 得到 `config ok`，目标组合键恰好一次。完整 `Hyprland --verify-config` 在已部署和新生成的配置上均退出 139，跳过顶层 `hl.exec_cmd` 仍可复现。GDB 定位到 0.57.0 的验证模式下 `hl.get_monitors()` 解引用空状态，单行即可复现。0.57.2 对照验证通过。最终系统代 596 的 Lua 相对 595 只新增快捷键，保留 Waydroid 规则。

### minos 正式安装复核（2026-12-28，PST）

- 14:55:30 停旧服务。升级脚本传入嵌套参数列表，启动桌面时报 TypeError，未执行自动回滚。15:00:24 桌面从 Noctalia 启动，15:02:01 新用户单元启动，随后桌面附着并恢复中继。保留系统代 595 和 `~/.local/state/alma-upgrades/20261228-3091/backup-live`。运行库与备份库的 SQLite `quick_check` 均为 `ok`。回滚未演练。
- 0.4.3091 正式包、Go 服务、桌面和 CLI 一致。正式 Adapter 的 `tools/list` 返回 `ask_human`，发题及 MCP 撤销使托盘待答数 0 → 1 → 0，随后 ping 正常。本轮未调用付费模型或提交人工答案。
- 原 Noctalia 进程组下门户报 `An app id is required`。15:48:45 经授权仅重开桌面，使用 `app-alma-3091.scope` 后注册成功，daemon PID 223760 保持不变，`desktop_online=true`。两次调用 `hl.dsp.global("alma:Ctrl+Shift+Space")` 观测到 Alma 图层从无到 600×400 再消失。尚未验证物理键和退出后的自动注销。
- 用户级 `~/.local/share/applications/alma.desktop` 调用 `~/.local/bin/alma-scope`，每次分配独立 scope 并使用当前 profile。GIO 解析已验证。该入口尚未纳入 Nix 打包，直接执行原桌面启动器不会自动使用此入口。

### 验证与变更记录

| 日期 | 阶段与版本 | 环境、证据和剩余问题 |
| --- | --- | --- |
| 2026-12-26 | 设计批准，基线 `0b332a312` | 已按源码调研建立两份文档。P0–P5 均待执行，尚无产品测试结果 |
| 2026-12-26 | P0 只读核查，基线 `0b332a312` | 8 项逐条回填。已检查本机服务、来源与桌面能力，尚未进入 P1 |
| 2026-12-26 | P1 独立包，基线 `0b332a312`，未提交 | Linux，Nix Go 1.27.3，在 `server-go` 执行 `go test -race -count=3 -timeout 60s ./internal/decision`（49 项 × 3 轮通过）、`go vet ./internal/decision`、`go build ./...` 通过，`gofmt -l internal/decision` 无输出。覆盖 100 并发、反序回答、终态竞争、墙钟跳变、文本清洗、回环 HTTP 与 WS 权限、重连、断连和关闭。未接入主服务，未覆盖实际 Relay/LAN/Team、daemon、MCP 客户端和桌面。 |
| 2026-12-26 | P1 自启接线，未提交 | Linux，Nix Go 1.27.3。`server-go` 下 `go test -race -count=5 ./internal/decision` 通过（53 项）。修正快照先于事件发布的测试时序，100 并发和反序用例各重复 100 轮通过。`go test -race -count=2 -run ^TestDecision ./cmd/alma-server ./internal/server ./internal/mobilerelay ./internal/teamhost`、`go vet ./internal/decision`、`go build ./...`、`git diff --check` 通过。覆盖禁用、旧实例、无代理回退、取消、两代模拟 Relay 与 Team 拒绝。 |
| 2026-12-26 | 独立进程与原生发送端 | `server-go` 下 `go test -tags decisioncontract -count=1 ./contract` 启动隔离真实 Go 二进制，模拟父进程，验证端口漂移、离线拒绝、能力探测、幂等键拒绝、WS、回答、管道撤销与清理。`desktop-native` 下 `go test -count=1 ./internal/sidecar/`、`go vet ./internal/sidecar/` 通过，模拟子进程覆盖重启轮换。未实测打包 GUI 与 Go 联合运行、实际手机、仅 Node、daemon 授权、MCP 或跨平台交互。 |
| 2026-12-26 | P2 进程与协议，未提交 | Linux amd64，Go 1.27.3。`server-go` 执行 `go test -tags decisioncontract -race -count=3 -timeout 180s ./contract` 三轮通过。真实 Go 主进程、Alma MCP Manager 及独立 Adapter，模拟桌面作答。覆盖工具发现、反序、双线程、ping、超时建议、显式取消、按 ID 中止、EOF、强杀、SIGINT/SIGTERM、租约撤销。健康检查就绪后才启动客户端。`go test -race -count=2 ./internal/decision ./internal/decisionmcp ./internal/mcpclient`、`go test -race -run 'Decision\|TestMCPDirect' ./internal/turns`、Adapter vet 和 `go build ./...` 通过。 |
| 2026-12-26 | P2 Node 与打包 | `pnpm exec vitest run electron/mcp-client.test.ts` 21 项通过，包括 HTTP 中止。`pnpm typecheck` 未通过。锁定依赖下用 TypeScript API 将两份变动 TS 文件在内存中替换为 HEAD，按文件名、错误码与消息比较，基线和本次均 382 条，新增 0 条。`desktop-native` 的 `go test -count=1 ./cmd/almapack` 和 vet 通过。真实 Adapter 交叉编译覆盖 Linux amd64、Darwin arm64/amd64、Windows amd64。未做发布签名、实际安装或 GUI 启动，未实测 Claude Code、Codex、Herdr 与 300/540 秒长等待。 |
| 2026-12-26 | P3 桌面 API，未提交 | Linux amd64，Go 1.27.3。`desktop-native` 下 `go test -tags decisioncontract -race -count=2 -timeout 120s -run TestDecision ./internal/api` 通过。真实 Go 服务和 stdio Adapter，使用原生 API 重连后先答 B，重复提交返回冲突，A 独立取消。模拟父进程，不启动真实 GUI。 |
| 2026-12-26 | P3 视图 | `go test ./internal/i18n ./internal/api`、`go vet ./internal/api ./internal/app`、`go build -o /dev/null .` 和 `CGO_ENABLED=0 GOOS=js GOARCH=wasm go build -o /dev/null .` 通过。17 项决策控制器、视图和窗口测试通过。`go test -race -count=3 -run 'TestDecision\|TestQwQc\|TestQuickChat' -timeout=150s ./internal/app ./internal/api ./internal/sidecar` 通过。以打包 Pango 库检查 MyGo 600×400 和 380×250 渲染，修复窄屏列表内容与标题栏重叠。M1–M5 的系统窗口、输入法、快捷键与焦点仍待手测。 |
| 2026-12-27 | P5 隔离回归 | concurrent.py --auto 两轮通过。先 B 后 A、ping、重复作答、未知 ID、取消、超时、EOF、强杀及清空。另测 300.02 秒和 540.04 秒超时，分别收到 20、36 次进度，队列清空。桌面由测试模拟。 |
| 2026-12-27 | 构建和全量回归 | pnpm build:server、CGO_ENABLED=0 pnpm build:web、哈希 WASM gzip 校验通过。typecheck 382 条诊断，P2 对照新增 0。MCP Vitest 21 项通过，全量 28 文件失败、25 项失败、8765 项通过、41 项跳过。Go 全量 216 包通过、49 项失败，六包抽查中 server、turns 在基线也失败。桌面 API 通过，app 10 分钟超时，nupdate 失败。全量黑盒契约 30 分钟超时。未确认所有失败归因。 |
| 2026-12-27 | P6，Linux amd64，Go 1.27.3，未提交 | `sh scripts/ask-human/daemon-linux.sh` 五轮通过。每轮两次授权，验证真实作答、断开释放、发现文件清理、实例轮换、TCP 拒绝。`server-go` 下 `go test -race -count=3 ./internal/decision ./internal/decisionmcp ./cmd/alma-server`、对应 vet、`go test -tags decisioncontract -race -count=1 -timeout 180s ./contract` 通过。桌面 `go test -race -count=3 -run '^TestDecisionDaemon' ./internal/api ./internal/sidecar`、sidecar/api/app vet、Linux 和 js/wasm 构建通过。未验证正式 GUI、真实 systemd 或完整仓库回归。 |
| 2026-12-27 | P7 隔离 Nix GUI，Linux x86_64，未提交 | `sh scripts/ask-human/gui-linux.sh` 从当前源码构建临时 Nix 包并运行通过：默认后台自动弹窗、两个真实 Adapter 反序作答与 ping、队列清空隐藏、桌面退出撤销租约并删发现文件、重开获得新实例。使用真实 Go daemon、Adapter 和原生桌面连接代码。测试包在隔离命名空间中复制为 root 属主副本，测试启动器绕过正式 relay-only 守卫；未验证正式 Nix 安装、systemd、Wayland、macOS/Windows 或真实客户端，日常安装未改动。 |
| 2026-12-27 | 全量回归归因对照，当前源码 vs HEAD `0b332a312`，未提交 | 在隔离源码副本、同一环境条件下运行。Go `go test -count=1 -p 4 ./...`：当前 59 项失败、基线 58 项，唯一差异为 `threads.TestLocalHubHandoverWaitsForTheBridge`；`threads` 源码与基线逐文件一致，该用例单独 `-count=10` 及整包 `-count=3` 在两边均通过，判定为并行负载下的时序偶发。Vitest `pnpm exec vitest run`（顺序单跑）：当前 25 文件/22 项失败、8768 通过，基线 24 文件/21 项失败、8767 通过；唯一差异 `archive-preview` 在整包 worker 状态下列出宿主 `past:agy:*`，单独运行两边均通过且测试文件与基线一致。桌面 app 整包 `go test -timeout 15m ./internal/app` 在 `TestClientOnlySettings` 活跃渲染时超时（包内 2375 项测试）；该测试单独耗时当前 39.9 秒、基线 37.2 秒，基线此前 10 分钟也超时，属于套件耗时而非死锁。契约全量 794 项、30 分钟超时系大量 30–60 秒等待累积；抽样 `TestAuthB16Flow` 当前与基线同样失败（quota 429 hits 2 vs 5），新增决策契约仍由 `decisioncontract` 单独通过。 |
| 2026-12-27 | 并排 Nix store + 临时 systemd 验证，Linux x86_64，未提交 | 从当前源码构建 `/nix/store/89ybr4dydf4vw5xz4y2761d0l26f6x2b-alma-decision-test-0.4.3081`（root 属主），用独立临时用户单元启动真实 Go daemon（端口 36483、独立数据目录），确认发现文件 `daemon: true` 且 PID 与单元一致；在独立 Xvfb 中启动 Nix store 桌面，生产身份校验通过、`desktop_online` 为真；真实 Adapter 提问并由键盘作答，退出桌面后租约撤销、发现文件删除。期间发现测试桌面若继承宿主 `XDG_CONFIG_HOME` 会尝试改写现有 `~/.config/systemd/user/alma-server.service`；隔离 `XDG_RUNTIME_DIR` 阻止了 `daemon-reload`，已按原内容恢复单元文件并与 systemd 内存加载值核对，现有 `alma`/`alma-server` PID 与远程连接未变。正式 relay-only 守卫仍固定 0.4.3080/`alma-server.service`，仓库无正式打包配方，本机安装未替换。 |
| 2026-12-27 | minos 独立候选包 | `/etc/nixos/pkgs/alma` 增加显式 `askHuman` 参数。`sh scripts/ask-human/build-relay-linux.sh` 构建 `/nix/store/459m4dv4a3gaq8abkhsjgx6lx4drkc35-alma-relay-only-0.4.3091`，smoke 通过 22 个 ELF 检查。`ALMA_GUI_CANDIDATE` 模式保留守卫，私有 Xvfb 中双请求反序作答、退出撤销、重开轮换通过。默认输出仍为原 0.4.3080。宿主 `NeedDaemonReload=yes`，未重载或激活。正式用户单元迁移与回滚仍待维护窗口。 |
| 2026-12-27 | 无头 Sway 1.12 与 Linux 租约修正 | 并发测试复现连接被撤销后窗口关闭，daemon 对同一 pidfd 首次判死、立即复查存活。未直接捕获首次 errno。两端对 EINTR 重试，单测注入两次中断后分别模拟空闲、就绪、EBADF 和 EIO。decision、decisionmcp 及桌面 sidecar、api 决策竞态三轮，相关 vet、daemon-linux.sh 五轮通过。新候选 `/nix/store/xplmzygp9df4mh6r9h408v8m4ylp6g6w-alma-relay-only-0.4.3091` 通过 22 个 ELF 检查。三路并发跑 GUI，拒绝激活 12/12、layer-shell 5/5、X11 1/1。Wayland 禁用 XWayland，验证原生窗口、外部键盘输入、真实 Adapter 作答、实例连续性和退出重开。拒绝激活模式还验证手动选窗、切到第三个窗口后取消不抢焦点。未接入宿主门户、托盘、通知或真实客户端。 |
| 2026-12-28 20:49 PST | 上游同步前验证，基于 `afd52586e` 的未提交工作树 | [当前规则表](../scripts/ask-human/upstream/README.md#接入检查ast)共 20 条，服务端 8 条、侧车 4 条、Quick Chat 8 条。候选包 `/nix/store/24npjzh871ccgl52n6ddgsdd6n1b2inr-alma-relay-only-0.4.3091`。首轮 `internal/sidecar` 失败，缩短临时路径后重跑通过，根因尚未确定。`verify.sh full --candidate` 退出 0，22 项通过、0 项失败、0 项跳过、0 项人工待验，另有 1 项上游预检待人工复核（`REVIEW`）。`test_verify.sh` 92 项通过。本轮未 rebase，未执行全仓 `compare.py --full`，未调用真实模型。 |
| 2026-12-28 21:02 PST | 托盘缓存调整后最终复验，未提交 | 最终候选 `/nix/store/czqmwrcfzbw8s1qaflyvs15k2m0sxayc-alma-relay-only-0.4.3091` 构建成功，smoke 检查 22 个 ELF。`verify.sh full --candidate` 退出 0，22 项通过、0 失败、0 跳过，另有 1 项上游复核。对 `2fe822371` 与基线 `0b332a312` 使用内存 `git merge-file -p` 逐文件比较，21 个重叠文件中，`afd52586e` 的 6 个冲突文件在工作树降为 5 个，剩余 `view.go`、`go.mod`、`go.sum`、`mobilerelay/client.go`、`server/server.go`。预检默认只看提交。尚未 rebase 或激活。 |
| 2026-12-28 PST | P1.2 减小主干侵入，Linux，未提交 | 相对 `HEAD^`：`desktop-native/internal/sidecar/sidecar.go` 由 +45/−6 降到 +3/−1（决策状态聚合为 `decState` 一个字段；`attachServer`、`stopDecisionsLocked`、`DecisionAnswerToken`、`revokeDecisionLocked` 移入 `decision_server.go`，锁内顺序与 `Stop` 语义不变）；`desktop-native/internal/app/menus_tray.go` 由 +11/−3 降到 +4/−2（原 `key += "+" + i18n.Language()` 行保留，`decisionTrayKey/Tip/Items` 移入 `decision_tray.go`）。`wiring.go` 的 `sidecar-stop` 改为检查 `stopDecisionsLocked` → `fa6Stop`，新增 `sidecar-decision-stop` 检查锁内 `cancel` → `Close` → `revokeDecisionLocked`，负例改到 `decision_server.go` 并新增删除 `stopDecisionsLocked` 的用例。Nix Go 1.27.3、`CGO_ENABLED=0 -mod=readonly`：`go test ./internal/sidecar`、`go test -run 'TestDecisionTray\|TestMenusTray\|TestDecision' ./internal/app`、`go vet`、GOOS windows/darwin/js 构建、`sh scripts/ask-human/upstream/test_wiring.sh` 全部通过。 |
