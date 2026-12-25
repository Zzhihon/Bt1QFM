package server

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"Bt1QFM/core/auth"
	"Bt1QFM/repository"

	"github.com/gorilla/mux"
)

// 查公告时数据库出错是 500，不是 404“公告不存在”：原来标记已读、更新、删除公告都把任何错误当成公告没了，
// 数据库故障时用户与运维都以为公告被删了，日志里也没有错误。这里的错误是 database/sql 对已关闭连接池的真实返回
func TestAnnouncementLookupFailureIsNotNotFound(t *testing.T) {
	closed, err := sql.Open("mysql", "user:pass@tcp(127.0.0.1:1)/none")
	if err != nil {
		t.Fatal(err)
	}
	closed.Close()
	h := NewAnnouncementHandler(&repository.AnnouncementRepository{DB: closed})

	r := httptest.NewRequest(http.MethodPut, "/api/announcements/1/read", nil)
	r = mux.SetURLVars(r.WithContext(auth.WithIdentity(r.Context(), auth.Identity{UserID: 9})), map[string]string{"id": "1"})
	w := httptest.NewRecorder()
	h.MarkAsRead(w, r)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("查公告出错应回 500，实际 %d：%s", w.Code, w.Body.String())
	}
}

// 公告接口请求体不合法时仍回 JSON {success:false, message}（前端 api/announcement.ts 显示其中的 message）：
// 格式不对是 400“请求参数错误”，超过 maxJSONBody 是 413“公告内容太长”。批次 202 统一解码时一度改成了纯文本
func TestAnnouncementBodyErrorsStayJSON(t *testing.T) {
	h := NewAnnouncementHandler(&repository.AnnouncementRepository{})
	for _, c := range []struct {
		body    string
		status  int
		message string
	}{
		{`{"title":`, http.StatusBadRequest, "请求参数错误"},
		{`{"title":"t","content":"` + strings.Repeat("x", maxJSONBody) + `"}`, http.StatusRequestEntityTooLarge, "公告内容太长"},
	} {
		r := httptest.NewRequest(http.MethodPost, "/api/announcements", strings.NewReader(c.body))
		r = r.WithContext(auth.WithIdentity(r.Context(), auth.Identity{UserID: 1})) // 用户 1 是管理员
		w := httptest.NewRecorder()
		h.CreateAnnouncement(w, r)
		var body struct {
			Success *bool  `json:"success"`
			Message string `json:"message"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || w.Code != c.status || body.Success == nil || *body.Success || body.Message != c.message {
			t.Errorf("应回 %d 与 JSON {success:false, message:%q}，实际 %d：%s", c.status, c.message, w.Code, w.Body.String())
		}
	}
}
