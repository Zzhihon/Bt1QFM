package cache

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"Bt1QFM/model"

	"github.com/go-redis/redis/v8"
)

const (
	roomPlaylistKey = "room:%s:playlist" // Sorted Set，读写见 roomPlaylist
	roomPlaybackKey = "room:%s:playback" // Hash: 播放状态
	roomTTL         = 24 * time.Hour
	// playlistRenewEvery：放歌时歌单最多这么久续期一次（见 SetPlaybackState）
	playlistRenewEvery = time.Hour
)

// RoomCache 房间缓存操作
type RoomCache struct {
	client *redis.Client
}

// NewRoomCache 创建房间缓存
func NewRoomCache() *RoomCache {
	return &RoomCache{client: RedisClient}
}

// ========== 播放状态 ==========

// SetPlaybackState 设置播放状态，并把播放状态与歌单的过期时间都重设为 roomTTL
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
		// 新增的字段：旧数据里没有，读出来是 0
		"song_changed_at": state.SongChangedAt,
	})
	pipe.Expire(ctx, key, roomTTL)
	playlistKey := GetRoomPlaylistKey(roomID)
	playlistTTL := pipe.TTL(ctx, playlistKey)
	if _, err := pipe.Exec(ctx); err != nil {
		return err
	}
	// 歌单一并续期：房主每次上报、每次切歌都经过这里，正在放歌的房间歌单不会过期。
	// 原来歌单只在加歌、删歌、排序时续期，一个天天在放、24 小时没人改歌单的房间会丢掉整个歌单（T-ROOM-18）。
	// 只在剩余时间不到 roomTTL-playlistRenewEvery 时续期：EXPIRE 会让正 WATCH 着歌单的改动（加歌、删歌、排序）作废重试，
	// 房主每 5 秒上报一次，每次都续期就常常撞上，连撞 3 次加歌就失败。TTL 不算改动。歌单不存在（-2）时什么也不做
	if ttl := playlistTTL.Val(); ttl > 0 && ttl < roomTTL-playlistRenewEvery {
		return c.client.Expire(ctx, playlistKey, roomTTL).Err()
	}
	return nil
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
	if v, ok := result["song_changed_at"]; ok {
		state.SongChangedAt, _ = strconv.ParseInt(v, 10, 64)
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

// ErrRoomPlaylistChanged：发起者看到的歌单已被别人改过（那个位置上没有歌、不是这首、下标越界），这次改动没有执行
var ErrRoomPlaylistChanged = errors.New("room playlist changed")

// RemoveFromRoomPlaylist 删掉房间歌单里位置为 position 的歌，返回删除后的歌单。
// 按存下的位置找（改动前写入的歌单删歌后位置不连续，不能当下标用）。每次删歌都会重新编号：
// 发起者看到的歌单若已被别人改过，同一个位置上可能已是另一首，所以 songID 对不上时不删。
// songID 为空是旧版前端，只按位置找。
func (c *RoomCache) RemoveFromRoomPlaylist(ctx context.Context, roomID string, position int, songID string) ([]PlaylistItem, error) {
	return c.roomPlaylist(roomID).update(ctx, func(items []PlaylistItem) ([]PlaylistItem, error) {
		i := slices.IndexFunc(items, func(item PlaylistItem) bool { return item.Position == position })
		if i < 0 {
			return nil, fmt.Errorf("%w: item not found at position %d", ErrRoomPlaylistChanged, position)
		}
		if songID != "" && items[i].SongID != songID {
			return nil, fmt.Errorf("%w: position %d is %s, not %s", ErrRoomPlaylistChanged, position, items[i].SongID, songID)
		}
		return slices.Delete(items, i, i+1), nil
	})
}

// ReorderRoomPlaylist 把第 fromIndex 首移到第 toIndex 首的位置（与前端拖拽的 splice 相同），返回调整后的歌单。
// 与删歌一样，songID 对不上第 fromIndex 首时不动；为空是旧版前端
func (c *RoomCache) ReorderRoomPlaylist(ctx context.Context, roomID string, fromIndex, toIndex int, songID string) ([]PlaylistItem, error) {
	return c.roomPlaylist(roomID).update(ctx, func(items []PlaylistItem) ([]PlaylistItem, error) {
		if fromIndex < 0 || fromIndex >= len(items) || toIndex < 0 || toIndex >= len(items) {
			return nil, fmt.Errorf("%w: fromIndex=%d, toIndex=%d, len=%d", ErrRoomPlaylistChanged, fromIndex, toIndex, len(items))
		}
		if songID != "" && items[fromIndex].SongID != songID {
			return nil, fmt.Errorf("%w: index %d is %s, not %s", ErrRoomPlaylistChanged, fromIndex, items[fromIndex].SongID, songID)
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
		fmt.Sprintf(roomPlaylistKey, roomID),
		fmt.Sprintf(roomPlaybackKey, roomID),
	}
	return c.client.Del(ctx, keys...).Err()
}
