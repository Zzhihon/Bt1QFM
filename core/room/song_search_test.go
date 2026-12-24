package room

import (
	"encoding/json"
	"testing"

	"Bt1QFM/model"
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
}
