package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"Bt1QFM/cache"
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
