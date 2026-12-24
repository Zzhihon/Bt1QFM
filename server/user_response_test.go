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
