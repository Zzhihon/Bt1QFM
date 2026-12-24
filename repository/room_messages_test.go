package repository

import (
	"context"
	"slices"
	"testing"
	"time"

	"Bt1QFM/db"
	"Bt1QFM/internal/testmysql"
	"Bt1QFM/model"
)

// 同一时刻写入的消息按 id 定先后：原来只按 created_at 排，并列时顺序由执行计划决定，
// 逐页读（OFFSET）会把同一条读两遍、另一条一次也读不到
func TestRoomMessagesWithSameTimeKeepInsertionOrder(t *testing.T) {
	testmysql.Use(t)
	ctx := context.Background()
	rooms := NewGormRoomRepository(db.GormDB)
	if err := rooms.Create(ctx, &model.Room{ID: "R1", Name: "room", OwnerID: 1, MaxMembers: 10, Status: "active"}); err != nil {
		t.Fatal(err)
	}
	at := time.Now().Truncate(time.Second)
	for _, content := range []string{"first", "second", "third"} {
		if err := rooms.CreateMessage(ctx, &model.RoomMessage{RoomID: "R1", UserID: 1, Content: content, MessageType: model.RoomMsgTypeText, CreatedAt: at}); err != nil {
			t.Fatal(err)
		}
	}

	var pages []string
	for offset := 0; offset < 3; offset++ {
		page, err := rooms.GetMessagesWithUser(ctx, "R1", 1, offset)
		if err != nil {
			t.Fatal(err)
		}
		if len(page) != 1 {
			t.Fatalf("第 %d 页应有 1 条，实际 %d 条", offset, len(page))
		}
		pages = append(pages, page[0].Content)
	}
	if want := []string{"third", "second", "first"}; !slices.Equal(pages, want) {
		t.Fatalf("逐页读到 %v，应为后写的在前 %v", pages, want)
	}
}
