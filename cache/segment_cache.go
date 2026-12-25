package cache

import (
	"context"
	"errors"
	"time"

	"github.com/go-redis/redis/v8"
)

// SetSegmentCache 把流文件写进 Redis 缓存。失败时返回错误，由调用方记日志
// （原来这里记一条 Error、调用方再记一条 Warn）
func SetSegmentCache(key string, data []byte, expiration time.Duration) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return RedisClient.Set(ctx, key, data, expiration).Err()
}

// GetSegmentCache 从 Redis 缓存取流文件。键不存在时返回 nil, nil（未命中）；Redis 出错时返回错误，由调用方降级到 MinIO。
// 原来出错时睡 100 ms 重试一次，再把错误吞成未命中：Redis 不健康期间每个分片都多等一次，
// 调用方照样起一个注定失败的回填协程，日志里看不出 MinIO 读得多的原因
func GetSegmentCache(key string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	data, err := RedisClient.Get(ctx, key).Bytes()
	if errors.Is(err, redis.Nil) {
		return nil, nil
	}
	return data, err
}
