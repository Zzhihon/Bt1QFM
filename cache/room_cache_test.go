package cache

import (
	"context"
	"fmt"
	"testing"
	"time"

	"Bt1QFM/internal/testredis"
	"Bt1QFM/model"

	"github.com/go-redis/redis/v8"
)

func describeItems(items []PlaylistItem) string {
	parts := make([]string, 0, len(items))
	for _, item := range items {
		parts = append(parts, fmt.Sprintf("%s@%d", item.Name, item.Position))
	}
	return fmt.Sprint(parts)
}

// 写播放状态（房主上报、切歌）时歌单一并续期：正在放歌的房间，歌单不会因为 24 小时没人改而过期。
// 原来只有加歌、删歌、排序续期（T-ROOM-18）
func TestPlaybackStateRenewsRoomPlaylist(t *testing.T) {
	testredis.Use(t, &RedisClient)
	ctx := context.Background()
	roomID := fmt.Sprintf("test-%d", time.Now().UnixNano())
	key := GetRoomPlaylistKey(roomID)
	t.Cleanup(func() { RedisClient.Del(ctx, key, fmt.Sprintf(roomPlaybackKey, roomID)) })

	rooms := NewRoomCache()
	if _, err := rooms.AddToRoomPlaylist(ctx, roomID, PlaylistItem{SongID: "netease_1", Name: "x"}); err != nil {
		t.Fatalf("加歌: %v", err)
	}
	// 相当于 23 小时没人改歌单
	if err := RedisClient.Expire(ctx, key, time.Hour).Err(); err != nil {
		t.Fatal(err)
	}
	if err := rooms.SetPlaybackState(ctx, roomID, &model.RoomPlaybackState{IsPlaying: true}); err != nil {
		t.Fatalf("写播放状态: %v", err)
	}
	if ttl := RedisClient.TTL(ctx, key).Val(); ttl < roomTTL-time.Minute {
		t.Errorf("写播放状态后歌单的过期时间应重设为 %v，实际 %v", roomTTL, ttl)
	}
}

// 歌单的过期时间还很新时，写播放状态不碰歌单：EXPIRE 会让正 WATCH 着歌单的加歌作废重试，
// 房主每 5 秒上报一次，原来每次都续期，撞上 3 次加歌就失败（批次 203 的独立审查，真实 Redis 复现）
func TestPlaybackStateDoesNotAbortPlaylistEdits(t *testing.T) {
	testredis.Use(t, &RedisClient)
	ctx := context.Background()
	roomID := fmt.Sprintf("test-%d", time.Now().UnixNano())
	key := GetRoomPlaylistKey(roomID)
	t.Cleanup(func() { RedisClient.Del(ctx, key, fmt.Sprintf(roomPlaybackKey, roomID)) })

	rooms := NewRoomCache()
	if _, err := rooms.AddToRoomPlaylist(ctx, roomID, PlaylistItem{SongID: "netease_1", Name: "x"}); err != nil {
		t.Fatalf("加歌: %v", err)
	}
	// 与 playlistStore.update 相同：WATCH 着歌单读、改、写，中间夹着一次房主上报
	err := RedisClient.Watch(ctx, func(tx *redis.Tx) error {
		if err := rooms.SetPlaybackState(ctx, roomID, &model.RoomPlaybackState{IsPlaying: true}); err != nil {
			return err
		}
		_, err := tx.TxPipelined(ctx, func(pipe redis.Pipeliner) error {
			pipe.ZAdd(ctx, key, &redis.Z{Score: 1, Member: `{"songId":"netease_2","name":"y","position":1}`})
			return nil
		})
		return err
	}, key)
	if err != nil {
		t.Fatalf("房主上报不应让 WATCH 着歌单的改动作废，实际 %v", err)
	}
}

// 改动前写入的房间歌单删歌后位置不连续：删歌按存下的位置找，删后重新从 0 编号，并重设过期时间。
// 发起者看到的那首（songID）与这个位置上的不同时不删；songID 为空（旧版前端）只按位置找
func TestRemoveFromRoomPlaylistMatchesStoredPositionAndSong(t *testing.T) {
	testredis.Use(t, &RedisClient)
	ctx := context.Background()
	roomID := fmt.Sprintf("test-%d", time.Now().UnixNano())
	key := GetRoomPlaylistKey(roomID)
	t.Cleanup(func() { RedisClient.Del(ctx, key) })

	for _, member := range []redis.Z{
		{Score: 0, Member: `{"songId":"netease_1","title":"","name":"x","artist":"e2e","position":0}`},
		{Score: 2, Member: `{"songId":"netease_2","title":"","name":"y","artist":"e2e","position":2}`},
		{Score: 3, Member: `{"songId":"netease_3","title":"","name":"z","artist":"e2e","position":3}`},
	} {
		if err := RedisClient.ZAdd(ctx, key, &member).Err(); err != nil {
			t.Fatalf("写入旧歌单: %v", err)
		}
	}

	rooms := NewRoomCache()
	if _, err := rooms.RemoveFromRoomPlaylist(ctx, roomID, 1, ""); err == nil {
		t.Fatal("歌单里没有位置为 1 的歌，应报错，而不是按下标删掉 y")
	}
	if _, err := rooms.RemoveFromRoomPlaylist(ctx, roomID, 3, "netease_2"); err == nil {
		t.Fatal("位置 3 上是 z（netease_3），发起者要删的是 netease_2，应报错，而不是删掉 z")
	}

	playlist, err := rooms.RemoveFromRoomPlaylist(ctx, roomID, 2, "netease_2")
	if err != nil {
		t.Fatalf("删除位置 2 的 netease_2: %v", err)
	}
	if got := describeItems(playlist); got != "[x@0 z@1]" {
		t.Fatalf("删除位置 2 的 y 后应为 [x@0 z@1]，实际 %s", got)
	}
	if ttl := RedisClient.TTL(ctx, key).Val(); ttl < roomTTL-time.Minute {
		t.Fatalf("删歌后房间歌单的过期时间应重设为 %v，实际 %v", roomTTL, ttl)
	}

	if _, err := rooms.RemoveFromRoomPlaylist(ctx, roomID, 1, ""); err != nil {
		t.Fatalf("旧版前端只按位置删除位置 1: %v", err)
	}
	stored, err := rooms.GetRoomPlaylist(ctx, roomID)
	if err != nil {
		t.Fatalf("GetRoomPlaylist: %v", err)
	}
	if got := describeItems(stored); got != "[x@0]" {
		t.Fatalf("只按位置删除位置 1 后应为 [x@0]，实际 %s", got)
	}
}

// 拖动的那首（songID）与第 fromIndex 首不同时不动
func TestReorderRoomPlaylistChecksMovedSong(t *testing.T) {
	testredis.Use(t, &RedisClient)
	ctx := context.Background()
	roomID := fmt.Sprintf("test-%d", time.Now().UnixNano())
	t.Cleanup(func() { RedisClient.Del(ctx, GetRoomPlaylistKey(roomID)) })

	rooms := NewRoomCache()
	for i, name := range []string{"a", "b", "c"} {
		if _, err := rooms.AddToRoomPlaylist(ctx, roomID, PlaylistItem{SongID: fmt.Sprintf("netease_%d", i+1), Name: name}); err != nil {
			t.Fatalf("AddToRoomPlaylist(%s): %v", name, err)
		}
	}

	if _, err := rooms.ReorderRoomPlaylist(ctx, roomID, 0, 2, "netease_2"); err == nil {
		t.Fatal("第 0 首是 a（netease_1），拖动的是 netease_2，应报错，而不是把 a 移走")
	}
	playlist, err := rooms.ReorderRoomPlaylist(ctx, roomID, 0, 2, "netease_1")
	if err != nil {
		t.Fatalf("把 a 移到最后: %v", err)
	}
	if got := describeItems(playlist); got != "[b@0 c@1 a@2]" {
		t.Fatalf("把第 0 首移到第 2 首后应为 [b@0 c@1 a@2]，实际 %s", got)
	}
}
