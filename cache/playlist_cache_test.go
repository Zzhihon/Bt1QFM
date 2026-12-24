package cache

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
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

// 本地曲目与网易云歌曲的 ID 可能相同：删除时来源与 ID 都要对上，不能删掉另一首；同一首歌的重复副本一起删掉
func TestPurgeFromPlaylistMatchesSourceAndID(t *testing.T) {
	testredis.Use(t, &RedisClient)
	ctx := context.Background()
	userID := time.Now().UnixNano() // CI 的 Redis 是共用的，用不会与别的测试撞上的用户
	t.Cleanup(func() { RedisClient.Del(ctx, GetPlaylistKey(userID)) })

	// 网易云歌曲 5 有两份：批次 167 之前加歌不去重，另一个标签页又加了一次留下的旧数据
	if err := ReplacePlaylist(ctx, userID, []PlaylistItem{
		{TrackID: 5, Title: "local-5"},
		{NeteaseID: 5, Title: "netease-5"},
		{TrackID: 7, Title: "local-7"},
		{NeteaseID: 5, Title: "netease-5"},
	}); err != nil {
		t.Fatalf("ReplacePlaylist: %v", err)
	}

	if err := PurgeFromPlaylist(ctx, userID, model.NeteaseStream(5)); err != nil {
		t.Fatalf("删除网易云歌曲 5: %v", err)
	}
	if got := fmt.Sprint(playlistTitles(t, ctx, userID)); got != "[local-5 local-7]" {
		t.Fatalf("删除网易云歌曲 5 后应剩 [local-5 local-7]（两份副本都删掉），实际 %s", got)
	}

	if err := PurgeFromPlaylist(ctx, userID, model.NeteaseStream(5)); err != nil {
		t.Fatalf("网易云歌曲 5 已不在列表里，再删应什么也不做: %v", err)
	}
	if got := fmt.Sprint(playlistTitles(t, ctx, userID)); got != "[local-5 local-7]" {
		t.Fatalf("再删网易云歌曲 5 不应删掉本地曲目 5，实际 %s", got)
	}

	if err := PurgeFromPlaylist(ctx, userID, model.LocalStream(5)); err != nil {
		t.Fatalf("删除本地曲目 5: %v", err)
	}
	if got := fmt.Sprint(playlistTitles(t, ctx, userID)); got != "[local-7]" {
		t.Fatalf("删除本地曲目 5 后应剩 [local-7]，实际 %s", got)
	}
}

// 旧数据的成员 JSON 带着现在已没有的字段：按解析出的来源与 ID 认歌，删得掉
func TestPurgeFromPlaylistRemovesLegacyMember(t *testing.T) {
	testredis.Use(t, &RedisClient)
	ctx := context.Background()
	userID := time.Now().UnixNano()
	key := GetPlaylistKey(userID)
	t.Cleanup(func() { RedisClient.Del(ctx, key) })

	legacy := `{"neteaseId":9,"title":"legacy-9","artist":"e2e","hlsPlaylistUrl":"/streams/netease/9/playlist.m3u8","position":0}`
	if err := RedisClient.ZAdd(ctx, key, &redis.Z{Score: 0, Member: legacy}).Err(); err != nil {
		t.Fatalf("写入旧数据: %v", err)
	}

	if err := PurgeFromPlaylist(ctx, userID, model.NeteaseStream(9)); err != nil {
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

// 整体重写读到写之间，别的请求（例如另一个标签页）加了歌：这次写入不提交，重读后再改，刚加的歌留在列表里
func TestUpdatePlaylistRetriesWhenPlaylistChangesConcurrently(t *testing.T) {
	testredis.Use(t, &RedisClient)
	ctx := context.Background()
	userID := time.Now().UnixNano()
	t.Cleanup(func() { RedisClient.Del(ctx, GetPlaylistKey(userID)) })

	for id, title := range []string{"a", "b"} {
		if err := AddTrackToPlaylist(ctx, userID, PlaylistItem{TrackID: int64(id + 1), Title: title}); err != nil {
			t.Fatalf("AddTrackToPlaylist(%s): %v", title, err)
		}
	}

	calls := 0
	_, err := personalPlaylist(userID).update(ctx, func(items []PlaylistItem) ([]PlaylistItem, error) {
		calls++
		if calls == 1 {
			if err := AddTrackToPlaylist(ctx, userID, PlaylistItem{TrackID: 3, Title: "added-meanwhile"}); err != nil {
				t.Errorf("AddTrackToPlaylist(added-meanwhile): %v", err)
			}
		}
		slices.Reverse(items)
		return items, nil
	})
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	if calls != 2 {
		t.Fatalf("读到写之间列表变了，应重读一次（change 调用 2 次），实际调用 %d 次", calls)
	}
	if got := fmt.Sprint(playlistTitles(t, ctx, userID)); got != "[added-meanwhile b a]" {
		t.Fatalf("重读后倒序应为 [added-meanwhile b a]，实际 %s", got)
	}
}

// 列表一直在变：试满次数后放弃并报错，哪次重写都没有提交
func TestUpdatePlaylistGivesUpWhenPlaylistKeepsChanging(t *testing.T) {
	testredis.Use(t, &RedisClient)
	ctx := context.Background()
	userID := time.Now().UnixNano()
	t.Cleanup(func() { RedisClient.Del(ctx, GetPlaylistKey(userID)) })

	calls := 0
	_, err := personalPlaylist(userID).update(ctx, func(items []PlaylistItem) ([]PlaylistItem, error) {
		calls++
		if err := AddTrackToPlaylist(ctx, userID, PlaylistItem{TrackID: int64(calls), Title: fmt.Sprintf("added-%d", calls)}); err != nil {
			t.Errorf("AddTrackToPlaylist: %v", err)
		}
		return nil, nil
	})
	if !errors.Is(err, redis.TxFailedErr) {
		t.Fatalf("列表一直在变，应返回 redis.TxFailedErr，实际 %v", err)
	}
	if calls != playlistUpdateAttempts {
		t.Fatalf("应尝试 %d 次，实际 %d 次", playlistUpdateAttempts, calls)
	}
	if got := playlistTitles(t, ctx, userID); len(got) != playlistUpdateAttempts {
		t.Fatalf("清空列表的重写都不应提交，应剩 %d 首加进来的歌，实际 %v", playlistUpdateAttempts, got)
	}
}

// 拖拽排序：按来源与 ID 找到要移的歌（ID 相同的本地曲目与网易云歌曲不会认错），其余歌先后不变；位置超出列表时移到最后
func TestMovePlaylistItemMatchesSourceAndID(t *testing.T) {
	testredis.Use(t, &RedisClient)
	ctx := context.Background()
	userID := time.Now().UnixNano()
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

	if err := MovePlaylistItem(ctx, userID, model.NeteaseStream(5), 0); err != nil {
		t.Fatalf("把网易云歌曲 5 移到最前: %v", err)
	}
	if got := fmt.Sprint(playlistTitles(t, ctx, userID)); got != "[netease-5 local-5 local-7]" {
		t.Fatalf("把网易云歌曲 5 移到最前后应为 [netease-5 local-5 local-7]，实际 %s", got)
	}

	if err := MovePlaylistItem(ctx, userID, model.LocalStream(5), 99); err != nil {
		t.Fatalf("把本地曲目 5 移到位置 99: %v", err)
	}
	items, err := GetPlaylist(ctx, userID)
	if err != nil {
		t.Fatalf("GetPlaylist: %v", err)
	}
	got := make([]string, 0, len(items))
	for _, item := range items {
		got = append(got, fmt.Sprintf("%s@%d", item.Title, item.Position))
	}
	if fmt.Sprint(got) != "[netease-5@0 local-7@1 local-5@2]" {
		t.Fatalf("位置超出列表时应移到最后并重新编号 [netease-5@0 local-7@1 local-5@2]，实际 %v", got)
	}

	if err := MovePlaylistItem(ctx, userID, model.NeteaseStream(7), 0); !errors.Is(err, ErrNotInPlaylist) {
		t.Fatalf("网易云歌曲 7 不在列表里，应返回 ErrNotInPlaylist，而不是移动本地曲目 7：%v", err)
	}
}

// 加歌查重：同一首（来源与 ID 都相同）再加一次返回 ErrAlreadyInPlaylist、列表不变；ID 相同的本地曲目与网易云歌曲是两首。
// 并发地加同一首（快速双击、两个标签页）也只留一份
func TestAddTrackToPlaylistKeepsOneCopy(t *testing.T) {
	testredis.Use(t, &RedisClient)
	ctx := context.Background()
	userID := time.Now().UnixNano()
	t.Cleanup(func() { RedisClient.Del(ctx, GetPlaylistKey(userID)) })

	for _, item := range []PlaylistItem{{TrackID: 5, Title: "local-5"}, {NeteaseID: 5, Title: "netease-5"}} {
		if err := AddTrackToPlaylist(ctx, userID, item); err != nil {
			t.Fatalf("AddTrackToPlaylist(%s): %v", item.Title, err)
		}
	}
	if err := AddTrackToPlaylist(ctx, userID, PlaylistItem{NeteaseID: 5, Title: "netease-5 again"}); !errors.Is(err, ErrAlreadyInPlaylist) {
		t.Fatalf("再加网易云歌曲 5 应返回 ErrAlreadyInPlaylist，实际 %v", err)
	}

	// 每个协程的标题不同：重复加进去的几份 JSON 不同，不会在有序集合里合并成一个成员，列表里看得出来
	var wg sync.WaitGroup
	errs := make([]error, 8)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = AddTrackToPlaylist(ctx, userID, PlaylistItem{TrackID: 9, Title: fmt.Sprintf("local-9 #%d", i)})
		}()
	}
	wg.Wait()
	added := 0
	for _, err := range errs {
		switch {
		case err == nil:
			added++
		case !errors.Is(err, ErrAlreadyInPlaylist) && !errors.Is(err, redis.TxFailedErr):
			t.Fatalf("并发加歌: %v", err)
		}
	}
	titles := playlistTitles(t, ctx, userID)
	if added != 1 || len(titles) != 3 || !strings.HasPrefix(titles[2], "local-9 #") {
		t.Fatalf("并发加同一首应只成功一次、列表为 local-5、netease-5 与一份 local-9，实际成功 %d 次、列表 %q", added, titles)
	}
}

// 批量加入：已在列表里的、在这一批里排在前面已经加过的都跳过，其余按顺序追加；来源不同、ID 相同的是两首歌。
// 每一首都已在列表里时不写 Redis，过期时间不被重设（与单首加歌时一致）
func TestAddTracksToPlaylistSkipsListedAndRepeated(t *testing.T) {
	testredis.Use(t, &RedisClient)
	ctx := context.Background()
	userID := time.Now().UnixNano()
	t.Cleanup(func() { RedisClient.Del(ctx, GetPlaylistKey(userID)) })
	if err := AddTrackToPlaylist(ctx, userID, PlaylistItem{TrackID: 1, Title: "local-1"}); err != nil {
		t.Fatal(err)
	}

	added, err := AddTracksToPlaylist(ctx, userID, []PlaylistItem{
		{TrackID: 1, Title: "local-1 again"},
		{NeteaseID: 1, Title: "netease-1"},
		{NeteaseID: 1, Title: "netease-1 again"},
		{TrackID: 2, Title: "local-2"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if want := []bool{false, true, false, true}; !slices.Equal(added, want) {
		t.Fatalf("added = %v，应为 %v", added, want)
	}
	if titles := playlistTitles(t, ctx, userID); !slices.Equal(titles, []string{"local-1", "netease-1", "local-2"}) {
		t.Fatalf("列表应为 local-1、netease-1、local-2，实际 %q", titles)
	}

	if err := RedisClient.Expire(ctx, GetPlaylistKey(userID), time.Minute).Err(); err != nil {
		t.Fatal(err)
	}
	added, err = AddTracksToPlaylist(ctx, userID, []PlaylistItem{{TrackID: 2, Title: "local-2 again"}, {NeteaseID: 1, Title: "netease-1 again"}})
	if err != nil || slices.Contains(added, true) {
		t.Fatalf("都已在列表里时应全部跳过，实际 %v（%v）", added, err)
	}
	if ttl := RedisClient.TTL(ctx, GetPlaylistKey(userID)).Val(); ttl > time.Minute {
		t.Fatalf("没有新加的歌时不应重设过期时间，TTL 变成了 %v", ttl)
	}
}
