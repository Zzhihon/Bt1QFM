package server

import (
	"encoding/json"
	"net/http"

	"Bt1QFM/logger"
)

// writeJSON 是 server 包写 JSON 响应的唯一方式（archtest 的 TestServerWritesJSONOnlyThroughWriteJSON 检查）：
// 设 Content-Type、写状态码、编码失败时记日志。CORS 头由路由的中间件统一设置。
func writeJSON(w http.ResponseWriter, status int, body interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(body); err != nil {
		logger.Warn("写 JSON 响应失败", logger.ErrorField(err))
	}
}
