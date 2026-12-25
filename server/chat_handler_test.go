package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"Bt1QFM/core/agent"
	"Bt1QFM/core/auth"
	"Bt1QFM/model"
	"Bt1QFM/repository"

	"github.com/gorilla/websocket"
)

// AI 聊天经真实的 WebSocket 连接回复：模型接口由本地的 OpenAI 兼容替身应答（流式时按 SSE 分段），
// 音乐插件与聊天记录用内存替身（本机没有可用的 MySQL）。
// 断言用户收到的消息顺序、正文与存进聊天记录的回复。

type memoryChatRepo struct {
	mu       sync.Mutex
	messages []*model.ChatMessage
}

func (m *memoryChatRepo) GetOrCreateSession(userID int64) (*model.ChatSession, error) {
	return &model.ChatSession{ID: 1, UserID: userID}, nil
}

func (m *memoryChatRepo) GetSessionByUserID(userID int64) (*model.ChatSession, error) {
	return &model.ChatSession{ID: 1, UserID: userID}, nil
}

func (m *memoryChatRepo) CreateMessage(message *model.ChatMessage) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	saved := *message
	saved.ID = int64(len(m.messages) + 1)
	m.messages = append(m.messages, &saved)
	return saved.ID, nil
}

func (m *memoryChatRepo) GetMessagesBySessionID(int64, int) ([]*model.ChatMessage, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]*model.ChatMessage(nil), m.messages...), nil
}

func (m *memoryChatRepo) DeleteMessagesBySessionID(int64) error { return nil }

func (m *memoryChatRepo) last() model.ChatMessage {
	m.mu.Lock()
	defer m.mu.Unlock()
	return *m.messages[len(m.messages)-1]
}

// saved 按存入顺序列出聊天记录，每条写成 “角色:正文”
func (m *memoryChatRepo) saved() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []string
	for _, msg := range m.messages {
		out = append(out, msg.Role+":"+msg.Content)
	}
	return out
}

type recordingSearch struct {
	mu      sync.Mutex
	queries []string
}

func (p *recordingSearch) Search(_ context.Context, query string, limit int) ([]model.SongCard, error) {
	p.mu.Lock()
	p.queries = append(p.queries, query)
	p.mu.Unlock()
	time.Sleep(50 * time.Millisecond) // 真实搜索要走网络
	return []model.SongCard{{ID: "2", Name: "稻香", Artists: []string{"周杰伦"}, Duration: 223000, CoverURL: "http://cover/2", Source: "netease"}}, nil
}

func (p *recordingSearch) searched() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.queries...)
}

// fakeModel 是 OpenAI 兼容的 /chat/completions 替身
type fakeModel struct {
	chunks     []string      // 流式请求按段推送；为 nil 时流式请求返回 500
	firstDelay time.Duration // 第一段之前等待多久
	abort      bool          // 推完 chunks 后不发 [DONE]，直接断开（流中途失败）
	stallFirst bool          // 第一个流式请求一直不回，直到调用方取消
	whole      string        // 非流式请求的回复

	nonStream atomic.Int32 // 收到的非流式请求数
	streams   atomic.Int32 // 收到的流式请求数

	mu         sync.Mutex
	lastPrompt []model.OpenAIChatMessage // 最近一个请求发给模型的全部消息
}

func (f *fakeModel) prompt() []model.OpenAIChatMessage {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.lastPrompt
}

func (f *fakeModel) serve(t *testing.T) string {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req model.OpenAIChatRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		f.mu.Lock()
		f.lastPrompt = req.Messages
		f.mu.Unlock()
		if !req.Stream {
			f.nonStream.Add(1)
			content, _ := json.Marshal(f.whole)
			fmt.Fprintf(w, `{"choices":[{"message":{"role":"assistant","content":%s}}]}`, content)
			return
		}
		if f.chunks == nil {
			http.Error(w, "stream not supported", http.StatusInternalServerError)
			return
		}
		if f.streams.Add(1) == 1 && f.stallFirst {
			<-r.Context().Done()
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.(http.Flusher).Flush()
		time.Sleep(f.firstDelay)
		for _, chunk := range f.chunks {
			delta, _ := json.Marshal(chunk)
			fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":%s}}]}\n\n", delta)
			w.(http.Flusher).Flush()
			time.Sleep(20 * time.Millisecond)
		}
		if f.abort {
			panic(http.ErrAbortHandler) // 断开连接，客户端读到不完整的响应体
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

type chatReceived struct {
	types []string
	text  string // 所有 content 拼起来
	songs []model.SongCard
	err   string // 收到的 error 消息
}

// chatOnce 连上 /ws/chat 发一条消息，收集回复直到收到类型为 until 的消息
func chatOnce(t *testing.T, llm *fakeModel, repo *memoryChatRepo, music *recordingSearch, tune func(*ChatHandler), until string) chatReceived {
	t.Helper()
	conn := dialChat(t, llm, repo, music, tune)
	if err := conn.WriteJSON(model.ChatMessageRequest{Content: "来首稻香"}); err != nil {
		t.Fatal(err)
	}
	return readChatUntil(t, conn, until)
}

// dialChat 起一个 ChatHandler 并连上它的 /ws/chat，连接随测试结束关闭
func dialChat(t *testing.T, llm *fakeModel, repo repository.ChatRepository, music *recordingSearch, tune func(*ChatHandler)) *websocket.Conn {
	t.Helper()
	tokens := auth.NewTokens("test-secret")
	token, err := tokens.Issue(7, "erin")
	if err != nil {
		t.Fatal(err)
	}
	musicAgent := agent.NewMusicAgent(&agent.MusicAgentConfig{APIBaseURL: llm.serve(t), APIKey: "k", Model: "m", MaxTokens: 100}, music.Search)
	h := NewChatHandler(repo, musicAgent)
	if tune != nil {
		tune(h)
	}
	srv := httptest.NewServer(authenticator{tokens: tokens}.Require(h.WebSocketChatHandler))
	t.Cleanup(srv.Close)

	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http")+"/ws/chat?token="+token, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

// readChatUntil 收集连接上的回复，直到收到类型为 until 的消息
func readChatUntil(t *testing.T, conn *websocket.Conn, until string) chatReceived {
	t.Helper()
	var got chatReceived
	var text strings.Builder
	conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	for {
		var msg struct {
			Type    string           `json:"type"`
			Content string           `json:"content"`
			Songs   []model.SongCard `json:"songs"`
		}
		if err := conn.ReadJSON(&msg); err != nil {
			t.Fatalf("读取回复失败（已收到 %v）：%v", got.types, err)
		}
		got.types = append(got.types, msg.Type)
		switch msg.Type {
		case "content":
			text.WriteString(msg.Content)
		case "songs":
			got.songs = msg.Songs
		case "error":
			if until != "error" {
				t.Fatalf("收到错误：%s", msg.Content)
			}
			got.err = msg.Content
		}
		if msg.Type == until {
			got.text = text.String()
			return got
		}
	}
}

func assertSongsBeforeEnd(t *testing.T, got chatReceived) {
	t.Helper()
	n := len(got.types)
	if n < 3 || got.types[0] != "start" || got.types[n-2] != "songs" || got.types[n-1] != "end" {
		t.Fatalf("消息顺序应为 start、content…、songs、end，实际 %v", got.types)
	}
	if len(got.songs) != 1 || got.songs[0].ID != "2" || got.songs[0].CoverURL != "http://cover/2" {
		t.Fatalf("应收到搜索给出的网易云歌曲 2 的卡片，实际 %+v", got.songs)
	}
}

// 流式回复：标签被拆在几段里、标签后还有文字。用户看到的正文不重复、不含标签，
// 歌曲卡片在 end 之前到达，聊天记录里存的回复与用户看到的一致并带着卡片；流式成功时不再发非流式请求
func TestChatStreamHidesSearchTagAndSendsSongsBeforeEnd(t *testing.T) {
	llm := &fakeModel{chunks: []string{"好的！推荐你听", "《稻香》<sea", "rch_music>稻香 周", "杰伦</search_music>", "，祝你开心"}, whole: "不该出现的非流式回复"}
	repo, music := &memoryChatRepo{}, &recordingSearch{}

	got := chatOnce(t, llm, repo, music, nil, "end")

	const want = "好的！推荐你听《稻香》，祝你开心"
	if got.text != want {
		t.Fatalf("用户看到的正文为 %q，应为 %q", got.text, want)
	}
	assertSongsBeforeEnd(t, got)
	if q := music.searched(); len(q) != 1 || q[0] != "稻香 周杰伦" {
		t.Fatalf("应按标签里的关键词搜一次，实际 %q", q)
	}
	saved := repo.last()
	if saved.Role != "assistant" || saved.Content != want || len(saved.Songs) != 1 {
		t.Fatalf("聊天记录里的回复应为 %q 并带一张歌曲卡片，实际 %+v", want, saved)
	}
	if n := llm.nonStream.Load(); n != 0 {
		t.Fatalf("流式成功时不应再发非流式请求，实际 %d 次", n)
	}
}

// 流式请求失败时回退到非流式：整段回复照样发给用户（去掉标签），不会只剩一个空回复
func TestChatFallbackReplyReachesUser(t *testing.T) {
	llm := &fakeModel{whole: "晴天也很好听<search_music>稻香 周杰伦</search_music>"}
	repo, music := &memoryChatRepo{}, &recordingSearch{}

	got := chatOnce(t, llm, repo, music, nil, "end")

	if got.text != "晴天也很好听" {
		t.Fatalf("回退后用户看到的正文为 %q，应为 %q", got.text, "晴天也很好听")
	}
	assertSongsBeforeEnd(t, got)
	if saved := repo.last(); saved.Content != "晴天也很好听" {
		t.Fatalf("聊天记录里的回复为 %q", saved.Content)
	}
}

// 回复中途断开：已经发给用户的半截回复照样收尾（end）、存进聊天记录，再报错；
// 不换成另一次非流式请求的回复，不补发扣下的半截标签，也不搜歌
func TestChatStreamFailureKeepsShownReply(t *testing.T) {
	llm := &fakeModel{chunks: []string{"先说一句", "，再说一句", "<search_mu"}, abort: true, whole: "不该出现的非流式回复"}
	repo, music := &memoryChatRepo{}, &recordingSearch{}

	got := chatOnce(t, llm, repo, music, nil, "error")

	const shown = "先说一句，再说一句"
	n := len(got.types)
	if got.text != shown || n < 3 || got.types[n-2] != "end" {
		t.Fatalf("应收到半截回复 %q，并在报错前收到 end；实际正文 %q，消息 %v", shown, got.text, got.types)
	}
	if saved := repo.last(); saved.Role != "assistant" || saved.Content != shown {
		t.Fatalf("聊天记录里应存下半截回复 %q，实际 %+v", shown, saved)
	}
	if c, q := llm.nonStream.Load(), music.searched(); c != 0 || len(q) != 0 {
		t.Fatalf("中途失败不应回退（非流式请求 %d 次），也不应搜歌（%q）", c, q)
	}
	// 错误原文带着 AI 接口地址与上游响应体，只记日志
	if got.err != "Failed to get AI response" {
		t.Fatalf("错误消息应只有固定文案，实际 %q", got.err)
	}
}

// 首段回复迟到时，超时提示由另一个协程发出，与回复共用一条连接：-race 下检查两者的写入是串行的
func TestChatSlowHintSharesTheConnection(t *testing.T) {
	llm := &fakeModel{chunks: []string{"终于", "想好了"}, firstDelay: 200 * time.Millisecond}
	repo, music := &memoryChatRepo{}, &recordingSearch{}

	got := chatOnce(t, llm, repo, music, func(h *ChatHandler) { h.softTimeout = 20 * time.Millisecond }, "end")

	if len(got.types) < 2 || got.types[1] != "slow" || got.text != "终于想好了" {
		t.Fatalf("应先收到 slow 提示再收到回复，实际消息 %v、正文 %q", got.types, got.text)
	}
}

// 首段回复迟迟不到、用户点了重试：服务端取消原来那次，重新回答同一条用户消息。
// 用户只收到一份回复，聊天记录里这条用户消息只有一份，发给模型的上下文里它也只出现一次
func TestChatRetryReplacesTheStalledReply(t *testing.T) {
	llm := &fakeModel{chunks: []string{"重试后的回复"}, stallFirst: true}
	repo, music := &memoryChatRepo{}, &recordingSearch{}
	conn := dialChat(t, llm, repo, music, func(h *ChatHandler) { h.hardTimeout = 20 * time.Millisecond })

	if err := conn.WriteJSON(model.ChatMessageRequest{Content: "来首稻香"}); err != nil {
		t.Fatal(err)
	}
	readChatUntil(t, conn, "timeout")
	// 等第一次回复的请求到了替身再重试：否则重试那次成了“第一个”流式请求，被一直卡住
	for deadline := time.Now().Add(5 * time.Second); llm.streams.Load() == 0; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("第一次回复的请求没有到达模型替身")
		}
	}
	if err := conn.WriteJSON(model.ChatMessageRequest{Retry: true}); err != nil {
		t.Fatal(err)
	}
	got := readChatUntil(t, conn, "end")

	if got.text != "重试后的回复" || got.types[0] != "start" {
		t.Fatalf("重试后应收到 start 开头的新回复，实际消息 %v、正文 %q", got.types, got.text)
	}
	assertNoMoreChat(t, conn)
	if want := []string{"user:来首稻香", "assistant:重试后的回复"}; !slices.Equal(repo.saved(), want) {
		t.Fatalf("聊天记录应为 %q，实际 %q", want, repo.saved())
	}
	asked := 0
	for _, m := range llm.prompt() {
		if m.Content == "来首稻香" {
			asked++
		}
	}
	if asked != 1 {
		t.Fatalf("重试发给模型的上下文里这条用户消息应只出现一次，实际 %d 次：%+v", asked, llm.prompt())
	}
}

// 回复已经收完再发重试（与 end 擦肩而过）：什么也不做，不再回一遍、不再存
func TestChatRetryAfterReplyEndedDoesNothing(t *testing.T) {
	llm := &fakeModel{chunks: []string{"已经回完了"}}
	repo, music := &memoryChatRepo{}, &recordingSearch{}
	conn := dialChat(t, llm, repo, music, nil)

	if err := conn.WriteJSON(model.ChatMessageRequest{Content: "来首稻香"}); err != nil {
		t.Fatal(err)
	}
	readChatUntil(t, conn, "end")
	if err := conn.WriteJSON(model.ChatMessageRequest{Retry: true}); err != nil {
		t.Fatal(err)
	}

	assertNoMoreChat(t, conn)
	if n := llm.streams.Load(); n != 1 {
		t.Fatalf("回复结束后的重试不应再请求模型，实际流式请求 %d 次", n)
	}
	if want := []string{"user:来首稻香", "assistant:已经回完了"}; !slices.Equal(repo.saved(), want) {
		t.Fatalf("聊天记录应为 %q，实际 %q", want, repo.saved())
	}
}

// assertNoMoreChat 检查连接上 300ms 内没有再来消息
func assertNoMoreChat(t *testing.T, conn *websocket.Conn) {
	t.Helper()
	conn.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
	var msg map[string]any
	if err := conn.ReadJSON(&msg); err == nil {
		t.Fatalf("不应再收到消息，实际收到 %v", msg)
	}
}

// panickyChatRepo 第一次存消息时 panic，之后照常
type panickyChatRepo struct {
	*memoryChatRepo
	calls atomic.Int32
}

func (p *panickyChatRepo) CreateMessage(message *model.ChatMessage) (int64, error) {
	if p.calls.Add(1) == 1 {
		panic("存消息时出了意外")
	}
	return p.memoryChatRepo.CreateMessage(message)
}

// 回复途中 panic：只让这次回复报错，连接照常可用、下一条照常回答。
// 批次 164 起回复在自己的协程里，没有 net/http 按连接兜底的 recover，panic 会让整个进程退出
func TestChatReplyPanicOnlyFailsThatReply(t *testing.T) {
	llm := &fakeModel{chunks: []string{"这次好了"}}
	repo := &panickyChatRepo{memoryChatRepo: &memoryChatRepo{}}
	conn := dialChat(t, llm, repo, &recordingSearch{}, nil)

	if err := conn.WriteJSON(model.ChatMessageRequest{Content: "第一句"}); err != nil {
		t.Fatal(err)
	}
	if got := readChatUntil(t, conn, "error"); got.err != "Failed to get AI response" {
		t.Fatalf("panic 的那次应收到固定的错误文案，实际 %q", got.err)
	}
	if err := conn.WriteJSON(model.ChatMessageRequest{Content: "第二句"}); err != nil {
		t.Fatal(err)
	}
	if got := readChatUntil(t, conn, "end"); got.text != "这次好了" {
		t.Fatalf("panic 之后下一条应照常回答，实际 %q", got.text)
	}
}
