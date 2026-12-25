package storage

import (
	"context"
	"fmt"
	"strings"

	"github.com/minio/minio-go/v7"
)

// 命令行 `1qfm_server minio` 用的列出与删除，都用 InitMinio 建好的客户端。
// 原来另有一个 MinioClient 按端点、密钥再建一个客户端，丢掉了 MinioRegion

// Objects 列出存储桶 bucket 里 prefix 下的全部对象，子目录里的也在内，按键的字典序；prefix 为空时是整个桶。
// 原来命令行的列表与统计不带前缀、也不递归，只看得到桶顶层，-p 不起作用，统计也就不对
func Objects(bucket, prefix string) ([]minio.ObjectInfo, error) {
	var objects []minio.ObjectInfo
	for object := range minioClient.ListObjects(context.Background(), bucket, minio.ListObjectsOptions{Prefix: prefix, Recursive: true}) {
		if object.Err != nil {
			return nil, fmt.Errorf("列出对象失败: %w", object.Err)
		}
		objects = append(objects, object)
	}
	return objects, nil
}

// DeleteDirectory 删除存储桶 bucket 里目录 dir 下的全部对象，返回删了几个。dir 按目录理解：streams/1 只删 streams/1/ 下的，
// 不碰 streams/10、streams/123。原来把它原样当前缀，连同号开头的其他流一起删掉，最后还报“成功删除目录”
func DeleteDirectory(bucket, dir string) (int, error) {
	prefix := strings.TrimSuffix(dir, "/") + "/"
	if prefix == "/" {
		return 0, fmt.Errorf("要删除的目录不能为空")
	}
	objects, err := Objects(bucket, prefix)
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

	for err := range minioClient.RemoveObjects(context.Background(), bucket, objectsCh, minio.RemoveObjectsOptions{}) {
		if err.Err != nil {
			return 0, fmt.Errorf("删除对象 %s 失败: %v", err.ObjectName, err.Err)
		}
	}
	return len(objects), nil
}
