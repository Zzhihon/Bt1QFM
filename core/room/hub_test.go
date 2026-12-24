package room

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"Bt1QFM/model"
)

const blockedAfter = 2 * time.Second

// mustReturn 在 d 内等待 f 返回，否则判定 Hub 卡死。
func mustReturn(t *testing.T, what string, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		f()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(blockedAfter):
		t.Fatalf("%s 阻塞超过 %v：RoomHub 疑似死锁", what, blockedAfter)
	}
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(blockedAfter)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("等待超时：%s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// startHub 先同步注册 clients 再启动 Run，确保"已移除"的断言不会在注册完成前空过。
func startHub(t *testing.T, tune func(h *RoomHub), clients ...func(h *RoomHub) *Client) (*RoomHub, []*Client) {
	t.Helper()
	h := NewRoomHub()
	if tune != nil {
		tune(h)
	}
	registered := make([]*Client, 0, len(clients))
	for _, newClient := range clients {
		c := newClient(h)
		h.registerClient(c)
		registered = append(registered, c)
	}
	go h.Run()
	t.Cleanup(h.Stop)
	return h, registered
}

func client(roomID string, userID int64) func(h *RoomHub) *Client {
	return func(h *RoomHub) *Client { return NewClient(h, nil, roomID, userID, "u") }
}

func isClosed(c *Client) bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.closed
}

// drain 丢弃客户端已收到的消息：注册时的 connected 通知、之后注册的人上线的宣布
func drain(clients ...*Client) {
	for _, c := range clients {
		for len(c.send) > 0 {
			<-c.send
		}
	}
}

// fillSendBuffer 把客户端的发送缓冲写满，模拟一个不再消费消息的慢客户端。
func fillSendBuffer(c *Client) {
	for c.trySend([]byte("x")) {
	}
}

// 回归：缓冲写满时 broadcastToRoom 曾在 Run 内部向无缓冲的 unregister 发送，整个 Hub 永久卡死。
func TestBroadcastToSlowClientDoesNotDeadlock(t *testing.T) {
	h, cs := startHub(t, nil, client("room-slow", 1))
	slow := cs[0]

	for i := 0; i < clientSendBuffer+10; i++ {
		mustReturn(t, "Broadcast", func() { h.Broadcast("room-slow", []byte("m"), 0, "") })
	}

	eventually(t, "慢客户端被移除", func() bool { return h.GetClient("room-slow", 1) == nil })
	eventually(t, "慢客户端的发送通道被关闭", func() bool { return isClosed(slow) })

	next := NewClient(h, nil, "room-slow", 2, "next")
	mustReturn(t, "移除慢客户端之后再 Register", func() { h.Register(next) })
	eventually(t, "新客户端注册成功", func() bool { return h.GetClient("room-slow", 2) == next })
}

// 回归：心跳超时曾在 Run 内部向 unregister 发送，同样会卡死 Hub。
func TestHeartbeatTimeoutDoesNotDeadlock(t *testing.T) {
	h, cs := startHub(t, func(h *RoomHub) {
		h.healthCheckInterval = 10 * time.Millisecond
		h.heartbeatTimeout = time.Millisecond
	}, client("room-hb", 1))
	stale := cs[0]

	eventually(t, "心跳超时的客户端被移除", func() bool { return h.GetClient("room-hb", 1) == nil })
	eventually(t, "心跳超时客户端的发送通道被关闭", func() bool { return isClosed(stale) })
	mustReturn(t, "心跳清理之后再 Register", func() { h.Register(NewClient(h, nil, "room-hb", 2, "next")) })
}

// 同一用户重连时旧连接被替换；旧连接的 ReadPump 稍后注销，不能把新连接一起删掉。
func TestLateUnregisterOfReplacedClientKeepsNewOne(t *testing.T) {
	const roomID = "room-replace"
	h := NewRoomHub()
	subs := GetSubscriptionManager()
	t.Cleanup(func() { subs.CleanupRoom(roomID) })

	oldConn := NewClient(h, nil, roomID, 7, "u")
	h.registerClient(oldConn)
	newConn := NewClient(h, nil, roomID, 7, "u")
	h.registerClient(newConn)

	if !isClosed(oldConn) {
		t.Fatal("被替换的旧连接应已关闭")
	}
	subs.Subscribe(roomID, newConn)
	subs.SetMaster(roomID, newConn)

	h.removeClient(oldConn) // 旧连接 ReadPump 退出时的注销

	if got := h.GetClient(roomID, 7); got != newConn {
		t.Fatalf("新连接被误删：GetClient = %p, want %p", got, newConn)
	}
	if n := len(h.GetRoomClients(roomID)); n != 1 {
		t.Fatalf("房间内应只剩新连接，实际 %d 个", n)
	}
	subs.mu.RLock()
	n := len(subs.subscribers[roomID])
	subs.mu.RUnlock()
	if n != 1 {
		t.Fatalf("新连接的播放订阅被误删：订阅数 = %d", n)
	}
	if isClosed(newConn) {
		t.Fatal("新连接不应被关闭")
	}

	// 房主在听歌模式下断线：订阅随连接移除；"房主在听歌模式"是房主的选择，重连后应继续生效
	h.removeClient(newConn)
	if subs.HasSubscribers(roomID) {
		t.Fatal("断线连接仍残留在订阅者中")
	}
	if !subs.IsMasterInListenMode(roomID) {
		t.Fatal("房主断线不应清除听歌模式发布者状态（见 RoomManager.LeaveRoom 的约定）")
	}
}

func TestBroadcastFiltersAndEvictsFullClients(t *testing.T) {
	const roomID = "room-filter"
	h := NewRoomHub()
	sender := NewClient(h, nil, roomID, 1, "sender")
	listener := NewClient(h, nil, roomID, 2, "listener")
	chatter := NewClient(h, nil, roomID, 3, "chatter")
	full := NewClient(h, nil, roomID, 4, "full")
	for _, c := range []*Client{sender, listener, chatter, full} {
		h.registerClient(c)
	}
	drain(sender, listener, chatter, full)
	listener.setMode(model.RoomModeListen)
	full.setMode(model.RoomModeListen)
	fillSendBuffer(full)

	mustReturn(t, "broadcastToRoom", func() {
		h.broadcastToRoom(&BroadcastMessage{RoomID: roomID, Message: []byte("song"), ExcludeID: 1, OnlyMode: model.RoomModeListen})
	})

	if h.GetClient(roomID, 4) != nil || !isClosed(full) {
		t.Fatal("缓冲已满的客户端应被移除并关闭")
	}
	// 只有 listen 模式成员收到广播；被移除的是 4 的最后一条连接，其余人都收到 4 离开（与广播的先后取决于遍历顺序）
	leave := `"type":"leave","roomId":"room-filter","userId":4`
	for c, want := range map[*Client][]string{listener: {"song", leave}, sender: {leave}, chatter: {leave}} {
		var got []string
		for len(c.send) > 0 {
			got = append(got, string(<-c.send))
		}
		slices.Sort(got)
		ok := len(got) == len(want)
		for i := 0; ok && i < len(got); i++ {
			ok = strings.Contains(got[i], want[i])
		}
		if !ok {
			t.Fatalf("用户 %d 应收到 %v，实际 %v", c.UserID, want, got)
		}
	}
}

func TestStoppedHubDoesNotBlockCallers(t *testing.T) {
	h := NewRoomHub()
	go h.Run()
	h.Stop()

	late := NewClient(h, nil, "room-stopped", 1, "late")
	mustReturn(t, "Stop 之后 Unregister", func() { h.Unregister(late) })
	mustReturn(t, "Stop 之后 Broadcast", func() {
		for i := 0; i < 1000; i++ {
			h.Broadcast("room-stopped", []byte("m"), 0, "")
		}
	})
	mustReturn(t, "Stop 之后 Register", func() { h.Register(late) })
}

// 回归：订阅管理器与 Hub 曾直接写 client.Send，和 close(client.Send) 并发时会 panic。
func TestConcurrentSendAndCloseDoesNotPanic(t *testing.T) {
	for round := 0; round < 50; round++ {
		c := NewClient(nil, nil, "room-race", 1, "u")
		var wg sync.WaitGroup
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for j := 0; j < 100; j++ {
					c.trySend([]byte("m"))
				}
			}()
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			c.closeSend()
			c.closeSend() // 幂等
		}()
		wg.Wait()
		if c.trySend([]byte("m")) {
			t.Fatal("关闭后的客户端不应再接受消息")
		}
	}
}

// 防回归约束：包内只有这些函数可以直接访问 Client.send。
// 其他地方必须走 trySend——直接 `c.send <-` 与 closeSend 并发会 panic，编译器在包内拦不住。
func TestOnlySendPrimitivesTouchSendChannel(t *testing.T) {
	allowed := map[string]bool{"NewClient": true, "trySend": true, "closeSend": true, "WritePump": true}

	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, file, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || allowed[fn.Name.Name] {
				continue
			}
			ast.Inspect(fn, func(n ast.Node) bool {
				if sel, ok := n.(*ast.SelectorExpr); ok && sel.Sel.Name == "send" {
					t.Errorf("%s: %s 直接访问了 .send，请改用 trySend", fset.Position(sel.Pos()), fn.Name.Name)
				}
				return true
			})
		}
	}
}

// 回归：重连后的连接默认是聊天模式，听歌模式成员会收不到 OnlyMode=listen 的切歌广播。
func TestReconnectedListenerKeepsReceivingListenBroadcasts(t *testing.T) {
	const roomID = "room-reconnect"
	subs := GetSubscriptionManager()
	t.Cleanup(func() { subs.CleanupRoom(roomID) })

	h := NewRoomHub()
	listener := NewClient(h, nil, roomID, 5, "u")
	restoreMode(listener, model.RoomModeListen)
	h.registerClient(listener)
	<-listener.send // connected 通知

	chatter := NewClient(h, nil, roomID, 6, "u")
	restoreMode(chatter, model.RoomModeChat)
	h.registerClient(chatter)
	drain(listener, chatter)

	h.broadcastToRoom(&BroadcastMessage{RoomID: roomID, Message: []byte("song_change"), OnlyMode: model.RoomModeListen})
	if len(listener.send) != 1 || len(chatter.send) != 0 {
		t.Fatalf("listen 成员应收到 1 条、chat 成员 0 条，实际 %d / %d", len(listener.send), len(chatter.send))
	}
	if !subs.HasSubscribers(roomID) {
		t.Fatal("听歌模式成员重连后应重新订阅播放状态")
	}
}
