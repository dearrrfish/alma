# 上游同步只读预检

合并或变基上游之前先看一遍冲突面。`preflight.py` 只读、只看提交，默认比较 `HEAD`
与 `upstream/main`，不写仓库、不联网。

## 用法

在仓库根目录运行。默认比较 `HEAD` 与 `upstream/main`：

```bash
python3 scripts/ask-human/upstream/preflight.py
```

指定 refs：

```bash
python3 scripts/ask-human/upstream/preflight.py --local HEAD --upstream upstream/main
python3 scripts/ask-human/upstream/preflight.py --local main --upstream origin/main
```

机器可读输出（字段顺序固定，可直接比对）：

```bash
python3 scripts/ask-human/upstream/preflight.py --json
```

其他参数：`--width N` 限制每段列出的条目数（默认 12）；`--repo PATH` 指向别的仓库；
`--sensitive PATH` 换用别的敏感接入点清单。`--help` 有完整列表。

## 逐提交预检

```bash
python3 -B scripts/ask-human/upstream/preflight.py --replay-commits \
  --local backup/ask-human-3091-20261228 --upstream 2fe822371
python3 -B scripts/ask-human/upstream/preflight.py --replay-commits \
  --local backup/ask-human-3091-20261228 --upstream 2fe822371 \
  --resolved-ref verify/ask-human-3119 --json
```

`--replay-commits` 要求共同基线到本地 tip 为线性历史。每轮以原提交的父树为基准，
把上游改动区间按本轮增删的行数映射到下一轮。插入点和紧邻编辑也纳入复核。
前轮发生重叠后，后续再次触及该区域的风险取决于人工解决。同文件其他区域独立计算。
重复文件只统计多轮命中的路径，建议将这些轮次里相关的改动合并审阅。

`--resolved-ref` 需与 `--replay-commits` 同用。提供从上游开始、提交数相同、顺序一一对应的
已解决线性历史。程序校验父链和数量，提交内容对应关系由调用者核对。每轮另以已解决历史中
对应的父树对比原提交父树，计算校准重叠。提交树无法还原实际冲突日志或人工操作。

`--json` 新增 `replay`。`rounds` 逐轮列出 `commit`、`count`、`files` 及其中的条件性风险
`conditional`。校准时另列 `resolved_commit` 与 `calibrated_files`。`repeated_files` 记录重复
路径与轮次，`suggestions` 列合并建议，`limitations` 列局限。累计 `conflicts` 仍只比较两端。
历史样例累计 5 个文件，首轮 6 个，第二轮仅 `desktop-native/internal/app/menus_tray.go`
存在条件性风险。已验收历史的父树校准结果为 6、1。逐轮预测或校准命中也会退出 1，
非线性历史、校准基线或数量不匹配、坏引用退出 2。

全程只读 Git 提交并在内存中计算。行区间估算可能误报或漏报，尤其是重命名、二进制、
语义冲突和不同的人工解决方式。省略这两个参数时沿用原报告和退出码。

## 报告内容

| 段落 | 含义 |
| --- | --- |
| 共同基线 | 两侧的 merge-base 提交与时间 |
| 本地 / 上游 ref | 解析到的提交与提交时间 |
| 版本 | 两侧 `package.json` 的版本与 `server-go/go.mod` 的 Go 工具链版本 |
| 提交数 | 各自相对共同基线领先的提交数 |
| 文件重合 | 两侧都改过的文件数与总数 |
| 冲突预测 | 重合文件里两侧改动行区间相交的文件 |
| 上游敏感 | 上游改动的敏感接入点，标注是否也在本地改动中 |
| 未提交 | `git status` 的未提交与未跟踪项 |

**只看提交**：文件重合与冲突预测都基于 merge-base 到各 ref 之间的提交内容。工作区
未提交改动和未跟踪文件只单独列出，不计入任何计算。

## 只读保证

- 只调用 `rev-parse`、`merge-base`、`rev-list`、`diff`、`show`、`cat-file`、`status`。
- 不执行 `fetch`、`rebase`、`merge`、`checkout`、`reset`、`commit`。
- 所有 git 调用都带 `--no-optional-locks` 且设置 `GIT_OPTIONAL_LOCKS=0`，不刷新索引。
- 不创建或修改任何仓库外文件，不用临时文件，不向对象库写入对象。
- 同一 refs 下两次运行的输出完全一致。

冲突预测按行区间相交判断，不做真实合并：它不写对象，也不改动工作区。用
`git merge-tree --write-tree`（会写入对象，故预检自身不使用）在本仓库 `HEAD` 与
`upstream/main` 上复核过，两者给出的冲突文件集合一致。

## 退出码

| 码 | 含义 |
| --- | --- |
| 0 | 无预测冲突，上游也未改动敏感接入点 |
| 1 | 有预测冲突或上游改动了敏感接入点，需人工复核 |
| 2 | 参数、引用或仓库问题（ref 不存在、无共同基线、不在仓库内等） |

## 敏感接入点清单

`sensitive-paths.json` 是本 fork 接线上游代码的位置，供其他任务复用。`entries`
每项含 `area`、`pattern`、`reason`：`pattern` 用 `fnmatch` 语义，`*` 可跨目录，
比较区分大小写；一个路径只记第一条命中的条目。命中表示需要人工复核，不等同于冲突。

## 接入检查（AST）

`wiring.go` 用 Go 标准库（`go/ast`、`go/parser`）核对本 fork 的接入点，只看调用名
和它们在同一个函数体里的先后次序，不需要模块、不联网、不写仓库：

```bash
go run scripts/ask-human/upstream/wiring.go -root .
go run scripts/ask-human/upstream/wiring.go -root . -rule serve-http-order
```

`-rule` 只跑一条规则，因此单条规则可以在一份只放了它要读的文件的样例上跑
（负例测试就用它检查 `Seal` 的条件步骤）。

共 20 条规则，服务端 8 条、侧车 4 条、Quick Chat 8 条。箭头按调用在源码中的起始位置排序。

| 规则 | 文件与函数 | 要求的调用顺序 |
| --- | --- | --- |
| `serve-http-order` | `server-go/internal/server/server.go` `Server.ServeHTTP` | `originguard.Refuse` → `originguard.Seal`（条件步骤） → `*.serveDecisions` → `idempotent.Applies` → `internalPrefix.MatchString` → `idempotent.Default.Serve` → `*.serve` |
| `decision-key-refusal` | `server-go/internal/server/decisions.go` `Server.serveDecisions` | `decision.IsPath` → `*.Values` → `httpx.Error` → `*.ServeHTTP` |
| `team-http-ws` | `server-go/internal/teamhost/listener.go` `listener.ServeHTTP` | `decisionPath` → `sendError` → `isUpgrade` → `*.upgrade` → `*.serveNative` → `*.awaitBackend` → `*.ServeHTTP` |
| `relay-http-ws` | `server-go/internal/mobilerelay/responder.go` `Responder.onInnerFrame` | `*.openHTTPRequestLocked` → `*.cancel` → `*.openSocket` |
| `relay-socket` | `server-go/internal/mobilerelay/responder.go` `Responder.openSocket` | `wsURLError` → `decision.IsPath` → `*.send` → `newLocalSocket` → `*.HandoffWS` → `websocket.Dial` |
| `relay-destroy` | `server-go/internal/mobilerelay/responder.go` `Responder.Destroy` | `*.Stop` → `*.cancel` → `*.close` → `*.destroyedClose` → `*.fail` |
| `mcp-bridge-cancel` | `server-go/internal/mcpclient/bridge.go` `Manager.ServeBridge` | `context.WithoutCancel` → `*.isDecisionCall` → `*.CallTool` → `WithSession` |
| `mcp-rpc-cancel` | `server-go/internal/mcpclient/rpc.go` `rpc.request` | `*.Done` → `cancelPending` → `*.cancelled` |
| `sidecar-start` | `desktop-native/internal/sidecar/sidecar.go` `StartWith` | `fa6ReapOrphan` → `fa6ClaimInfo` → `attachServer` → `fa6Held` → `*.fa6Spawn` → `*.fa6WaitHealthy` → `*.checkServerVersion` → `*.fa6Supervise` |
| `sidecar-decision-attach` | `desktop-native/internal/sidecar/decision_server.go` `attachServer` | `*.AttachDaemonDecisions` |
| `sidecar-stop` | `desktop-native/internal/sidecar/sidecar.go` `Server.Stop` | `*.stopDecisionsLocked` → `*.fa6Stop` |
| `sidecar-decision-stop` | `desktop-native/internal/sidecar/decision_server.go` `Server.stopDecisionsLocked` | `*.cancel` → `*.Close` → `*.revokeDecisionLocked` |
| `quickchat-toggle` | `desktop-native/internal/app/qw_qc.go` `App.qwQcToggle` | `*.decisionManual` → `*.qwQcCreate` → `*.showChat` |
| `quickchat-create` | `desktop-native/internal/app/qw_qc.go` `App.qwQcCreate` | `*.qwQcCreateHidden` → `*.showChat` |
| `quickchat-capture` | `desktop-native/internal/app/decision_quickchat.go` `qwQc.showChat` | `*.hbCaptureThen` → `*.panelCallback` → `*.Show` → `*.Focus` → `*.qwQcFocusSoon` |
| `quickchat-decision` | `desktop-native/internal/app/decision_window.go` `App.decisionShow` | `*.qwQcCreateHidden` → `*.enterDecision` → `*.Show` |
| `quickchat-close` | `desktop-native/internal/app/qw_qc.go` `App.qwQcCreateHidden` | `*.OnClose` → `*.decisionClosing` → `qwQcSaveSize` → `*.OnBlur` → `*.qwQcBlur` |
| `quickchat-blur` | `desktop-native/internal/app/decision_quickchat.go` `App.decisionBlur` | `*.panelCallback` → `*.IsFocused` → `*.dismissDecision` |
| `quickchat-show` | `desktop-native/internal/app/qw_a3.go` `App.qwQcShow` | `*.decisionManual` → `*.qwQcToggle` |
| `quickchat-palette` | `desktop-native/internal/app/qw_qc.go` `init` | `*.qwQcToggle` |

`originguard.Seal` 是**条件步骤**：基线没有这个函数，规则处于休眠并在输出里写
`note serve-http-order: Seal 未声明…`；上游一旦在 `internal/originguard` 里声明它，
这一步立即生效，要求 `ServeHTTP` 在 `Refuse` 之后、`serveDecisions` 之前调用它。
条件只查“声明存在”，所以这个改动不需要有人回来改清单。

规则按表中的文件路径和函数名定位，再按 AST 偏移量核对调用顺序。函数上方增删代码不影响检查，移动文件后需同步规则路径。

### 局限

- 只按调用名比对，不做类型检查：把 `s.serveDecisions(w, r)` 换成同名但语义不同的
  调用，或者删掉函数体里真正的逻辑而保留调用，都查不出来。
- 只看单个函数体内的次序，不跟踪跨函数数据流；参数、返回值、`if` 的分支归属都不看。
- `*.Name` 只认方法名，不认接收者；接收者改名照样通过，同名方法互相顶替也照样通过。
- 嵌套闭包里的调用算在外层函数的扫描序列里，位置按调用自己的起点算，因此作为实参
  传入的调用（如 `CallTool(WithSession(...))`）排在接收它的调用之后。
- 规则只覆盖 `wiring.go` 里列出的 20 个函数；新增接入点需要自己加规则。

## 测试

```bash
python3 scripts/ask-human/upstream/test_preflight.py
```

只用标准库，不创建临时文件。覆盖 hunk 解析、行区间相交、清单校验、报告渲染、
异常输入（不存在的 ref、空 ref、非仓库路径、缺失清单、负 `--width`），并在真实仓库
上核对只读性（对象库、索引与工作区状态不变）、可重复性、`--json` 稳定性，以及只依赖
报告定义的不变量：文件重合等于两侧提交改动集合的交集，冲突是重合的子集，提交数与
文件数与重新计算的 diff 一致，退出码与报告内容一致。这些断言不绑定任何具体提交，
仓库前进、上游换基线或工作区变脏时都继续有效。

工作区脏文件只单独列出，不参与重合与冲突的计算，因此它可以和重合集合相交：一个文件
完全可能既未提交又在两侧提交里都改过。索引位置由 `git rev-parse --git-path index`
决定，取不到时（裸仓库、gitfile 布局）跳过该项断言而不是报错。

```bash
sh scripts/ask-human/upstream/test_wiring.sh
```

接入检查的负例测试，需要 `sh`、`go` 和 `python3`（`python3` 只用来改写副本）。它把
规则涉及的源码文件复制到本目录下的临时目录（退出时删除，检出不被改动），然后按
**代码文本**（不是行号）改副本，逐项确认检查会失败：删掉 `serveDecisions` 调用、
把它挪到幂等层之后（次序错），以及删掉 MCP 的 decision 取消分支。
侧车负例分别删除 `attachServer`、`AttachDaemonDecisions`、`stopDecisionsLocked` 和 `revokeDecisionLocked`，核对失败规则及缺失调用。Quick Chat 负例逐项断开入口、创建、捕获、决策显示、关闭和失焦路径，核对对应规则名。

`originguard.Seal` 的条件步骤不读检出：上游将来会声明并调用它，所以这一项用测试里
自己写的最小样例（一份只有 `Refuse`→`serveDecisions`→幂等层的 `ServeHTTP` 和一份
不含 `Seal` 的 `originguard`）配合 `-rule serve-http-order` 来跑，依次确认：没有声明时
步骤休眠并写 `note`、声明后立即要求调用、补上调用后通过、把调用放到 `Refuse` 之前报
次序错。样例不含 `Seal`，因此上游真的声明并调用它之后，这些断言读起来和现在一样。

另外确认 `-root` 指向不存在的目录时退出码是 2（读错误）而不是 1（规则失败）。检查
自身被编译成二进制再运行，因为 `go run` 会把所有非零退出码压成 1。

## 同版失败集合对照

```bash
python3 scripts/ask-human/upstream/compare.py           # quick 内置的 typecheck 对照
python3 -B scripts/ask-human/upstream/test_compare.py  # 小样例，覆盖新增、旧失败和异常
# 仅在隔离、断网且无日常实例和模型凭据的测试机上运行全量入口
python3 scripts/ask-human/upstream/compare.py --full
```

基线用本地 `git merge-base HEAD upstream/main` 加 `git archive`。另一侧按 `git ls-files`
复制磁盘内容，含暂存、未暂存和未忽略的未跟踪文件，保留删除效果，排除验证临时目录。
Git 禁用可选锁和缺对象自动拉取。两侧 `package.json` 的 `version` 和 `packageManager`
必须分别相同，且实际 pnpm 版本须匹配。任一侧缺引用、版本错误或安装失败都会中止。

需要 Python 3.11.4+（tar 安全过滤）、Node、锁定的 pnpm 和预热的 Linux pnpm 缓存
`$XDG_DATA_HOME/pnpm/store/v10`（默认 `~/.local/share/pnpm/store/v10`）。每轮将缓存复制
一次，在本目录 `.compare-*` 的两份源码中分别 `pnpm install --offline --frozen-lockfile
--ignore-scripts`，使用临时 HOME 和临时目录，退出清理。预留缓存加两套源码与依赖的空间。

- 默认运行锁定的 `tsc --noEmit --pretty false --listFiles`，核实存在项目输入，按相对路径、
  TS 编号和完整消息计数，忽略行列移动。相同诊断多一次也算新增。
- `--full` 依次增加 `server-go`、`desktop-native` 的 `go test -json -count=1 -mod=mod ./...`
  和根目录 `vitest run`。Go 按包和测试名（含子测试）、Vitest 按文件和完整用例名比较。
  Go 使用 `ALMA_VERIFY_GO` 或 PATH、Nix 回退，默认禁用 cgo，从本地 Go 模块缓存的
  `cache/download` 离线读取，编译和模块缓存建在副本旁。可用 `GOMODCACHE` 指定源缓存。
  全量入口实际执行测试代码，调用方提供隔离环境，`verify.sh full` 不自动触发它。

退出 0 表示本次所选检查两侧均完成且无新增，`base` / `work` 可同时非零。退出 1 表示
有新增，打印新增明细。比如旧诊断仅移行会得到 `new=0 removed=0`，等量替换一条会得到
`new=1 removed=1` 并失败。退出 2 表示无法完成对照，例如版本不一致、离线缺包、Go 构建
失败、Vitest 文件加载失败、超时、空报告或退出码与报告矛盾。遇到这些问题即停止。

## 一键验证

`verify.sh` 和 `compare.py --full` 为 Go 测试在仓库根目录创建私有 `.ah-go-*` 目录（0700），同时设置 `TMPDIR` 和 `GOTMPDIR`。对照快照排除这些目录，退出时各自清理。若仓库绝对路径加上 Go 测试目录和 `peer` 超出 Linux Unix socket 的 107 字节上限，请缩短仓库路径。

`verify.sh` 在当前工作树调度自动检查。临时模块和依赖副本退出时清理。桌面 E2E 使用隔离环境和假模型。脚本不会激活日常服务或调用付费模型。

```bash
sh scripts/ask-human/upstream/verify.sh quick
sh scripts/ask-human/upstream/verify.sh full
sh scripts/ask-human/upstream/verify.sh full --candidate /nix/store/<hash>-alma-relay-only-<版本>
sh scripts/ask-human/upstream/verify.sh release --candidate /nix/store/<hash>-alma-relay-only-<版本>
sh scripts/ask-human/upstream/verify.sh full --plan   # 只列出步骤，不执行
```

| 模式 | 步骤 |
| --- | --- |
| quick（18 步） | `test-version.sh`、`test_locales.py`、`check_locales.py`、`test_preflight.py`、`preflight.py` 报告、`test_compare.py`、`compare.py` 类型对照；Go `internal/decision` 与 `internal/decisionmcp`；`internal/server`、`mobilerelay`、`teamhost`、`mcpclient`、`turns`、`cmd/alma-server` 的 `-run Decision`；`-tags decisioncontract ./contract`；桌面 `internal/api`、`internal/sidecar` 与 `internal/app -run Decision`、普通 Quick Chat 焦点及两项隔离 E2E；AST 接入检查 `wiring.go` 与它的负例测试 `test_wiring.sh`；Node `electron/mcp-client.test.ts` |
| full（23 步） | quick 后依次运行 `concurrent.py --auto`、`daemon-linux.sh` 和 `gui-linux.sh` 的 X11、Wayland、Wayland 拒绝激活三轮 |
| release（24 步） | quick 后检查 `candidate-identity`，再运行 full 追加的 5 步，最后列出 5 项人工待验事项 |

三个模式都调用默认的 `compare.py` 做同版类型诊断对照。全仓 `compare.py --full` 需单独执行。`--plan` 仍会校验命令行参数，随后打印调度计划并退出 0。

### 定向 Go 测试与普通 Quick Chat

所有带 `-run` 的步骤用 `-json -count=1` 记录事件。`go_events.py` 按 `go.mod` 中的模块名和命令列出的每个包核对。每个包都要有包级通过事件，且至少有一个匹配筛选条件的顶层测试通过。缺包、空匹配、全部跳过、只有子测试通过、事件 JSON 损坏、失败事件或 Go 非零退出都会使步骤失败。校验器允许 Go 下载模块的提示行。发生模块副本重试时只校验成功那次的输出。

桌面 `internal/app` 的 `Decision`、`TestA3QuickChatFocusOnce`、`TestE2EQwQuickChat` 和 `TestE2EFa5QuickChat` 分步验收。后两项用 `-tags e2e` 和 `quickchat_e2e.sh`。Linux 上需要 `bwrap` 和本地 Nix Alma 包，默认从 `alma-desktop` 解析，也可以设置 `ALMA_GUI_BASE`。脚本只读使用包内 Node 和 `server.mjs`，测试二进制来自当前检出。每项独占网络、PID、临时 HOME 和数据目录，使用测试自带的假模型。外部 `ALMA_E2E_URL` 无效。调度器缺少 `bwrap` 时跳过对应步骤。进入隔离脚本后，找不到本地运行包、后端启动失败或断言失败均记为失败。

### 工具链

- `go`：优先用 `PATH` 上的，没有则取 `/nix/store/*-go-1.27.3/bin/go`（`desktop-native`
  的 `go.mod` 要求 1.27.3）。`ALMA_VERIFY_GO` 指定任意路径的二进制。解析出的目录会加入
  `PATH`，因为 `concurrent.py` 和 `daemon-linux.sh` 直接按名字调用 `go`。
- 这些包都不需要 cgo，所以 Go 步骤默认 `CGO_ENABLED=0`（环境已设置时以环境为准），
  quick 不需要 C 编译器。
- `go test` 先用 `-mod=readonly`。输出包含 `go: updates to go.mod needed` 或
  `missing go.sum entry for module providing package` 且没有用例失败标记时，脚本将模块复制到临时目录，以 `-mod=mod` 重试一次。
- Node：检出里已有 `node_modules/.bin/vitest` 就直接跑；没有则把 `package.json`、
  `pnpm-lock.yaml`、`.npmrc`、`vitest.config.ts`、`tsconfig.json`、`electron/`、`shared/`
  复制到本目录下的临时目录，在那里 `pnpm install --offline --frozen-lockfile
  --ignore-scripts` 后运行 Vitest，不往检出里装依赖。

参数错误退出 2。实际执行后，脚本汇总 `passed`、`review`、`skipped`、`failed`、`manual`，按下列优先级决定退出码。

| 退出码 | 条件 |
| --- | --- |
| 1 | 任一步 `FAIL`，包括 `baseline-typecheck` 出现新增诊断或对照异常 |
| 3 | 无失败，但有 `SKIP` 或 `MANUAL PENDING`。缺少步骤声明的工具会跳过该步 |
| 0 | 无失败、跳过或人工待验项。`preflight.py` 退出 1 时单列 `REVIEW`，提示人工复核预测冲突或上游敏感改动，允许最终退出 0 |

`quick` 拒绝 `--candidate`。`full` 省略候选时从工作树构建 X11 包，两轮 Wayland 均跳过。
`full` 和 `release` 指定候选后，三轮 GUI 都使用该包。`release` 必须显式指定候选，
并在 quick 之后核对 store 路径、包内 `alma-server/VERSION` 和源码 `package.json` 的版本。
校验失败时记录 `FAIL candidate-identity`，继续调度后续步骤，最终退出 1。
`gui-linux.sh` 在使用候选时也会独立校验路径和版本。

release 不跑宿主桌面：它列出仍需人工验证的项（宿主 Hyprland 全局快捷键、门户注册、托盘
与通知、物理按键与退出后的门户绑定表、真实客户端与付费模型调用、正式 Nix 安装与
systemd 用户单元迁移和回滚、macOS 与 Windows），自动步骤无失败时因人工待验项退出 3。

```bash
sh scripts/ask-human/upstream/test_verify.sh
```

单跑翻译检查用 `python3 -B scripts/ask-human/upstream/check_locales.py`，正反例用同目录 `test_locales.py`。仅检查 `shared/locales` 和 `desktop-native/internal/i18n/locales` 的 `decision`。en、zh、ja、ru 必须齐全，以英文为准比对键和占位符名称及次数，`notificationBatch` 必须有一个 `{{count}}`。同语言两份文案须一致。新增语言两边均未翻译时报告英文回退并通过，部分翻译或镜像不一致会失败。

调度测试覆盖参数、步骤顺序、工具缺失、候选包校验和模块副本重试。伪 Go 在只读失败后输出逐包事件，分别模拟缺包、错误名称、全跳过、仅子测试通过、失败事件和已有通过记录但进程非零退出。脚本最后运行一次真实 quick，需要上述工具链、隔离环境和离线缓存。

## 已知边界

- 需要 `upstream/main` 已存在于本地（`git remote add upstream … && git fetch upstream`
  由操作者决定，预检不会联网）。浅克隆会因缺少共同基线而报错退出。
- 冲突预测是提交内容的行区间相交判断，不解析语法，也不覆盖三方合并的重命名推断
  （`git diff` 固定用 `--no-renames`，与预检的行号基准一致）。
- 未提交状态只是提示，不代表提交后的重合与冲突结果。
- quick 会真跑 Go 与 Node 定向测试，并额外做双侧类型对照（本机一次约 94 秒）。
- `internal/app` 仅运行上面列出的定向测试。
- 接入检查（`wiring.go`）只证明“这些调用还在、次序还对”，不证明它们的行为正确；
  它也不覆盖规则表以外的接入点。`originguard.Seal` 的要求要等上游真的声明了这个
  函数才生效，在那之前它只是输出里的一条 `note`。
