package room

import "time"

// 一条连接发聊天（包括 /netease 搜歌）的速度上限：最多连发 chatBurst 条，之后每秒补 chatPerSecond 条。
// 每条聊天都要写一次 MySQL、广播给全房间，每次搜歌都带着站点账号的 cookie 请求上游两次。
// 原来不限速：刷屏能把网慢成员的发送缓冲（clientSendBuffer）写满、把他们断开；
// 连发 /netease 每条起一个协程，上游把代理出口限流后，所有人的播放一起坏（T-SEC-20）
const (
	chatBurst     = 10
	chatPerSecond = 2
)

// chatBucket 是一条连接的聊天令牌桶。只在这条连接的读循环里用（HandleMessage 由 ReadPump 逐条同步调用），不加锁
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
