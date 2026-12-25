package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"Bt1QFM/cache"
	"Bt1QFM/core/auth"
	"Bt1QFM/internal/testredis"
	"Bt1QFM/model"
	"Bt1QFM/repository"
)

// tracksByID 按 ID 返回曲目（与 GetTrackByID 一样不含已删除的，那由仓库层的测试守着）；
// 其余方法来自嵌入的 nil 接口，被调用即 panic
type tracksByID struct {
	repository.TrackRepository
	tracks map[int64]*model.Track
}

func (r tracksByID) GetTrackByID(id int64) (*model.Track, error) { return r.tracks[id], nil }

// brokenTracks 的 GetTrackByID 一律出错（库挂了），并记下被调用的次数
type brokenTracks struct {
	repository.TrackRepository
	calls *int
}

func (r brokenTracks) GetTrackByID(int64) (*model.Track, error) {
	*r.calls++
	return nil, errors.New("connection refused")
}

// 只能把自己的曲目加进播放列表。别人的曲目回 404（与不存在一样，不透露它在不在）：
// 原来按 ID 就能加，GET /api/playlist 随后读回它的标题、歌手与封面
func TestAddToPlaylistAcceptsOnlyOwnActiveTracks(t *testing.T) {
	testredis.Use(t, &cache.RedisClient)
	ctx := context.Background()
	userID := time.Now().UnixNano()
	t.Cleanup(func() { cache.RedisClient.Del(ctx, cache.GetPlaylistKey(userID)) })
	h := &APIHandler{trackRepo: tracksByID{tracks: map[int64]*model.Track{
		1: {ID: 1, UserID: userID, Title: "mine", State: 1},
		2: {ID: 2, UserID: userID + 1, Title: "someone else's", State: 1},
	}}}

	add := func(trackID string) int {
		r := httptest.NewRequest(http.MethodPost, "/api/playlist", strings.NewReader(`{"trackId":`+trackID+`,"title":"x"}`))
		w := httptest.NewRecorder()
		h.AddToPlaylistHandler(ctx, userID, w, r)
		return w.Code
	}

	if code := add("1"); code != http.StatusOK {
		t.Fatalf("加自己的曲目应为 200，实际 %d", code)
	}
	for _, id := range []string{"2", "3"} {
		if code := add(id); code != http.StatusNotFound {
			t.Fatalf("曲目 %s（别人的、不存在的）应为 404，实际 %d", id, code)
		}
	}
	items, err := cache.GetPlaylist(ctx, userID)
	if err != nil || len(items) != 1 || items[0].TrackID != 1 {
		t.Fatalf("播放列表里应只有曲目 1，实际 %+v（%v）", items, err)
	}
}

// 同一首再加一次：仍回 200，added 为 false，列表里只有一份（前端据此提示“已在播放列表”，不算新加的）。
// 原来服务端不查重，收藏页的“添加全部”点两次、“+”快速双击，每首都多一份
func TestAddToPlaylistTwiceKeepsOneCopy(t *testing.T) {
	testredis.Use(t, &cache.RedisClient)
	ctx := context.Background()
	userID := time.Now().UnixNano()
	t.Cleanup(func() { cache.RedisClient.Del(ctx, cache.GetPlaylistKey(userID)) })
	h := &APIHandler{trackRepo: tracksByID{tracks: map[int64]*model.Track{1: {ID: 1, UserID: userID, Title: "mine", State: 1}}}}

	add := func() (int, any) {
		r := httptest.NewRequest(http.MethodPost, "/api/playlist", strings.NewReader(`{"trackId":1,"title":"x"}`))
		w := httptest.NewRecorder()
		h.AddToPlaylistHandler(ctx, userID, w, r)
		var body map[string]any
		json.Unmarshal(w.Body.Bytes(), &body)
		return w.Code, body["added"]
	}

	if code, added := add(); code != http.StatusOK || added != true {
		t.Fatalf("第一次加应为 200、added 为 true，实际 %d、%v", code, added)
	}
	if code, added := add(); code != http.StatusOK || added != false {
		t.Fatalf("再加一次应为 200、added 为 false，实际 %d、%v", code, added)
	}
	if items, err := cache.GetPlaylist(ctx, userID); err != nil || len(items) != 1 {
		t.Fatalf("播放列表里应只有一份曲目 1，实际 %+v（%v）", items, err)
	}
}

// 批量加入回每一首的结果，与请求的 items 一一对应：新加的、已在列表里的（包括这一批里重复的）、
// 不能加入的（别人的曲目、没有 ID）各自标明，能加的一个事务加完；items 为空或超过上限回 400
func TestAddBatchToPlaylistReportsEachTrack(t *testing.T) {
	testredis.Use(t, &cache.RedisClient)
	ctx := context.Background()
	userID := time.Now().UnixNano()
	t.Cleanup(func() { cache.RedisClient.Del(ctx, cache.GetPlaylistKey(userID)) })
	h := &APIHandler{trackRepo: tracksByID{tracks: map[int64]*model.Track{
		1: {ID: 1, UserID: userID, Title: "mine-1", State: 1},
		2: {ID: 2, UserID: userID + 1, Title: "someone else's", State: 1},
		3: {ID: 3, UserID: userID, Title: "mine-3", State: 1},
	}}}
	post := func(body string) (int, string) {
		r := httptest.NewRequest(http.MethodPost, "/api/playlist/batch", strings.NewReader(body))
		r = r.WithContext(auth.WithIdentity(r.Context(), auth.Identity{UserID: userID}))
		w := httptest.NewRecorder()
		h.AddBatchToPlaylistHandler(w, r)
		return w.Code, strings.TrimSpace(w.Body.String())
	}

	code, body := post(`{"items":[{"trackId":1,"title":"a"},{"trackId":2,"title":"b"},{"title":"no id"},{"trackId":1,"title":"a again"},{"trackId":3,"title":"c"}]}`)
	want := `{"results":[{"added":true},{"added":false,"error":"Track not found"},{"added":false,"error":"Either trackId or neteaseId must be provided"},{"added":false},{"added":true}]}`
	if code != http.StatusOK || body != want {
		t.Fatalf("批量加入应回 200 与\n%s\n实际 %d：\n%s", want, code, body)
	}
	items, err := cache.GetPlaylist(ctx, userID)
	if err != nil || len(items) != 2 || items[0].TrackID != 1 || items[1].TrackID != 3 {
		t.Fatalf("播放列表应为曲目 1、3，实际 %+v（%v）", items, err)
	}

	tooMany := `{"items":[` + strings.TrimSuffix(strings.Repeat(`{"trackId":1},`, maxPlaylistBatch+1), ",") + `]}`
	for _, body := range []string{`{"items":[]}`, tooMany} {
		if code, _ := post(body); code != http.StatusBadRequest {
			t.Errorf("items 为空或超过 %d 首应回 400，实际 %d", maxPlaylistBatch, code)
		}
	}
	// 请求体超过上限：解码到一半就停，回 413（原来整个读完，再按首数回 400）
	if code, _ := post(`{"items":[{"trackId":1,"title":"` + strings.Repeat("x", maxPlaylistBatchBody) + `"}]}`); code != http.StatusRequestEntityTooLarge {
		t.Errorf("请求体超过 %d 字节应回 413，实际 %d", maxPlaylistBatchBody, code)
	}
	// 批量加入用自己的上限：超过其他接口的 maxJSONBody、不到 maxPlaylistBatchBody 的照常处理
	if code, body := post(`{"items":[{"trackId":1,"title":"` + strings.Repeat("x", maxJSONBody) + `"}]}`); code != http.StatusOK {
		t.Errorf("请求体不到 %d 字节应照常处理，实际 %d：%s", maxPlaylistBatchBody, code, body)
	}

	// 查库出错后其余的歌不再逐首去查：每首都按同样的原因失败，库只查了一次
	calls := 0
	h.trackRepo = brokenTracks{calls: &calls}
	code, body = post(`{"items":[{"trackId":1},{"trackId":3},{"trackId":5}]}`)
	failed := `{"added":false,"error":"Failed to get track information"}`
	if want := `{"results":[` + failed + `,` + failed + `,` + failed + `]}`; code != http.StatusOK || body != want {
		t.Errorf("库出错时应回 200 与\n%s\n实际 %d：\n%s", want, code, body)
	}
	if calls != 1 {
		t.Errorf("库出错后不应再逐首去查，实际查了 %d 次", calls)
	}
}
