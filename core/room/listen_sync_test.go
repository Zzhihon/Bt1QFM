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
	streams := audio.NewStreamProcessor(&config.Config{StaticDir: t.TempDir()}, func(context.Context, string) (string, error) {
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

// 批次 79 之前的前端把 data 序列化成 JSON 字符串再发：打开着的旧页面不刷新就一直这样发，服务端照样处理
func TestStringEncodedDataFromOldFrontendIsDecoded(t *testing.T) {
	r, _, listener, _ := newListenRoom(t, model.RoomModeListen)
	inner, err := json.Marshal(SongChangeData{SongID: "s1", SongName: "next", IsPlaying: true})
	if err != nil {
		t.Fatal(err)
	}
	send(t, r, listener, MsgTypeSongChange, string(inner))

	select {
	case raw := <-listener.send:
		var msg WSMessage
		var change SongChangeData
		if err := json.Unmarshal(raw, &msg); err != nil || json.Unmarshal(msg.Data, &change) != nil {
			t.Fatalf("收到的切歌消息解不开：%q", raw)
		}
		if msg.Type != MsgTypeSongChange || change.SongID != "s1" {
			t.Fatalf("应收到 s1 的切歌，实际 %s %+v", msg.Type, change)
		}
	case <-time.After(100 * time.Millisecond):
		t.Fatal("字符串形式的 data 没被处理：切歌的人没收到切歌")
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
			// 成员模式的广播人人都收到（见 TestSwitchModeTellsEveryoneTheNewMode），与 master_request 的先后不定，这里不算
			got := slices.DeleteFunc(received(t, owner, 100*time.Millisecond), func(m MessageType) bool { return m == MsgTypeMemberMode })
			if !slices.Equal(got, tc.want) {
				t.Fatalf("房主（%s 模式）收到 %v，应为 %v", tc.ownerMode, got, tc.want)
			}
		})
	}
}

// 有人切换模式，房间里每个人（含他自己）都收到 member_mode，成员列表的图标据此更新。
// 原来只改 hub 里的连接：别人看到的、连他自己那一行都停在进房时的模式，重连或重进才变
func TestSwitchModeTellsEveryoneTheNewMode(t *testing.T) {
	r, owner, listener, chatter := newListenRoom(t, model.RoomModeChat)
	if err := r.m.SwitchMode(r.ctx, r.roomID, 3, model.RoomModeListen); err != nil {
		t.Fatal(err)
	}
	for _, c := range []*Client{owner, listener, chatter} {
		msg := nextMessage(t, c)
		var data struct {
			UserID int64  `json:"userId"`
			Mode   string `json:"mode"`
		}
		if msg.Type != MsgTypeMemberMode || json.Unmarshal(msg.Data, &data) != nil || data.UserID != 3 || data.Mode != model.RoomModeListen {
			t.Fatalf("用户 %d 应收到成员 3 切到一起听的 member_mode，实际 %+v", c.UserID, msg)
		}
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

// 有人切歌后，房主路上那条切歌前的上报要丢掉（不广播、不覆盖缓存），按流（来源与 ID）比较：
// 从本地歌 7 切到网易云歌曲 7 时 songId 都是 "7"，原来只比 songId，旧上报会通过检查，把听众拉回本地歌 7（T-ROOM-09）
func TestStaleMasterReportIsDroppedByStream(t *testing.T) {
	r, owner, listener, _ := newListenRoom(t, model.RoomModeListen)
	local, netease := model.LocalStream(7).PlaylistURL(), model.NeteaseStream(7).PlaylistURL()

	// 没人切过歌（版本号为 0）时以房主为准：换了歌的上报照常发给听众
	for _, hls := range []string{model.NeteaseStream(5).PlaylistURL(), local} {
		send(t, r, owner, MsgTypeMasterReport, MasterSyncData{SongID: "x", HlsURL: hls, Position: 3, IsPlaying: true})
		if got := received(t, listener, 100*time.Millisecond); !slices.Equal(got, []MessageType{MsgTypeMasterSync}) {
			t.Fatalf("没人切过歌时房主上报 %s 应发给听众，实际 %v", hls, got)
		}
	}

	send(t, r, listener, MsgTypeSongChange, SongChangeData{SongID: "7", SongName: "网易云 7", HlsURL: netease, IsPlaying: true})
	for _, c := range []*Client{listener, owner} {
		if got := received(t, c, 100*time.Millisecond); !slices.Equal(got, []MessageType{MsgTypeSongChange}) {
			t.Fatalf("用户 %d 应收到一次切歌，实际 %v", c.UserID, got)
		}
	}

	send(t, r, owner, MsgTypeMasterReport, MasterSyncData{SongID: "7", SongName: "本地 7", HlsURL: local, Position: 42, IsPlaying: true})
	if got := received(t, listener, 100*time.Millisecond); len(got) != 0 {
		t.Fatalf("房主切歌前的旧上报（本地歌 7）不应发给听众，实际 %v", got)
	}
	state, err := r.m.GetPlayback(r.ctx, r.roomID)
	if err != nil {
		t.Fatal(err)
	}
	if song, _ := state.CurrentSong.(map[string]any); song["hlsUrl"] != netease {
		t.Fatalf("旧上报不应覆盖房间在放的歌，缓存的播放状态 %+v", state)
	}

	send(t, r, owner, MsgTypeMasterReport, MasterSyncData{SongID: "7", SongName: "网易云 7", HlsURL: netease, Position: 1, IsPlaying: true})
	if got := received(t, listener, 100*time.Millisecond); !slices.Equal(got, []MessageType{MsgTypeMasterSync}) {
		t.Fatalf("房主跟上新歌后的上报应发给听众，实际 %v", got)
	}

	// 认不出流时照常接受：先是上报里没有 hlsUrl；它写进缓存后，缓存里也认不出流，再来一条别的歌同样接受
	for _, hls := range []string{"", local} {
		send(t, r, owner, MsgTypeMasterReport, MasterSyncData{SongID: "7", HlsURL: hls, Position: 2, IsPlaying: true})
		if got := received(t, listener, 100*time.Millisecond); !slices.Equal(got, []MessageType{MsgTypeMasterSync}) {
			t.Fatalf("认不出流时上报 %q 应照常发给听众，实际 %v", hls, got)
		}
	}
}

// 回归 T-ROOM-08：切歌后过了 staleReportWindow，房主上报别的歌是他自己换了歌（例如在聊天里点了搜歌卡片、
// 从聊天模式切回听歌模式后放了别的歌），照常发给听众并写进缓存。原来只要切过一次歌（版本号 > 0），
// 房主自己换的歌再也同步不出去：他一个人在放，听众一直停在别人切的那首
func TestOwnerReportLongAfterSongChangeIsAccepted(t *testing.T) {
	r, owner, listener, _ := newListenRoom(t, model.RoomModeListen)
	netease, local := model.NeteaseStream(7).PlaylistURL(), model.LocalStream(9).PlaylistURL()
	send(t, r, listener, MsgTypeSongChange, SongChangeData{SongID: "7", SongName: "网易云 7", HlsURL: netease, IsPlaying: true})
	for _, c := range []*Client{listener, owner} {
		if got := received(t, c, 100*time.Millisecond); !slices.Equal(got, []MessageType{MsgTypeSongChange}) {
			t.Fatalf("用户 %d 应收到一次切歌，实际 %v", c.UserID, got)
		}
	}

	// 把切歌时间挪到窗口之前，等同于切歌之后过了这么久
	roomCache := cache.NewRoomCache()
	state, err := roomCache.GetPlaybackState(r.ctx, r.roomID)
	if err != nil || state == nil || state.SongChangedAt == 0 {
		t.Fatalf("切歌应记下切歌时间：%+v err=%v", state, err)
	}
	state.SongChangedAt -= (staleReportWindow + time.Second).Milliseconds()
	if err := roomCache.SetPlaybackState(r.ctx, r.roomID, state); err != nil {
		t.Fatal(err)
	}

	send(t, r, owner, MsgTypeMasterReport, MasterSyncData{SongID: "9", SongName: "本地 9", HlsURL: local, Position: 1, IsPlaying: true})
	if got := received(t, listener, 100*time.Millisecond); !slices.Equal(got, []MessageType{MsgTypeMasterSync}) {
		t.Fatalf("切歌很久之后房主换的歌应发给听众，实际 %v", got)
	}
	after, err := roomCache.GetPlaybackState(r.ctx, r.roomID)
	if err != nil {
		t.Fatal(err)
	}
	if song, _ := after.CurrentSong.(map[string]any); song["hlsUrl"] != local || after.SongChangedAt != state.SongChangedAt {
		t.Fatalf("缓存应换成房主的歌、切歌时间不变，实际 %+v", after)
	}
}

// 房间号从请求体读取的接口不经过路由层的 memberOnly，要自己确认身份（T-ROOM-06）：
// 不是成员的人切换模式要报错，也不能借此请房主上报；房主给不是成员的人授权要报错，也不广播授权。
// 原来数据库更新 0 行不报错：两者都回成功，前者还会以他的名义向房主发 master_request
func TestModeAndControlChangesRequireMembership(t *testing.T) {
	r, owner, listener, chatter := newListenRoom(t, model.RoomModeListen)
	const stranger = 99

	if err := r.m.SwitchMode(r.ctx, r.roomID, stranger, model.RoomModeListen); !errors.Is(err, ErrNotMember) {
		t.Fatalf("不是成员的人切换模式应返回 ErrNotMember，实际 %v", err)
	}
	if got := received(t, owner, 100*time.Millisecond); len(got) != 0 {
		t.Fatalf("不是成员的人切到听歌模式不应请房主上报，房主收到 %v", got)
	}

	// 被授权的人不是成员：请求本身不成立（Invalid，回 400），不是操作者没有权限
	var userErr *Error
	if err := r.m.GrantControl(r.ctx, r.roomID, 1, stranger, true); !errors.As(err, &userErr) || userErr.Kind != Invalid {
		t.Fatalf("给不是成员的人授权应返回 Invalid，实际 %v", err)
	}
	if got := received(t, listener, 100*time.Millisecond); len(got) != 0 {
		t.Fatalf("给不是成员的人授权不应广播，成员收到 %v", got)
	}

	// 成员照常：聊天模式的 3 被授权，大家都收到
	if err := r.m.GrantControl(r.ctx, r.roomID, 1, chatter.UserID, true); err != nil {
		t.Fatal(err)
	}
	if got := received(t, chatter, 100*time.Millisecond); !slices.Equal(got, []MessageType{MsgTypeGrantControl}) {
		t.Fatalf("被授权的成员应收到一次授权，实际 %v", got)
	}
	if member, _ := r.rooms.GetMember(r.ctx, r.roomID, chatter.UserID); member == nil || !member.CanControl {
		t.Fatalf("成员 3 应已获得控制权限，成员记录 %+v", member)
	}
}
