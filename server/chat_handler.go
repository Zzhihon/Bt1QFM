package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"runtime/debug"
	"slices"
	"sync"
	"time"

	"Bt1QFM/core/agent"
	"Bt1QFM/logger"
	"Bt1QFM/model"
	"Bt1QFM/repository"

	"github.com/gorilla/websocket"
)

// ChatHandler handles chat-related HTTP requests.
type ChatHandler struct {
	chatRepo   repository.ChatRepository
	musicAgent *agent.MusicAgent
	upgrader   websocket.Upgrader

	// 首段回复迟迟不到时的两级提示，默认取 softTimeout、hardTimeout（测试里调短）
	softTimeout, hardTimeout time.Duration
}

const (
	// WebSocket 配置
	writeWait  = 30 * time.Second    // 写入超时 - 增加到30秒
	pongWait   = 60 * time.Second    // 等待 pong 响应超时
	pingPeriod = (pongWait * 9) / 10 // ping 间隔 (必须小于 pongWait)

	// 分层超时配置
	softTimeout = 8 * time.Second  // 软超时：提示用户"AI思考中"
	hardTimeout = 30 * time.Second // 硬超时：提示用户可以重试
)

// NewChatHandler creates a new ChatHandler.
func NewChatHandler(chatRepo repository.ChatRepository, musicAgent *agent.MusicAgent) *ChatHandler {
	return &ChatHandler{
		chatRepo:    chatRepo,
		musicAgent:  musicAgent,
		softTimeout: softTimeout,
		hardTimeout: hardTimeout,
		upgrader: websocket.Upgrader{
			ReadBufferSize:  4096, // 增加读缓冲
			WriteBufferSize: 4096, // 增加写缓冲
			CheckOrigin: func(r *http.Request) bool {
				return true // Allow all origins for now
			},
		},
	}
}

// GetChatHistoryHandler returns the chat history for the current user.
func (h *ChatHandler) GetChatHistoryHandler(w http.ResponseWriter, r *http.Request) {
	caller, ok := currentUser(w, r)
	if !ok {
		return
	}
	userID := caller.UserID

	// Get or create session
	session, err := h.chatRepo.GetOrCreateSession(userID)
	if err != nil {
		logger.Error("Failed to get or create session",
			logger.Int64("userID", userID),
			logger.ErrorField(err))
		http.Error(w, "Internal server error", http.StatusInternalServerError)
		return
	}

	// Get messages (limit to 50 for context)
	messages, err := h.chatRepo.GetMessagesBySessionID(session.ID, 50)
	if err != nil {
		logger.Error("Failed to get messages",
			logger.Int64("sessionID", session.ID),
			logger.ErrorField(err))
		http.Error(w, "Internal server error", http.StatusInternalServerError)
		return
	}

	response := model.ChatHistoryResponse{
		Session:  session,
		Messages: messages,
	}

	writeJSON(w, http.StatusOK, response)
}

// ClearChatHistoryHandler clears the chat history for the current user.
func (h *ChatHandler) ClearChatHistoryHandler(w http.ResponseWriter, r *http.Request) {
	caller, ok := currentUser(w, r)
	if !ok {
		return
	}
	userID := caller.UserID

	session, err := h.chatRepo.GetSessionByUserID(userID)
	if err != nil {
		logger.Error("Failed to get session",
			logger.Int64("userID", userID),
			logger.ErrorField(err))
		http.Error(w, "Internal server error", http.StatusInternalServerError)
		return
	}

	if session == nil {
		writeJSON(w, http.StatusOK, map[string]string{"message": "No history to clear"})
		return
	}

	// Delete all messages but keep the session
	if err := h.chatRepo.DeleteMessagesBySessionID(session.ID); err != nil {
		logger.Error("Failed to delete messages",
			logger.Int64("sessionID", session.ID),
			logger.ErrorField(err))
		http.Error(w, "Internal server error", http.StatusInternalServerError)
		return
	}

	logger.Info("Chat history cleared",
		logger.Int64("userID", userID),
		logger.Int64("sessionID", session.ID))

	writeJSON(w, http.StatusOK, map[string]string{"message": "Chat history cleared"})
}

// WebSocketChatHandler handles WebSocket connections for streaming chat.
func (h *ChatHandler) WebSocketChatHandler(w http.ResponseWriter, r *http.Request) {
	caller, ok := currentUser(w, r)
	if !ok {
		return
	}
	userID := caller.UserID

	// Upgrade to WebSocket
	conn, err := h.upgrader.Upgrade(w, r, nil)
	if err != nil {
		logger.Error("Failed to upgrade WebSocket",
			logger.Int64("userID", userID),
			logger.ErrorField(err))
		return
	}

	// Configure connection
	conn.SetReadLimit(model.ChatFrameMaxBytes)
	conn.SetReadDeadline(time.Now().Add(pongWait))
	conn.SetPongHandler(func(string) error {
		conn.SetReadDeadline(time.Now().Add(pongWait))
		return nil
	})

	defer conn.Close()
	out := &chatConn{ws: conn}

	logger.Info("WebSocket connected",
		logger.Int64("userID", userID))

	// Get or create session
	session, err := h.chatRepo.GetOrCreateSession(userID)
	if err != nil {
		logger.Error("Failed to get or create session",
			logger.Int64("userID", userID),
			logger.ErrorField(err))
		out.sendError("Failed to initialize chat session")
		return
	}

	// Start ping goroutine to keep connection alive
	done := make(chan struct{})
	go h.pingLoop(conn, done)
	defer close(done)

	// 读请求与回复分开：回复期间照样读连接，重试或下一条消息到达时才能取消还没回完的那次。
	// 原来回复期间不读，重试要等前一次回完才被读到，再存一份同样的用户消息、再回一遍
	requests := make(chan model.ChatMessageRequest)
	go readChatRequests(conn, out, userID, requests)

	var turn *chatTurn
	for req := range requests {
		turn = h.nextTurn(out, session, userID, req, turn)
	}
	if turn != nil {
		<-turn.done // 连接断了：最后那次回复照旧回完、存进聊天记录
	}
}

// readChatRequests 把用户发来的请求依次交给 requests，连接断开时关闭它；格式不对的请求直接回一条错误
func readChatRequests(conn *websocket.Conn, out *chatConn, userID int64, requests chan<- model.ChatMessageRequest) {
	defer close(requests)
	for {
		_, message, err := conn.ReadMessage()
		if err != nil {
			if websocket.IsUnexpectedCloseError(err, websocket.CloseGoingAway, websocket.CloseAbnormalClosure, websocket.CloseNormalClosure) {
				logger.Warn("WebSocket unexpected close",
					logger.Int64("userID", userID),
					logger.ErrorField(err))
			}
			return
		}

		var req model.ChatMessageRequest
		if err := json.Unmarshal(message, &req); err != nil {
			out.sendError("Invalid message format")
			continue
		}
		if req.Content == "" && !req.Retry {
			out.sendError("Message content is required")
			continue
		}
		requests <- req
		// 主循环取消上一次回复、等它退出期间这里阻塞着，pong 没人处理；读超时从交出去之后重新算，
		// 否则那次回复正处在存聊天记录这类不看 ctx 的阶段时，下一次读会因为超时直接失败、断开连接
		conn.SetReadDeadline(time.Now().Add(pongWait))
	}
}

// errSuperseded 是一次回复被同一连接上更新的请求（重试或下一条消息）取代时的取消原因
var errSuperseded = errors.New("回复被更新的请求取代")

// chatTurn 是对一条用户消息的一次回复，在自己的协程里进行。同一条连接上同一时刻只有一次：
// 下一次开始前，前一次的消息（连同首段超时提示）都已经发完
type chatTurn struct {
	content   string
	userMsgID int64 // 存进聊天记录的那条用户消息；重试时沿用，不再存一份
	cancel    context.CancelCauseFunc
	done      chan struct{}
	cutOff    bool // 被更新的请求取代，没有告诉用户这次回复结束（没发 end 或 error）；done 关闭后才能读
}

// nextTurn 取消还在进行的 prev 并等它退出，再按 req 开始下一次回复。
// 重试时沿用 prev 的用户消息；prev 不存在或已经结束（用户已经收到 end 或 error）时重试什么也不做，返回 prev
func (h *ChatHandler) nextTurn(conn *chatConn, session *model.ChatSession, userID int64, req model.ChatMessageRequest, prev *chatTurn) *chatTurn {
	if prev != nil {
		prev.cancel(errSuperseded)
		<-prev.done
	}
	next := &chatTurn{content: req.Content}
	if req.Retry {
		if prev == nil || !prev.cutOff {
			return prev
		}
		next.content, next.userMsgID = prev.content, prev.userMsgID
	}

	ctx, cancel := context.WithCancelCause(context.Background())
	next.cancel, next.done = cancel, make(chan struct{})
	go func() {
		defer close(next.done)
		defer cancel(nil)
		// 回复跑在自己的协程里，没有 net/http 按连接兜底的 recover：panic 只让这次回复报错，不让整个进程退出
		defer func() {
			if p := recover(); p != nil {
				logger.Error("回复时 panic", logger.Int64("userID", userID), logger.Any("panic", p), logger.String("stack", string(debug.Stack())))
				conn.sendError("Failed to get AI response")
			}
		}()
		next.cutOff = h.handleChatMessage(ctx, conn, session, userID, next)
	}()
	return next
}

// chatConn 串行化同一条连接上的写入：gorilla/websocket 同一时刻只允许一个写者（并发写会 panic），
// 而回复与超时提示由不同的协程发出。ping 走 WriteControl，可以与这些写入并发。
type chatConn struct {
	ws *websocket.Conn
	mu sync.Mutex
}

func (c *chatConn) send(msg any) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ws.SetWriteDeadline(time.Now().Add(writeWait))
	return c.ws.WriteJSON(msg)
}

func (c *chatConn) sendText(kind, content string) error {
	return c.send(model.WebSocketMessage{Type: kind, Content: content})
}

func (c *chatConn) sendError(errMsg string) {
	c.sendText("error", errMsg)
}

// pingLoop sends periodic pings to keep the connection alive.
func (h *ChatHandler) pingLoop(conn *websocket.Conn, done chan struct{}) {
	ticker := time.NewTicker(pingPeriod)
	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
			if err := conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(writeWait)); err != nil {
				return
			}
		case <-done:
			return
		}
	}
}

// handleChatMessage 回答 turn 的用户消息，按 start、content（若干段）、songs（有搜歌结果时）、end 的顺序回复。
// 搜歌标签不发给用户；搜歌在回复结束后进行（标签按约定在回复末尾），歌曲卡片在 end 之前发出并随回复存进聊天记录。
// 被更新的请求取代（ctx 以 errSuperseded 取消）时不存档、不收尾，返回 true
func (h *ChatHandler) handleChatMessage(ctx context.Context, conn *chatConn, session *model.ChatSession, userID int64, turn *chatTurn) (cutOff bool) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()

	if turn.userMsgID == 0 {
		id, err := h.chatRepo.CreateMessage(&model.ChatMessage{
			SessionID: session.ID,
			Role:      "user",
			Content:   turn.content,
		})
		if err != nil {
			logger.Error("Failed to save user message",
				logger.Int64("userID", userID),
				logger.ErrorField(err))
			conn.sendError("Failed to save message")
			return false
		}
		turn.userMsgID = id
	}

	// Get history for context
	history, err := h.chatRepo.GetMessagesBySessionID(session.ID, 50)
	if err != nil {
		logger.Error("Failed to get history",
			logger.Int64("sessionID", session.ID),
			logger.ErrorField(err))
		conn.sendError("Failed to load chat history")
		return false
	}
	// 这条用户消息另外作为本轮的提问发给模型
	history = slices.DeleteFunc(history, func(m *model.ChatMessage) bool { return m.ID == turn.userMsgID })

	conn.sendText("start", "")

	firstChunkReceived := make(chan struct{})
	var firstChunkOnce sync.Once
	watcherDone := make(chan struct{})
	go func() {
		defer close(watcherDone)
		h.timeoutWatcher(ctx, conn, firstChunkReceived)
	}()
	defer func() { cancel(); <-watcherDone }() // 超时提示不会晚于下一次回复的 start

	var reply agent.Reply
	err = h.musicAgent.ChatStream(ctx, history, turn.content, func(chunk string) error {
		firstChunkOnce.Do(func() { close(firstChunkReceived) })
		if visible := reply.Add(chunk); visible != "" {
			return conn.sendText("content", visible)
		}
		return nil
	})
	if err != nil && errors.Is(context.Cause(ctx), errSuperseded) {
		// 用户点了重试或发了下一条：这次回复作废，界面上已经换成下一次的了
		return true
	}
	if err != nil {
		logger.Error("Failed to get AI response",
			logger.Int64("userID", userID),
			logger.ErrorField(err))
		// 回复中途失败：用户已经看到的半截回复照样收尾、存进聊天记录，界面与记录一致；不补发扣下的内容（可能是半截标签），也不搜歌
		if text := reply.Text(); text != "" {
			h.saveReply(session.ID, userID, text, nil)
			conn.sendText("end", "")
		}
		conn.sendError("Failed to get AI response") // 原文带着 AI 接口地址与上游响应体，只记日志
		return false
	}

	rest, query := reply.Finish()
	if rest != "" {
		conn.sendText("content", rest)
	}
	songs := h.searchSongCards(ctx, userID, query)
	if len(songs) > 0 {
		conn.send(model.ChatSongsMessage{Type: "songs", Songs: songs})
	}

	h.saveReply(session.ID, userID, reply.Text(), songs)
	conn.sendText("end", "")

	logger.Info("Chat message processed",
		logger.Int64("userID", userID),
		logger.String("musicQuery", query),
		logger.Int("songsCount", len(songs)))
	return false
}

// saveReply 把助手的回复存进聊天记录；失败只记日志（用户已经收到了回复）
func (h *ChatHandler) saveReply(sessionID, userID int64, text string, songs []model.SongCard) {
	if _, err := h.chatRepo.CreateMessage(&model.ChatMessage{
		SessionID: sessionID,
		Role:      "assistant",
		Content:   text,
		Songs:     songs,
	}); err != nil {
		logger.Error("Failed to save assistant message",
			logger.Int64("userID", userID),
			logger.ErrorField(err))
	}
}

// timeoutWatcher 监控首响应超时，发送分层超时提示
func (h *ChatHandler) timeoutWatcher(ctx context.Context, conn *chatConn, firstChunkReceived <-chan struct{}) {
	softTimer := time.NewTimer(h.softTimeout)
	hardTimer := time.NewTimer(h.hardTimeout)
	defer softTimer.Stop()
	defer hardTimer.Stop()

	for {
		select {
		case <-firstChunkReceived:
			return
		case <-ctx.Done():
			return
		case <-softTimer.C:
			// 软超时：提示还在思考
			logger.Info("Soft timeout reached, notifying user")
			conn.sendText("slow", "AI正在思考中，请稍候...")
		case <-hardTimer.C:
			// 硬超时：提示可以重试
			logger.Warn("Hard timeout reached, suggesting retry")
			conn.sendText("timeout", "响应时间较长，您可以选择继续等待或重试")
			return
		}
	}
}

// searchSongCards 按模型给出的搜索词搜一首歌，返回它的歌曲卡片；没有搜索词、搜索失败或没搜到时返回 nil
func (h *ChatHandler) searchSongCards(ctx context.Context, userID int64, query string) []model.SongCard {
	if query == "" {
		return nil
	}
	songs, err := h.musicAgent.SearchMusic(ctx, query, 1)
	if err != nil {
		logger.Error("[ChatHandler] 音乐搜索失败",
			logger.Int64("userID", userID),
			logger.String("query", query),
			logger.ErrorField(err))
		return nil
	}
	if len(songs) == 0 {
		logger.Info("[ChatHandler] 未找到歌曲",
			logger.Int64("userID", userID),
			logger.String("query", query))
		return nil
	}
	return songs[:1]
}
