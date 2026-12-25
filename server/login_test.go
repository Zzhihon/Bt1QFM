package server

import (
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"Bt1QFM/core/auth"
	"Bt1QFM/internal/testrepo"
	"Bt1QFM/model"
	"Bt1QFM/repository"
)

// 登录框里填的带 @ 时先按邮箱找，找不到再按用户名找：注册不限制用户名里的字符，
// 原来带 @ 的一律只按邮箱查，用户名是 dj@night 的用户永远登录不了。
// 有人的邮箱恰好等于别人的用户名时（注册与改资料现在挡住这种情况，见 identityTaken）以邮箱为准：
// 用另一位的密码也登不进另一位的账号。批次 178 曾改成谁的密码对上就是谁，攻击者能借此让受害人登进攻击者的账号
func TestLoginAcceptsUsernameContainingAt(t *testing.T) {
	hash, err := auth.HashPassword("pw")
	if err != nil {
		t.Fatal(err)
	}
	hash3, err := auth.HashPassword("pw3")
	if err != nil {
		t.Fatal(err)
	}
	users := testrepo.NewUsers()
	users.Put(model.User{ID: 1, Username: "dj@night", Email: "dj@example.com", PasswordHash: hash})
	users.Put(model.User{ID: 2, Username: "carol", Email: "carol@example.com", PasswordHash: hash})
	users.Put(model.User{ID: 3, Username: "carol@example.com", Email: "other@example.com", PasswordHash: hash3})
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
		{"dj@night", "pw", http.StatusOK, 1},                     // 用户名带 @
		{"dj@example.com", "pw", http.StatusOK, 1},               // 邮箱
		{"carol", "pw", http.StatusOK, 2},                        // 用户名
		{"carol@example.com", "pw", http.StatusOK, 2},            // 既是 2 的邮箱又是 3 的用户名：按邮箱
		{"carol@example.com", "pw3", http.StatusUnauthorized, 0}, // 3 的密码也不行：不落到用户名
		{"other@example.com", "pw3", http.StatusOK, 3},           // 3 用自己的邮箱登录
		{"dj@night", "wrong", http.StatusUnauthorized, 0},
		{"nobody@nowhere", "pw", http.StatusUnauthorized, 0},
	} {
		if status, id := login(c.name, c.password); status != c.status || id != c.userID {
			t.Errorf("用 %s 登录：%d、用户 %d，want %d、用户 %d", c.name, status, id, c.status, c.userID)
		}
	}
}

// profileUpdates 记下改资料写进仓库的内容；读用户用 testrepo.Users
type profileUpdates struct {
	*testrepo.Users
	updated []repository.ProfileUpdate
}

func (p *profileUpdates) UpdateUserProfile(_ int64, update repository.ProfileUpdate) error {
	p.updated = append(p.updated, update)
	return nil
}

// 注册与改资料挡住“同一个登录名对应两个账号”：用户名等于别人的邮箱、邮箱等于别人的用户名都回 409，不写库
// （testrepo.Users 的 CreateUser 被调用即 panic）。改资料只查改了的那一项：此前已经撞上的老用户只改手机号照常保存。
// 超过 72 字节的密码回 400：bcrypt 拒绝它，原来回 500。
// 首尾带空白的用户名、邮箱回 400：登录按原样找人，" carol@example.com" 这样的用户名按邮箱查不到、会落到它上面。
// 把用户名改成自己的邮箱照常保存：撞上的只是自己
func TestRegisterAndProfileRejectLoginNameOfAnotherUser(t *testing.T) {
	users := &profileUpdates{Users: testrepo.NewUsers()}
	users.Put(model.User{ID: 2, Username: "carol", Email: "carol@example.com"})
	users.Put(model.User{ID: 3, Username: "carol@example.com", Email: "other@example.com"}) // 改动前留下的
	users.Put(model.User{ID: 4, Username: "dave", Email: "dave@example.com"})
	authH := NewAuthHandler(users, auth.NewTokens("test-secret"))
	userH := NewUserHandler(users)
	call := func(handler http.HandlerFunc, userID int64, body string) int {
		r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
		r = r.WithContext(auth.WithIdentity(r.Context(), auth.Identity{UserID: userID}))
		w := httptest.NewRecorder()
		handler(w, r)
		return w.Code
	}

	for _, c := range []struct {
		name    string
		handler http.HandlerFunc
		userID  int64
		body    string
		status  int
	}{
		{"注册：用户名是别人的邮箱", authH.RegisterHandler, 0, `{"username":"carol@example.com","email":"x@example.com","password":"pw"}`, http.StatusConflict},
		{"注册：邮箱是别人的用户名", authH.RegisterHandler, 0, `{"username":"x","email":"carol@example.com","password":"pw"}`, http.StatusConflict},
		{"注册：密码超过 72 字节", authH.RegisterHandler, 0, `{"username":"x","email":"x@example.com","password":"` + strings.Repeat("p", 73) + `"}`, http.StatusBadRequest},
		{"改资料：用户名改成别人的邮箱", userH.UpdateUserProfileHandler, 2, `{"username":"other@example.com","email":"carol@example.com"}`, http.StatusConflict},
		{"改资料：老用户只改手机号", userH.UpdateUserProfileHandler, 3, `{"username":"carol@example.com","email":"other@example.com","phone":"123"}`, http.StatusOK},
		{"注册：用户名前面带空格", authH.RegisterHandler, 0, `{"username":" carol@example.com","email":"x@example.com","password":"pw"}`, http.StatusBadRequest},
		{"注册：邮箱后面带空格", authH.RegisterHandler, 0, `{"username":"x","email":"x@example.com ","password":"pw"}`, http.StatusBadRequest},
		{"改资料：用户名改成带空格的", userH.UpdateUserProfileHandler, 2, `{"username":"carol ","email":"carol@example.com"}`, http.StatusBadRequest},
		{"改资料：用户名改成自己的邮箱", userH.UpdateUserProfileHandler, 4, `{"username":"dave@example.com","email":"dave@example.com"}`, http.StatusOK},
	} {
		if status := call(c.handler, c.userID, c.body); status != c.status {
			t.Errorf("%s：回 %d，want %d", c.name, status, c.status)
		}
	}
	if len(users.updated) != 2 || users.updated[0].Phone != "123" || users.updated[1].Username != "dave@example.com" {
		t.Errorf("只有老用户改手机号、用户名改成自己的邮箱这两次应写库，实际 %+v", users.updated)
	}
}

// 不存在的用户与存在的用户输错密码一样慢：原来不存在时跳过 bcrypt，响应快上千倍，凭耗时就能判断账号在不在（T-SEC-21）。
// 各取三次里最快的一次比较，机器忙时两边一起变慢
func TestLoginTakesAsLongWhetherOrNotTheUserExists(t *testing.T) {
	hash, err := auth.HashPassword("pw")
	if err != nil {
		t.Fatal(err)
	}
	users := testrepo.NewUsers()
	users.Put(model.User{ID: 1, Username: "dj", Email: "dj@example.com", PasswordHash: hash})
	h := NewAuthHandler(users, auth.NewTokens("test-secret"))

	fastest := func(name string) time.Duration {
		best := time.Duration(math.MaxInt64)
		for range 3 {
			body := `{"username":"` + name + `","password":"wrong"}`
			w := httptest.NewRecorder()
			start := time.Now()
			h.LoginHandler(w, httptest.NewRequest(http.MethodPost, "/api/auth/login", strings.NewReader(body)))
			best = min(best, time.Since(start))
			if w.Code != http.StatusUnauthorized {
				t.Fatalf("%s 输错密码应回 401，实际 %d", name, w.Code)
			}
		}
		return best
	}
	known := fastest("dj")
	for _, name := range []string{"nobody", "nobody@example.com"} {
		if unknown := fastest(name); unknown < known/4 {
			t.Errorf("不存在的 %s 登录耗时 %v，存在的用户输错密码 %v：凭耗时能判断账号在不在", name, unknown, known)
		}
	}
}
