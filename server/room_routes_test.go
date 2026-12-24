package server

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"Bt1QFM/cache"
	"Bt1QFM/core/auth"
	"Bt1QFM/core/room"
	"Bt1QFM/internal/testredis"
	"Bt1QFM/model"
	"Bt1QFM/repository"

	"github.com/gorilla/mux"
	"github.com/gorilla/websocket"
)

// 房间接口经与 server.go 相同的路由与认证中间件访问。房间、成员与聊天记录用内存替身（本机没有可用的 MySQL），
// 歌单与在线成员走真实 Redis（ADR 0001）。

type memoryRoomRepo struct {
	repository.RoomRepository // 其余方法这些测试用不到：被调用即 panic，说明请求走到了预期之外

	mu       sync.Mutex
	rooms    map[string]*model.Room
	members  map[string][]int64
	messages map[string][]*model.RoomMessageWithUser
}

func (m *memoryRoomRepo) GetByID(_ context.Context, id string) (*model.Room, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.rooms[id], nil
}

func (m *memoryRoomRepo) GetMember(_ context.Context, roomID string, userID int64) (*model.RoomMember, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, id := range m.members[roomID] {
		if id == userID {
			return &model.RoomMember{RoomID: roomID, UserID: userID, Mode: model.RoomModeChat}, nil
		}
	}
	return nil, nil
}

func (m *memoryRoomRepo) GetMessagesWithUser(_ context.Context, roomID string, _, _ int) ([]*model.RoomMessageWithUser, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.messages[roomID], nil
}

// roomRoutes 启动挂着房间路由的真实 HTTP 服务；hub 也真实运行，WebSocket 能真正接入
type roomRoutes struct {
	router *mux.Router
	srv    *httptest.Server
	hub    *room.RoomHub
	tokens *auth.Tokens
}

func newRoomRoutes(t *testing.T, repo *memoryRoomRepo) *roomRoutes {
	t.Helper()
	hub := room.NewRoomHub()
	go hub.Run()
	t.Cleanup(hub.Stop)

	tokens := auth.NewTokens("test-secret")
	router := mux.NewRouter()
	manager := room.NewRoomManager(repo, cache.NewRoomCache(), hub, nil, nil)
	RegisterRoomRoutes(router, NewRoomHandler(manager), authenticator{tokens: tokens}.Require)
	srv := httptest.NewServer(router)
	t.Cleanup(srv.Close)
	return &roomRoutes{router: router, srv: srv, hub: hub, tokens: tokens}
}

func (rr *roomRoutes) token(t *testing.T, userID int64, username string) string {
	t.Helper()
	token, err := rr.tokens.Issue(auth.Identity{UserID: userID, Username: username})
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
	repo := &memoryRoomRepo{
		rooms:    map[string]*model.Room{roomID: {ID: roomID, Name: "r", OwnerID: ownerID, Status: model.RoomStatusActive}},
		members:  map[string][]int64{roomID: {ownerID}},
		messages: map[string][]*model.RoomMessageWithUser{roomID: {{RoomID: roomID, UserID: ownerID, Content: "secret"}}},
	}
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
