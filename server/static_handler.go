package server

import (
	"context"
	"io"
	"net/http"
	"path"
	"strings"
	"time"

	"Bt1QFM/config"
	"Bt1QFM/logger"
	"Bt1QFM/storage"

	"github.com/minio/minio-go/v7"
)

// StaticHandler 处理 MinIO 静态文件请求
type StaticHandler struct {
	cfg *config.Config
}

// NewStaticHandler 创建 StaticHandler 实例
func NewStaticHandler(cfg *config.Config) *StaticHandler {
	return &StaticHandler{cfg: cfg}
}

// ServeHTTP 实现 http.Handler 接口。只提供封面（covers/ 下）：桶里还有私有曲目的流分片（streams/）与早年上传的音频原文件（audio/），
// 原来经 /static 不用登录就能按路径下载，绕开 /streams 的处理；仓库里没有别的 /static 地址的读取方
func (h *StaticHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	objectPath := path.Clean(strings.TrimPrefix(r.URL.Path, "/static/"))
	if !strings.HasPrefix(objectPath, coverObjectPrefix) {
		http.Error(w, "File not found", http.StatusNotFound)
		return
	}

	client := storage.GetMinioClient()
	if client == nil {
		http.Error(w, "MinIO client not available", http.StatusInternalServerError)
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	object, err := client.GetObject(ctx, h.cfg.MinioBucket, objectPath, minio.GetObjectOptions{})
	if err != nil {
		http.Error(w, "File not found", http.StatusNotFound)
		return
	}
	defer object.Close()

	// GetObject 不发请求：对象在不在、是什么类型，要到第一次读或 Stat 才知道。
	// Stat 发出的就是这次 GET，内容留给下面的 Copy，不多一次往返
	info, err := object.Stat()
	if minio.ToErrorResponse(err).Code == "NoSuchKey" {
		http.Error(w, "File not found", http.StatusNotFound)
		return
	}
	if err != nil {
		logger.Error("读取 MinIO 对象失败", logger.String("object", objectPath), logger.ErrorField(err))
		http.Error(w, "Failed to read file", http.StatusInternalServerError)
		return
	}

	// 地址不复用（封面每次上传一个新名字），可以长期缓存
	w.Header().Set("Content-Type", servedContentType(info.ContentType))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Cache-Control", "public, max-age=31536000")

	if _, err := io.Copy(w, object); err != nil {
		logger.Error("Error serving file from MinIO", logger.ErrorField(err))
	}
}

// servedContentType 是 /static 返回的 Content-Type：只有封面允许的图片类型照存储的返回，其余一律 application/octet-stream，
// 浏览器不会把它当网页渲染。存储的类型来自上传：按内容判断之前，封面记的是客户端自填的任意 image/*，可能是 image/svg+xml
func servedContentType(stored string) string {
	if _, ok := coverImageExt[stored]; ok {
		return stored
	}
	return "application/octet-stream"
}
