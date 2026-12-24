package model

import (
	"time"
)

// ChatSession represents a chat session between a user and the AI agent.
// Each user has only one session.
type ChatSession struct {
	ID        int64     `json:"id"`
	UserID    int64     `json:"userId"`
	Title     string    `json:"title"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// ChatMessage represents a single message in a chat session.
type ChatMessage struct {
	ID        int64      `json:"id"`
	SessionID int64      `json:"sessionId"`
	Role      string     `json:"role"` // "user", "assistant", or "system"
	Content   string     `json:"content"`
	Songs     []SongCard `json:"songs,omitempty"` // 关联的歌曲卡片
	CreatedAt time.Time  `json:"createdAt"`
}

// ChatMessageMaxLength 是一条聊天消息最多的字符数（房间聊天与聊天助手共用）。前端输入框的 maxLength 与它一致
// （web/ui/src/utils/socket.ts 的 MAX_CHAT_MESSAGE_LENGTH），按 UTF-16 码元计，不会多于 Go 的 rune 数。
const ChatMessageMaxLength = 2000

// ChatFrameMaxBytes 是两条聊天 WebSocket 一帧的读取上限：一条最长的消息 JSON 转义后最坏 6 字节一个字符
// （控制字符写成 \u00XX），再留 4 KB 给外层字段，前端允许发的消息总能收下。超过时连接以 1009 断开。
// 原来房间是 4 KB：约 1360 个汉字就断开，消息悄悄丢掉，前端当成异常断线重连
const ChatFrameMaxBytes = ChatMessageMaxLength*6 + 4<<10

// ChatMessageRequest 是用户经 /ws/chat 发来的一条请求：一条新消息，或者重试。
type ChatMessageRequest struct {
	Content string `json:"content"`
	// Retry 为 true 时重新回答上一条用户消息：取消还没回完的那次回复，不再存一份用户消息，content 不用填。
	// 那次回复已经结束（end 或 error 已经发出）时什么也不做
	Retry bool `json:"retry,omitempty"`
}

// ChatHistoryResponse represents the response for chat history.
type ChatHistoryResponse struct {
	Session  *ChatSession   `json:"session"`
	Messages []*ChatMessage `json:"messages"`
}

// OpenAIChatMessage represents a message in the OpenAI chat format.
type OpenAIChatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// OpenAIChatRequest represents a request to the OpenAI chat API.
type OpenAIChatRequest struct {
	Model       string              `json:"model"`
	Messages    []OpenAIChatMessage `json:"messages"`
	MaxTokens   int                 `json:"max_tokens,omitempty"`
	Temperature float64             `json:"temperature,omitempty"`
	Stream      bool                `json:"stream"`
}

// OpenAIChatResponse represents a response from the OpenAI chat API.
type OpenAIChatResponse struct {
	ID      string `json:"id"`
	Object  string `json:"object"`
	Created int64  `json:"created"`
	Model   string `json:"model"`
	Choices []struct {
		Index   int `json:"index"`
		Message struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"message"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	Usage struct {
		PromptTokens     int `json:"prompt_tokens"`
		CompletionTokens int `json:"completion_tokens"`
		TotalTokens      int `json:"total_tokens"`
	} `json:"usage"`
}

// OpenAIStreamChunk represents a streaming chunk from the OpenAI chat API.
type OpenAIStreamChunk struct {
	ID      string `json:"id"`
	Object  string `json:"object"`
	Created int64  `json:"created"`
	Model   string `json:"model"`
	Choices []struct {
		Index int `json:"index"`
		Delta struct {
			Role    string `json:"role,omitempty"`
			Content string `json:"content,omitempty"`
		} `json:"delta"`
		FinishReason *string `json:"finish_reason"`
	} `json:"choices"`
}

// WebSocketMessage represents a message sent over WebSocket.
type WebSocketMessage struct {
	Type    string `json:"type"`    // "start", "content", "end", "error", "songs"
	Content string `json:"content"` // Message content or error message
}

// SongCard 歌曲卡片结构，用于在聊天中展示可播放的歌曲
type SongCard struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	Artists  []string `json:"artists"`
	Album    string   `json:"album"`
	Duration int      `json:"duration"` // 毫秒
	CoverURL string   `json:"coverUrl"`
	HLSURL   string   `json:"hlsUrl"`
	Source   string   `json:"source"` // "netease" 等
}

// ChatSongsMessage 是聊天 WebSocket 的歌曲卡片消息，在回复的 end 之前发出
type ChatSongsMessage struct {
	Type  string     `json:"type"` // "songs"
	Songs []SongCard `json:"songs"`
}
