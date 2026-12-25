// Package auth 负责密码哈希与登录态（JWT）的签发和校验。
//
// 这是全系统唯一的身份来源：HTTP 中间件和 WebSocket 握手都通过 Tokens.Parse
// 得到 Identity，再用 WithIdentity 放进 context。
package auth

import (
	"errors"
	"fmt"
	"time"

	"Bt1QFM/logger"

	"github.com/golang-jwt/jwt/v5"
	"golang.org/x/crypto/bcrypt"
)

// tokenTTL 是登录态有效期。
const tokenTTL = 7 * 24 * time.Hour

// legacyInsecureSecret 是历史上硬编码在公开仓库里的签名密钥。
// 只在未配置 JWT_SECRET 时为兼容已签发的 token 而保留，见 TASKS.md T-SEC-D1。
const legacyInsecureSecret = "your-secret-key"

// ErrPasswordTooLong 是 HashPassword 拒绝超过 72 字节的密码时返回的错误（bcrypt 只看前 72 字节）
var ErrPasswordTooLong = bcrypt.ErrPasswordTooLong

// HashPassword generates a bcrypt hash of the password. 超过 72 字节时返回包着 ErrPasswordTooLong 的错误
func HashPassword(password string) (string, error) {
	bytes, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return "", fmt.Errorf("failed to hash password: %w", err)
	}
	return string(bytes), nil
}

// absentUserHash 是用户不存在时拿来比对的哈希，按 bcrypt.DefaultCost 生成（auth_test 检查），与真实用户的比对一样慢。
// 明文无关紧要：比对结果总是丢弃
const absentUserHash = "$2a$10$oc1k1amdahCZHj0Qa0StGeyMojii8cfX.bvcooapE8Bh5vrR5SzZ6"

// VerifyPassword 报告 password 是否与 hash 相符。hash 为空（用户不存在）时照样比对一次同样代价的哈希，再返回 false：
// 原来用户不存在时登录接口跳过 bcrypt，响应快得多，凭耗时就能判断账号在不在（T-SEC-21）
func VerifyPassword(password, hash string) bool {
	if hash == "" {
		_ = bcrypt.CompareHashAndPassword([]byte(absentUserHash), []byte(password))
		return false
	}
	return bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)) == nil
}

// claims 的 JSON 字段名是已签发 token 的线上契约，不能改。
// username 只写不读：回滚到旧版本时，旧版本仍从令牌里取用户名显示；本版本的身份只认 user_id。
type claims struct {
	UserID   int64  `json:"user_id"`
	Username string `json:"username"`
	jwt.RegisteredClaims
}

// Tokens 签发与校验登录 token。
type Tokens struct {
	secret []byte
}

// NewTokens 用给定密钥创建 Tokens。secret 为空时退回历史默认密钥并记录错误日志：
// 这样不会让线上已登录用户全部失效，但运维必须尽快配置 JWT_SECRET。
func NewTokens(secret string) *Tokens {
	if secret == "" {
		logger.Error("JWT_SECRET 未配置：正在使用公开仓库中的默认签名密钥，任何人都能伪造登录态，请尽快配置")
		secret = legacyInsecureSecret
	}
	return &Tokens{secret: []byte(secret)}
}

// Issue 为用户签发 token。
func (t *Tokens) Issue(userID int64, username string) (string, error) {
	now := time.Now()
	c := claims{
		UserID:   userID,
		Username: username,
		RegisteredClaims: jwt.RegisteredClaims{
			ExpiresAt: jwt.NewNumericDate(now.Add(tokenTTL)),
			IssuedAt:  jwt.NewNumericDate(now),
		},
	}
	return jwt.NewWithClaims(jwt.SigningMethodHS256, c).SignedString(t.secret)
}

// ErrInvalidToken 表示 token 缺失、签名错误、过期或格式不对。
var ErrInvalidToken = errors.New("invalid token")

// Parse 校验 token 并返回其中的身份。过期由 jwt 库按 exp 校验。
func (t *Tokens) Parse(token string) (Identity, error) {
	if token == "" {
		return Identity{}, ErrInvalidToken
	}

	var c claims
	parsed, err := jwt.ParseWithClaims(token, &c, func(tk *jwt.Token) (interface{}, error) {
		if _, ok := tk.Method.(*jwt.SigningMethodHMAC); !ok {
			return nil, fmt.Errorf("unexpected signing method: %v", tk.Header["alg"])
		}
		return t.secret, nil
	})
	if err != nil || !parsed.Valid {
		return Identity{}, fmt.Errorf("%w: %v", ErrInvalidToken, err)
	}
	return Identity{UserID: c.UserID}, nil
}
