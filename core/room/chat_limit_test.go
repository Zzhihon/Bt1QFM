package room

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"Bt1QFM/core/netease"
)

// sendChat 以 c 的身份发一条聊天，与 ReadPump 收到后的处理相同
func sendChat(r *presenceRoom, c *Client, content string) {
	data, _ := json.Marshal(ChatData{Content: content})
	r.m.HandleMessage(r.ctx, c, &WSMessage{Type: MsgTypeChat, RoomID: r.roomID, Data: data})
}

// expectNotice 读 c 的下一条消息，应是带着原文 draft、内容含 want 的提示
func expectNotice(t *testing.T, c *Client, want, draft string) {
	t.Helper()
	msg := nextMessage(t, c)
	var notice NoticeData
	if msg.Type != MsgTypeNotice || json.Unmarshal(msg.Data, &notice) != nil || !strings.Contains(notice.Content, want) || notice.Draft != draft {
		t.Fatalf("应收到带着原文 %q 的“%s”提示，实际 %s %s", draft, want, msg.Type, msg.Data)
	}
}

// 连发聊天：前 chatBurst 条照常广播，之后的不存、不广播，发送者收到“发得太快”的提示和原文；过一会儿又能发。
// 原来不限速，每条都写一次 MySQL 再广播，刷屏能把网慢成员的发送缓冲写满、把他们断开（T-SEC-20）
func TestChatFloodIsThrottled(t *testing.T) {
	r := newPresenceRoom(t, 10)
	owner := r.connect(1, "owner")
	if err := r.join(2); err != nil {
		t.Fatal(err)
	}
	other := r.connect(2, "other")
	nextMessage(t, owner) // 成员 2 上线的通知

	for i := range chatBurst + 3 {
		sendChat(r, owner, fmt.Sprintf("m%d", i))
	}
	for i := range chatBurst {
		if msg := nextMessage(t, other); msg.Type != MsgTypeChat {
			t.Fatalf("第 %d 条应照常广播，实际 %s %s", i, msg.Type, msg.Data)
		}
	}
	// 发送者收到自己那几条的广播与 3 条提示。提示经 SendToUser 直接写进发送缓冲，广播要经 Hub 的 channel 再投递，
	// 两者之间谁先到没有保证（原来按“先广播后提示”读，-count=100 时约八成失败）；各自内部按发送顺序
	var drafts []string
	chats := 0
	for range chatBurst + 3 {
		msg := nextMessage(t, owner)
		var notice NoticeData
		switch {
		case msg.Type == MsgTypeChat:
			chats++
		case msg.Type == MsgTypeNotice && json.Unmarshal(msg.Data, &notice) == nil && strings.Contains(notice.Content, "发得太快"):
			drafts = append(drafts, notice.Draft)
		default:
			t.Fatalf("发送者应只收到广播与“发得太快”的提示，实际 %s %s", msg.Type, msg.Data)
		}
	}
	if want := []string{fmt.Sprintf("m%d", chatBurst), fmt.Sprintf("m%d", chatBurst+1), fmt.Sprintf("m%d", chatBurst+2)}; chats != chatBurst || !slices.Equal(drafts, want) {
		t.Fatalf("发送者应收到 %d 条广播与带着原文 %v 的提示，实际 %d 条广播、提示 %v", chatBurst, want, chats, drafts)
	}
	noMessage(t, other, 100*time.Millisecond, "超出速度的聊天不广播")
	if history, err := r.m.GetMessages(r.ctx, r.roomID, 50, 0); err != nil || len(history) != chatBurst {
		t.Fatalf("聊天记录应只有 %d 条，实际 %d（%v）", chatBurst, len(history), err)
	}

	time.Sleep(time.Second / chatPerSecond)
	sendChat(r, owner, "later")
	if msg := nextMessage(t, other); msg.Type != MsgTypeChat {
		t.Fatalf("过一会儿应能再发，实际 %s %s", msg.Type, msg.Data)
	}
}

// 令牌按时间补充，最多攒 chatBurst 个
func TestChatBucketRefills(t *testing.T) {
	var b chatBucket
	start := time.Now()
	for i := range chatBurst {
		if !b.take(start) {
			t.Fatalf("第 %d 个令牌应取得到", i)
		}
	}
	if b.take(start) {
		t.Fatal("令牌用完后同一时刻不应再取得到")
	}
	if !b.take(start.Add(time.Second / chatPerSecond)) {
		t.Fatal("过 1/chatPerSecond 秒应补一个")
	}
	later := start.Add(time.Hour)
	for i := range chatBurst {
		if !b.take(later) {
			t.Fatalf("很久之后第 %d 个令牌应取得到", i)
		}
	}
	if b.take(later) {
		t.Fatalf("最多攒 %d 个", chatBurst)
	}
}

// waitSearchDone 等 userID 正在跑的搜歌结束：结果广播出去之后，协程还要一会儿才记下结束
func waitSearchDone(t *testing.T, m *RoomManager, userID int64) {
	t.Helper()
	searching := func() bool {
		m.chat.mu.Lock()
		defer m.chat.mu.Unlock()
		return m.chat.user(userID).searching
	}
	deadline := time.Now().Add(blockedAfter)
	for searching() {
		if time.Now().After(deadline) {
			t.Fatalf("用户 %d 的搜歌一直没结束", userID)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// 限速按用户算：断线重连拿不回令牌。原来令牌桶挂在连接上，每次重连都是满的（T-SEC-24）
func TestChatRateLimitSurvivesReconnect(t *testing.T) {
	r := newPresenceRoom(t, 10)
	owner := r.connect(1, "owner")
	for i := range chatBurst {
		sendChat(r, owner, fmt.Sprintf("m%d", i))
	}
	for i := range chatBurst {
		if msg := nextMessage(t, owner); msg.Type != MsgTypeChat {
			t.Fatalf("第 %d 条应照常广播，实际 %s %s", i, msg.Type, msg.Data)
		}
	}

	again := r.connect(1, "owner") // 重连：新连接替换旧连接
	sendChat(r, again, "重连后的一条")
	expectNotice(t, again, "发得太快", "重连后的一条")
}

// “同时只跑一个搜歌”按用户算：旧连接的搜歌还在等上游时，重连后的新连接也不能再搜（T-SEC-24）
func TestOneSearchPerUserAcrossReconnects(t *testing.T) {
	release := make(chan struct{})
	var searches atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/search" {
			searches.Add(1)
			<-release
		}
		w.Write([]byte(`{"code":200,"result":{"songs":[]},"songs":[]}`))
	}))
	defer upstream.Close()
	defer close(release) // 先放行还在等的请求，upstream.Close 才不会一直等下去

	r := newPresenceRoom(t, 10)
	r.m.neteaseClient = netease.NewClient(upstream.URL, "")
	owner := r.connect(1, "owner")
	sendChat(r, owner, "/netease 晴天")

	again := r.connect(1, "owner")
	sendChat(r, again, "/netease 七里香")
	expectNotice(t, again, "上一次搜索还没完成", "/netease 七里香")
	if n := searches.Load(); n > 1 {
		t.Fatalf("旧连接的搜歌没完成时，新连接不应再请求上游，实际 %d 次", n)
	}
}

// 一个用户同时只跑一个 /netease：上一次还在等上游时再搜，不请求上游，提示发送者并还回原文；搜完后可以再搜。
// 原来每条都另起一个协程，连发就有任意多个同时请求上游（T-SEC-20）
func TestOnlyOneRoomSearchAtATime(t *testing.T) {
	release := make(chan struct{})
	var searches atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/search" {
			searches.Add(1)
			<-release
		}
		w.Write([]byte(`{"code":200,"result":{"songs":[{"id":1,"name":"晴天","artists":[{"name":"周杰伦"}],"album":{"name":"叶惠美"}}]},"songs":[]}`))
	}))
	defer upstream.Close()
	defer close(release) // 先放行还在等的请求（例如断言失败时），upstream.Close 才不会一直等下去

	r := newPresenceRoom(t, 10)
	r.m.neteaseClient = netease.NewClient(upstream.URL, "")
	owner := r.connect(1, "owner")

	sendChat(r, owner, "/netease 晴天")
	sendChat(r, owner, "/netease 七里香")
	expectNotice(t, owner, "上一次搜索还没完成", "/netease 七里香")
	if n := searches.Load(); n > 1 {
		t.Fatalf("上一次搜索没完成时不应再请求上游，实际 %d 次", n)
	}

	release <- struct{}{}
	if msg := nextMessage(t, owner); msg.Type != MsgTypeSongSearch {
		t.Fatalf("第一次搜索的结果应发到房间，实际 %s %s", msg.Type, msg.Data)
	}
	waitSearchDone(t, r.m, owner.UserID)
	sendChat(r, owner, "/netease 七里香")
	release <- struct{}{}
	if msg := nextMessage(t, owner); msg.Type != MsgTypeSongSearch {
		t.Fatalf("上一次搜完后应能再搜，实际 %s %s", msg.Type, msg.Data)
	}
	if n := searches.Load(); n != 2 {
		t.Fatalf("上游应只收到两次搜索，实际 %d 次", n)
	}
}
