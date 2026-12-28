-- 0009: enrollment_tokens.created_by 可空 + ON DELETE SET NULL（修复删除
-- 曾经在共享/过户集群创建过 enrollment token 的用户时报 23503 FK 错误）；
-- 并补充高频查询缺失索引（cluster_members / audit_logs / clusters / tokens）。

ALTER TABLE enrollment_tokens DROP CONSTRAINT enrollment_tokens_created_by_fkey;
ALTER TABLE enrollment_tokens ALTER COLUMN created_by DROP NOT NULL;
ALTER TABLE enrollment_tokens ADD CONSTRAINT enrollment_tokens_created_by_fkey
  FOREIGN KEY (created_by) REFERENCES users(id) ON DELETE SET NULL;

CREATE INDEX IF NOT EXISTS idx_cluster_members_user_id ON cluster_members(user_id);
CREATE INDEX IF NOT EXISTS idx_audit_logs_node_created ON audit_logs(node_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_audit_logs_user_created ON audit_logs(user_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_audit_logs_action_created ON audit_logs(action, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_clusters_owner_id ON clusters(owner_id);
CREATE INDEX IF NOT EXISTS idx_enrollment_tokens_cluster_id ON enrollment_tokens(cluster_id);
CREATE INDEX IF NOT EXISTS idx_enrollment_tokens_created_by ON enrollment_tokens(created_by);
