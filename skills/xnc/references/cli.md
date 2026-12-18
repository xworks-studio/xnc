# xnc CLI & MCP 参考

> 默认生产控制面固定为 `https://xnc.app`；`--server` / `XNC_SERVER` 仅保留给开发与自建测试环境（帮助输出默认隐藏）。

## 命令树

| 命令 | 说明 |
| ---- | ---- |
| `xnc mcp` | 启动原生 MCP（Model Context Protocol）JSON-RPC 2.0 stdio 服务端（全部诊断输出到 stderr，内置有状态 CU 会话池） |
| `xnc doctor [--json]` | 一键诊断：CLI 版本、`/api/health` 延迟与版本、本地与服务端 UTC 时钟偏差、认证会话、代理环境变量、本机 `agentctl` 状态 |
| `xnc login [--email E]` | 登录并保存 JWT 至 `~/.xnc/config.json`（TTY 交互提示/掩码密码；非 TTY 需 `--email` + stdin 传密码） |
| `xnc logout` | 清除本地保存的用户 JWT（保留 server 与 remembered_email；**不影响**本机节点注册与在线态） |
| `xnc whoami` | 查看当前登录用户 |
| `xnc status` | 输出两块状态：`local`（经 `agentctl` 查询本机注册态/nodeId/cluster/version/在途更新）+ `session`（当前登录态） |
| `xnc version` | 输出 CLI 版本号 |
| `xnc register [--email E] [--yes] [--force]` | 将本机注册为节点（未登录自动内联 login → 选 cluster → 驱动 `agentctl` 注册 → 轮询至 online；`--force` 先反注册再重绑；Linux 需 `sudo xnc register`） |
| `xnc deregister` | 反注册本机节点（断连、删除服务端记录、清除本地绑定、保留身份私钥；Windows 需管理员终端，Linux 需 `sudo`） |
| `xnc upgrade [--channel stable\|dev]` | 触发本机 agent 立即检查并静默应用升级（`--channel` 先原子切换频道） |
| `xnc display on\|off\|status` | 手动控制本机 Windows IDD 虚拟显示器（默认随 RTV 桌面会话按需自动启停） |
| `xnc node list [--cluster c] [--status online\|offline]` | 列出节点（含 `platform`、`agent_version`、`status`、`last_seen_at`） |
| `xnc node show <node>` | 查看节点详情 |
| `xnc node move <node> --cluster <target>` | 跨 cluster 迁移节点（需同时为源与目标 cluster 的 owner，保留 nodeId/公钥/在线连接） |
| `xnc node disable / enable <node>` | 停用 / 启用节点 |
| `xnc cluster list / create / rename / delete` | Cluster 管理（任意登录用户可建 cluster 并成为其 owner；`rename` / `delete` 限 owner） |
| `xnc cluster member list / add / remove` | 成员与角色（`owner` / `operator` / `viewer`）管理（owner） |
| `xnc token create <cluster> [--ttl 30m] [--max-uses 1]` | 生成节点注册 Token（明文仅展示一次，用于批量/无人值守编排） |
| `xnc token revoke <id>` | 吊销注册 Token |
| `xnc exec <node> [flags] <cmd...> \| --file <path> \| -` | 统一远程执行入口（支持 `--shell`、`--cwd`、`--env`、`--timeout`、`--file`、`-`、`--system`、`--json`） |
| `xnc run <node> (--file <path> \| -) [--timeout N]` | `exec` 脚本模式的兼容别名 |
| `xnc shell <node> [--cols N] [--rows N] [--system]` | 交互式终端（需真 TTY；行首 `~.` 断开；Windows 默认用户令牌，`--system` 需 owner） |
| `xnc put / upload <node> <local> <remote>` | 上传文件（SHA-256 强校验，上限 256 MB） |
| `xnc get / download <node> <remote> <local>` | 下载文件（客户端本地重算 SHA-256 校验） |
| `xnc cu <node> apps [--json]` | 无状态列出 Windows 节点顶层 GUI 窗口 |
| `xnc cu <node> [--budget N] [--global-input]` | 有状态 UIA Computer-Use JSONL 控制器（stdin 发命令，stdout 逐行输出 JSON envelope） |
| `xnc rdp <node> [--local-port N]` | 通过反向隧道启动本地 RDP 客户端连接 Windows 节点 |
| `xnc screen <node>` | **已退役**（RTV 重构，调用返回 exit 2；实时查看改用 Web `/desktop`） |
| `xnc audit list [--node/--user/--action/--since]` | 审计日志查询（需平台 `is_admin`） |

## MCP 工具清单（`xnc mcp`）

`xnc mcp` 通过 stdin/stdout 的单行 JSON-RPC 2.0 暴露以下 8 个工具（协议版本 `2024-11-05`，支持 `initialize`、`notifications/initialized`、`ping`、`tools/list`、`tools/call`）：

| 工具名 | 参数 | 说明 |
| ------ | ---- | ---- |
| `xnc_list_nodes` | `cluster?` | 返回节点数组（`id`, `name`, `cluster`, `status`, `platform`, `agent_version`, `hostname`, `os_version`） |
| `xnc_exec` | `node`*, `command?`, `script?`, `shell?`, `cwd?`, `timeout?`, `system?` | 执行命令或脚本（`command`/`script` 二选一），返回 `{ exitCode, stdout, stderr, durationMs, timedOut, truncated }` |
| `xnc_upload_file` | `node`*, `localPath`*, `remotePath`* | 上传文件并校验 SHA-256，返回 `{ node, bytes, sha256, ok, durationMs }` |
| `xnc_download_file` | `node`*, `remotePath`*, `localPath`* | 下载文件并本地复核 SHA-256，返回 `{ node, bytes, sha256, ok, durationMs }` |
| `xnc_cu_apps` | `node`* | 无状态列出 Windows 顶层应用窗口 |
| `xnc_cu_snapshot` | `node`*, `scope?`, `pid?`, `budget?`, `globalInput?` | 在池化 CU 会话上采集 UIA 元素树，保持 WS 活跃以供后续 `xnc_cu_act` 使用 |
| `xnc_cu_act` | `node`*, `ref`*, `action`*, `text?`, `key?`, `method?`, `clicks?` | 复用该节点池化会话执行 `click`/`type_text`/`press_key` 并返回 `CU_RESULT` |
| `xnc_cu_close` | `node`* | 显式关闭并释放该节点的池化 CU 会话 |

## `xnc doctor` 检查项

| 检查名 | 判定规则 | 说明 |
| ------ | -------- | ---- |
| `cli_version` | `ok` | 输出 CLI 构建版本与当前解析到的控制面 URL |
| `server_health` | `ok` / `warn` / `fail` | 请求 `GET /api/health`，检测可达性、延迟（ms）与服务端版本 |
| `clock_skew` | `ok` (<=60s) / `warn` (>60s) / `fail` (>300s) | 比对本机 UTC 时钟与服务端 HTTP `Date` 响应头，防止 JWT / 会话票据提前失效 |
| `auth_session` | `ok` / `warn` (未登录) / `fail` (401/异常) | 校验 token 存在性并调用 `GET /api/auth/me` 输出邮箱与 `is_admin` |
| `proxy_env` | `ok` / `warn` | 检查 `HTTP_PROXY`/`HTTPS_PROXY`/`ALL_PROXY`（凭据自动脱敏），提示严格企业代理下可能出现 WS 握手 HTTP 200 问题 |
| `local_agent` | `ok` / `warn` | 通过 `agentctl` 检查本机 agent 安装/注册/在线状态；纯客户端机器未安装时判定为 `ok` |

存在任一 `fail` 项时，`xnc doctor --json` 的顶层 `ok` 为 `false` 且进程退出码为 `1`；仅存在 `ok`/`warn` 时 `ok` 为 `true` 且退出码为 `0`。

## Node 选择器与全局 Flag

- **Node 选择器**：唯一节点名（如 `web-01`）或节点 UUID（`xxxxxxxx-xxxx-...`）。同名歧义时报错并列出候选 cluster 与 UUID。
- **全局 Flag**：
  ```text
  --token    Bearer Token（默认读取 $XNC_TOKEN，其次 ~/.xnc/config.json）
  --output   table | json（默认 table；数据命令支持 --json 简写）
  --server   覆盖默认控制面 https://xnc.app（隐藏参数，仅开发/测试使用，回退 $XNC_SERVER）
  ```

## `exec` 细节与权限模型

- **默认执行身份**：
  - **Windows**：以当前活跃控制台用户的令牌执行（经 `xnc-core` 派发）；显式加 `--system` 时切换为 `SYSTEM` 令牌（仅 cluster **owner** 允许，服务端记录 `system=true` 审计）。
  - **Linux**：`xnc-agent` 以 `root` 运行（direct PTY 宿主），命令直接以 root 身份执行。
- **Shell 选项（`--shell`）**：
  - `auto`（默认）：按节点平台自动选择最佳可用 shell
  - Windows 可用：`bash`（Git Bash/WSL）、`pwsh`、`powershell`、`cmd`
  - Linux 可用：`bash`、`sh`、`zsh`
- **输入模式（三选一）**：位置参数（命令含 flag 时用 `--` 隔离）、`--file <path>`、`-`（读 stdin）。脚本模式上限 256 KB，超出请先 `xnc put` 再用 `xnc exec` 执行。
- **输出预算与截断**：超长单次输出触发背压保护时返回 `truncated: true`。
- **`--json` 输出**：静默流输出，stdout 仅输出单行标准 JSON envelope。

## `xnc cu` 控制器协议与双门禁

JSONL 命令格式（`xnc cu <node> [--budget N] [--global-input]`）：

```json
{"cmd":"snapshot","scope":"all","pid":0,"budget":1200}
{"cmd":"act","ref":"e1","action":"click","clicks":1,"method":"auto"}
{"cmd":"act","ref":"e2","action":"type_text","text":"hello"}
{"cmd":"act","ref":"e2","action":"press_key","key":"ctrl+a","method":"global"}
{"cmd":"quit"}
```

- `ref` 绑定当前会话与最新一次 `snapshot`（再次 `snapshot` 会使旧 `ref` 全部失效，失效返回 `CU_STALE_REF`）。
- 真实输入双门禁：`method: "global"`（SendInput）必须同时开启会话侧 `--global-input`（或 MCP `globalInput: true`）与目标机环境变量 `XNC_CU_GLOBAL_INPUT=1`，否则返回 `CU_GLOBAL_INPUT_DISABLED`。
- 常见 CU 拒绝码（退出码 `247`）：`CU_STALE_REF`、`CU_PASSWORD_FIELD`、`CU_PATTERN_UNSUPPORTED`、`CU_NO_FOCUS`、`CU_GLOBAL_INPUT_DISABLED`、`CU_HIGH_INTEGRITY`、`CU_ENGINE_OFFLINE`、`CU_NO_ACTIVE_SESSION`、`CU_SESSION_MISMATCH`、`CU_UNSUPPORTED`、`CU_BAD_REQUEST`、`CU_NOT_FOUND`。

## JSON Envelope 与退出码

```json
{"ok": true, "data": {}, "error": null}
{"ok": false, "data": null, "error": {"code": "NODE_OFFLINE", "message": "..."}}
```

| 退出码 | 含义 |
| --: | ---- |
| 0 | 成功 |
| 1 | `xnc doctor` 存在失败检查项 |
| 2 | 用法错误 / 本地预检拒绝 / 已退役命令 |
| 240 | 认证失败（`UNAUTHORIZED` / `ENROLLMENT_TOKEN_INVALID`，重新 `xnc login`） |
| 241 | 权限不足（`FORBIDDEN`，如 viewer 写操作或非 owner 请求 `--system`） |
| 242 | 节点离线（`NODE_OFFLINE`） |
| 243 | `exec` 超时被 kill（`exitCode: null, timedOut: true`） |
| 244 | 资源不存在或冲突（`NODE_NOT_FOUND` / `CLUSTER_NOT_FOUND` / `FILE_NOT_FOUND` / `MACHINE_ID_CONFLICT`） |
| 245 | 网络或连接中断（`NETWORK`，含会话在收到终态帧前断开） |
| 246 | 配额超限或文件校验失败（`SESSION_LIMIT_EXCEEDED` / `FILE_TOO_LARGE` / `HASH_MISMATCH`） |
| 247 | 节点拒绝执行（`exec` 返回稳定拒绝码如 `CORE_UNAVAILABLE` / `BAD_PAYLOAD`，或 `CU_*` 拒绝码） |
| 250 | 内部错误 / 目标文件拒绝访问（`INTERNAL` / `ACCESS_DENIED`） |

远端 `exec` 进程已启动并正常退出时，其真实退出码原样透传，优先于上表。

## 典型工作流

```bash
# 1. 环境自检与登录
xnc doctor --json
xnc login

# 2. 节点安装与注册
# Windows 目标机：下载安装 https://xnc.app/installer，然后执行：
xnc register
# Linux 目标机（Ubuntu）：
curl -L https://xnc.app/install.sh | sudo bash
sudo xnc register

# 3. 批量巡检与脚本执行
xnc node list --status online --json
xnc exec win-01 --shell pwsh -- Get-Service XNCAgent
cat health.sh | xnc exec linux-01 --shell bash -

# 4. 上传/下载文件
xnc put win-01 ./release.zip C:\Deploy\release.zip --json
xnc get linux-01 /var/log/syslog ./linux-01-syslog.log --json

# 5. 本机升级与状态查询
xnc status --json
xnc upgrade --channel stable
```
