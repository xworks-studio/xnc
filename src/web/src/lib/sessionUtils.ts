/**
 * 会话工具集（Terminal / Quick Exec / Quick File Transfer 共用）：
 * WebSocket 地址补全、按平台壳选项、SHA-256 计算、路径文件名提取、字节数格式化。
 */

/** 服务端返回相对 websocketUrl（主站旧路径）或绝对 wss://（relay 数据面）；
 *  相对路径按当前页面协议拼成完整 ws/wss URL。 */
export function toWsUrl(url: string): string {
  if (url.startsWith("ws://") || url.startsWith("wss://")) return url;
  const proto = window.location.protocol === "https:" ? "wss:" : "ws:";
  return `${proto}//${window.location.host}${url}`;
}

/** 按节点平台返回可选 shell 列表（首项恒为 "auto"，表示交给 agent 探测）。 */
export function shellOptionsForPlatform(platform?: string): readonly string[] {
  if (platform === "linux") {
    return ["auto", "bash", "sh", "zsh"];
  }
  return ["auto", "pwsh", "powershell", "cmd", "bash"];
}

/** 使用 Web Crypto 计算 ArrayBuffer 的 64 位小写 hex SHA-256。 */
export async function sha256Hex(buf: ArrayBuffer): Promise<string> {
  const digest = await crypto.subtle.digest("SHA-256", buf);
  const bytes = new Uint8Array(digest);
  let hex = "";
  for (let i = 0; i < bytes.length; i++) {
    hex += bytes[i].toString(16).padStart(2, "0");
  }
  return hex;
}

/** 从 Windows（\）或 POSIX（/）远端路径提取文件名，供浏览器下载命名。 */
export function basenameOfPath(remotePath: string): string {
  const trimmed = remotePath.trim().replace(/[\\/]+$/, "");
  const parts = trimmed.split(/[\\/]/);
  return parts[parts.length - 1] || "download";
}

/** 人类可读的字节数（B / KB / MB / GB）。 */
export function formatBytes(bytes: number): string {
  if (bytes < 1024) return `${bytes} B`;
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`;
  if (bytes < 1024 * 1024 * 1024) return `${(bytes / (1024 * 1024)).toFixed(1)} MB`;
  return `${(bytes / (1024 * 1024 * 1024)).toFixed(2)} GB`;
}
