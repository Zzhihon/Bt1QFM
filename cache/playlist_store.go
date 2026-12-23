package cache

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/go-redis/redis/v8"
)

// playlistStore 是存成 Redis 有序集合的一份歌单：成员是 PlaylistItem 的 JSON，分数是位置。
// 个人播放列表（playlist:<userID>）与房间歌单（room:<roomID>:playlist）都是它
type playlistStore struct {
	client *redis.Client
	key    string
	ttl    time.Duration // 整体重写时重设的过期时间；0 为不设（个人播放列表，见 T-DB-03）
}

// read 按播放顺序读出歌单
func (s playlistStore) read(ctx context.Context) ([]PlaylistItem, error) {
	if s.client == nil {
		return nil, fmt.Errorf("Redis client not initialized")
	}
	return readPlaylist(ctx, s.client, s.key)
}

// readPlaylist 按分数升序（即播放顺序）读出 key 里的歌单；空歌单是空切片，不是 nil
func readPlaylist(ctx context.Context, c redis.Cmdable, key string) ([]PlaylistItem, error) {
	members, err := c.ZRangeByScore(ctx, key, &redis.ZRangeBy{Min: "-inf", Max: "+inf"}).Result()
	if err != nil {
		return nil, fmt.Errorf("failed to get playlist: %w", err)
	}

	playlist := make([]PlaylistItem, 0, len(members))
	for _, member := range members {
		var item PlaylistItem
		if err := json.Unmarshal([]byte(member), &item); err != nil {
			return nil, fmt.Errorf("failed to unmarshal playlist item: %w", err)
		}
		playlist = append(playlist, item)
	}
	return playlist, nil
}

// playlistUpdateAttempts 是整体重写遇到并发写入时最多尝试的次数
const playlistUpdateAttempts = 3

// update 读出歌单交给 change，再按它返回的顺序整体重写，位置从 0 编号，返回写入的歌单。
// 读到写之间 WATCH 着这个键：期间别的请求改了歌单（例如加了歌），这次写入不会提交，
// 从头再读一遍，不会把别人刚加的歌清掉。清空与写入在一个事务里，读歌单的请求
// 不会看到清空了一半的歌单。
func (s playlistStore) update(ctx context.Context, change func([]PlaylistItem) ([]PlaylistItem, error)) ([]PlaylistItem, error) {
	if s.client == nil {
		return nil, fmt.Errorf("Redis client not initialized")
	}

	var written []PlaylistItem
	rewrite := func(tx *redis.Tx) error {
		items, err := readPlaylist(ctx, tx, s.key)
		if err != nil {
			return err
		}
		items, err = change(items)
		if err != nil {
			return err
		}

		members := make([]*redis.Z, 0, len(items))
		for i := range items {
			items[i].Position = i
			member, err := json.Marshal(items[i])
			if err != nil {
				return fmt.Errorf("failed to marshal playlist item: %w", err)
			}
			members = append(members, &redis.Z{Score: float64(i), Member: member})
		}
		_, err = tx.TxPipelined(ctx, func(pipe redis.Pipeliner) error {
			pipe.Del(ctx, s.key)
			if len(members) > 0 {
				pipe.ZAdd(ctx, s.key, members...)
			}
			if s.ttl > 0 {
				pipe.Expire(ctx, s.key, s.ttl)
			}
			return nil
		})
		if err != nil {
			return fmt.Errorf("failed to rewrite playlist: %w", err)
		}
		written = items
		return nil
	}

	var err error
	for attempt := 0; attempt < playlistUpdateAttempts; attempt++ {
		err = s.client.Watch(ctx, rewrite, s.key)
		if !errors.Is(err, redis.TxFailedErr) {
			if err != nil {
				return nil, err
			}
			return written, nil
		}
	}
	return nil, fmt.Errorf("playlist kept changing during %d rewrite attempts: %w", playlistUpdateAttempts, err)
}
