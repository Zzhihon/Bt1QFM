package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"Bt1QFM/core/auth"
	"Bt1QFM/internal/testmysql"
	"Bt1QFM/model"
	"Bt1QFM/repository"
)

// 注册、登录、GET /api/user/profile 返回同一个形状的用户。原来三处各拼一份：
// 注册没有 createdAt（顶栏的注册时间显示 N/A），登录把网易云信息写成 null，资料接口省略 NULL 的列
func TestRegisterLoginAndProfileReturnTheSameUser(t *testing.T) {
	conn := testmysql.Use(t)
	users := repository.NewMySQLUserRepository(conn)
	authH := NewAuthHandler(users, auth.NewTokens("test-secret"))
	userH := NewUserHandler(users)

	post := func(handler http.HandlerFunc, body string) map[string]any {
		t.Helper()
		w := httptest.NewRecorder()
		handler(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body)))
		if w.Code != http.StatusOK {
			t.Fatalf("回 %d：%s", w.Code, w.Body.String())
		}
		var resp struct {
			Token string         `json:"token"`
			User  map[string]any `json:"user"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil || resp.Token == "" {
			t.Fatalf("响应 %s 解析失败或没有 token：%v", w.Body.String(), err)
		}
		return resp.User
	}

	registered := post(authH.RegisterHandler, `{"username":"alice","email":"alice@example.com","password":"pw"}`)
	if registered["createdAt"] == nil || registered["phone"] != nil {
		t.Fatalf("注册返回的用户应带 createdAt、未填的 phone 为 null，实际 %v", registered)
	}
	id := int64(registered["id"].(float64))

	// 绑定网易云之后，登录与资料接口都应带上它
	if err := users.UpdateNeteaseInfo(id, "alice163", "42"); err != nil {
		t.Fatal(err)
	}
	loggedIn := post(authH.LoginHandler, `{"username":"alice","password":"pw"}`)

	r := httptest.NewRequest(http.MethodGet, "/api/user/profile", nil)
	r = r.WithContext(auth.WithIdentity(r.Context(), auth.Identity{UserID: id, Username: "alice"}))
	w := httptest.NewRecorder()
	userH.GetUserProfileHandler(w, r)
	var profile struct {
		Data map[string]any `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &profile); err != nil {
		t.Fatalf("资料响应 %s 解析失败：%v", w.Body.String(), err)
	}

	if loggedIn["neteaseUID"] != "42" || loggedIn["preferences"] != nil {
		t.Fatalf("登录返回的用户应带网易云 UID、未设置的 preferences 为 null，实际 %v", loggedIn)
	}
	if !reflect.DeepEqual(loggedIn, profile.Data) {
		t.Fatalf("登录与资料接口的用户不同：\n登录 %v\n资料 %v", loggedIn, profile.Data)
	}
	// 注册时还没绑定网易云，其余字段应与之后读到的一致
	delete(loggedIn, "neteaseUsername")
	delete(loggedIn, "neteaseUID")
	delete(loggedIn, "updatedAt")
	delete(registered, "neteaseUsername")
	delete(registered, "neteaseUID")
	delete(registered, "updatedAt")
	if !reflect.DeepEqual(registered, loggedIn) {
		t.Fatalf("注册与登录的用户字段不同：\n注册 %v\n登录 %v", registered, loggedIn)
	}
}

// PUT /api/user/profile：改成别人的用户名回 409（原来 500，前端提示“请检查网络连接”），什么都不写；
// 正常时一条语句写完五个字段，空串的手机号写成 NULL；用户名或邮箱为空回 400（原来照样写进库）
func TestProfileUpdate(t *testing.T) {
	conn := testmysql.Use(t)
	users := repository.NewMySQLUserRepository(conn)
	h := NewUserHandler(users)
	for _, name := range []string{"alice", "bob"} {
		if _, err := users.CreateUser(&model.User{Username: name, Email: name + "@example.com", PasswordHash: "x", Phone: model.NewNullString("123")}); err != nil {
			t.Fatal(err)
		}
	}
	bob, err := users.GetUserByUsername("bob")
	if err != nil || bob == nil {
		t.Fatalf("查不到 bob：%v", err)
	}
	put := func(body string) int {
		r := httptest.NewRequest(http.MethodPut, "/api/user/profile", strings.NewReader(body))
		r = r.WithContext(auth.WithIdentity(r.Context(), auth.Identity{UserID: bob.ID, Username: "bob"}))
		w := httptest.NewRecorder()
		h.UpdateUserProfileHandler(w, r)
		return w.Code
	}
	stored := func() *model.User {
		u, err := users.GetUserByID(bob.ID)
		if err != nil {
			t.Fatal(err)
		}
		return u
	}

	if code := put(`{"username":"alice","email":"bob@example.com","neteaseUID":"7"}`); code != http.StatusConflict {
		t.Fatalf("改成 alice 应回 409，实际 %d", code)
	}
	if u := stored(); u.Username != "bob" || u.NeteaseUID.Valid || u.Phone.String != "123" {
		t.Fatalf("冲突时不应写入任何字段，实际 %+v", u)
	}
	if code := put(`{"username":"","email":"bob@example.com"}`); code != http.StatusBadRequest {
		t.Fatalf("空用户名应回 400，实际 %d", code)
	}

	if code := put(`{"username":"bobby","email":"bobby@example.com","phone":"","neteaseUsername":"b163","neteaseUID":"7"}`); code != http.StatusOK {
		t.Fatalf("正常更新应回 200，实际 %d", code)
	}
	if u := stored(); u.Username != "bobby" || u.Email != "bobby@example.com" || u.Phone.Valid || u.NeteaseUsername.String != "b163" || u.NeteaseUID.String != "7" {
		t.Fatalf("五个字段都应写入、手机号为 NULL，实际 %+v", u)
	}
}
