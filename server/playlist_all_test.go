package server

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"Bt1QFM/cache"
	"Bt1QFM/core/auth"
	"Bt1QFM/internal/testredis"
	"Bt1QFM/model"
	"Bt1QFM/repository"
)

// libraryTracks 的 GetAllTracksByUserID 返回 tracks 或 err；其余方法来自嵌入的 nil 接口，被调用即 panic
type libraryTracks struct {
	repository.TrackRepository
	tracks []*model.Track
	err    error
}

func (r libraryTracks) GetAllTracksByUserID(int64) ([]*model.Track, error) { return r.tracks, r.err }

// “全部加入播放列表”先取曲目再一次替换：取曲目失败时原来的播放列表不动（原来先清空，失败就只剩空列表）；
// 成功时列表按曲库顺序换成全部曲目，过期时间与原来逐首加入时一样是 24 小时
func TestAddAllTracksReplacesPlaylistAtOnce(t *testing.T) {
	testredis.Use(t, &cache.RedisClient)
	ctx := context.Background()
	userID := time.Now().UnixNano()
	t.Cleanup(func() { cache.RedisClient.Del(ctx, cache.GetPlaylistKey(userID)) })
	if err := cache.AddTrackToPlaylist(ctx, userID, cache.PlaylistItem{NeteaseID: 7, Title: "before"}); err != nil {
		t.Fatal(err)
	}
	addAll := func(repo libraryTracks) int {
		r := httptest.NewRequest(http.MethodPost, "/api/playlist/all", nil)
		r = r.WithContext(auth.WithIdentity(ctx, auth.Identity{UserID: userID, Username: "e2e"}))
		w := httptest.NewRecorder()
		(&APIHandler{trackRepo: repo}).AddAllTracksToPlaylistHandler(w, r)
		return w.Code
	}
	titles := func() []string {
		items, err := cache.GetPlaylist(ctx, userID)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, item := range items {
			out = append(out, item.Title)
		}
		return out
	}

	if code := addAll(libraryTracks{err: errors.New("db down")}); code != http.StatusInternalServerError {
		t.Fatalf("取曲目失败应为 500，实际 %d", code)
	}
	if got := titles(); len(got) != 1 || got[0] != "before" {
		t.Fatalf("取曲目失败时播放列表应保持原样，实际 %v", got)
	}

	library := []*model.Track{{ID: 1, Title: "a"}, {ID: 2, Title: "b"}, {ID: 3, Title: "c"}}
	if code := addAll(libraryTracks{tracks: library}); code != http.StatusOK {
		t.Fatalf("全部加入应为 200，实际 %d", code)
	}
	if got := titles(); len(got) != 3 || got[0] != "a" || got[1] != "b" || got[2] != "c" {
		t.Fatalf("播放列表应按曲库顺序换成 a、b、c，实际 %v", got)
	}
	if ttl := cache.RedisClient.TTL(ctx, cache.GetPlaylistKey(userID)).Val(); ttl < 23*time.Hour || ttl > 24*time.Hour {
		t.Fatalf("过期时间应约为 24 小时，实际 %v", ttl)
	}
}
