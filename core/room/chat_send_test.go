package room

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"Bt1QFM/internal/testrepo"
	"Bt1QFM/model"
	"Bt1QFM/repository"

	gormmysql "gorm.io/driver/mysql"
	"gorm.io/gorm"
)

// unstoredMessages 的聊天记录写进一个连着已关闭连接池的 GORM 仓库：CreateMessage 返回 database/sql 的真实错误，
// 房间与成员照旧用内存替身
type unstoredMessages struct {
	*testrepo.Rooms
	messages repository.RoomRepository
}

func (u unstoredMessages) CreateMessage(ctx context.Context, msg *model.RoomMessage) error {
	return u.messages.CreateMessage(ctx, msg)
}

// 聊天存不进聊天记录时不广播，发送者收到“没有发出去”的提示，提示里带着原文（前端放回输入框）。
// 原来照常广播：在场的人看得到，之后进房或刷新的人在记录里找不到；SendMessage 的错误也一直是 nil
func TestChatNotBroadcastWhenNotStored(t *testing.T) {
	closed, err := sql.Open("mysql", "user:pass@tcp(127.0.0.1:1)/none")
	if err != nil {
		t.Fatal(err)
	}
	closed.Close()
	gdb, err := gorm.Open(gormmysql.New(gormmysql.Config{Conn: closed, SkipInitializeWithVersion: true}), &gorm.Config{DisableAutomaticPing: true})
	if err != nil {
		t.Fatal(err)
	}

	r := newPresenceRoom(t, 10)
	r.m.repo = unstoredMessages{Rooms: r.rooms, messages: repository.NewGormRoomRepository(gdb)}
	owner := r.connect(1, "owner")
	if err := r.join(2); err != nil {
		t.Fatal(err)
	}
	other := r.connect(2, "other")
	nextMessage(t, owner) // 成员 2 上线的通知

	data, _ := json.Marshal(ChatData{Content: "hello"})
	r.m.HandleMessage(r.ctx, owner, &WSMessage{Type: MsgTypeChat, RoomID: r.roomID, Data: data})

	msg := nextMessage(t, owner)
	var notice NoticeData
	if msg.Type != MsgTypeNotice || json.Unmarshal(msg.Data, &notice) != nil || !strings.Contains(notice.Content, "没有发出去") || notice.Draft != "hello" {
		t.Fatalf("发送者应收到带着原文 hello 的“没有发出去”提示，实际 %s %s", msg.Type, msg.Data)
	}
	noMessage(t, other, 200*time.Millisecond, "存不进聊天记录的消息不广播")
}
