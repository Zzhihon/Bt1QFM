package room

// Error 是给用户看的房间错误：Message 原样显示给用户，Kind 决定 HTTP 状态码（server 的 writeRoomError）。
// 房间操作返回的其余错误（MySQL、Redis）都是内部错误：处理函数只记日志、回固定文案，不把原文发给客户端
type Error struct {
	Kind    Kind
	Message string
}

func (e *Error) Error() string { return e.Message }

// Kind 是给用户看的错误的类别
type Kind int

const (
	NotFound  Kind = iota + 1 // 房间不存在或已解散
	Forbidden                 // 不是成员、不是房主、没有控制权限
	Conflict                  // 房间已满；歌单已被别人改过
	Invalid                   // 请求本身不成立：无效的模式、目标用户不是成员
)

func userError(kind Kind, message string) error { return &Error{Kind: kind, Message: message} }

// ErrNotMember：用户没有这个房间的成员记录
var ErrNotMember = userError(Forbidden, "用户不是房间成员")

// errPlaylistChanged：删歌、排序时发起者看到的歌单已被别人改过（cache.ErrRoomPlaylistChanged），这次改动没有执行
var errPlaylistChanged = userError(Conflict, "歌单已经变了，请按最新的歌单再试")

// ErrRoomClosed：房间不存在或已解散。解散不删成员记录，断线期间房间被解散的成员重连时，
// 成员检查照样通过，靠这个错误拒绝（WebSocketHandler 据此以 CloseRoomClosed 关闭）
var ErrRoomClosed = userError(NotFound, "房间不存在或已解散")
