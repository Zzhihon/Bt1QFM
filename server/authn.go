package server

import (
	"net/http"
	"strings"

	"Bt1QFM/core/auth"

	"github.com/gorilla/websocket"
)

// authenticator 是 server 层唯一的认证入口：所有需要登录的 HTTP 与 WebSocket
// 路由都包一层 Require，handler 里只通过 currentUser 取身份。
type authenticator struct {
	tokens *auth.Tokens
}

// Require 校验登录态，把身份写入 request context 后再交给 next。
//
// token 来源：
//   - 普通 HTTP：Authorization: Bearer <token>
//   - WebSocket 握手：浏览器无法自定义 header，允许 ?token=<token>
func (a authenticator) Require(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		token, problem := tokenFromRequest(r)
		if problem != "" {
			http.Error(w, problem, http.StatusUnauthorized)
			return
		}
		id, err := a.tokens.Parse(token)
		if err != nil {
			http.Error(w, "Invalid token", http.StatusUnauthorized)
			return
		}
		next(w, r.WithContext(auth.WithIdentity(r.Context(), id)))
	}
}

// tokenFromRequest 返回 token；失败时返回给客户端的错误描述。
func tokenFromRequest(r *http.Request) (token, problem string) {
	if websocket.IsWebSocketUpgrade(r) {
		if t := r.URL.Query().Get("token"); t != "" {
			return t, ""
		}
	}

	header := r.Header.Get("Authorization")
	if header == "" {
		return "", "Authorization header is required"
	}
	scheme, token, ok := strings.Cut(header, " ")
	if !ok || scheme != "Bearer" || token == "" || strings.Contains(token, " ") {
		return "", "Invalid authorization header format"
	}
	return token, ""
}

// currentUser 返回 Require 写入的身份。只有路由漏挂 Require 时才会失败（写 401）。
func currentUser(w http.ResponseWriter, r *http.Request) (auth.Identity, bool) {
	id, ok := auth.IdentityFrom(r.Context())
	if !ok {
		http.Error(w, "未授权", http.StatusUnauthorized)
	}
	return id, ok
}
