package storage

import (
	"context"
	"fmt"
	"strings"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

// MinioClient 封装了 MinIO 客户端
type MinioClient struct {
	client     *minio.Client
	bucketName string
}

// NewMinioClient 创建一个新的 MinIO 客户端
func NewMinioClient(endpoint, accessKey, secretKey, bucketName string, useSSL bool) (*MinioClient, error) {
	client, err := minio.New(endpoint, &minio.Options{
		Creds:  credentials.NewStaticV4(accessKey, secretKey, ""),
		Secure: useSSL,
	})
	if err != nil {
		return nil, fmt.Errorf("创建 MinIO 客户端失败: %v", err)
	}

	return &MinioClient{
		client:     client,
		bucketName: bucketName,
	}, nil
}

// Objects 列出 prefix 下的全部对象，子目录里的也在内，按键的字典序；prefix 为空时是整个桶。
// 原来命令行的列表与统计不带前缀、也不递归，只看得到桶顶层，-p 不起作用，统计也就不对
func (m *MinioClient) Objects(prefix string) ([]minio.ObjectInfo, error) {
	ctx := context.Background()
	exists, err := m.client.BucketExists(ctx, m.bucketName)
	if err != nil {
		return nil, fmt.Errorf("检查存储桶是否存在失败: %v", err)
	}
	if !exists {
		return nil, fmt.Errorf("存储桶 %s 不存在", m.bucketName)
	}

	var objects []minio.ObjectInfo
	for object := range m.client.ListObjects(ctx, m.bucketName, minio.ListObjectsOptions{Prefix: prefix, Recursive: true}) {
		if object.Err != nil {
			return nil, fmt.Errorf("列出对象失败: %w", object.Err)
		}
		objects = append(objects, object)
	}
	return objects, nil
}

// DeleteDirectory 删除目录 dir 下的全部对象，返回删了几个。dir 按目录理解：streams/1 只删 streams/1/ 下的，
// 不碰 streams/10、streams/123。原来把它原样当前缀，连同号开头的其他流一起删掉，最后还报“成功删除目录”
func (m *MinioClient) DeleteDirectory(dir string) (int, error) {
	prefix := strings.TrimSuffix(dir, "/") + "/"
	if prefix == "/" {
		return 0, fmt.Errorf("要删除的目录不能为空")
	}
	objects, err := m.Objects(prefix)
	if err != nil {
		return 0, err
	}
	if len(objects) == 0 {
		return 0, fmt.Errorf("目录 %s 为空或不存在", prefix)
	}

	objectsCh := make(chan minio.ObjectInfo, len(objects))
	for _, obj := range objects {
		objectsCh <- obj
	}
	close(objectsCh)

	for err := range m.client.RemoveObjects(context.Background(), m.bucketName, objectsCh, minio.RemoveObjectsOptions{}) {
		if err.Err != nil {
			return 0, fmt.Errorf("删除对象 %s 失败: %v", err.ObjectName, err.Err)
		}
	}
	return len(objects), nil
}
