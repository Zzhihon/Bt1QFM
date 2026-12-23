package server

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"time"

	"Bt1QFM/core/agent"
	"Bt1QFM/core/plugin"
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
	writeWait      = 30 * time.Second    // 写入超时 - 增加到30秒
	pongWait       = 60 * time.Second    // 等待 pong 响应超时
	pingPeriod     = (pongWait * 9) / 10 // ping 间隔 (必须小于 pongWait)
	maxMessageSize = 8192                // 最大消息大小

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

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(response)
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
		w.WriteHeader(http.StatusOK)
		json.NewEncoder(w).Encode(map[string]string{"message": "No history to clear"})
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

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"message": "Chat history cleared"})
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
	conn.SetReadLimit(maxMessageSize)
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

	// Handle messages
	for {
		_, message, err := conn.ReadMessage()
		if err != nil {
			if websocket.IsUnexpectedCloseError(err, websocket.CloseGoingAway, websocket.CloseAbnormalClosure, websocket.CloseNormalClosure) {
				logger.Warn("WebSocket unexpected close",
					logger.Int64("userID", userID),
					logger.ErrorField(err))
			}
			break
		}

		// Parse message
		var msgReq model.ChatMessageRequest
		if err := json.Unmarshal(message, &msgReq); err != nil {
			out.sendError("Invalid message format")
			continue
		}

		if msgReq.Content == "" {
			out.sendError("Message content is required")
			continue
		}

		// Process the message
		h.handleChatMessage(out, session, userID, msgReq.Content)
		// 读超时从处理完这条消息算起：处理期间（模型回复加搜歌，可能超过 pongWait）不读连接，pong 也就得不到处理
		conn.SetReadDeadline(time.Now().Add(pongWait))
	}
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

// handleChatMessage 处理一条用户消息，按 start、content（若干段）、songs（有搜歌结果时）、end 的顺序回复。
// 搜歌标签不发给用户；搜歌在回复结束后进行（标签按约定在回复末尾），歌曲卡片在 end 之前发出并随回复存进聊天记录。
func (h *ChatHandler) handleChatMessage(conn *chatConn, session *model.ChatSession, userID int64, content string) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	userMsgID, err := h.chatRepo.CreateMessage(&model.ChatMessage{
		SessionID: session.ID,
		Role:      "user",
		Content:   content,
	})
	if err != nil {
		logger.Error("Failed to save user message",
			logger.Int64("userID", userID),
			logger.ErrorField(err))
		conn.sendError("Failed to save message")
		return
	}

	// Get history for context
	history, err := h.chatRepo.GetMessagesBySessionID(session.ID, 50)
	if err != nil {
		logger.Error("Failed to get history",
			logger.Int64("sessionID", session.ID),
			logger.ErrorField(err))
		conn.sendError("Failed to load chat history")
		return
	}

	// Remove the current message from history (it's already in content)
	if len(history) > 0 && history[len(history)-1].ID == userMsgID {
		history = history[:len(history)-1]
	}

	conn.sendText("start", "")

	firstChunkReceived := make(chan struct{})
	var firstChunkOnce sync.Once
	go h.timeoutWatcher(ctx, conn, firstChunkReceived)

	var reply agent.Reply
	err = h.musicAgent.ChatStream(ctx, history, content, func(chunk string) error {
		firstChunkOnce.Do(func() { close(firstChunkReceived) })
		if visible := reply.Add(chunk); visible != "" {
			return conn.sendText("content", visible)
		}
		return nil
	})
	if err != nil {
		logger.Error("Failed to get AI response",
			logger.Int64("userID", userID),
			logger.ErrorField(err))
		// 回复中途失败：用户已经看到的半截回复照样收尾、存进聊天记录，界面与记录一致；不补发扣下的内容（可能是半截标签），也不搜歌
		if text := reply.Text(); text != "" {
			h.saveReply(session.ID, userID, text, nil)
			conn.sendText("end", "")
		}
		conn.sendError("Failed to get AI response: " + err.Error())
		return
	}

	rest, query := reply.Finish()
	if rest != "" {
		conn.sendText("content", rest)
	}
	songs := h.searchSongCards(userID, query)
	if len(songs) > 0 {
		conn.send(model.ChatSongsMessage{Type: "songs", Songs: songs})
	}

	h.saveReply(session.ID, userID, reply.Text(), songs)
	conn.sendText("end", "")

	logger.Info("Chat message processed",
		logger.Int64("userID", userID),
		logger.String("musicQuery", query),
		logger.Int("songsCount", len(songs)))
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

// searchSongCards 按模型给出的搜索词搜一首歌，生成歌曲卡片；没有搜索词、搜索失败或没搜到时返回 nil
func (h *ChatHandler) searchSongCards(userID int64, query string) []model.SongCard {
	if query == "" {
		return nil
	}
	songs, err := h.musicAgent.SearchMusic(query, 1)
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
	return h.convertToSongCardsWithDetail(songs[:1])
}

// convertToSongCardsWithDetail 将 PluginSong 转换为 SongCard，并获取详细封面
func (h *ChatHandler) convertToSongCardsWithDetail(songs []plugin.PluginSong) []model.SongCard {
	cards := make([]model.SongCard, len(songs))
	for i, song := range songs {
		coverURL := song.CoverURL

		// 尝试获取更详细的封面（通过歌曲详情接口）
		if detail, err := h.musicAgent.GetMusicPlugin().GetDetail(song.ID); err == nil && detail != nil {
			if detail.CoverURL != "" {
				coverURL = detail.CoverURL
			}
		}

		cards[i] = model.SongCard{
			ID:       song.ID,
			Name:     song.Name,
			Artists:  song.Artists,
			Album:    song.Album,
			Duration: song.Duration,
			CoverURL: coverURL,
			HLSURL:   song.HLSURL,
			Source:   song.Source,
		}
	}
	return cards
}
