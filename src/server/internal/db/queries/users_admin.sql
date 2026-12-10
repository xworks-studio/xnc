-- 用户管理（admin-only REST）专用查询。CreateUserByEmail 与既有 CreateUser 的
-- 区别：不经调用方生成 id（DB 默认 gen_random_uuid），供 handler 直接消费。

-- name: CreateUserByEmail :one
INSERT INTO users (email, display_name, password_hash)
VALUES ($1, $2, $3) RETURNING *;

-- name: ListUsers :many
SELECT * FROM users ORDER BY email;

-- name: CountUsersByEmail :one
SELECT count(*) FROM users WHERE email = $1;

-- name: UpdateUserIsAdmin :execrows
-- admin 授/撤（PATCH /api/users/{id}）。撤（$2=false）带最后 admin 保护：
-- 系统内须仍有其他 is_admin 用户。返回 0 行 = 目标不存在或触发保护。
UPDATE users SET is_admin = $2
WHERE users.id = $1
  AND ($2 OR (SELECT count(*) FROM users sub WHERE sub.is_admin) > 1);

-- name: CountNodesInOwnedClusters :one
-- 删除用户前置检查：仅统计“该用户是唯一剩余 owner”的集群下的节点（以
-- cluster_members.role='owner' 为归属唯一事实源，而非陈旧的 clusters.owner_id）。
-- 已有其他现任 owner 的团队集群不阻塞删用户，也不受牵连。
SELECT count(*) FROM nodes n
JOIN clusters c ON c.id = n.cluster_id
WHERE (
    EXISTS (
        SELECT 1 FROM cluster_members cm
        WHERE cm.cluster_id = c.id AND cm.user_id = $1 AND cm.role = 'owner'
    )
    OR c.owner_id = $1
)
AND NOT EXISTS (
    SELECT 1 FROM cluster_members cm2
    WHERE cm2.cluster_id = c.id AND cm2.role = 'owner' AND cm2.user_id <> $1
);

-- name: TransferOwnedClusters :execrows
-- 删除用户前：对仍挂在该用户名下（owner_id=$1）但已有其他现任 owner 的团队
-- 集群，将 clusters.owner_id 过户给最早加入的其他 owner，保全集群且满足 FK。
UPDATE clusters c
SET owner_id = (
    SELECT cm.user_id FROM cluster_members cm
    WHERE cm.cluster_id = c.id AND cm.role = 'owner' AND cm.user_id <> $1
    ORDER BY cm.created_at ASC
    LIMIT 1
)
WHERE c.owner_id = $1
  AND EXISTS (
      SELECT 1 FROM cluster_members cm
      WHERE cm.cluster_id = c.id AND cm.role = 'owner' AND cm.user_id <> $1
  );

-- name: DeleteOwnedClusters :execrows
-- 删除用户时仅清理“该用户是唯一剩余 owner（或已无其他 owner）”的空集群
-- （此时必无节点）：membership 与 enrollment_tokens 级联清理。
DELETE FROM clusters c
WHERE (
    EXISTS (
        SELECT 1 FROM cluster_members cm
        WHERE cm.cluster_id = c.id AND cm.user_id = $1 AND cm.role = 'owner'
    )
    OR c.owner_id = $1
)
AND NOT EXISTS (
    SELECT 1 FROM cluster_members cm2
    WHERE cm2.cluster_id = c.id AND cm2.role = 'owner' AND cm2.user_id <> $1
);

-- name: DeleteUser :execrows
-- 用户行硬删除：membership 级联（cluster_members user FK ON DELETE CASCADE），
-- 审计行保留、user_id 置空（0006 FK 语义）。
DELETE FROM users WHERE id = $1;
