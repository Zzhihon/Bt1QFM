package room

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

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
