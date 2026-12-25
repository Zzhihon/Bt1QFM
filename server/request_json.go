package server

import (
	"encoding/json"
	"errors"
	"net/http"

	"Bt1QFM/logger"
)

// maxJSONBody 是 JSON 请求体的默认上限。最长的正常请求是公告正文，远小于 256 KiB。
// 原来 17 处各自解码，只有批量加歌设了上限：json.Decoder 把一个不闭合的超长字符串整段读进内存才报错，
// 不登录就能向 /api/auth/login 发几百 MB，几个并发就能让进程 OOM（T-SEC-19）
const maxJSONBody = 256 << 10

// readJSON 是 server 包解码 JSON 请求体的唯一方式（archtest 的 TestServerDecodesJSONOnlyThroughDecodeJSON 检查）：
// 最多读 limit 字节，解码进 v。失败时记 Warn，返回该回的状态码：超过 limit 是 413，格式不对是 400。
// 响应由调用方按自己接口的格式写出；回纯文本的接口用 decodeJSON
func readJSON(w http.ResponseWriter, r *http.Request, v any, limit int64) (status int, ok bool) {
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	err := json.NewDecoder(r.Body).Decode(v)
	if err == nil {
		return http.StatusOK, true
	}
	logger.Warn("解析 JSON 请求体失败", logger.String("path", r.URL.Path), logger.ErrorField(err))
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		return http.StatusRequestEntityTooLarge, false
	}
	return http.StatusBadRequest, false
}

// decodeJSON 同 readJSON，失败时回纯文本错误并返回 false
func decodeJSON(w http.ResponseWriter, r *http.Request, v any, limit int64) bool {
	status, ok := readJSON(w, r, v, limit)
	switch {
	case ok:
	case status == http.StatusRequestEntityTooLarge:
		http.Error(w, "Request body too large", status)
	default:
		http.Error(w, "Invalid request body", status)
	}
	return ok
}
