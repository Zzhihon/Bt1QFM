package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"Bt1QFM/core/auth"
	"Bt1QFM/internal/testmysql"
	"Bt1QFM/internal/testrepo"
	"Bt1QFM/repository"
)

// 按字符计（VARCHAR(n) 的 n 是字符数）：100 个汉字是 300 字节，仍在用户名的列宽之内
func TestTooLongFieldCountsCharacters(t *testing.T) {
	if problem := tooLongField(userField{"username", strings.Repeat("周", maxUsernameLength), maxUsernameLength}); problem != "" {
		t.Errorf("%d 个汉字不应超长：%s", maxUsernameLength, problem)
	}
	got := tooLongField(
		userField{"username", "ok", maxUsernameLength},
		userField{"phone", strings.Repeat("1", maxPhoneLength+1), maxPhoneLength},
	)
	if want := "phone is too long (at most 20 characters)"; got != want {
		t.Errorf("tooLongField = %q，应为 %q", got, want)
	}
}

// 三个写 users 表的接口在字段超长时回 400，不调用仓库（testrepo.Users 的写方法被调用即 panic）
func TestTooLongUserFieldsAreRejectedBeforeSaving(t *testing.T) {
	users := testrepo.NewUsers()
	authH := NewAuthHandler(users, auth.NewTokens("test-secret"))
	userH := NewUserHandler(users)
	for _, c := range []struct {
		name    string
		handler http.HandlerFunc
		body    string
		field   string
	}{
		{"注册", authH.RegisterHandler, `{"username":"` + strings.Repeat("u", maxUsernameLength+1) + `","email":"a@example.com","password":"pw"}`, "username"},
		{"改资料", userH.UpdateUserProfileHandler, `{"username":"a","email":"a@example.com","neteaseUID":"` + strings.Repeat("9", maxNeteaseUIDLength+1) + `"}`, "neteaseUID"},
		{"绑定网易云", userH.UpdateNeteaseInfoHandler, `{"neteaseUsername":"` + strings.Repeat("网", maxNeteaseUsernameLength+1) + `","neteaseUID":"1"}`, "neteaseUsername"},
	} {
		r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(c.body))
		r = r.WithContext(auth.WithIdentity(r.Context(), auth.Identity{UserID: 1}))
		w := httptest.NewRecorder()
		c.handler(w, r)
		if w.Code != http.StatusBadRequest || !strings.HasPrefix(w.Body.String(), c.field+" is too long") {
			t.Errorf("%s：%s 超长应回 400 并指明字段，实际 %d：%s", c.name, c.field, w.Code, w.Body.String())
		}
	}
}

// 注册、改资料、绑定网易云：每个字段写到列宽为止照常保存（多字节字符按字符计），多一个字符回 400 并指明字段。
// 原来超长的值直接交给 MySQL，严格模式下报 Error 1406，接口回 500。
// 在真实的 users 表上跑：列宽比这里的上限窄时，写到上限的那一步就会失败
func TestUserFieldsUpToColumnWidthAreSavedLongerAreRejected(t *testing.T) {
	conn := testmysql.Use(t)
	users := repository.NewMySQLUserRepository(conn)
	authH := NewAuthHandler(users, auth.NewTokens("test-secret"))
	userH := NewUserHandler(users)

	call := func(handler http.HandlerFunc, method string, userID int64, body map[string]string) (int, string) {
		t.Helper()
		data, _ := json.Marshal(body)
		r := httptest.NewRequest(method, "/", strings.NewReader(string(data)))
		if userID != 0 {
			r = r.WithContext(auth.WithIdentity(r.Context(), auth.Identity{UserID: userID}))
		}
		w := httptest.NewRecorder()
		handler(w, r)
		return w.Code, strings.TrimSpace(w.Body.String())
	}
	email := func(length int) string { return strings.Repeat("e", length-len("@example.com")) + "@example.com" }

	register := map[string]string{
		"username": strings.Repeat("周", maxUsernameLength),
		"email":    email(maxEmailLength),
		"password": "pw",
		"phone":    strings.Repeat("1", maxPhoneLength),
	}
	if code, body := call(authH.RegisterHandler, http.MethodPost, 0, register); code != http.StatusOK {
		t.Fatalf("每个字段都写到列宽的注册应成功，实际 %d：%s", code, body)
	}
	created, err := users.GetUserByUsername(register["username"])
	if err != nil || created == nil || created.Email != register["email"] || created.Phone.String != register["phone"] {
		t.Fatalf("注册的用户应原样保存，实际 %+v（%v）", created, err)
	}
	for field, value := range map[string]string{
		"username": strings.Repeat("周", maxUsernameLength+1),
		"email":    email(maxEmailLength + 1),
		"phone":    strings.Repeat("1", maxPhoneLength+1),
	} {
		body := map[string]string{"username": "other", "email": "other@example.com", "password": "pw", field: value}
		if code, msg := call(authH.RegisterHandler, http.MethodPost, 0, body); code != http.StatusBadRequest || !strings.HasPrefix(msg, field+" is too long") {
			t.Errorf("注册时 %s 超长应回 400 并指明字段，实际 %d：%s", field, code, msg)
		}
	}

	profile := map[string]string{
		"username":        register["username"],
		"email":           register["email"],
		"phone":           register["phone"],
		"neteaseUsername": strings.Repeat("网", maxNeteaseUsernameLength),
		"neteaseUID":      strings.Repeat("9", maxNeteaseUIDLength),
	}
	if code, body := call(userH.UpdateUserProfileHandler, http.MethodPut, created.ID, profile); code != http.StatusOK {
		t.Fatalf("每个字段都写到列宽的改资料应成功，实际 %d：%s", code, body)
	}
	saved, err := users.GetUserByID(created.ID)
	if err != nil || saved.NeteaseUsername.String != profile["neteaseUsername"] || saved.NeteaseUID.String != profile["neteaseUID"] {
		t.Fatalf("改的资料应原样保存，实际 %+v（%v）", saved, err)
	}
	for field, max := range map[string]int{"neteaseUsername": maxNeteaseUsernameLength, "neteaseUID": maxNeteaseUIDLength} {
		tooLong := map[string]string{}
		for k, v := range profile {
			tooLong[k] = v
		}
		tooLong[field] = strings.Repeat("9", max+1)
		if code, msg := call(userH.UpdateUserProfileHandler, http.MethodPut, created.ID, tooLong); code != http.StatusBadRequest || !strings.HasPrefix(msg, field+" is too long") {
			t.Errorf("改资料时 %s 超长应回 400 并指明字段，实际 %d：%s", field, code, msg)
		}
		binding := map[string]string{"neteaseUsername": "n", "neteaseUID": "1", field: strings.Repeat("9", max+1)}
		if code, msg := call(userH.UpdateNeteaseInfoHandler, http.MethodPost, created.ID, binding); code != http.StatusBadRequest || !strings.HasPrefix(msg, field+" is too long") {
			t.Errorf("绑定网易云时 %s 超长应回 400 并指明字段，实际 %d：%s", field, code, msg)
		}
	}
}
