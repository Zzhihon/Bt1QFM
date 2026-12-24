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

// ListMembers 只取指定用户的成员记录，已离开的不算：原来读出房间里来过的全部成员（记录从不删除），
// 进房与每次重连都要读一遍，再在内存里挑出在线的几个
func TestListMembersReturnsOnlyRequestedUsers(t *testing.T) {
	testmysql.Use(t)
	ctx := context.Background()
	rooms := NewGormRoomRepository(db.GormDB)
	if err := rooms.Create(ctx, &model.Room{ID: "R1", Name: "room", OwnerID: 1, MaxMembers: 10, Status: "active"}); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	for _, m := range []*model.RoomMember{
		{RoomID: "R1", UserID: 1, Role: model.RoomRoleOwner, JoinedAt: now},
		{RoomID: "R1", UserID: 2, Role: model.RoomRoleMember, JoinedAt: now},
		{RoomID: "R1", UserID: 3, Role: model.RoomRoleMember, JoinedAt: now},
		{RoomID: "R1", UserID: 4, Role: model.RoomRoleMember, JoinedAt: now, LeftAt: &now},
	} {
		if err := rooms.AddMember(ctx, m); err != nil {
			t.Fatal(err)
		}
	}

	members, err := rooms.ListMembers(ctx, "R1", []int64{1, 3, 4})
	if err != nil {
		t.Fatal(err)
	}
	var users []int64
	for _, m := range members {
		users = append(users, m.UserID)
	}
	slices.Sort(users)
	if !slices.Equal(users, []int64{1, 3}) {
		t.Fatalf("应只取在线的 1、3（4 已离开，2 不在名单里），实际 %v", users)
	}
}
