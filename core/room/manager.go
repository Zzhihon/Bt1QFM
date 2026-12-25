package room

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"sort"
	"strings"
	"sync"
	"time"

	"Bt1QFM/cache"
	"Bt1QFM/core/netease"
	"Bt1QFM/logger"
	"Bt1QFM/model"
	"Bt1QFM/repository"
)

// RoomManager 房间业务管理器
type RoomManager struct {
	repo          repository.RoomRepository
	cache         *cache.RoomCache
	hub           *RoomHub
	neteaseClient *netease.Client
	preheater     *preheater
	maxMembers    int

	// playlistMu 把歌单的每次改动与随后的广播串在一起：广播按提交顺序发出，后提交的那份不会先到、
	// 让各端停在较早的歌单上；本进程内的并发改动也不会在 WATCH 上互相冲突到重试用尽
	playlistMu sync.Mutex

	chat chatLimits // 每个用户发聊天的速度与正在跑的 /netease 搜歌（见 chat_limit.go）
}

// NewRoomManager 创建房间管理器；streams 用于在房主的歌快放完时预热下一首，neteaseClient 用于房间内的 /netease 搜歌
func NewRoomManager(repo repository.RoomRepository, roomCache *cache.RoomCache, hub *RoomHub, streams StreamPreparer, neteaseClient *netease.Client) *RoomManager {
	return &RoomManager{
		repo:          repo,
		cache:         roomCache,
		hub:           hub,
		neteaseClient: neteaseClient,
		preheater:     newPreheater(streams),
		maxMembers:    10,
	}
}

// ========== 房间管理 ==========

// CreateRoom 创建房间
func (m *RoomManager) CreateRoom(ctx context.Context, ownerID int64, roomName string) (*model.Room, error) {
	// 生成唯一房间ID
	roomID, err := m.generateUniqueRoomID(ctx)
	if err != nil {
		return nil, fmt.Errorf("生成房间ID失败: %w", err)
	}

	// 创建房间
	room := &model.Room{
		ID:         roomID,
		Name:       roomName,
		OwnerID:    ownerID,
		MaxMembers: m.maxMembers,
		Status:     model.RoomStatusActive,
		CreatedAt:  time.Now(),
		UpdatedAt:  time.Now(),
	}

	if err := m.repo.Create(ctx, room); err != nil {
		return nil, fmt.Errorf("创建房间失败: %w", err)
	}

	// 房主自动加入房间
	member := &model.RoomMember{
		RoomID:     roomID,
		UserID:     ownerID,
		Role:       model.RoomRoleOwner,
		Mode:       model.RoomModeChat,
		CanControl: true,
		JoinedAt:   time.Now(),
	}
	if err := m.repo.AddMember(ctx, member); err != nil {
		return nil, fmt.Errorf("房主加入房间失败: %w", err)
	}

	logger.Info("房间创建成功",
		logger.String("roomId", roomID),
		logger.Int64("ownerId", ownerID),
		logger.String("roomName", roomName))

	return room, nil
}

// generateUniqueRoomID 生成唯一的6位数字房间ID
func (m *RoomManager) generateUniqueRoomID(ctx context.Context) (string, error) {
	r := rand.New(rand.NewSource(time.Now().UnixNano()))

	for i := 0; i < 100; i++ { // 最多尝试100次
		// 生成6位数字 (100000-999999)
		id := fmt.Sprintf("%06d", r.Intn(900000)+100000)

		exists, err := m.repo.ExistsByID(ctx, id)
		if err != nil {
			return "", err
		}
		if !exists {
			return id, nil
		}
	}

	return "", errors.New("无法生成唯一房间ID")
}

// JoinRoom 加入房间
func (m *RoomManager) JoinRoom(ctx context.Context, roomID string, userID int64) (*model.Room, *model.RoomMember, error) {
	// 获取房间
	room, err := m.repo.GetByID(ctx, roomID)
	if err != nil {
		return nil, nil, fmt.Errorf("获取房间失败: %w", err)
	}
	if room == nil {
		return nil, nil, ErrRoomClosed
	}

	// 已经是成员（离开过、刷新过页面）的直接回来，不做人数检查
	existingMember, err := m.repo.GetMember(ctx, roomID, userID)
	if err != nil {
		return nil, nil, fmt.Errorf("查询成员失败: %w", err)
	}
	if existingMember != nil {
		return room, existingMember, nil
	}

	// 新成员：人数按此刻连着的人算（谁在线以 hub 里的连接为准）
	if len(m.hub.GetRoomClients(roomID)) >= room.MaxMembers {
		return nil, nil, userError(Conflict, "房间已满")
	}
	member := &model.RoomMember{
		RoomID:     roomID,
		UserID:     userID,
		Role:       model.RoomRoleMember,
		Mode:       model.RoomModeChat,
		CanControl: false,
		JoinedAt:   time.Now(),
	}
	if err := m.repo.AddMember(ctx, member); err != nil {
		return nil, nil, fmt.Errorf("加入房间失败: %w", err)
	}

	// 上线由随后接入的 WebSocket 宣布（见 RoomHub.registerClient）
	logger.Info("用户加入房间",
		logger.String("roomId", roomID),
		logger.Int64("userId", userID))

	return room, member, nil
}

// LeaveRoom 离开房间（暂时离开，不会解散房间）
func (m *RoomManager) LeaveRoom(ctx context.Context, roomID string, userID int64) error {
	if _, err := m.memberOf(ctx, roomID, userID); err != nil {
		return err
	}

	// 获取房间信息判断是否是房主
	room, _ := m.GetRoom(ctx, roomID)
	isOwner := room != nil && room.OwnerID == userID

	// 成员记录里的模式不变：房主或听众回来后接着一起听（见 Connect 的 restoreMode）

	// 注意：离开房间不再自动转让房主或关闭房间
	// 房主离开后仍然是房主，房间保持存在
	// 只有调用 DisbandRoom 才会真正解散房间

	// 成员记录保留，方便重新加入；离开由随后断开的 WebSocket 宣布（见 RoomHub.removeClient）

	logger.Info("用户离开房间",
		logger.String("roomId", roomID),
		logger.Int64("userId", userID),
		logger.Bool("isOwner", isOwner))

	return nil
}

// DisbandRoom 解散房间（仅房主可操作）
func (m *RoomManager) DisbandRoom(ctx context.Context, roomID string, userID int64) error {
	// 获取房间信息
	room, err := m.GetRoom(ctx, roomID)
	if err != nil {
		return fmt.Errorf("获取房间失败: %w", err)
	}
	if room == nil {
		return ErrRoomClosed
	}
	if room.OwnerID != userID {
		return userError(Forbidden, "只有房主可以解散房间")
	}

	// 先关闭房间，成功后再通知并断开房间里的连接：原来先广播解散、再改库，改库失败时大家已经离开了一个还在的房间
	if err := m.CloseRoom(ctx, roomID); err != nil {
		return fmt.Errorf("解散房间失败: %w", err)
	}
	// 连接上来的前端收到解散消息后自己断开；不处理这条消息的客户端也被以 CloseRoomClosed 断开，
	// 之后重连由 Connect 拒绝，HTTP 接口由 openRoomOnly 拒绝
	if err := m.hub.CloseRoom(roomID, &WSMessage{Type: MsgTypeRoomDisband, RoomID: roomID}); err != nil {
		logger.Warn("断开已解散房间的连接失败", logger.String("roomId", roomID), logger.ErrorField(err))
	}

	logger.Info("房间已解散",
		logger.String("roomId", roomID),
		logger.Int64("ownerId", userID))

	return nil
}

// CloseRoom 关闭房间
func (m *RoomManager) CloseRoom(ctx context.Context, roomID string) error {
	// 关闭数据库记录
	if err := m.repo.Close(ctx, roomID); err != nil {
		return fmt.Errorf("关闭房间失败: %w", err)
	}

	// 清理缓存
	if err := m.cache.ClearRoom(ctx, roomID); err != nil {
		logger.Warn("清理房间缓存失败", logger.ErrorField(err))
	}

	logger.Info("房间已关闭", logger.String("roomId", roomID))
	return nil
}

// GetRoom 获取房间信息
func (m *RoomManager) GetRoom(ctx context.Context, roomID string) (*model.Room, error) {
	return m.repo.GetByID(ctx, roomID)
}

// GetRoomInfo 获取房间完整信息
func (m *RoomManager) GetRoomInfo(ctx context.Context, roomID string) (*model.RoomInfo, error) {
	room, err := m.repo.GetByID(ctx, roomID)
	if err != nil {
		return nil, err
	}
	if room == nil {
		return nil, ErrRoomClosed
	}

	// 出错时返回错误而不是空列表：前端重连后用这份列表整体替换，空列表会清掉所有人
	members, err := m.onlineMembers(ctx, roomID)
	if err != nil {
		return nil, fmt.Errorf("获取在线成员失败: %w", err)
	}

	return &model.RoomInfo{
		Room:        *room,
		MemberCount: len(members),
		Members:     members,
	}, nil
}

// onlineMembers 列出此刻连着这个房间的成员，按加入时间排序：谁在线以 hub 里的连接为准，角色与权限以数据库为准
func (m *RoomManager) onlineMembers(ctx context.Context, roomID string) ([]model.RoomMemberOnline, error) {
	clients := m.hub.GetRoomClients(roomID)
	if len(clients) == 0 {
		return []model.RoomMemberOnline{}, nil
	}
	userIDs := make([]int64, len(clients))
	for i, c := range clients {
		userIDs[i] = c.UserID
	}
	records, err := m.repo.ListMembers(ctx, roomID, userIDs)
	if err != nil {
		return nil, err
	}
	byUser := make(map[int64]*model.RoomMember, len(records))
	for _, r := range records {
		byUser[r.UserID] = r
	}
	online := make([]model.RoomMemberOnline, 0, len(clients))
	for _, c := range clients {
		if r := byUser[c.UserID]; r != nil {
			online = append(online, onlineMember(c, r))
		}
	}
	sort.Slice(online, func(i, j int) bool {
		if online[i].JoinedAt != online[j].JoinedAt {
			return online[i].JoinedAt < online[j].JoinedAt
		}
		return online[i].UserID < online[j].UserID
	})
	return online, nil
}

// canControl 判断用户能不能控制房间的播放与歌单（房主或被授权的成员），以数据库里的成员记录为准
func (m *RoomManager) canControl(ctx context.Context, roomID string, userID int64) (bool, error) {
	member, err := m.memberOf(ctx, roomID, userID)
	if err != nil {
		return false, err
	}
	return member.Role == model.RoomRoleOwner || member.CanControl, nil
}

// memberOf 返回 userID 在房间 roomID 的成员记录；没有记录时返回 ErrNotMember。
// 房间号从请求体读取的接口（切换模式、授权、转让、离开）不经过路由层的 memberOnly，靠这里确认身份
func (m *RoomManager) memberOf(ctx context.Context, roomID string, userID int64) (*model.RoomMember, error) {
	member, err := m.repo.GetMember(ctx, roomID, userID)
	if err != nil {
		return nil, fmt.Errorf("获取成员信息失败: %w", err)
	}
	if member == nil {
		return nil, ErrNotMember
	}
	return member, nil
}

// ========== 权限管理 ==========

// requireOwner 确认 userID 是房间的房主；不是成员或不是房主时返回 Forbidden（message 给用户看），
// 查库出错时原样返回内部错误（原来查库出错也说成“只有房主可以…”）
func (m *RoomManager) requireOwner(ctx context.Context, roomID string, userID int64, message string) error {
	member, err := m.memberOf(ctx, roomID, userID)
	if err != nil && !errors.Is(err, ErrNotMember) {
		return err
	}
	if member == nil || member.Role != model.RoomRoleOwner {
		return userError(Forbidden, message)
	}
	return nil
}

// requireTarget 确认被操作的用户是房间成员：不是时请求本身不成立（Invalid），而不是操作者没有权限
func (m *RoomManager) requireTarget(ctx context.Context, roomID string, userID int64) error {
	_, err := m.memberOf(ctx, roomID, userID)
	if errors.Is(err, ErrNotMember) {
		return userError(Invalid, "目标用户不是房间成员")
	}
	return err
}

// TransferOwner 转让房主
func (m *RoomManager) TransferOwner(ctx context.Context, roomID string, fromUserID, toUserID int64) error {
	if err := m.requireOwner(ctx, roomID, fromUserID, "只有房主可以转让权限"); err != nil {
		return err
	}
	if err := m.requireTarget(ctx, roomID, toUserID); err != nil {
		return err
	}

	// 执行转让
	if err := m.repo.TransferOwner(ctx, roomID, fromUserID, toUserID); err != nil {
		return fmt.Errorf("转让失败: %w", err)
	}

	// 广播角色变更，带上 TransferOwner 一并改掉的控制权限（新房主有、原房主没有）：
	// 原来只带角色，原房主的页面仍以为自己能切歌，操作被服务端拒绝
	m.broadcastRoleUpdate(roomID, toUserID, model.RoomRoleOwner, true)
	m.broadcastRoleUpdate(roomID, fromUserID, model.RoomRoleMember, false)

	logger.Info("房主转让成功",
		logger.String("roomId", roomID),
		logger.Int64("from", fromUserID),
		logger.Int64("to", toUserID))

	return nil
}

// GrantControl 授予/撤销播放控制权限
func (m *RoomManager) GrantControl(ctx context.Context, roomID string, operatorID, targetUserID int64, canControl bool) error {
	if err := m.requireOwner(ctx, roomID, operatorID, "只有房主可以授权"); err != nil {
		return err
	}
	// 成员记录不存在时数据库更新 0 行、不报错，不先查的话会照样广播一条授权
	if err := m.requireTarget(ctx, roomID, targetUserID); err != nil {
		return err
	}

	// 更新数据库
	if err := m.repo.GrantControl(ctx, roomID, targetUserID, canControl); err != nil {
		return fmt.Errorf("更新权限失败: %w", err)
	}

	// 广播权限变更
	m.broadcastControlUpdate(roomID, targetUserID, canControl)

	logger.Info("控制权限变更",
		logger.String("roomId", roomID),
		logger.Int64("targetUser", targetUserID),
		logger.Bool("canControl", canControl))

	return nil
}

// ========== 模式切换 ==========

// SwitchMode 切换用户模式
func (m *RoomManager) SwitchMode(ctx context.Context, roomID string, userID int64, mode string) error {
	if mode != model.RoomModeChat && mode != model.RoomModeListen {
		return userError(Invalid, "无效的模式: "+mode)
	}
	// 不是成员时数据库更新 0 行、不报错；不先查的话会回"切换成功"，切到听歌模式时还会以他的名义请房主上报
	if _, err := m.memberOf(ctx, roomID, userID); err != nil {
		return err
	}

	// 更新数据库
	if err := m.repo.UpdateMemberMode(ctx, roomID, userID, mode); err != nil {
		return fmt.Errorf("更新模式失败: %w", err)
	}

	// 更新 Hub
	m.hub.UpdateClientMode(roomID, userID, mode)
	m.broadcastMemberMode(roomID, userID, mode)

	// 房主切换：告诉大家（听众跟着房主进出听歌模式）；听众切到听歌模式：房主正在听歌模式时请他上报一次进度
	room, _ := m.GetRoom(ctx, roomID)
	isOwner := room != nil && room.OwnerID == userID
	switch {
	case isOwner:
		m.broadcastMasterModeChange(roomID, mode)
	case room != nil && mode == model.RoomModeListen && m.isListening(roomID, room.OwnerID):
		m.requestMasterStateForUser(roomID, room.OwnerID, userID)
	}

	logger.Info("用户切换模式",
		logger.String("roomId", roomID),
		logger.Int64("userId", userID),
		logger.String("mode", mode),
		logger.Bool("isOwner", isOwner))

	return nil
}

// broadcastMemberMode 告诉房间里每个人谁切到了什么模式，成员列表据此更新图标。
// 原来只改 hub 里的连接，别人看到的（连他自己那一行）都停在进房时的模式，重连或重进才变
func (m *RoomManager) broadcastMemberMode(roomID string, userID int64, mode string) {
	data, _ := json.Marshal(map[string]interface{}{"userId": userID, "mode": mode})
	m.hub.BroadcastWSMessage(roomID, &WSMessage{Type: MsgTypeMemberMode, RoomID: roomID, Data: data}, 0, "")
}

// broadcastMasterModeChange 广播房主模式变更
func (m *RoomManager) broadcastMasterModeChange(roomID string, mode string) {
	data, _ := json.Marshal(map[string]interface{}{
		"mode": mode,
	})
	msg := &WSMessage{
		Type:   MsgTypeMasterModeChange,
		RoomID: roomID,
		Data:   data,
	}
	m.hub.BroadcastWSMessage(roomID, msg, 0, "")
}

// requestMasterStateForUser 为特定用户请求房主状态
func (m *RoomManager) requestMasterStateForUser(roomID string, ownerID, userID int64) {
	msg := &WSMessage{
		Type:   MsgTypeMasterRequest,
		RoomID: roomID,
		UserID: userID,
	}
	m.hub.SendToUser(roomID, ownerID, msg)

	logger.Debug("请求房主上报状态给新进入听歌模式的用户",
		logger.String("roomId", roomID),
		logger.Int64("requesterId", userID),
		logger.Int64("ownerId", ownerID))
}

// isListening 报告用户此刻是否连着这个房间、且在听歌模式（以连接的模式为准，接入时从成员记录恢复）
func (m *RoomManager) isListening(roomID string, userID int64) bool {
	client := m.hub.GetClient(roomID, userID)
	return client != nil && client.GetMode() == model.RoomModeListen
}

// ========== 播放控制 ==========

// UpdatePlayback 更新播放状态
func (m *RoomManager) UpdatePlayback(ctx context.Context, roomID string, userID int64, state *model.RoomPlaybackState) error {
	if ok, err := m.canControl(ctx, roomID, userID); err != nil {
		return err
	} else if !ok {
		return userError(Forbidden, "没有播放控制权限")
	}

	state.UpdatedAt = time.Now().UnixMilli()
	state.UpdatedBy = userID

	// 更新缓存
	if err := m.cache.SetPlaybackState(ctx, roomID, state); err != nil {
		return fmt.Errorf("更新播放状态失败: %w", err)
	}

	// 广播给 listen 模式的用户
	m.broadcastPlayback(roomID, state, userID)

	return nil
}

// GetPlayback 获取播放状态
func (m *RoomManager) GetPlayback(ctx context.Context, roomID string) (*model.RoomPlaybackState, error) {
	return m.cache.GetPlaybackState(ctx, roomID)
}

// ========== 歌单管理 ==========

// AddSong 把歌加到歌单末尾，返回加入后的歌单
func (m *RoomManager) AddSong(ctx context.Context, roomID string, userID int64, song *SongData) ([]cache.PlaylistItem, error) {
	item := cache.PlaylistItem{
		SongID:   song.SongID,
		Name:     song.Name,
		Artist:   song.Artist,
		Cover:    song.Cover,
		Duration: song.Duration,
		Source:   song.Source,
		AddedBy:  userID,
		AddedAt:  time.Now().UnixMilli(),
	}

	playlist, err := m.changePlaylist(roomID, func() ([]cache.PlaylistItem, error) {
		return m.cache.AddToRoomPlaylist(ctx, roomID, item)
	})
	if err != nil {
		return nil, fmt.Errorf("添加歌曲失败: %w", err)
	}
	return playlist, nil
}

// RemoveSong 删掉歌单里位置为 position 的歌；songID 是发起者看到的这首歌，见 cache.RemoveFromRoomPlaylist
func (m *RoomManager) RemoveSong(ctx context.Context, roomID string, userID int64, position int, songID string) error {
	if ok, err := m.canControl(ctx, roomID, userID); err != nil {
		return err
	} else if !ok {
		return userError(Forbidden, "没有删除权限")
	}

	_, err := m.changePlaylist(roomID, func() ([]cache.PlaylistItem, error) {
		return m.cache.RemoveFromRoomPlaylist(ctx, roomID, position, songID)
	})
	return playlistChangeError(err, "移除歌曲失败")
}

// ReorderPlaylist 把第 fromIndex 首移到第 toIndex 首；songID 是发起者拖动的这首歌，见 cache.ReorderRoomPlaylist
func (m *RoomManager) ReorderPlaylist(ctx context.Context, roomID string, userID int64, fromIndex, toIndex int, songID string) error {
	if ok, err := m.canControl(ctx, roomID, userID); err != nil {
		return err
	} else if !ok {
		return userError(Forbidden, "没有排序权限")
	}

	_, err := m.changePlaylist(roomID, func() ([]cache.PlaylistItem, error) {
		return m.cache.ReorderRoomPlaylist(ctx, roomID, fromIndex, toIndex, songID)
	})
	return playlistChangeError(err, "重排序歌单失败")
}

// playlistChangeError 把删歌、排序的错误分成给用户看的“歌单已经变了”与内部错误（Redis）
func playlistChangeError(err error, failure string) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, cache.ErrRoomPlaylistChanged):
		return errPlaylistChanged
	default:
		return fmt.Errorf("%s: %w", failure, err)
	}
}

// changePlaylist 在 playlistMu 下执行一次歌单改动，成功后把写入的歌单广播给全房间
func (m *RoomManager) changePlaylist(roomID string, change func() ([]cache.PlaylistItem, error)) ([]cache.PlaylistItem, error) {
	m.playlistMu.Lock()
	defer m.playlistMu.Unlock()

	playlist, err := change()
	if err != nil {
		return nil, err
	}
	m.broadcastPlaylist(roomID, playlist)
	return playlist, nil
}

// GetPlaylist 获取歌单
func (m *RoomManager) GetPlaylist(ctx context.Context, roomID string) ([]cache.PlaylistItem, error) {
	return m.cache.GetRoomPlaylist(ctx, roomID)
}

// ========== 消息管理 ==========

// SendMessage 发送聊天消息：先存进聊天记录，存下了才广播。
// 原来存不下也照常广播、返回 nil：在场的人看得到，之后进房或刷新的人在聊天记录里看不到这条
func (m *RoomManager) SendMessage(ctx context.Context, roomID string, userID int64, username, content string) error {
	msg := &model.RoomMessage{
		RoomID:      roomID,
		UserID:      userID,
		Content:     content,
		MessageType: model.RoomMsgTypeText,
		CreatedAt:   time.Now(),
	}
	if err := m.repo.CreateMessage(ctx, msg); err != nil {
		return fmt.Errorf("保存聊天消息失败: %w", err)
	}

	// 广播消息
	chatData, _ := json.Marshal(&ChatData{ID: msg.ID, Content: content})
	wsMsg := &WSMessage{
		Type:     MsgTypeChat,
		RoomID:   roomID,
		UserID:   userID,
		Username: username,
		Data:     chatData,
	}
	m.hub.BroadcastWSMessage(roomID, wsMsg, 0, "")

	return nil
}

// GetMessages 获取历史消息（带用户名）
func (m *RoomManager) GetMessages(ctx context.Context, roomID string, limit, offset int) ([]*model.RoomMessageWithUser, error) {
	return m.repo.GetMessagesWithUser(ctx, roomID, limit, offset)
}

// handleNeteaseSearch 处理 /netease 命令搜索歌曲
func (m *RoomManager) handleNeteaseSearch(ctx context.Context, roomID string, userID int64, username, keyword string) {
	// 在 HandleMessage 另起的协程里跑，读循环的 recover 管不到这里
	defer recoverMessage(roomID, userID, "netease_search", func(notice NoticeData) { m.notify(roomID, userID, notice) })
	logger.Info("处理 /netease 搜索命令",
		logger.String("roomId", roomID),
		logger.Int64("userId", userID),
		logger.String("keyword", keyword))

	songs, err := m.neteaseClient.SearchSongCards(ctx, keyword, 3)
	if err != nil {
		logger.Warn("网易云搜索失败",
			logger.String("keyword", keyword),
			logger.ErrorField(err))
		// 只告诉发起人，不带错误原文（其中有内网的网易云代理地址），详情只进日志。
		// 原来以发起人的身份发成一条聊天：别人看到他“说了”这句，还存进聊天记录
		m.notify(roomID, userID, NoticeData{Content: "搜索失败，请稍后再试"})
		return
	}

	if len(songs) == 0 {
		m.notify(roomID, userID, NoticeData{Content: "没有找到相关歌曲: " + keyword})
		return
	}
	if err := m.SendSongSearchMessage(ctx, roomID, userID, username, keyword, songs); err != nil {
		logger.Error("发送搜歌结果失败", logger.String("roomId", roomID), logger.ErrorField(err))
		m.notify(roomID, userID, NoticeData{Content: "搜索结果没有发出去，请稍后再试"})
	}
}

// notify 给房间里的一个人发一条只有他看得到的提示（MsgTypeNotice），不存进聊天记录。
// 他已经断开时没有可发的连接，提示随之作废
func (m *RoomManager) notify(roomID string, userID int64, notice NoticeData) {
	if err := m.hub.SendToUser(roomID, userID, noticeMessage(roomID, userID, notice)); err != nil {
		logger.Debug("提示没有发出", logger.String("roomId", roomID), logger.Int64("userId", userID), logger.ErrorField(err))
	}
}

// SendSongSearchMessage 发送歌曲搜索结果消息
func (m *RoomManager) SendSongSearchMessage(ctx context.Context, roomID string, userID int64, username, query string, songs model.SongCardList) error {
	content := fmt.Sprintf("搜索 \"%s\" 的结果:", query)

	// 保存消息到数据库
	msg := &model.RoomMessage{
		RoomID:      roomID,
		UserID:      userID,
		Content:     content,
		MessageType: model.RoomMsgTypeSongSearch,
		Songs:       songs,
		CreatedAt:   time.Now(),
	}
	if err := m.repo.CreateMessage(ctx, msg); err != nil {
		return fmt.Errorf("保存歌曲搜索消息失败: %w", err)
	}

	// 构建 WebSocket 广播数据
	data, _ := json.Marshal(&SongSearchData{ID: msg.ID, Query: query, Songs: songs})
	wsMsg := &WSMessage{
		Type:     MsgTypeSongSearch,
		RoomID:   roomID,
		UserID:   userID,
		Username: username,
		Data:     data,
	}
	m.hub.BroadcastWSMessage(roomID, wsMsg, 0, "")

	logger.Info("歌曲搜索结果已广播",
		logger.String("roomId", roomID),
		logger.Int64("userId", userID),
		logger.String("query", query),
		logger.Int("songsCount", len(songs)))

	return nil
}

// GetUserRooms 获取用户参与的房间列表
func (m *RoomManager) GetUserRooms(ctx context.Context, userID int64) ([]*model.UserRoomInfo, error) {
	return m.repo.GetUserRooms(ctx, userID)
}

// IsMember 检查用户是否是房间成员
func (m *RoomManager) IsMember(ctx context.Context, roomID string, userID int64) (bool, error) {
	member, err := m.repo.GetMember(ctx, roomID, userID)
	if err != nil {
		return false, err
	}
	return member != nil, nil
}

// ========== 广播辅助方法 ==========

func (m *RoomManager) broadcastRoleUpdate(roomID string, userID int64, role string, canControl bool) {
	data, _ := json.Marshal(map[string]interface{}{
		"userId":     userID,
		"role":       role,
		"canControl": canControl,
	})
	msg := &WSMessage{
		Type:   MsgTypeRoleUpdate,
		RoomID: roomID,
		Data:   data,
	}
	m.hub.BroadcastWSMessage(roomID, msg, 0, "")
}

func (m *RoomManager) broadcastControlUpdate(roomID string, userID int64, canControl bool) {
	data, _ := json.Marshal(map[string]interface{}{
		"userId":     userID,
		"canControl": canControl,
	})
	msg := &WSMessage{
		Type:   MsgTypeGrantControl,
		RoomID: roomID,
		Data:   data,
	}
	m.hub.BroadcastWSMessage(roomID, msg, 0, "")
}

func (m *RoomManager) broadcastPlayback(roomID string, state *model.RoomPlaybackState, excludeUserID int64) {
	data, _ := json.Marshal(state)
	msg := &WSMessage{
		Type:   MsgTypePlayback,
		RoomID: roomID,
		Data:   data,
	}
	// 只发送给 listen 模式的用户
	m.hub.BroadcastWSMessage(roomID, msg, excludeUserID, model.RoomModeListen)
}

// broadcastPlaylist 歌单每次改动后，把写入的完整歌单发给房间里所有人：歌单与位置以服务端为准，
// 前端不再自己推算增删、排序后的列表
func (m *RoomManager) broadcastPlaylist(roomID string, playlist []cache.PlaylistItem) {
	data, _ := json.Marshal(playlist)
	msg := &WSMessage{
		Type:   MsgTypePlaylist,
		RoomID: roomID,
		Data:   data,
	}
	m.hub.BroadcastWSMessage(roomID, msg, 0, "")
}

// ========== 消息处理器 ==========

// handleChat 处理一条聊天：“/netease 关键词”是搜歌命令，其余存进聊天记录再广播。
// 发得太快（见 chat_limit.go）、或上一次搜歌还没完成又搜的，不处理，提示发送者并把原文还给他（前端放回输入框）
func (m *RoomManager) handleChat(ctx context.Context, client *Client, content string) {
	if !m.chat.take(client.UserID, time.Now()) {
		m.notify(client.RoomID, client.UserID, NoticeData{Content: "发得太快了，请稍后再发", Draft: content})
		return
	}
	keyword, isSearch := strings.CutPrefix(content, "/netease ")
	if !isSearch {
		if err := m.SendMessage(ctx, client.RoomID, client.UserID, client.Username, content); err != nil {
			// 没有广播：发送者自己也看不到这条（它的消息以广播回来的为准），告诉他没发出去，并把原文还给他
			logger.Error("发送聊天消息失败", logger.String("roomId", client.RoomID), logger.Int64("userId", client.UserID), logger.ErrorField(err))
			m.notify(client.RoomID, client.UserID, NoticeData{Content: "消息没有发出去，请稍后再试", Draft: content})
		}
		return
	}
	keyword = strings.TrimSpace(keyword)
	if keyword == "" {
		return
	}
	if !m.chat.startSearch(client.UserID) {
		m.notify(client.RoomID, client.UserID, NoticeData{Content: "上一次搜索还没完成，请稍候", Draft: content})
		return
	}
	// 不在读循环里等上游（一次最长 30 秒）：等的时候读不到浏览器的 pong 帧，读超时得不到延长。
	// ctx 不随连接结束（room_handler 给 ReadPump 的是 context.Background()）：发起人搜完前离开，
	// 搜到的结果照样广播给房间、存进聊天记录；只发给他的提示找不到人就作废
	go func() {
		defer m.chat.endSearch(client.UserID)
		m.handleNeteaseSearch(ctx, client.RoomID, client.UserID, client.Username, keyword)
	}()
}

// HandleMessage 处理 WebSocket 消息
func (m *RoomManager) HandleMessage(ctx context.Context, client *Client, msg *WSMessage) {
	// 批次 79 之前的前端把 data 先序列化成 JSON 字符串再放进消息。打开着的旧页面不刷新就一直这样发，
	// 先解开它；旧页面都刷新以后删掉（T-WEB-46）
	data := msg.Data
	if len(data) > 0 && data[0] == '"' {
		var decoded string
		if err := json.Unmarshal(data, &decoded); err == nil {
			data = json.RawMessage(decoded)
		}
	}

	switch msg.Type {
	case MsgTypeChat:
		var chatData ChatData
		if err := json.Unmarshal(data, &chatData); err != nil {
			logger.Warn("解析聊天消息失败",
				logger.ErrorField(err),
				logger.String("data", string(data)))
			return
		}
		m.handleChat(ctx, client, chatData.Content)

	case MsgTypePlay, MsgTypePause, MsgTypeSeek:
		var playbackData PlaybackData
		if err := json.Unmarshal(data, &playbackData); err == nil {
			state := &model.RoomPlaybackState{
				Position:  playbackData.Position,
				IsPlaying: msg.Type == MsgTypePlay,
			}
			if msg.Type == MsgTypeSeek {
				// 获取当前播放状态，只更新位置
				if current, err := m.GetPlayback(ctx, client.RoomID); err == nil && current != nil {
					state.IsPlaying = current.IsPlaying
					state.CurrentIndex = current.CurrentIndex
					state.CurrentSong = current.CurrentSong
				}
			}
			m.UpdatePlayback(ctx, client.RoomID, client.UserID, state)
		}

	case MsgTypeNext, MsgTypePrev:
		// 切换歌曲
		if current, err := m.GetPlayback(ctx, client.RoomID); err == nil && current != nil {
			newIndex := current.CurrentIndex
			if msg.Type == MsgTypeNext {
				newIndex++
			} else {
				newIndex--
			}
			// 获取歌单检查边界
			playlist, _ := m.GetPlaylist(ctx, client.RoomID)
			if newIndex < 0 {
				newIndex = 0
			} else if newIndex >= len(playlist) {
				newIndex = len(playlist) - 1
			}
			if newIndex >= 0 && newIndex < len(playlist) {
				current.CurrentIndex = newIndex
				current.CurrentSong = playlist[newIndex]
				current.Position = 0
				m.UpdatePlayback(ctx, client.RoomID, client.UserID, current)
			}
		}

	case MsgTypeSongAdd:
		var songData SongData
		if err := json.Unmarshal(data, &songData); err == nil {
			m.AddSong(ctx, client.RoomID, client.UserID, &songData)
		}

	case MsgTypeSongPlay:
		// 播放歌曲：添加到歌单并立即播放（仅房主可触发播放）
		var songData SongData
		if err := json.Unmarshal(data, &songData); err != nil {
			break
		}
		// 添加到歌单；刚加的歌是写入后歌单的最后一首（另读一次歌单的话，期间别人加的歌会被当成这首）
		playlist, err := m.AddSong(ctx, client.RoomID, client.UserID, &songData)
		if err != nil {
			break
		}

		// 如果是房主且在听歌模式，更新当前播放为这首歌
		room, _ := m.GetRoom(ctx, client.RoomID)
		if room != nil && room.OwnerID == client.UserID && client.GetMode() == model.RoomModeListen {
			newIndex := len(playlist) - 1
			state := &model.RoomPlaybackState{
				CurrentIndex: newIndex,
				CurrentSong:  playlist[newIndex],
				Position:     0,
				IsPlaying:    true,
			}
			m.UpdatePlayback(ctx, client.RoomID, client.UserID, state)
		}

	case MsgTypeSongDel:
		var delData struct {
			Position int    `json:"position"`
			SongID   string `json:"songId"` // 旧版前端不带
		}
		if err := json.Unmarshal(data, &delData); err == nil {
			m.RemoveSong(ctx, client.RoomID, client.UserID, delData.Position, delData.SongID)
		}

	case MsgTypePlaylistReorder:
		// 歌单重排序
		var reorderData struct {
			FromIndex int    `json:"fromIndex"`
			ToIndex   int    `json:"toIndex"`
			SongID    string `json:"songId"` // 旧版前端不带
		}
		if err := json.Unmarshal(data, &reorderData); err == nil {
			m.ReorderPlaylist(ctx, client.RoomID, client.UserID, reorderData.FromIndex, reorderData.ToIndex, reorderData.SongID)
		}

	case MsgTypeTransferOwner:
		var controlData ControlData
		if err := json.Unmarshal(data, &controlData); err == nil {
			m.TransferOwner(ctx, client.RoomID, client.UserID, controlData.TargetUserID)
		}

	case MsgTypeGrantControl:
		var controlData ControlData
		if err := json.Unmarshal(data, &controlData); err == nil {
			m.GrantControl(ctx, client.RoomID, client.UserID, controlData.TargetUserID, controlData.CanControl)
		}

	case MsgTypeMasterReport:
		// 房主上报播放状态，转发给房间内所有听歌模式的用户
		m.handleMasterReport(ctx, client, data)

	case MsgTypeMasterRequest:
		// 用户请求房主播放状态，转发给房主
		m.handleMasterRequest(ctx, client)

	case MsgTypeSongChange:
		// 有权限用户切歌，广播给所有 listen 模式用户
		m.handleSongChange(ctx, client, data)
	}
}

// CloseRoomClosed 是 ErrRoomClosed 对应的 WebSocket 关闭码（4000–4999 留给应用自定义）。
// 前端收到它就不再重连，按房间解散处理（web/ui/src/contexts/RoomContext.tsx 的 ROOM_CLOSED_CLOSE_CODE）
const CloseRoomClosed = 4404

// Connect 把新建立的 WebSocket 连接接入房间；查不到成员记录（不是成员，或查询出错）时拒绝，不注册。
// 路由层的 memberOnly 已在升级前检查过，这里是最后一道：不是成员的连接不能进 hub。
//
// 连接默认是聊天模式；成员持久化的模式若是听歌模式，要先恢复再注册——
// 否则刷新页面或断线重连后，前端仍显示"一起听"，服务端却不再向它推送同步与切歌。
func (m *RoomManager) Connect(ctx context.Context, client *Client) error {
	room, err := m.GetRoom(ctx, client.RoomID)
	if err != nil {
		return err
	}
	if room == nil {
		return ErrRoomClosed
	}
	member, err := m.memberOf(ctx, client.RoomID, client.UserID)
	if err != nil {
		return err
	}
	client.member = member
	restoreMode(client, member.Mode)
	m.hub.Register(client)
	return nil
}

// restoreMode 让新连接继承成员已选择的模式
func restoreMode(client *Client, mode string) {
	if mode != model.RoomModeListen {
		return
	}
	client.setMode(model.RoomModeListen)
}

// GetHub 获取 Hub 实例
func (m *RoomManager) GetHub() *RoomHub {
	return m.hub
}

// handleMasterReport 处理房主上报的播放状态，推送给听歌模式的用户
func (m *RoomManager) handleMasterReport(ctx context.Context, client *Client, data json.RawMessage) {
	// 验证是否是房主
	room, err := m.GetRoom(ctx, client.RoomID)
	if err != nil || room == nil {
		logger.Warn("房主上报失败：房间不存在",
			logger.String("roomId", client.RoomID))
		return
	}

	if room.OwnerID != client.UserID {
		logger.Warn("房主上报失败：非房主用户",
			logger.String("roomId", client.RoomID),
			logger.Int64("userId", client.UserID),
			logger.Int64("ownerId", room.OwnerID))
		return
	}

	// 解析上报数据
	var syncData MasterSyncData
	if err := json.Unmarshal(data, &syncData); err != nil {
		logger.Warn("解析房主同步数据失败",
			logger.ErrorField(err),
			logger.String("data", string(data)))
		return
	}

	// 补充服务器信息
	syncData.ServerTime = time.Now().UnixMilli()
	syncData.MasterID = client.UserID
	syncData.MasterName = client.Username

	// === 版本号检查：防止授权用户切歌后被房主的旧状态覆盖 ===
	currentState, _ := m.cache.GetPlaybackState(ctx, client.RoomID)
	var currentVersion, songChangedAt int64
	if currentState != nil {
		currentVersion, songChangedAt = currentState.StateVersion, currentState.SongChangedAt
	}

	if cached, superseded := supersededReport(currentState, syncData.HlsURL, syncData.ServerTime); superseded {
		logger.Debug("房主上报被丢弃：歌曲已被其他用户切换",
			logger.String("roomId", client.RoomID),
			logger.String("reportedHlsUrl", syncData.HlsURL),
			logger.String("cachedStream", cached.Dir()),
			logger.Int64("currentVersion", currentVersion))
		return
	}

	// 正常更新播放状态
	// 注意：房主上报不改变版本号，只有切歌操作才会改变版本号
	playbackState := &model.RoomPlaybackState{
		CurrentIndex: 0,
		CurrentSong: map[string]interface{}{
			"songId":   syncData.SongID,
			"name":     syncData.SongName,
			"artist":   syncData.Artist,
			"cover":    syncData.Cover,
			"duration": syncData.Duration,
			"hlsUrl":   syncData.HlsURL,
		},
		Position:      syncData.Position,
		IsPlaying:     syncData.IsPlaying,
		UpdatedAt:     syncData.ServerTime,
		UpdatedBy:     client.UserID,
		StateVersion:  currentVersion, // 保持当前版本号不变
		SongChangedAt: songChangedAt,
	}

	if err := m.cache.SetPlaybackState(ctx, client.RoomID, playbackState); err != nil {
		logger.Warn("保存房主播放状态到缓存失败",
			logger.ErrorField(err),
			logger.String("roomId", client.RoomID))
	}

	// 发给听歌模式的人。前端只在房主处于听歌模式时上报（roomListenSync.ts），这里不再检查房主的模式
	m.broadcastMasterSyncToListeners(client.RoomID, &syncData, client.UserID)
	m.preheatNext(ctx, client.RoomID, &syncData)
}

// staleReportWindow 是切歌后丢弃房主不同歌曲上报的时长。旧上报只来自房主收到切歌消息之前已经发出的那几条：
// 前端收到切歌后暂停上报 3 秒（roomListenSync.ts），同一条连接上的消息按顺序到达，所以它们最多晚一个往返。
// 过了这段时间，房主上报别的歌是他自己换了歌（例如在聊天里点了搜歌卡片），以房主为准
const staleReportWindow = 10 * time.Second

// supersededReport 判断房主上报的歌是不是已经被别人切掉了：刚有人切过歌（staleReportWindow 内），
// 而上报的不是缓存里那首，说明这是房主那边切歌前的旧状态。
// 原来只看版本号 > 0：房间里切过一次歌之后，房主自己换的歌再也同步不出去（T-ROOM-08）。
// 按流（来源与 ID）比较：songId 不带来源，本地歌 N 与网易云歌曲 N 的 songId 相同。
// 缓存或上报里认不出流时照常接受：宁可放过一条旧上报，也不一直丢掉房主的正常上报（旧版前端上报过绝对地址）。
// 返回缓存里那首歌的流，供日志使用
func supersededReport(state *model.RoomPlaybackState, reportedHlsURL string, now int64) (model.StreamKey, bool) {
	if state == nil || now-state.SongChangedAt > staleReportWindow.Milliseconds() {
		return model.StreamKey{}, false
	}
	cached, ok := currentSongStream(state.CurrentSong)
	reported, _, err := model.ParseStreamPath(reportedHlsURL)
	return cached, ok && err == nil && reported != cached
}

// currentSongStream 取缓存的播放状态里那首歌的流：切歌与房主上报写入的 hlsUrl 带着来源。
// next、prev、song_play 写入的是歌单项，没有 hlsUrl（两种形状的问题见 T-ROOM-09、T-ROOM-D2），这时返回 false
func currentSongStream(song interface{}) (model.StreamKey, bool) {
	fields, _ := song.(map[string]interface{})
	hlsURL, _ := fields["hlsUrl"].(string)
	key, _, err := model.ParseStreamPath(hlsURL)
	return key, err == nil
}

// broadcastMasterSyncToListeners 把房主的播放状态发给听歌模式的人（不发回上报的房主）
func (m *RoomManager) broadcastMasterSyncToListeners(roomID string, syncData *MasterSyncData, excludeUserID int64) {
	data, err := json.Marshal(syncData)
	if err != nil {
		return
	}
	msg := &WSMessage{
		Type:     MsgTypeMasterSync,
		RoomID:   roomID,
		UserID:   syncData.MasterID,
		Username: syncData.MasterName,
		Data:     data,
	}
	m.hub.BroadcastWSMessage(roomID, msg, excludeUserID, model.RoomModeListen)
}

// handleMasterRequest 处理用户请求房主播放状态，通知房主上报
func (m *RoomManager) handleMasterRequest(ctx context.Context, client *Client) {
	// 获取房间信息
	room, err := m.GetRoom(ctx, client.RoomID)
	if err != nil || room == nil {
		logger.Warn("请求房主状态失败：房间不存在",
			logger.String("roomId", client.RoomID))
		return
	}

	// 构建请求消息，发送给房主
	msg := &WSMessage{
		Type:      MsgTypeMasterRequest,
		RoomID:    client.RoomID,
		UserID:    client.UserID,
		Username:  client.Username,
		Timestamp: time.Now().UnixMilli(),
	}

	// 只发送给房主
	m.hub.SendToUser(client.RoomID, room.OwnerID, msg)

	logger.Debug("已转发播放状态请求给房主",
		logger.String("roomId", client.RoomID),
		logger.Int64("requesterId", client.UserID),
		logger.Int64("ownerId", room.OwnerID))
}

// handleSongChange 处理有权限用户的切歌操作，广播给所有 listen 模式用户
func (m *RoomManager) handleSongChange(ctx context.Context, client *Client, data json.RawMessage) {
	// 房主或有 CanControl 权限的用户才能切歌（房主的成员记录角色是 owner，转让时与 rooms.owner_id 同一事务更新）
	if ok, err := m.canControl(ctx, client.RoomID, client.UserID); err != nil || !ok {
		logger.Warn("切歌失败：无权限",
			logger.String("roomId", client.RoomID),
			logger.Int64("userId", client.UserID),
			logger.ErrorField(err))
		return
	}

	// 解析切歌数据
	var songData SongChangeData
	if err := json.Unmarshal(data, &songData); err != nil {
		logger.Warn("解析切歌数据失败",
			logger.ErrorField(err),
			logger.String("data", string(data)))
		return
	}

	// 补充切歌用户信息和时间戳
	songData.ChangedBy = client.UserID
	songData.ChangedByName = client.Username
	songData.Timestamp = time.Now().UnixMilli()

	// 获取当前播放状态以获取版本号
	currentState, _ := m.cache.GetPlaybackState(ctx, client.RoomID)
	var newVersion int64 = 1
	if currentState != nil {
		newVersion = currentState.StateVersion + 1
	}

	// 先写入缓存（先写后删策略），递增版本号
	playbackState := &model.RoomPlaybackState{
		CurrentIndex: 0,
		CurrentSong: map[string]interface{}{
			"songId":   songData.SongID,
			"name":     songData.SongName,
			"artist":   songData.Artist,
			"cover":    songData.Cover,
			"duration": songData.Duration,
			"hlsUrl":   songData.HlsURL,
		},
		Position:      songData.Position,
		IsPlaying:     songData.IsPlaying,
		UpdatedAt:     songData.Timestamp,
		UpdatedBy:     client.UserID,
		StateVersion:  newVersion,
		SongChangedAt: songData.Timestamp,
	}

	if err := m.cache.SetPlaybackState(ctx, client.RoomID, playbackState); err != nil {
		logger.Warn("保存切歌状态到缓存失败",
			logger.ErrorField(err),
			logger.String("roomId", client.RoomID))
	}

	// 广播切歌消息给所有 listen 模式用户
	m.broadcastSongChange(client.RoomID, &songData)

	logger.Info("用户切歌成功",
		logger.String("roomId", client.RoomID),
		logger.Int64("userId", client.UserID),
		logger.String("songId", songData.SongID),
		logger.String("songName", songData.SongName),
		logger.Int64("stateVersion", newVersion))
}

// broadcastSongChange 把切歌发给听歌模式的人，包括切歌的人自己（确认同步）。
// 聊天模式的房主不需要：他不上报进度，前端也不跟随切歌；听歌模式的房主经这次广播收到，只收一次
func (m *RoomManager) broadcastSongChange(roomID string, songData *SongChangeData) {
	data, err := json.Marshal(songData)
	if err != nil {
		logger.Warn("序列化切歌数据失败", logger.ErrorField(err))
		return
	}
	msg := &WSMessage{
		Type:     MsgTypeSongChange,
		RoomID:   roomID,
		UserID:   songData.ChangedBy,
		Username: songData.ChangedByName,
		Data:     data,
	}
	m.hub.BroadcastWSMessage(roomID, msg, 0, model.RoomModeListen)
}
