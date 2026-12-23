package cache

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"time"

	"Bt1QFM/model"

	"github.com/go-redis/redis/v8"
)

const (
	roomMembersKey  = "room:%s:members"  // Hash: userID -> MemberOnline JSON
	roomPlaylistKey = "room:%s:playlist" // Sorted Set，读写见 roomPlaylist
	roomPlaybackKey = "room:%s:playback" // Hash: 播放状态
	roomTTL         = 24 * time.Hour
)

// RoomCache 房间缓存操作
type RoomCache struct {
	client *redis.Client
}

// NewRoomCache 创建房间缓存
func NewRoomCache() *RoomCache {
	return &RoomCache{client: RedisClient}
}

// ========== 成员管理 ==========

// SetMemberOnline 设置成员在线状态
func (c *RoomCache) SetMemberOnline(ctx context.Context, roomID string, member *model.RoomMemberOnline) error {
	if c.client == nil {
		return fmt.Errorf("Redis client not initialized")
	}

	key := fmt.Sprintf(roomMembersKey, roomID)
	data, err := json.Marshal(member)
	if err != nil {
		return fmt.Errorf("failed to marshal member: %w", err)
	}

	pipe := c.client.Pipeline()
	pipe.HSet(ctx, key, fmt.Sprintf("%d", member.UserID), data)
	pipe.Expire(ctx, key, roomTTL)
	_, err = pipe.Exec(ctx)
	return err
}

// RemoveMemberOnline 移除成员在线状态
func (c *RoomCache) RemoveMemberOnline(ctx context.Context, roomID string, userID int64) error {
	if c.client == nil {
		return fmt.Errorf("Redis client not initialized")
	}

	key := fmt.Sprintf(roomMembersKey, roomID)
	return c.client.HDel(ctx, key, fmt.Sprintf("%d", userID)).Err()
}

// GetMemberOnline 获取单个在线成员信息
func (c *RoomCache) GetMemberOnline(ctx context.Context, roomID string, userID int64) (*model.RoomMemberOnline, error) {
	if c.client == nil {
		return nil, fmt.Errorf("Redis client not initialized")
	}

	key := fmt.Sprintf(roomMembersKey, roomID)
	data, err := c.client.HGet(ctx, key, fmt.Sprintf("%d", userID)).Result()
	if err != nil {
		if err == redis.Nil {
			return nil, nil
		}
		return nil, err
	}

	var member model.RoomMemberOnline
	if err := json.Unmarshal([]byte(data), &member); err != nil {
		return nil, err
	}
	return &member, nil
}

// GetMembersOnline 获取所有在线成员
func (c *RoomCache) GetMembersOnline(ctx context.Context, roomID string) ([]model.RoomMemberOnline, error) {
	if c.client == nil {
		return nil, fmt.Errorf("Redis client not initialized")
	}

	key := fmt.Sprintf(roomMembersKey, roomID)
	result, err := c.client.HGetAll(ctx, key).Result()
	if err != nil {
		return nil, err
	}

	members := make([]model.RoomMemberOnline, 0, len(result))
	for _, data := range result {
		var member model.RoomMemberOnline
		if err := json.Unmarshal([]byte(data), &member); err == nil {
			members = append(members, member)
		}
	}
	return members, nil
}

// GetOnlineMemberCount 获取在线人数
func (c *RoomCache) GetOnlineMemberCount(ctx context.Context, roomID string) (int64, error) {
	if c.client == nil {
		return 0, fmt.Errorf("Redis client not initialized")
	}

	key := fmt.Sprintf(roomMembersKey, roomID)
	return c.client.HLen(ctx, key).Result()
}

// UpdateMemberMode 更新成员模式
func (c *RoomCache) UpdateMemberMode(ctx context.Context, roomID string, userID int64, mode string) error {
	member, err := c.GetMemberOnline(ctx, roomID, userID)
	if err != nil {
		return err
	}
	if member == nil {
		return fmt.Errorf("member not found in room")
	}

	member.Mode = mode
	return c.SetMemberOnline(ctx, roomID, member)
}

// UpdateMemberControl 更新成员控制权限
func (c *RoomCache) UpdateMemberControl(ctx context.Context, roomID string, userID int64, canControl bool) error {
	member, err := c.GetMemberOnline(ctx, roomID, userID)
	if err != nil {
		return err
	}
	if member == nil {
		return fmt.Errorf("member not found in room")
	}

	member.CanControl = canControl
	return c.SetMemberOnline(ctx, roomID, member)
}

// UpdateMemberRole 更新成员角色
func (c *RoomCache) UpdateMemberRole(ctx context.Context, roomID string, userID int64, role string) error {
	member, err := c.GetMemberOnline(ctx, roomID, userID)
	if err != nil {
		return err
	}
	if member == nil {
		return fmt.Errorf("member not found in room")
	}

	member.Role = role
	return c.SetMemberOnline(ctx, roomID, member)
}

// ========== 播放状态 ==========

// SetPlaybackState 设置播放状态
func (c *RoomCache) SetPlaybackState(ctx context.Context, roomID string, state *model.RoomPlaybackState) error {
	if c.client == nil {
		return fmt.Errorf("Redis client not initialized")
	}

	key := fmt.Sprintf(roomPlaybackKey, roomID)

	songJSON := ""
	if state.CurrentSong != nil {
		data, _ := json.Marshal(state.CurrentSong)
		songJSON = string(data)
	}

	pipe := c.client.Pipeline()
	pipe.HSet(ctx, key, map[string]interface{}{
		"current_index": state.CurrentIndex,
		"current_song":  songJSON,
		"position":      state.Position,
		"is_playing":    state.IsPlaying,
		"updated_at":    state.UpdatedAt,
		"updated_by":    state.UpdatedBy,
		"state_version": state.StateVersion,
	})
	pipe.Expire(ctx, key, roomTTL)
	_, err := pipe.Exec(ctx)
	return err
}

// GetPlaybackState 获取播放状态
func (c *RoomCache) GetPlaybackState(ctx context.Context, roomID string) (*model.RoomPlaybackState, error) {
	if c.client == nil {
		return nil, fmt.Errorf("Redis client not initialized")
	}

	key := fmt.Sprintf(roomPlaybackKey, roomID)
	result, err := c.client.HGetAll(ctx, key).Result()
	if err != nil {
		return nil, err
	}
	if len(result) == 0 {
		return nil, nil
	}

	state := &model.RoomPlaybackState{}

	if v, ok := result["current_index"]; ok {
		state.CurrentIndex, _ = strconv.Atoi(v)
	}
	if v, ok := result["current_song"]; ok && v != "" {
		var song interface{}
		if err := json.Unmarshal([]byte(v), &song); err == nil {
			state.CurrentSong = song
		}
	}
	if v, ok := result["position"]; ok {
		state.Position, _ = strconv.ParseFloat(v, 64)
	}
	if v, ok := result["is_playing"]; ok {
		state.IsPlaying = v == "1" || v == "true"
	}
	if v, ok := result["updated_at"]; ok {
		state.UpdatedAt, _ = strconv.ParseInt(v, 10, 64)
	}
	if v, ok := result["updated_by"]; ok {
		state.UpdatedBy, _ = strconv.ParseInt(v, 10, 64)
	}
	if v, ok := result["state_version"]; ok {
		state.StateVersion, _ = strconv.ParseInt(v, 10, 64)
	}

	return state, nil
}

// ========== 共享歌单 (复用 PlaylistItem 结构) ==========

// GetRoomPlaylistKey 获取房间歌单 Redis key
func GetRoomPlaylistKey(roomID string) string {
	return fmt.Sprintf(roomPlaylistKey, roomID)
}

// roomPlaylist 是房间歌单；每次整体重写都把过期时间重设为 roomTTL
func (c *RoomCache) roomPlaylist(roomID string) playlistStore {
	return playlistStore{client: c.client, key: GetRoomPlaylistKey(roomID), ttl: roomTTL}
}

// AddToRoomPlaylist 把歌加到房间歌单末尾，返回加入后的歌单
func (c *RoomCache) AddToRoomPlaylist(ctx context.Context, roomID string, item PlaylistItem) ([]PlaylistItem, error) {
	return c.roomPlaylist(roomID).update(ctx, func(items []PlaylistItem) ([]PlaylistItem, error) {
		return append(items, item), nil
	})
}

// GetRoomPlaylist 获取房间歌单，按播放顺序
func (c *RoomCache) GetRoomPlaylist(ctx context.Context, roomID string) ([]PlaylistItem, error) {
	return c.roomPlaylist(roomID).read(ctx)
}

// RemoveFromRoomPlaylist 删掉房间歌单里位置为 position 的歌，返回删除后的歌单。
// 按存下的位置找（改动前写入的歌单删歌后位置不连续，不能当下标用）。每次删歌都会重新编号：
// 发起者看到的歌单若已被别人改过，同一个位置上可能已是另一首，所以 songID 对不上时不删。
// songID 为空是旧版前端，只按位置找。
func (c *RoomCache) RemoveFromRoomPlaylist(ctx context.Context, roomID string, position int, songID string) ([]PlaylistItem, error) {
	return c.roomPlaylist(roomID).update(ctx, func(items []PlaylistItem) ([]PlaylistItem, error) {
		i := slices.IndexFunc(items, func(item PlaylistItem) bool { return item.Position == position })
		if i < 0 {
			return nil, fmt.Errorf("item not found at position %d", position)
		}
		if songID != "" && items[i].SongID != songID {
			return nil, fmt.Errorf("playlist changed: position %d is %s, not %s", position, items[i].SongID, songID)
		}
		return slices.Delete(items, i, i+1), nil
	})
}

// ReorderRoomPlaylist 把第 fromIndex 首移到第 toIndex 首的位置（与前端拖拽的 splice 相同），返回调整后的歌单。
// 与删歌一样，songID 对不上第 fromIndex 首时不动；为空是旧版前端
func (c *RoomCache) ReorderRoomPlaylist(ctx context.Context, roomID string, fromIndex, toIndex int, songID string) ([]PlaylistItem, error) {
	return c.roomPlaylist(roomID).update(ctx, func(items []PlaylistItem) ([]PlaylistItem, error) {
		if fromIndex < 0 || fromIndex >= len(items) || toIndex < 0 || toIndex >= len(items) {
			return nil, fmt.Errorf("invalid index: fromIndex=%d, toIndex=%d, len=%d", fromIndex, toIndex, len(items))
		}
		if songID != "" && items[fromIndex].SongID != songID {
			return nil, fmt.Errorf("playlist changed: index %d is %s, not %s", fromIndex, items[fromIndex].SongID, songID)
		}
		item := items[fromIndex]
		return slices.Insert(slices.Delete(items, fromIndex, fromIndex+1), toIndex, item), nil
	})
}

// ========== 清理 ==========

// ClearRoom 清理房间所有缓存
func (c *RoomCache) ClearRoom(ctx context.Context, roomID string) error {
	if c.client == nil {
		return fmt.Errorf("Redis client not initialized")
	}

	keys := []string{
		fmt.Sprintf(roomMembersKey, roomID),
		fmt.Sprintf(roomPlaylistKey, roomID),
		fmt.Sprintf(roomPlaybackKey, roomID),
	}
	return c.client.Del(ctx, keys...).Err()
}
