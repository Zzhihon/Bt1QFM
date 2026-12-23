package room

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"Bt1QFM/cache"
	"Bt1QFM/internal/testredis"
	"Bt1QFM/model"
)

// describeRoomPlaylist 把歌单写成 "名字@位置" 的列表，便于一眼比较顺序与编号
func describeRoomPlaylist(items []cache.PlaylistItem) string {
	parts := make([]string, 0, len(items))
	for _, item := range items {
		parts = append(parts, fmt.Sprintf("%s@%d", item.Name, item.Position))
	}
	return "[" + strings.Join(parts, " ") + "]"
}

// 歌单每次增删、排序后，房间里每个人都收到写入后的完整歌单，位置从 0 连续编号。
// 删歌后再加歌：新歌排在最后，不会因为与留下的歌同分、按 JSON 字典序排到它前面（T-ROOM-02）
func TestPlaylistChangesBroadcastFullPlaylist(t *testing.T) {
	testredis.Use(t, &cache.RedisClient)
	ctx := context.Background()
	roomID := fmt.Sprintf("test-%d", time.Now().UnixNano()) // CI 的 Redis 是共用的
	roomCache := cache.NewRoomCache()
	t.Cleanup(func() { roomCache.ClearRoom(ctx, roomID) })

	const ownerID = 1
	if err := roomCache.SetMemberOnline(ctx, roomID, &model.RoomMemberOnline{UserID: ownerID, Role: model.RoomRoleOwner}); err != nil {
		t.Fatalf("SetMemberOnline: %v", err)
	}
	h, clients := startHub(t, nil, client(roomID, ownerID))
	listener := clients[0]
	<-listener.send // connected 通知
	m := NewRoomManager(nil, roomCache, h, nil, nil)

	received := func(action string) string {
		t.Helper()
		select {
		case raw := <-listener.send:
			var msg WSMessage
			if err := json.Unmarshal(raw, &msg); err != nil {
				t.Fatalf("%s 后的广播不是 JSON：%v", action, err)
			}
			if msg.Type != MsgTypePlaylist {
				t.Fatalf("%s 后应广播 %q，实际 %q", action, MsgTypePlaylist, msg.Type)
			}
			var items []cache.PlaylistItem
			if err := json.Unmarshal(msg.Data, &items); err != nil {
				t.Fatalf("%s 后广播的歌单解析失败：%v", action, err)
			}
			return describeRoomPlaylist(items)
		case <-time.After(blockedAfter):
			t.Fatalf("%s 后 %v 内没有收到歌单广播", action, blockedAfter)
			return ""
		}
	}
	add := func(songID, name string) string {
		t.Helper()
		if _, err := m.AddSong(ctx, roomID, ownerID, &SongData{SongID: songID, Name: name}); err != nil {
			t.Fatalf("AddSong(%s): %v", name, err)
		}
		return received("加入 " + name)
	}

	add("netease_7", "a")
	add("netease_8", "b")
	if got := add("netease_9", "c"); got != "[a@0 b@1 c@2]" {
		t.Fatalf("加入三首后应为 [a@0 b@1 c@2]，实际 %s", got)
	}

	// 发起者以为位置 1 上是 c（netease_9），实际是 b：不删，也不广播（多发一条的话，下面收到的就不是删 b 后的歌单）
	if err := m.RemoveSong(ctx, roomID, ownerID, 1, "netease_9"); err == nil {
		t.Fatal("位置 1 上是 b（netease_8），要删的是 netease_9，应报错")
	}
	if err := m.RemoveSong(ctx, roomID, ownerID, 1, "netease_8"); err != nil {
		t.Fatalf("RemoveSong: %v", err)
	}
	if got := received("删除 b"); got != "[a@0 c@1]" {
		t.Fatalf("删除位置 1 后应为 [a@0 c@1]，实际 %s", got)
	}

	// d 的成员 JSON 按字典序排在 c 前面
	if got := add("netease_1", "d"); got != "[a@0 c@1 d@2]" {
		t.Fatalf("删歌后加入 d 应排在最后 [a@0 c@1 d@2]，实际 %s", got)
	}

	if err := m.ReorderPlaylist(ctx, roomID, ownerID, 2, 0, "netease_1"); err != nil {
		t.Fatalf("ReorderPlaylist: %v", err)
	}
	if got := received("把 d 移到最前"); got != "[d@0 a@1 c@2]" {
		t.Fatalf("把第 2 首移到第 0 首后应为 [d@0 a@1 c@2]，实际 %s", got)
	}

	stored, err := m.GetPlaylist(ctx, roomID)
	if err != nil {
		t.Fatalf("GetPlaylist: %v", err)
	}
	if got := describeRoomPlaylist(stored); got != "[d@0 a@1 c@2]" {
		t.Fatalf("存下的歌单应与最后一次广播相同 [d@0 a@1 c@2]，实际 %s", got)
	}
}

// 同时加歌：每首都加进去，广播按提交顺序到达（收到的歌单一份比一份长），最后一份与存下的相同
func TestConcurrentAddSongBroadcastsInCommitOrder(t *testing.T) {
	testredis.Use(t, &cache.RedisClient)
	ctx := context.Background()
	roomID := fmt.Sprintf("test-%d", time.Now().UnixNano())
	roomCache := cache.NewRoomCache()
	t.Cleanup(func() { roomCache.ClearRoom(ctx, roomID) })

	h, clients := startHub(t, nil, client(roomID, 1))
	listener := clients[0]
	<-listener.send // connected 通知
	m := NewRoomManager(nil, roomCache, h, nil, nil)

	const songs = 20
	var wg sync.WaitGroup
	errs := make(chan error, songs)
	for i := 0; i < songs; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := m.AddSong(ctx, roomID, 1, &SongData{SongID: fmt.Sprintf("netease_%d", i), Name: fmt.Sprint(i)})
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("同时加歌有一首失败: %v", err)
		}
	}

	var last []cache.PlaylistItem
	for want := 1; want <= songs; want++ {
		select {
		case raw := <-listener.send:
			var msg WSMessage
			if err := json.Unmarshal(raw, &msg); err != nil || msg.Type != MsgTypePlaylist {
				t.Fatalf("第 %d 条广播应是歌单：%s", want, raw)
			}
			if err := json.Unmarshal(msg.Data, &last); err != nil {
				t.Fatalf("第 %d 条广播的歌单解析失败: %v", want, err)
			}
			if len(last) != want {
				t.Fatalf("第 %d 条广播的歌单应有 %d 首，实际 %d 首：广播没有按提交顺序到达", want, want, len(last))
			}
		case <-time.After(blockedAfter):
			t.Fatalf("%v 内只收到 %d 条歌单广播", blockedAfter, want-1)
		}
	}
	stored, err := m.GetPlaylist(ctx, roomID)
	if err != nil {
		t.Fatalf("GetPlaylist: %v", err)
	}
	if describeRoomPlaylist(stored) != describeRoomPlaylist(last) {
		t.Fatalf("存下的歌单 %s 应与最后一条广播 %s 相同", describeRoomPlaylist(stored), describeRoomPlaylist(last))
	}
}
