-- name: CountUsers :one
SELECT count(*) FROM users;

-- name: GetUserByEmail :one
SELECT * FROM users WHERE email = $1;

-- name: GetUserByID :one
SELECT * FROM users WHERE id = $1;

-- name: GetUsersByIDs :many
SELECT id, email, display_name FROM users WHERE id = ANY($1::uuid[]);

-- name: CreateUser :one
-- is_admin 显式入参：bootstrap 首启 admin 需 true（0005 起 admin 是显式列，
-- 全新库不经迁移回填，漏设则首启 admin 不是 admin）。
INSERT INTO users (id, email, display_name, password_hash, is_admin)
VALUES ($1, $2, $3, $4, $5) RETURNING *;

-- name: UpdateUserDisplayName :execrows
UPDATE users SET display_name = $2 WHERE id = $1;

-- name: UpdateUserPassword :execrows
-- 改密/管理员重置密码同步递增 token_version，立即吊销该用户所有存量 JWT。
UPDATE users SET password_hash = $2, token_version = token_version + 1 WHERE id = $1;

-- name: BumpUserTokenVersion :execrows
-- 主动踢下线（自助全端退出 / 管理员强制吊销）：仅递增 token_version。
UPDATE users SET token_version = token_version + 1 WHERE id = $1;

-- name: TouchUserLogin :exec
-- login 成功后记上次登录（best-effort：失败不阻断登录）。0006 起 Users 页独立列。
UPDATE users SET last_login_at = now() WHERE id = $1;
