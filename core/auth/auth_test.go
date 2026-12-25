package auth

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"golang.org/x/crypto/bcrypt"
)

func TestIssueParseRoundTrip(t *testing.T) {
	tokens := NewTokens("test-secret")
	want := Identity{UserID: 42}

	token, err := tokens.Issue(42, "alice")
	if err != nil {
		t.Fatal(err)
	}
	got, err := tokens.Parse(token)
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("Parse() = %+v, want %+v", got, want)
	}
}

// 线上已签发的 token 由旧代码（同样的 claims 字段名、legacy 密钥）生成。
// 未配置 JWT_SECRET 时必须继续认它们，否则发布即全员掉线。
func TestLegacyTokenStillAcceptedWithoutConfiguredSecret(t *testing.T) {
	legacy := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"user_id":  7,
		"username": "bob",
		"exp":      time.Now().Add(time.Hour).Unix(),
		"iat":      time.Now().Unix(),
	})
	token, err := legacy.SignedString([]byte("your-secret-key"))
	if err != nil {
		t.Fatal(err)
	}

	got, err := NewTokens("").Parse(token)
	if err != nil {
		t.Fatalf("legacy token rejected: %v", err)
	}
	if got != (Identity{UserID: 7}) {
		t.Fatalf("got %+v", got)
	}

	if _, err := NewTokens("rotated").Parse(token); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("token signed with old secret must be rejected after rotation, err=%v", err)
	}
}

func TestClaimFieldNamesAreStable(t *testing.T) {
	token, err := NewTokens("s").Issue(1, "root")
	if err != nil {
		t.Fatal(err)
	}
	payload, err := base64.RawURLEncoding.DecodeString(strings.Split(token, ".")[1])
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]interface{}
	if err := json.Unmarshal(payload, &fields); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"user_id", "username", "exp", "iat"} {
		if _, ok := fields[key]; !ok {
			t.Errorf("claim %q missing from %s", key, payload)
		}
	}
}

func TestParseRejectsBadTokens(t *testing.T) {
	tokens := NewTokens("s")
	expired := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"user_id": 1, "username": "x", "exp": time.Now().Add(-time.Minute).Unix(),
	})
	expiredToken, _ := expired.SignedString([]byte("s"))
	good, _ := tokens.Issue(1, "x")

	cases := map[string]string{
		"empty":    "",
		"garbage":  "not-a-jwt",
		"expired":  expiredToken,
		"tampered": good[:len(good)-2] + "xx",
		"alg none": "eyJhbGciOiJub25lIiwidHlwIjoiSldUIn0.eyJ1c2VyX2lkIjoxfQ.",
	}
	for name, token := range cases {
		if _, err := tokens.Parse(token); !errors.Is(err, ErrInvalidToken) {
			t.Errorf("%s: want ErrInvalidToken, got %v", name, err)
		}
	}
}

func TestPasswordHash(t *testing.T) {
	hash, err := HashPassword("pw")
	if err != nil {
		t.Fatal(err)
	}
	if !VerifyPassword("pw", hash) || VerifyPassword("other", hash) {
		t.Fatal("VerifyPassword mismatch")
	}
}

// 用户不存在（hash 为空）时比对的哈希与真实用户的代价相同，结果总是不相符
func TestAbsentUserHashCostsTheSame(t *testing.T) {
	if cost, err := bcrypt.Cost([]byte(absentUserHash)); err != nil || cost != bcrypt.DefaultCost {
		t.Fatalf("absentUserHash 的代价应为 %d，实际 %d（%v）", bcrypt.DefaultCost, cost, err)
	}
	for _, password := range []string{"", "absent-user", "pw"} {
		if VerifyPassword(password, "") {
			t.Errorf("hash 为空时 %q 不应相符", password)
		}
	}
}

func TestIsAdminRule(t *testing.T) {
	if !(Identity{UserID: 1}).IsAdmin() || (Identity{UserID: 2}).IsAdmin() {
		t.Fatal("admin rule changed: only user 1 is admin")
	}
}
