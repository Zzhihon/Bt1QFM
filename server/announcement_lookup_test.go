package server

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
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
