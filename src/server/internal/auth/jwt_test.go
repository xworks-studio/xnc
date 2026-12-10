package auth

import (
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTokenRoundtrip(t *testing.T) {
	secret := []byte("0123456789abcdef0123456789abcdef")
	tok, err := MakeToken(secret, "user-1", time.Hour)
	require.NoError(t, err)
	uid, tv, err := ParseTokenWithVersion(secret, tok)
	require.NoError(t, err)
	assert.Equal(t, "user-1", uid)
	assert.Equal(t, int64(1), tv)

	tokV3, err := MakeTokenWithVersion(secret, "user-1", 3, time.Hour)
	require.NoError(t, err)
	uid, tv, err = ParseTokenWithVersion(secret, tokV3)
	require.NoError(t, err)
	assert.Equal(t, "user-1", uid)
	assert.Equal(t, int64(3), tv)

	// 兼容 0008 迁移前签发的无 tv 旧 token（解析为 tv=0）。
	legacy, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.RegisteredClaims{
		Subject:   "user-legacy",
		ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)),
	}).SignedString(secret)
	require.NoError(t, err)
	uid, tv, err = ParseTokenWithVersion(secret, legacy)
	require.NoError(t, err)
	assert.Equal(t, "user-legacy", uid)
	assert.Equal(t, int64(0), tv)

	_, err = ParseToken([]byte("another-secret-another-secret-xx"), tok)
	assert.Error(t, err)

	expired, err := MakeToken(secret, "user-1", -time.Minute)
	require.NoError(t, err)
	_, err = ParseToken(secret, expired)
	assert.Error(t, err)
}
