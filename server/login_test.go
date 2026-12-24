package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"Bt1QFM/core/auth"
	"Bt1QFM/internal/testrepo"
	"Bt1QFM/model"
)

// 登录框里填的带 @ 时先按邮箱找，找不到再按用户名找：注册不限制用户名里的字符，
// 原来带 @ 的一律只按邮箱查，用户名是 dj@night 的用户永远登录不了。
// 有人的邮箱恰好等于别人的用户名时，仍按邮箱登录（与原来一致）
func TestLoginAcceptsUsernameContainingAt(t *testing.T) {
	hash, err := auth.HashPassword("pw")
	if err != nil {
		t.Fatal(err)
	}
	users := testrepo.NewUsers()
	users.Put(model.User{ID: 1, Username: "dj@night", Email: "dj@example.com", PasswordHash: hash})
	users.Put(model.User{ID: 2, Username: "carol", Email: "carol@example.com", PasswordHash: hash})
	users.Put(model.User{ID: 3, Username: "carol@example.com", Email: "other@example.com", PasswordHash: hash})
	h := NewAuthHandler(users, auth.NewTokens("test-secret"))

	login := func(name, password string) (int, int64) {
		w := httptest.NewRecorder()
		body, _ := json.Marshal(map[string]string{"username": name, "password": password})
		h.LoginHandler(w, httptest.NewRequest(http.MethodPost, "/api/auth/login", strings.NewReader(string(body))))
		var resp struct {
			User struct {
				ID int64 `json:"id"`
			} `json:"user"`
		}
		json.Unmarshal(w.Body.Bytes(), &resp)
		return w.Code, resp.User.ID
	}
	for _, c := range []struct {
		name     string
		password string
		status   int
		userID   int64
	}{
		{"dj@night", "pw", http.StatusOK, 1},          // 用户名带 @
		{"dj@example.com", "pw", http.StatusOK, 1},    // 邮箱
		{"carol", "pw", http.StatusOK, 2},             // 用户名
		{"carol@example.com", "pw", http.StatusOK, 2}, // 既是 2 的邮箱又是 3 的用户名：按邮箱
		{"dj@night", "wrong", http.StatusUnauthorized, 0},
		{"nobody@nowhere", "pw", http.StatusUnauthorized, 0},
	} {
		if status, id := login(c.name, c.password); status != c.status || id != c.userID {
			t.Errorf("用 %s 登录：%d、用户 %d，want %d、用户 %d", c.name, status, id, c.status, c.userID)
		}
	}
}
