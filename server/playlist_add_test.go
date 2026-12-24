package server

import (
	"context"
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

// tracksByID 按 ID 返回曲目；其余方法来自嵌入的 nil 接口，被调用即 panic
type tracksByID struct {
	repository.TrackRepository
	tracks map[int64]*model.Track
}

func (r tracksByID) GetTrackByID(id int64) (*model.Track, error) { return r.tracks[id], nil }

// 只能把自己的、没删掉的曲目加进播放列表。别人的曲目回 404（与不存在一样，不透露它在不在）：
// 原来按 ID 就能加，GET /api/playlist 随后读回它的标题、歌手与封面
func TestAddToPlaylistAcceptsOnlyOwnActiveTracks(t *testing.T) {
	testredis.Use(t, &cache.RedisClient)
	ctx := context.Background()
	userID := time.Now().UnixNano()
	t.Cleanup(func() { cache.RedisClient.Del(ctx, cache.GetPlaylistKey(userID)) })
	h := &APIHandler{trackRepo: tracksByID{tracks: map[int64]*model.Track{
		1: {ID: 1, UserID: userID, Title: "mine", State: 1},
		2: {ID: 2, UserID: userID + 1, Title: "someone else's", State: 1},
		3: {ID: 3, UserID: userID, Title: "deleted", State: 0},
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
	for _, id := range []string{"2", "3", "4"} {
		if code := add(id); code != http.StatusNotFound {
			t.Fatalf("曲目 %s（别人的、已删除的、不存在的）应为 404，实际 %d", id, code)
		}
	}
	items, err := cache.GetPlaylist(ctx, userID)
	if err != nil || len(items) != 1 || items[0].TrackID != 1 {
		t.Fatalf("播放列表里应只有曲目 1，实际 %+v（%v）", items, err)
	}
}
