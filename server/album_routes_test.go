package server

import (
	"bytes"
	"context"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"

	"Bt1QFM/core/auth"
	"Bt1QFM/model"

	"github.com/gorilla/mux"
)

// 专辑接口经与 server.go 相同的路由与认证中间件访问；专辑数据用内存替身（本机没有可用的 MySQL）

type memoryAlbumRepo struct {
	mu     sync.Mutex
	albums map[int64]*model.Album
	tracks map[int64][]int64 // 专辑 ID → 曲目 ID
}

func (m *memoryAlbumRepo) CreateAlbum(_ context.Context, album *model.Album) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	album.ID = int64(len(m.albums) + 100)
	m.albums[album.ID] = album
	return album.ID, nil
}

func (m *memoryAlbumRepo) GetAlbumByID(_ context.Context, id int64) (*model.Album, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.albums[id], nil
}

func (m *memoryAlbumRepo) GetAlbumsByUserID(_ context.Context, userID int64) ([]*model.Album, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []*model.Album
	for _, a := range m.albums {
		if a.UserID == userID {
			out = append(out, a)
		}
	}
	return out, nil
}

func (m *memoryAlbumRepo) DeleteAlbum(_ context.Context, id int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.albums, id)
	return nil
}

func (m *memoryAlbumRepo) RemoveTrackFromAlbum(_ context.Context, albumID, trackID int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.tracks[albumID] = slices.DeleteFunc(m.tracks[albumID], func(id int64) bool { return id == trackID })
	return nil
}

func (m *memoryAlbumRepo) GetAlbumTracks(_ context.Context, albumID int64) ([]*model.Track, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []*model.Track
	for _, id := range m.tracks[albumID] {
		out = append(out, &model.Track{ID: id, CoverArtPath: "/covers/t.jpg"})
	}
	return out, nil
}

func (m *memoryAlbumRepo) AddTracksToAlbum(_ context.Context, albumID int64, trackIDs []int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.tracks[albumID] = append(m.tracks[albumID], trackIDs...)
	return nil
}

func (m *memoryAlbumRepo) state(albumID int64) (exists bool, tracks []int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, exists = m.albums[albumID]
	return exists, slices.Clone(m.tracks[albumID])
}

// 按 ID 访问专辑的接口只对专辑的主人开放：别人查看、看曲目、移除曲目、删除、往里上传都是 404，数据不变；
// 主人照常可以。前端没有调用方的专辑接口已删除，不再路由到专辑的处理函数
func TestAlbumRoutesOnlyServeTheOwner(t *testing.T) {
	const ownerID, intruderID, albumID, trackID = 1, 2, 10, 5
	repo := &memoryAlbumRepo{
		albums: map[int64]*model.Album{albumID: {ID: albumID, UserID: ownerID, Name: "mine"}},
		tracks: map[int64][]int64{albumID: {trackID}},
	}
	tokens := auth.NewTokens("test-secret")
	tokenOf := func(userID int64) string {
		token, err := tokens.Issue(auth.Identity{UserID: userID, Username: "u"})
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	owner, intruder := tokenOf(ownerID), tokenOf(intruderID)

	// 与 server.go 一样，最后是兜底的 PathPrefix("/")
	router := mux.NewRouter()
	RegisterAlbumRoutes(router, &APIHandler{albumRepo: repo}, authenticator{tokens: tokens}.Require)
	router.PathPrefix("/").Handler(http.NotFoundHandler())

	do := func(token, method, path string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, nil)
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		return w
	}
	upload := func(token string) *httptest.ResponseRecorder {
		var body bytes.Buffer
		form := multipart.NewWriter(&body)
		form.WriteField("albumId", "10")
		form.Close()
		r := httptest.NewRequest(http.MethodPost, "/api/albums/upload-tracks", &body)
		r.Header.Set("Content-Type", form.FormDataContentType())
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		return w
	}

	for _, req := range [][2]string{
		{http.MethodGet, "/api/albums/10"},
		{http.MethodGet, "/api/albums/10/tracks"},
		{http.MethodDelete, "/api/albums/10/tracks/5"},
		{http.MethodDelete, "/api/albums/10"},
	} {
		if w := do(intruder, req[0], req[1]); w.Code != http.StatusNotFound {
			t.Fatalf("别人的 %s %s 应为 404，实际 %d：%s", req[0], req[1], w.Code, w.Body.String())
		}
	}
	if w := upload(intruder); w.Code != http.StatusNotFound {
		t.Fatalf("往别人的专辑上传应为 404，实际 %d：%s", w.Code, w.Body.String())
	}
	if exists, tracks := repo.state(albumID); !exists || !slices.Equal(tracks, []int64{trackID}) {
		t.Fatalf("别人的请求不应改动专辑：存在 %v，曲目 %v", exists, tracks)
	}

	for _, req := range [][2]string{
		{http.MethodPut, "/api/albums/10"},
		{http.MethodPost, "/api/albums/10/tracks"},
		{http.MethodPut, "/api/albums/10/tracks/5/position"},
	} {
		if w := do(owner, req[0], req[1]); w.Code != http.StatusNotFound {
			t.Fatalf("已删除的接口 %s %s 应落到兜底路由（404），实际 %d：%s", req[0], req[1], w.Code, w.Body.String())
		}
	}

	if w := do(owner, http.MethodGet, "/api/albums/10"); w.Code != http.StatusOK || !bytes.Contains(w.Body.Bytes(), []byte(`"name":"mine"`)) {
		t.Fatalf("主人查看专辑应为 200，实际 %d：%s", w.Code, w.Body.String())
	}
	if w := do(owner, http.MethodGet, "/api/albums/10/tracks"); w.Code != http.StatusOK || !bytes.Contains(w.Body.Bytes(), []byte(`"id":5`)) {
		t.Fatalf("主人查看曲目应为 200 并含曲目 5，实际 %d：%s", w.Code, w.Body.String())
	}
	if w := upload(owner); w.Code != http.StatusBadRequest || !bytes.Contains(w.Body.Bytes(), []byte("No files")) {
		t.Fatalf("主人上传（没带文件）应通过归属检查、因没有文件返回 400，实际 %d：%s", w.Code, w.Body.String())
	}
	if w := do(owner, http.MethodDelete, "/api/albums/10/tracks/5"); w.Code != http.StatusNoContent {
		t.Fatalf("主人移除曲目应为 204，实际 %d：%s", w.Code, w.Body.String())
	}
	if w := do(owner, http.MethodDelete, "/api/albums/10"); w.Code != http.StatusNoContent {
		t.Fatalf("主人删除专辑应为 204，实际 %d：%s", w.Code, w.Body.String())
	}
	if exists, tracks := repo.state(albumID); exists || len(tracks) != 0 {
		t.Fatalf("主人删除后专辑与曲目应已不在：存在 %v，曲目 %v", exists, tracks)
	}
}
