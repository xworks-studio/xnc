package auth

import (
	"errors"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// tokenClaims 在标准 RegisteredClaims 上增加 tv（token_version），支持改密/
// 管理员踢下线时立即吊销存量 JWT。
type tokenClaims struct {
	jwt.RegisteredClaims
	TokenVersion int64 `json:"tv,omitempty"`
}

func MakeToken(secret []byte, userID string, ttl time.Duration) (string, error) {
	return MakeTokenWithVersion(secret, userID, 1, ttl)
}

func MakeTokenWithVersion(secret []byte, userID string, tokenVersion int64, ttl time.Duration) (string, error) {
	claims := tokenClaims{
		RegisteredClaims: jwt.RegisteredClaims{
			Subject:   userID,
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(ttl)),
			IssuedAt:  jwt.NewNumericDate(time.Now()),
		},
		TokenVersion: tokenVersion,
	}
	return jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString(secret)
}

func ParseToken(secret []byte, tok string) (string, error) {
	uid, _, err := ParseTokenWithVersion(secret, tok)
	return uid, err
}

func ParseTokenWithVersion(secret []byte, tok string) (string, int64, error) {
	c := tokenClaims{}
	_, err := jwt.ParseWithClaims(tok, &c, func(t *jwt.Token) (any, error) {
		if t.Method != jwt.SigningMethodHS256 {
			return nil, errors.New("unexpected signing method")
		}
		return secret, nil
	})
	if err != nil {
		return "", 0, err
	}
	if c.Subject == "" {
		return "", 0, errors.New("empty subject")
	}
	return c.Subject, c.TokenVersion, nil
}
