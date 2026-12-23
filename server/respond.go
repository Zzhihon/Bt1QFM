package server

import (
	"encoding/json"
	"net/http"

	"Bt1QFM/logger"
)

// writeJSON 是 server 包写 JSON 响应的唯一方式。
func writeJSON(w http.ResponseWriter, status int, body interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(body); err != nil {
		logger.Warn("写 JSON 响应失败", logger.ErrorField(err))
	}
}
