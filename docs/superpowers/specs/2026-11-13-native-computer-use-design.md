# 原生 computer-use 会话设计（UIA 语义面 / 无 MCP / 全自包含）

> 2026-11-13。需求与决策（用户原话拆解）：
> 1. 把 [open-computer-use](https://github.com/iFurySt/open-computer-use)
>    （下称 OCU，MIT）验证过的"**Accessibility 优先的非侵入 GUI 自动化**"
>    能力融合进 XNC：让 AI agent（或脚本/人）能以**元素语义**（而非像素
>    坐标）枚举与操作远程节点 GUI；
> 2. **全部本地化**：不引入 OCU 的 Node/PowerShell/Python 运行时与二进制，
>    能力原生实现进 XNC 自有栈（C++/Go），随安装器分发；
> 3. **不使用 MCP**：不新增 MCP 协议层；对外接入口 = XNC 自有会话协议 +
>    `xnc cu` CLI 的 Agent-First JSON 契约（任何能 exec 命令的 agent 框架
>    可直接消费）；
> 4. Windows 先行；Linux（AT-SPI）等 XNC Linux 桌面故事立项后同周期。
>
> 本文是实施规格（spec.md §6 的增量）。OCU 在本设计中定位 = **行为规范的
> 参考实现**（失效纪律、回读验证、树预算、密码字段策略），重实现而非复制
> 其代码；若未来引入其代码片段须附归署（MIT + 其 THIRD_PARTY_NOTICES）。

## 1. OCU 调研结论（可移植资产清单）

OCU 形态：stdio MCP server，npm 分发；Windows = UIA + PowerShell bridge +
Win32 消息兜底；9 个核心工具（`list_apps` / `get_app_state` / `click` /
`perform_secondary_action` / `scroll` / `drag` / `type_text` / `press_key` /
`set_value`）；**仅限本地已登录桌面会话**（session-0/SSH 脱离桌面会话即
无法枚举操作）。

### 1.1 移植（行为与纪律，重实现）

| OCU 机制（其 docs/ 文档锚点） | 本设计落点 |
|---|---|
| 工具语义（9 动作 + 2 查询） | §5.3 `CU_ACT` 动作集与 `CU_SNAPSHOT` 查询，语义 1:1 采纳 |
| windows-targeting.md：UIA 优先 + Win32 消息兜底定位阶梯；`GetGUIThreadInfo` 定焦点控件；DPI 物理像素桥 | §6.3 引擎输入阶梯 |
| windows-input.md：非侵入输入默认（UIA Pattern / 窗口消息）；全局真实注入藏显式开关后；组合键经窗口消息退化 → 直接拒绝；act 前多重核对（RuntimeID + 当前几何 + 命中窗口） | §5.2 元素失效纪律、§11 输入策略 |
| click-outcomes.md / set-value-verification.md：操作后回读验证 | §5.3 `verify` 字段（Phase 2） |
| tree-budget.md：元素树预算（1200 节点/64 层，可调） | §5.1 snapshot 参数 `budget` |
| targeted-query.md / selective-observation.md：子树定向查询 | §5.1 `query` 参数（Phase 2） |
| password-fields.md：密码字段专项策略 | §11 红线（MVP 即生效） |
| 按元素截图：`PrintWindow(PW_RENDERFULLCONTENT)`，可捕获性检查 | §6.3 截图路径 |

### 1.2 丢弃（与"本地化/无 MCP"决策冲突）

- MCP / REPL-js 层（stdio JSON-RPC server、install-*-mcp 生态命令）；
- npm/Node 分发与 launcher；
- PowerShell bridge（Windows）与 Python bridge（Linux）——原生 C++ 直调
  UIA COM 替代；
- Locked Use（macOS 独占）；
- Swift 线与其 macOS VirtualDisplayShim（其 `agent_display` 概念由 XNC
  自有 IDD 承接，见 §12——XNC 手里已有 Windows 虚拟屏驱动，OCU 反而没做）。

## 2. 现状与差距

代码基线：main@a969a4f。

| 能力 | 现状（现成资产） | 差距 |
|---|---|---|
| 会话 kind | exec/shell/file/tunnel/desktop（`src/proto/session.go:7-33`）；引擎按 kind 分发 Handler/WslessHandler（`src/agent/session/engine.go:33-66`） | 新 kind `computer-use` + 消息集 |
| relay 数据面 | 非 desktop kind 自动走 sdata 双腿（`src/server/internal/api/exec_handlers.go:214-238`），pump 帧不透明（8MiB 上限） | **零改动** |
| 用户会话内 spawn | XNCCore 全套难题已解：`WTSQueryUserToken`/会话重打/`CreateEnvironmentBlock`/exe 白名单/匿名管道 stdin/崩溃监督（`src/native/core/pipe_server.cpp` RealShellSpawn/RealCaptureSpawn/WatchCaptureChild） | XNIP 新 op（复刻 CREATE_SHELL 语义）；白名单加 `xnc-uia.exe` |
| CLI | Agent-First JSON envelope + 稳定退出码（`src/cli/exit.go`） | `xnc cu` 子命令族 |
| 审计 | 会话 open/close 审计现成（startSession 钩子） | 动作级审计（Phase 2，proto 新控制消息） |
| 安装器 | 五二进制版本同源注入 + 自校验（`src/installer/build.ps1`）；组件表 desktop/shell/idd | 第六二进制 + `cu` 可选组件 |
| GUI 语义面 | **无**（RTV 是像素级给人眼/人手；exec/shell 是命令行级） | 本设计全部内容 |

### 关键架构事实（正确性依赖）

1. **UIA 客户端必须在目标用户会话内**：session-0 SYSTEM 进程跨会话访问
   UIA 是经典受限场景。因此引擎 exe 必须经 core spawn 桥以用户令牌拉起
   （kind=0 `WTSQueryUserToken` 路径，与 xnc-shell 同款），**不能**塞进
   XNCCore 本体（SYSTEM 服务里引入 UIA COM 大解析面，也不该进提权进程），
   也**不能**由 agent 直接 spawn（Windows 会话-0 令牌问题统一走 core 是
   既定架构决策，见 AGENTS.md §6 Linux 节点一节的对照说明）。
2. 会话数据面帧不透明：CU 消息（JSON + 内嵌 base64 截图）对 server/relay
   完全黑盒，天然复用 sdata 票据/双腿泵/撤销链。

## 3. 目标语义（不变式）

1. **无第三方协议层**：节点内进程间只有 XNC 自有协议（XNIP 帧 + HMAC 握手，
   `src/native/common/frame.h`）；跨节点只有 XNC 会话协议。零 Node、零
   PowerShell、零 Python、零 MCP。
2. **非侵入默认**：输入阶梯 UIA Pattern → 窗口消息 → （显式开关 + Phase 2
   仲裁租约才放行的）真实 SendInput。默认不动物理光标、不抢前台、不启动 app。
3. **元素失效纪律**：每个动作执行前重验目标元素（RuntimeID 一致 + 几何
   未漂移），失效即拒绝 `CU_STALE_REF` 并要求重新 snapshot——杜绝陈旧
   坐标/陈旧索引盲操作。
4. **密码红线**：`type_text` / `set_value` 对 UIA `IsPassword` 元素一律拒绝
   （`CU_PASSWORD_FIELD`），无绕过旋钮；回读验证永不回显密码元素值。
5. **RBAC 与审计**：会话 open 卡 operator+（与 exec/shell 同门禁），open/close
   落审计；动作级审计 Phase 2 补。
6. **server / relay 零改动**（除新 endpoint 登记）：数据面完全不感知 CU。
7. **版本同源**：`xnc-uia` 加入"六二进制"版本注入链（`--version` 自校验，
   与 installer.json 版本一致性校验同一纪律）。
8. **存量零影响**：全部是新增 kind/endpoint/组件；不触既有契约。

## 4. 总体架构

```
xnc cu CLI（Agent-First JSON）        Web 语义面板（Phase 3）
   │  CU 消息（text JSON / binary 截图帧）
   ▼
server：POST /api/nodes/{id}/computer-use → startSession(kind=computer-use)
   │  RBAC operator+ · 一次性双侧 token · sdata 票据（现成路径）
   ▼
relay session router（sdata 双腿，帧不透明——零改动）
   ▼
agent session 引擎 → cu handler（src/agent/session/cu.go，新增）
   │  XNIP 0x0130 START_TOOL（复刻 CREATE_SHELL：用户令牌/会话重打/环境块）
   ▼
XNCCore（spawn 桥，白名单 + 崩溃监督）──拉起──▶ xnc-uia.exe（新增，C++）
   用户会话内 · UIA COM 引擎 · 命名管道 \\.\pipe\xnc-uia-<pid>-<n>
   ▲                                            │
   └────── agent 直拨该管道（HMAC 握手，shellpipe 同款）◀─┘
```

组件职责：

- **xnc-uia.exe**（新，C++，`src/native/uia/`）：UIA 枚举/输入/截图引擎，
  服务自有命名管道（XNIP 帧 + HMAC，复用 `src/native/common/frame.h` 与
  shellpipe 的握手机制）；无凭据、无网络、无 UI。
- **XNCCore**：新增 `START_TOOL`/`STOP_TOOL` 两个 XNIP op，纯 spawn/监督/
  终止，不解析 CU 语义。
- **agent cu handler**：CU 会话 WS ↔ xnc-uia 管道协议的双向翻译泵。
- **server**：一个新 endpoint + kind 登记 + 每节点 CU 会话限额（对齐 shell
  的治理参数形态）。
- **CLI**：`xnc cu` 子命令族（§9）。

## 5. 协议设计（src/proto 扩展）

### 5.1 会话 kind 与消息集

```go
// KindComputerUse 计算机使用会话（2026-11-13 原生设计）：AI/脚本以元素
// 语义枚举与操作节点 GUI（UIA，非侵入优先）。数据腿走 relay sdata
// （非 desktop kind 自动路由）；Linux 恒回 CU_UNSUPPORTED（对齐 desktop
// refused 模式，待 AT-SPI 立项）。
const KindComputerUse = "computer-use"

// ComputerUseParams 会话 Params 的 computer-use 形态。
type ComputerUseParams struct {
    // Budget 元素树预算上限（默认 1200 节点 / 64 层；0 = 默认）。
    Budget int `json:"budget,omitempty"`
    // GlobalInput 显式请求真实输入路径（默认 false；节点侧还须
    // XNC_CU_GLOBAL_INPUT=1 机器环境旋钮，双门禁，见 §11）。
    GlobalInput bool `json:"globalInput,omitempty"`
}
```

text 控制帧（agent→client 与 client→agent 双向，JSON）：

| 消息 | 方向 | 载荷要点 |
|---|---|---|
| `CU_SNAPSHOT` | C→A | `{scope:"all"\|"app", pid?, hwnd?, query?（Phase 2 定向查询）, budget?}` |
| `CU_TREE` | A→C | 应用/窗口/元素树；每元素 `{ref, role, name, value(非密码), rect, enabled, patterns[], pid, hwnd}`；`ref` 为引擎生成的不透明 token（§5.2） |
| `CU_IMG` | A→C | `{ref, mime:"image/png", dataB64}`（按窗口/元素截图，base64 内嵌——树预算约束下单帧远小于 8MiB 上限；Phase 2 视压测改 binary 帧） |
| `CU_ACT` | C→A | `{ref, action, args, verify?}`；action ∈ §5.3 动作集 |
| `CU_RESULT` | A→C | `{ok, code?, outcome?（回读结果，Phase 2 verify）, detail?}` |
| `CU_ERROR` | A→C | 会话级错误（引擎崩溃/管道断/UIA 初始化失败等） |

binary 帧保留（Phase 2 截图直传预留），MVP 全 JSON。

### 5.2 元素寻址与失效纪律（ref 语义）

- `ref` 绑定四元组：**UIA RuntimeId（变长数组）+ 缓存 rect + 所属 pid/hwnd
  + snapshot 序号**。树内唯一，快照作用域内有效。
- 引擎对每个 `CU_ACT` 执行**三重前置核验**（照 OCU windows-input.md 的
  discipline）：① 重查 RuntimeId 仍是同一元素；② 当前 rect 与缓存值偏差
  超容差（默认 8px）即拒；③ 坐标命中窗口核验（对坐标类动作）。任一不过
  → `CU_STALE_REF`，客户端必须重新 `CU_SNAPSHOT`。
- ref **不跨会话**有效（会话即快照作用域）；CLI 侧据此定义有状态/无状态
  两种用法（§9）。

### 5.3 CU_ACT 动作集（语义 1:1 对齐 OCU 9 工具）

| action | 语义 | 输入阶梯 |
|---|---|---|
| `click` | 左/中/右键 1-3 次 | Invoke/ExpandCollapse/Toggle Pattern → `PostMessage`(WM_LBUTTONDOWN/UP 等，坐标按当前 rect 换算) → 真实 SendInput（双门禁后） |
| `perform_secondary_action` | 上下文菜单等次操作 | ShowContextMenu Pattern / WM_CONTEXTMENU |
| `scroll` | 滚动 | Scroll Pattern（按 fraction/次数）→ WM_MOUSEWHEEL（保 rect，物理像素坐标） |
| `drag` | 拖拽 | 窗口消息序列（down/move/up）；无 UIA 等价 |
| `type_text` | 文本输入 | Value Pattern（`IsPassword` 拒绝）→ 焦点 Edit 控件 WM_SETTEXT/剪贴板路径禁止（防侧信道）→ 真实键击（双门禁后） |
| `press_key` | 按键/组合键 | 焦点控件（`GetGUIThreadInfo` 判定）窗口消息；**组合键经窗口消息不改变键盘状态（ctrl+a 退化为 a）→ 直接拒绝**，要求 `method:"global"`（双门禁后走真实 SendInput，并完整校验组合键、异常时释放已按下键） |
| `set_value` | 直设元素值 | Value Pattern / Edit WM_SETTEXT；`IsPassword` 拒绝 |

拒绝语义统一走 `CU_RESULT{ok:false, code}`，稳定码：`CU_STALE_REF` /
`CU_PASSWORD_FIELD` / `CU_PATTERN_UNSUPPORTED` / `CU_NO_FOCUS` /
`CU_GLOBAL_INPUT_DISABLED` / `CU_HIGH_INTEGRITY`（提权目标窗口，UIA 固有
边界，文档化接受，不尝试提权）/ `CU_ENGINE_OFFLINE`。

## 6. 节点侧实现

### 6.1 XNIP 扩展（coreclient 镜像 + pipe_server）

```go
// src/agent/coreclient/client.go 注册块新增：
MsgStartTool uint16 = 0x0130   // 拉起 xnc-uia（复刻 CREATE_SHELL 语义）
MsgStopTool  uint16 = 0x0131   // 终止 xnc-uia（按存储句柄，绝不按镜像名）
```

- `START_TOOL` 载荷：`[u32 wts][u8 token_kind]`（复用 0x0120 字段语义；
  CU 固定 token_kind=0 用户令牌，无活动用户 → `NO_ACTIVE_SESSION`，
  **绝不隐式提权**，与 shell 同纪律）。
- 响应复刻 `EncodeCreateShellOk` 形态：`[u32 pid][u16 nameLen][pipeName][32B secret]`
  —— xnc-uia 服务 `\\.\pipe\xnc-uia-<pid>-<n>`，agent 以 shellpipe 同款
  HMAC 握手直拨（core 不搬运字节，保持纯 spawn 桥定位）。
- `spawn.cpp` `SpawnExeArgAllowed` 白名单加 `xnc-uia.exe`；argv 仅
  `--pipe <name> --log-file <path>`（零密钥，secret 走 stdin 首行，与
  xnc-shell 的 secret 行约定一致——core 写入后关写端）。
- 崩溃监督照 `WatchCaptureChild` 模式：agent 侧重连 + 会话报
  `CU_ENGINE_OFFLINE`；不自动重拉（CU 会话短生命周期，客户端重开会话即
  全新引擎，比 host 常驻语义简单）。

### 6.2 xnc-uia.exe 内部结构（C++，`src/native/uia/`）

```
src/native/uia/
├── main.cpp            # --pipe/--log-file；secret 行读取；管道服务循环
├── pipe_server.cpp     # XNIP 帧 + HMAC 握手（复用 common/frame.h、
│                       #   core pipe_server.cpp 的握手实现提取共享或镜像）
├── uia_engine.cpp      # UIA COM（UIAutomationClient.h）：树快照/预算剪枝
├── input.cpp           # §5.3 输入阶梯（Pattern → 消息 → SendInput 双门禁）
├── capture.cpp         # PrintWindow(PW_RENDERFULLCONTENT) → PNG（WIC）
└── target.cpp          # ref 表 + 三重前置核验（§5.2）
```

- **UIA 初始化**：`CoInitializeEx(COINIT_APARTMENTTHREADED)` +
  `IUIAutomation::ControlViewWalker` 遍历；`CacheRequest` 批量取属性
  （name/role/rect/enabled/patterns/IsPassword/RuntimeId）。
- **树预算**：广度优先 + 每层配额，超预算节点标记 `truncated:true`（诚实
  截断，不静默丢）。
- **日志**：`C:\ProgramData\XNC\logs\xnc-uia.log`（8MB×3 轮转，与既有
  五日志同规范——AGENTS.md §7）。
- 依赖：仅系统组件（UIAutomationCore、WIC、user32）；**零第三方库**
  （C++ 选型即为此，Rust uiautomation-rs 备选已在 Phase 0 验证后否决/采纳）。

### 6.3 Windows 专属边界（文档化）

- 高完整性窗口（提权 app）注入受限 → `CU_HIGH_INTEGRITY` 拒绝；
- UAC 安全桌面/锁屏：UIA 不可达（Phase 0 验证具体边界）；出路 = 既有
  SAS（`/desktop/sas`）+ RTV 锚定输入，不在 CU 内重复造；
- RDP 断开后会话无桌面 → 与 shell 同边界（`NO_ACTIVE_SESSION` 语义）。

## 7. agent 侧 handler（`src/agent/session/cu.go`）

- 实现 `session.Handler`（有会话 WS 形态，非 Wsless）。
- 流程：SESSION_OPEN → `ResolveCoreEndpoint`（desktop handler 同款凭据
  解析；拿不到 core 则该 kind 不注册——与 display 缺省停用同模式，但 CU
  随 `cu` 组件安装即注册）→ `coreclient.StartTool` → 拨 xnc-uia 管道 →
  双向泵：会话 WS text 帧（CU 消息）↔ 管道 XNIP 帧透传（payload 即 CU
  JSON，引擎与 CLI 共用 proto 序列化）。
- SESSION_CLOSE/WS 断开 → 关管道 → `StopTool`（KillShell 同款双保险）。
- Linux 构建：`cu_linux.go` 恒回 `CU_UNSUPPORTED`（对齐
  `session/screen.go` 的防御面模式）。

## 8. server 侧（最小增量）

- `router.go` nodes 组新增：`POST /api/nodes/{id}/computer-use` →
  `startSession(kind=KindComputerUse, params)`（复用 RBAC operator 门禁、
  双侧一次性 token、sdata 路由、finish 审计钩子——与 exec 同一条路径，
  `exec_handlers.go:190-331`）。
- `config.go` 新增：`XNC_SESSION_CU_MAX_PER_NODE`（默认 2，对齐 shell 限额
  形态）。
- janitor：CU 会话按 shell 同款 idle 治理（默认 30m idle 关闭）。
- **不新增** migration、不新增 relay 配置。

## 9. CLI（`src/cli/cmd_cu.go`）

两种用法：

1. **无状态便捷命令**（内部开短会话，仅限无需 ref 复用的操作）：
   `xnc cu <node> apps [--json]`
2. **有状态控制器模式**（主用法；ref 仅会话内有效）：
   `xnc cu <node> [--jsonl]`——交互式 REPL 或 stdin JSONL 命令流
   （`{"cmd":"snapshot"}` / `{"cmd":"act","ref":"...","action":"click"}`），
   stdout 逐行 JSON（`{"ok",data,error}` 信封 + 稳定退出码，`exit.go` 契约）。
   agent 框架（Claude Code skills / Codex 插件等）以 JSONL 驱动，即获得
   与 MCP 等价的能力面而零新协议。

`--system` 不提供（CU 恒用户令牌——UIA 语义在用户桌面，SYSTEM 无意义）。

## 10. 构建与分发（六二进制）

- `src/installer/build.ps1`：新增 `xnc-uia` 构建（MSVC，native 工具链）+
  `-X` 等价版本注入（`XNC_VERSION_S` 宏，与 xnc-core 同机制）+
  `--version` 自校验（失败即构建失败——版本单一来源纪律扩展到第六进制）。
- `xnc.iss`：`[Components]` 新增 `cu`（默认安装，与 desktop/shell 同级；
  idd 保持默认不装）；Files/PREP/PATH 幂等追加照抄 shell 组件模式。
- `Makefile` MODULES 无变化（xnc-uia 是 C++ 非 Go module）。
- release store / 静默更新链零改动（打进 setup.exe 即随既有更新契约走）。

## 11. 安全设计

1. **传输**：sdata 票据 + relay 双腿（现成）；MCP 无、公网新入口无。
2. **授权**：open 会话 RBAC operator+（viewer 不可）；审计 open/close
   （现成）+ Phase 2 动作级 `CU_AUDIT` 控制消息（agent → server，照
   `UPDATE_AUDIT` 模式：action/ref 摘要/app 名进 audit_logs jsonb）。
3. **输入双门禁**：真实 SendInput 路径须 ① 会话 params `globalInput:true`
   **且** ② 节点侧环境旋钮 `XNC_CU_GLOBAL_INPUT=1`（读法 = 引擎进程
   环境（用户环境块，HKCU 级亦可）∨ HKLM 会话管理器环境——**允许
   用户级设定**，初稿"仅机器环境"措辞作废；服务环境不透传——契约 #4）；
   Phase 2 起再加 ③ desktopLeases 仲裁租约（§12）。
4. **密码红线**（§3.4）：无旋钮、无绕过；`value` 序列化对 `IsPassword`
   元素恒置 `<redacted>`。
5. **argv 零密钥**：xnc-uia argv 仅 pipe 名与日志路径；secret 走 stdin
   （契约 #2 不破）。
6. **服务 argv/StateDir**：不新增服务；日志进 `logs\` 既有规范（契约 #3）。

## 12. 与现有子系统的协同（Phase 2/3）

1. **IDD（`src/agent/display`）**：`agent_display` 语义——CU 会话期间把
   目标窗口移到 IDD 虚拟屏（不激活不抬升，OCU 概念的 Windows 落地，
   XNC 反超点）；顺带验证 PrintWindow 在虚拟屏/盒盖下的可用性（DXGI 屏
   休眠全黑前科不覆盖此路径，Phase 0 ④）。
2. **RTV**：互补双面——语义面（CU 小图/元素）+ 媒体面（RTV 高画质流）。
   Phase 3 Web 面板做元素树叠加 RTV 画布。
3. **输入仲裁（desktopLeases）**：扩展持有者类型 human/agent；人看 RTV
   与 AI 走 CU 共用 take/steal + 3s 冷却 + 60s 租约语义（CU 侧 Phase 2
   接入；真实输入路径持租约才放行）。
4. **SAS**：UAC/锁屏场景经既有 `/desktop/sas`，CU 不重复造。

## 13. Phase 0 真机验证清单（LABS-XIAOXIN，先行决断项）

> 全部通过才进 Phase 1 实施。实验遵守 AGENTS.md §3：实验机上做，本机不装。

- [x] **① UIA 会话边界**：✅ Phase 1 实施证实——core kind=0 用户令牌
      spawn 的进程内 UIA 全功能可用（XIAOXIN 真机 + 本地桌面）。
- [ ] **② 提权窗口边界**：**未测且未实现**——CU_HIGH_INTEGRITY 当前无
      产生路径（提权窗口 Invoke 失败回 CU_INTERNAL 带 hr），Phase 2 补
      完整性检查后固化。
- [ ] **③ 锁屏行为**：未测（Phase 2 随截图路径一并验证）。
- [ ] **④ PrintWindow 路径**：未测（MVP 无截图，Phase 2 补）。
- [x] **⑤ 选型终审**：✅ 终审为 **Go + go-ole**（非 C++/Rust），偏离见
      §17；本地桌面冒烟（backend_local_test.go）固化回归。
- [x] **⑥ 性能锚点**：✅ Notepad 全树 46 节点、dev 链路（含公网往返）
      秒级内；JSON 单帧足够（引擎侧已设 8MiB 帧上限防超限崩溃）。

## 14. 实施任务分解

**Phase 1（MVP，分支 `feature/computer-use`）**
1. proto：`KindComputerUse` + Params + 消息类型 + 拒绝码（含单测）。
2. `src/native/uia`：管道服务 + UIA 引擎（snapshot/click/type_text/
   press_key 四动作 + 三重核验 + 密码红线）+ `--version`。
3. core：`START_TOOL`/`STOP_TOOL` + 白名单 + 监督（native 测试 exe 复用
   `--diag-spawn` 模式）。
4. agent：`coreclient` 新 op + `session/cu.go` handler（含 Linux refused）。
5. server：endpoint + 限额 + janitor 接线（testcontainers 集成测试：开
   CU 会话走 relay 数据腿的回环验证，照 `relay_session_test.go` 模式）。
6. CLI：`xnc cu apps` + JSONL 控制器模式。
7. 安装器：六二进制 + `cu` 组件 + build.ps1 自校验；`installer-dryrun`
   CI 矩阵随之覆盖。
8. AGENTS.md 增量（六二进制、logs 新增 xnc-uia.log、§8 已知边界）。

**Phase 2（可靠性与治理）**
9. 动作级审计 `CU_AUDIT`；verify 回读验证；`scroll`/`drag`/
   `perform_secondary_action`/`set_value` 补全；定向查询 `query`。
10. 真实输入双门禁 + desktopLeases agent 持有者接入。
11. 截图 binary 帧优化（按 Phase 0 ⑥ 数据决定）。

**Phase 3（体验与延展）**
12. Web 语义面板（元素树 + RTV 叠加）；IDD `agent_display`；Linux AT-SPI
    （随 XNC Linux 桌面故事立项）。

## 15. 风险与开放问题

| 风险 | 缓解 |
|---|---|
| UIA COM 裸写工作量超预期 | Phase 0 ⑤ 先打样；uiautomation-rs 备选（工具链现成）；动作集可再裁（MVP 四动作已最小） |
| 锁屏/安全桌面语义未证实 | Phase 0 ③；文档化边界 + SAS/RTV 补位，不硬造 |
| agent 框架消费体验弱于 MCP 原生 | JSONL 控制器 + `{"ok",data,error}` 契约已等价；`skills/` 目录可后续挂包装 skill |
| 截图 payload 与 8MiB 帧限 | 树预算天然约束 + Phase 0 ⑥ 实测；超限走 binary 帧 + 分片 |
| Windows UIA 版本差异（Win10 19041 基线） | 只用 ControlViewWalker/CacheRequest 等稳定面；`CU_PATTERN_UNSUPPORTED` 兜底 |

## 16. 验收标准（Phase 1）

1. LABS-XIAOXIN 全链：安装（cu 组件）→ 注册 → `xnc cu <node> apps` 列
   窗口 → JSONL 控制器内 snapshot → click 记事本菜单 → type_text 输入
   → 全程 `{"ok":true}`；密码字段（如 Windows 凭据对话框）type_text 被
   `CU_PASSWORD_FIELD` 拒绝。
2. 失效纪律：snapshot 后移动目标窗口再 act → `CU_STALE_REF`。
3. 数据面：CU 会话经 relay sdata 双腿（抓包/日志确认 wss://r*），server
   日志无 CU 帧内容（不透明验证）。
4. 审计：open/close 各一行 audit_logs。
5. 升级链：新版本 setup 静默升级后 `xnc-uia --version` 随六二进制同源。
6. CI 六矩阵全绿（installer-dryrun 产出含 xnc-uia.exe）。

## 17. 实施与验收记录（2026-11-13，Phase 1）

分支 `feature/computer-use`（Phase 1 计 13 commits，审查轮另有修复
commits）。验收环境：dev 栈（LABS-DEV docker compose dev overlay）+
XIAOXIN dev agent（prod 通道隔离，dev-topology.md 闭环）。spec §16 的
**1-4 项**真机/集成验证通过（下表）；**5（升级链六进制同源）与 6（CI
六矩阵绿）待分支合并后由发布流程/CI 兑现**——初稿"全项通过"言过其实，
审查轮降格更正：

| # | 验收项 | 结果 |
|---|---|---|
| 1 | `xnc cu apps` 列窗口 | ✅ XIAOXIN 真机（Notepad/Settings 三窗口） |
| 2 | JSONL 控制器全树 snapshot | ✅ Notepad 46 节点（Document/MenuBar/工具栏/状态栏/TitleBar） |
| 3 | click（UIA Invoke） | ✅ File/Edit 菜单打开 |
| 4 | type_text（Value Pattern） | ✅ 文本落 Notepad，标题栏变 `*Second line via CU.`（远程实证） |
| 5 | press_key（窗口消息路径） | ✅ enter 键入 |
| 6 | 失效纪律 | ✅ 移窗后 `CU_STALE_REF geometry drifted: cached [420 260 960 571] now [500 300 1040 611]`，重快照恢复 |
| 7 | 密码红线 | ✅ 快照 value 恒 `<redacted>` + act 拒绝 `CU_PASSWORD_FIELD`（WinForms 密码探针，本地同代码路径） |
| 8 | relay sdata 路由 | ✅ server 集成测试 `TestCuRoutedViaRelay`（CU 双腿 URL 指向 relay，SESSION_OPEN kind 断言） |
| 9 | RBAC/限额 | ✅ `TestCuStartRBAC`（viewer 403/operator 202）+ `TestCuPerNodeLimit`（第三会话 409） |

**实施偏离记录**：
- §6.2 选型 C++ 改为 **Go（go-ole 手工 UIA COM 虚表）**——shellhost
  模板复用约 80% 基建（winio/HMAC/JSON/测试链），UIA 虚表子集有界；
  实施中借 MSVC C 地面真值探针排掉两类致命调用约定 bug（出参双重
  解引用、包装器误作 this），已固化为本地桌面冒烟测试
  （backend_local_test.go / password_local_test.go）。
- §6.1 START_TOOL 落地时 XNC_CORE_PIPE_NAME 环境变量仅
  `--service` 分支生效——dev 形态用 `--pipe-name` 旗标（生产经
  安装器的服务形态不受影响）。
- dev 环境坑（已记 AGENTS.md）：Defender 隔离未及时签名的 exe；
  PS5.1 无 BOM 中文脚本解析崩（build.ps1/xnc.iss 已加 BOM）；
  本地 cargo/hwcodec 构建失败待查。

**Phase 0 问题回答（由本次实施顺带证实）**：① 用户令牌会话内 UIA
全功能可用；②（原表述有误，审查轮更正）**提权窗口边界未测**，见
§13②；"全树/操作稳定"仅指普通权限窗口；③ PrintWindow/锁屏边界未测
（MVP 无截图，Phase 2 补）；⑤ Go+go-ole 选型终审通过；⑥ Notepad
全树 46 节点，dev 链路（含公网往返）单次 snapshot 秒级内完成。

**审查轮（2026-11-13 同日，四代理并行只读审查 → 逐项修复）**：
必修 11 项全部落地为独立 commits——入库构建产物清除、WM_SETTEXT
跨进程 PostMessage 缺陷（改 SendMessageTimeout）、click 缺
ScreenToClient、DPI 感知声明缺失、COM 线程锁提前、快照预算全局化 +
帧上限防 panic、core 停机清 g_tools（防引擎孤儿）、janitor 漏扫 CU、
CLI --json/--budget/--global-input 补齐 + CU_ERROR 终态退出码契约、
xnc.iss 杀进程清单补 xnc-uia、CI 接入 uiahost 测试 + 本地探针
opt-in 门。P3 项（拒绝码命名、g_tools/g_shells 合并、native 侧测试
seam 注入）留 Phase 2。
