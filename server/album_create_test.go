package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"Bt1QFM/core/auth"
	"Bt1QFM/model"
	"Bt1QFM/repository"
)

// createdAlbums 记下 CreateAlbum 收到的专辑；其余方法来自嵌入的 nil 接口，被调用即 panic
type createdAlbums struct {
	repository.AlbumRepository
	got []model.Album
}

func (r *createdAlbums) CreateAlbum(_ context.Context, album *model.Album) (int64, error) {
	r.got = append(r.got, *album)
	return int64(len(r.got)), nil
}

// 按 AlbumsView 的请求体创建专辑：简介存成可为 NULL 的列，响应里是字符串或 null。
// 原来响应里的 description 是 {"String":…,"Valid":…}，专辑页把它显示成 "[object Object]"；
// 请求体还要先按 model.Album 解码失败一次、记一条 Error，再换第二个解码器
func TestCreateAlbumStoresDescriptionAndRespondsWithString(t *testing.T) {
	repo := &createdAlbums{}
	h := NewAPIHandler(nil, nil, repo, nil, nil)
	create := func(body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "/api/albums", strings.NewReader(body))
		r = r.WithContext(auth.WithIdentity(r.Context(), auth.Identity{UserID: 9, Username: "e2e"}))
		w := httptest.NewRecorder()
		h.CreateAlbumHandler(w, r)
		return w
	}

	for _, tc := range []struct {
		description string
		stored      model.NullString
		response    any
	}{
		{"一张专辑", model.NewNullString("一张专辑"), "一张专辑"},
		{"", model.NullString{}, nil},
	} {
		body := `{"artist":"a","name":"n","genre":"g","description":` + mustJSON(t, tc.description) + `,"releaseTime":"2026-12-24T00:00:00.000Z","coverPath":""}`
		w := create(body)
		if w.Code != http.StatusCreated {
			t.Fatalf("创建专辑应为 201，实际 %d：%s", w.Code, w.Body)
		}
		stored := repo.got[len(repo.got)-1]
		if stored.Description != tc.stored || stored.UserID != 9 || stored.ReleaseTime.Year() != 2026 {
			t.Fatalf("存入的专辑 %+v，简介应为 %+v、用户 9、发行于 2026 年", stored, tc.stored)
		}
		var resp map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil || resp["description"] != tc.response {
			t.Fatalf("响应的 description 应为 %#v，实际 %#v（%v）", tc.response, resp["description"], err)
		}
	}

	if w := create(`{"name":"n","releaseTime":"2026-12-24"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("发行时间不是 RFC 3339 时应为 400，实际 %d", w.Code)
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
