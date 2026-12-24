// Package testminio 给需要真实 MinIO 的测试连上一个 MinIO。只供测试使用。
//   - Use：优先用 TEST_MINIO_ENDPOINT，否则用本机 minio 二进制在临时目录起一个；都没有时按 testenv.SkipUnlessCI 处理。
//   - Read：读出桶里的一个对象。
package testminio

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"testing"
	"time"

	"Bt1QFM/config"
	"Bt1QFM/internal/testenv"
	"Bt1QFM/storage"

	"github.com/minio/minio-go/v7"
)

// Bucket 是测试用的桶，storage.InitMinio 不存在时创建它
const Bucket = "bt1qfm-test"

// Use 连上真实的 MinIO 并初始化 storage 的全局客户端，返回指向它的配置
func Use(t *testing.T) *config.Config {
	t.Helper()
	endpoint := os.Getenv("TEST_MINIO_ENDPOINT")
	user, pass := os.Getenv("TEST_MINIO_ACCESS_KEY"), os.Getenv("TEST_MINIO_SECRET_KEY")
	if endpoint == "" {
		endpoint, user, pass = start(t)
	}

	cfg := &config.Config{
		MinioEndpoint:  endpoint,
		MinioAccessKey: user,
		MinioSecretKey: pass,
		MinioBucket:    Bucket,
		MinioRegion:    "us-east-1",
	}
	if err := storage.InitMinio(cfg); err != nil {
		t.Fatalf("连接 MinIO 失败: %v", err)
	}
	return cfg
}

// Put 把 data 以 contentType 直接写进测试桶的 key，模拟此前上传、已在存储里的对象
func Put(t *testing.T, key string, data []byte, contentType string) {
	t.Helper()
	_, err := storage.GetMinioClient().PutObject(context.Background(), Bucket, key, bytes.NewReader(data), int64(len(data)), minio.PutObjectOptions{ContentType: contentType})
	if err != nil {
		t.Fatalf("写入 %s: %v", key, err)
	}
}

// Read 读出测试桶里的 key；对象不存在时第二个返回值为 false
func Read(t *testing.T, key string) ([]byte, bool) {
	t.Helper()
	obj, err := storage.GetMinioClient().GetObject(context.Background(), Bucket, key, minio.GetObjectOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer obj.Close()
	data, err := io.ReadAll(obj)
	if minio.ToErrorResponse(err).Code == "NoSuchKey" {
		return nil, false
	}
	if err != nil {
		t.Fatalf("读取 %s: %v", key, err)
	}
	return data, true
}

func start(t *testing.T) (endpoint, user, pass string) {
	t.Helper()
	bin, err := exec.LookPath("minio")
	if err != nil {
		testenv.SkipUnlessCI(t, "未设置 TEST_MINIO_ENDPOINT，且未安装 minio")
	}

	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	endpoint = l.Addr().String()
	l.Close()

	user, pass = "bt1qfmtest", "bt1qfmtest-secret"
	cmd := exec.Command(bin, "server", t.TempDir(), "--address", endpoint, "--console-address", "127.0.0.1:0", "--quiet")
	cmd.Env = append(os.Environ(), "MINIO_ROOT_USER="+user, "MINIO_ROOT_PASSWORD="+pass)
	if err := cmd.Start(); err != nil {
		t.Fatalf("启动 minio 失败: %v", err)
	}
	t.Cleanup(func() {
		cmd.Process.Kill()
		cmd.Wait()
	})

	deadline := time.Now().Add(15 * time.Second)
	for {
		resp, err := http.Get("http://" + endpoint + "/minio/health/live")
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return endpoint, user, pass
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("minio 未在 15 秒内就绪: %v", err)
		}
		time.Sleep(100 * time.Millisecond)
	}
}
