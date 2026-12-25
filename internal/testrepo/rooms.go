// Package testrepo 给测试提供仓库接口的内存替身（本机与 CI 都没有可用的 MySQL 时，房间逻辑仍能测）。只供测试使用。
package testrepo

import (
	"context"
	"slices"
	"sync"
	"time"

	"Bt1QFM/model"
	"Bt1QFM/repository"
)

// Rooms 是 repository.RoomRepository 的内存替身，覆盖房间、成员与聊天记录的读写。
// 其余方法没有实现：被调用即 panic，说明被测代码走到了测试预期之外的路径。
type Rooms struct {
	repository.RoomRepository

	mu       sync.Mutex
	rooms    map[string]*model.Room
	members  map[string][]*model.RoomMember
	messages map[string][]*model.RoomMessageWithUser
}

func NewRooms() *Rooms {
	return &Rooms{
		rooms:    map[string]*model.Room{},
		members:  map[string][]*model.RoomMember{},
		messages: map[string][]*model.RoomMessageWithUser{},
	}
}

// AddRoom 放入一个进行中的房间，房主同时成为成员（与 RoomManager.CreateRoom 一致）
func (r *Rooms) AddRoom(roomID string, ownerID int64, maxMembers int) {
	r.mu.Lock()
	r.rooms[roomID] = &model.Room{ID: roomID, Name: roomID, OwnerID: ownerID, MaxMembers: maxMembers, Status: model.RoomStatusActive}
	r.mu.Unlock()
	r.AddMember(context.Background(), &model.RoomMember{
		RoomID: roomID, UserID: ownerID, Role: model.RoomRoleOwner, Mode: model.RoomModeChat, CanControl: true, JoinedAt: time.Now(),
	})
}

// Create 存入新建的房间（RoomManager.CreateRoom 随后另调 AddMember 加入房主）
func (r *Rooms) Create(_ context.Context, room *model.Room) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	copied := *room
	r.rooms[room.ID] = &copied
	return nil
}

// ExistsByID 与 MySQL 实现一样不看状态：已解散的房间号也算占用
func (r *Rooms) ExistsByID(_ context.Context, id string) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, ok := r.rooms[id]
	return ok, nil
}

// AddMessage 放入一条聊天记录
func (r *Rooms) AddMessage(msg *model.RoomMessageWithUser) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.messages[msg.RoomID] = append(r.messages[msg.RoomID], msg)
}

// GetByID 与 MySQL 实现一样只返回进行中的房间：已解散的房间按不存在处理
func (r *Rooms) GetByID(_ context.Context, id string) (*model.Room, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	room, ok := r.rooms[id]
	if !ok || room.Status != model.RoomStatusActive {
		return nil, nil
	}
	copied := *room
	return &copied, nil
}

// Close 解散房间：与 MySQL 实现一样只改状态，成员记录保留
func (r *Rooms) Close(_ context.Context, id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if room, ok := r.rooms[id]; ok {
		room.Status = model.RoomStatusClosed
	}
	return nil
}

func (r *Rooms) AddMember(_ context.Context, member *model.RoomMember) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	copied := *member
	r.members[member.RoomID] = append(r.members[member.RoomID], &copied)
	return nil
}

func (r *Rooms) GetMember(_ context.Context, roomID string, userID int64) (*model.RoomMember, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	i := slices.IndexFunc(r.members[roomID], func(m *model.RoomMember) bool { return m.UserID == userID })
	if i < 0 {
		return nil, nil
	}
	copied := *r.members[roomID][i]
	return &copied, nil
}

func (r *Rooms) ListMembers(_ context.Context, roomID string, userIDs []int64) ([]*model.RoomMember, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]*model.RoomMember, 0, len(userIDs))
	for _, m := range r.members[roomID] {
		if !slices.Contains(userIDs, m.UserID) {
			continue
		}
		copied := *m
		out = append(out, &copied)
	}
	return out, nil
}

func (r *Rooms) GrantControl(_ context.Context, roomID string, userID int64, canControl bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, m := range r.members[roomID] {
		if m.UserID == userID {
			m.CanControl = canControl
		}
	}
	return nil
}

// TransferOwner 与 MySQL 实现一样：改房间的 owner_id，原房主变成员并失去控制权限，新房主获得
func (r *Rooms) TransferOwner(_ context.Context, roomID string, fromUserID, toUserID int64) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.rooms[roomID].OwnerID = toUserID
	for _, m := range r.members[roomID] {
		switch m.UserID {
		case fromUserID:
			m.Role, m.CanControl = model.RoomRoleMember, false
		case toUserID:
			m.Role, m.CanControl = model.RoomRoleOwner, true
		}
	}
	return nil
}

func (r *Rooms) UpdateMemberMode(_ context.Context, roomID string, userID int64, mode string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, m := range r.members[roomID] {
		if m.UserID == userID {
			m.Mode = mode
		}
	}
	return nil
}

// CreateMessage 存一条聊天记录，读取时与 MySQL 实现一样带上全部字段（用户名由 MySQL 实现联表取得，这里留空）
func (r *Rooms) CreateMessage(_ context.Context, msg *model.RoomMessage) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	msg.ID = int64(len(r.messages[msg.RoomID]) + 1) // 与 GORM 的 Create 一样把新 id 写回 msg
	r.messages[msg.RoomID] = append(r.messages[msg.RoomID], &model.RoomMessageWithUser{
		ID: msg.ID, RoomID: msg.RoomID, UserID: msg.UserID, Content: msg.Content,
		MessageType: msg.MessageType, Songs: msg.Songs, CreatedAt: msg.CreatedAt,
	})
	return nil
}

func (r *Rooms) GetMessagesWithUser(_ context.Context, roomID string, _, _ int) ([]*model.RoomMessageWithUser, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.messages[roomID], nil
}
