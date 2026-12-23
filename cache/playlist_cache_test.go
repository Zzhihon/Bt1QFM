package cache

import (
	"context"
	"fmt"
	"sort"
	"testing"
	"time"

	"Bt1QFM/internal/testredis"
	"Bt1QFM/model"

	"github.com/go-redis/redis/v8"
)

func playlistTitles(t *testing.T, ctx context.Context, userID int64) []string {
	t.Helper()
	items, err := GetPlaylist(ctx, userID)
	if err != nil {
		t.Fatalf("GetPlaylist: %v", err)
	}
	titles := make([]string, 0, len(items))
	for _, item := range items {
		titles = append(titles, item.Title)
	}
	return titles
}

// 本地曲目与网易云歌曲的 ID 可能相同：删除时来源与 ID 都要对上，不能删掉另一首
func TestRemoveTrackFromPlaylistMatchesSourceAndID(t *testing.T) {
	testredis.Use(t, &RedisClient)
	ctx := context.Background()
	userID := time.Now().UnixNano() // CI 的 Redis 是共用的，用不会与别的测试撞上的用户
	t.Cleanup(func() { RedisClient.Del(ctx, GetPlaylistKey(userID)) })

	for _, item := range []PlaylistItem{
		{TrackID: 5, Title: "local-5"},
		{NeteaseID: 5, Title: "netease-5"},
		{TrackID: 7, Title: "local-7"},
	} {
		if err := AddTrackToPlaylist(ctx, userID, item); err != nil {
			t.Fatalf("AddTrackToPlaylist(%s): %v", item.Title, err)
		}
	}

	if err := RemoveTrackFromPlaylist(ctx, userID, model.NeteaseStream(5)); err != nil {
		t.Fatalf("删除网易云歌曲 5: %v", err)
	}
	if got := fmt.Sprint(playlistTitles(t, ctx, userID)); got != "[local-5 local-7]" {
		t.Fatalf("删除网易云歌曲 5 后应剩 [local-5 local-7]，实际 %s", got)
	}

	if err := RemoveTrackFromPlaylist(ctx, userID, model.NeteaseStream(5)); err == nil {
		t.Fatal("网易云歌曲 5 已不在列表里，再删应报错，而不是删掉本地曲目 5")
	}

	if err := RemoveTrackFromPlaylist(ctx, userID, model.LocalStream(5)); err != nil {
		t.Fatalf("删除本地曲目 5: %v", err)
	}
	if got := fmt.Sprint(playlistTitles(t, ctx, userID)); got != "[local-7]" {
		t.Fatalf("删除本地曲目 5 后应剩 [local-7]，实际 %s", got)
	}
}

// 旧数据的成员 JSON 带着现在已没有的字段：按解析后重新序列化的字节删不到，要按存的原样删
func TestRemoveTrackFromPlaylistRemovesLegacyMember(t *testing.T) {
	testredis.Use(t, &RedisClient)
	ctx := context.Background()
	userID := time.Now().UnixNano()
	key := GetPlaylistKey(userID)
	t.Cleanup(func() { RedisClient.Del(ctx, key) })

	legacy := `{"neteaseId":9,"title":"legacy-9","artist":"e2e","hlsPlaylistUrl":"/streams/netease/9/playlist.m3u8","position":0}`
	if err := RedisClient.ZAdd(ctx, key, &redis.Z{Score: 0, Member: legacy}).Err(); err != nil {
		t.Fatalf("写入旧数据: %v", err)
	}

	if err := RemoveTrackFromPlaylist(ctx, userID, model.NeteaseStream(9)); err != nil {
		t.Fatalf("删除旧数据里的网易云歌曲 9: %v", err)
	}
	if got := playlistTitles(t, ctx, userID); len(got) != 0 {
		t.Fatalf("删除后列表应为空，实际 %v", got)
	}
}

// 打乱的是播放列表项本身：ID 相同的本地曲目与网易云歌曲都要留下，位置重新从 0 编号，顺序确实会变
func TestShufflePlaylistKeepsEverySongAndRenumbers(t *testing.T) {
	testredis.Use(t, &RedisClient)
	ctx := context.Background()
	userID := time.Now().UnixNano()
	t.Cleanup(func() { RedisClient.Del(ctx, GetPlaylistKey(userID)) })

	var want []string
	for id := int64(1); id <= 4; id++ {
		for _, item := range []PlaylistItem{
			{TrackID: id, Title: fmt.Sprintf("local-%d", id)},
			{NeteaseID: id, Title: fmt.Sprintf("netease-%d", id)},
		} {
			if err := AddTrackToPlaylist(ctx, userID, item); err != nil {
				t.Fatalf("AddTrackToPlaylist(%s): %v", item.Title, err)
			}
			want = append(want, item.Title)
		}
	}
	original := fmt.Sprint(want)
	sort.Strings(want)

	changed := false
	for round := 0; round < 5 && !changed; round++ {
		if err := ShufflePlaylist(ctx, userID); err != nil {
			t.Fatalf("ShufflePlaylist: %v", err)
		}
		items, err := GetPlaylist(ctx, userID)
		if err != nil {
			t.Fatalf("GetPlaylist: %v", err)
		}
		got := make([]string, 0, len(items))
		for i, item := range items {
			if item.Position != i {
				t.Fatalf("打乱后第 %d 项的位置是 %d，应从 0 连续编号", i, item.Position)
			}
			got = append(got, item.Title)
		}
		changed = fmt.Sprint(got) != original
		sort.Strings(got)
		if fmt.Sprint(got) != fmt.Sprint(want) {
			t.Fatalf("打乱后的歌应与原来相同，实际 %v", got)
		}
	}
	if !changed {
		t.Fatal("8 首歌连续打乱 5 次，顺序都没变")
	}
}
