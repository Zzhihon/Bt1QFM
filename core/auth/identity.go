package auth

import "context"

// Identity 是一次请求经过认证后的用户身份：只有用户 ID。
// 用户名会被改掉，要显示时按 ID 从库里读（T-REL-31）：令牌 7 天有效，里面的用户名在改名后就过时了。
type Identity struct {
	UserID int64
}

// adminUserID 是唯一的管理员判定规则：用户 ID 为 1 的账号（最早创建的账号）是管理员。
// 前后端所有"是否管理员"的判断都必须经过 IsAdmin。
const adminUserID = 1

// IsAdmin 报告该身份是否为管理员。
func (id Identity) IsAdmin() bool {
	return id.UserID == adminUserID
}

type identityKey struct{}

// WithIdentity 把身份放进 context。只应由认证中间件调用。
func WithIdentity(ctx context.Context, id Identity) context.Context {
	return context.WithValue(ctx, identityKey{}, id)
}

// IdentityFrom 取出认证中间件放进 context 的身份。
func IdentityFrom(ctx context.Context) (Identity, bool) {
	id, ok := ctx.Value(identityKey{}).(Identity)
	return id, ok
}
