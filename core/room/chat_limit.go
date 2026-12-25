package room

import (
	"sync"
	"time"
)

// 一个用户发聊天（包括 /netease 搜歌）的速度上限：最多连发 chatBurst 条，之后每秒补 chatPerSecond 条。
// 每条聊天都要写一次 MySQL、广播给全房间，每次搜歌都带着站点账号的 cookie 请求上游两次。
// 原来不限速：刷屏能把网慢成员的发送缓冲（clientSendBuffer）写满、把他们断开；
// 连发 /netease 每条起一个协程，上游把代理出口限流后，所有人的播放一起坏（T-SEC-20）
const (
	chatBurst     = 10
	chatPerSecond = 2
)

// chatLimits 按用户记聊天的令牌桶与是否有 /netease 搜歌在跑，同时只跑一个。
// 按用户而不是按连接：原来挂在 Client 上，每次 WebSocket 升级都是新的 Client，断线重连就拿回整桶令牌；
// 旧连接的搜歌还在跑时新连接又能搜，连着重连就能同时有任意多个搜歌请求上游（T-SEC-24）。
// 同一账号同时在几个房间里时共用一份。条目不删：每个发过聊天的用户一条，几十字节
type chatLimits struct {
	mu    sync.Mutex
	users map[int64]*userChat
}

type userChat struct {
	bucket    chatBucket
	searching bool
}

// user 返回 userID 的记录，没有时建一条。调用方持有 l.mu
func (l *chatLimits) user(userID int64) *userChat {
	if l.users == nil {
		l.users = make(map[int64]*userChat)
	}
	u := l.users[userID]
	if u == nil {
		u = &userChat{}
		l.users[userID] = u
	}
	return u
}

// take 在 now 给 userID 取一个聊天令牌；发得太快时返回 false
func (l *chatLimits) take(userID int64, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.user(userID).bucket.take(now)
}

// startSearch 记下 userID 开始一次搜歌；他已有一次在跑时返回 false
func (l *chatLimits) startSearch(userID int64) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	u := l.user(userID)
	if u.searching {
		return false
	}
	u.searching = true
	return true
}

// endSearch 记下 userID 的搜歌结束
func (l *chatLimits) endSearch(userID int64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.user(userID).searching = false
}

// chatBucket 是一个用户的聊天令牌桶，由 chatLimits 加锁使用
type chatBucket struct {
	tokens float64
	last   time.Time
}

// take 在 now 取一个令牌；取不到（发得太快）时返回 false
func (b *chatBucket) take(now time.Time) bool {
	if b.last.IsZero() {
		b.tokens = chatBurst
	} else {
		b.tokens = min(chatBurst, b.tokens+now.Sub(b.last).Seconds()*chatPerSecond)
	}
	b.last = now
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}
