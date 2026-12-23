package cache

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"time"

	"Bt1QFM/model"

	"github.com/go-redis/redis/v8"
)

// PlaylistItem 表示播放列表中的一个项目
type PlaylistItem struct {
	TrackID   int64  `json:"trackId,omitempty"`   // 本地音乐ID
	NeteaseID int64  `json:"neteaseId,omitempty"` // 网易云音乐ID
	SongID    string `json:"songId,omitempty"`    // 通用歌曲ID（房间歌单用）
	Title     string `json:"title"`
	Name      string `json:"name,omitempty"` // 歌曲名称（房间歌单用）
	Artist    string `json:"artist"`
	Album     string `json:"album,omitempty"`
	Cover     string `json:"cover,omitempty"`    // 封面URL
	Duration  int    `json:"duration,omitempty"` // 时长（秒）
	Source    string `json:"source,omitempty"`   // 来源：local, netease
	Position  int    `json:"position"`           // 在播放列表中的位置
	AddedBy   int64  `json:"addedBy,omitempty"`  // 添加者ID
	AddedAt   int64  `json:"addedAt,omitempty"`  // 添加时间戳
}

// GetPlaylistKey 根据用户ID生成播放列表的Redis键
func GetPlaylistKey(userID int64) string {
	return fmt.Sprintf("playlist:%d", userID)
}

// AddTrackToPlaylist 将歌曲添加到用户的播放列表中
func AddTrackToPlaylist(ctx context.Context, userID int64, item PlaylistItem) error {
	if RedisClient == nil {
		return fmt.Errorf("Redis client not initialized")
	}

	playlistKey := GetPlaylistKey(userID)

	items, err := GetPlaylist(ctx, userID)
	if err != nil {
		return fmt.Errorf("failed to get current playlist: %w", err)
	}

	// 新歌排在最后：位置是现有最大位置加 1，空列表从 0 开始
	item.Position = 0
	for _, existing := range items {
		item.Position = max(item.Position, existing.Position+1)
	}

	// 将项目转换为JSON
	itemJSON, err := json.Marshal(item)
	if err != nil {
		return fmt.Errorf("failed to marshal playlist item: %w", err)
	}

	// 使用有序集合来存储播放列表项目，分数为项目位置
	err = RedisClient.ZAdd(ctx, playlistKey, &redis.Z{
		Score:  float64(item.Position),
		Member: itemJSON,
	}).Err()

	if err != nil {
		return fmt.Errorf("failed to add track to playlist: %w", err)
	}

	// 设置播放列表的过期时间，例如24小时
	err = RedisClient.Expire(ctx, playlistKey, 24*time.Hour).Err()
	if err != nil {
		return fmt.Errorf("failed to set playlist expiration: %w", err)
	}

	return nil
}

// playlistItemStream 是个人播放列表里一项对应的流：有网易云 ID 的是网易云歌曲，否则是本地曲目
// （与加入播放列表、返回播放列表时的判断一致）
func playlistItemStream(item PlaylistItem) model.StreamKey {
	if item.NeteaseID != 0 {
		return model.NeteaseStream(item.NeteaseID)
	}
	return model.LocalStream(item.TrackID)
}

// RemoveTrackFromPlaylist 从用户的播放列表中删除 stream 指定的歌曲：来源与 ID 都要相同，
// 本地曲目与网易云歌曲的 ID 可能相同
func RemoveTrackFromPlaylist(ctx context.Context, userID int64, stream model.StreamKey) error {
	return updatePlaylist(ctx, userID, func(items []PlaylistItem) ([]PlaylistItem, error) {
		i := slices.IndexFunc(items, func(item PlaylistItem) bool { return playlistItemStream(item) == stream })
		if i < 0 {
			return nil, fmt.Errorf("track not found in playlist")
		}
		return slices.Delete(items, i, i+1), nil
	})
}

// GetPlaylist 获取用户的整个播放列表，按播放顺序
func GetPlaylist(ctx context.Context, userID int64) ([]PlaylistItem, error) {
	if RedisClient == nil {
		return nil, fmt.Errorf("Redis client not initialized")
	}
	return readPlaylist(ctx, RedisClient, GetPlaylistKey(userID))
}

// readPlaylist 按分数升序（即播放顺序）读出 key 里的播放列表
func readPlaylist(ctx context.Context, c redis.Cmdable, key string) ([]PlaylistItem, error) {
	members, err := c.ZRangeByScore(ctx, key, &redis.ZRangeBy{Min: "-inf", Max: "+inf"}).Result()
	if err != nil {
		return nil, fmt.Errorf("failed to get playlist: %w", err)
	}

	var playlist []PlaylistItem
	for _, member := range members {
		var item PlaylistItem
		if err := json.Unmarshal([]byte(member), &item); err != nil {
			return nil, fmt.Errorf("failed to unmarshal playlist item: %w", err)
		}
		playlist = append(playlist, item)
	}
	return playlist, nil
}

// ClearPlaylist 清空用户的播放列表
func ClearPlaylist(ctx context.Context, userID int64) error {
	if RedisClient == nil {
		return fmt.Errorf("Redis client not initialized")
	}

	playlistKey := GetPlaylistKey(userID)
	err := RedisClient.Del(ctx, playlistKey).Err()
	if err != nil {
		return fmt.Errorf("failed to clear playlist: %w", err)
	}

	return nil
}

// ShufflePlaylist 随机打乱用户的播放列表。打乱的是播放列表项本身：
// 本地曲目与网易云歌曲的 ID 可能相同，不能按 ID 找回原来的项
func ShufflePlaylist(ctx context.Context, userID int64) error {
	return updatePlaylist(ctx, userID, func(items []PlaylistItem) ([]PlaylistItem, error) {
		rand.Shuffle(len(items), func(i, j int) { items[i], items[j] = items[j], items[i] })
		return items, nil
	})
}

// playlistUpdateAttempts 是整体重写遇到并发写入时最多尝试的次数
const playlistUpdateAttempts = 3

// updatePlaylist 读出播放列表交给 change，再按它返回的顺序整体重写，位置从 0 编号。
// 读到写之间 WATCH 着这个键：期间别的请求改了列表（例如加了歌），这次写入不会提交，
// 从头再读一遍，不会把别人刚加的歌清掉。清空与写入在一个事务里，读播放列表的请求
// 不会看到清空了一半的列表。（与改动前一样不设过期时间，见 T-DB-03）
func updatePlaylist(ctx context.Context, userID int64, change func([]PlaylistItem) ([]PlaylistItem, error)) error {
	if RedisClient == nil {
		return fmt.Errorf("Redis client not initialized")
	}

	key := GetPlaylistKey(userID)
	rewrite := func(tx *redis.Tx) error {
		items, err := readPlaylist(ctx, tx, key)
		if err != nil {
			return err
		}
		items, err = change(items)
		if err != nil {
			return err
		}

		members := make([]*redis.Z, 0, len(items))
		for i, item := range items {
			item.Position = i
			member, err := json.Marshal(item)
			if err != nil {
				return fmt.Errorf("failed to marshal playlist item: %w", err)
			}
			members = append(members, &redis.Z{Score: float64(i), Member: member})
		}
		_, err = tx.TxPipelined(ctx, func(pipe redis.Pipeliner) error {
			pipe.Del(ctx, key)
			if len(members) > 0 {
				pipe.ZAdd(ctx, key, members...)
			}
			return nil
		})
		if err != nil {
			return fmt.Errorf("failed to rewrite playlist: %w", err)
		}
		return nil
	}

	var err error
	for attempt := 0; attempt < playlistUpdateAttempts; attempt++ {
		err = RedisClient.Watch(ctx, rewrite, key)
		if !errors.Is(err, redis.TxFailedErr) {
			return err
		}
	}
	return fmt.Errorf("playlist kept changing during %d rewrite attempts: %w", playlistUpdateAttempts, err)
}
