# 治理进度

每个批次一个小节：改了什么、为什么、怎么验证的、留下了什么防回归约束。

## 批次 0：基线与质量闸门（2026-12-23）

**治理前基线（实测）**

| 项 | 结果 |
|---|---|
| `go build ./...` | 失败：`core/netease/example/main.go` 引用已不存在的 `LyricResponse.Lyric` |
| `go vet`（除 example） | 通过 |
| Go 测试 | 0 个 |
| deadcode（`golang.org/x/tools/cmd/deadcode@v0.38.0`） | 58 个不可达函数 |
| 前端 `tsc --noEmit` | 90 个错误（`TS6133` 未使用变量 48 个、`TS2554` 参数数量 17 个……） |
| 前端锁文件 | `yarn.lock`（Yarn 1 格式）+ `package-lock.json` 并存，`packageManager` 声明 Yarn 4 |

**改动**

- 删除 `core/netease/example/`：编译不过，功能与 `cmd/netease.go` 重复。
- 删除 `web/ui/package-lock.json`；提交 Yarn 4 格式 `yarn.lock`（与部署流水线每次现场解析得到的结果一致）。
- 新增 `Makefile`（唯一检查入口）与 `.github/workflows/ci.yml`（PR 闸门，只调用 Makefile）。
- 新增 `internal/archtest`：包分层规则测试 + 违规棘轮（ADR 0002）。
- 新增 ADR 0001、0002，任务池 `TASKS.md`。

**验证**

- `go build ./... && go vet ./...` 通过。
- `go test ./internal/archtest/` 通过。
- `yarn install --immutable && yarn build` 通过。
- 追加：`web/ui/Dockerfile` 原先 `COPY package-lock.json` 后又删掉重装（不可复现），改为 Yarn 4 `--immutable`，并新增 `web/ui/.dockerignore`。
  **未验证项**：本机 Docker daemon 未运行、`neo-hs` 不可达、`mac-air` 无 Docker，镜像未实际构建；只验证了其中的 `yarn install --immutable` 与 `yarn build` 两条命令。

## 批次 1：身份认证单一入口与 P0 安全修复（2026-12-23）

**问题**（详见 ADR 0003）：房间 WebSocket 不校验 token 可冒充任意用户；JWT 密钥硬编码在公开仓库；
种子账号明文密码与手机号硬编码；`/ws/stream/{id}` 无鉴权且每个连接拉起一个 ffmpeg；认证逻辑 5 种写法并存。

**改动**

- `core/auth`：`Tokens`（密钥注入，`JWT_SECRET`）、`Identity`、私有 context key、唯一管理员规则 `IsAdmin`；
  删除 `IsTokenExpired`（无调用方）与打印密码哈希前缀的日志。
- `server/authn.go`：唯一中间件 `authenticator.Require`（HTTP + WebSocket），`currentUser` 取身份；
  25 个 handler 的身份提取迁移完毕，删除 `APIHandler.AuthMiddleware`、`GetUsernameFromContext`。
- 房间 WebSocket 与 AI 聊天 WebSocket 改挂 `requireAuth`；query 里的 `userId` 与 token 不一致返回 403。
- 登录/注册拆为 `AuthHandler`，响应结构不变。
- 公告处理器从 702 行收敛到约 230 行：7 份身份解析、4 份管理员判断收敛为 `requireAdmin`；接口与文案不变。
- 删除 `server/ws_stream.go` 与路由（无调用方），随之删除 `APIHandler` 中只为它存在的 `FFmpegProcessor`、
  私有 `MP3Processor`（三个处理锁实例之一）、`downloadFileFromMinio`、无调用方的 `RegisterRoutes`。
- 删除与 `/api/user/netease/update` 完全重复且前端未使用的 `/api/netease/update/info`。
- 种子账号改为 `BOOTSTRAP_ADMIN_*` 环境变量驱动（`server/bootstrap.go`），删除 `db` 包里的硬编码凭据、
  早已执行过的孤儿曲目迁移与无调用方的 `alterTracksTableAddUserID`；`db -> core/auth` 违规消除（棘轮已收紧）。
- `ChatHandler.connections`（只写不读）删除。
- `.env.example` 补充 `JWT_SECRET`、`BOOTSTRAP_ADMIN_*` 说明。

**防回归**

- `core/auth/auth_test.go`：往返、旧密钥签发的线上 token 在未配置密钥时仍有效、claims 字段名锁定、过期/篡改/`alg=none` 拒绝。
- `server/authn_test.go`：中间件各分支；普通 HTTP 不接受 query token；房间 WebSocket 冒充被拒；公告写接口非管理员 403。
- `internal/archtest.TestNoStringContextKeys`：AST 检查禁止字符串 context key（已做变异验证）。

**行为变化**（均为修复）：房间 WebSocket 现在要求有效 token；token 过期的用户连接房间会收到 401。

**待确认**：`T-SEC-D1`——生产配置 `JWT_SECRET`（会使旧 token 失效一次）；种子账号密码已在 git 历史中，需要轮换。
