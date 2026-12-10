# Skill: xnc
# XNC 远程节点运维与原生 Computer-Use

用 `xnc` 操作 XNC 管理的 **Windows 与 Linux 节点**：节点发现、远程命令/脚本执行、SHA-256 校验文件传输、Windows UIA 语义级桌面自动化（Computer-Use）以及一键环境诊断。面向 AI Agent 设计，提供**原生 MCP Server（推荐）**与 `--json` CLI 两种接入方式。

## 推荐方式：原生 MCP Server（`xnc mcp`）

AI Agent 接入优先使用内置的 stdio JSON-RPC 2.0 MCP Server（零额外进程、复用本地登录态，并自动维护有状态 Computer-Use 会话池）：

```json
{
  "mcpServers": {
    "xnc": {
      "command": "xnc",
      "args": ["mcp"]
    }
  }
}
```

- 认证自动读取 `~/.xnc/config.json`（`xnc login` 生成）或环境变量 `XNC_TOKEN`；默认连接固定控制面 `https://xnc.app`（仅开发/测试环境才需 `XNC_SERVER`）。
- 暴露 8 个原生工具：
  - `xnc_list_nodes`：列出节点（支持按 `cluster` 过滤，返回 `platform`/`status`/`agent_version` 等）
  - `xnc_exec`：执行内联命令或脚本（支持 `shell`/`cwd`/`timeout`/`system`）
  - `xnc_upload_file` / `xnc_download_file`：带 SHA-256 校验的文件上传/下载
  - `xnc_cu_apps`：无状态列出 Windows 节点顶层 GUI 窗口
  - `xnc_cu_snapshot`：采集 UIA 元素树快照（内部按 `(nodeID, globalInput)` 维护长连接会话池，空闲自动清理）
  - `xnc_cu_act`：复用池中活跃会话对快照 `ref` 执行 `click` / `type_text` / `press_key`
  - `xnc_cu_close`：显式关闭并释放节点的池化 Computer-Use 会话

## 前置检查与诊断

控制面地址已固定为 `https://xnc.app`（无需手动设置 `XNC_SERVER`；`XNC_SERVER` / `--server` 仅用于开发与测试）：

```bash
xnc doctor --json    # 一键诊断：CLI 版本、/api/health 延迟、时钟偏差、认证态、代理环境、本机 agent
xnc status --json    # 查看本机 agent 注册态 + 当前用户会话
xnc login            # 未登录或 token 失效时登录（非 TTY 用 --email E 并从 stdin 传入密码）
```

## 节点发现（Windows & Linux）

```bash
xnc node list --json
xnc node list --cluster prod --status online --json
xnc node show web-01 --json
```

- 返回字段含 `platform`（`windows` | `linux`）、`status`、`agent_version`、`shell_type`、`hostname`、`os_version`。
- 节点离线返回 `NODE_OFFLINE`（CLI 退出码 `242`），先确认在线状态再执行操作。

## 远程命令与脚本执行（`xnc exec`）

```bash
# 内联命令（带参数时用 -- 分隔）
xnc exec web-01 -- hostname
xnc exec web-01 --shell bash -- "grep error /var/log/app.log"
xnc exec web-01 --shell pwsh --cwd C:\app --env DEBUG=1 --timeout 60 -- Get-Service

# 脚本文件 / stdin 管道（单次上限 256 KB；更大脚本先 put 再 exec）
xnc exec web-01 --file ./check.ps1
cat check.sh | xnc exec linux-01 --shell bash -

# 需要 Windows SYSTEM 权限时显式申请（仅 owner 可用，全量审计）
xnc exec web-01 --system -- whoami
```

- `--json` 输出单行标准 envelope：`{"ok": true, "data": {"node", "exitCode", "stdout", "stderr", "durationMs", "timedOut", "truncated", "code"}, "error": null}`。
- CLI 退出码规则：远端进程已执行时**原样透传远程退出码**；`240+` 表示未执行或平台侧失败（`240` 认证失效、`241` 无权限、`242` 节点离线、`243` 超时被杀、`244` 不存在、`245` 网络断连、`247` 节点拒绝执行）。
- 超时会 kill 远端整个进程树；长任务显式指定 `--timeout`（默认 300s，范围 1-86400s）。

## 文件传输（`xnc put` / `xnc get`）

`put` / `get` 分别是 `upload` / `download` 的简写别名，双端自动校验 SHA-256（单文件上限 256 MB，校验不匹配返回 `HASH_MISMATCH` / 退出码 `246`）：

```bash
xnc put web-01 ./app.zip C:\app\app.zip --json
xnc get web-01 C:\logs\app.log ./app.log --json
xnc put linux-01 ./deploy.sh /tmp/deploy.sh --json
```

## 原生 UIA 桌面自动化（Computer-Use，Windows 专属）

通过 Windows UI Automation 以元素语义（Role / Name / Value / Pattern）驱动桌面应用，非侵入优先，无需截屏盲点：

- **MCP 模式（首选）**：依次调用 `xnc_cu_apps` → `xnc_cu_snapshot` → `xnc_cu_act` → `xnc_cu_close`。会话池自动保持 WS 连接，保证 `ref` 跨调用有效。
- **CLI 模式**：
  ```bash
  # 无状态列顶层窗口
  xnc cu web-01 apps --json

  # 有状态 JSONL 控制器（ref 仅在当前会话且下一次 snapshot 前有效）
  xnc cu web-01 --budget 1200
  # stdin 逐行输入：
  # {"cmd":"snapshot","scope":"all","pid":1234}
  # {"cmd":"act","ref":"e1","action":"click","clicks":1}
  # {"cmd":"act","ref":"e2","action":"type_text","text":"hello"}
  # {"cmd":"act","ref":"e2","action":"press_key","key":"enter"}
  # {"cmd":"quit"}
  ```
- **真实键鼠输入双门禁（`--global-input` / `globalInput: true`）**：默认仅走非侵入 UIA Pattern / 窗口消息；若需真实 `SendInput`（如组合快捷键 `ctrl+a` 且 `method: "global"`），必须**同时满足**：(1) 会话请求携带 `--global-input` / `globalInput: true`；(2) 目标 Windows 节点机器环境已设 `XNC_CU_GLOBAL_INPUT=1`。单侧开启会被 `CU_GLOBAL_INPUT_DISABLED` 拒绝。
- **安全红线**：密码框恒脱敏且拒绝写入（`CU_PASSWORD_FIELD`）；提权窗口（UAC/管理员进程）受 UIA 完整性级别限制返回 `CU_HIGH_INTEGRITY`；Linux 节点返回 `CU_UNSUPPORTED`。

## Windows 与 Linux 节点差异

| 能力 | Windows 节点 | Linux 节点（Ubuntu 系） |
| ---- | ---- | ---- |
| 安装与注册 | 安装器 `https://xnc.app/installer` → `xnc register` | `curl -L https://xnc.app/install.sh \| sudo bash` → `sudo xnc register` |
| `exec` shell | `auto` / `bash` / `pwsh` / `powershell` / `cmd` | `auto` / `bash` / `sh` / `zsh` |
| 默认执行权限 | **当前控制台用户令牌**（`--system` 可申请 SYSTEM，仅 owner） | **root**（direct PTY 宿主，无 `--system` 区分） |
| 文件路径 | Windows 绝对路径（如 `C:\Temp\a.txt`） | POSIX 绝对路径（如 `/tmp/a.txt`） |
| 桌面 / CU | 支持 RTV 桌面（Web `/desktop`）、`xnc rdp`、`xnc cu`、`xnc display` | 桌面与 CU 不支持（返回拒绝 / `CU_UNSUPPORTED`） |

## 人类交互与安全注意

- **交互式终端与远程桌面（人类场景）**：`xnc shell <node>` 需真 TTY（行首 `~.` 断开）；查看桌面用 Web `/desktop`（RTV WebCodecs，默认只读无键鼠注入）或 `xnc rdp <node>`；`xnc screen` 已退役。
- **最小权限原则**：Windows 默认以用户令牌执行，不要无故加 `--system`；对删除文件、重启服务、改注册表、Linux root 写入或 `--system` 操作，先向用户确认。
- **权限与会话边界**：`viewer` 角色只读（403 / 退出码 `241`）；`xnc logout` 仅清除当前用户 JWT，不会反注册本机节点；凭证失效（退出码 `240`）提示重新 `xnc login`。
- 完整命令树、MCP 工具参数、退出码与错误码见 `references/cli.md`。
