# ADR 0003：身份认证只有一个入口

- 状态：已采纳（2026-12-23）
- 执行：`core/auth/auth_test.go`、`server/authn_test.go`、`internal/archtest`（`TestNoStringContextKeys`）

## 背景

治理前同一件事有 5 种做法：

| 位置 | 做法 | 问题 |
|---|---|---|
| `APIHandler.AuthMiddleware` | 解析 Bearer header，`context.WithValue(ctx, "userID", ...)` | 字符串 key；挂在与认证无关的 APIHandler 上 |
| `ChatHandler.WebSocketChatHandler` | 自己从 `?token=` 解析 | 与中间件重复 |
| `RoomHandler.WebSocketHandler` | `// TODO: 验证 token`，直接信任 query 里的 `userId` | **任何人可冒充任何用户控制房间** |
| `AnnouncementHandler` ×7 | `ctx.Value("userID")` + 对 `uint/int/int64/float64` 的类型分支 | 7 份复制；管理员判断 `uid != 1` 复制 4 份 |
| `core/auth` | 签名密钥硬编码 `your-secret-key` | 仓库公开 → 任何人可伪造 token |

## 决策

- `core/auth` 是唯一的身份来源：`Tokens.Issue/Parse`、`Identity`、`WithIdentity/IdentityFrom`（私有 key 类型）、
  `Identity.IsAdmin()`（唯一的管理员规则：用户 ID 为 1）。
- `server/authn.go` 的 `authenticator.Require` 是唯一的认证中间件，HTTP 与 WebSocket 共用：
  WebSocket 握手允许 `?token=`，普通 HTTP 只认 `Authorization: Bearer`。
- handler 只通过 `currentUser(w, r)` 取身份。
- 签名密钥来自 `JWT_SECRET`；未配置时退回历史密钥并在启动时打印错误日志，保证发布不让在线用户掉线。
- token 的 claims 字段名（`user_id`、`username`、`exp`、`iat`）是线上契约，测试锁定。
- 身份只认用户 ID（批次 134）：`Identity` 只有 `UserID`。要显示用户名时按 ID 从库里读，例如房间 WebSocket 接入时的
  `RoomHandler.displayName`。令牌 7 天有效，里面的用户名在改名后就过时了。`claims.username` 照写、不再读，
  只为回滚到旧版本时，旧版本还能从令牌里取到用户名。

## 后果

- 新增需要登录的路由只需要 `requireAuth(handler)`；新增身份字段只改 `core/auth`。
- 字符串 context key 被 AST 检查禁止。
- 配置 `JWT_SECRET` 会让旧 token 全部失效，是否以及何时切换见 TASKS.md `T-SEC-D1`。
