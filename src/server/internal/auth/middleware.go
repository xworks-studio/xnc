package auth

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"xnc/server/internal/db"
	"xnc/server/internal/db/sqlc"
)

type ctxKey int

const CtxUser ctxKey = 1

func Middleware(secret []byte, st *db.Store) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			h := r.Header.Get("Authorization")
			if !strings.HasPrefix(h, "Bearer ") {
				respondAuthErr(w)
				return
			}
			uid, tv, err := ParseTokenWithVersion(secret, strings.TrimPrefix(h, "Bearer "))
			if err != nil {
				respondAuthErr(w)
				return
			}
			id, err := uuid.Parse(uid)
			if err != nil {
				respondAuthErr(w)
				return
			}
			u, err := st.Q().GetUserByID(r.Context(), id)
			if err != nil {
				if errors.Is(err, pgx.ErrNoRows) {
					respondAuthErr(w)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(`{"error":{"code":"INTERNAL","message":"auth lookup unavailable"}}`))
				return
			}
			// 0008 token_version 校验：tv=0（迁移前签发的存量 token）仅在
			// token_version 仍为初始值 1 时放行；tv<0 或与当前版本不一致一律拒绝。
			if (tv == 0 && u.TokenVersion != 1) || (tv != 0 && tv != u.TokenVersion) {
				respondAuthErr(w)
				return
			}
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), CtxUser, u)))
		})
	}
}

func UserFrom(ctx context.Context) sqlc.User {
	return ctx.Value(CtxUser).(sqlc.User)
}

func respondAuthErr(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusUnauthorized)
	_, _ = w.Write([]byte(`{"error":{"code":"UNAUTHORIZED","message":"invalid token"}}`))
}

// RequireAdmin 平台管理员门禁（必须在 Middleware 之后挂载）。
func RequireAdmin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u := UserFrom(r.Context())
		if !u.IsAdmin {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":{"code":"FORBIDDEN","message":"admin required"}}`))
			return
		}
		next.ServeHTTP(w, r)
	})
}
