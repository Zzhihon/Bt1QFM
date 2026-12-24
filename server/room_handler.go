package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"Bt1QFM/core/room"
	"Bt1QFM/logger"
	"Bt1QFM/model"
	"Bt1QFM/repository"

	"github.com/gorilla/mux"
	"github.com/gorilla/websocket"
)

// RoomHandler 房间 HTTP 处理器
type RoomHandler struct {
	manager  *room.RoomManager
	users    repository.UserRepository
	upgrader websocket.Upgrader
}

// NewRoomHandler 创建房间处理器
func NewRoomHandler(manager *room.RoomManager, users repository.UserRepository) *RoomHandler {
	return &RoomHandler{
		manager: manager,
		users:   users,
		upgrader: websocket.Upgrader{
			CheckOrigin: func(r *http.Request) bool { return true },
		},
	}
}

// displayName 按 ID 从库里读用户名：令牌 7 天有效，里面的用户名在改名后就过时了（T-REL-31）。
// 读不到时已写好响应，返回 false
func (h *RoomHandler) displayName(w http.ResponseWriter, userID int64) (string, bool) {
	user, err := h.users.GetUserByID(userID)
	if err != nil {
		logger.Error("读取用户失败", logger.Int64("userId", userID), logger.ErrorField(err))
		http.Error(w, "读取用户信息失败", http.StatusInternalServerError)
		return "", false
	}
	if user == nil {
		http.Error(w, "用户不存在", http.StatusUnauthorized)
		return "", false
	}
	return user.Username, true
}

// ========== HTTP 处理器 ==========

// CreateRoomRequest 创建房间请求
type CreateRoomRequest struct {
	Name string `json:"name"`
}

// CreateRoomResponse 创建房间响应
type CreateRoomResponse struct {
	Room *model.Room `json:"room"`
}

// CreateRoomHandler 创建房间
func (h *RoomHandler) CreateRoomHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	// 从上下文获取用户信息
	caller, ok := currentUser(w, r)
	if !ok {
		return
	}
	userID := caller.UserID

	var req CreateRoomRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "无效的请求", http.StatusBadRequest)
		return
	}

	if req.Name == "" {
		username, ok := h.displayName(w, userID)
		if !ok {
			return
		}
		req.Name = username + "的房间"
	}

	room, err := h.manager.CreateRoom(ctx, userID, req.Name)
	if err != nil {
		writeRoomError(w, err, "创建房间失败")
		return
	}

	writeJSON(w, http.StatusOK, &CreateRoomResponse{Room: room})
}

// JoinRoomRequest 加入房间请求
type JoinRoomRequest struct {
	RoomID string `json:"roomId"`
}

// JoinRoomResponse 加入房间响应
type JoinRoomResponse struct {
	Room   *model.Room       `json:"room"`
	Member *model.RoomMember `json:"member"`
}

// JoinRoomHandler 加入房间
func (h *RoomHandler) JoinRoomHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	caller, ok := currentUser(w, r)
	if !ok {
		return
	}
	userID := caller.UserID

	var req JoinRoomRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "无效的请求", http.StatusBadRequest)
		return
	}

	if req.RoomID == "" {
		http.Error(w, "房间ID不能为空", http.StatusBadRequest)
		return
	}

	roomInfo, member, err := h.manager.JoinRoom(ctx, req.RoomID, userID)
	if err != nil {
		writeRoomError(w, err, "加入房间失败")
		return
	}

	writeJSON(w, http.StatusOK, &JoinRoomResponse{Room: roomInfo, Member: member})
}

// LeaveRoomRequest 离开房间请求。离开不转让房主（见 RoomManager.LeaveRoom），旧客户端带的 transferTo 照常忽略
type LeaveRoomRequest struct {
	RoomID string `json:"roomId"`
}

// LeaveRoomHandler 离开房间
func (h *RoomHandler) LeaveRoomHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	caller, ok := currentUser(w, r)
	if !ok {
		return
	}
	userID := caller.UserID

	var req LeaveRoomRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "无效的请求", http.StatusBadRequest)
		return
	}

	if err := h.manager.LeaveRoom(ctx, req.RoomID, userID); err != nil {
		writeRoomError(w, err, "离开房间失败")
		return
	}

	writeJSON(w, http.StatusOK, map[string]string{"message": "已离开房间"})
}

// GetRoomHandler 获取房间信息
func (h *RoomHandler) GetRoomHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	vars := mux.Vars(r)
	roomID := vars["room_id"]

	roomInfo, err := h.manager.GetRoomInfo(ctx, roomID)
	if err != nil {
		writeRoomError(w, err, "获取房间信息失败")
		return
	}

	writeJSON(w, http.StatusOK, roomInfo)
}

// GetPlaylistHandler 获取房间歌单
func (h *RoomHandler) GetPlaylistHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	vars := mux.Vars(r)
	roomID := vars["room_id"]

	playlist, err := h.manager.GetPlaylist(ctx, roomID)
	if err != nil {
		writeRoomError(w, err, "获取房间歌单失败")
		return
	}

	writeJSON(w, http.StatusOK, playlist)
}

// GetPlaybackHandler 获取播放状态
func (h *RoomHandler) GetPlaybackHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	vars := mux.Vars(r)
	roomID := vars["room_id"]

	state, err := h.manager.GetPlayback(ctx, roomID)
	if err != nil {
		writeRoomError(w, err, "获取播放状态失败")
		return
	}

	if state == nil {
		state = &model.RoomPlaybackState{}
	}

	writeJSON(w, http.StatusOK, state)
}

// AddSongRequest 添加歌曲请求
type AddSongRequest struct {
	SongID   string `json:"songId"`
	Name     string `json:"name"`
	Artist   string `json:"artist"`
	Cover    string `json:"cover,omitempty"`
	Duration int    `json:"duration,omitempty"`
	Source   string `json:"source,omitempty"`
}

// AddSongHandler 添加歌曲到房间歌单 (HTTP API)
func (h *RoomHandler) AddSongHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	vars := mux.Vars(r)
	roomID := vars["room_id"]

	// 从上下文获取用户信息
	caller, ok := currentUser(w, r)
	if !ok {
		return
	}
	userID := caller.UserID

	var req AddSongRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "无效的请求", http.StatusBadRequest)
		return
	}

	if req.SongID == "" || req.Name == "" {
		http.Error(w, "歌曲ID和名称不能为空", http.StatusBadRequest)
		return
	}

	// 添加歌曲到歌单
	songData := &room.SongData{
		SongID:   req.SongID,
		Name:     req.Name,
		Artist:   req.Artist,
		Cover:    req.Cover,
		Duration: req.Duration,
		Source:   req.Source,
	}

	if _, err := h.manager.AddSong(ctx, roomID, userID, songData); err != nil {
		writeRoomError(w, err, "添加歌曲失败")
		return
	}

	logger.Info("HTTP API 添加歌曲成功",
		logger.String("roomId", roomID),
		logger.Int64("userId", userID),
		logger.String("songId", req.SongID),
		logger.String("songName", req.Name))

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"success": true,
		"message": "歌曲添加成功",
		"song": map[string]interface{}{
			"songId": req.SongID,
			"name":   req.Name,
			"artist": req.Artist,
		},
	})
}

// RemoveSongHandler 处理 DELETE /api/rooms/{room_id}/playlist?position=&songId=：删掉歌单里位置为 position 的这首歌。
// songId 是发起者看到的这首歌，歌单已被别人改过、那个位置上不是它时回 409，什么都不删
func (h *RoomHandler) RemoveSongHandler(w http.ResponseWriter, r *http.Request) {
	caller, ok := currentUser(w, r)
	if !ok {
		return
	}
	query := r.URL.Query()
	position, err := strconv.Atoi(query.Get("position"))
	songID := query.Get("songId")
	if err != nil || songID == "" {
		http.Error(w, "需要歌曲的位置 position 与 songId", http.StatusBadRequest)
		return
	}
	if err := h.manager.RemoveSong(r.Context(), mux.Vars(r)["room_id"], caller.UserID, position, songID); err != nil {
		writeRoomError(w, err, "移除歌曲失败")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"message": "已移除"})
}

// ReorderPlaylistRequest 是 PUT /api/rooms/{room_id}/playlist 的请求体：把第 fromIndex 首移到第 toIndex 首，
// songId 是发起者拖动的这首歌
type ReorderPlaylistRequest struct {
	FromIndex int    `json:"fromIndex"`
	ToIndex   int    `json:"toIndex"`
	SongID    string `json:"songId"`
}

// ReorderPlaylistHandler 处理 PUT /api/rooms/{room_id}/playlist：拖动排序。歌单已被别人改过时回 409，什么都不动
func (h *RoomHandler) ReorderPlaylistHandler(w http.ResponseWriter, r *http.Request) {
	caller, ok := currentUser(w, r)
	if !ok {
		return
	}
	var req ReorderPlaylistRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.SongID == "" {
		http.Error(w, "需要 fromIndex、toIndex 与 songId", http.StatusBadRequest)
		return
	}
	if err := h.manager.ReorderPlaylist(r.Context(), mux.Vars(r)["room_id"], caller.UserID, req.FromIndex, req.ToIndex, req.SongID); err != nil {
		writeRoomError(w, err, "调整歌曲顺序失败")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"message": "已调整顺序"})
}

// SwitchModeRequest 切换模式请求
type SwitchModeRequest struct {
	RoomID string `json:"roomId"`
	Mode   string `json:"mode"` // chat, listen
}

// SwitchModeHandler 切换模式
func (h *RoomHandler) SwitchModeHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	caller, ok := currentUser(w, r)
	if !ok {
		return
	}
	userID := caller.UserID

	var req SwitchModeRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "无效的请求", http.StatusBadRequest)
		return
	}

	if err := h.manager.SwitchMode(ctx, req.RoomID, userID, req.Mode); err != nil {
		writeRoomError(w, err, "切换模式失败")
		return
	}

	writeJSON(w, http.StatusOK, map[string]string{"message": "模式切换成功", "mode": req.Mode})
}

// TransferOwnerRequest 转让房主请求
type TransferOwnerRequest struct {
	RoomID       string `json:"roomId"`
	TargetUserID int64  `json:"targetUserId"`
}

// TransferOwnerHandler 转让房主
func (h *RoomHandler) TransferOwnerHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	caller, ok := currentUser(w, r)
	if !ok {
		return
	}
	userID := caller.UserID

	var req TransferOwnerRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "无效的请求", http.StatusBadRequest)
		return
	}

	if err := h.manager.TransferOwner(ctx, req.RoomID, userID, req.TargetUserID); err != nil {
		writeRoomError(w, err, "转让房主失败")
		return
	}

	writeJSON(w, http.StatusOK, map[string]string{"message": "房主转让成功"})
}

// GrantControlRequest 授权控制请求
type GrantControlRequest struct {
	RoomID       string `json:"roomId"`
	TargetUserID int64  `json:"targetUserId"`
	CanControl   bool   `json:"canControl"`
}

// GrantControlHandler 授权控制
func (h *RoomHandler) GrantControlHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	caller, ok := currentUser(w, r)
	if !ok {
		return
	}
	userID := caller.UserID

	var req GrantControlRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "无效的请求", http.StatusBadRequest)
		return
	}

	if err := h.manager.GrantControl(ctx, req.RoomID, userID, req.TargetUserID, req.CanControl); err != nil {
		writeRoomError(w, err, "修改控制权限失败")
		return
	}

	writeJSON(w, http.StatusOK, map[string]string{"message": "授权成功"})
}

// GetMessagesHandler 获取历史消息
func (h *RoomHandler) GetMessagesHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	vars := mux.Vars(r)
	roomID := vars["room_id"]

	limit := 50
	offset := 0
	if l := r.URL.Query().Get("limit"); l != "" {
		if parsed, err := strconv.Atoi(l); err == nil && parsed > 0 && parsed <= 100 {
			limit = parsed
		}
	}
	if o := r.URL.Query().Get("offset"); o != "" {
		if parsed, err := strconv.Atoi(o); err == nil && parsed >= 0 {
			offset = parsed
		}
	}

	messages, err := h.manager.GetMessages(ctx, roomID, limit, offset)
	if err != nil {
		writeRoomError(w, err, "获取聊天记录失败")
		return
	}

	writeJSON(w, http.StatusOK, messages)
}

// GetMyRoomsHandler 获取当前用户参与的房间列表
func (h *RoomHandler) GetMyRoomsHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	caller, ok := currentUser(w, r)
	if !ok {
		return
	}
	userID := caller.UserID

	rooms, err := h.manager.GetUserRooms(ctx, userID)
	if err != nil {
		writeRoomError(w, err, "获取房间列表失败")
		return
	}

	writeJSON(w, http.StatusOK, rooms)
}

// DisbandRoomRequest 解散房间请求
type DisbandRoomRequest struct {
	RoomID string `json:"roomId"`
}

// DisbandRoomHandler 解散房间（仅房主可操作）
func (h *RoomHandler) DisbandRoomHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	caller, ok := currentUser(w, r)
	if !ok {
		return
	}
	userID := caller.UserID

	var req DisbandRoomRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "无效的请求", http.StatusBadRequest)
		return
	}

	if req.RoomID == "" {
		http.Error(w, "房间ID不能为空", http.StatusBadRequest)
		return
	}

	if err := h.manager.DisbandRoom(ctx, req.RoomID, userID); err != nil {
		writeRoomError(w, err, "解散房间失败")
		return
	}

	writeJSON(w, http.StatusOK, map[string]string{"message": "房间已解散"})
}

// ========== WebSocket 处理器 ==========

// WebSocketHandler 处理 WebSocket 连接
func (h *RoomHandler) WebSocketHandler(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	roomID := vars["room_id"]

	// 身份只来自 Require 校验过的 token；query 里的 userId 仅用于发现前端身份错乱。
	caller, ok := currentUser(w, r)
	if !ok {
		return
	}
	if claimed := r.URL.Query().Get("userId"); claimed != "" && claimed != strconv.FormatInt(caller.UserID, 10) {
		logger.Warn("房间 WebSocket 的 userId 与 token 不一致，拒绝连接",
			logger.String("roomId", roomID),
			logger.String("claimedUserId", claimed),
			logger.Int64("tokenUserId", caller.UserID))
		http.Error(w, "用户身份与登录态不一致", http.StatusForbidden)
		return
	}
	userID := caller.UserID
	username, ok := h.displayName(w, userID)
	if !ok {
		return
	}

	// 房间是否还在由升级后的 Connect 判断：升级前回 404，浏览器只看得到 1006，分不出是房间没了还是网络断了，
	// 断线期间房间被解散的成员会一直重连。升级后以 room.CloseRoomClosed 关闭，前端据此不再重连
	ctx := r.Context()

	// 升级为 WebSocket 连接
	conn, err := h.upgrader.Upgrade(w, r, nil)
	if err != nil {
		logger.Error("WebSocket 升级失败", logger.ErrorField(err))
		return
	}

	// 创建客户端；Connect 查不到成员记录时以策略违规（1008）关闭这条连接，房间已解散时以 room.CloseRoomClosed 关闭，
	// 查询出错时以服务端错误（1011）关闭
	client := room.NewClient(h.manager.GetHub(), conn, roomID, userID, username)
	if err := h.manager.Connect(ctx, client); err != nil {
		logger.Warn("房间 WebSocket 接入被拒绝",
			logger.String("roomId", roomID),
			logger.Int64("userId", userID),
			logger.ErrorField(err))
		closing := websocket.FormatCloseMessage(websocket.CloseInternalServerErr, "internal error")
		switch {
		case errors.Is(err, room.ErrNotMember):
			closing = websocket.FormatCloseMessage(websocket.ClosePolicyViolation, "not a room member")
		case errors.Is(err, room.ErrRoomClosed):
			closing = websocket.FormatCloseMessage(room.CloseRoomClosed, "room closed")
		}
		conn.WriteControl(websocket.CloseMessage, closing, time.Now().Add(time.Second))
		conn.Close()
		return
	}

	// 启动读写协程
	go client.WritePump()
	go client.ReadPump(context.Background(), h.manager.HandleMessage)

	logger.Info("WebSocket 连接建立",
		logger.String("roomId", roomID),
		logger.Int64("userId", userID),
		logger.String("username", username))
}

// memberOnly 让 URL 带 {room_id} 的接口只对加入过该房间的用户开放：房间号只有 6 位、可以枚举，
// 没加入过的人不能读聊天记录、歌单与播放状态，也不能接入房间 WebSocket 往歌单里加歌；
// 要看就得先加入，加入会广播给房间里的人。这些路由对不存在的房间同样回 403。
// 离开房间不删除成员记录，离开后重新进入、断线重连都不受影响。
func (h *RoomHandler) memberOnly(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		caller, ok := currentUser(w, r)
		if !ok {
			return
		}
		roomID := mux.Vars(r)["room_id"]
		isMember, err := h.manager.IsMember(r.Context(), roomID, caller.UserID)
		if err != nil {
			logger.Warn("验证房间成员失败",
				logger.String("roomId", roomID),
				logger.Int64("userId", caller.UserID),
				logger.ErrorField(err))
			http.Error(w, "验证房间成员失败", http.StatusInternalServerError)
			return
		}
		if !isMember {
			http.Error(w, "您不是该房间的成员", http.StatusForbidden)
			return
		}
		next(w, r)
	}
}

// openRoomOnly 接在 memberOnly 之后，让已解散的房间对原成员回 404：解散不删成员记录，
// 否则原成员仍能读聊天记录、往已经清掉的歌单里加歌（会重新写出这个房间的 Redis 歌单，没人再读，也不会被清理）。
// 非成员在 memberOnly 就被 403 挡下，分辨不出房间号是否有效。
// WebSocket 路由不经过这里：它要升级后以 room.CloseRoomClosed 关闭，前端才分得出房间没了
func (h *RoomHandler) openRoomOnly(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		roomID := mux.Vars(r)["room_id"]
		open, err := h.manager.GetRoom(r.Context(), roomID)
		if err != nil {
			logger.Warn("查询房间失败", logger.String("roomId", roomID), logger.ErrorField(err))
			http.Error(w, "查询房间失败", http.StatusInternalServerError)
			return
		}
		if open == nil {
			http.Error(w, "房间不存在或已解散", http.StatusNotFound)
			return
		}
		next(w, r)
	}
}

// RegisterRoomRoutes 注册房间相关路由
func RegisterRoomRoutes(router *mux.Router, handler *RoomHandler, authMiddleware func(http.HandlerFunc) http.HandlerFunc) {
	member := func(next http.HandlerFunc) http.HandlerFunc { return authMiddleware(handler.memberOnly(next)) }
	openMember := func(next http.HandlerFunc) http.HandlerFunc { return member(handler.openRoomOnly(next)) }

	// HTTP API 路由
	router.HandleFunc("/api/rooms", authMiddleware(handler.CreateRoomHandler)).Methods(http.MethodPost)
	router.HandleFunc("/api/rooms/my", authMiddleware(handler.GetMyRoomsHandler)).Methods(http.MethodGet)
	router.HandleFunc("/api/rooms/join", authMiddleware(handler.JoinRoomHandler)).Methods(http.MethodPost)
	router.HandleFunc("/api/rooms/leave", authMiddleware(handler.LeaveRoomHandler)).Methods(http.MethodPost)
	router.HandleFunc("/api/rooms/disband", authMiddleware(handler.DisbandRoomHandler)).Methods(http.MethodPost)
	router.HandleFunc("/api/rooms/{room_id}", openMember(handler.GetRoomHandler)).Methods(http.MethodGet)
	router.HandleFunc("/api/rooms/{room_id}/playlist", openMember(handler.GetPlaylistHandler)).Methods(http.MethodGet)
	router.HandleFunc("/api/rooms/{room_id}/playlist", openMember(handler.AddSongHandler)).Methods(http.MethodPost)
	router.HandleFunc("/api/rooms/{room_id}/playlist", openMember(handler.RemoveSongHandler)).Methods(http.MethodDelete)
	router.HandleFunc("/api/rooms/{room_id}/playlist", openMember(handler.ReorderPlaylistHandler)).Methods(http.MethodPut)
	router.HandleFunc("/api/rooms/{room_id}/playback", openMember(handler.GetPlaybackHandler)).Methods(http.MethodGet)
	router.HandleFunc("/api/rooms/{room_id}/messages", openMember(handler.GetMessagesHandler)).Methods(http.MethodGet)
	router.HandleFunc("/api/rooms/mode", authMiddleware(handler.SwitchModeHandler)).Methods(http.MethodPost)
	router.HandleFunc("/api/rooms/transfer", authMiddleware(handler.TransferOwnerHandler)).Methods(http.MethodPost)
	router.HandleFunc("/api/rooms/control", authMiddleware(handler.GrantControlHandler)).Methods(http.MethodPost)

	// WebSocket 路由
	router.HandleFunc("/ws/room/{room_id}", member(handler.WebSocketHandler))

	logger.Info("房间系统API端点注册完成",
		logger.String("endpoints", "POST /api/rooms, GET /api/rooms/my, POST /api/rooms/join, POST /api/rooms/leave, POST /api/rooms/disband, GET /api/rooms/{id}, GET|POST|PUT|DELETE /api/rooms/{id}/playlist, WS /ws/room/{id}"))
}

// roomErrorStatus 是 core/room 给用户看的错误类别对应的状态码
var roomErrorStatus = map[room.Kind]int{
	room.NotFound:  http.StatusNotFound,
	room.Forbidden: http.StatusForbidden,
	room.Conflict:  http.StatusConflict,
	room.Invalid:   http.StatusBadRequest,
}

// writeRoomError 回应房间操作的错误：给用户看的错误（*room.Error）按类别回状态码与它的消息；
// 其余是内部错误（MySQL、Redis），记日志、回 500 与 failure，不把原文（可能带着数据库地址）发给客户端
func writeRoomError(w http.ResponseWriter, err error, failure string) {
	var userErr *room.Error
	if errors.As(err, &userErr) {
		http.Error(w, userErr.Message, roomErrorStatus[userErr.Kind])
		return
	}
	logger.Error(failure, logger.ErrorField(err))
	http.Error(w, failure, http.StatusInternalServerError)
}
