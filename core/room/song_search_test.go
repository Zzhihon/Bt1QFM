package room

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"Bt1QFM/core/netease"
	"Bt1QFM/model"
	"Bt1QFM/repository"
)

// 聊天里的搜歌卡片：广播给房间的，与存进聊天记录、经历史消息接口返回的是同一形状（T-ROOM-10）。
// 原来广播另用一种结构，id 是数字，历史消息里是字符串，前端只好把 id 声明成 number | string
func TestSongSearchBroadcastMatchesHistory(t *testing.T) {
	r := newPresenceRoom(t, 10)
	owner := r.connect(1, "owner")
	songs := model.SongCardList{{
		ID: "186016", Name: "晴天", Artists: []string{"周杰伦"}, Album: "叶惠美", Duration: 269000,
		CoverURL: "http://p1.music.126.net/c.jpg", HLSURL: "/streams/netease/186016/playlist.m3u8", Source: "netease",
	}}
	if err := r.m.SendSongSearchMessage(r.ctx, r.roomID, 1, "owner", "晴天", songs); err != nil {
		t.Fatal(err)
	}

	msg := nextMessage(t, owner)
	if msg.Type != MsgTypeSongSearch {
		t.Fatalf("应收到 song_search，实际 %+v", msg)
	}
	var broadcast struct {
		ID    int64           `json:"id"`
		Query string          `json:"query"`
		Songs json.RawMessage `json:"songs"`
	}
	if err := json.Unmarshal(msg.Data, &broadcast); err != nil {
		t.Fatal(err)
	}
	history, err := r.m.GetMessages(r.ctx, r.roomID, 50, 0)
	if err != nil || len(history) != 1 {
		t.Fatalf("聊天记录应有一条：%v err=%v", history, err)
	}
	stored, _ := json.Marshal(history[0].Songs)
	if broadcast.Query != "晴天" || string(broadcast.Songs) != string(stored) {
		t.Fatalf("广播的卡片与聊天记录里的不一致：\n广播 %s %s\n记录 %s", broadcast.Query, broadcast.Songs, stored)
	}
	if broadcast.ID != history[0].ID {
		t.Fatalf("广播的 id 应与聊天记录里的相同（前端据此去重），实际广播 %d、记录 %d", broadcast.ID, history[0].ID)
	}
}

// /netease 搜歌失败：只有发起人收到一条提示（notice），只说“搜索失败”、不带上游错误原文，不存进聊天记录。
// 原来是 "搜索失败: "+err.Error()，其中 *url.Error 带着完整的请求地址，内网的网易云代理地址就这样发给了房间里的每个人、存进了库；
// 之后改成只说搜索失败，但仍以发起人的身份发成一条聊天：别人看到他“说了”这句
func TestFailedRoomSearchTellsOnlyTheSearcher(t *testing.T) {
	upstream := httptest.NewServer(http.NotFoundHandler())
	upstreamURL := upstream.URL
	upstream.Close() // 连不上：SearchSongCards 返回带地址的 *url.Error

	r := newPresenceRoom(t, 10)
	r.m.neteaseClient = netease.NewClient(upstreamURL, "")
	owner := r.connect(1, "owner")
	if err := r.join(2); err != nil {
		t.Fatal(err)
	}
	other := r.connect(2, "other")
	nextMessage(t, owner) // 成员 2 上线的通知
	r.m.handleNeteaseSearch(r.ctx, r.roomID, 1, "owner", "晴天")

	msg := nextMessage(t, owner)
	var notice ChatData
	if msg.Type != MsgTypeNotice || json.Unmarshal(msg.Data, &notice) != nil {
		t.Fatalf("发起人应收到一条提示，实际 %+v", msg)
	}
	host := strings.TrimPrefix(upstreamURL, "http://")
	if !strings.HasPrefix(notice.Content, "搜索失败") || strings.Contains(notice.Content, host) {
		t.Fatalf("提示应只说搜索失败、不带上游地址 %s，实际 %q", host, notice.Content)
	}
	noMessage(t, other, 200*time.Millisecond, "搜索失败只告诉发起人")
	if history, err := r.m.GetMessages(r.ctx, r.roomID, 50, 0); err != nil || len(history) != 0 {
		t.Fatalf("搜索失败不应存进聊天记录：%v err=%v", history, err)
	}
}

// /netease 搜歌不在读循环里等上游：HandleMessage 由 ReadPump 同步调用，等的这段时间读不到浏览器的 pong 帧，
// 读超时只靠它们延长（上游一次最长 30 秒，搜歌还要再查一次详情），慢的时候连接会被当成断开
func TestRoomSearchDoesNotBlockReadLoop(t *testing.T) {
	release := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/search" {
			<-release
		}
		w.Write([]byte(`{"code":200,"result":{"songs":[{"id":1,"name":"晴天","artists":[{"name":"周杰伦"}],"album":{"name":"叶惠美"}}]},"songs":[]}`))
	}))
	defer upstream.Close()
	defer close(release)

	r := newPresenceRoom(t, 10)
	r.m.neteaseClient = netease.NewClient(upstream.URL, "")
	owner := r.connect(1, "owner")

	data, _ := json.Marshal(ChatData{Content: "/netease 晴天"})
	done := make(chan struct{})
	go func() {
		r.m.HandleMessage(r.ctx, owner, &WSMessage{Type: MsgTypeChat, RoomID: r.roomID, Data: data})
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("HandleMessage 在等上游搜索：读循环被卡住")
	}

	release <- struct{}{} // 放行 /search
	if msg := nextMessage(t, owner); msg.Type != MsgTypeSongSearch {
		t.Fatalf("搜索结果仍应发到房间，实际 %+v", msg)
	}
}

// panickyMessages 在存聊天消息时 panic，其余照常
type panickyMessages struct{ repository.RoomRepository }

func (panickyMessages) CreateMessage(context.Context, *model.RoomMessage) error {
	panic("存消息时出了意外")
}

// /netease 搜歌在 HandleMessage 另起的协程里跑，读循环的 recover 管不到：这里 panic 也只让这次搜歌失败，
// 发起人收到提示。原来 panic 一路向上，整个进程退出
func TestRoomSearchPanicOnlyFailsThatSearch(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"code":200,"result":{"songs":[{"id":1,"name":"晴天","artists":[{"name":"周杰伦"}],"album":{"name":"叶惠美"}}]},"songs":[]}`))
	}))
	defer upstream.Close()

	r := newPresenceRoom(t, 10)
	r.m.neteaseClient = netease.NewClient(upstream.URL, "")
	r.m.repo = panickyMessages{r.rooms}
	owner := r.connect(1, "owner")
	r.m.handleNeteaseSearch(r.ctx, r.roomID, 1, "owner", "晴天")

	msg := nextMessage(t, owner)
	var notice NoticeData
	if msg.Type != MsgTypeNotice || json.Unmarshal(msg.Data, &notice) != nil || notice.Content != "这条操作没有完成，请重试" {
		t.Fatalf("发起人应收到“这条操作没有完成”的提示，实际 %+v", msg)
	}
}
