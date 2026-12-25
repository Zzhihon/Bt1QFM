package server

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

// 兜底路由：OPTIONS 预检落到它上面，经过 CORS 中间件拿到 200；其余没有路由接的请求回 404。
// 原来兜底的是按相对路径 web/ui 找文件的文件服务：本地开发时带目录列表暴露源码目录
func TestFallbackAnswersPreflightAndServesNoFiles(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "web", "ui", "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "web", "ui", "src", "main.tsx"), []byte("source"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)

	router := newRouter()
	router.HandleFunc("/api/tracks", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTeapot)
	}).Methods(http.MethodGet)
	addFallback(router)

	serve := func(method, path string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(method, path, nil))
		return rec
	}

	if rec := serve(http.MethodOptions, "/api/tracks"); rec.Code != http.StatusOK || rec.Header().Get("Access-Control-Allow-Origin") != "*" {
		t.Errorf("预检 /api/tracks：状态码 %d、Allow-Origin %q，应为 200 与 *", rec.Code, rec.Header().Get("Access-Control-Allow-Origin"))
	}
	if rec := serve(http.MethodGet, "/api/tracks"); rec.Code != http.StatusTeapot || rec.Header().Get("Access-Control-Allow-Origin") != "*" {
		t.Errorf("GET /api/tracks：状态码 %d，应交给注册的路由（418）并带 CORS 头", rec.Code)
	}
	for _, path := range []string{"/", "/src/", "/src/main.tsx"} {
		if rec := serve(http.MethodGet, path); rec.Code != http.StatusNotFound {
			t.Errorf("GET %s：状态码 %d，应为 404，不发出工作目录下 web/ui 里的文件：%q", path, rec.Code, rec.Body.String())
		}
	}
}
