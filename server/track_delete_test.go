package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"Bt1QFM/cache"
	"Bt1QFM/core/auth"
	"Bt1QFM/internal/testredis"
	"Bt1QFM/model"

	"github.com/gorilla/mux"
)

// deletableTracks 在 tracksByID 之上记下被软删除的曲目
type deletableTracks struct {
	tracksByID
	deleted []int64
}

func (r *deletableTracks) UpdateTrackState(trackID int64, state int8) error {
	if state == model.TrackDeleted {
		r.deleted = append(r.deleted, trackID)
	}
	return nil
}

// 从曲库删掉的歌同时从主人的播放列表里拿掉，同 ID 的网易云歌曲不受影响；不在播放列表里的照常删除。
// 原来只置 state = 0，播放列表里还留着它，照样能点开播放
func TestDeletedTrackLeavesOwnersPlaylist(t *testing.T) {
	testredis.Use(t, &cache.RedisClient)
	ctx := context.Background()
	userID := time.Now().UnixNano()
	t.Cleanup(func() { cache.RedisClient.Del(ctx, cache.GetPlaylistKey(userID)) })
	repo := &deletableTracks{tracksByID: tracksByID{tracks: map[int64]*model.Track{
		1: {ID: 1, UserID: userID, Title: "in playlist", State: model.TrackActive},
		2: {ID: 2, UserID: userID, Title: "not in playlist", State: model.TrackActive},
	}}}
	h := &APIHandler{trackRepo: repo}
	// 曲目 1 在列表里有两份（两个标签页各加一次），都要删掉
	for _, item := range []cache.PlaylistItem{{TrackID: 1, Title: "in playlist"}, {NeteaseID: 1, Title: "netease 1"}, {TrackID: 1, Title: "in playlist"}} {
		if err := cache.AddTrackToPlaylist(ctx, userID, item); err != nil {
			t.Fatal(err)
		}
	}

	del := func(id string) int {
		r := httptest.NewRequest(http.MethodDelete, "/api/tracks/"+id, nil)
		r = mux.SetURLVars(r.WithContext(auth.WithIdentity(ctx, auth.Identity{UserID: userID, Username: "e2e"})), map[string]string{"id": id})
		w := httptest.NewRecorder()
		h.DeleteTrackHandler(w, r)
		return w.Code
	}
	if code := del("1"); code != http.StatusOK {
		t.Fatalf("删除播放列表里的曲目应为 200，实际 %d", code)
	}
	if code := del("2"); code != http.StatusOK {
		t.Fatalf("删除不在播放列表里的曲目应为 200，实际 %d", code)
	}

	items, err := cache.GetPlaylist(ctx, userID)
	if err != nil || len(items) != 1 || items[0].NeteaseID != 1 {
		t.Fatalf("播放列表里应只剩网易云歌曲 1，实际 %+v（%v）", items, err)
	}
	if len(repo.deleted) != 2 {
		t.Fatalf("两首都应软删除，实际 %v", repo.deleted)
	}
}
