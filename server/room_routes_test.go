package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"Bt1QFM/cache"
	"Bt1QFM/core/auth"
	"Bt1QFM/core/room"
	"Bt1QFM/internal/testredis"
	"Bt1QFM/internal/testrepo"
	"Bt1QFM/model"
	"Bt1QFM/repository"

	"github.com/gorilla/mux"
	"github.com/gorilla/websocket"
)

// 房间接口经与 server.go 相同的路由与认证中间件访问。房间、成员与聊天记录用内存替身 testrepo.Rooms（本机没有可用的 MySQL），
// 歌单走真实 Redis（ADR 0001），谁在线取自真实运行的 hub。

// roomRoutes 启动挂着房间路由的真实 HTTP 服务；hub 也真实运行，WebSocket 能真正接入
type roomRoutes struct {
	router *mux.Router
	srv    *httptest.Server
	hub    *room.RoomHub
	tokens *auth.Tokens
	users  *testrepo.Users
}

func newRoomRoutes(t *testing.T, repo repository.RoomRepository) *roomRoutes {
	t.Helper()
	hub := room.NewRoomHub()
	go hub.Run()
	t.Cleanup(hub.Stop)

	tokens := auth.NewTokens("test-secret")
	router := mux.NewRouter()
	manager := room.NewRoomManager(repo, cache.NewRoomCache(), hub, nil, nil)
	users := testrepo.NewUsers()
	RegisterRoomRoutes(router, NewRoomHandler(manager, users), authenticator{tokens: tokens}.Require)
	srv := httptest.NewServer(router)
	t.Cleanup(srv.Close)
	return &roomRoutes{router: router, srv: srv, hub: hub, tokens: tokens, users: users}
}

// token 为用户签发令牌，同时把这个用户写进用户表（用户名与令牌里的相同）
func (rr *roomRoutes) token(t *testing.T, userID int64, username string) string {
	t.Helper()
	rr.users.Put(model.User{ID: userID, Username: username})
	token, err := rr.tokens.Issue(userID, username)
	if err != nil {
		t.Fatal(err)
	}
	return token
}

func (rr *roomRoutes) do(t *testing.T, token, method, path, body string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(method, rr.srv.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(raw)
}

// memberRoutes 列出路由表里所有带 {room_id} 的路由（方法 + 路径模板）；WebSocket 路由不限方法，按 GET 记
func (rr *roomRoutes) memberRoutes(t *testing.T) [][2]string {
	t.Helper()
	var out [][2]string
	err := rr.router.Walk(func(route *mux.Route, _ *mux.Router, _ []*mux.Route) error {
		tpl, err := route.GetPathTemplate()
		if err != nil || !strings.Contains(tpl, "{room_id}") {
			return nil
		}
		methods, err := route.GetMethods()
		if err != nil {
			methods = []string{http.MethodGet}
		}
		for _, m := range methods {
			out = append(out, [2]string{m, tpl})
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// dial 按前端的方式接入房间 WebSocket：token 放在 query 里
func (rr *roomRoutes) dial(token, roomID, query string) (*websocket.Conn, int, error) {
	url := "ws" + strings.TrimPrefix(rr.srv.URL, "http") + "/ws/room/" + roomID + "?token=" + token + query
	conn, resp, err := websocket.DefaultDialer.Dial(url, nil)
	status := 0
	if resp != nil {
		status = resp.StatusCode
	}
	return conn, status, err
}

// 回归 T-SEC-11：房间号只有 6 位、可以枚举。房间里的聊天记录、歌单、播放状态与 WebSocket 只对成员开放，
// 房间不存在与不是成员一样回 403，枚举的人分辨不出哪个房间号有效。
func TestRoomRoutesOnlyServeMembers(t *testing.T) {
	testredis.Use(t, &cache.RedisClient)
	ctx := context.Background()
	roomID := fmt.Sprintf("sec11-%d", time.Now().UnixNano()) // CI 的 Redis 是共用的
	missingRoomID := roomID + "-missing"
	t.Cleanup(func() { cache.NewRoomCache().ClearRoom(ctx, roomID) })

	const ownerID, intruderID = 1, 9
	repo := testrepo.NewRooms()
	repo.AddRoom(roomID, ownerID, 10)
	repo.AddMessage(&model.RoomMessageWithUser{RoomID: roomID, UserID: ownerID, Content: "secret"})
	rr := newRoomRoutes(t, repo)
	owner := rr.token(t, ownerID, "owner")
	intruder := rr.token(t, intruderID, "intruder")

	// 按路由表逐条访问：以后新增的 {room_id} 路由忘了经过成员校验，这里也会失败
	routes := rr.memberRoutes(t)
	if len(routes) < 6 {
		t.Fatalf("路由表里只找到 %d 条 {room_id} 路由：%v", len(routes), routes)
	}
	for _, id := range []string{roomID, missingRoomID} {
		for _, rt := range routes {
			path := strings.Replace(rt[1], "{room_id}", id, 1)
			status, body := rr.do(t, intruder, rt[0], path, `{"songId":"netease_1","name":"intruder song"}`)
			if status != http.StatusForbidden || strings.Contains(body, "secret") {
				t.Errorf("非成员 %s %s：status=%d body=%q，应为 403", rt[0], path, status, body)
			}
		}
		if conn, status, err := rr.dial(intruder, id, ""); err == nil || status != http.StatusForbidden {
			if conn != nil {
				conn.Close()
			}
			t.Errorf("非成员接入 %s 的 WebSocket：status=%d err=%v，应在升级前回 403", id, status, err)
		}
	}
	if status, body := rr.do(t, owner, http.MethodGet, "/api/rooms/"+roomID+"/playlist", ""); status != http.StatusOK || strings.Contains(body, "intruder song") {
		t.Fatalf("非成员的加歌请求改动了歌单：status=%d body=%q", status, body)
	}
	if rr.hub.GetClient(roomID, intruderID) != nil {
		t.Fatal("非成员的连接被注册进了房间")
	}

	// 成员照常使用
	for _, rt := range []struct{ method, path, body string }{
		{http.MethodGet, "", ""},
		{http.MethodGet, "/playlist", ""},
		{http.MethodGet, "/playback", ""},
		{http.MethodGet, "/messages", ""},
		{http.MethodPost, "/playlist", `{"songId":"netease_2","name":"owner song"}`},
	} {
		status, body := rr.do(t, owner, rt.method, "/api/rooms/"+roomID+rt.path, rt.body)
		if status != http.StatusOK {
			t.Errorf("成员 %s /api/rooms/%s%s：status=%d body=%q，应为 200", rt.method, roomID, rt.path, status, body)
		}
	}
	if _, body := rr.do(t, owner, http.MethodGet, "/api/rooms/"+roomID+"/messages", ""); !strings.Contains(body, "secret") {
		t.Errorf("成员读不到聊天记录：%q", body)
	}
	conn, status, err := rr.dial(owner, roomID, "")
	if err != nil {
		t.Fatalf("成员接入 WebSocket 失败：status=%d err=%v", status, err)
	}
	defer conn.Close()
	conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, raw, err := conn.ReadMessage(); err != nil || !strings.Contains(string(raw), string(room.MsgTypeConnectionState)) {
		t.Fatalf("成员接入后应先收到连接状态：%q err=%v", raw, err)
	}
	if rr.hub.GetClient(roomID, ownerID) == nil {
		t.Fatal("成员的连接没有注册进房间")
	}
}

// 回归 T-REL-31：令牌 7 天有效，里面的用户名在改名后就过时了。接入房间时按 ID 从库里读用户名：
// 别人收到的上线广播、房间信息里的在线成员都是改过的名字，不是令牌里的旧名字
func TestRoomShowsRenamedUserByCurrentName(t *testing.T) {
	testredis.Use(t, &cache.RedisClient)
	ctx := context.Background()
	roomID := fmt.Sprintf("rel31-%d", time.Now().UnixNano()) // CI 的 Redis 是共用的
	t.Cleanup(func() { cache.NewRoomCache().ClearRoom(ctx, roomID) })

	const ownerID, renamedID = 1, 2
	repo := testrepo.NewRooms()
	repo.AddRoom(roomID, ownerID, 10)
	repo.AddMember(ctx, &model.RoomMember{RoomID: roomID, UserID: renamedID, Role: model.RoomRoleMember, Mode: model.RoomModeChat, JoinedAt: time.Now()})
	rr := newRoomRoutes(t, repo)
	owner := rr.token(t, ownerID, "owner")
	renamed := rr.token(t, renamedID, "old-name")
	rr.users.Put(model.User{ID: renamedID, Username: "new-name"}) // 登录之后改了名

	watcher, status, err := rr.dial(owner, roomID, "")
	if err != nil {
		t.Fatalf("房主接入失败：status=%d err=%v", status, err)
	}
	defer watcher.Close()
	readUntil := func(conn *websocket.Conn, msgType room.MessageType) room.WSMessage {
		t.Helper()
		conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		for {
			var msg room.WSMessage
			if err := conn.ReadJSON(&msg); err != nil {
				t.Fatalf("等 %s 消息：%v", msgType, err)
			}
			if msg.Type == msgType {
				return msg
			}
		}
	}
	readUntil(watcher, room.MsgTypeConnectionState)

	conn, status, err := rr.dial(renamed, roomID, "")
	if err != nil {
		t.Fatalf("改名的成员接入失败：status=%d err=%v", status, err)
	}
	defer conn.Close()
	readUntil(conn, room.MsgTypeConnectionState)

	if join := readUntil(watcher, room.MsgTypeJoin); join.UserID != renamedID || join.Username != "new-name" {
		t.Errorf("上线广播：userId=%d username=%q，应为 %d new-name", join.UserID, join.Username, renamedID)
	}
	_, body := rr.do(t, owner, http.MethodGet, "/api/rooms/"+roomID, "")
	if !strings.Contains(body, `"username":"new-name"`) || strings.Contains(body, "old-name") {
		t.Errorf("房间信息里的在线成员应是改过的名字：%s", body)
	}
}

// 回归 T-WEB-39：解散只改房间状态、不删成员记录，断线期间房间被解散的成员重连时，升级前的成员检查照样通过。
// Connect 要以 room.CloseRoomClosed 关闭这条连接（前端据此不再重连、按解散处理），也不能把它注册进已解散的房间
func TestReconnectToDisbandedRoomIsClosedWithRoomClosed(t *testing.T) {
	testredis.Use(t, &cache.RedisClient) // 解散时清理房间缓存
	ctx := context.Background()
	roomID := fmt.Sprintf("web39-%d", time.Now().UnixNano()) // CI 的 Redis 是共用的
	t.Cleanup(func() { cache.NewRoomCache().ClearRoom(ctx, roomID) })

	const ownerID, memberID = 1, 2
	repo := testrepo.NewRooms()
	repo.AddRoom(roomID, ownerID, 10)
	repo.AddMember(ctx, &model.RoomMember{RoomID: roomID, UserID: memberID, Role: model.RoomRoleMember, Mode: model.RoomModeListen, JoinedAt: time.Now()})
	rr := newRoomRoutes(t, repo)
	owner := rr.token(t, ownerID, "owner")
	member := rr.token(t, memberID, "member")

	if status, body := rr.do(t, owner, http.MethodPost, "/api/rooms/disband", fmt.Sprintf(`{"roomId":%q}`, roomID)); status != http.StatusOK {
		t.Fatalf("房主解散房间：status=%d body=%q", status, body)
	}

	conn, status, err := rr.dial(member, roomID, "")
	if err != nil {
		t.Fatalf("成员记录还在，升级应当成功、随后由 Connect 关闭：status=%d err=%v", status, err)
	}
	defer conn.Close()
	conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	_, raw, err := conn.ReadMessage()
	var closed *websocket.CloseError
	if !errors.As(err, &closed) || closed.Code != room.CloseRoomClosed {
		t.Fatalf("接入已解散的房间应以 %d 关闭，实际收到 %q err=%v", room.CloseRoomClosed, raw, err)
	}
	if rr.hub.GetClient(roomID, memberID) != nil {
		t.Fatal("接入已解散房间的连接被注册进了房间")
	}
}

// 回归 T-ROOM-11：解散后，连着的成员先收到解散消息、再被以 room.CloseRoomClosed 断开（不处理解散消息的客户端也留不下来）；
// 带 {room_id} 的 HTTP 接口对原成员回 404（成员记录还在），对非成员照旧回 403；加歌不会重新写出这个房间的 Redis 歌单
func TestDisbandDisconnectsMembersAndClosesRoomRoutes(t *testing.T) {
	testredis.Use(t, &cache.RedisClient)
	ctx := context.Background()
	roomID := fmt.Sprintf("room11-%d", time.Now().UnixNano()) // CI 的 Redis 是共用的
	t.Cleanup(func() { cache.NewRoomCache().ClearRoom(ctx, roomID) })

	const ownerID, memberID, intruderID = 1, 2, 9
	repo := testrepo.NewRooms()
	repo.AddRoom(roomID, ownerID, 10)
	repo.AddMember(ctx, &model.RoomMember{RoomID: roomID, UserID: memberID, Role: model.RoomRoleMember, Mode: model.RoomModeChat, JoinedAt: time.Now()})
	rr := newRoomRoutes(t, repo)
	owner := rr.token(t, ownerID, "owner")
	member := rr.token(t, memberID, "member")
	intruder := rr.token(t, intruderID, "intruder")

	conn, status, err := rr.dial(member, roomID, "")
	if err != nil {
		t.Fatalf("成员接入 WebSocket 失败：status=%d err=%v", status, err)
	}
	defer conn.Close()
	conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, raw, err := conn.ReadMessage(); err != nil || !strings.Contains(string(raw), string(room.MsgTypeConnectionState)) {
		t.Fatalf("成员接入后应先收到连接状态：%q err=%v", raw, err)
	}

	if status, body := rr.do(t, owner, http.MethodPost, "/api/rooms/disband", fmt.Sprintf(`{"roomId":%q}`, roomID)); status != http.StatusOK {
		t.Fatalf("房主解散房间：status=%d body=%q", status, body)
	}
	_, raw, err := conn.ReadMessage()
	if err != nil || !strings.Contains(string(raw), string(room.MsgTypeRoomDisband)) {
		t.Fatalf("解散后成员应先收到解散消息：%q err=%v", raw, err)
	}
	_, raw, err = conn.ReadMessage()
	var closed *websocket.CloseError
	if !errors.As(err, &closed) || closed.Code != room.CloseRoomClosed {
		t.Fatalf("解散消息之后应以 %d 断开，实际收到 %q err=%v", room.CloseRoomClosed, raw, err)
	}
	for deadline := time.Now().Add(2 * time.Second); rr.hub.GetClient(roomID, memberID) != nil; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("解散后成员的连接仍留在 hub 里")
		}
	}

	for _, rt := range rr.memberRoutes(t) {
		if strings.HasPrefix(rt[1], "/ws/") {
			continue // WebSocket 由 TestReconnectToDisbandedRoomIsClosedWithRoomClosed 覆盖
		}
		path := strings.Replace(rt[1], "{room_id}", roomID, 1)
		for _, c := range []struct {
			who   string
			token string
			want  int
		}{{"原成员", member, http.StatusNotFound}, {"非成员", intruder, http.StatusForbidden}} {
			if status, body := rr.do(t, c.token, rt[0], path, `{"songId":"netease_1","name":"after disband"}`); status != c.want {
				t.Errorf("%s %s %s：status=%d body=%q，应为 %d", c.who, rt[0], path, status, body, c.want)
			}
		}
	}
	if playlist, err := cache.NewRoomCache().GetRoomPlaylist(ctx, roomID); err != nil || len(playlist) != 0 {
		t.Fatalf("解散后的加歌请求重新写出了房间歌单：%v err=%v", playlist, err)
	}
}

// brokenUserRooms 在列出“我的房间”时报一个带数据库地址的错误，其余照 testrepo.Rooms
type brokenUserRooms struct{ *testrepo.Rooms }

func (brokenUserRooms) GetUserRooms(context.Context, int64) ([]*model.UserRoomInfo, error) {
	return nil, errors.New("dial tcp 10.0.0.5:3306: connect: connection refused")
}

// 房间接口按 core/room 的错误类别回状态码，内部错误回 500 与固定文案（T-API-05）。原来每个处理函数把
// err.Error() 配一个写死的状态码：加入不存在的房间、非房主解散都回 400，数据库出错时回 400 或 404 并带出原文
func TestRoomErrorsMapToStatusCodes(t *testing.T) {
	testredis.Use(t, &cache.RedisClient)
	roomID := fmt.Sprintf("api05-%d", time.Now().UnixNano()) // CI 的 Redis 是共用的
	fullRoomID := roomID + "-full"
	t.Cleanup(func() {
		cache.NewRoomCache().ClearRoom(context.Background(), roomID)
		cache.NewRoomCache().ClearRoom(context.Background(), fullRoomID)
	})
	repo := brokenUserRooms{testrepo.NewRooms()}
	repo.AddRoom(roomID, 1, 10)
	repo.AddRoom(fullRoomID, 1, 0) // 上限 0：任何新成员都进不去
	rr := newRoomRoutes(t, repo)
	owner, stranger := rr.token(t, 1, "owner"), rr.token(t, 9, "stranger")

	for _, tc := range []struct {
		name, token, method, path, body string
		status                          int
		text                            string
	}{
		{"加入不存在的房间", stranger, http.MethodPost, "/api/rooms/join", `{"roomId":"` + roomID + `-missing"}`, http.StatusNotFound, "房间不存在或已解散"},
		{"加入已满的房间", stranger, http.MethodPost, "/api/rooms/join", `{"roomId":"` + fullRoomID + `"}`, http.StatusConflict, "房间已满"},
		{"不是房主解散房间", stranger, http.MethodPost, "/api/rooms/disband", `{"roomId":"` + roomID + `"}`, http.StatusForbidden, "只有房主可以解散房间"},
		{"不是成员切换模式", stranger, http.MethodPost, "/api/rooms/mode", `{"roomId":"` + roomID + `","mode":"listen"}`, http.StatusForbidden, "用户不是房间成员"},
		{"无效的模式", owner, http.MethodPost, "/api/rooms/mode", `{"roomId":"` + roomID + `","mode":"karaoke"}`, http.StatusBadRequest, "无效的模式: karaoke"},
		{"授权给不是成员的人", owner, http.MethodPost, "/api/rooms/control", `{"roomId":"` + roomID + `","targetUserId":9,"canControl":true}`, http.StatusBadRequest, "目标用户不是房间成员"},
		{"数据库出错", owner, http.MethodGet, "/api/rooms/my", "", http.StatusInternalServerError, "获取房间列表失败"},
	} {
		status, body := rr.do(t, tc.token, tc.method, tc.path, tc.body)
		if status != tc.status || strings.TrimSpace(body) != tc.text {
			t.Errorf("%s：应回 %d %q，实际 %d %q", tc.name, tc.status, tc.text, status, strings.TrimSpace(body))
		}
	}
}

// 回归 T-ROOM-14：删歌、拖动排序原来只经 WebSocket 发出，服务端出错时什么都不回，前端照样提示成功。
// 现在经 HTTP 按结果回应：歌单已被别人改过回 409、什么都不动；没有切歌权限回 403；房主授权后可以删
func TestRoomPlaylistRemoveAndReorderOverHTTP(t *testing.T) {
	testredis.Use(t, &cache.RedisClient)
	ctx := context.Background()
	roomID := fmt.Sprintf("room14-%d", time.Now().UnixNano()) // CI 的 Redis 是共用的
	t.Cleanup(func() { cache.NewRoomCache().ClearRoom(ctx, roomID) })

	const ownerID, memberID = 1, 2
	repo := testrepo.NewRooms()
	repo.AddRoom(roomID, ownerID, 10)
	repo.AddMember(ctx, &model.RoomMember{RoomID: roomID, UserID: memberID, Role: model.RoomRoleMember, Mode: model.RoomModeChat})
	rr := newRoomRoutes(t, repo)
	owner, member := rr.token(t, ownerID, "owner"), rr.token(t, memberID, "member")
	playlist := "/api/rooms/" + roomID + "/playlist"
	songs := func() string {
		t.Helper()
		status, body := rr.do(t, owner, http.MethodGet, playlist, "")
		if status != http.StatusOK {
			t.Fatalf("取歌单：%d %s", status, body)
		}
		var items []cache.PlaylistItem
		if err := json.Unmarshal([]byte(body), &items); err != nil {
			t.Fatal(err)
		}
		ids := make([]string, len(items))
		for i, item := range items {
			ids[i] = fmt.Sprintf("%s@%d", item.SongID, item.Position)
		}
		return strings.Join(ids, ",")
	}
	for _, id := range []string{"netease_a", "netease_b", "netease_c"} {
		if status, body := rr.do(t, owner, http.MethodPost, playlist, `{"songId":"`+id+`","name":"`+id+`"}`); status != http.StatusOK {
			t.Fatalf("加歌 %s：%d %s", id, status, body)
		}
	}

	for _, step := range []struct {
		name, token, method, path, body string
		status                          int
		after                           string
	}{
		{"拖动第 0 首到第 2 首", owner, http.MethodPut, playlist, `{"fromIndex":0,"toIndex":2,"songId":"netease_a"}`, http.StatusOK, "netease_b@0,netease_c@1,netease_a@2"},
		{"按过时的歌单拖动", owner, http.MethodPut, playlist, `{"fromIndex":0,"toIndex":1,"songId":"netease_a"}`, http.StatusConflict, "netease_b@0,netease_c@1,netease_a@2"},
		{"拖动越界", owner, http.MethodPut, playlist, `{"fromIndex":0,"toIndex":9,"songId":"netease_b"}`, http.StatusConflict, "netease_b@0,netease_c@1,netease_a@2"},
		{"拖动不带 songId", owner, http.MethodPut, playlist, `{"fromIndex":0,"toIndex":1}`, http.StatusBadRequest, "netease_b@0,netease_c@1,netease_a@2"},
		{"按过时的歌单删歌", owner, http.MethodDelete, playlist + "?position=0&songId=netease_a", "", http.StatusConflict, "netease_b@0,netease_c@1,netease_a@2"},
		{"删歌不带 songId", owner, http.MethodDelete, playlist + "?position=0", "", http.StatusBadRequest, "netease_b@0,netease_c@1,netease_a@2"},
		{"没有切歌权限的成员删歌", member, http.MethodDelete, playlist + "?position=0&songId=netease_b", "", http.StatusForbidden, "netease_b@0,netease_c@1,netease_a@2"},
		{"没有切歌权限的成员拖动", member, http.MethodPut, playlist, `{"fromIndex":0,"toIndex":1,"songId":"netease_b"}`, http.StatusForbidden, "netease_b@0,netease_c@1,netease_a@2"},
		{"房主删第 2 首", owner, http.MethodDelete, playlist + "?position=2&songId=netease_a", "", http.StatusOK, "netease_b@0,netease_c@1"},
		{"房主授权成员", owner, http.MethodPost, "/api/rooms/control", `{"roomId":"` + roomID + `","targetUserId":2,"canControl":true}`, http.StatusOK, "netease_b@0,netease_c@1"},
		{"被授权的成员删第 0 首", member, http.MethodDelete, playlist + "?position=0&songId=netease_b", "", http.StatusOK, "netease_c@0"},
	} {
		if status, body := rr.do(t, step.token, step.method, step.path, step.body); status != step.status {
			t.Errorf("%s：%d %s，want %d", step.name, status, strings.TrimSpace(body), step.status)
		}
		if got := songs(); got != step.after {
			t.Fatalf("%s 之后歌单是 %s，want %s", step.name, got, step.after)
		}
	}
}
