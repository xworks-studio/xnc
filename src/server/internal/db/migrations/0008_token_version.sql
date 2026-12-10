-- 0008_token_version.sql — JWT 主动吊销版本号：改密、管理员重置密码或主动
-- 踢下线（POST /api/auth/revoke-sessions 或 /api/users/{id}/revoke-sessions）
-- 均递增 token_version，使该用户所有存量 JWT 立即失效。
ALTER TABLE users
    ADD COLUMN IF NOT EXISTS token_version BIGINT NOT NULL DEFAULT 1;
