# 快速决策弹窗（ask_human）设计

2026-12-26 批准方案 B · 调研基线 `0b332a312` · [实施计划与验证记录](ask-human-plan.md)

本文定义目标行为。实现与验收状态见实施计划。本文档持久化设计，运行时的请求和输入草稿仅存于内存。

## 1. 范围与取舍

Alma 内置 Agent 和本机 Herdr 托管的 Claude Code、Codex 主动调用同一个 MCP 工具 `ask_human`。用户可以快速选方案、补充文本、显式取消或暂存。每次调用独立等待自己的结果。

采用最小侵入式 Fork。现有 [PluginContext](../electron/plugins/context.ts#L1038) 支持工具和 [Side Dock 面板](../desktop-native/internal/app/plp_panel.go)，缺少 Quick Chat 视图插槽和原生焦点控制。纯插件可做收件箱，难以满足全局热键和窗口复用要求。独立浮窗会争夺焦点，双栏并列回答在默认 600 × 400 的窗口中挤占上下文空间。采用单张可编辑卡片，按需展开队列列表。

一期不自动拦截 CLI 权限提示，不代替现有 Tool Approval，不自动执行命令，不实现手机或 Channels 作答，不承诺重启恢复。远程 Herdr 主机直连本机回环地址不在本期范围。

一期桌面呈现仅覆盖 `desktop-native` 原生端，不改造 Electron/Web 前端。P0 确定 Alma 内置 Agent 复用或桥接 `userquestion` 的可行性，或按场景区分工具描述。外部 Claude Code、Codex 通过 `docs/ask-human.md` 获取工具说明和 `CLAUDE.md`、`AGENTS.md` 引导片段，避免与自带提问工具冲突。

## 2. 三层边界

```text
Alma / Claude Code / Codex（各自启动 stdio MCP Adapter）
    │  tools/call → 一次可取消的本地 HTTP 等待
    ▼
server-go · Decision Service（每个 Alma 服务实例一条权威队列）
    │  WS 变化通知 → 受保护的 HTTP 快照、回答、取消
    ▼
desktop-native · 呈现控制器 → Quick Chat / 会话内卡片 / 通知与角标
```

- 协议层只处理 MCP 协商、Schema、来源提示、请求取消和结果转换。多个 Adapter 不各自建队列，不要求外部 CLI 经过 Alma 工具执行器。
- 队列层拥有 ID、顺序、校验、截止时间和唯一终态。参考 [userquestion.Dispatcher](../server-go/internal/userquestion/userquestion.go) 的等待机制，保留既有提问和审批语义。服务生命周期独立于 Node 子进程。
- 桌面层控制窗口、草稿和通知。全应用仅一个呈现控制器负责自动呼出。Quick Chat 子窗口也有 [独立连接](../desktop-native/internal/app/app.go#L432)，收到同一事件不能再创建窗口。会话内和弹窗共用决策卡片与按 ID 索引的草稿。

## 3. MCP 契约

工具名 `ask_human`，stdio 传输。声明 `inputSchema` 和 `outputSchema`。成功结果使用 `structuredContent`，并在文本内容中返回等价 JSON，便于不同客户端读取。日志只走 stderr，禁止记录问题正文、凭据和回复。

| 输入字段 | 类型与默认值 | 规则 |
| --- | --- | --- |
| `title`、`question` | 必填 string | 去除首尾空白后非空 |
| `context` | string，可省略 | 纯文本、代码或命令，默认折叠、展开限高，可滚动 |
| `options` | array，默认 `[]` | 每项含非空 `id`、`label` 和可选 `description`，ID 唯一 |
| `multi_select` | boolean，默认 `false` | 单选最多一个，多选返回去重后的 ID 数组 |
| `allow_free_text` | boolean，默认 `true` | 允许仅用文本作答或补充选项。禁用时必须提供选项 |
| `source_agent`、`session_id` | 可选 string | 展示与跳转提示，不能证明身份 |
| `timeout_sec` | 正整数，默认 `300` | 自入队起计时，排队、暂存及切换不重置 |
| `default_option_id` | 可选 string | 必须引用已有选项，仅作超时建议 |

所有业务终态都返回四个字段。`responded_at` 为服务端终结时刻，使用 RFC 3339 UTC。示例为用户选择仅预览并补充说明。

```json
{
  "status": "answered",
  "selected_option_ids": ["preview"],
  "free_text": "请先生成脚本。",
  "responded_at": "2026-12-27T01:02:15Z"
}
```

| `status` | 选项与文本 | 含义 |
| --- | --- | --- |
| `answered` | 至少一个合法选项或允许的非空文本 | 用户显式提交。高风险操作仍须走原有权限检查 |
| `cancelled` | `[]` 和空字符串 | 用户显式取消 |
| `timeout` | 有默认值时为 `[default_option_id]`，否则 `[]`，文本为空 | 到期未答。默认值不代表授权 |

不预选默认答案。禁止未知选项、违反单选限制或禁用文本后提交文本。输入非法、服务不可用、队列满、鉴权失败属于工具或协议错误，不伪造人工回应。MCP 取消、stdio EOF、下游断连触发清理，已断开的调用方无法接收结果。服务重启导致等待失败，Adapter 不自动重放提问。

- **来源解析优先级**　Adapter 运行时上下文（Herdr 环境变量、启动参数）和 MCP `_meta` 优先于模型填写的 `source_agent`、`session_id`。不得依赖模型猜填内部 ID 触发内联呈现。
- **时限与保活**　`timeout_sec` 须在服务端 `[min_timeout_sec, max_timeout_sec]` 内，数值按 P0 客户端上限实测回填。携带 `progressToken` 时，Adapter 等待期间每 15–20 秒发送一次 `notifications/progress`，供支持重置超时的客户端续期。
- **文本清洗**　入队或渲染前剥离标题、问题、上下文、选项文案中的 ANSI 转义、非打印控制字符和 Unicode 双向覆盖符（含 RLO/LRO），防止破坏排版或伪装命令。
- **HTTP 状态**　`POST /api/decisions/ask` 三种业务终态均为 `200 OK` 与结构化 JSON，超时不用 408。正文超限返回 413 并提示模型摘要后重试，队列满返回 429 或 503，重复提交已终结请求返回 409 Conflict。

## 4. 队列与同步

按入队顺序维护 FIFO 和 `request_id → entry` 映射。每项持有不可猜测的唯一 ID、请求、截止时间、容量为 1 的结果通道和取消清理句柄。FIFO 决定默认展示顺序，用户可跳过队首先回答其他请求。支持同一会话同时提问。

| 拟议本地 HTTP 接口 | 使用者 | 语义 |
| --- | --- | --- |
| `POST /api/decisions/ask` | Adapter | 校验、入队并阻塞到终态或连接取消 |
| `GET /api/decisions/pending` | 桌面 | 返回实例标识、版本号及按 FIFO 排序的请求，含 `request_id`、`created_at`、`expires_at` |
| `POST /api/decisions/:id/answer` | 桌面 | 按 ID 提交 `selected_option_ids`、`free_text` |
| `POST /api/decisions/:id/cancel` | 桌面 | 用户显式取消指定请求 |

- 所有终结路径共用 `finalize`。锁内校验 ID、截止时间和状态，移出队列及映射，递增版本。锁外停止计时器与取消回调、唤醒等待者并发布事件。不得持锁等待网络、UI 或扩展钩子。服务关闭释放全部等待者。
- 到达截止时间后提交按超时处理。请求已经终结或不存在时，提交返回冲突或不存在，UI 刷新快照，绝不将答案交给下一项。错误或未知提交结果时保留草稿，待快照确认。
- 通过现有 [线程 WS 服务](../server-go/internal/threads/ws.go) 发送 `decision:created`、`decision:resolved`、`decision:cancelled`、`decision:expired`。事件仅携带实例标识、`revision`、`request_id`、`pending_count`，不广播标题、命令和回复。若共享通道无法隔离非本机订阅者，复用 WS 基础设施建立受限通道。
- 启动、重连、版本缺口、提交冲突时拉取快照。合并突发刷新，忽略同一实例的旧版本。新实例出现时重置版本和旧草稿。UI 断线不等于调用方断线。
- 到期后通过可选 `EscalationHook.OnTimeout(ctx, request)` 发出扩展通知，默认无操作。释放等待者优先，钩子须有时限和并发上限。未来若要继续等待手机作答，须另行定义终态前的升级流程。

- **长等待**　`/api/decisions/ask` 显式调用 `http.NewResponseController(w).SetWriteDeadline(time.Time{})` 清除本请求写截止时间，核实中间件 `Unwrap()` 兼容性。
- **休眠校时**　部分系统休眠会暂停单调时钟。以墙钟 `expires_at` 为准，短周期校时或唤醒检查补偿 `time.Timer` 漂移，防止 UI 归零后仍阻塞。
- **单一状态源**　同进程的主窗口和 Quick Chat 共用一个决策 Store，状态、草稿和提交锁只维护一份，避免重复决策 WS 连接。

## 5. 本地安全与兼容性

[打包默认启用 Go](../desktop-native/cmd/almapack/gs1_goserver.go)，[主监听](../server-go/cmd/alma-server/main.go#L204) 默认 `127.0.0.1:23001`，端口可能变化。Adapter 需定位同一服务实例并校验地址，不转发到任意 URL。仅 Node 模式、禁用 Go 路由或版本不匹配时明确提示能力不可用。

[Origin Guard](../server-go/internal/originguard/originguard.go) 主要防范网页访问，普通本地程序默认无密码。复用回环监听、来源检查和现有本机通信机制，补充独立的提问与桌面作答权限。不得将 Node 桥接密钥交给 Agent。拒绝 LAN、Relay 与未授权网页访问，包括经本地代理转发的请求。凭据传递、轮换、请求大小与容量上限须在接入前验证并记录。具备同用户任意代码执行能力的进程仍有访问本机资源的风险。

来源仅允许解析为已知 Alma Thread 或 Herdr 会话。复用 [会话链接](../desktop-native/internal/app/session_link.go)，Herdr 可参考 [终端标识映射](../electron/herdr/codex-session.ts#L1451) 的 `HERDR_PANE_ID`、`HC_TERMINAL_ID`。来源无法可靠匹配时说明原因并禁用跳转，不打开任意链接。通知不显示原始命令或敏感上下文。

- **非对称凭据与重启恢复**　桌面作答凭据 `answer_token` 仅由拉起服务的原生主进程通过内存或私有父子通道持有，不落盘。`0600` 发现文件仅含 `{instance_id, port, ask_token, pid}`，或以 `0600` Unix Domain Socket 承载 `/ask`。Adapter 每次发起请求及连接失效时按需重读，适配重启后端口和凭据轮换。
- **测试隔离与退出清理**　`ALMA_DECISION_DISCOVERY_FILE` 可覆盖发现路径。Adapter 收到 `SIGINT`、`SIGTERM` 时先取消所有在途 HTTP Request Context 再退出。

### 5.1 首轮实现边界（2026-12-26）

- 单实例最多 128 条待办，单次 POST 正文最多 64 KiB。`timeout_sec` 暂定 1–540 秒，缺省 300 秒，给 600 秒客户端预算留出余量。非法请求返回 400，正文超限 413，队列满 429，服务关闭 503。作答和取消成功返回 204。最近终结的 ID 最多保留 256 条、60 秒，重复提交返回 409，未知或已淘汰的 ID 返回 404。
- Linux、macOS 打包桌面自启 Go 子进程时，父进程生成作答凭据，仅向继承的匿名管道写入 SHA-256 校验值（64 位小写十六进制加 LF）。`ALMA_DECISION_FD` 只传描述符编号。写端关闭即撤销服务并释放等待。daemon、附着实例、Node、命令覆盖、Windows 暂不启用该通道。
- Go 主监听在 Origin Guard 后、幂等中间件前接管决策路径。携带非空 `X-Alma-Idempotency-Key` 返回 400，能力关闭返回 503，禁止回退 Node。Relay、LAN 共享处理器和 Team 入口拒绝 HTTP 与 WS 转发。

- 默认发现位置为 `<dataDir>/decisions/instance.json`，显式覆盖路径必须是绝对路径且父目录已存在。目录 0700，文件 0600，发布者持有目录独占锁，原子替换并按文件身份清理。所有决策请求携带 `X-Alma-Decision-Instance` 与角色 Bearer。提问权可调用 `GET /api/decisions/capabilities` 和 ask，桌面权可查询、作答、取消及订阅 `/ws/decisions`。能力响应含 `version`（1）、`instance_id`、`desktop_online`、`max_timeout_sec`。父子模式没有已认证的桌面 WS 时新提问返回 503，已有提问保留至终态或父进程撤销。

## 6. 窗口与通知

设置位于 General → Quick Chat，拟用 `decisions.popupPolicy`，取值 `always`、`when-background`（默认）、`manual`。`notifications`、`showBadge`、`restoreFocus` 默认开启。手动入口始终可用。策略只决定自动呈现，用户主动点击或使用快捷键优先。

| 默认策略下的情境 | 行为 |
| --- | --- |
| Alma 在后台，首条请求到达 | 记录前台目标，显示并聚焦决策窗口。成功时不再发系统通知，失败时降级通知 |
| Alma 聚焦且正在查看来源 | 当前会话内卡片或 Herdr Pane 上方的轻量入口，不夺走输入焦点 |
| Alma 聚焦在其他会话、设置或 Quick Chat 输入中 | 应用内提醒与来源角标，保留当前输入 |
| 决策已可见 | 更新计数，保持当前项与键盘焦点 |
| Esc 暂存或用户主动离开 | 不重复弹出，合并提醒并保留待办。主动呼出或队列清空后解除暂存 |
| 用户提交或当前项过期 | 仍有请求则显示下一待办，清空时收起决策窗口。后台清理不抢焦点 |

`always` 允许前台自动呼出，仍保护正在编辑的草稿和暂存状态。`manual` 只显示提示入口。前台判断覆盖本机多个窗口，参考 [通知路由](../desktop-native/internal/app/nt_route.go)。同一实例只发一份通知。

通知主体和「立即回答」按 `request_id` 打开对应决策，即使它不在队首。「查看会话」才聚焦主窗口，保留 pending。通知动作不可用的平台在卡片内保留该入口。关闭通知不改变队列。过期通知不得跳到另一条问题。合并通知进入队列概览。

复用 [Quick Chat](../desktop-native/internal/app/qw_qc.go) 的原生 Panel、主题和置顶逻辑。决策模式跳过 Hummingbird 捕获、点击穿透和普通聊天的 Esc 销毁路径。保存普通聊天草稿、尺寸和偏好，展开概览不覆盖原窗口尺寸。恢复焦点前确认用户没有主动转往其他应用。macOS、Windows、X11 和 Wayland 分别实测，系统拒绝激活时保持现有焦点并提供手动入口。

**macOS 全屏空间**　优先用非激活面板 `NonactivatingPanel` 在当前全屏空间上方接管键盘并按面板语义归还焦点。若必须激活主应用且其他全屏空间活跃，降级为系统通知，禁止强行切屏。

## 7. 键盘与多请求布局

单条隐藏导航，多条显示 `1 / 3 待决策`、来源、剩余时间及切换按钮。点击计数展开左侧摘要列表，右侧始终保留唯一可编辑卡片。小屏采用覆盖列表。新请求不自动增宽窗口，剩余不足 60 秒仅提示，不重排。每条请求独立保存选择、单行文本和上下文展开状态，终结即清除。

| 操作 | 目标行为 |
| --- | --- |
| `1`–`9`、上下方向键、`Space` | 选项区数字选择，方向键导航，空格切换多选。更多选项可滚动访问 |
| `Enter`、`Tab`、`Shift+Tab` | 显式确认有效答案，或切换控件。输入框数字正常输入，IME 组词期间不提交 |
| `Ctrl/Cmd+←/→` | 切换请求。编辑时保留系统文本导航，提供可点击替代入口 |
| `Ctrl/Cmd+L`、`Ctrl/Cmd+O` | 拟用于展开概览、查看来源。仅限决策视图，落地前检查快捷键冲突 |
| `Esc`、窗口关闭、失焦隐藏 | 保留 pending 和草稿。仅显式取消按钮返回 `cancelled` |
| [现有全局热键](../desktop-native/internal/app/menus_global.go#L21) | 默认 `Ctrl/Cmd+Shift+Space`。有待办时恢复决策，否则沿用普通 Quick Chat 行为 |

提交期间锁定当前请求，忽略长按重复事件。切换或自动推进后，旧按键不得落到新卡片。焦点回到原 Alma 控件、Herdr Pane 或外部应用时，避免覆盖用户主动选择的新目标。

**初始焦点与防误提交**

- 无选项时直接聚焦文本框。
- 选项区 `1`–`9` 仅高亮或切换，单选、多选均由 `Enter` 显式确认，单选后仍可补充 `free_text`。
- 单行输入框粘贴多行文本时将换行规范化为空格，拦截粘贴引发的提交事件。

## P0 核查结论与接入约束（2026-12-26）

本节细化 §1–7。实测环境和未验项目见 [P0 证据表](ask-human-plan.md#p0-evidence)。以下参数为工程建议，未将客户端文档值当成本机实测上限。

### 运行实例与权限

- [桌面 sidecar](../desktop-native/internal/sidecar/sidecar.go#L103) 会附着已有服务，也可自行启动。优先用 `ALMA_PORT`，默认 23001，普通服务端口冲突会漂移。daemon 严格绑定。启动方以实际监听成功的端口发布发现信息，按数据目录隔离。先核对 `/api/health` 的 Go 版本和 daemon 标志，再用带版本的决策能力探测核对实例与桌面是否在线。仅健康响应不足以证明支持决策。未启用 Go 路由、仅 Node、无可信桌面或版本不符时快速报不可用，不向 Node 代理决策数据。
- 选 `0600` 发现文件，父目录 `0700`，Windows 使用当前用户专属 ACL。服务端原子替换，退出时仅清除本实例记录。严格校验所有者、权限、普通文件、字段、端口和实例，禁用代理与重定向。覆盖变量一经指定，缺失或无效即失败。请求发出后连接失效可刷新发现信息，但不得自动重放。重启轮换两类凭据。
- [父子启动](../desktop-native/internal/sidecar/sidecar.go#L170) 在 Linux 和 macOS 自启时使用继承管道（Windows 私有继承句柄待实现），桌面生成 `answer_token`，只向 Go 服务交付验证材料，禁止进入命令行、环境、日志、发现文件或 Node 子进程。
- **Linux daemon 授权（2026-12-27 批准 P6）**　[附着受管理后台服务](../desktop-native/internal/sidecar/fa6_claim.go#L124) 时，经 Linux 抽象 Unix socket `@alma.decisions.v1.<uid>.<port>` 建立单一作答租约。两端通过 `SO_PEERCRED`、`SO_PEERPIDFD`、`/proc/<pid>/exe` 核验同用户、进程存活、同包路径、文件身份及安装目录权限。地址本身不提供授权。此机制信任本机内核、系统安装和原生进程运行环境，不能防御已被注入或受控的合法进程。
- 桌面只向控制连接提交随机凭据的 SHA-256 摘要。服务发布带 `daemon: true` 的发现记录后返回实例 ID。桌面校验实例、端口和 PID，桌面 HTTP/WS 使用同地址加 `.http` 并重新校验对端和租约 PID。TCP 仅向 Adapter 开放提问与能力查询。控制连接关闭、异常输入或进程退出时撤销，关闭等待、移除发现文件。重连建立新实例，旧租约不恢复。核验失败不回退 TCP 作答。
- [Relay 会转发线程流](../server-go/internal/mobilerelay/responder.go#L610)，故选复用 Go WS 注册和桌面 Socket 基础设施的独立 `/ws/decisions`，仅主控制器订阅。握手要求作答权限，凭据不放 URL。HTTP 与 WS 均执行本机、Host、Origin、角色和实例检查。Relay、LAN、Team 入口显式拒绝决策路径，[FromPhone](../server-go/internal/mobilerelay/phoneproof.go#L37) 只作补充。拒绝携带浏览器来源的非桌面请求，不依赖回环地址判断转发身份。

### 调用链、时限与限额

- 保留 `userquestion` 处理会话内问卷、既有 ACP 和手机流程。需要桌面跨应用决策时显式使用 `ask_human`，同一问题不双发。内置 Agent 继续走 MCP。外部指南分别写入使用文档的两套提示片段，不改宿主项目指令。
- [Manager](../server-go/internal/mcpclient/manager.go#L867) 按服务复用连接，现有 `tools/call` 只组装名称与参数。仅为明确注册的本地决策 Adapter 增加逐调用 `_meta.thread_id`，从 [Go turn](../server-go/internal/turns/mcp.go#L207) 取真实 `ThreadID`。`turnSession` 可能取网关头，[Node 子代理](../electron/llm-session.ts#L24) 会合成会话 ID，均不能盲当线程 ID。未验证来源仅显示标签，禁用自动内联和跳转。Herdr 优先用运行环境解析当前 Pane，再校验所属实例，处理 `hc:` 前缀。不要向其他 MCP 服务泄露线程 ID。
- [Node MCP 桥](../server-go/internal/mcpclient/bridge.go#L34) 使用 `context.WithoutCancel`。需让决策调用单独传递 Agent 中止信号，验证 Node 请求确实中断或显式发取消。Go RPC 取消会下发 `notifications/cancelled`。Adapter 按调用 ID 取消 HTTP，EOF、信号和生命周期结束取消全部请求。单独监听输入 EOF，避免只依赖 SDK 等待所有 handler 返回。
- 已采用 [Go SDK v1.3.0](https://github.com/modelcontextprotocol/go-sdk/blob/v1.3.0/mcp/server.go#L1379) 要求 Go 1.23，仓库 Go 1.26 满足语言版本要求。普通调用异步分发，[取消通知抢先处理](https://github.com/modelcontextprotocol/go-sdk/blob/v1.3.0/mcp/transport.go#L182)。有 token 时每 15 秒发送递增的 `NotifyProgress`，终结立即停发。SDK 可发进度不代表客户端延长总时限。
- [Alma RPC](../server-go/internal/mcpclient/rpc.go#L199) 按固定 600 秒工具调用预算计时，不因进度重置。[Codex 文档](https://developers.openai.com/codex/mcp/) 默认 60 秒，必须显式配置 `tool_timeout_sec = 600` 才能覆盖默认 300 秒。[Claude Code 文档](https://code.claude.com/docs/en/mcp) 每服务 `timeout` 单位毫秒，覆盖 `MCP_TOOL_TIMEOUT`，建议 `600000`，总时限不会因进度续期。保留 60 秒传输余量，暂拟 `[1, 540]` 秒，默认 300。真实客户端实测前不认定此区间已验证。未配置的 Codex 不能保证等待 300 秒。
- 建议队列 128 条，满时 429。单请求原始 JSON 上限暂定 64 KiB，超限 413 并提示缩短上下文。关闭或不可用 503，未知 ID 404，已终结 409。建议仅保留有界、短期终结 ID 记录，记录淘汰后视为未知。以上为选型，待压力验证。真实客户端可用时长待 P2 实测。

### P2 已实现的客户端边界

- [注册与使用说明](ask-human.md)列出三种客户端示例。Go MCP 管理器仅为注册名 `alma-ask-human`、命令绝对路径且文件名同名、无 URL 且传输为 stdio 的 `ask_human` 注入线程元数据。Node 桥没有可靠 Go ThreadID 时不注入，单独传递该工具的中止信号。
- 每次调用读取发现文件。健康探测与协议能力探测共用 4 秒预算。健康响应须为本用户、运行模式与发现文件一致且状态正常，仅 Linux 接受 daemon，拒绝版本冲突，允许未注入版本的开发构建。能力响应须匹配实例、版本 1、在线桌面和请求时限。提问等待预算为请求时限加 10 秒。禁止重定向与重放，错误不返回人工终态。
- 跨进程结果验证覆盖状态、选项、文本、UTC 时间和超时建议。客户端退出和 EOF 清理所属等待。来源字段仅供提示，实际映射和跳转留待桌面校验。

### HTTP 与时钟

- [Go 入口](../server-go/cmd/alma-server/main.go#L412) 仅设 30 秒 `ReadHeaderTimeout`，`WriteTimeout` 当前为零。[路由就绪检查](../server-go/internal/server/server.go#L3635) 的 30 秒仅用于启动检查。仍按 §4 显式清除写截止时间，处理返回错误，禁止无声忽略不兼容包装。
- [幂等层](../server-go/internal/idempotent/idempotent.go#L107) 会缓存结果并通过 `WithoutCancel` 去掉断连信号，recorder 没有 `Unwrap()`。在 Origin Guard 之后、幂等处理之前按规范化路由排除决策接口，拒绝其 `X-Alma-Idempotency-Key`，保留原始 writer 与请求上下文。注册时使用 `WantBody=false`，鉴权后限流读取，避免通用 50 MiB 预读。新增路由组不依赖 Node 就绪任务，不使用 `ErrDefer`。
- 墙钟按 UTC 时间戳比较，显式移除单调时钟分量。队列非空时每秒复核一次，按唤醒后的首次调度补过期。计时器回调、回答和取消均重查截止时间，时钟回拨未到期时重设定时器。测试覆盖正反跳时和临界竞争。

### 桌面端

[Quick Chat](../desktop-native/internal/app/qw_qc.go#L118) 是同进程独立 App，保留普通聊天原有连接。由根窗口持有共享 Store，子窗口仅消费决策状态。以原生构建约束隔离入口，Web 构建不连接决策服务。`Ctrl/Cmd+L` 与聊天输入、`Ctrl/Cmd+O` 与编辑器冲突，仅在决策卡片拥有键盘焦点时拦截，文本输入、IME 和终端优先。Wayland 经 GlobalShortcuts 门户注册，失败保留托盘和应用内入口。macOS [面板选项](../desktop-native/third_party/mygo/internal/darwin/window.go#L218) 满足非激活和跨空间前提，仍须实机验证全屏与键盘归还。无法确保原空间安全时仅通知。

### P3 已实现的桌面行为

主窗口通过独立的决策 WebSocket 订阅失效事件，连接成功后读取完整快照。重连和提交后强制刷新。按连接、实例和修订号过滤滞后响应。临时断线保留本实例草稿，侧车更换凭据或实例时清空旧状态。浏览器构建不建立连接。

Quick Chat 子窗口共享根控制器。空队列首次变为非空时，只有 Alma 无窗口聚焦且没有可见 Quick Chat 才尝试自动显示。暂存后新增请求不重复弹窗。概览宽度阈值为 680 个逻辑像素，窄屏时卸载被遮挡的编辑控件，保留草稿，避免 Tab 移入不可见输入框。默认策略可在通用设置中修改。

### P4 呈现与 P5 验证边界

本机偏好 decisions.popupPolicy 支持 when-background、always、manual。通知、数量角标、归还焦点默认开启。根窗口在 UI 线程按实例和请求 ID 去重，350 毫秒内合并新请求。决策窗口可见且聚焦，或前台已有应用内入口时抑制系统通知。通知隐藏问题正文，点击时重新校验实例、在线状态、有效期和目标。用户主动切走后放弃归还焦点，Wayland 的激活由合成器决定。支持 layer-shell 时，Quick Chat 浮层可请求独占键盘。普通窗口被拒绝激活时，用户可通过合成器手动选窗。隔离回归用外部 GTK 输入框核对按键实际去向。

来源仅匹配已加载的本地线程或在线本机 Herdr 窗格，保留 hc: 命名空间。冲突、离线或过期时不跳转。自动脚本使用真实服务和两个适配器，模拟桌面作答。原生激活、真实客户端和安装验收单独记录。

### 原生 Bash 审批接入（2026-12-29）

桌面以主窗口的原生审批列表为准，只展示本机来源为 `bash` 且有请求 ID 的待批项。列表先展示 MCP 快照，再列出审批。新增请求保留当前选中项，已处理的请求退出列表。审批通过原生 handoff 客户端回传原请求 ID，沿用原工具审批策略。MCP 的截止时间、建议选项、回答凭据和草稿仅属于提问。审批不生成第二个 MCP 请求。

## 8. 变更记录

- 2026-12-29　Quick Chat 增加本机 Bash 审批入口，保留原会话卡片和服务端审批协议。

| 日期 | 决策 | 理由 |
| --- | --- | --- |
| 2026-12-26 | 批准方案 B、前台默认免弹、通知直达、单卡片加可展开概览 | 保留快速键盘作答能力，减少多 Agent 并发时的干扰 |
| 2026-12-26 | 追加工具边界、来源、时限、文本清洗、HTTP 终态、休眠校时、共享状态、凭据、全屏及键盘约束 | 补齐 P0 核查和后续回归依据 |
| 2026-12-26 | 回填 P0 结果，选择独立受限 WS、按调用传来源、排除幂等包装 | daemon 附着授权、时限和跨平台运行证据仍待确认 |
| 2026-12-26 | 独立队列与回环处理器按 §5.1 实施 | 保留主服务接线与 daemon 附着授权边界 |
| 2026-12-26 | Go 主服务挂载、私有管道与实例发现 | 自启模式按 §5.1 落地，daemon 暂不授权 |
| 2026-12-26 | P2 官方 Go SDK、独立 Adapter、客户端及打包接线 | 每次调用核对实例，隔离线程来源，取消只影响指定请求 |
| 2026-12-26 | P3 原生 Quick Chat 决策窗口 | 根窗口共享状态、独立 WS 和快照、键盘保护与紧凑概览 |
| 2026-12-27 | P4 提醒与 P5 回归 | 补充本机策略、来源验证、通知去重及自动测试范围 |
| 2026-12-27 | P6 Linux daemon 附着授权 | 批准私有 IPC 作答租约，限定同包双向验证和独立桌面传输，撤销后重新授权 |
| 2026-12-27 | Linux IPC 存活检查 | daemon 和桌面在原 pidfd 或控制连接上重试被 EINTR 中断的非阻塞 poll。只有成功返回零事件才通过，其他错误、可读或挂断均拒绝。 |
| 2026-12-27 | Linux relay-only 候选包 | 桌面、加固 Go 服务和 Adapter 置于同一安装根。守卫精确匹配候选版本并保留原文件及单元检查。隔离 GUI 验证和正式 systemd 迁移分开验收。 |
