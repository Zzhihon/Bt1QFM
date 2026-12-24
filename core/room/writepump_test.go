package room

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"Bt1QFM/model"

	"github.com/gorilla/websocket"
)

// 回归：WritePump 曾把发送队列里积压的消息用换行拼成一帧，前端对整帧 JSON.parse 失败，几条消息一起丢掉。
// 经真实的 WebSocket 连接，先积压三条消息再启动 WritePump，客户端要收到三帧，每帧是一条完整的 JSON 消息。
func TestWritePumpSendsOneMessagePerFrame(t *testing.T) {
	queued := []string{`{"type":"role_update","userId":1}`, `{"type":"role_update","userId":2}`, `{"type":"pong"}`}
	upgrader := websocket.Upgrader{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			t.Errorf("升级失败: %v", err)
			return
		}
		c := NewClient(nil, conn, "room-frames", 1, "u")
		for _, msg := range queued {
			if !c.trySend([]byte(msg)) {
				t.Errorf("投递 %s 失败", msg)
			}
		}
		go c.WritePump()
	}))
	t.Cleanup(srv.Close)

	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	for i, want := range queued {
		_, frame, err := conn.ReadMessage()
		if err != nil {
			t.Fatalf("读第 %d 帧失败: %v", i+1, err)
		}
		if !json.Valid(frame) || string(frame) != want {
			t.Fatalf("第 %d 帧应为一条消息 %s，实际 %q", i+1, want, frame)
		}
	}
}

// 前端允许发的最长一条聊天（model.ChatMessageMaxLength 个字符），JSON 转义后最长的写法（控制字符写成 \u00XX）
// 也要能读进来、交给处理函数，而不是被读上限挡下、以 1009 断开连接。原来上限是 4 KB，约 1360 个汉字就断开
func TestReadPumpAcceptsLongestChatMessage(t *testing.T) {
	hub := NewRoomHub()
	go hub.Run()
	t.Cleanup(hub.Stop) // 停止后 ReadPump 退出时的 Unregister 直接返回
	handled := make(chan *WSMessage, 1)
	upgrader := websocket.Upgrader{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			t.Errorf("升级失败: %v", err)
			return
		}
		c := NewClient(hub, conn, "room-long", 1, "u")
		go c.ReadPump(context.Background(), func(_ context.Context, _ *Client, msg *WSMessage) { handled <- msg })
	}))
	t.Cleanup(srv.Close)

	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	data, _ := json.Marshal(ChatData{Content: strings.Repeat("\x01", model.ChatMessageMaxLength)})
	frame, _ := json.Marshal(WSMessage{Type: MsgTypeChat, RoomID: "room-long", Data: data})
	if err := conn.WriteMessage(websocket.TextMessage, frame); err != nil {
		t.Fatal(err)
	}

	select {
	case msg := <-handled:
		var chat ChatData
		if err := json.Unmarshal(msg.Data, &chat); err != nil || len(chat.Content) != model.ChatMessageMaxLength {
			t.Fatalf("处理函数收到的内容不完整：%d 个字符，err=%v", len(chat.Content), err)
		}
	case <-time.After(3 * time.Second):
		conn.SetReadDeadline(time.Now().Add(time.Second))
		_, _, readErr := conn.ReadMessage()
		t.Fatalf("%d 字节的一帧没有交给处理函数（连接：%v）", len(frame), readErr)
	}
}

// 处理一条消息时 panic 只让这一条失败：发送者收到提示，连接照常，下一条照常处理。
// 原来 panic 从 ReadPump 的协程一路向上，没有 recover，整个进程退出
func TestReadPumpSurvivesPanickingHandler(t *testing.T) {
	hub := NewRoomHub()
	go hub.Run()
	t.Cleanup(hub.Stop)
	handled := make(chan string, 2)
	upgrader := websocket.Upgrader{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			t.Errorf("升级失败: %v", err)
			return
		}
		c := NewClient(hub, conn, "room-panic", 1, "u")
		go c.WritePump()
		go c.ReadPump(context.Background(), func(_ context.Context, _ *Client, msg *WSMessage) {
			var chat ChatData
			json.Unmarshal(msg.Data, &chat)
			if chat.Content == "boom" {
				panic("处理时出了意外")
			}
			handled <- chat.Content
		})
	}))
	t.Cleanup(srv.Close)

	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	send := func(content string) {
		t.Helper()
		data, _ := json.Marshal(ChatData{Content: content})
		frame, _ := json.Marshal(WSMessage{Type: MsgTypeChat, RoomID: "room-panic", Data: data})
		if err := conn.WriteMessage(websocket.TextMessage, frame); err != nil {
			t.Fatal(err)
		}
	}

	send("boom")
	conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	_, frame, err := conn.ReadMessage()
	if err != nil {
		t.Fatalf("panic 之后应收到提示，连接却断了：%v", err)
	}
	var msg WSMessage
	var notice NoticeData
	if json.Unmarshal(frame, &msg) != nil || msg.Type != MsgTypeNotice || json.Unmarshal(msg.Data, &notice) != nil || notice.Content != "这条操作没有完成，请重试" {
		t.Fatalf("应收到“这条操作没有完成”的提示，实际 %s", frame)
	}

	send("ok")
	select {
	case content := <-handled:
		if content != "ok" {
			t.Fatalf("下一条应照常处理，实际处理了 %q", content)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("panic 之后的下一条没有交给处理函数")
	}
}
