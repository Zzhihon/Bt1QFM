package room

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"
	"testing"
	"time"

	"Bt1QFM/internal/testrepo"
	"Bt1QFM/model"
)

// 谁在线以 hub 里的连接为准（T-REL-13）。房间、成员用内存替身 testrepo.Rooms；在线状态不再经过 Redis，这些测试不需要 Redis。

// nextMessage 等 c 收到下一条消息并解析；超时判失败
func nextMessage(t *testing.T, c *Client) WSMessage {
	t.Helper()
	select {
	case raw := <-c.send:
		var msg WSMessage
		if err := json.Unmarshal(raw, &msg); err != nil {
			t.Fatalf("收到的不是 JSON：%q", raw)
		}
		return msg
	case <-time.After(blockedAfter):
		t.Fatalf("用户 %d 等不到下一条消息", c.UserID)
	}
	return WSMessage{}
}

// noMessage 确认 c 在 wait 内没有再收到消息
func noMessage(t *testing.T, c *Client, wait time.Duration, what string) {
	t.Helper()
	select {
	case raw := <-c.send:
		t.Fatalf("%s：用户 %d 不应收到消息，实际 %s", what, c.UserID, raw)
	case <-time.After(wait):
	}
}

// 用户在房间里的第一条连接接入时向其他人宣布上线，最后一条断开时宣布离开；
// 同一账号的新连接替换旧连接时一直在线，不宣布离开，也不重复宣布上线。
func TestPresenceAnnouncedOnFirstAndLastConnection(t *testing.T) {
	const roomID = "room-presence"
	h := NewRoomHub()
	owner := NewClient(h, nil, roomID, 1, "owner")
	h.registerClient(owner)
	drain(owner)

	guest := NewClient(h, nil, roomID, 2, "guest")
	guest.member = &model.RoomMember{RoomID: roomID, UserID: 2, Role: model.RoomRoleMember, CanControl: true, JoinedAt: time.UnixMilli(1000)}
	h.registerClient(guest)
	join := nextMessage(t, owner)
	var announced model.RoomMemberOnline
	if join.Type != MsgTypeJoin || json.Unmarshal(join.Data, &announced) != nil ||
		announced != (model.RoomMemberOnline{UserID: 2, Username: "guest", Role: model.RoomRoleMember, Mode: model.RoomModeChat, CanControl: true, JoinedAt: 1000}) {
		t.Fatalf("第一条连接接入应宣布上线并带上成员信息，实际 %+v data=%s", join, join.Data)
	}
	if msg := nextMessage(t, guest); msg.Type != MsgTypeConnectionState {
		t.Fatalf("自己只收到 connected 通知，实际 %+v", msg)
	}
	noMessage(t, guest, 20*time.Millisecond, "自己上线")

	replacement := NewClient(h, nil, roomID, 2, "guest")
	h.registerClient(replacement)
	h.removeClient(guest) // 旧连接的 ReadPump 稍后退出时的注销
	noMessage(t, owner, 20*time.Millisecond, "同一账号的新连接替换旧连接")

	h.removeClient(replacement)
	if leave := nextMessage(t, owner); leave.Type != MsgTypeLeave || leave.UserID != 2 {
		t.Fatalf("最后一条连接断开应宣布离开，实际 %+v", leave)
	}
}

// 同一账号的新连接替换旧连接的过程中，房间里也只有他的一条连接：
// 在线成员按连接列出、人数按连接数算，替换的一瞬间多出一条就会把他列两次、多算一个人
func TestReplacingConnectionNeverListsUserTwice(t *testing.T) {
	const roomID = "room-replace"
	h, _ := startHub(t, nil)
	h.Register(NewClient(h, nil, roomID, 2, "guest"))

	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 2000 {
			h.Register(NewClient(h, nil, roomID, 2, "guest"))
		}
	}()
	for {
		select {
		case <-done:
			return
		default:
		}
		if n := len(h.GetRoomClients(roomID)); n > 1 {
			t.Fatalf("替换连接时房间里同时有 %d 条连接", n)
		}
	}
}

type presenceRoom struct {
	t      *testing.T
	ctx    context.Context
	roomID string
	rooms  *testrepo.Rooms
	hub    *RoomHub
	m      *RoomManager
}

func newPresenceRoom(t *testing.T, maxMembers int) *presenceRoom {
	roomID := fmt.Sprintf("presence-%d", time.Now().UnixNano())
	rooms := testrepo.NewRooms()
	rooms.AddRoom(roomID, 1, maxMembers)
	h, _ := startHub(t, nil)
	return &presenceRoom{t: t, ctx: context.Background(), roomID: roomID, rooms: rooms, hub: h, m: NewRoomManager(rooms, nil, h, nil, nil)}
}

// connect 按 WebSocketHandler 的方式接入，等注册完成（收到 connected 通知）后返回
func (r *presenceRoom) connect(userID int64, name string) *Client {
	r.t.Helper()
	c := NewClient(r.hub, nil, r.roomID, userID, name)
	if err := r.m.Connect(r.ctx, c); err != nil {
		r.t.Fatalf("用户 %d 接入失败：%v", userID, err)
	}
	if msg := nextMessage(r.t, c); msg.Type != MsgTypeConnectionState {
		r.t.Fatalf("接入后应先收到 connected 通知，实际 %+v", msg)
	}
	return c
}

func (r *presenceRoom) join(userID int64) error {
	_, _, err := r.m.JoinRoom(r.ctx, r.roomID, userID, fmt.Sprint(userID))
	return err
}

// online 返回 GET /api/rooms/{id} 里的在线成员，写成 "用户:角色" 的列表
func (r *presenceRoom) online() string {
	r.t.Helper()
	info, err := r.m.GetRoomInfo(r.ctx, r.roomID, "")
	if err != nil {
		r.t.Fatal(err)
	}
	parts := make([]string, 0, len(info.Members))
	for _, m := range info.Members {
		parts = append(parts, fmt.Sprintf("%d:%s", m.UserID, m.Role))
	}
	if info.MemberCount != len(info.Members) {
		r.t.Fatalf("memberCount=%d 与 members 数量 %d 不一致", info.MemberCount, len(info.Members))
	}
	return "[" + strings.Join(parts, " ") + "]"
}

// 关掉标签页、断网后不再算在线：房间不会被早已离开的人占满；已是成员的人随时能回来；
// 加入（HTTP）只登记成员，接入 WebSocket 才算在线。
func TestOnlineMembersFollowConnections(t *testing.T) {
	r := newPresenceRoom(t, 2)
	owner := r.connect(1, "owner")
	if got := r.online(); got != "[1:owner]" {
		t.Fatalf("房主接入后在线成员 %s", got)
	}

	if err := r.join(2); err != nil {
		t.Fatal(err)
	}
	if got := r.online(); got != "[1:owner]" {
		t.Fatalf("只加入、还没接入 WebSocket 时不算在线，实际 %s", got)
	}
	guest := r.connect(2, "guest")
	if got := r.online(); got != "[1:owner 2:member]" {
		t.Fatalf("接入后在线成员 %s", got)
	}
	if msg := nextMessage(t, owner); msg.Type != MsgTypeJoin || msg.UserID != 2 {
		t.Fatalf("房主应收到 2 上线，实际 %+v", msg)
	}

	if err := r.join(3); err == nil || err.Error() != "房间已满" {
		t.Fatalf("两人在线、上限 2 时新成员应被挡住，实际 %v", err)
	}

	// 2 关掉了标签页：不再在线，名额空出来
	r.hub.Unregister(guest)
	if msg := nextMessage(t, owner); msg.Type != MsgTypeLeave || msg.UserID != 2 {
		t.Fatalf("房主应收到 2 离开，实际 %+v", msg)
	}
	if got := r.online(); got != "[1:owner]" {
		t.Fatalf("断开后在线成员 %s", got)
	}
	if err := r.join(3); err != nil {
		t.Fatalf("名额空出后新成员应能加入：%v", err)
	}
	r.connect(3, "third")

	// 房间又满了，但 2 已是成员：不做人数检查
	if err := r.join(2); err != nil {
		t.Fatalf("已是成员的人在房间满时也应能回来：%v", err)
	}
}

// 在线成员按加入房间的先后排列：hub 里的连接存在 map 里、遍历顺序随机，不排序时成员列表每次刷新都换顺序
func TestOnlineMembersListedInJoinOrder(t *testing.T) {
	r := newPresenceRoom(t, 10)
	for _, m := range []*model.RoomMember{
		{RoomID: r.roomID, UserID: 5, Role: model.RoomRoleMember, JoinedAt: time.UnixMilli(2000)},
		{RoomID: r.roomID, UserID: 3, Role: model.RoomRoleMember, JoinedAt: time.UnixMilli(3000)},
	} {
		if err := r.rooms.AddMember(r.ctx, m); err != nil {
			t.Fatal(err)
		}
	}
	r.connect(1, "owner")
	r.connect(3, "three")
	r.connect(5, "five")
	for range 10 {
		if got := r.online(); got != "[5:member 3:member 1:owner]" {
			t.Fatalf("在线成员应按加入时间排列（房主最后加入），实际 %s", got)
		}
	}
}

// 接入 WebSocket 的最后一道检查：查不到成员记录就不注册（路由层 memberOnly 之外的纵深防御，T-SEC-11 审查）
func TestConnectRejectsNonMembers(t *testing.T) {
	r := newPresenceRoom(t, 10)
	c := NewClient(r.hub, nil, r.roomID, 9, "intruder")
	if err := r.m.Connect(r.ctx, c); !errors.Is(err, ErrNotMember) {
		t.Fatalf("非成员接入应以 ErrNotMember 拒绝（WebSocketHandler 据此以 1008 关闭），实际 %v", err)
	}
	if r.hub.GetClient(r.roomID, 9) != nil {
		t.Fatal("非成员的连接被注册进了房间")
	}
}

// 控制权限以数据库里的成员记录为准，与在不在线无关
func TestControlPermissionComesFromMemberRecord(t *testing.T) {
	r := newPresenceRoom(t, 10)
	if err := r.join(2); err != nil {
		t.Fatal(err)
	}
	check := func(userID int64, want bool) {
		t.Helper()
		got, err := r.m.canControl(r.ctx, r.roomID, userID)
		if err != nil || got != want {
			t.Fatalf("用户 %d 的控制权限 = %v（err %v），应为 %v", userID, got, err, want)
		}
	}
	check(1, true) // 房主
	check(2, false)
	if err := r.m.GrantControl(r.ctx, r.roomID, 1, 2, true); err != nil {
		t.Fatal(err)
	}
	check(2, true)
	if _, err := r.m.canControl(r.ctx, r.roomID, 9); err == nil {
		t.Fatal("非成员应报“用户不在房间中”")
	}
}

// 转让房主后，房间里每个人都收到两人新的角色与控制权限，服务端按新的成员记录判断谁能切歌：
// 原来 role_update 只带角色，原房主的页面仍以为自己能切歌
func TestTransferOwnerAnnouncesRoleAndControl(t *testing.T) {
	r := newPresenceRoom(t, 10)
	if err := r.join(2); err != nil {
		t.Fatal(err)
	}
	clients := []*Client{r.connect(1, "owner"), r.connect(2, "member")}
	if err := r.m.TransferOwner(r.ctx, r.roomID, 1, 2); err != nil {
		t.Fatal(err)
	}

	want := map[int64]string{2: "owner/true", 1: "member/false"}
	for _, c := range clients {
		got := map[int64]string{}
		for len(got) < len(want) {
			msg := nextMessage(t, c)
			if msg.Type != MsgTypeRoleUpdate {
				continue // 接入时的上线通知
			}
			var data struct {
				UserID     int64  `json:"userId"`
				Role       string `json:"role"`
				CanControl *bool  `json:"canControl"`
			}
			if err := json.Unmarshal(msg.Data, &data); err != nil || data.CanControl == nil {
				t.Fatalf("role_update 应带 canControl，实际 %s", msg.Data)
			}
			got[data.UserID] = fmt.Sprintf("%s/%v", data.Role, *data.CanControl)
		}
		if !maps.Equal(got, want) {
			t.Fatalf("用户 %d 收到的角色变化 %v，应为 %v", c.UserID, got, want)
		}
	}
	for userID, can := range map[int64]bool{1: false, 2: true} {
		if got, err := r.m.canControl(r.ctx, r.roomID, userID); err != nil || got != can {
			t.Fatalf("转让后用户 %d 的控制权限 = %v（err %v），应为 %v", userID, got, err, can)
		}
	}
}
