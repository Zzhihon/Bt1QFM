package cache

import (
	"context"
	"testing"
	"time"

	"Bt1QFM/internal/testredis"
)

// 键不存在是未命中（nil, nil），Redis 出错要报出来：原来睡 100 ms 重试一次，再把错误吞成未命中，
// 调用方照样回填、日志里看不出 Redis 坏了
func TestGetSegmentCacheReportsRedisErrors(t *testing.T) {
	testredis.Use(t, &RedisClient)
	key := "test:segment:" + t.Name()
	if data, err := GetSegmentCache(key); data != nil || err != nil {
		t.Fatalf("键不存在应为未命中，实际 %q（%v）", data, err)
	}
	if err := SetSegmentCache(key, []byte("ts"), time.Minute); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { RedisClient.Del(context.Background(), key) })
	if data, err := GetSegmentCache(key); string(data) != "ts" || err != nil {
		t.Fatalf("应读到写进去的 ts，实际 %q（%v）", data, err)
	}

	testredis.Unreachable(t, &RedisClient)
	if data, err := GetSegmentCache(key); err == nil {
		t.Fatalf("Redis 连不上时应返回错误，实际 %q、nil", data)
	}
}
