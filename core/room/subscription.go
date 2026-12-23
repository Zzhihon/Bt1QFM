package room

import (
	"encoding/json"
	"sync"
	"time"

	"Bt1QFM/logger"
)

// PlaybackSubscription 播放状态订阅管理器
// 管理房间内听歌模式用户的订阅关系，实现高效的播放状态推送
type PlaybackSubscription struct {
	mu sync.RWMutex
	// 房间ID -> 订阅者集合 (userID -> Client)
	subscribers map[string]map[int64]*Client
	// 房间ID -> 处于听歌模式的房主 userID。
	// 记录的是"房主选择了听歌模式"这一状态而非连接：房主断线重连不应清除它，
	// 只有房主主动切回聊天模式（ClearMaster）或房间解散（CleanupRoom）才清除。
	masters map[string]int64
}

// 全局订阅管理器实例
var subscriptionManager *PlaybackSubscription
var subscriptionOnce sync.Once

// GetSubscriptionManager 获取订阅管理器单例
func GetSubscriptionManager() *PlaybackSubscription {
	subscriptionOnce.Do(func() {
		subscriptionManager = &PlaybackSubscription{
			subscribers: make(map[string]map[int64]*Client),
			masters:     make(map[string]int64),
		}
	})
	return subscriptionManager
}

// Subscribe 订阅房间播放状态
// 当用户切换到 listen 模式时调用
func (s *PlaybackSubscription) Subscribe(roomID string, client *Client) {
	if client == nil {
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if s.subscribers[roomID] == nil {
		s.subscribers[roomID] = make(map[int64]*Client)
	}
	s.subscribers[roomID][client.UserID] = client

	logger.Info("用户订阅播放状态",
		logger.String("roomId", roomID),
		logger.Int64("userId", client.UserID),
		logger.String("username", client.Username),
		logger.Int("totalSubscribers", len(s.subscribers[roomID])))
}

// Unsubscribe 取消订阅
// 当用户切换到 chat 模式或离开房间时调用
func (s *PlaybackSubscription) Unsubscribe(roomID string, userID int64) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if subs, ok := s.subscribers[roomID]; ok {
		delete(subs, userID)
		if len(subs) == 0 {
			delete(s.subscribers, roomID)
		}
		logger.Info("用户取消订阅播放状态",
			logger.String("roomId", roomID),
			logger.Int64("userId", userID))
	}
}

// detach 在连接断开时移除该连接的订阅。
// 按连接指针比较：同一用户已被新连接替换时，不能误删新连接的订阅。
func (s *PlaybackSubscription) detach(roomID string, client *Client) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if subs := s.subscribers[roomID]; subs[client.UserID] == client {
		delete(subs, client.UserID)
		if len(subs) == 0 {
			delete(s.subscribers, roomID)
		}
	}
}

// SetMaster 设置房主为发布者
// 当房主进入 listen 模式时调用
func (s *PlaybackSubscription) SetMaster(roomID string, client *Client) {
	if client == nil {
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	s.masters[roomID] = client.UserID
	logger.Info("房主进入一起听模式",
		logger.String("roomId", roomID),
		logger.Int64("masterId", client.UserID),
		logger.String("masterName", client.Username))
}

// ClearMaster 清除房主发布者状态
// 当房主退出 listen 模式时调用
func (s *PlaybackSubscription) ClearMaster(roomID string) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if masterID, ok := s.masters[roomID]; ok {
		logger.Info("房主退出一起听模式",
			logger.String("roomId", roomID),
			logger.Int64("masterId", masterID))
		delete(s.masters, roomID)
	}
}

// IsMasterInListenMode 检查房主是否在听歌模式
func (s *PlaybackSubscription) IsMasterInListenMode(roomID string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	_, ok := s.masters[roomID]
	return ok
}

// HasSubscribers 检查房间是否有订阅者
func (s *PlaybackSubscription) HasSubscribers(roomID string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.subscribers[roomID]) > 0
}

// Publish 发布播放状态给所有订阅者
// excludeUserID: 排除的用户ID（通常是房主自己）
func (s *PlaybackSubscription) Publish(roomID string, state *MasterSyncData, excludeUserID int64) {
	s.mu.RLock()
	subs := s.subscribers[roomID]
	if len(subs) == 0 {
		s.mu.RUnlock()
		return
	}

	// 复制订阅者列表，避免长时间持锁
	clients := make([]*Client, 0, len(subs))
	for uid, client := range subs {
		if uid != excludeUserID {
			clients = append(clients, client)
		}
	}
	s.mu.RUnlock()

	if len(clients) == 0 {
		return
	}

	// 构建消息
	data, err := json.Marshal(state)
	if err != nil {
		logger.Warn("序列化播放状态失败", logger.ErrorField(err))
		return
	}

	msg := &WSMessage{
		Type:      MsgTypeMasterSync,
		RoomID:    roomID,
		UserID:    state.MasterID,
		Username:  state.MasterName,
		Data:      data,
		Timestamp: time.Now().UnixMilli(),
	}
	msgBytes, err := json.Marshal(msg)
	if err != nil {
		logger.Warn("序列化WebSocket消息失败", logger.ErrorField(err))
		return
	}

	// 发送给所有订阅者
	for _, client := range clients {
		if !client.trySend(msgBytes) {
			logger.Warn("订阅者发送缓冲区满或连接已关闭",
				logger.String("roomId", roomID),
				logger.Int64("userId", client.UserID))
		}
	}
}

// CleanupRoom 清理房间的所有订阅
// 当房间关闭时调用
func (s *PlaybackSubscription) CleanupRoom(roomID string) {
	s.mu.Lock()
	defer s.mu.Unlock()

	delete(s.subscribers, roomID)
	delete(s.masters, roomID)

	logger.Info("房间订阅已清理", logger.String("roomId", roomID))
}
