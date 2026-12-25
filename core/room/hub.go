package room

import (
	"context"
	"encoding/json"
	"fmt"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"time"

	"Bt1QFM/logger"
	"Bt1QFM/model"

	"github.com/gorilla/websocket"
)

// MessageType 消息类型
type MessageType string

const (
	// 系统消息
	MsgTypeJoin            MessageType = "join"             // 加入房间
	MsgTypeLeave           MessageType = "leave"            // 离开房间
	MsgTypePing            MessageType = "ping"             // 心跳
	MsgTypePong            MessageType = "pong"             // 心跳响应
	MsgTypeConnectionState MessageType = "connection_state" // 连接状态通知

	// 聊天消息
	MsgTypeChat       MessageType = "chat"        // 聊天消息
	MsgTypeSongSearch MessageType = "song_search" // 歌曲搜索结果
	MsgTypeNotice     MessageType = "notice"      // 只发给一个人的提示（搜歌没结果、消息没发出去），不存进聊天记录

	// 播放控制消息
	MsgTypePlay            MessageType = "play"             // 播放
	MsgTypePause           MessageType = "pause"            // 暂停
	MsgTypeSeek            MessageType = "seek"             // 跳转
	MsgTypeNext            MessageType = "next"             // 下一首
	MsgTypePrev            MessageType = "prev"             // 上一首
	MsgTypePlayback        MessageType = "playback"         // 播放状态更新
	MsgTypeSongAdd         MessageType = "song_add"         // 添加歌曲
	MsgTypeSongDel         MessageType = "song_del"         // 删除歌曲
	MsgTypePlaylist        MessageType = "playlist"         // 歌单更新
	MsgTypePlaylistReorder MessageType = "playlist_reorder" // 歌单重排序
	MsgTypeMasterSync      MessageType = "master_sync"      // 房主播放状态同步（房主 -> 其他用户）
	MsgTypeMasterReport    MessageType = "master_report"    // 房主上报播放状态（房主 -> 服务端）
	MsgTypeMasterRequest   MessageType = "master_request"   // 请求房主播放状态（用户 -> 服务端 -> 房主）

	// 听歌模式消息
	MsgTypeMasterModeChange MessageType = "master_mode" // 房主模式变更通知
	MsgTypeSongPlay         MessageType = "song_play"   // 播放歌曲（添加到歌单并播放）

	// 权限消息
	MsgTypeTransferOwner MessageType = "transfer_owner" // 转让房主
	MsgTypeGrantControl  MessageType = "grant_control"  // 授权控制
	MsgTypeRoleUpdate    MessageType = "role_update"    // 角色更新
	MsgTypeMemberMode    MessageType = "member_mode"    // 成员切换了聊天/一起听模式，广播给全房间，成员列表据此更新

	// 房间管理消息
	MsgTypeRoomDisband MessageType = "room_disband" // 房间解散

	// 切歌同步消息（任意有权限用户切歌后广播给所有 listen 用户）
	MsgTypeSongChange MessageType = "song_change" // 切换歌曲
)

// WSMessage WebSocket 消息结构
type WSMessage struct {
	Type      MessageType     `json:"type"`
	RoomID    string          `json:"roomId,omitempty"`
	UserID    int64           `json:"userId,omitempty"`
	Username  string          `json:"username,omitempty"`
	Data      json.RawMessage `json:"data,omitempty"`
	Timestamp int64           `json:"timestamp"`
}

// ChatData 聊天消息数据。ID 是存进聊天记录后的消息 id，只在广播里有（客户端发来的没有），
// 与历史消息接口里的 id 相同：前端据此把进房时取回的记录与在那之前收到的广播去重
type ChatData struct {
	ID      int64  `json:"id,omitempty"`
	Content string `json:"content"`
}

// NoticeData 只发给一个人的提示（MsgTypeNotice）。Draft 是没发出去的那条聊天的原文：
// 发送时输入框已经清空，前端把它放回去，不用整段重打
type NoticeData struct {
	Content string `json:"content"`
	Draft   string `json:"draft,omitempty"`
}

// noticeMessage 是发给房间 roomID 里用户 userID 的一条提示
func noticeMessage(roomID string, userID int64, notice NoticeData) *WSMessage {
	data, _ := json.Marshal(&notice)
	return &WSMessage{Type: MsgTypeNotice, RoomID: roomID, UserID: userID, Data: data}
}

// SongSearchData 歌曲搜索结果数据。卡片与存进聊天记录的同一份（model.SongCard），
// 广播与历史消息接口里的形状一致
type SongSearchData struct {
	ID    int64              `json:"id"` // 聊天记录里的消息 id，同 ChatData.ID
	Query string             `json:"query"`
	Songs model.SongCardList `json:"songs"`
}

// PlaybackData 播放控制数据
type PlaybackData struct {
	Position     float64     `json:"position,omitempty"`
	IsPlaying    bool        `json:"isPlaying,omitempty"`
	CurrentIndex int         `json:"currentIndex,omitempty"`
	CurrentSong  interface{} `json:"currentSong,omitempty"`
}

// MasterSyncData 房主播放同步数据
type MasterSyncData struct {
	SongID     string  `json:"songId"`           // 当前歌曲ID
	SongName   string  `json:"songName"`         // 歌曲名称
	Artist     string  `json:"artist"`           // 艺术家
	Cover      string  `json:"cover,omitempty"`  // 封面
	Duration   int     `json:"duration"`         // 歌曲总时长（毫秒）
	Position   float64 `json:"position"`         // 当前播放位置（秒）
	IsPlaying  bool    `json:"isPlaying"`        // 是否正在播放
	HlsURL     string  `json:"hlsUrl,omitempty"` // HLS 播放地址
	ServerTime int64   `json:"serverTime"`       // 服务器时间戳（毫秒）
	MasterID   int64   `json:"masterId"`         // 房主用户ID
	MasterName string  `json:"masterName"`       // 房主用户名
}

// SongData 歌曲操作数据
type SongData struct {
	SongID   string      `json:"songId"`
	Name     string      `json:"name"`
	Artist   string      `json:"artist"`
	Cover    string      `json:"cover,omitempty"`
	Duration int         `json:"duration,omitempty"`
	Source   string      `json:"source,omitempty"`
	Position int         `json:"position,omitempty"`
	Extra    interface{} `json:"extra,omitempty"`
}

// ControlData 控制权限数据
type ControlData struct {
	TargetUserID int64 `json:"targetUserId"`
	CanControl   bool  `json:"canControl,omitempty"`
}

// SongChangeData 切歌同步数据（广播给所有 listen 用户）
type SongChangeData struct {
	SongID        string  `json:"songId"`        // 歌曲ID
	SongName      string  `json:"songName"`      // 歌曲名称
	Artist        string  `json:"artist"`        // 艺术家
	Cover         string  `json:"cover"`         // 封面
	Duration      int     `json:"duration"`      // 时长（毫秒）
	HlsURL        string  `json:"hlsUrl"`        // HLS 播放地址
	Position      float64 `json:"position"`      // 从哪个位置开始播放（秒）
	IsPlaying     bool    `json:"isPlaying"`     // 是否播放
	ChangedBy     int64   `json:"changedBy"`     // 切歌用户ID
	ChangedByName string  `json:"changedByName"` // 切歌用户名
	Timestamp     int64   `json:"timestamp"`     // 时间戳
}

// ConnectionStateData 连接状态数据
type ConnectionStateData struct {
	State         string `json:"state"`                   // connected, disconnected, reconnecting
	Reason        string `json:"reason,omitempty"`        // 断线原因
	LastHeartbeat int64  `json:"lastHeartbeat,omitempty"` // 最后心跳时间
	ServerTime    int64  `json:"serverTime"`              // 服务器时间
}

// Client 是一个房间内的 WebSocket 连接。
//
// 并发约定：mode/lastHeartbeat/closed 只能通过方法在 mu 保护下读写；
// 向客户端发消息只能用 trySend——它保证不会向已关闭的 send 通道写入（否则整个进程 panic）。
type Client struct {
	Hub      *RoomHub
	Conn     *websocket.Conn
	RoomID   string
	UserID   int64
	Username string

	send chan []byte

	// member 是接入时查到的成员记录，只用于上线时向房间里的其他人宣布他是谁；
	// 之后的角色与权限变化以数据库为准，不在连接上同步
	member *model.RoomMember

	mu            sync.RWMutex
	mode          string // chat, listen
	lastHeartbeat int64  // 最后心跳时间（毫秒时间戳）
	closed        bool
	closeFrame    []byte // 关闭时 WritePump 发出的关闭帧内容；nil 为不带关闭码

	chat      chatBucket  // 这条连接发聊天的令牌桶，只在读循环里用（见 chat_limit.go）
	searching atomic.Bool // 这条连接发起的 /netease 搜歌还没完成：同时只跑一个
}

// clientSendBuffer 是每个连接的待发送消息缓冲。缓冲写满说明客户端消费不过来，会被断开。
const clientSendBuffer = 256

// NewClient 创建一个默认处于聊天模式的客户端。
func NewClient(hub *RoomHub, conn *websocket.Conn, roomID string, userID int64, username string) *Client {
	return &Client{
		Hub:      hub,
		Conn:     conn,
		RoomID:   roomID,
		UserID:   userID,
		Username: username,
		send:     make(chan []byte, clientSendBuffer),
		mode:     model.RoomModeChat,
	}
}

// trySend 非阻塞地投递消息；客户端已关闭或缓冲已满时返回 false。
func (c *Client) trySend(msg []byte) bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.closed {
		return false
	}
	select {
	case c.send <- msg:
		return true
	default:
		return false
	}
}

// closeSend 关闭发送通道（幂等，以第一次为准），WritePump 发完已排队的消息后发出关闭帧 frame 并关闭连接。
// frame 为 nil 时关闭帧不带关闭码；要告诉前端原因时用 websocket.FormatCloseMessage
func (c *Client) closeSend(frame []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.closed {
		c.closed = true
		c.closeFrame = frame
		close(c.send)
	}
}

func (c *Client) closingFrame() []byte {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.closeFrame
}

// GetMode 获取客户端模式（线程安全）
func (c *Client) GetMode() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.mode
}

func (c *Client) setMode(mode string) {
	c.mu.Lock()
	c.mode = mode
	c.mu.Unlock()
}

func (c *Client) touchHeartbeat() int64 {
	now := time.Now().UnixMilli()
	c.mu.Lock()
	c.lastHeartbeat = now
	c.mu.Unlock()
	return now
}

func (c *Client) heartbeat() int64 {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.lastHeartbeat
}

// 心跳检查参数：前端每 20 秒发一次 ping，允许丢失 4 次。
const (
	defaultHealthCheckInterval = 30 * time.Second
	defaultHeartbeatTimeout    = 90 * time.Second
)

// RoomHub 房间 WebSocket 管理中心。
//
// rooms/userClients 只在 Run 所在的 goroutine 里修改（mu 供其他 goroutine 读取）。
// Run 内部绝不能再向 register/unregister 通道发送：那会等待自己，导致所有房间永久卡死。
type RoomHub struct {
	// 房间 -> 客户端集合
	rooms map[string]map[*Client]bool

	// 用户 -> 客户端（一个用户在一个房间只能有一个连接）
	userClients map[string]*Client // key: roomID:userID

	register   chan *Client
	unregister chan *Client
	broadcast  chan *BroadcastMessage
	closeRooms chan roomClosing

	mu sync.RWMutex

	done chan struct{}

	healthCheckInterval time.Duration
	heartbeatTimeout    time.Duration
}

// BroadcastMessage 广播消息
type BroadcastMessage struct {
	RoomID    string
	Message   []byte
	ExcludeID int64  // 排除的用户ID（用于不向发送者回发）
	OnlyMode  string // 只发送给特定模式的用户（listen/chat）
}

// roomClosing 请求断开一个房间里的全部连接，断开前把 farewell 发给每条连接
type roomClosing struct {
	roomID   string
	farewell []byte
}

// NewRoomHub 创建房间 Hub
func NewRoomHub() *RoomHub {
	return &RoomHub{
		rooms:               make(map[string]map[*Client]bool),
		userClients:         make(map[string]*Client),
		register:            make(chan *Client),
		unregister:          make(chan *Client),
		broadcast:           make(chan *BroadcastMessage, 256),
		closeRooms:          make(chan roomClosing),
		done:                make(chan struct{}),
		healthCheckInterval: defaultHealthCheckInterval,
		heartbeatTimeout:    defaultHeartbeatTimeout,
	}
}

// Run 启动 Hub 主循环
func (h *RoomHub) Run() {
	ticker := time.NewTicker(h.healthCheckInterval)
	defer ticker.Stop()

	for {
		select {
		case client := <-h.register:
			h.registerClient(client)

		case client := <-h.unregister:
			h.removeClient(client)

		case msg := <-h.broadcast:
			h.broadcastToRoom(msg)

		case req := <-h.closeRooms:
			h.closeRoom(req)

		case <-ticker.C:
			h.performHealthCheck()

		case <-h.done:
			h.cleanup()
			return
		}
	}
}

// Stop 停止 Hub
func (h *RoomHub) Stop() {
	close(h.done)
}

// performHealthCheck 断开心跳超时的连接（在 Run goroutine 中执行）
func (h *RoomHub) performHealthCheck() {
	now := time.Now().UnixMilli()
	timeout := h.heartbeatTimeout.Milliseconds()

	for _, client := range h.allClients() {
		last := client.heartbeat()
		if last == 0 || now-last <= timeout {
			continue
		}
		logger.Warn("client heartbeat timeout, closing connection",
			logger.String("room", client.RoomID),
			logger.Int64("user", client.UserID),
			logger.Int64("lastHeartbeat", last),
			logger.Int64("timeout", timeout))
		h.sendConnectionState(client, "disconnected", "heartbeat_timeout")
		h.removeClient(client)
	}
}

func (h *RoomHub) allClients() []*Client {
	h.mu.RLock()
	defer h.mu.RUnlock()
	var clients []*Client
	for _, set := range h.rooms {
		for client := range set {
			clients = append(clients, client)
		}
	}
	return clients
}

// sendConnectionState 发送连接状态通知
func (h *RoomHub) sendConnectionState(client *Client, state, reason string) {
	now := time.Now().UnixMilli()
	data, err := json.Marshal(&ConnectionStateData{
		State:         state,
		Reason:        reason,
		LastHeartbeat: client.heartbeat(),
		ServerTime:    now,
	})
	if err != nil {
		return
	}
	msg, err := json.Marshal(&WSMessage{
		Type:      MsgTypeConnectionState,
		RoomID:    client.RoomID,
		UserID:    client.UserID,
		Username:  client.Username,
		Data:      data,
		Timestamp: now,
	})
	if err != nil {
		return
	}
	client.trySend(msg)
}

// registerClient 注册客户端；同一用户在同一房间的旧连接会被替换（在 Run goroutine 中执行）。
//
// 谁在线以 hub 里的连接为准：用户在这个房间的第一条连接接入时，向其他人宣布他上线；
// 新连接替换旧连接时他一直在线，既不宣布离开，也不重复宣布上线。
func (h *RoomHub) registerClient(client *Client) {
	client.touchHeartbeat()
	userKey := h.userKey(client.RoomID, client.UserID)

	// 新旧连接在同一把锁里交换：任何时刻房间里一个用户只有一条连接（在线成员与人数都按连接数），
	// 之后再移除旧连接时 userClients 已指向新连接，removeClient 不会宣布他离开
	h.mu.Lock()
	if h.rooms[client.RoomID] == nil {
		h.rooms[client.RoomID] = make(map[*Client]bool)
	}
	old := h.userClients[userKey]
	delete(h.rooms[client.RoomID], old)
	h.rooms[client.RoomID][client] = true
	h.userClients[userKey] = client
	h.mu.Unlock()

	if old != nil {
		h.sendConnectionState(old, "disconnected", "replaced_by_new_connection")
		h.removeClient(old)
	}
	h.sendConnectionState(client, "connected", "")
	if old == nil {
		h.announceJoin(client)
	}

	logger.Info("client registered",
		logger.String("room", client.RoomID),
		logger.Int64("user", client.UserID),
		logger.String("username", client.Username))
}

// removeClient 移除客户端（幂等，在 Run goroutine 中执行）。
// 被新连接替换掉的旧连接稍后再注销时，不能误删新连接的映射。
// 移除的是这个用户在房间里的最后一条连接时，向其他人宣布他离开。
func (h *RoomHub) removeClient(client *Client) {
	roomID := client.RoomID
	userKey := h.userKey(roomID, client.UserID)

	h.mu.Lock()
	if set, ok := h.rooms[roomID]; ok {
		delete(set, client)
		if len(set) == 0 {
			delete(h.rooms, roomID)
		}
	}
	left := h.userClients[userKey] == client
	if left {
		delete(h.userClients, userKey)
	}
	h.mu.Unlock()

	client.closeSend(nil)
	if left {
		h.announce(client, &WSMessage{Type: MsgTypeLeave, RoomID: roomID, UserID: client.UserID})
	}

	logger.Info("client unregistered",
		logger.String("room", roomID),
		logger.Int64("user", client.UserID))
}

// announceJoin 宣布 client 的用户上线，带上他的成员信息（与 GET /api/rooms/{id} 的 members 同一形状）
func (h *RoomHub) announceJoin(client *Client) {
	msg := &WSMessage{Type: MsgTypeJoin, RoomID: client.RoomID, UserID: client.UserID, Username: client.Username}
	if client.member != nil {
		data, err := json.Marshal(onlineMember(client, client.member))
		if err == nil {
			msg.Data = data
		}
	}
	h.announce(client, msg)
}

// announce 把 client 的用户上线或离开告诉房间里的其他人（在 Run goroutine 中执行）。
// 发送缓冲已满的连接这次收不到，也不在这里断开它（断开又会触发一次宣布），由下一次广播断开
func (h *RoomHub) announce(client *Client, msg *WSMessage) {
	msg.Timestamp = time.Now().UnixMilli()
	data, err := json.Marshal(msg)
	if err != nil {
		return
	}
	for _, other := range h.GetRoomClients(client.RoomID) {
		if other.UserID != client.UserID {
			other.trySend(data)
		}
	}
}

// onlineMember 是一个在线成员对外的样子：在线与模式取自连接，角色与权限取自成员记录
func onlineMember(client *Client, member *model.RoomMember) model.RoomMemberOnline {
	return model.RoomMemberOnline{
		UserID:     client.UserID,
		Username:   client.Username,
		Role:       member.Role,
		Mode:       client.GetMode(),
		CanControl: member.CanControl,
		JoinedAt:   member.JoinedAt.UnixMilli(),
	}
}

// broadcastToRoom 向房间广播消息（在 Run goroutine 中执行）
func (h *RoomHub) broadcastToRoom(msg *BroadcastMessage) {
	for _, client := range h.GetRoomClients(msg.RoomID) {
		if msg.ExcludeID > 0 && client.UserID == msg.ExcludeID {
			continue
		}
		if msg.OnlyMode != "" && client.GetMode() != msg.OnlyMode {
			continue
		}
		if !client.trySend(msg.Message) {
			// 发送缓冲区满：客户端跟不上，断开它
			h.removeClient(client)
		}
	}
}

// cleanup 关闭所有连接
func (h *RoomHub) cleanup() {
	for _, client := range h.allClients() {
		client.closeSend(nil)
	}
	h.mu.Lock()
	h.rooms = make(map[string]map[*Client]bool)
	h.userClients = make(map[string]*Client)
	h.mu.Unlock()
}

// userKey 生成用户键
func (h *RoomHub) userKey(roomID string, userID int64) string {
	return fmt.Sprintf("%s:%d", roomID, userID)
}

// Register 注册客户端；Hub 已停止时直接关闭该客户端。
func (h *RoomHub) Register(client *Client) {
	select {
	case h.register <- client:
	case <-h.done:
		client.closeSend(nil)
	}
}

// Unregister 注销客户端；Hub 已停止时直接返回，避免读协程永久阻塞。
func (h *RoomHub) Unregister(client *Client) {
	select {
	case h.unregister <- client:
	case <-h.done:
	}
}

// CloseRoom 断开房间里的全部连接（房间解散后）：每条连接先收到 farewell，再以 CloseRoomClosed 关闭。
// 前端漏掉 farewell（或不处理它）也会因关闭码退出房间、不再重连。Hub 已停止时直接返回
func (h *RoomHub) CloseRoom(roomID string, farewell *WSMessage) error {
	farewell.Timestamp = time.Now().UnixMilli()
	data, err := json.Marshal(farewell)
	if err != nil {
		return err
	}
	select {
	case h.closeRooms <- roomClosing{roomID: roomID, farewell: data}:
	case <-h.done:
	}
	return nil
}

// closeRoom 执行 CloseRoom（在 Run goroutine 中执行）。先关掉全部连接再逐个移除：
// 移除时向房间里其他人宣布离开，此时他们都已关闭，不会收到这些多余的离开消息
func (h *RoomHub) closeRoom(req roomClosing) {
	clients := h.GetRoomClients(req.roomID)
	frame := websocket.FormatCloseMessage(CloseRoomClosed, "room closed")
	for _, client := range clients {
		client.trySend(req.farewell)
		client.closeSend(frame)
	}
	for _, client := range clients {
		h.removeClient(client)
	}
}

// Broadcast 广播消息到房间
func (h *RoomHub) Broadcast(roomID string, message []byte, excludeUserID int64, onlyMode string) {
	select {
	case h.broadcast <- &BroadcastMessage{RoomID: roomID, Message: message, ExcludeID: excludeUserID, OnlyMode: onlyMode}:
	case <-h.done:
	}
}

// BroadcastWSMessage 广播 WSMessage
func (h *RoomHub) BroadcastWSMessage(roomID string, msg *WSMessage, excludeUserID int64, onlyMode string) error {
	msg.Timestamp = time.Now().UnixMilli()
	data, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	h.Broadcast(roomID, data, excludeUserID, onlyMode)
	return nil
}

// GetRoomClients 获取房间所有客户端
func (h *RoomHub) GetRoomClients(roomID string) []*Client {
	h.mu.RLock()
	defer h.mu.RUnlock()

	clients := h.rooms[roomID]
	result := make([]*Client, 0, len(clients))
	for client := range clients {
		result = append(result, client)
	}
	return result
}

// GetClient 获取指定用户的客户端
func (h *RoomHub) GetClient(roomID string, userID int64) *Client {
	h.mu.RLock()
	defer h.mu.RUnlock()

	return h.userClients[h.userKey(roomID, userID)]
}

// SendToUser 发送消息给指定用户
func (h *RoomHub) SendToUser(roomID string, userID int64, msg *WSMessage) error {
	client := h.GetClient(roomID, userID)
	if client == nil {
		return fmt.Errorf("user not found: %d", userID)
	}

	msg.Timestamp = time.Now().UnixMilli()
	data, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	if !client.trySend(data) {
		return fmt.Errorf("send buffer full or closed for user: %d", userID)
	}
	return nil
}

// UpdateClientMode 更新客户端模式
func (h *RoomHub) UpdateClientMode(roomID string, userID int64, mode string) {
	if client := h.GetClient(roomID, userID); client != nil {
		client.setMode(mode)
	}
}

// ========== Client 读写循环 ==========

// ReadPump 读取消息循环
func (c *Client) ReadPump(ctx context.Context, handler func(ctx context.Context, client *Client, msg *WSMessage)) {
	defer func() {
		c.Hub.Unregister(c)
		c.Conn.Close()
	}()

	c.Conn.SetReadLimit(model.ChatFrameMaxBytes)
	c.Conn.SetReadDeadline(time.Now().Add(60 * time.Second))
	c.Conn.SetPongHandler(func(string) error {
		c.Conn.SetReadDeadline(time.Now().Add(60 * time.Second))
		return nil
	})

	for {
		select {
		case <-ctx.Done():
			return
		default:
		}

		_, message, err := c.Conn.ReadMessage()
		if err != nil {
			if websocket.IsUnexpectedCloseError(err, websocket.CloseGoingAway, websocket.CloseAbnormalClosure) {
				logger.Warn("websocket read error",
					logger.ErrorField(err),
					logger.String("room", c.RoomID),
					logger.Int64("user", c.UserID))
			}
			return
		}

		var msg WSMessage
		if err := json.Unmarshal(message, &msg); err != nil {
			logger.Warn("invalid message format",
				logger.ErrorField(err),
				logger.String("room", c.RoomID))
			continue
		}

		if msg.Type == MsgTypePing {
			c.replyPong()
			continue
		}

		c.handle(ctx, handler, &msg)
	}
}

// handle 把一条消息交给 handler；handler 里 panic 只让这一条失败（见 recoverMessage），读循环照常继续
func (c *Client) handle(ctx context.Context, handler func(ctx context.Context, client *Client, msg *WSMessage), msg *WSMessage) {
	defer recoverMessage(c.RoomID, c.UserID, string(msg.Type), func(notice NoticeData) {
		if data, err := json.Marshal(noticeMessage(c.RoomID, c.UserID, notice)); err == nil {
			c.trySend(data)
		}
	})
	handler(ctx, c, msg)
}

// recoverMessage 由处理房间消息的协程 defer 调用（读循环里的每条消息、/netease 搜歌）：panic 时记日志，
// 用 tell 告诉发起人这条操作没有完成，协程正常结束。这些协程没有 net/http 的 recover 兜底：
// 原来一处 panic 让整个进程退出，所有房间一起断开
func recoverMessage(roomID string, userID int64, what string, tell func(NoticeData)) {
	p := recover()
	if p == nil {
		return
	}
	logger.Error("处理房间消息时 panic",
		logger.String("room", roomID),
		logger.Int64("user", userID),
		logger.String("type", what),
		logger.Any("panic", p),
		logger.String("stack", string(debug.Stack())))
	tell(NoticeData{Content: "这条操作没有完成，请重试"})
}

// replyPong 记录心跳并回复 pong（携带服务器时间，前端用于校准时钟）
func (c *Client) replyPong() {
	beat := c.touchHeartbeat()
	data, _ := json.Marshal(&ConnectionStateData{
		State:         "pong",
		LastHeartbeat: beat,
		ServerTime:    time.Now().UnixMilli(),
	})
	if pong, err := json.Marshal(&WSMessage{Type: MsgTypePong, Data: data, Timestamp: time.Now().UnixMilli()}); err == nil {
		c.trySend(pong)
	}
}

// WritePump 写入消息循环
func (c *Client) WritePump() {
	ticker := time.NewTicker(30 * time.Second)
	defer func() {
		ticker.Stop()
		c.Conn.Close()
	}()

	for {
		select {
		case message, ok := <-c.send:
			c.Conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if !ok {
				// Hub 关闭了通道
				c.Conn.WriteMessage(websocket.CloseMessage, c.closingFrame())
				return
			}

			// 一条消息一帧：前端对每一帧整体 JSON.parse，拼在一起的几条消息会被整帧丢弃
			if err := c.Conn.WriteMessage(websocket.TextMessage, message); err != nil {
				return
			}

		case <-ticker.C:
			c.Conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if err := c.Conn.WriteMessage(websocket.PingMessage, nil); err != nil {
				return
			}
		}
	}
}
