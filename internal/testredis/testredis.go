// Package testredis 管测试用的 Redis 客户端（ADR 0001）。只供测试使用。
//   - Use：需要真实 Redis 的测试用。优先用 TEST_REDIS_ADDR（CI 的服务容器），否则在随机端口启动本机 redis-server，
//     都没有时按 testenv.SkipUnlessCI 处理。
//   - Unreachable：不依赖 Redis 的测试用。被测代码把缓存失败当未命中处理，测试不必为此启动 Redis，也不会因本机没有 Redis 而跳过。
package testredis

import (
	"Bt1QFM/internal/testenv"
	"bytes"
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"strconv"
	"testing"
	"time"

	"github.com/go-redis/redis/v8"
)

// Use 让 *target（如 &cache.RedisClient）在这个测试期间指向真实 Redis，结束后恢复原值。
// CI 的 Redis 是共用的：测试要用不会与别的测试撞上的键，并自己清理。
func Use(t *testing.T, target **redis.Client) {
	t.Helper()
	addr := os.Getenv("TEST_REDIS_ADDR")
	if addr == "" {
		addr = startServer(t)
	}
	client := redis.NewClient(&redis.Options{Addr: addr})
	if err := client.Ping(context.Background()).Err(); err != nil {
		client.Close()
		t.Fatalf("连接 Redis %s 失败: %v", addr, err)
	}
	swap(t, target, client)
}

// Unreachable 让 *target 在这个测试期间指向一个不可达地址，结束后恢复原值：每次缓存操作都在 200ms 内失败，不重试。
func Unreachable(t *testing.T, target **redis.Client) {
	t.Helper()
	swap(t, target, redis.NewClient(&redis.Options{Addr: "127.0.0.1:1", MaxRetries: -1, DialTimeout: 200 * time.Millisecond}))
}

// swap 让 *target 在这个测试期间指向 client，结束后关闭 client 并恢复原值。
func swap(t *testing.T, target **redis.Client, client *redis.Client) {
	prev := *target
	*target = client
	t.Cleanup(func() {
		client.Close()
		*target = prev
	})
}

func startServer(t *testing.T) string {
	t.Helper()
	bin, err := exec.LookPath("redis-server")
	if err != nil {
		testenv.SkipUnlessCI(t, "需要真实 Redis：未设置 TEST_REDIS_ADDR，本机也没有 redis-server")
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("分配端口失败: %v", err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	listener.Close()

	cmd := exec.Command(bin, "--port", strconv.Itoa(port), "--bind", "127.0.0.1", "--save", "", "--appendonly", "no")
	var output bytes.Buffer // 启动失败时（如端口在释放后被抢占）附上 redis-server 自己的输出
	cmd.Stdout, cmd.Stderr = &output, &output
	if err := cmd.Start(); err != nil {
		t.Fatalf("启动 redis-server 失败: %v", err)
	}
	t.Cleanup(func() {
		cmd.Process.Kill()
		cmd.Wait()
	})

	addr := fmt.Sprintf("127.0.0.1:%d", port)
	deadline := time.Now().Add(5 * time.Second)
	for {
		conn, err := net.DialTimeout("tcp", addr, 100*time.Millisecond)
		if err == nil {
			conn.Close()
			return addr
		}
		if time.Now().After(deadline) {
			cmd.Process.Kill()
			cmd.Wait() // 进程结束后再读输出，避免与写入并发
			t.Fatalf("redis-server 在 %s 上 5 秒内没有就绪: %v\n%s", addr, err, output.String())
		}
		time.Sleep(50 * time.Millisecond)
	}
}
