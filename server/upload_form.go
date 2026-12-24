package server

import (
	"errors"
	"fmt"
	"mime/multipart"
	"net/http"
	"strings"
	"time"

	"Bt1QFM/logger"
)

// 解析上传表单只有这一处：曲库上传（UploadTrackHandler）与封面上传（UploadCoverHandler）共用。
// 专辑上传一次可以带很多首，整个请求的上限还没定（T-SEC-D3），暂时直接解析。

const (
	// uploadFormMemory 是解析上传表单时留在内存里的上限，文件超出的部分写进临时文件。
	// 曲目原来按 MaxFileSize（100 MB）整份留在内存，再复制一份进 bytes.Buffer：5 个并发上传最多占 1 GB 内存
	uploadFormMemory = 32 << 20
	// uploadFormOverhead 是表单里文件以外的部分（标题等字段、multipart 分隔行）留的余量
	uploadFormOverhead = 1 << 20
	// maxTrackFormSize 是曲库上传整个请求的上限：一个音频、一张封面，加上字段。
	// 原来按 maxAudioFileSize 卡整个请求，99 MB 的音频带一张 2 MB 的封面也回 413
	maxTrackFormSize = maxAudioFileSize + maxCoverFileSize + uploadFormOverhead
	// maxCoverFormSize 是封面上传整个请求的上限
	maxCoverFormSize = maxCoverFileSize + uploadFormOverhead
)

// parseUploadForm 解析上传表单，整个请求体最多 limit 字节。失败时已回错误，返回 false。
// 原来只按 Content-Length 预先检查（封面上传连这个也没有）：分块传输的请求没有 Content-Length，
// 多大都会读完，超出 uploadFormMemory 的部分全部写进临时文件，直到 ReadTimeout（300 秒）
func parseUploadForm(w http.ResponseWriter, r *http.Request, limit int64) bool {
	tooLarge := func() bool {
		http.Error(w, fmt.Sprintf("Request too large. Maximum size is %d MB", limit>>20), http.StatusRequestEntityTooLarge)
		return false
	}
	if r.ContentLength > limit {
		logger.Warn("上传请求体过大，拒绝处理", logger.Int64("contentLength", r.ContentLength), logger.Int64("maxSize", limit))
		return tooLarge()
	}

	r.Body = http.MaxBytesReader(w, r.Body, limit)
	start := time.Now()
	// 文件超过 uploadFormMemory 的部分由 net/http 写进临时文件，handler 返回后自动删除。
	// 读请求体受服务端 ReadTimeout（300 秒）约束，超时以 i/o timeout 错误返回
	err := r.ParseMultipartForm(uploadFormMemory)
	if err == nil {
		return true
	}
	// 三种失败都出在客户端一侧（请求太大、连接断了、表单不对），记 Warn
	logger.Warn("解析上传表单失败",
		logger.ErrorField(err),
		logger.String("remoteAddr", r.RemoteAddr),
		logger.Int64("contentLength", r.ContentLength),
		logger.Int64("maxSize", limit),
		logger.Duration("parseTime", time.Since(start)))

	var maxBytes *http.MaxBytesError
	switch {
	case errors.As(err, &maxBytes) || errors.Is(err, multipart.ErrMessageTooLarge):
		return tooLarge()
	case isConnectionError(err):
		http.Error(w, "Network connection issue. Please check your connection and try again.", http.StatusRequestTimeout)
	default:
		http.Error(w, "Failed to parse upload form. Please check your file and try again.", http.StatusBadRequest)
	}
	return false
}

// isConnectionError 报告读请求体是不是因为连接出了问题（超时、连接被重置）而失败
func isConnectionError(err error) bool {
	msg := err.Error()
	return strings.Contains(msg, "i/o timeout") ||
		strings.Contains(msg, "read tcp") ||
		strings.Contains(msg, "connection reset")
}
