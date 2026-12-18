/** REST API DTOs (snake_case matches the Go server's JSON encoding). */

export interface UserDTO {
  id: string;
  email: string;
  display_name: string;
  /** 仅 admin 视角端点（listUsers/updateUser）携带。 */
  is_admin?: boolean;
  /** 0006 起：上次登录时间（admin 视角列表；undefined/null = 从未登录）。 */
  last_login_at?: string | null;
}

export interface NodeDTO {
  id: string;
  name: string;
  cluster: string;
  hostname: string;
  os_version: string;
  platform?: string; // windows | linux（旧服务端不带该字段）
  agent_version: string;
  shell_type: string;
  status: "online" | "offline" | "disabled";
  last_seen_at: string | null;
}

export interface ClusterDTO {
  id: string;
  name: string;
  /** 0005 起：系统自动建的个人默认 cluster（徽标用）。 */
  personal?: boolean;
  /** 0005 起：我在该 cluster 的角色（owner 时页内开放管理操作）。 */
  role?: "owner" | "operator" | "viewer";
  /** 0005.1 起：成员/节点计数随列表行带出（主从布局直显）。 */
  memberCount?: number;
  nodeCount?: number;
}

/** GET /api/clusters/{id}/members rows. */
export interface MemberDTO {
  user_id: string;
  email: string;
  display_name: string;
  role: "owner" | "operator" | "viewer";
}

/** POST /api/auth/login response. */
export interface LoginResponse {
  token: string;
  user: UserDTO;
}

/**
 * POST /api/nodes/{id}/desktop 202 响应的 relay 候选（relay-plane 新增；
 * 字段 camelCase 与会话响应其余字段一致）。同一 relay 的传输变体，有序
 * （wt 主路在前，ws 兜底在后）；certSha256 仅纯 IP 自签模式的 relay 携带
 * ——64 位 hex = relay 自签证书 DER 的 SHA-256，浏览器 WebTransport
 * serverCertificateHashes 钉扎用；缺失 = 标准 Web PKI（不传该选项）。
 * 旧形态服务器不带 candidates 字段，客户端回退 wtUrl/wsUrl 既有逻辑。
 */
export interface DesktopCandidate {
  transport: "wt" | "ws";
  host: string;
  port: number;
  path: string;
  certSha256?: string;
  relayId?: string; // 归属中继（"rl-0" = 主站内嵌）
  region?: string; // 区域标签（embedded = 主站内嵌）
  displayHost?: string; // relay 域名（server 取其 sdata 端点标注；仅展示用，连接仍走 host 裸 IP）
}

/** 通用会话启动响应（POST /api/nodes/{id}/{shell,exec,files/upload,files/download} 202）。 */
export interface SessionStartResponse {
  sessionId: string;
  token: string;
  expiresAt: string;
  /** 相对路径（/api/session/{id}?token=...）或 relay 绝对 wss:// 地址。 */
  websocketUrl: string;
}

/** GET /api/audit 行 DTO（admin-only）。 */
export interface AuditEntryDTO {
  id: number;
  user_id: string | null;
  user_email: string | null;
  cluster_id: string | null;
  node_id: string | null;
  node_name: string | null;
  action: string;
  session_id: string;
  metadata: Record<string, unknown> | null;
  created_at: string;
}

/** GET /api/admin/releases 行 DTO（admin-only）。 */
export interface ReleaseDTO {
  id: string;
  version: string;
  notes: string;
  channel: string;
  createdAt: string;
}

/** relay 端点描述（endpoints 字段元素）。 */
export interface RelayEndpointDesc {
  transport: string;
  host: string;
  port: number;
  path?: string;
}

/** GET /api/admin/relays 行 DTO（admin-only）。 */
export interface AdminRelayDTO {
  id: string;
  pubkey: string;
  region: string;
  endpoints: RelayEndpointDesc[] | null;
  maxSessions: number;
  maxMbpsOut: number;
  version: string;
  status: string;
  createdAt: string;
  lastSeenAt: string;
}

/** GET /api/admin/sessions 行 DTO（admin-only）。 */
export interface AdminSessionDTO {
  id: string;
  kind: string;
  node_id: string;
  node_name: string;
  user_id: string;
  user_email: string;
  started_at: string;
  last_activity: string;
  relay_routed: boolean;
}
