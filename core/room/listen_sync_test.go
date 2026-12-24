package room

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"Bt1QFM/cache"
	"Bt1QFM/config"
	"Bt1QFM/core/audio"
	"Bt1QFM/internal/testredis"
	"Bt1QFM/internal/testrepo"
	"Bt1QFM/model"
)

// 一起听的消息只发给听歌模式的连接，模式以连接为准（T-ROOM-05）。
// 房主 1、能切歌的成员 2 在听歌模式，成员 3 在聊天模式；模式是成员记录里保存的，接入时恢复，
// 与进程重启后大家重新连上的情形相同（不经过 SwitchMode）。

func newListenRoom(t *testing.T, ownerMode string) (r *presenceRoom, owner, listener, chatter *Client) {
	testredis.Use(t, &cache.RedisClient)
	roomID := fmt.Sprintf("listen-%d", time.Now().UnixNano()) // CI 的 Redis 是共用的
	roomCache := cache.NewRoomCache()
	ctx := context.Background()
	t.Cleanup(func() { roomCache.ClearRoom(ctx, roomID) })

	rooms := testrepo.NewRooms()
	rooms.AddRoom(roomID, 1, 10)
	if err := rooms.UpdateMemberMode(ctx, roomID, 1, ownerMode); err != nil {
		t.Fatal(err)
	}
	for _, m := range []*model.RoomMember{
		{RoomID: roomID, UserID: 2, Role: model.RoomRoleMember, Mode: model.RoomModeListen, CanControl: true, JoinedAt: time.Now()},
		{RoomID: roomID, UserID: 3, Role: model.RoomRoleMember, Mode: model.RoomModeChat, JoinedAt: time.Now()},
	} {
		if err := rooms.AddMember(ctx, m); err != nil {
			t.Fatal(err)
		}
	}
	h, _ := startHub(t, nil)
	// 上报会检查要不要预热下一首；这里的上报都不在歌尾，不会真去下载
	streams := audio.NewStreamProcessor(&config.Config{StaticDir: t.TempDir()}, func(string) (string, error) {
		return "", errors.New("测试不下载")
	})
	r = &presenceRoom{t: t, ctx: ctx, roomID: roomID, rooms: rooms, hub: h, m: NewRoomManager(rooms, roomCache, h, streams, nil)}
	owner, listener, chatter = r.connect(1, "owner"), r.connect(2, "dj"), r.connect(3, "chatter")
	// 收掉后来者的上线宣布：房主收到 2、3 上线，2 收到 3 上线
	for _, c := range []*Client{owner, owner, listener} {
		if msg := nextMessage(t, c); msg.Type != MsgTypeJoin {
			t.Fatalf("用户 %d 应先收到上线宣布，实际 %+v", c.UserID, msg)
		}
	}
	return r, owner, listener, chatter
}

// received 收集 c 在 wait 内收到的消息类型
func received(t *testing.T, c *Client, wait time.Duration) []MessageType {
	t.Helper()
	var types []MessageType
	deadline := time.After(wait)
	for {
		select {
		case raw := <-c.send:
			var msg WSMessage
			if err := json.Unmarshal(raw, &msg); err != nil {
				t.Fatalf("收到的不是 JSON：%q", raw)
			}
			types = append(types, msg.Type)
		case <-deadline:
			return types
		}
	}
}

func send(t *testing.T, r *presenceRoom, from *Client, typ MessageType, data any) {
	t.Helper()
	raw, err := json.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	r.m.HandleMessage(r.ctx, from, &WSMessage{Type: typ, RoomID: r.roomID, UserID: from.UserID, Data: raw})
}

// 成员切歌：听歌模式的每个人（含切歌的人自己、房主）各收到一次，聊天模式的人（含聊天模式的房主）收不到。
// 原来另给房主单发一份：房主在听歌模式时收到两次、加载两次新歌；在聊天模式时前端本就不处理
func TestSongChangeReachesEachListenerOnce(t *testing.T) {
	for _, tc := range []struct {
		ownerMode string
		owner     []MessageType
	}{
		{model.RoomModeListen, []MessageType{MsgTypeSongChange}},
		{model.RoomModeChat, nil},
	} {
		t.Run(tc.ownerMode, func(t *testing.T) {
			r, owner, listener, chatter := newListenRoom(t, tc.ownerMode)
			send(t, r, listener, MsgTypeSongChange, SongChangeData{SongID: "s1", SongName: "next", IsPlaying: true})

			if got := received(t, listener, 100*time.Millisecond); !slices.Equal(got, []MessageType{MsgTypeSongChange}) {
				t.Fatalf("切歌的人自己应收到一次切歌（确认同步），实际 %v", got)
			}
			if got := received(t, owner, 20*time.Millisecond); !slices.Equal(got, tc.owner) {
				t.Fatalf("%s 模式的房主收到 %v，应为 %v", tc.ownerMode, got, tc.owner)
			}
			if got := received(t, chatter, 20*time.Millisecond); len(got) != 0 {
				t.Fatalf("聊天模式的人不应收到切歌，实际 %v", got)
			}
		})
	}
}

// 房主上报的播放状态发给听歌模式的人，不发回房主，也不发给聊天模式的人
func TestMasterSyncReachesListenersExceptReporter(t *testing.T) {
	r, owner, listener, chatter := newListenRoom(t, model.RoomModeListen)
	send(t, r, owner, MsgTypeMasterReport, MasterSyncData{SongID: "s1", Position: 3, IsPlaying: true})

	if got := received(t, listener, 100*time.Millisecond); !slices.Equal(got, []MessageType{MsgTypeMasterSync}) {
		t.Fatalf("听歌模式的成员应收到一次房主的播放状态，实际 %v", got)
	}
	if got := received(t, owner, 20*time.Millisecond); len(got) != 0 {
		t.Fatalf("房主自己不应收到，实际 %v", got)
	}
	if got := received(t, chatter, 20*time.Millisecond); len(got) != 0 {
		t.Fatalf("聊天模式的人不应收到，实际 %v", got)
	}
}

// 成员切到听歌模式时，若房主正在听歌模式，请房主上报一次进度；房主在聊天模式时不打扰他。
// “房主在听歌模式”以房主连接的模式为准：进程重启、房主重新连上后照样成立
func TestListenerSwitchAsksListeningOwnerForState(t *testing.T) {
	for _, tc := range []struct {
		ownerMode string
		want      []MessageType
	}{
		{model.RoomModeListen, []MessageType{MsgTypeMasterRequest}},
		{model.RoomModeChat, nil},
	} {
		t.Run(tc.ownerMode, func(t *testing.T) {
			r, owner, _, _ := newListenRoom(t, tc.ownerMode)
			if err := r.m.SwitchMode(r.ctx, r.roomID, 3, model.RoomModeListen); err != nil {
				t.Fatal(err)
			}
			if got := received(t, owner, 100*time.Millisecond); !slices.Equal(got, tc.want) {
				t.Fatalf("房主（%s 模式）收到 %v，应为 %v", tc.ownerMode, got, tc.want)
			}
		})
	}
}

// 听歌模式的房主点播一首歌：加进歌单并立即作为房间正在放的歌；聊天模式的房主点播只加进歌单
func TestOwnerPlayingSongSetsPlaybackOnlyWhenListening(t *testing.T) {
	for _, tc := range []struct {
		ownerMode string
		playing   bool
	}{
		{model.RoomModeListen, true},
		{model.RoomModeChat, false},
	} {
		t.Run(tc.ownerMode, func(t *testing.T) {
			r, owner, _, _ := newListenRoom(t, tc.ownerMode)
			send(t, r, owner, MsgTypeSongPlay, SongData{SongID: "186016", Name: "picked", Source: "netease"})

			state, err := r.m.GetPlayback(r.ctx, r.roomID)
			if err != nil {
				t.Fatal(err)
			}
			song := map[string]any{}
			if state != nil {
				song, _ = state.CurrentSong.(map[string]any)
			}
			if playing := song["name"] == "picked" && state.IsPlaying; playing != tc.playing {
				t.Fatalf("%s 模式的房主点播后，房间在放这首歌 = %v，应为 %v（播放状态 %+v）", tc.ownerMode, playing, tc.playing, state)
			}
			playlist, err := r.m.GetPlaylist(r.ctx, r.roomID)
			if err != nil || len(playlist) != 1 || playlist[0].Name != "picked" {
				t.Fatalf("点播的歌应加进歌单，实际 %+v（%v）", playlist, err)
			}
		})
	}
}
