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

## 批次 2：RoomHub 自死锁与数据竞争（2026-12-23）

**问题**

- `RoomHub.Run` 是唯一消费 `register/unregister/broadcast` 的协程，但它调用的 `broadcastToRoom`（客户端发送缓冲满时）
  和 `performHealthCheck`（心跳超时时）都会向无缓冲的 `h.unregister` 发送——等待自己，所有房间永久卡死。
  触发条件很日常：一个网络差的客户端，或一个 90 秒没发心跳的标签页。
- `Client.Send` 是公开字段，订阅管理器和 Hub 都直接 `client.Send <- msg`，而 `removeClient` 会 `close(client.Send)`：
  并发时 `send on closed channel` 让整个进程 panic。
- `client.Mode`、`LastHeartbeat` 在多个协程间无锁读写；`registerClient` 持有 Hub 全局锁做 Redis I/O。
- 同一用户重连时，旧连接被替换后它的 ReadPump 再注销，会把**新连接**的 `userClients` 映射和播放订阅一起删掉。
- 听歌模式成员刷新页面或断线重连后，新连接默认是聊天模式且没有订阅；前端看到成员模式仍是 `listen` 不会再切换，
  于是"一起听"静默中断（收不到 `OnlyMode=listen` 的切歌广播与 master_sync）。批次前就存在，独立审查发现。

**改动**

- `Client`：`send`、`mode`、心跳、`closed` 改为私有字段；唯一发送入口 `trySend`（读锁内检查 `closed` + 非阻塞发送），
  `closeSend` 幂等；`NewClient` 是唯一构造方式（`server/room_handler.go` 已迁移）。
- `RoomHub`：`Run` 内部只调用 `removeClient`（幂等，按连接指针判断是否为当前连接），从不向自己的通道发送；
  `Register/Unregister/Broadcast` 在 Hub 停止后不再阻塞调用方；心跳参数成为字段，测试可缩短。
- 订阅管理器新增 `detach`：断线时按连接指针移除订阅，替代原先按 userID 的 `Unsubscribe`。
  `masters` 从连接指针改为房主 userID——它表达的是"房主选择了听歌模式"，房主断线重连不清除（与 `LeaveRoom` 的既有约定一致）。
- `RoomManager.Connect`：新连接先从成员持久化状态恢复听歌模式与订阅，再注册到 Hub。
- 删除只写不读的 Redis presence（`room:%s:presence:%d`、`room:%s:online_users` 及其 6 个读写函数）：
  读取方 `GetActiveOnlineCount` 等全部无调用方，每次心跳却要新建 `RoomCache` 并做一次 Redis pipeline。
- Client 上的 `role` 字段只写不读（权威角色在 Redis/DB 成员信息），连同 `UpdateClientRole` 一起删除。
- 删除 `core/room`、`cache/room_cache.go` 中全部不可达函数（11 个，含 `syncPlaybackToUser`、`PublishToUser`、
  `GetNextSong` 等），deadcode 总数 58 → 34。

**防回归**：`core/room/hub_test.go`

| 测试 | 锁定的行为 |
|---|---|
| `TestBroadcastToSlowClientDoesNotDeadlock` | 慢客户端被移除，Hub 继续接受注册 |
| `TestHeartbeatTimeoutDoesNotDeadlock` | 心跳超时清理不卡死 Hub |
| `TestLateUnregisterOfReplacedClientKeepsNewOne` | 旧连接迟到的注销不影响新连接的映射、订阅、发布者身份；房主断线后订阅管理器无残留 |
| `TestBroadcastFiltersAndEvictsFullClients` | `ExcludeID`、`OnlyMode` 过滤；缓冲满的客户端被移除 |
| `TestStoppedHubDoesNotBlockCallers` | Stop 之后调用方不阻塞 |
| `TestConcurrentSendAndCloseDoesNotPanic` | `trySend` 与 `closeSend` 并发安全 |
| `TestReconnectedListenerKeepsReceivingListenBroadcasts` | 听歌模式成员重连后继续收到 listen 广播并重新订阅 |
| `TestOnlySendPrimitivesTouchSendChannel` | AST 约束：包内只有 `NewClient/trySend/closeSend/WritePump` 能访问 `Client.send` |

变异验证（每项单独植入、确认失败、恢复）：

| 植入的回退 | 失败的测试 |
|---|---|
| 广播缓冲满时向 `h.unregister` 发送 | `TestBroadcastToSlowClientDoesNotDeadlock`、`TestBroadcastFiltersAndEvictsFullClients`（2 秒超时） |
| 心跳超时向 `h.unregister` 发送 | `TestHeartbeatTimeoutDoesNotDeadlock` |
| `Publish` 里直接 `client.send <-` | `TestOnlySendPrimitivesTouchSendChannel` |
| 断线时清除 master | `TestLateUnregisterOfReplacedClientKeepsNewOne` |

私有字段让 `core/room` 以外的代码无法绕过 `trySend`（编译器保证）；包内由上面的 AST 测试保证。

**独立审查**：子代理只读审查后报告 1 个回退（断线清除 master，已修复）、3 处测试偏弱（"已移除"断言可能在注册完成前空过、
直接调用的用例回退时卡死而非失败、缺少包内约束，均已修复），以及上面的重连模式问题（已修复）。
`RoomManager.Connect` 的数据库查询路径需要 MySQL，本机不可用，只测了 `restoreMode`。

**验证**：`make go-check`（`go build`、`go vet`、`go test -race -count=1 ./...`）退出码 0；`go test -race -count=5 ./core/room/` 通过。

**行为变化**：无对外协议变化；听歌模式成员重连后不再静默掉出"一起听"。Redis 中不再写入 `room:*:presence:*` 与 `room:*:online_users` 键（无读取方）；
已存在的旧键会按原 TTL 自然过期。

## 批次 3：渐进式 HLS 流水线正确性（2026-12-23）

**问题**（按影响排序）

1. **最终播放列表从未持久化**。自 `7801059`（2025-12-14）起 `workerWithHLS` 跳过 m3u8（"我们会动态生成"），
   而动态播放列表只在转码进行中提供。temp 目录 900 s 后被删，此后网易云歌曲每次播放都**重新下载 + 重新转码**，
   本地上传的歌曲直接 404。
2. **分片永久丢失**：监听器先 `LoadOrStore` 标记分片已处理，通道满（100 槽）就"稍后重试"——但标记已经做了，再也不会重试。
3. **半截分片**：用"100 ms 无写事件 + 间隔 30 ms 两次 stat 大小一致"猜测分片写完；转码一卡顿就会上传写到一半的分片。
4. **播放列表空洞**：8 个 worker 乱序登记分片，`GenerateM3U8` 输出全部已登记索引；EVENT 播放列表只允许追加，
   播放器会跳过空洞或错位。`HasEnoughSegmentsToPlay` 也按总数而非连续数判断。

**改动**

- `ProgressiveHLSState` 字段私有化，播放列表与"可播放分片数"只认从 0 开始的连续前缀；完成后最后一个分片按总时长修正 `EXTINF`。
- 流水线重构为 `pipelineRun`（一次处理的全部状态）：
  - 完成信号改为确定性的"分片 N+1 出现 ⇒ N 已关闭"（ffmpeg HLS 封装器先关后开），最后一个分片在 ffmpeg 退出后投递；
    删除轮询 ticker、`isFileComplete` 与 200 ms sleep。
  - 投递改为阻塞（ctx 取消时退出），不再丢分片。
  - 全部分片写入 MinIO 后才保存 ffmpeg 生成的最终播放列表。不变式：**MinIO 中存在播放列表 ⇒ 全部分片都在 MinIO**；
    有分片失败时宁可不保存（播放列表 404 会触发重新处理自愈）。
- 删除：`worker`（与 `workerWithHLS` 重复）、`ScanAndUpdateSegments`、`HasMinimumSegments`、legacy 串行模式
  （`processStreamLegacy`/`storeSegmentsToRedis`/`uploadToMinIO`/`SetPipelineMode`，T-AUD-01）、
  `getAudioFormat`、`PreheatService` 的 3 个不可达方法；`core/audio` deadcode 清零，总数 34 → 28。
- `streamContentType`、`streamBaseURL`、`segmentFileName` 成为包内唯一实现；MinIO 上传不再 `strings.NewReader(string(data))` 复制一份。
- CI 的 Go 任务安装 ffmpeg 与 MinIO 二进制；流水线测试在 `CI=true` 时缺依赖直接失败，不会悄悄跳过。

**防回归**

| 测试 | 依赖 | 锁定的行为 |
|---|---|---|
| `TestProgressivePlaylistOnlyListsContiguousPrefix` | 无 | 空洞之后的分片不进播放列表、不计入可播放数 |
| `TestProgressivePlaylistTypeAndEndList` | 无 | EVENT/VOD、ENDLIST、URL 前缀、最后分片时长 |
| `TestEnqueueBlocksInsteadOfDroppingWhenWorkersAreBusy` | 无 | worker 忙时阻塞而非丢弃；同一分片只投递一次；ctx 取消可退出 |
| `TestWatcherEnqueuesSegmentOnlyAfterNextOneAppears` | 真实 fsnotify | 分片只在下一个出现后投递 |
| `TestPipelinePersistsCompleteStream` | 真实 ffmpeg + 真实 MinIO | 30 s 音频全部分片连续登记；播放列表与全部分片持久化，字节数与磁盘一致 |
| `TestPersistPlaylistRefusesIncompleteStream` | 真实 MinIO | 有失败分片时不保存播放列表 |

变异验证（逐项植入、确认失败、恢复）：

| 植入的回退 | 失败的测试 |
|---|---|
| `enqueue` 通道满时 `default: return true`（旧的丢弃行为） | `TestEnqueueBlocks…`（2 秒超时） |
| `contiguousLocked` 返回已登记总数 | `TestProgressivePlaylistOnlyListsContiguousPrefix` |
| 不调用 `persistPlaylist` | `TestPipelinePersistsCompleteStream` |
| 忽略失败分片仍保存播放列表 | `TestPersistPlaylistRefusesIncompleteStream` |
| 分片一出现就投递（`next <= created`） | `TestWatcherEnqueuesSegmentOnlyAfterNextOneAppears` |

**验证**：本机（macOS，ffmpeg 与 `minio` RELEASE.2025-10-15 二进制）`go vet ./...`、`go test -race -count=1 ./...` 退出码 0；
`CI=true` 且 PATH 中没有 ffmpeg/minio 时两个集成测试按预期失败。CI 中的 apt/MinIO 下载步骤未在 GitHub Actions 上实际运行过。

**独立审查**：子代理只读审查确认无死锁、泄漏、竞争（含 1 worker + 慢 Redis 填满通道、300 ms 取消、ffmpeg 报错三种场景的临时实测），
指出两个问题——按时间猜测完成会让半截分片随播放列表一起永久保存（已改为确定性信号）、测试未覆盖持久化路径（已用真实 MinIO 覆盖）。
遗留为 T-REL-06：temp 目录按歌曲 ID 复用导致的清理竞争、完成后状态不移除、ffmpeg 不感知 ctx。

**行为变化**：转码完成的歌曲在 temp 清理后直接从 MinIO 播放，不再重新下载与转码；本地上传歌曲不再在 15 分钟后 404。

## 批次 4：前端类型检查清零并纳入闸门（2026-12-23）

**问题**：`tsc --noEmit` 90 个错误，`vite build` 只转译不检查，类型错误从不阻断构建。其中有真实缺陷：

- **17 处错误提示从未显示**：`addToast('消息', 'error')` 与真实签名 `addToast({ type, message, duration })` 不符，
  运行时 `duration` 为 `undefined`，toast 创建后立即被移除，用户看不到上传失败、获取专辑失败等错误。
- 缺少 `vite-env.d.ts`，所有 `import.meta.env` 都是隐式 `any`（9 处）；`NodeJS.Timeout`、`process.env` 依赖并未安装的 Node 类型。
- `authInterceptor` 对 `URL` 类型的 fetch 参数读取 `.url`（`undefined`）。

**改动**

- 17 处 `addToast` 调用改为对象形式（`duration: 3000`）；新增 `src/vite-env.d.ts`；计时器类型改为 `ReturnType<typeof setTimeout>`，
  `process.env.NODE_ENV` 改为 `import.meta.env.DEV`；`Track` 构造处显式标注类型。
- 删除无引用文件：`hooks/usePlayerSync.ts`、`utils/api.ts`、`web/static/js/auth-interceptor.js`、`web/templates/layout.html`
  （Go 的静态目录是 `static/` 与 `web/ui`，不引用后两者）。
- 51 个未使用标识符清理（子代理执行、本线程复核 diff），含未调用的 `handleUpdateNeteaseInfo`、`savePlayerState`/`loadPlayerState`、
  `handleRemoveFromPlaylist`、`handleTransferOwner` 等；`App` 不再订阅从未读取的 `playerState`（少一次全局重渲染，渲染结果不变）。
- `make web-check` = `yarn typecheck && yarn build`，CI 与部署共用。

**验证**：`make web-install`、`make web-check` 退出码 0，`error TS` 0 个；产物 `index-*.js` 941.60 kB（未变，代码分割见 FIRST_PRINCIPLES §5）。
未做浏览器内手工验证。

**遗留**：`RoomMembers.tsx` 中被注释隐藏的"转让房主"按钮仍引用已删除的 `handleTransferOwner`，取消注释时需一并恢复。

## 批次 5：配置单次加载并注入；MinIO 密钥不再进日志（2026-12-23）

**问题**

- `config.Load()` 在入口以外的 7 处被调用（网易云歌单接口每次请求 1 次、上传文件、MinIO 初始化与统计），每次重读 `.env` 并打印日志；
  同一进程可能出现多份配置。
- `InitMinio` 把 AccessKey、SecretKey 的前 4 个字符写进启动日志（T-SEC-06）；端点或区域短于 4 个字符时 `[:4]` 直接 panic。
- `netease.Client` 被多个请求共享，`GetSongURL` 在请求中把 `HTTPClient.Timeout` 从 10 s 改成 30 s：数据竞争，
  且从第一次取播放地址起所有请求都变成 30 s。
- 网易云歌单相关 3 个接口用无超时的 `http.Get`，上游卡住时 handler 协程永久挂起。

**改动**

- `storage.InitMinio(cfg)`；存储桶名随客户端一起保存，`ListBucketObjects`/`PrintBucketStatus` 不再自行加载配置。
- `APIHandler.uploadFileToMinio` 用注入的 `h.cfg`；歌单接口用 handler 自己的网易云客户端（同一个 `NETEASE_API_URL`，带超时）。
- `netease.Client` 超时在构造时定为 30 s（即原先第一次 `GetSongURL` 之后的实际值），删除运行中的修改与无调用方的 `SetTimeout`。
- `internal/archtest.TestConfigLoadedOnlyAtEntryPoints`：`config.Load()` 只允许出现在 `server/server.go` 与 `cmd/`（已做变异验证）；
  顺带把 archtest 的文件遍历提取为 `inspectGoFiles`，两条 AST 规则共用。

**验证**：`go build ./...`、`go vet ./...`、`go test -race -count=1 ./...` 退出码 0；音频集成测试改为直接把配置传给 `InitMinio`。

**行为变化**：进程启动后、第一次取播放地址之前的网易云请求超时从 10 s 变为 30 s；歌单接口获得 30 s 超时（原先无超时）。

## 批次 6：`MP3Processor` 收敛为 `ProcessingLocks`；分层豁免清零（2026-12-23）

**问题**：`MP3Processor` 名不副实——它不处理 MP3。真实职责只有"哪些歌正在下载转码"的锁表，外加一个 ffmpeg 路径；
其余（2 个常驻 worker 协程、`PreprocessSong`、`ProcessToHLS`、`OptimizeMP3`、`GetAudioDuration`、5 个状态方法）没有调用方。
`NeteaseHandler` 还自建了一个实例，只为传给 `SearchSongs` 里一段整块注释掉的预处理代码——这也是 `core/netease -> core/audio`
分层违规的唯一来源。

**改动**

- 新增 `core/audio/processing_locks.go`（约 90 行）：`TryLock`/`Release`/`IsProcessing`/`CleanupExpired`；删除 `mp3_processor.go`（592 行）。
  进程内唯一实例由 `server` 创建，注入 `StreamHandler` 与 `PreheatService`；`StreamProcessor` 直接从配置取 ffmpeg 路径。
- `SearchSongs` 删除两个无用参数与 115 行注释代码；删除 `NeteaseHandler.checkAndUpdateHLS`、`netease.downloadFile`，
  以及随之失去调用方的 `core/utils` 整个包（唯一函数 `DownloadFile`）。deadcode 28 → 26。
- `core/netease -> core/audio` 违规消失，`knownViolations` 清空；豁免机制随之删除，分层规则零容忍（ADR 0002 已更新）。
- archtest 新增检查：`layers` 里登记的包必须真实存在，防止分层表与代码漂移（已做变异验证）。

**验证**：`go build ./...`、`go vet ./...`、`go test -race -count=1 ./...` 退出码 0。

**遗留**：T-REL-07——"正在处理"仍有 `ProcessingLocks` 与 `StreamProcessor.processing` 两张表，网易云"下载 + 转码"编排有两份。

## 批次 7：不可达函数清零并纳入闸门（2026-12-23）

**改动**：删除最后 26 个不可达函数（`cache` 9 个、`storage/minio_mc.go` 5 个、从未被使用的 `MusicPluginManager` 5 个方法及其类型、
`server` 4 个、`repository` 3 个），以及 `unused` 检查发现的随之孤立的字段与变量；共删除约 460 行。
deadcode 从治理开始时的 58 个降到 0。

**防回归**：`make go-dead`（`deadcode@v0.38.0`，与 go 1.24 兼容）纳入 `make go-check`，输出非空即失败（已用探针函数验证）。

**验证**：`go build`、`go vet`、`golangci-lint run --default=none -E unused`（0 issues）、`go test -race -count=1 ./...` 均通过。

## 批次 8：搜索的动态封面改为有界并发（2026-12-23）

**问题**：`HandleSearch` 对每条结果串行调用一次 `GetDynamicCover`，搜索延迟 = N × 上游 RTT。
`RoomPlaylist` 每次搜索 `limit=20`，即 20 个串行往返，而它根本不用 `videoUrl`；`BotView` 只用第一条。

**改动**：先按搜索顺序填好结果切片，再由 `fillDynamicCovers` 以最多 `dynamicCoverConcurrency = 8` 个并发请求补封面，
每个 goroutine 只写自己的下标，顺序天然不变；单首失败仍只记日志。接口字段与语义不变。顺手删除文件头的注释掉的 import 与孤立注释。

**测试**：`core/netease/netease_handler_test.go` 用本地 HTTP 服务按网易云代理协议应答 `/search` 与 `/song/dynamic/cover`
（每次 100ms），驱动真实的 `HandleSearch`：断言顺序、失败的那首为空、峰值并发在 2..8、总耗时低于串行的一半
（实测 0.32s，串行 2s）。变异验证：并发改为 1 → 失败；去掉信号量 → 峰值 20，失败。

**验证限制**：没有对真实网易云 API 代理联调（本机未运行该服务，也不应把请求打到外部）；协议形状取自 `song.go` 的解码结构。

**验证**：`make go-check` 退出码 0（本机）。

**遗留**：T-PERF-05——前端为补专辑封面对每条结果再请求一次 `/song/detail`。

## 批次 9：`StreamProcessor` 成为"音源 → HLS 流"的唯一入口（2026-12-23）

**问题**

- 网易云"解析地址 → 下载 → 转码"编排写了两份：`server/stream_handler.go`（点播：`reprocessNeteaseSong`/`asyncReprocess`/`downloadFile`）
  与 `PreheatService`（预热：`preheatNeteaseSong`/`downloadFile`），超时（5 分钟 / 3 分钟）、临时文件命名、失败处理各不相同；
  点播路径每次还现建一个 `netease.Client`。
- "正在处理"有两张表：`ProcessingLocks`（覆盖下载 + 转码，由 server 注入）与 `StreamProcessor.processing`（只覆盖转码，条目从不删除）。
- ffmpeg / ffprobe 用 `exec.Command`，不感知超时：卡住的转码会永久占住处理锁，于是又需要每 5 分钟一次的 `CleanupExpired` 兜底
  ——兜底一旦触发，旧 ffmpeg 还在写目录，新一轮处理已经开始。
- **真实缺陷**：执行 `CleanupExpired` 的协程与主流程同时 `<-stop`（同一个 `signal.Notify` 通道）。信号只投递给一个接收者：
  大约一半的概率第一次 SIGTERM / Ctrl-C 被清理协程吞掉，主流程继续阻塞，服务无法优雅退出（容器只能等到 SIGKILL）。
- 预热不检查流是否已持久化：已在 MinIO 里的歌每 30 分钟仍会被重新下载、转码一次。

**改动**

- `core/audio/stream_processor.go`（由 `stream_handler.go` 改名，原名与 `server/stream_handler.go` 撞名）：
  `StartLocal(streamID, inputPath) error`（上传）与 `StartNetease(songID) bool`（点播 + 预热）共用一张私有 `processingLocks`，
  锁在返回前同步占用，覆盖下载到转码结束的全程；每轮处理有 10 分钟上限，`defer` 释放锁。
  `StartNetease` 持锁后先查流是否已存在，存在即结束——点播与预热重复调用都安全。下载只剩一份 `downloadToTemp`（带 ctx、超时、状态码检查，失败不留临时文件）。
- `FFmpegProcessor`：ffmpeg / ffprobe 改为 `exec.CommandContext`；删除被忽略的 `audioBitrate` 参数、`FFmpegPath()`、
  只有一个实现且无人按接口使用的 `Processor` 接口、零调用方的 `PipelineProcessor.ProcessToHLSWithProgress`（另一份 ffmpeg 参数）。
- 删除 `CleanupExpired` 与抢 `stop` 信号的清理协程；`ProcessingLocks` 不再导出。
- `PreheatService`：房间与用户两条几乎相同的预热路径合并为 `preheat()`；构造参数 5 个 → 2 个。
- `server/stream_handler.go`：三个 100ms 轮询循环（其中两个逐字相同）合并为 `waitForPlayable` + `serveStored`；不再依赖 `core/netease`。
- 删除 `GetMinimumSegmentsForPlayback`（只被删掉的日志行使用），其规则改由 `TestCompletedShortStreamIsPlayable` 直接锁定。

**行为变化**（均为修正）：本地上传转码期间也进入处理中表，`/streams/<id>/playlist.m3u8` 在转码中走渐进式播放列表（此前直接 404）；
已持久化的网易云歌曲不再被预热重复处理；转码中的播放列表请求在处理提前结束时立即回退到存储，而不是空等满 15 秒。

**测试**：`core/audio/stream_processor_test.go`，真实 ffmpeg + 真实 MinIO + 本地 HTTP 服务充当网易云 CDN（返回真实音频）。
锁定：处理中再次 `StartNetease` 返回 false、只下载一次、播放列表已持久化、已存在的流不再解析地址；下载中途断开时锁释放、不留临时文件、不进入转码。
变异验证 4 项全部被捕获：去掉"已存在"检查、锁改到协程里占用、失败不删临时文件、出错不释放锁。

**独立审查**（只读子代理，在导出的暂存快照上复跑 build / vet / race 测试）：无阻塞缺陷，修复了 2 个风险与 2 个缺口——

- **旧缺陷：房间预热从未生效**。前端把房间歌单的 `SongID` 写成 `netease_<id>` / `local_<id>`，预热原样拿去解析网易云地址，必然失败；
  `local_` 歌曲还白调一次网易云 API。`neteaseSongID` 现在去掉 `netease_` 前缀、跳过 `local_`（`TestNeteaseSongID`，变异验证）。
- 预热遇到"正被点播处理"不再记为已尝试，那一轮若失败，下个监控周期可重试（`TestPreheatRetriesSongBusyWithOnDemandProcessing`，变异验证）。
- MinIO 上传改用处理 ctx（此前 `context.Background()`），处理超时后不再继续上传，锁按时释放。
- 测试：受控下载在请求取消时返回，测试提前失败不会卡到超时；"流已存在"检查改为先删本地 temp 目录、只靠 MinIO 副本验证（覆盖重启场景）；
  新增 `StartLocal` 遇到处理中 streamID 返回错误且不释放他人锁。

审查确认的其余结论：`handleNeteaseReprocess` 的超时、状态码、Cache-Control 与旧实现等价；`StartNetease` 同步占锁，与等待方轮询无竞态；
持锁期间每一步都有上限（地址解析 30 s、Redis 5 s、MinIO 读 30 s、下载 5 min、ffmpeg 随 ctx）。
已知未覆盖：`server/stream_handler.go` 仍无 handler 级测试；"超时杀掉 ffmpeg 并释放锁"未做端到端测试。

**验证**：`make go-check` 退出码 0（本机，含 `go test -race`）。

## 批次 10：零引用的导出方法与类型清零，补上 deadcode 的盲区（2026-12-23）

**问题**：`make go-dead` 报告 0，但 `PipelineProcessor.ProcessToHLSWithProgress` 明明没有调用方。`deadcode -whylive` 的回答是
"reachable only through reflection"：类型只要流经反射（`logger.Any`、JSON 编码），它的全部导出方法都被视为可达；deadcode 也根本不检查类型。
`golangci-lint unused` 即使设 `exported-is-used: false` 也报 0。

**盘点**：用 `go/packages` + `types.Info.Uses` 写一次性扫描器（不入库），找出没有任何引用的导出方法 6 个（批次 9 已删 3 个）、导出类型 11 个。

**改动**

- 删除 `netease.Client.SetCookie`（及只被它写入的 `Cookies` 字段）、`GetPlaylistDetail`、`GetPlaylistTracks`（整个 `playlist.go`；歌单接口由 `collections.go` 直接实现）。
- 删除零引用类型：`agent.ToolCall`、`agent.SongSearchResult`、`model.AlbumTrack`、`model.AlbumWithTracks`、`model.UserAnnouncementRead`、
  `model.ChatMessageResponse`、`model.NeteaseLyric`、`model.NeteasePlaylist`、`server.UploadResult`、`storage.BucketStats`、`storage.ObjectInfo`。
  只删 Go 类型，不涉及任何表结构或数据。
- `GetLyric` 改用共享的 30 s 超时客户端（T-NET-03）。

**防回归**：archtest `TestExportedMethodsAndTypesAreReferenced`——生产代码里出现任何同名标识符（声明处除外）就算被引用，
只会漏报、不会误报；经接口调用的方法：模块内接口自动豁免，模块外接口登记在 `externalInterfaceMethods`（目前只有实际存在的 4 个：
`ServeHTTP`、`Scan`、`Value`、`TableName`）。与类型检查扫描器结果一致（`storage.ObjectInfo` 因与 `minio.ObjectInfo` 同名被保守放过，已手工删除）。
变异验证：植入零引用的导出类型与方法各一个，测试失败。

**验证**：`make go-check` 退出码 0（本机）。

## 批次 11：前端不再把凭据写进浏览器控制台（2026-12-23）

**问题**：`ProfileView` 与 `SettingsView` 每次挂载都 `console.log` 出 `Object.entries(localStorage)`（含完整 JWT）、`document.cookie`、
token 前 20 位、完整的用户资料响应与提交内容（邮箱、手机号）；`MusicLibraryView` 每次拉曲目都打印 token 前缀。
控制台内容会被浏览器扩展、录屏、远程协助与错误上报工具收集。两个视图还在 6 个 localStorage 键里"找 token"，
而登录只写 `authToken` 一个键（`AuthContext`），另外 5 个键从未被写入。

**改动**：删除这三个视图里的全部 `console.log` 调试输出（共约 140 行）；token 改取 `useAuth().authToken`（单一来源），
effect 依赖补上 `authToken`；保留的 `console.error`/`warn` 不再附带响应数据。

**防回归**：`web/ui/scripts/check-console-secrets.mjs` 用 TypeScript 编译器 API 检查每个 `console.*` 调用的参数子树：
引用 token 类变量、`localStorage`、`document.cookie` 即失败（字符串里提到"token"不算，对象字面量的键名不算）。已纳入 `make web-check`（CI 与前端部署都走它）。
探针：对改动前的两个文件运行，9 处泄露（含多行调用）全部命中；当前代码 0 处。

**验证**：`make web-check` 退出码 0（本机：secrets 检查 + `tsc --noEmit` + `vite build`）。浏览器内手动验证未做。

## 批次 12：本地分片目录与渐进式状态的生命周期（2026-12-23）

**问题**（T-REL-06 剩余部分）

- 每轮转码都起一个"900 s 后 `RemoveAll(temp/streams/<id>)`"的协程。15 分钟内同一首歌再处理一轮（上一轮失败后的自愈重试），
  旧协程会在新一轮转码中途删掉它正在写的目录。
- 新一轮直接复用旧目录：上一轮失败留下的分片会被 ffmpeg 退出后的目录扫描投递进队列，"投递数 ≠ 连续分片数"，
  `persistPlaylist` 因此拒绝持久化——这首歌要等旧残片被清理后再自愈一轮才能入库（变异验证时实际复现）。
- `ProgressiveHLSState` 处理完成后从不移除：每首处理过的歌都常驻内存直到进程重启。

**改动**（`core/audio/stream_processor.go`）

- 每轮转码开始时清空该歌的 temp 目录（持有处理锁，目录归本轮独占）。
- 结束后用 `time.AfterFunc` 在保留期（`tempRetention` = 15 min）后清理；到期时若同一首歌正被新一轮处理则跳过，
  判断与删除在处理中表的锁内完成（`processingLocks.whenIdle`），期间不会有新一轮开始。
- 成功结束后移除渐进式状态：此后的请求都不在处理中，直接读存储（temp 中 ffmpeg 写的完整播放列表或 MinIO），状态已无读者。
- temp 目录路径收敛为 `sp.tempDir(streamID)`（转码与 `StreamGet` 第一级缓存共用）。

**测试**：`TestStartNeteaseProcessesEachSongOnce` 增加"残片在新一轮开始前被清掉""处理结束后状态被移除"；
新增 `TestTempCleanupSkipsStreamBeingReprocessed`。变异验证 3 项全部被捕获（清理不看处理中、保留状态、不清空目录）。

**验证**：`make go-check` 退出码 0（本机，含 `go test -race`）。

## 批次 13：接口方法也必须有调用点（2026-12-23）

**问题**：批次 10 的 archtest 把模块内接口里的方法名当作"已使用"。于是"接口里声明了、有实现、但从没人调用"的方法全部漏网——
`MusicPlugin.GetPlayURL` 就是一例：它"先尝试触发 HLS 流生成"的注释与实际不符（只调用 `GetSongURL`，白发两次上游请求并写一次库），且没有调用方。

**改动**：archtest 不再把接口里的方法声明计为引用（经接口的调用 `x.Method()` 本身就是引用）。新报出的 8 个全部核实无调用方，连同接口声明一起删除：
`MusicPlugin.GetPlayURL`/`GetSource`、`ChatRepository.DeleteSession`、`RoomRepository.UpdateMember`/`RemoveMember`/`GetActiveMembers`、
`TrackRepository.GetTrackByUserIDAndFilePath`/`DeleteTrackWithTx`。

`RemoveMember` 是唯一写 `left_at` 的地方，删除它不改变行为：`LeaveRoom` 明确"保留成员记录，方便重新加入"，从未调用它。

**防回归**：变异验证——植入"接口 + 实现、无调用"的探针，测试失败。

**验证**：`make go-check` 退出码 0（本机）。

## 批次 14：`GetSongURL` 回归纯查询（2026-12-23）

**问题**（T-NET-02 / T-PERF-02）：`GetSongURL` 在拿到地址后顺带请求一次歌曲详情、再 UPDATE/INSERT `netease_song`——
它在首播关键路径上（下载开始前），每首新歌的首个分片因此多等一个上游往返加两次数据库往返。还有两个连带缺陷：

- **CLI 崩溃**：`cmd/netease.go` 不初始化数据库，上游可用时写库那一步对 nil `*sql.DB` 解引用直接 panic（新测试在旧代码上复现）。
- **中文截断写坏数据**：超长字段用 `title[:252]` 按字节截断，会把中文从中间切开；列是 utf8mb4 `VARCHAR(255)`（按字符计），
  写入时 MySQL 报 "Incorrect string value"，整条记录写入失败。

**改动**：`GetSongURL` 只做一次上游查询；元数据入库拆为显式的 `Client.RecordSong(songID, fileURL)`，按字符截断（`truncateChars`）。
组装根（`server.go`）在为流处理器解析地址成功后于后台调用它；CLI 不再写库。`netease_song` 的唯一读者是加入歌单接口，
它在记录缺失时本就会用请求数据补建，最终一致不影响结果。

**测试**：`TestGetSongURLIsASingleSideEffectFreeLookup`（本地 HTTP 服务按网易云代理协议应答，断言只请求一次 `/song/url/v1`、无数据库时不 panic）；
`TestTruncateCharsKeepsValidUTF8`。变异验证 2 项全部被捕获（恢复按字节截断、恢复顺带请求详情）。

**验证限制**：`RecordSong` 的写库路径需要 MySQL，本机未运行，未做测试。

**验证**：`make go-check` 退出码 0（本机）。

## 批次 15：流路径约定只有一份实现（2026-12-23）

**问题**（T-AUD-05）："/streams/[netease/]<id>/<file>" 这条对外约定——前端播放 URL、数据库里存的 hls 路径、MinIO 对象键、
ffmpeg 的 `-hls_base_url` 都依赖它——在 Go 端 7 个文件里手拼了 13 次，解析（`parseStreamPath`）又单独写在 `server`。

**改动**：`model/stream.go` 新增值类型 `StreamKey{ID, Netease}`：`BaseURL`、`PlaylistURL`、`ObjectKey` 构造，`ParseStreamPath` 解析，
`StreamPlaylistName`、`StreamURLPrefix` 常量；13 处调用方全部迁移，`core/audio` 的 `streamBaseURL`、`hlsPlaylistName` 与 `server` 的 `parseStreamPath` 删除，
`streamRequest` 直接持有 `StreamKey`。启动日志里写死的 `http://localhost:8080/streams/{track_id}/playlist.m3u8` 改为输出前缀。路径格式逐字不变。

**防回归**：`model/stream_test.go` 逐字锁定两类流的 URL 与对象键，并验证解析是构造的逆运算；
archtest `TestStreamPathsBuiltOnlyByStreamKey` 禁止 `model/stream.go` 以外的生产代码出现含 `streams/` 的字符串字面量（已用探针验证）。

**遗留**：前端仍有约 24 处手拼（T-WEB-02）。

**验证**：`make go-check` 退出码 0（本机，含真实 ffmpeg + MinIO 的流水线测试：对象键由 `StreamKey` 派生后，测试按原字面路径读回全部分片）。

## 批次 16：前端流 URL 只有一份拼法（2026-12-23）

**问题**（T-WEB-02）：9 个文件约 24 处手拼 `/streams/[netease/]<id>/playlist.m3u8`；房间 `songId` 的 `netease_`/`local_` 前缀剥离也写了 4 份，
且用 `.replace()`（替换任意位置的第一次出现，而非前缀）。`RoomView` 切到下一首/第一首时无条件按网易云拼 URL：
房间歌单里的本地歌曲会得到 `/streams/netease/local_7/playlist.m3u8`，无法播放。

**改动**：新增 `web/ui/src/utils/stream.ts`：`streamPlaylistUrl(source, id)`、`parseRoomSongId(songId)`（与后端预热的解析规则一致：
无前缀按网易云）与 `roomItemToTrack(item)`。24 处全部迁移；`RoomView` 自动切歌里那两份手写的"房间条目 → Track"
（`PlayerContext.roomItemToTrack` 的拷贝，且固定按网易云）改为复用 `roomItemToTrack`，房间里的本地歌曲能正确播放。

**防回归**：`scripts/check-console-secrets.mjs` 更名为 `check-conventions.mjs`，新增规则：`src/utils/stream.ts` 以外，字符串与模板字面量里不得出现 `streams/`
（注释不算）。探针：对改动前的 `BotView.tsx` 运行，4 处全部命中；凭据规则对批次 11 前的文件仍命中 9 处。

**验证**：`make web-check` 退出码 0（本机）。浏览器内手动播放未验证。

## 批次 17：前端后端地址解析只有一份（2026-12-23）

**问题**（T-WEB-03）：`getBackendUrl` 在 `PlayerContext`、`Collections`、`ChatChannel`、`BotView`、`LyricView`、`Player` 里逐字复制 6 份，
都用 `(window as any).__ENV__` 绕过 `src/types/env.d.ts` 已声明的 `Window.__ENV__` 类型；`vite.config.ts` 的 `define.__BACKEND_URL__` 没有任何引用。

**改动**：新增 `src/utils/backend.ts`（运行时 `window.__ENV__` → 构建时 `VITE_BACKEND_URL` → 本机默认，优先级不变），6 处改为导入；删除无用 define。

**验证**：`make web-check` 退出码 0（本机）。

## 批次 18：删除 5 个零导入的前端依赖（2026-12-23）

**问题**（T-WEB-04）：`file-type`、`id3-parser`、`jsmediatags`、`lottie-react`、`music-metadata-browser` 在 `web/ui` 中（`src`、配置、脚本、`index.html`）零导入；
`MusicLibraryView` 里声明的 `window.jsmediatags` 全局类型与 `src/types/jsmediatags.d.ts` 也从未被使用。它们不进产物（已被摇树），
只增加安装体积、`yarn.lock` 噪音与供应链暴露面。

**改动**：`yarn remove` 这 5 个包（`yarn.lock` 净减约 290 行），删除两处无用类型声明。

**验证**：`make web-install`（`yarn install --immutable`，与 CI 相同）与 `make web-check` 退出码均为 0（本机）；主包 936.59 kB，与删除前相同。

## 批次 19：路由级代码分割（2026-12-23）

**问题**（T-WEB-05）：`App.tsx` 静态导入全部 14 个视图，`vite build` 只产出一个 936.59 kB（gzip 274.58 kB）的主包。
用户登录页也要下载歌词、房间、Bot 等视图的代码；任何一行业务改动都会让整个主包（含不变的 `hls.js`）缓存失效。

**改动**：登录、注册、曲库（登录后的默认落点）、播放器、导航保持静态导入；其余 9 个路由视图
（Settings、Profile、Albums、AlbumDetail、Bot、AnnouncementManage、Collections、Room、Lyric）改为 `React.lazy`，
`<Routes>` 外包一层 `<Suspense>`（转圈占位）。`vite.config.ts` 的 `manualChunks` 新增 `hls-vendor`。
这些视图只被 `App.tsx` 引用，拆分后不存在被主包静态带入的重复。

| 产物 | 改动前 | 改动后 |
|---|---|---|
| 主包 `index` | 936.59 kB / gzip 274.58 kB | 153.49 kB / gzip 44.43 kB |
| `hls-vendor` | （在主包内） | 522.84 kB / gzip 161.39 kB |
| `react-vendor` | 141.00 kB / gzip 45.29 kB | 不变 |
| 按需块 | — | LyricView 96.48 kB、RoomView 53.67 kB、BotView 32.20 kB，其余 6 个各 8–19 kB |

首屏 gzip 约 320 kB → 约 251 kB（−21%）；每次发版会变的业务主包 gzip 274.6 kB → 44.4 kB（−84%）。

**验证**（本机）：`make web-check` 退出码 0。用独立 profile 的 headless Chrome（CDP 脚本，`vite preview` 托管 `dist`）实际加载：
`/1qfm/login` 只请求 `index`/`react-vendor`/`hls-vendor`，登录表单正常渲染；注入本地登录态后，
`/1qfm/settings` 额外请求 `SettingsView-*.js` 并渲染设置页，`/1qfm/room` 额外请求 `RoomView-*.js` 并渲染房间页；
三个页面均无 JS 异常。控制台仅有预期的报错：`config/env-config.js` 404（该文件由容器启动时生成）与没有后端时的 API 失败。
未验证：连真实后端的完整登录与播放流程。

**发现**：登录页仍同步加载 `hls-vendor`（gzip 161.39 kB），原因是 `PlayerContext` 顶层静态导入 `hls.js`，登记为 T-WEB-06。

## 批次 20：播放元素只有一个（2026-12-23）

**问题**（T-WEB-07，批次 19 浏览器验证时发现）：刷新页面后，播放器显示上次的歌曲和进度，点播放却没有任何反应。
根因是同一个 `audioRef` 绑了三个元素：`useRef(new Audio())` 的初始值（每次渲染都会新建一个再丢掉），
加上 `PlayerContext` 与 `Player` 各渲染的一个 `<audio ref={audioRef}>`。时序如下：

1. `AuthContext` 初始 `isLoading=true`，`App` 只渲染加载页；`PlayerContext` 的 `<audio>` 挂载，ref 指向它；
2. 恢复进度的 effect 把 hls.js 挂到这个元素上（已缓冲到第 7 秒，`readyState=4`）；
3. 认证加载完成，`Player` 挂载，它的 `<audio>` 覆盖 ref；
4. 点播放时 `audioRef.current.play()` 调在 `Player` 的空元素上，promise 永远挂起，`isPlaying` 不变。

`login()` 会再次置 `isLoading=true`，`Player` 卸载时 React 把 ref 置为 `null`，所有 `if (!audioRef.current) return` 静默失效；
登出时同理，而真正出声的元素已无人控制。

**改动**：Provider 用 `useState(() => new Audio())` 创建唯一的播放元素，`audioRef` 永远指向它；该元素不挂进 DOM
（脱离文档的 `<audio>` 照常播放，hls.js 也只需要一个 `HTMLMediaElement`），React 的挂载/卸载碰不到它。
删除 `PlayerContext` 与 `Player` 里的两个 `<audio>`。

**防回归**：`check-conventions.mjs` 新增规则：`src` 中不得渲染 `<audio>`/`<video>`。探针：对改动前的两个文件运行，命中 2 处。

**验证**（本机）：`make web-check` 退出码 0。用 ffmpeg 生成真实的 AAC HLS 夹具（20 秒，4 秒分片），由带 CORS 的本地静态服务提供；
允许自动播放的 headless Chrome 加载生产构建，注入"上次播放到第 7 秒"的本地状态，打开曲库页并点击播放按钮：

| | 改动前 | 改动后 |
|---|---|---|
| `play()` 结果 | 一直 pending | ok |
| 点击后 2.5 秒的进度 | 7（不动） | 9.43 |
| 再过 2 秒 | 7 | 11.45 |
| DOM 中的 `<audio>` | 2 个（音源在一个上，`play()` 调在另一个上） | 0 个 |

未验证：连真实后端的登录后切歌、房间同步（`RoomView` 读 `audioRef.current` 的路径现在拿到的是同一个稳定元素）。

## 批次 21：hls.js 按需加载，HLS 挂载只有一处（2026-12-23）

**问题**（T-WEB-06）：`PlayerContext` 顶层 `import Hls from 'hls.js'`，登录页也要下载 gzip 161.39 kB 的播放器内核。
HLS 挂载逻辑写了两份：恢复进度的 effect 用默认配置、没有致命错误恢复，靠 `MANIFEST_PARSED` 后手动 seek；
`playTrack` 用调过的缓冲配置并处理 `NETWORK_ERROR`/`MEDIA_ERROR`。两者都没有处理"挂载尚未完成就切歌"。

**改动**：新增 `src/utils/hls.ts`：
- `HlsAttachment.attach(media, url, startAt)` 是唯一的挂载入口。第一次调用时才 `import('hls.js')`，下载失败不缓存。
  支持 MSE 的浏览器走 hls.js，从 `startAt` 起播用的是 hls.js 的 `startPosition` 配置（`dist/hls.d.ts` 的 `StreamControllerConfig`）；否则走原生 HLS。
  两条路径共用同一份缓冲配置与致命错误恢复。
- 代次计数：等待 hls.js 下载期间若又发生 `attach`/`detach`，先发起的那次返回 `false` 并放弃挂载。`playTrack` 收到 `false` 时直接返回。
- `PlayerContext` 不再直接接触 hls.js：恢复进度、`playTrack` 和卸载清理都改走 `HlsAttachment`；恢复路径里 3 份相同的 `loadeddata` seek 收敛为 `seekWhenLoaded`。
- `vite.config.ts` 删除 `hls-vendor` 手动分块，动态导入本身就会独立成块。

行为变化：
- 恢复进度时不再下载恢复点之前的分片。
- 恢复路径获得与 `playTrack` 相同的错误恢复。
- `playTrack` 的 HEAD 探测改在挂载之前做，原生 HLS 路径也会探测；流路由不限 HTTP 方法，HEAD 可用。

**防回归**：`check-conventions.mjs` 新增规则：hls.js 只允许 `import type`，动态导入只能在 `src/utils/hls.ts`。
探针：改动前的 `PlayerContext.tsx`，以及一个含越界动态导入和 `import { type X }` 的文件，共命中 3 处；`import type` 与 `utils/hls.ts` 本身不误报。

| 首屏 JS（gzip） | 批次 19 之前 | 批次 19 | 批次 21 |
|---|---|---|---|
| 主包 `index` | 274.58 kB | 44.43 kB | 44.46 kB |
| `react-vendor` | 45.29 kB | 45.29 kB | 45.29 kB |
| hls.js | （在主包内） | 161.39 kB（同步） | 0（首次播放 HLS 时下载 161.77 kB） |
| 合计 | 约 320 kB | 约 251 kB | 约 90 kB（−72%） |

**验证**（本机，headless Chrome 159 + ffmpeg 生成的真实 AAC HLS 夹具）：
- `make web-check` 退出码 0；`dist/index.html` 只预加载 `react-vendor`。
- 生产构建：清空存储后打开 `/1qfm/login`，只请求 `index` 与 `react-vendor`，登录表单正常渲染。
  批次 20 的"恢复第 7 秒 → 点播放"探针仍然通过（9.43 → 11.43 秒），分片从 `playlist1.ts` 开始拉取。
- vite dev 下直接驱动 `HlsAttachment`，每个场景开一个全新页面，确保 hls.js 尚未下载：

| 场景 | 结果 | 去掉代次检查（变异） |
|---|---|---|
| 从第 5 秒挂载并播放 | 起点 5 秒，1.5 秒后 6.41 秒 | 不变 |
| 连续挂载 A、B | A 返回 `false`，A 零请求，播放 B（30 秒） | A 返回 `true`，多请求一次 A 的播放列表 |
| 挂载 A 后立刻 `detach` | 返回 `false`，元素无音源，零媒体请求 | 返回 `true`，A 在 detach 之后仍被挂上（`readyState=4`） |

这些场景是临时的 CDP 脚本，没有进入仓库的自动化测试；前端目前没有行为测试，登记为 T-WEB-08。
未验证：iOS Safari 的原生 HLS 路径（本机没有该环境）。

## 批次 22：前端浏览器端到端测试进入闸门（2026-12-23）

**问题**（T-WEB-08）：前端只有类型检查和构建，没有任何行为测试。批次 19–21 修的问题（首屏体积、刷新后无法播放、过期挂载）
都是用临时 CDP 脚本验证的，下次回归只能靠人工发现。

**改动**：新增 `web/ui/e2e/`，以 `make web-e2e` 运行，并纳入 `make check` 与 CI 的 web job（CI 额外安装 ffmpeg，使用 ubuntu-latest 预装的 Google Chrome）：
- `harness.mjs`：
  - 用 `--remote-debugging-pipe` 启动 headless Chrome，CDP 消息走 fd 3/4，以 NUL 分隔。这样不依赖 Node 的 `WebSocket`（CI 用 Node 20，没有内置 WebSocket），也不占端口。
  - 每个页面一个独立的浏览器上下文。
  - ffmpeg 生成 AAC HLS 夹具（4 秒分片），由带 CORS 的静态服务提供。
- `run.mjs`：用 vite 的 `build`/`preview` API 产出两份生产构建：
  - 应用本身；
  - 只暴露 `HlsAttachment` 的 `e2e/hls-harness.html`。vite dev 的 `listen` 把 `port: 0` 当成未设置、回退到 5173，所以不用 dev server。
- 浏览器里拦截 `*/api/*`，测试只验证前端自身的行为，不依赖后端。
- `Player` 的播放/暂停按钮加上 `aria-label`（`播放`/`暂停`），作为无障碍标签，也是测试的稳定选择器。

| 测试 | 防的回归 | 变异验证（逐个植入） |
|---|---|---|
| 登录页首屏不下载 hls.js | 批次 21 | `PlayerContext` 静态导入 hls.js → 失败（按脚本内容里的 `hlsManifestParsed` 判断，不看块名） |
| 懒加载路由按需拉取视图代码并渲染 | 批次 19 | 设置页改回静态导入 → 失败 |
| 刷新后恢复进度，点播放从原进度继续 | 批次 20 | `Player` 重新渲染共享 ref 的 `<audio>` → 失败 |
| HlsAttachment：从指定秒数起播 | 批次 21 | — |
| HlsAttachment：下载 hls.js 期间再次挂载，先发起的作废 | 批次 21 | 去掉代次检查 → 失败 |
| HlsAttachment：挂载完成前 detach，挂载作废 | 批次 21 | 去掉代次检查 → 失败 |

第一版断言"登录页没有请求 `hls-*.js` 块"，被静态导入变异绕过：静态导入会把 hls.js 并进主包，块名就不存在了。现已改为检查脚本内容。

**验证**（本机 macOS，Node 24.9，Chrome 159）：`make web-e2e` 退出码 0，6/6 通过，总耗时约 7 秒。
未验证：CI（GitHub Actions 上的 Node 20 + Ubuntu Chrome）尚未实际运行过；harness 只用了 Node 18+ 的 API（`fetch`、私有字段）。

## 批次 23：修复批次 20/21 独立审查发现的问题（2026-12-23）

**问题**（T-WEB-09，只读子代理审查 `fe2c066` 与 `2a26dfb` 得出，均已复现或用变异确认）：
1. **播错歌（批次 21 引入）**：`playTrack` 的 HEAD 探测在 `HlsAttachment` 的代次保护之外。
   先点 A 再点 B，B 的 HEAD 先返回并挂上 B，A 的 HEAD 后到，又领了一个更新的代次，把 B 顶掉。
   结果界面和房主上报的都是 B，实际出声的是 A。
   现实触发：连点下一首；房间模式下 `PlayerContext` 与 `RoomView` 的 `ended` 监听同时调用 `playTrack`。
   改动前后到的 `loadSource` 打在已销毁的实例上，等于什么都不做。
2. **登出后继续出声（批次 20 引入）**：改动前，`Player` 卸载时它渲染的 `<audio>` 被移出文档，浏览器会自动暂停。
   现在播放元素不在 DOM 里，登出（含 401 被动登出）后音乐继续播放，登录页上没有任何控件能停。
3. **已有问题**：
   - `seekWhenLoaded` 的一次性监听在换源后仍然有效：恢复的音源若一直没有触发 `loadeddata`，下一首会被跳到旧进度。
   - 等待 `canplay` 的监听与 10 秒定时器从不清理：被取代的调用会被新歌的 `canplay` 唤醒，或者超时后把新歌的 `isPlaying` 置为 false。
4. **规则漏洞**：`check-conventions` 漏检 `new Audio()`、`createElement('audio'|'video')`、hls.js 子路径导入与 `export … from`；
   并把 `import { type X } from 'hls.js'`（编译后会被删除）误判为值导入。

**改动**：
- `playTrack` 每次调用领一个序号（`playSeqRef`）。HEAD 返回后、挂载后、可播放后、`play()` 之后都检查序号，变了就直接返回；
  `catch` 里也先检查，被取代的调用不改状态、也不抛错。这是调用方层面的"后发起者胜"；`HlsAttachment` 的代次只保证同一元素上挂载与卸下的顺序。
- 登出时作废进行中的 `playTrack` 并暂停（与"登录后加载播放列表"合并在同一个 `currentUser` effect 里）。
- 新增 `src/utils/media.ts`：
  - `seekWhenLoaded` 从 `hls.ts` 移入，只在源未变时跳转；
  - `waitUntilPlayable` 替换 `playTrack` 内联的 Promise，结束时清理监听与定时器，元素已可播放时立即返回。
- `check-conventions.mjs` 重构为 `report(node, message)` 加逐条判定，补齐上述漏检，按"编译后是否仍加载模块"判断导入。
  探针：一个 12 行的反例文件逐行命中；类型导入、转导出类型、`createElement('div')` 和持有者文件都不误报；
  旧规则对批次 11、16 之前的文件仍分别命中 9 处与 4 处。
- e2e 新增 2 个用例，共 8 个：
  - "登出后停止出声"；
  - "连续切歌：前一首迟到的 HEAD 不能把它挂回来"：夹具服务支持 `?delay=`，并像开了 CORS 的后端一样响应预检。
- 播放列表按钮加上 `aria-label`。

| 变异（逐个植入） | 结果 |
|---|---|
| 去掉 HEAD 之后的序号检查 | 竞态用例失败：界面显示 fixture-b，时长 20.04 秒（实际在播 A），与审查描述的场景一致 |
| 登出时不暂停 | 登出用例失败：等不到 `isPlaying=false` |

**发现**（写 e2e 时暴露，未修）：`authInterceptor` 给所有 `fetch` 加 `Authorization` 头，包括第三方源，记为 T-SEC-08；
恢复路径下载 hls.js 失败时播放器无声，记为 T-WEB-10。

**验证**（本机）：`make web-check` 与 `make web-e2e` 退出码均为 0，8/8 通过。

## 批次 24：令牌只发给本站与后端（2026-12-24）

**问题**（T-SEC-08，写批次 23 的 e2e 时暴露）：`authInterceptor` 包装了全局 `fetch`：
1. 只要有第二个参数，就给请求加上 `Authorization: Bearer <JWT>`，不看目标源。目前所有 `fetch` 都打向后端或流地址，
   尚无确认的泄露；但任何新增的外部 `fetch`（上游接口、外部资源）都会把令牌发出去。
   e2e 里夹具服务就是这样收到令牌的，带了 `Authorization` 的跨源请求还会多一次 CORS 预检。
2. 用 `{ ...init.headers, Authorization }` 合并请求头：调用方传入 `Headers` 实例时，展开得到空对象，原有请求头被整个丢掉。
3. 401 时 `window.location.href = '/login'`。应用部署在 vite `base` 为 `/1qfm/` 的子路径下，这个地址在应用之外；
   防重复跳转的判断 `pathname !== '/login'` 在 `/1qfm/login` 上永远成立。

**改动**：
- 只对同源与 `getBackendUrl()` 所在源附加令牌。
- 用 `new Headers(init.headers ?? request.headers)` 合并，调用方自己设置的 `Authorization` 优先（原来是被拦截器覆盖；现有调用方设置的都是同一个令牌）。
- 登录、注册路径改用 `import.meta.env.BASE_URL` 拼接。

**防回归**（e2e，共 10 个用例）：
- harness 新增第二个夹具服务充当第三方源；夹具服务记录请求头，支持 `?status=`。
- 用初始化脚本把 `window.__ENV__.BACKEND_URL` 指向夹具服务，并拦截 `env-config.js`，免得它覆盖回去。

| 用例 | 旧拦截器 | 变异：`carriesToken` 恒为 true |
|---|---|---|
| 令牌只发给本站与后端，调用方的请求头不丢 | 失败（`Headers` 实例里的 `Content-Type` 丢失） | 失败（第三方源收到 `Bearer e2e-token`） |
| 401 跳到带部署前缀的登录页并清除登录态 | 失败（跳到应用之外的 `/login`） | 通过 |

**验证**（本机）：`make web-check` 与 `make web-e2e` 退出码均为 0，10/10 通过。
未验证：生产 nginx 配置不在仓库中，无法确认原来的 `/login` 是否被转发到 `/1qfm/login`；新的跳转地址在两种情况下都正确。

## 批次 25：日志只有一套（2026-12-24）

**问题**（T-LOG-01）：
1. **两套日志并存。** 约 60 处标准库 `log`（`server/playlist_handler.go` 28 处，另有 `storage`、`db`、`config`、`cmd`）与结构化的 `Bt1QFM/logger` 混用。
   前者没有级别和字段、不进日志文件，格式也与其余服务端日志不一致。
   `AddToPlaylistHandler` 每个请求打 8 行逐步跟踪日志，还为了打印原始请求体，先读出整个 body 再重置。
2. **`logger` 在 `InitLogger` 之前静默丢弃一切。** 加载配置期间和 CLI 子命令全程都处于这个阶段，而且此时 `logger.Fatal` 不退出进程，后面的代码照常往下跑。
   这正是 `storage`、`db` 不能直接换成 `logger` 的原因：CLI 用户会看不到连接提示。
3. **GORM 日志级别为 `Info`。** 每条 SQL 连同参数值（用户表的密码哈希、邮箱、聊天内容）都打到 stdout。
4. **CLI 吞掉列举错误。** `storage/minio_mc.go` 的 5 个循环在 MinIO 列举出错时 `continue`，统计数字会静默变少，`DeleteDirectory` 会按不完整的列表删除。
   CLI 子命令用 `log.Fatalf` 退出，会跳过 defer。

**改动**：
- `logger`：包初始化时就建好一个写 stderr、info 级别、人类可读格式的兜底 logger，`InitLogger` 用正式配置替换它，5 个级别函数里的 nil 判断全部删除。
  新增子进程测试：在 `InitLogger` 之前调用，日志出现在 stderr，且 `Fatal` 以非零退出码结束进程。
  该测试在改动前的 logger 上失败（`Fatal` 返回后进程以 0 退出）。
- 标准库 `log` 全部迁移或删除：
  - `server/playlist_handler.go`：错误改为 `logger.Error`/`Warn` 并带 `userId`/`trackId`/`neteaseId` 字段；逐步跟踪日志删除；去掉为打印请求体而做的读取与重置，直接解码。
  - `storage/minio.go`：权限自检保留，7 行表情符号进度日志合并为 3 条结构化日志。
  - `db`：连接与迁移完成记 Info，逐表就绪改为 Debug。
  - `config`：`.env` 不存在记 Info（容器里的常态）；存在却解析失败记 Warn 并带上错误。原来这两种情况共用一条提示，解析失败会被当成"没有文件"吞掉。
    为此批准同层依赖 `config -> logger`，已写入 ADR 0002。
- GORM 日志级别改为 `Warn`（GORM 自己的默认值），只记录错误与慢查询（>200ms）。
- `storage/minio_mc.go` 列举出错时返回错误。
- CLI 子命令改为 `RunE` 返回错误；根命令设置 `SilenceUsage`/`SilenceErrors`，由 `Execute` 统一打印一次并以 1 退出。删除根命令里重复的 "Starting 1QFM server..."。

**防回归**：archtest `TestNoStandardLog` 禁止非测试代码导入标准库 `log`。探针：在 `storage/minio.go` 植入 `log` 导入，规则命中。

**验证**（本机，1 分钟负载 4.2）：
- `make go-check` 退出码 0（含 deadcode 与全部 archtest）。
- 构建出的二进制：
  - `netease`（不带关键词）在 stderr 打印 "请输入要搜索的歌曲名称"，以 1 退出；
  - `minio`（端点不可达）先在 stderr 打印兜底 logger 的两条 Info，再打印一次错误，以 1 退出，不附带用法说明。

未验证：连真实 MySQL 时 GORM `Warn` 级别下的实际输出。

## 批次 26：房主的自动下一首只有一处（2026-12-24）

**问题**（T-WEB-11，批次 20/21 独立审查时指出）：
1. **两路同时切歌。** 房主在听歌模式下一首歌结束时，同一个 `ended` 事件触发两路切歌：
   - `PlayerContext.handleEnded` 调 `handleRoomNext`，它会 `playTrack(下一首)` 并派发 `player-song-change`，`RoomContext` 靠这个事件把切歌同步给房间。
   - `RoomView` 自己的 `ended` 监听也调 `playTrack`。它只剥掉 `netease_` 前缀，对 `local_` 歌曲找不到当前位置，就会跳回第一首，而且不派发同步事件。
   `RoomView.tsx` 里的注释写着"上一首/下一首逻辑已移至 PlayerContext"，这是迁移时漏删的副本。
   目前结果大体正确，有两个原因：子组件的 effect 先注册，`PlayerContext` 那一路后执行；批次 23 又加了后发起者胜的序号机制。
   但 `RoomView` 那一路每次都白白发一次 HEAD 并挂载一次，而且一旦注册顺序变了，就会播错歌、房间不同步。
2. **监听器读到旧的 `playlistSource`。** `PlayerContext` 注册 `ended` 监听的 effect 依赖里没有 `playlistSource`。
   播放途中经 `room-playlist-update` 事件切进房间模式（离开房间页后 `RoomContext` 就走这一路），其他依赖没有变化，
   这首歌结束时 `handleEnded` 读到的仍是 `'personal'`，按个人模式处理。
3. `getCurrentRoomIndex` 用 `.replace()` 去前缀，替换的是任意位置的第一次出现，与 `parseRoomSongId` 的规则不一致。

**改动**：
- 删除 `RoomView` 的 `ended` 监听（及其不再使用的 `roomItemToTrack` 导入），自动下一首只由 `PlayerContext.handleRoomNext` 处理。
- `playlistSource` 加入监听 effect 的依赖。
- `getCurrentRoomIndex` 改用 `parseRoomSongId`。

**防回归**（e2e，共 11 个用例）：
- 夹具新增与后端 `model.StreamKey` 相同路径的 `streams/1`（3 秒）与 `streams/netease/2`。
- 应用构建的 preview 把 `/streams` 代理到夹具服务，与生产环境 nginx → 后端同构，应用里的相对流地址因此可以真实播放。
- 新用例"房间模式：房主的歌结束后切到房间歌单的下一首，只切一次"：
  1. 先从个人播放列表播放本地歌曲 1；
  2. 播放途中派发 `room-playlist-update`（`[local_1, netease_2]`，房主、听歌模式）；
  3. 断言歌曲结束后在播 `room-netease`（30 秒），`player-song-change` 只派发一次且 `songId` 为 `2`，下一首的 HEAD 只发了一次。

| 变异 | 结果 |
|---|---|
| 从依赖中去掉 `playlistSource` | 失败：歌曲结束后停在 room-local，`isPlaying=false` |

**验证**（本机）：`make web-check` 与 `make web-e2e` 退出码均为 0，11/11 通过。
未验证：`RoomView` 挂载时（需要后端 WebSocket）的房间同步。删除副本这一步靠代码阅读确认：`RoomView` 进入听歌模式时调用的 `enterRoomMode` 与 `setRoomPlaylistForAutoPlay` 会把 `playlistSource` 置为 `'room'`、写入房主权限，`PlayerContext` 那一路的触发条件因此覆盖了被删副本的条件（房主且听歌模式）。

## 批次 27：流路径解析是外部输入进入存储层的唯一关口（2026-12-24）

**问题**（T-SEC-09）：
1. **解析器过宽。** `model.ParseStreamPath` 只用 `>=` 判断段数，不校验名字。
   - `/streams/a/b/c` 被当成 `a/b`，多余的段被悄悄丢掉。
   - `..`、`.env` 原样作为流 ID 或文件名返回。
   - 两者随后被拼进 `filepath.Join(StaticDir, "temp", "streams", id)/file` 与 MinIO 对象键。
2. **安全性只靠路由层。** 把 handler 直接挂到 `httptest.Server`（不经 mux）时，`GET /streams/../secret.txt` 返回 200 和 `<StaticDir>/temp/secret.txt` 的内容。
   - 生产环境的 `mux.NewRouter()` 默认清理路径，`..`、`%2e%2e`、`..%2f`、`.%2e` 四种写法都被 301 到 `/secret.txt`（用临时探针测试确认）。
   - 因此当前不可利用。但只要有人加上 `SkipClean`/`UseEncodedPath`，或把 handler 挂到别处，就会变成任意文件读取。
3. **流接口没有 HTTP 层测试。** 前端 hls.js 与 `playTrack` 的 HEAD 探测依赖它的状态码、Content-Type 与缓存头，但这些都没有测试固定。
4. **两个写回函数各写一遍响应头。** `writeStreamResponse(noCache bool)`：调用方传入的永远是 `false`，参数名表达的是反义。`writeM3U8Response`：忽略 `w.Write` 的错误。

**改动**：
- `ParseStreamPath`：
  - 段数必须精确（`netease/<id>/<file>` 或 `<id>/<file>`），前缀必须是 `/streams/`（`strings.CutPrefix`）。
  - ID 与文件名必须匹配 `^[A-Za-z0-9_-][A-Za-z0-9_.-]*$`：不含分隔符，不以 `.` 开头。
  - 现有流 ID（数字）与文件名（`playlist.m3u8`、`segment_000.ts`）都满足。
- 两个写回函数合并为包级函数 `writeStream(w, data, contentType, immutable)`；渐进式播放列表由 `writeProgressivePlaylist` 写回，它只决定 `immutable = !IsProcessing()`。写入错误统一记日志。

**确认没有引入缓存问题**：存储层读到的播放列表（转码途中 `serveStored` 也会读临时目录）会被标成可缓存一年。
用本机 ffmpeg 以 `-re` 放慢转码，带上与生产相同的 `-hls_playlist_type vod` 参数：第 10 秒已有 2 个分片、还没有 `playlist.m3u8`；结束后才写出带 `#EXT-X-ENDLIST` 的完整列表。
所以存储层不会读到未写完的播放列表，长期缓存是安全的。

**防回归**：
- `model/stream_test.go`：`TestParseStreamPathRejectsMalformedPaths`，12 个畸形路径。旧解析器在其中 11 个上失败，前缀错误那一个旧实现也能拒绝。
- `server/stream_handler_test.go`：真实 ffmpeg，不初始化 MinIO，Redis 指向不可达地址，共 5 个用例：
  - 路径穿越返回 400 且不泄露文件；
  - 已完成的播放列表与分片带正确的 Content-Type、`Access-Control-Allow-Origin: *`、`Cache-Control: public, max-age=31536000`；
  - 本地流不存在时返回 404，且不向网易云要播放地址；
  - 网易云流按需处理：3 个并发请求只下载一次上游，都拿到包含 `segment_000.ts` 的播放列表，分片以 TS 同步字节 `0x47` 开头；
  - 上游不可用时 5 秒内返回 404，不会等满 30 秒。

| 变异 | 结果 |
|---|---|
| `model/stream.go` 换回旧解析器 | 失败：`GET /streams/../secret.txt = 200 "do-not-serve"` |
| `ServeHTTP` 直接命中的文件改为 `immutable=false` | 失败：两种文件的 `Cache-Control` 均为 `no-cache, no-store, must-revalidate` |

**验证**（本机，1 分钟负载约 10.8）：`make go-check` 退出码 0（gofmt、build、vet、`go test -race`、deadcode、archtest）。
未验证：MinIO 与 Redis 命中路径（测试环境没有这两个服务），生产 nginx 在后端之前是否另做路径规范化（配置不在仓库中）。

## 批次 28：房间听歌模式只有一个状态（2026-12-24）

**问题**（T-WEB-12）：
1. **一份状态，三条写入通道，两个标志。**
   - 写入通道：
     - RoomView 调 `enterRoomMode`/`exitRoomMode`；
     - RoomView 的 effect 里调 `setRoomPlaylistForAutoPlay`；
     - RoomContext 派发 `room-playlist-update`，由 PlayerContext 的监听器处理，处理逻辑与 `setRoomPlaylistForAutoPlay` 逐行相同。
   - 三路都写 `playlistSource`，只有第一路写 `isInRoomMode`。
   - 标为"新 API"的 `activateRoomPlaylist`/`deactivateRoomPlaylist`/`updateRoomPlaylist` 没有任何调用方；`roomPlaylistRef`/`isRoomOwnerRef`/`isRoomListenModeRef`/`canControlRef` 只写不读。
2. **两个标志不一致导致的错误。**
   - 重新加入一个我仍在听歌模式的房间（如刷新后从"我的房间"进入）时，走事件那一路，只置 `playlistSource='room'`。之后点离开，RoomView 判断 `isInRoomMode` 为 false，不调 `exitRoomMode`，离开房间后上一首/下一首仍按旧房间歌单走。
   - 事件那一路退出时只翻转来源、不恢复也不清理快照，过期的快照会在下一次退出时被恢复。
3. **乐观切换被撤回。** RoomView 同步 effect 的依赖里有 `setRoomPlaylistForAutoPlay`，它的身份随 `playlistSource` 与播放器状态变化。所以 `handleSwitchMode` 乐观切换后，这个 effect 立刻带着服务端尚未确认的旧模式重跑，把切换撤回；等确认到达，再改回来。

**改动**：
- **状态只有一个**：`personalSnapshotRef` 非空即处于听歌模式。上一首/下一首与 `ended` 监听都读这个 ref，`ended` 监听 effect 不再依赖模式，批次 26 那类闭包过期问题从结构上消失。
- **入口只有两类**：
  - RoomView 在用户操作时调用 `enterRoomMode`/`exitRoomMode`，不等服务端确认，两者都可重复调用；
  - RoomContext 事件带来服务端确认的模式，**只在确认模式变化时**进入或退出（边沿触发），乐观切换期间的歌单与权限更新不会撤回切换。
  - 删除 `setRoomPlaylistForAutoPlay`、RoomView 的同步 effect 与三处多余调用（房间歌单与权限一直由事件同步，与模式无关）；RoomView 的 `exitRoomMode` 改为无条件调用。
- **不在房间时也派发事件**（空歌单、`isListenMode=false`）：在别的页面时房间消失，也会退出听歌模式。事件内容的类型 `RoomPlaylistUpdate` 定义在 `types`，由派发方和接收方共用。
- `handleRoomNext`/`handleRoomPrevious` 合并为 `handleRoomStep(±1)`，序号换算与原来逐一等价（当前为 -1、0、中间、末尾四种情况）。
- 删除未使用的 `PlaylistSource` 类型；播放器条的上一首/下一首补上 `aria-label`。

**独立审查发现的回归，已修复**：
- 第一版的事件监听 effect 依赖 `exitRoomMode`，`exitRoomMode` 又依赖没有 memo 的 `addToast`，每弹一次 toast 监听器就重新注册一次。
- React 提交时先跑完所有 cleanup，再按"子先于父"执行 effect。RoomProvider 是子组件，它在同一次提交里派发的事件正好落在监听器的空窗期，直接丢失。拖拽排序、手动切换模式后的确认事件都会因此丢掉。
- 审查者在真实 Chrome + React 18.3.1 上复现了这个问题。
- 修复：
  - 监听器只在挂载时注册一次，处理函数经 ref 读取最新值；
  - `ToastContext` 的 `addToast`/`removeToast` 改用 `useCallback`，身份稳定，所有把 `addToast` 放进依赖的 effect 不再随 toast 重跑。
- 修复后由审查者用同一套复现再验证一遍：esbuild 打包，在无头 Chrome 里运行，用真实的 `AuthProvider`/`ToastProvider`/`PlayerProvider`，子组件按 `RoomContext` 的写法派发。

| 场景 | 修复后 | 只回滚 Toast 的 memo | 对照：依赖改回修复前 |
|---|---|---|---|
| 同步批次（更新 + toast） | 收到 | 收到 | 丢失 |
| await 后弹 toast | 收到 | 收到 | 丢失 |
| await 后切到聊天 + toast | 收到 | 收到 | 丢失 |

  挂载那一次派发总会丢（监听器还没注册）。那时 RoomContext 的 `currentRoom` 一定是 null，派发的是空更新，和 `confirmedListenModeRef` 的初值一致，所以没有影响。

**防回归**（e2e，共 12 个用例）：
- 两个房间用例共用 `openPlayingLocalTrack`/`dispatchRoomUpdate`/`ROOM_PLAYLIST`；
- `backendLog` 改为只看本用例开始之后的请求（之前依赖用例顺序）；
- 新增 20 秒的本地夹具 `streams/3`；
- 新用例"房间消失后退出听歌模式，暂停并按个人播放列表切歌"：
  1. 进入听歌模式后，只有歌单变化不打断播放；
  2. 收到"不在房间"后立即暂停（20 秒的歌离放完还早），并恢复个人列表；
  3. 点下一首按个人列表切歌，不派发房间切歌事件，也不请求房间歌单里的歌。

| 变异 | 结果 |
|---|---|
| 事件里 `isListenMode=false` 时不退出 | 失败：`暂停并恢复个人播放状态` 等待超时 |
| `handleRoomStep` 不派发切歌事件 | 失败：批次 26 用例 `应只派发一次切歌事件（songId 2），实际：[]` |

第一版新用例在"不退出"变异下仍然通过：退出事件同时把 `isOwner` 置为 false，歌曲放完后无论在不在房间模式都会走个人列表的处理，所以那一版用例分不出两种状态。现在改用"立即暂停"和"下一首"来区分。

**验证**（本机）：`make web-check` 与 `make web-e2e` 退出码均为 0，12/12 通过。
**未验证**：
- RoomView 挂载时（需要后端 WebSocket）的乐观切换与确认流程；
- 边沿触发相对于电平触发的差别（把边沿判断改成电平判断的变异不会被现有用例发现，差别只出现在乐观切换后、确认到达前的窗口里）。

## 批次 29：预热由房主上报驱动，预热真正的下一首（2026-12-24）

**问题**（T-PERF-04）：`audio.PreheatService` 起一个协程，每 5 秒做两件事。
1. **用户这一路空转。** `SCAN user:playback:*` 后逐个读取用户播放状态，但这些键从来没有人写过：
   - 写入链 `UpdateUserPlaybackPosition`/`UpdateUserPlaybackIndex` → `SetUserPlaybackState` 从引入（`d92f80e`）起就没有调用方，批次 6 按不可达函数删掉了；
   - 因此每 5 秒的 SCAN 永远扫不到东西。
2. **房间这一路预热错歌。** `SCAN room:*:playback` 后读取每个房间的播放状态与歌单，按 `CurrentIndex` 找当前歌曲、预热 `CurrentIndex+1`。
   - 但房主上报（`master_report`）与切歌（`song_change`）写入的 `CurrentIndex` 恒为 0，歌曲只记在 `CurrentSong` 里。
   - 结果：只要房主播放的任意一首进度超过"歌单第一首时长 − 30 秒"，被预热的总是歌单第二首；真正的下一首只有在当前正好是第一首时才会被预热。
   - 另外，最后一首不预热，而前端会循环回第一首。
3. 房间播放状态只由房主的上报更新（RoomView 挂载时播放中每 5 秒一次），轮询读到的进度本来就是上报的快照。轮询并不比"收到上报时检查"多覆盖任何情况，只是多了一个协程和每 5 秒两次全键空间 SCAN。

**改动**：
- 删除 `core/audio/preheat_service.go`（305 行，连同测试）与 `cache` 里用户播放状态的读取函数（`UserPlaybackState`、`GetUserPlaybackState`、`GetUserNextSong`、`GetUserCurrentSongProgress`、`GetActiveUserPlaybacks` 等）。
- 新增 `core/room/preheat.go`，预热由 `handleMasterReport` 在广播之后触发：
  - 当前歌快放完（剩余不足 30 秒或已播放 80%，时长来自上报本身）时，才读一次房间歌单；
  - 用与前端 `PlayerContext.handleRoomStep` 相同的规则找下一首：按上报的歌曲 ID 匹配、首尾循环、找不到时取第一首；
  - 网易云歌曲交给 `StreamPreparer.StartNetease`（由 `*audio.StreamProcessor` 实现，在 `server.go` 注入 `NewRoomManager`），本地歌曲跳过；
  - 同一首歌 30 分钟内只预热一次（过期条目在插入时清理），不再需要定时清理协程；正被点播处理时不计为已预热。
- `parseRoomSongID` 与前端 `parseRoomSongId` 规则相同，取代原来的 `neteaseSongID`（其中处理用户歌单 `NeteaseID`/`TrackID` 的分支随用户这一路一起删除）。
- `server.go` 不再启动和停止预热服务。

**独立审查**：确认 (a) 用户这一路的键从来没有写入方（对 `git log --all -S` 逐个搜索）；(b) 旧的房间这一路按 `CurrentIndex=0` 取当前歌，而且歌单条目的时长单位不统一（`Collections` 与聊天搜索存毫秒、`RoomPlaylist` 存秒），存毫秒的条目永远触发不了预热；新实现的单位换算、选歌规则与前端一致，同步调用只在快放完时让房主自己的消息循环多读一次 Redis。审查发现、已在本批修复：
- 当前歌还在渐进式转码时，播放列表只列出已完成的分片，浏览器报的时长偏短，第一次上报就会被判为"快放完"，于是提前预热下一首，与当前歌的转码同时进行。改为当前歌仍在处理时不判断（`shouldPreheat`，`StreamPreparer` 增加 `IsProcessing`）。
- 歌单的 SongID 由客户端提交，会被拼进临时目录路径，而且没有经过 `ParseStreamPath` 那道校验（改动前就是这样）。预热只接受纯数字的网易云 ID。
- `architecture.md` 与 `FIRST_PRINCIPLES.md` 中关于预热服务的描述同步更新。

改动前就有、记入任务池（T-ROOM-02）：删歌后 position 不压缩，删后再加会出现同分，Redis 同分时按成员 JSON 的字典序排，前端按追加顺序排，两边对"下一首"的判断可能不一致。

**防回归**（`core/room/preheat_test.go`，`StreamProcessor` 用真实实现，记录它请求的上游地址）：
- `TestNextRoomSongMatchesFrontendRule`：带前缀与不带前缀的 ID、末尾循环、不在歌单里、空歌单；
- `TestNearEnd`；
- `TestPreheatStartsEachNeteaseSongOnce`：本地歌曲与非数字 ID 不预热；点播占用期间预热被拒绝且不计数，点播结束后能再预热；预热过的不再发起；
- `TestShouldPreheatWaitsForCurrentSongTranscode`：当前歌转码中、暂停、离结束还远时都不预热。

| 变异 | 结果 |
|---|---|
| 处理中被拒绝时不撤销记录 | 失败：`没有为 186016 请求上游地址` |
| 去掉去重 | 失败：`同一首歌被重复预热: 186016` |
| 去掉"当前歌转码中不判断" | 失败：`当前歌转码中不应预热` |
| ID 校验退回为非空 | 失败：`本地歌曲与非数字 ID 不应预热: "../../secret"` |

**验证**（本机）：`make go-check` 退出码 0。
**未验证**：`handleMasterReport` → `preheatNext` 读 Redis 房间歌单这一段胶水代码（本机没有 Redis，房间 WebSocket 也没有端到端测试），靠代码阅读确认。

## 批次 30：能否播放只由 playTrack 判断（2026-12-24）

**问题**（T-WEB-17）：
1. **四个组件在 `playTrack` 之外又各探测一遍流地址。**

| 位置 | 探测 | 结果用途 |
|---|---|---|
| `Collections.handlePlaySong` | HEAD，最多 21 次、间隔 50 ms，状态必须是 200 | 通过后才调 `playTrack`，`playTrack` 再 HEAD 一次 |
| `BotView.handlePlay` | GET（带 `cache: 'no-cache'`），最多 31 次、间隔 50 ms，检查 `#EXTM3U` | 通过后才调 `playTrack` |
| `SongCard.handlePlay` | `playTrack` 之后再 GET 一次 | 只打日志 |
| `TrackListItem.handlePlay` | `playTrack` 之后再 GET 一次 | 只打日志 |

   后端对网易云播放列表的请求会按需下载、转码并等待（`handleNeteaseReprocess` 最多 30 s），返回 404 就是真的失败。50 ms 间隔的重试不会等到任何东西，每次重试还会让后端再触发一次上游处理。一首有版权限制的歌，在 `Collections` 点一次播放就会请求上游 22 次。
2. **`playTrack` 的失败无人接住。** 它在失败时重新抛错，接口类型却写成 `(track: Track) => void`，所有调用方都不 await（逐个检查了 HEAD 中的调用方）。失败变成未处理的 Promise 拒绝，用户看不到任何提示，只有 `Collections`/`BotView` 靠自己的探测给出提示。
3. `Collections` 里 NeteaseSong → Track 的转换写了三份；`utils/retry.ts` 的 `retryWithExponentialBackoff` 没有调用方。

**改动**：
- `playTrack(track): Promise<boolean>`：播放起来返回 true；被之后的切歌取代或无法播放时返回 false，不抛错。无法播放时打日志、置 `isPlaying=false`，并提示"无法播放《标题》"。被取代的调用不提示（批次 23 的序号机制）。
- 四处探测删除：
  - `Collections`/`BotView` 改为 `await playTrack(...)`，只负责按钮的加载状态与聊天消息；
  - `BotView` 的流地址语义不变（仍用带 `backendUrl` 的 `url`）。
- `Collections` 统一用 `convertSongToTrack`（移到 `handlePlaySong` 之前定义，避免依赖数组在初始化前引用）。
- 删除 `retryWithExponentialBackoff`。`retryWithDelay` 仍被 `BotView` 添加到播放列表的请求使用。

**防回归**（e2e，共 13 个用例）：
- 拆出 `openPlaylistAndClickFirst`（打开曲库页、展开播放列表、点第一首），`openPlayingLocalTrack` 在它之上等待开始播放。
- 新用例"流不存在的歌：提示无法播放，不留下未处理的异常"：本地歌曲 404 的流不存在，点它之后：
  - 出现"无法播放《missing-track》"；
  - `isPlaying` 为 false；
  - 流地址只被探测一次；
  - 页面没有异常。

| 变异 | 结果 |
|---|---|
| 换回改动前的 `playTrack`（失败时抛错、不提示） | 失败：`弹出无法播放的提示` 等待超时 |
| 保留提示但仍抛错 | 失败：`页面异常：Error: 播放失败` |

**验证**（本机）：`make web-check` 退出码 0，`make web-e2e` 13/13 通过。
**未验证**：`Collections`/`BotView` 的点播需要网易云 API（e2e 屏蔽了 `/api/*`），这两处靠类型检查与代码阅读确认。

## 批次 31：删除前端无人使用的房间播放控制（2026-12-24）

**问题**（T-ROOM-01，批次 29 审查时确认）：
- RoomContext 导出的 `play`/`pause`/`seek`/`nextSong`/`prevSong` 没有任何组件调用。它们发送 WS `play`/`pause`/`seek`/`next`/`prev`。
- 房间播放实际走两条路：房主上报 `master_report`、有权限的用户切歌 `song_change`。
- `playbackState` 有两处写入，没有任何读取方（唯一的读取方是上面的 `play`/`pause`）：
  - WS `sync`/`playback` 消息；
  - 加入房间时额外请求的 `GET /api/rooms/{id}/playback`。
- 每条 `playback` 消息都会 `setPlaybackState`，让整个 RoomProvider 子树重渲染一次。

**改动**：
- 删除前端的这 5 个函数、`playbackState`（含 `sync`/`playback` 消息分支与离开、解散时的重置）、加入房间时那次请求，以及只被它们使用的 `RoomPlaybackState` 类型。
- 消息类型的联合类型 `RoomWSMessageType` 保持不变，后端的 WS 处理与 HTTP 端点也保持不变：它们属于对外协议。当前前端已不再触发后端 `RoomManager.UpdatePlayback` 这条路径。

**验证**（本机）：`make web-check` 退出码 0（类型检查证明没有残留引用），`make web-e2e` 13/13 通过。只删不加，没有新增测试。

## 批次 32：切换模式失败时撤销（2026-12-24）

**问题**（T-WEB-15，批次 28 审查时指出，改动前就存在）：`RoomContext.switchMode` 吞掉请求错误，什么也不返回。RoomView 在调用它之前已经乐观地切换了播放器，之后无论成败都弹"已切换"。
- chat→listen 失败：播放器停在房间模式，房主的自动下一首继续广播切歌，服务端却认为他在聊天模式。
- listen→chat 失败：个人播放状态已恢复，但 `myMember.mode` 仍是 listen，`master_sync` 继续把房间歌曲播进个人播放器。

"先切播放器、再通知服务端"在 RoomView 里写了三遍：房主进房自动切换、用户手动切换、房主退出听歌后听众跟随切换。

**改动**：
- `switchMode(mode): Promise<boolean>`：请求非 2xx 或网络错误时返回 false，成功后才更新 `myMember` 并发送 `mode_sync`（与原来相同）。
- RoomView 新增 `changeMode`，是"切换播放器 + 通知服务端"唯一的写法：
  - 先调 `enterRoomMode`/`exitRoomMode`（不等确认，切换后立即点下一首也按新模式走）；
  - 请求失败时做反向操作撤销，并提示"切换模式失败，请重试"。
  - 三处调用都改用它，原来的成功提示只在成功后弹出。
- 撤销后服务端模式没有变化，不会有确认事件，PlayerContext 的边沿触发状态（批次 28）也保持不变，两边一致。

**验证**（本机）：`make web-check` 退出码 0，`make web-e2e` 13/13 通过。
**未验证**：RoomView 需要后端 WebSocket 与房间接口，e2e 覆盖不到。失败分支靠类型检查与代码阅读确认。

## 批次 33：听歌模式下播放器条的上一首/下一首按切歌权限启用（2026-12-24）

**问题**（T-WEB-13，批次 28 记录）：播放器条的上一首/下一首以 `playerState.playlist.length < 2` 判断是否禁用，`enterRoomMode` 却会清空播放器列表。房主与有切歌权限的成员在听歌模式下按钮一直是灰的，`handleRoomStep` 已经写好却点不到；只有房主的自动下一首能切歌。

**改动**：
- PlayerContext 导出 `canSkip`，按钮的启用条件只在这里定义一次：
  - 个人模式：播放器列表至少两首（与原来相同）；
  - 听歌模式：房主或 `canControl`，且房间歌单非空（与 `handleRoomStep` 的前提一致）。
- 房间歌单与权限仍放在 `roomDataRef`（事件回调读取，不触发渲染）。新增一个 `roomSkip` 状态保存其中唯一需要渲染的结论，个人模式为 `null`。进入、退出听歌模式与每次房间更新后都调用 `refreshRoomSkip` 重新计算。
- `handleRoomPlaylistUpdate` 去掉提前返回：模式未变化时也要刷新 `canSkip`，例如房主转让、权限变更、歌单从空变为非空。
- 播放器列表仍不显示房间歌单，房间页已经显示，这次不改。

**测试**（e2e，真实 Chrome + vite preview）：
- 批次 26 的房间用例：个人列表只有一首时下一首不可用；收到房主身份的房间更新后变为可用。
- 房间消失用例：第二次更新改为非房主、无切歌权限，断言下一首不可用。
- 变异：Player 换回 `playlist.length < 2`，或房间更新后不调用 `refreshRoomSkip`，两次都是 2/13 失败（“房主在听歌模式下可以切歌”“没有切歌权限时下一首不可用”）；还原后 `cmp` 一致。

**验证**（本机）：`make web-check` 退出码 0，`make web-e2e` 13/13 通过。
**未验证**：真实 WebSocket 下的权限变更（房主转让、`canControl` 授予或收回）只经过 `RoomPlaylistUpdate` 事件这一入口，e2e 直接派发该事件，未经过 RoomContext。

## 批次 34：网易云客户端与接口分层，全进程只用一个客户端（2026-12-24）

**问题**（T-NET-01）：
- `core/netease` 同时是网易云代理的客户端和 `/api/netease/*` 的 HTTP handler。7 个 handler 写在 core 里，其中 4 个绕过客户端的方法：
  - `HandleSongDetail` 自己发请求，并定义了一个与 `model.NeteaseSong` 完全相同的临时结构体；
  - 收藏类的 3 个 handler 直接调 `h.client.HTTPClient.Get` 拼 URL。
- 进程里有 5 个 `netease.Client`：`server.go`、`NeteaseHandler`、`RoomManager`、`NeteasePlugin` 各建一个，`cmd` 再建一个。
  - 地址分别取自配置或 `os.Getenv`，`NeteasePlugin` 还取了两次；
  - cookie 在每次请求时读环境变量，未设置时每次请求都打一条警告。
- 只有一部分请求带站点账号的 cookie，而且这条区分只是因为写法不同才存在：
  - 收藏类查询（`/user/playlist`、`/get/userids`、`/playlist/detail`、`/playlist/track/all`）与歌词用 `HTTPClient.Get`，不带 cookie；
  - 其余请求经 `createRequest`，带 cookie。

  这条区分是必要的：收藏类接口的 uid 或歌单 id 由任意访客填写。代理会把请求里的 cookie 转发给网易云，带上站点账号的 cookie，任何人都能看到这个账号的私密歌单。可是代码里没有任何地方写明这一点，下一个把它们"统一成 `createRequest`"的人就会造成泄露。

**改动**：
- `core/netease` 只剩客户端：
  - 字段全部不导出，与代理通信只能经由 `Client.getJSON(access, path, query, out)`；
  - `access` 有三个值：`asAccount`、`asPCAccount`（取播放地址时加 `os=pc`）、`anonymous`，原来每条请求带什么请求头、哪些带 cookie 都原样保留；
  - 业务 `code` 仍由各方法自己检查（收藏类接口要把代理的响应原样转给前端）；
  - 新增 `UserPlaylists`、`UserIDs`、`GetPlaylist` 三个方法与 `ErrSongNotFound`。`GetPlaylist` 的两次上游请求并发进行；
  - 删除 `SetBaseURL`、`createRequest`、注释掉的 `HandleError`、`parseLimit`，以及 handler 里没有用到的 `config` 字段。
- `NewClient(baseURL, cookie)`：`config` 新增 `NeteaseCookie`，取自 `NETEASE_COOKIE`。
  - `server.go` 建唯一实例，注入流处理器、接口、`NewNeteasePlugin(client)`、`NewMusicAgent(cfg, plugin)`、`NewRoomManager(..., client)`；
  - `NewChatHandler` 改为接收建好的 `*agent.MusicAgent`；
  - `cmd netease` 改用 `config.Load()`，与其他子命令一致，`.env` 里的地址和 cookie 也随之生效。
- `server/netease_handler.go`：7 个 handler 改为未导出方法，响应统一用 `writeJSON`；收藏类接口共用 `writeNeteaseData`。
- archtest：
  - `TestConfigLoadedOnlyAtEntryPoints` 推广为 `TestEntryPointOnlyConstructors`，按 `entryPointOnly` 表检查，现在登记了 `config.Load` 与 `netease.NewClient`；
  - 新增 `TestCoreDoesNotServeHTTP`：`core/*` 不出现 `http.ResponseWriter`、`Handler`、`HandlerFunc`、`ServeMux`；
  - 两条规则共用 `packageRefs`，按导入路径而不是源码里的包名识别引用：别名导入、包内不带包名的调用、取函数值都能识别。审查指出旧写法这三种情况都能绕过，旧规则还会把名为 `config` 的变量误判；
  - 顺带把放错位置的 `TestNoStringContextKeys` 注释移回原处；
  - ADR 0002 新增"层内职责"一节。

**对外契约**：各接口的状态码、JSON 结构与字段名不变。有意的变化如下：
- 去掉 handler 里各自设置的 `Access-Control-Allow-Origin: *`，全局 CORS 中间件本来就会设置；
- 歌词接口参数错误的响应从 `text/plain` 改为 `application/json`，内容相同；
- 歌单详情的歌曲不再附加恒为 `false` 的 `processing` 字段（前端不读）；
- 收藏类接口把代理的 JSON 原样转发，不再解码成 map 再编码：键的顺序跟随代理，大整数不再经过 float64；
- `song/detail` 的 `ids` 改为经 URL 编码后转发，原来是解码后原样拼进 URL（可以借 `&` 注入额外参数）；
- 取播放地址与歌词不再单独检查 HTTP 状态码，和其他接口一样以响应体里的 `code` 为准。代理把 `code` 映射为 HTTP 状态，两者不一致的组合实际上碰不到。

**测试**（`server/netease_handler_test.go`，httptest 实现的上游）：
- 原有的动态封面并发测试随 handler 一起迁移；
- `TestNeteaseRequestsUseTheRightIdentity`：调用每个接口与 `GetSongURL`，检查各路径收到的 Cookie；
- `TestPlaylistDetailReturnsAllTracks` / `TestPlaylistDetailFailsWithoutPlaylistInfo`；
- `TestUserQueriesForwardTheUpstreamBody`；
- `TestSongDetailContract`：找到、找不到（200 且 `success: false`）、上游不可达（500）三种情况；
- `TestLyricFailureKeepsTheLyricShape`；
- `TestPlaylistDetailToleratesOddTrackShapes`：歌曲列表不是数组时按空歌单返回，与原来一致。

**变异**（11 个，全部被抓住，还原后 `diff -r` 一致）：
- 用户歌单带 cookie；
- 歌单详情保留部分歌曲；
- 在 `core/room` 里新建客户端；
- 在 core 里写 handler；
- 找不到歌曲返回 500；
- 取播放地址不带 `os=pc`；
- 审查给出的 4 种绕过：别名导入、包内默认客户端、取函数值、`nethttp` 别名下的 handler；
- 歌曲列表重新按严格形状解析。

**独立审查**：
- 审查方法：把 HEAD 与工作树各复制一份，用同一个 httptest 上游跑 38 个场景，逐个比较状态码、Content-Type、响应体，以及上游收到的 Cookie、User-Agent、query。
- 结论：没有会影响生产的回归。9 个上游路径的身份与原来一致，前端读到的字段全部仍在，`-race` 下没有数据竞争。
- 指出的问题：
  - 歌单详情对上游形状变严，已修；
  - 上面那条 HTTP 状态码的变化，已记录；
  - archtest 可以被绕过，已修；
  - 一个改动前就存在的前端问题，记为 T-WEB-19。
- 审查还发现旧代码在 `/playlist/track/all` 的歌曲里出现 `null` 时会因类型断言 panic，现在原样转发。

**验证**（本机 macOS）：`make go-check` 退出码 0。
**未验证**：真实的 NeteaseCloudMusicApi 代理与网易云账号。cookie 的转发行为依据代理的已知实现，测试里由 httptest 上游代替。

## 批次 35：歌词页只从 PlayerContext 取播放进度（2026-12-24）

**问题**（T-PERF-06）：歌词页与播放器在同一个页面、同一个 PlayerProvider 下，`LyricView` 也已经用 `usePlayer()` 拿到了 `playerState`。可它另外把 localStorage 当作同步通道：
- 每 100 ms 读取并解析一次 `playerState`；
- 每 2 s 再完整读取一次；
- 监听 `storage` 事件（只有其他标签页写入时才会触发）；
- 高亮、元数据、封面、播放状态都优先取这份读回来的副本，读不到才用 `playerState`。

为了喂这个轮询，PlayerContext 在播放时每 100 ms 做一次"读取、解析、合并进度、序列化、写回"，序列化的是整个播放器状态，包括整张歌单。而每次 timeupdate 引起的状态变化本来就经 50 ms 防抖保存，进度早已在里面。

**改动**：
- `LyricView`：
  - 正在播放的歌曲 ID、`isCurrentSong`、进度、封面、播放状态都直接由 `playerState` 推导；
  - 删除 `localPlayerState`、`currentTime` 等 4 个状态、`loadPlayerStateFromStorage`、两个定时器与 `storage` 监听，以及元数据里的调试日志；
  - 当前行加 `aria-current="true"`。
- PlayerContext：删除每 100 ms 一次的读改写，保存只剩"状态变化后防抖 50 ms"这一处。刷新后恢复的进度精度不变，仍取决于 timeupdate 的间隔。
- e2e harness：
  - `blockedUrls` 与新增的 `responses` 都改由 CDP Fetch 域实现。`Network.setBlockedURLs` 会在 Fetch 之前拦下请求，替身就无从应答；
  - 替身响应带与后端相同的 CORS 头：应用与后端不同源，带令牌的请求要先过预检。
- `openResumedPlayer` 保存的时长从 20 改为 0：原来"等时长大于 19"一开始就成立，等待形同虚设；现在要等恢复路径跳到第 7 秒触发 timeupdate、写回真实时长。

**有意的行为变化**：在另一个标签页打开歌词页，不再跟随第一个标签页的进度。这个路径没有入口（站内都用 `navigate` 进入歌词页），两个标签页的 PlayerProvider 还会互相覆盖同一个 `playerState`；同一页面内的行为不变。正在播放的歌曲变化后，自动切换歌词从至多 2 s 后变为立即。

**测试**："歌词页按播放器的进度高亮，播放时不轮询 localStorage"。
- 做法：
  - 用替身应答 `/api/netease/lyric/new`；
  - 从第 1 秒恢复，点播放，等第三行（第 4 秒）获得 `aria-current`；
  - 统计这段时间里 `playerState` 的读写次数与 timeupdate 次数。
- 断言：读取 0 次；写入不超过 timeupdate 次数加 2。
- 实测：timeupdate 约 10 次/秒，写入与之相等。
- 变异（3 个，全部被抓住，还原后 `cmp` 一致）：
  - 歌词页恢复 100 ms 轮询：读取 29 次；
  - 播放器恢复 100 ms 读改写：读取 28 次；
  - 高亮不看进度：第三行等待超时。

**验证**（本机 macOS，负载 4.9–6.8）：`make web-check` 退出码 0，`make web-e2e` 14/14 通过。

**新记录**：
- T-PERF-07：进度随 timeupdate 保存，约 10 次/秒序列化整张歌单。
- T-PERF-08：timeupdate 让整个 PlayerProvider 子树约 10 次/秒重渲染。
- T-WEB-20：播放地址由两条路径各自推导，`Track` 有两个流地址字段。
- T-WEB-21：歌词页打开时歌词与详情各请求两次。

## 批次 36：房主上报不再随每次 timeupdate 发出（2026-12-24）

**问题**（T-ROOM-03，排查 T-PERF-08 时发现）：房主在听歌模式下的上报 effect 依赖 `buildSyncData`，而 `buildSyncData` 依赖 `playerState.currentTime`。
- 每次 timeupdate，`buildSyncData` 都换成新函数，effect 随之卸载、重新挂载；
- 挂载时会"立即上报一次"，5 s 的兜底定时器也在卸载时被清掉，从来走不到；
- 新增的 e2e 在修复前实测：房主播放 6 s，发出 82 条 `master_report`，约 13.7 条/s；设计是 0.2 条/s，放大约 68 倍。

每条上报在后端都要：
- 查一次房间（T-PERF-03）；
- 读写一次 Redis 播放状态；
- 向房间里所有人广播一条 `master_sync`；
- 判断一次是否预热。

成员端收到每条 `master_sync` 都会比较一次进度。

**改动**（`RoomView.tsx`）：
- `buildSyncData` 在上报的那一刻读取：进度、时长与是否在播放取自音频元素（上报由它的事件触发），歌曲取自最近一次渲染的 `playerState`（ref）。它只依赖 `audioRef`，上报 effect 不再因进度变化而重建。
- 成员端处理 `master_sync` 时，进度差也改为直接读音频元素，回调不再依赖 `playerState.currentTime`。

**e2e 假房间后端**：
- 房间接口由批次 35 的 CDP 替身应答：加入、房间详情、歌单、消息、切换模式、我的房间；
- WebSocket 经 vite preview 的 `/ws` 代理连到夹具服务器。夹具服务器新增最小的 RFC 6455 服务端，只收不发，记录前端发出的每条消息；
- 用例："房主按事件与每 5 秒上报一次，不随每次 timeupdate 上报"。
  - 流程：用页面上的加入表单进房，房主自动切到听歌模式，点房间歌单里的网易云歌曲开始播放；
  - 断言一：之后 6 s 内的 `master_report` 只有 1～2 条，最后一条的进度大于 3 s、时长为 30 s，说明 5 s 兜底上报确实触发；
  - 断言二：点暂停后立即有一条已暂停的上报。
- 变异：换回旧的 `RoomView` 后，6 s 内 82 条，被抓住。

**收回的说法**：起初我认为旧代码在 `pause` 事件里上报的 `isPlaying` 是过期值，但变异"改读渲染出的 `isPlaying`"没有被抓住。点击暂停时，状态先渲染完，`pause` 事件后到。只有音频元素自己暂停（系统媒体键、缓冲中断）才可能读到旧值，e2e 碰不到这条路径。读音频元素仍然保留，因为它就是上报时刻的真实状态；这条不算已修复的问题。

**验证**（本机 macOS，负载 4.8–6.5）：`make web-check` 退出码 0，`make web-e2e` 15/15 通过。
**未验证**：成员端在真实后端广播下的同步体验；后端侧负载的下降只按上报条数推算，没有对真实服务测量。

## 批次 37：播放进度移出 PlayerContext 的 state（2026-12-24）

**问题**（T-PERF-07、T-PERF-08）：`currentTime`、`duration` 是 `playerState` 的字段。
- 每次 timeupdate 都 `setPlayerState`，`Player.tsx` 另有每 100 ms 一次的 `setPlayerState`（同样写进度）；
- PlayerProvider 的 value 随之变化，所有 `usePlayer()` 的组件（播放器条、曲库、房间、歌词）都随进度重渲染；
- 每次状态变化都把整个 `playerState`（含整张歌单）序列化写进 localStorage。

**基线**（新增 e2e 的计数，生产构建）：曲库页 30 首歌播放时，每秒 14 次提交、3628 次组件渲染。

**改动**：
- `contexts/playerProgress.ts`：进度单独一个 store（`useSyncExternalStore`），经 `PlayerProgressContext` 提供，引用永不变化；`usePlayerProgress()` 订阅。
- `PlayerContext.tsx`：
  - timeupdate 只写进度 store；`seekTo`、进出房间听歌模式、`stopTrack` 也改写 store；
  - 快照格式不变（`{...PlayerState, currentTime, duration}`）：`loadSavedPlayer` 读取时拆开，`persistPlayer` 保存时合并；
  - 保存时机：其余状态变化、`durationchange`、`seeked` 后 50 ms 防抖保存（拖动进度条时连续的跳转合并为一次）；播放时另有每秒一次的定时保存，不会被 timeupdate 推迟。暂停会改变 `isPlaying`，由防抖保存带上最终进度。
  - `seekTo` 只在时长已知时裁剪：刚切歌、元数据未到时时长为 0，房间成员切歌后按房主进度的延迟跳转不能被裁成 0。
- `components/player/PlaybackProgress.tsx`：`ProgressBar`（移动端、桌面端各一个实例）与 `PlaybackTime` 订阅进度；`Player.tsx` 删除约 220 行进度条与拖动代码、100 ms 同步和恒为 0% 的缓冲指示条。
- `ProgressBar` 带 `role="slider"`、`aria-value*` 与 `tabIndex`，聚焦后 ←/→ 跳 5 秒、Home/End 跳到开头/结尾（原先不能用键盘操作）；处理 `touchcancel`；`touch-none` 阻止从进度条开始的页面滚动（React 的 touchstart 是 passive，原先的 `preventDefault` 不生效）。e2e 据 `aria-valuenow` 读进度。
- 歌词页从 `usePlayerProgress()` 取进度；`RoomView` 的上报本来就读音频元素，删除对 `playerState` 进度字段的回退。
- `PlayerState` 类型删除 `currentTime`、`duration`，类型检查保证没有遗漏的读写。

**顺带修复**（T-WEB-22）：移动端与桌面端进度条共用一个 ref，指向后渲染的桌面端进度条。移动端它是 `display: none`，宽度为 0，点按算出 NaN 后被 `isNaN` 判断吞掉，移动端进度条不能跳转。拆成组件后每个实例量自己的宽度。

**e2e**：
- "播放时只有进度条随进度渲染"：断言测量期间进度前进 ≥ 2 s，且每次提交渲染 ≤ 4 个组件。改后实测每秒 4 次提交、每次正好 4 个组件。
- "歌词页按播放器的进度高亮；进度至多每秒保存一次，暂停后跳转立即保存"：从高亮第二行量到第三行（稳定播放约 2 s）写入 ≤ 3 次；暂停后点歌词跳回第 2 秒，高亮与保存的进度都要跟上。起播时的两次 `durationchange` 与恢复跳转各保存一次，不计入窗口。
- "进度条：移动端点按跳到对应位置，键盘 ← 跳回 5 秒"：390 px 宽度下点按进度条四分之三处，再聚焦按 ←。点按部分换回 HEAD 的 src 运行失败（超时），新代码通过。
- `run.mjs` 支持 `E2E_ONLY=<名称片段>` 只运行匹配的用例，没有匹配时报错。

**变异**（每个都被抓住）：
- timeupdate 里加回 `setPlayerState`：每次提交渲染 145 个组件；
- 去掉 `seeked` 的保存：跳转后的进度没有保存；
- timeupdate 里每次保存：2 s 写入 9 次；
- 去掉每秒保存：登出用例等不到保存的进度超过 8 s；
- 整个 `Player` 订阅进度：每次提交渲染 21 个组件。最初的门槛"每秒 < 100 个组件"放过了这一条，改为按每次提交计数；
- 去掉进度条的键盘处理：← 后进度没有变化；
- 审查修正后再次去掉 `seeked` 的（防抖）保存：同样被抓住。

**独立审查**（frontend-architect 子代理，只读）：
- 回归一处，已修：`seekTo` 按实时时长裁剪，切歌加载期间时长为 0，`RoomView` 在 `playTrack` 后 500 ms/1 s 的 `seekTo(房主进度)` 会被裁成 0。改动前闭包里是上一首的时长，不会裁成 0。没有 e2e 覆盖（夹具的 WebSocket 只收不发，成员端同步无法驱动），只按代码路径确认。
- `seeked` 每次同步写整张歌单，拖动时一秒几十次：改为与状态变化共用 50 ms 防抖。
- 注释里"每秒约 10 次"不准确：Chrome 的 timeupdate 约每 250 ms 一次，基线的每秒 14 次提交 = `Player.tsx` 的 10 次轮询 + 约 4 次 timeupdate。注释已改。歌词高亮粒度由 100 ms 变为约 250 ms，被 300 ms 的提前量抵消；逐字高亮的下标没有渲染，不受影响。
- `role="slider"` 不能用键盘、`touchcancel` 未处理、passive touchstart 里的 `preventDefault`：已修。
- 正常播放中刷新最多丢 1 s 进度，符合设计；没有在 `pagehide` 补写（401 时会先清掉 `playerState`，补写会把它写回）。

**事故**：在 zsh 里用未加引号的 `$FILES` 做"换回 HEAD 跑一次"的备份循环，zsh 不按空格拆分，备份没有生成而还原照常执行，未提交的改动丢失。已按变异前的备份与本批次的补丁重建，并重新跑全量验证。

**验证**（本机 macOS，负载 2.7–7.4，重建与审查修正之后）：`make web-check` 退出码 0，`make web-e2e` 17/17 通过。
**未验证**：真实设备上的触摸拖动（e2e 只用鼠标事件与键盘）；房间成员切歌后的跳转（见审查第一条）；跨标签页同时播放时 localStorage 快照的竞争（改动前后一样，没有测）。

## 批次 38：歌词页只加载一次，只在正在播放的歌换了时跟着换（2026-12-24）

**问题**：
- T-WEB-21：`fetchLyricData` 由两个 effect 各调用一次；它依赖 `loadedSongId`、`isLyricLoaded`，加载完成后这两个状态变化又让 effect 重跑，另有一个"ID 变化时重置状态"的 effect。旧代码在 e2e 里打开歌曲 2 的歌词页、点下一首跟到歌曲 4：歌曲 2 的歌词 GET 3 次，歌曲 4 的 GET 4 次（各有同样多的 CORS 预检）。
- T-WEB-23（本批次发现）：跟随换歌的 effect 只看"正在播放的歌 ≠ 页面上的歌，且歌词已加载"。从 Bot 回复的"查看歌词"打开另一首歌时，只要播放器里有别的网易云歌曲，歌词一加载完就跳到正在播放的歌。标题、歌手、专辑也总取播放器里的歌。

**改动**（`LyricView.tsx`，净删约 170 行）：
- 加载：一个只依赖 URL 里 ID 的 effect，ID 变化或离开页面后迟到的响应作废；删除 `fetchLyricData`、`loadedSongId`、`isLyricLoaded`、重置 effect 与开发环境调试面板里的两行。
- 跟随：记住上一次渲染时正在播放的歌；只有页面显示的正是它、而播放器换了歌（下一首、房间切歌）时才跳到新歌的歌词页。
- 元数据改为 `useMemo`：页面上的歌就是播放器里的歌（与封面点击相同的 `neteaseId || id`）时取播放器的标题、歌手、专辑，否则显示"歌曲 <ID>"。
- 当前行改为由进度推导的 `useMemo`（原先是 effect + state，每次进度变化多一次渲染）；逐字下标早已不渲染，删除它的计算与 state。

**e2e**："歌词页：只请求一次歌词；从别处打开的其他歌不跳走，正在播放的歌换了才跟着换"。
- 播放器里是歌曲 2（歌单 [2, 4]），打开歌曲 5 的歌词页：1 s 后仍在 `/lyric/5`，标题是"歌曲 5"，歌词只 GET 一次；
- 打开歌曲 2 的歌词页，点下一首：跟到 `/lyric/4` 并显示歌曲 4 的歌词，两首各 GET 一次；
- 夹具新增 5 s 的 `streams/netease/4`；请求只数 GET（带 Authorization 的跨源请求另有 OPTIONS 预检，批次 35 记下的"两次"可能部分是预检）。
- 对旧代码：打开歌曲 5 后立即跳到歌曲 2，用例失败；去掉第一段后，请求次数断言失败（3 次、4 次）。
- 变异：去掉"页面显示的正是刚才在播的歌"这一条件，用例失败。

**独立审查**（frontend-architect 子代理，只读），三处已修：
- 正在播放的歌换成本地歌（没有 `neteaseId`）时，"上一次在播的歌"被记成 `null`，跟随就此断开，下一首网易云歌曲不再跟上（旧代码会跟）。改为跳过本地歌、不更新记录。
- 封面仍取自播放器：从 Bot 打开的歌词页标题是"歌曲 5"，封面却是播放器里那首。改为与标题同样的条件（改动前就如此）。
- react-router 在 transition 里提交跳转，`id` 晚一步更新；跳转期间再换歌（连按两次下一首）会以旧 `id` 判断而停在中间那首。改为以"正在跳往的歌"为准。没有 e2e 覆盖（时序依赖 transition 的调度），只按代码路径确认。
- 用例随之扩展：歌单 [网易云 2, 本地 3, 网易云 4]，切到本地歌时停在 `/lyric/2`，再下一首跟到 `/lyric/4`；Bot 打开的页面不显示播放器那首歌的封面。变异"封面不加条件""先记录再跳过本地歌"均被抓住。
- 审查另发现手动滚动检测从未生效（改动前就如此），记为 T-WEB-25。

**验证**（本机 macOS，负载 3.3–8.4）：`make web-check` 退出码 0，`make web-e2e` 18/18 通过。
**未验证**：真实网易云歌词接口（e2e 用替身应答）；开发环境 StrictMode 下仍会 GET 两次（第一次的结果被丢弃，没有中止请求）。

## 批次 39：网易云歌曲详情只从一处取，按 ID 批量请求（2026-12-24）

**问题**（T-WEB-24、T-WEB-18、T-PERF-05）：网易云歌曲的标题、歌手、专辑、封面在 7 处各自请求 `/api/netease/song/detail`（一次一首）。
- `GET /api/playlist` 不返回网易云歌曲的封面，`fetchPlaylist` 因此逐首**串行**请求详情；30 首歌 30 次请求，全部完成后才显示歌单。
- `Player.tsx` 另有三个 effect、一个 30 s 定时器和模块级缓存做同样的事。它的判断条件把 `id` 存在而 `trackId` 不存在的本地歌曲也当作网易云 ID 去查。
- `addToPlaylist` 先查一次详情，却把封面写死为同一张图；添加后一段 `setTimeout` 在旧闭包的歌单里找刚添加的歌，永远找不到，从未生效。
- `RoomPlaylist` 把多个 ID 拼成一次请求，后端只返回第一首（T-WEB-18）；它的搜索对前 20 条结果各请求一次（T-PERF-05）。`BotView` 也有一处。

**改动**：
- 后端：`netease.Client.GetSongDetails(ids)`，一次上游 `/song/detail?ids=a,b,c`；`GET /api/netease/song/details?ids=`，返回 `{success, data: [...]}`，每首带 `coverUrl`，查不到的歌不在其中；至多 100 个正整数 ID，否则 400；上游 code ≠ 200 时 500。旧接口 `/song/detail` 不变。
- 前端 `utils/songMeta.ts`：唯一的取数入口，每个 ID 一个 Promise 缓存，查到的、查不到的与正在查的都不再请求，失败的移出缓存以便重试；每 100 个 ID 一次请求。`neteaseIdOf`、`lacksSongMeta`、`withSongMeta`（没有变化时返回原对象）。
- `PlayerContext`：
  - 一个补全 effect 覆盖当前歌曲与歌单；`fillPlayerSongMeta` 没有变化时返回原状态，不会循环；
  - `fetchPlaylist` 直接显示后端歌单，不再等逐首详情；
  - `addToPlaylist` 先补全再保存，封面取自详情；
  - 删除失效的 `setTimeout` 与只给它用的 `updatePlaylistTrackInfo`。
- `Player.tsx` 删除约 200 行补全代码；`RoomPlaylist` 的封面补全与搜索补全、`BotView` 的搜索补全改用 `getSongMeta`。`lodash` 不再使用，从依赖中删除。

**e2e**："网易云歌曲的详情：拉取歌单后一次批量请求补全歌手与封面"。
- 后端歌单返回 30 首不带封面的网易云歌曲，打开播放列表：要显示详情里的歌手与封面，且只有一次 `/song/details` 请求、带 30 个 ID。
- 换回旧前端运行：30 次 `/song/detail?ids=300` … `329`，用例失败。
- 变异"补全 effect 直接返回"：等不到歌手与封面。
- 夹具的替身应答支持按 URL 计算（`body` 可以是函数）。

**独立审查**（frontend-architect 子代理，只读），三处已修：
- 房间歌单的 `songId` 可能不带 `netease_` 前缀（房间聊天里的歌曲卡片写入的是裸 ID，`parseRoomSongId` 视为网易云）。新代码只认带前缀的，这类歌不再补封面。改为用 `parseRoomSongId` 判断来源。
- 后端对整批里任何一个非法 ID 都回 400。房间听众的当前歌曲可能是 `{ id: "undefined", source: "netease" }`（房主播放只有 `trackId` 的本地歌时上报的 `songId`），它和整个歌单在同一批，会让整批失败，之后每次变化都再失败一次。旧代码逐首请求，不会互相连累。改为 `getSongMeta` 只发数字 ID。用例在恢复的当前歌曲里放了这样的 ID：批量请求必须恰好是 30 个数字 ID。变异"去掉过滤"时多出一次 `ids=undefined` 请求，被抓住。
- 补全不再改标题：旧 `Player.tsx` 的补全只改封面、歌手、专辑；`SongMeta` 去掉 `title`。
- 房主上报 `songId: "undefined"` 本身是另一处问题（本地歌只有 `trackId`），与 T-WEB-20 的流地址统一一起看。

**Go 测试**：`TestSongDetailsContract`，覆盖：
- 全部 ID 一次发给上游；
- 带站点账号 Cookie；
- 数组与 `coverUrl`；
- 查不到时返回空数组；
- 上游拒绝时 500；
- 空值、非数字、空项、0、负数、超过 100 个时 400。

**验证**（本机 macOS，负载 3.3–6.0）：`make check`（go-check + web-check + web-e2e）退出码 0，e2e 19/19 通过。
**未验证**：真实网易云代理对多个 ID 的 `/song/detail` 应答（按 NeteaseCloudMusicApi 文档：`ids` 逗号分隔，返回 `songs` 数组；Go 测试用替身上游）；`addToPlaylist`、`RoomPlaylist`、`BotView` 的补全没有 e2e 覆盖（入口在聊天卡片、网易云收藏、房间搜索与 Bot 命令），只经类型检查与审查。

## 批次 40：歌词页手动滚动后暂停自动滚动（2026-12-24）

**问题**（T-WEB-25，批次 38 审查发现）：歌词页想在用户手动滚动后 2 秒内不自动滚动，但从未生效。
- 滚动监听挂在一个依赖 `handleUserScroll` 的 effect 里。它首次运行时页面还在显示加载中，歌词容器的 ref 是 `null`，直接返回；歌词加载完后依赖没变，effect 不再运行，监听器一直没挂上。
- 即使挂上，它靠"自动滚动后 500 ms / 800 ms 内的 scroll 事件不算"来区分自动滚动与手动滚动；平滑滚动的时长不固定，这个猜测本身也不可靠。

**改动**（`LyricView.tsx`，净删约 70 行）：
- 只看用户的输入事件：歌词容器上的 `onWheel`、`onTouchMove` 调用 `pauseAutoScroll`，暂停自动滚动 2 秒，期间再滚动则重新计时。`scrollTo` 不产生这两个事件，不必再按时间猜。经 React 事件属性绑定，容器出现时自然生效。
- 删除 scroll 监听 effect、`handleUserScroll`、`lastAutoScrollTime`、`scrollCheckTimeoutRef`；卸载时清掉唯一的定时器。
- 自动滚动 effect 改为提前返回，计算不变（当前行位于容器正中间）。
- 拖动滚动条与键盘滚动不暂停自动滚动：前者在按下时无法与点击歌词行区分，后者需要容器先获得焦点。旧代码设计上覆盖它们，但从未生效，所以这不是退化。

**e2e**："歌词页：用滚轮手动滚动后 2 秒内不被自动滚动拉回，之后恢复跟随"。
- 60 行歌词，每 0.5 秒一行；窗口 1280×900。播放到自动滚动开始后，在歌词容器中心发 `deltaY` 1500 的滚轮事件（CDP `Input.dispatchMouseEvent`）。
- 之后 1.2 秒内 `scrollTop` 变化不到 5 px；5 秒内恢复跟随（`scrollTop` 回移超过 200）。
- 对旧代码：失败，"手动滚动后 1.2 秒内被拉回：16 → 187"。新代码连续 4 次通过。
- 变异：去掉 `onWheel`，失败（1516 → 272）；定时器不再恢复自动滚动，失败（等不到恢复跟随）。
- 触摸滚动没有 e2e 覆盖（与滚轮走同一个处理函数）。

**独立审查**：未做。改动只有一个事件处理函数，旧代码的这条路径从未运行过，由新旧代码的失败/通过对照与两个变异确认。

**验证**（本机 macOS，负载 5.4–10.8）：`make web-check` 退出码 0，`make web-e2e` 退出码 0，20/20 通过。
**未验证**：真实触摸设备上的 `touchmove`；触控板惯性滚动结束前的最后几次 wheel 事件会顺延暂停，属预期。

## 批次 41：播放地址只由歌曲的来源与 ID 派生（2026-12-24）

**问题**（T-WEB-20）：一首歌的播放地址由两条路径各自推导，规则互相矛盾。
- `playTrack` 依次取 `hlsPlaylistPath`、`url`、按 `neteaseId`/`id` 拼的同源相对地址，从不看各组件填的 `hlsPlaylistUrl`；刷新后的恢复路径只看 `hlsPlaylistUrl`，相对地址前拼 `backendUrl`，否则用 `url`、`filePath`。
- `hlsPlaylistPath` 来自后端曲库与专辑接口，取自数据库。本地曲目上传时写入的是按文件名拼的 `/static/streams/<文件名>/playlist.m3u8`，流却按曲目 ID 存放（`model.LocalStream(trackID)`），两者对不上。曲库页为此在播放前手动清掉它（注释"清理可能存在的错误字段"）；专辑页（`TrackListItem`）没有清，`playTrack` 用的就是这个打不开的地址。
- `filePath` 在后端是 `json:"-"`，从不下发；`url` 只有 `BotView`（拼了 `backendUrl` 的绝对地址）和 `RoomChat` 填，与同源相对地址指向同一个流。
- 歌曲的"身份"另有 5 处各写一遍（`String(id || neteaseId)`、`neteaseId || trackId || id` 等）。后端歌单接口的本地曲目只有 `trackId`，房主播放这类歌时上报的 `songId` 是 `"undefined"`；加入歌单时它的 `trackId` 是 `NaN`。
- 房间消息的 `songId` 不带来源，来源只在 `hlsUrl` 里。听众收到切歌时总按网易云歌曲构造 `Track`，`playTrack` 又不看 `hlsPlaylistUrl`：房间里放本地歌 3，听众播的是网易云歌曲 3 的流。

**改动**：
- `utils/stream.ts` 新增：
  - `trackStream(track)`：网易云歌曲（有 `neteaseId` 或 `source` 为 `netease`）按网易云 ID，其余按本地曲目 ID（`id`，缺省 `trackId`）；
  - `trackStreamUrl(track)`；
  - `parseStreamUrl(url)`：`streamPlaylistUrl` 的逆运算；
  - `roomSongIdOf(track)`；
  - `roomSongToTrack(song)`：来源与 ID 取自 `hlsUrl`，解析不了时按网易云歌曲的 `songId`；
  - `roomItemToTrack` 与它共用构造函数。
- `PlayerContext`：
  - `playTrack` 与恢复路径都用 `trackStreamUrl`（同源相对地址，与 `playTrack` 一直以来的做法相同），删除非 HLS 分支；
  - 加入歌单按 `trackStream` 填 `trackId`/`neteaseId`，按播放地址判断是否已在歌单里；
  - 房间歌单定位当前歌用 `roomSongIdOf`。
- `RoomView`：
  - 房主上报的 `songId`、`hlsUrl` 由 `roomSongIdOf`、`trackStreamUrl` 派生；
  - "歌曲变化立即上报"的 effect 依赖派生出的 ID：原先依赖 `id`、`neteaseId`，两首只有 `trackId` 的歌之间切换时不会触发；
  - 听众（以及收到切歌消息的房主）用 `roomSongToTrack`，并用它派生的 ID 比较是否同一首歌；
  - 删除只写不读的 `lastSyncRef`。
- `Track` 删除 `hlsPlaylistUrl`、`hlsPlaylistPath`、`url`、`filePath`，`source` 的类型补上后端实际返回的 `library`、`album`。
- 各组件构造 `Track` 时不再填地址字段：`TrackListItem`、`MusicLibraryView`（连同播放前的 20 行调试日志与手动纠正）、`Collections`、`SongCard`、`RoomChat`、`RoomPlaylist`、`BotView`（连同只为打印后端地址存在的调试 effect）。
- `songMeta.neteaseIdOf` 改由 `trackStream` 判断来源。
- 读取 localStorage 里旧版本保存的歌时用 `fromSavedTrack` 转换（见"兼容"）。

**兼容**：
- 旧版本保存在 localStorage 的 `playerState`：旧版刷新后按 `hlsPlaylistUrl` 恢复。旧版房间听众把同步来的本地歌也标成网易云（`neteaseId`、`source: 'netease'`），只有 `hlsPlaylistUrl` 是对的。`loadSavedPlayer` 对当前歌曲与歌单逐首调用 `fromSavedTrack`：能解析 `hlsPlaylistUrl` 时按它改写来源与 ID，地址字段一律去掉。其余歌曲的 `hlsPlaylistUrl` 本来就由 ID 拼出，改写后不变。
- 旧版房主上报本地歌时 `songId` 是 `"undefined"`、`hlsUrl` 是对的，新听众按 `hlsUrl` 播对的歌，也不会因 `songId` 不同而每 5 秒重新切一次（比较的是派生出的 ID）。
- 后端接口与房间消息的格式都不变；后端仍写错误的 `hls_playlist_path`，记为 T-AUD-07。

**e2e**：
- 新增"专辑页的歌按曲目 ID 播放，不用后端存的 hlsPlaylistPath"：专辑接口返回带 `/static/streams/<文件名>/` 的歌，点击后要播放 `/streams/3/`（20 秒），且没有 `/static/` 请求。
- 新增"房间模式：切歌消息里的本地歌按 hlsUrl 播放，房主随后上报它的 ID 与地址"：
  - 夹具服务器向房主推一条 `song_change`（有切歌权限的成员切到本地歌 3：`songId: "3"`，`hlsUrl: /streams/3/playlist.m3u8`）；
  - 要播放本地歌 3、不请求任何网易云流；
  - 房主 3 秒后的上报 `songId` 是 `"3"`、`hlsUrl` 是 `/streams/3/playlist.m3u8`。
- 新增"房间听众：旧版房主上报的本地歌（songId 为 "undefined"）按 hlsUrl 播放，之后的同步不再重复切歌"：
  - 当前用户是没有切歌权限的成员，点按钮切到听歌模式；
  - 推两条 `master_sync`（`songId: "undefined"`，`hlsUrl` 为本地歌 3）：第一条要播放本地歌 3，第二条只同步进度，整个过程只 HEAD 一次 `/streams/3/playlist.m3u8`。
- 新增"旧版本保存的歌：刷新后按它的 hlsPlaylistUrl 恢复（旧版房间听众把本地歌标成了网易云）"：
  - 要恢复本地歌 3（20 秒），只请求它的流；
  - 写回 localStorage 的歌是本地歌、没有地址字段。
  - 后端地址指向夹具服务（旧版恢复时在相对地址前拼后端地址），新旧代码都由夹具应答。
- 夹具服务器：可以向已连接的 WebSocket 推送消息（T-WEB-14 也需要它）；可以按路径延迟应答，替代应用不再使用的 `?delay=` 地址。
- 原有用例的歌曲不再带地址字段，按 ID 对应夹具：恢复用例改用本地歌 3（20 秒）；"连续切歌"的 A 是本地歌 3（按路径延迟 800 ms）、B 是网易云歌曲 2（30 秒）。
- 修正夹具里潜伏的问题：`openOwnedRoom` 等待"房主切到听歌模式"时查看的是所有用例共用的消息记录，前一个房间用例的 `mode_sync` 让它提前返回，本页的 WebSocket 还没连上；新用例的推送因此丢失。改为只看本页打开后的消息。
- 对旧代码（只换回 12 个源文件）：
  - 专辑页、切歌消息、听众三个用例失败，都等不到 20 秒的流；
  - 旧版本保存的歌：恢复本身通过，只在"改写并去掉地址字段"这条新断言上失败，说明恢复结果与旧版一致；
  - 另有 6 个依赖恢复路径的用例失败，因为它们的歌不再带 `hlsPlaylistUrl`，旧恢复路径只认它。
- 变异，均被抓住：
  - `roomSongToTrack` 不看 `hlsUrl`；
  - 房主上报的 `hlsUrl` 置空；
  - 听众按消息里原样的 `songId` 比较（第二条同步时重新加载，HEAD 两次）；
  - `fromSavedTrack` 不看 `hlsPlaylistUrl`。

**独立审查**（frontend-architect 子代理，只读），两处已修：
- 旧版房间听众保存的本地歌标着 `neteaseId`，新版刷新后会挂到网易云的流；回到房间后 `songId` 相同，不会切换，一直播错。已用 `fromSavedTrack` 修复，并新增用例。
- 第一版切歌用例推送的是 `songId: "undefined"` 的 `song_change`，真实环境不会出现：两个发送方的 `songId` 与 `hlsUrl` 都来自同一个 `parseRoomSongId`。若真出现，房主之后按 `hlsUrl` 派生的 `songId` 会与后端缓存里的不同，`master_report` 被后端丢弃，而夹具没有实现这条规则。用例已改为 `songId: "3"`。旧版房主真实会发出的 `songId: "undefined"` 走的是 `master_sync`，由新增的听众用例覆盖。
- 审查确认其余调用方派生出的流与旧代码一致，没有循环切歌。

**验证**（本机 macOS，负载 2.7–3.9）：`make check`（go-check + web-check + web-e2e）退出码 0，e2e 24/24 通过。
**未验证**：
- 真实后端与生产 nginx 配置：仓库里没有，同源的 `/streams` 由 `playTrack` 一直以来的用法推断；
- 新旧客户端在真实房间里混用；
- `addToPlaylist` 的请求体只经类型检查与审查，没有 e2e 覆盖。

## 批次 42：上传曲目按曲目 ID 记录播放地址，两份上传处理合为一份（2026-12-24）

**问题**（T-AUD-07，批次 41 发现）：
- 曲库上传（`processAudioFileAsync`）与专辑上传（`processTrackStreamAsync`）各有一份几乎相同的处理：写临时文件、300 s 后删除、`StartLocal(trackID)`、写 `hls_playlist_path`。
- 写入的地址是按文件名拼的 `/static/streams/<文件名>/playlist.m3u8`，而流按曲目 ID 存放。曲库与专辑接口因此返回打不开的 `hlsPlaylistPath`，专辑页正是因为它而无法播放（批次 41 已让前端不再读它）。
- `StartLocal` 在后台转码，处理时限 10 分钟，而临时文件在上传后 300 s 就被删掉；`processAudioFileAsync` 有 3 个参数从未使用。

**改动**：
- `server/track_handlers.go` 的 `startTrackStream(trackID, audio)` 供两处上传共用：
  - 写临时文件（写入或关闭失败时删除它）；
  - `StartLocal`，被拒绝时删除临时文件；
  - 记录 `model.LocalStream(trackID).PlaylistURL()`。
- 删除 `processAudioFileAsync`、`processTrackStreamAsync`（净删约 100 行）与它们只为传参存在的参数。
- `StartLocal` 接管输入文件：处理任务结束时（无论成败）删除它，与网易云歌曲的下载文件相同；被拒绝时文件仍归调用方。取代上传后 300 s 删除的 goroutine。

**数据**：之前上传的行仍是旧地址，没有改数据，记为 T-DB-02（建议不迁移：前后端都不再读这一列）。

**另发现**（T-REL-08，未改）：上传后 `tracks.status` 在转码刚开始时就写成 `completed`，转码失败也不变；目前没有读取方。

**Go 测试**：
- `TestUploadedTrackStreamIsAddressedByTrackID`：
  - 记录的地址是 `/streams/42/playlist.m3u8`；
  - 处理结束后没有留下临时文件。
  - 仓库接口用只记录写入的替身：本机没有 MySQL；流处理器是真实的。
- `TestStartLocalRemovesInputWhenDone`：处理结束后输入文件已删除。
- `TestStartLocalRejectsStreamAlreadyProcessing` 增加断言：被拒绝时不删调用方的文件。
- 变异，均被抓住：
  - 去掉 `StartLocal` 里的删除，两个测试失败；
  - 改回按文件名拼的地址，失败。

**独立审查**：未做。改动是两份同样逻辑的合并与一处所有权转移，由测试与变异确认。

**验证**（本机 macOS，负载 3.6–3.8）：`make check`（go-check 含 race、vet、deadcode、archtest；web-check；web-e2e 24/24）退出码 0。
**未验证**：真实 MySQL 上的写入（仓库用替身）；真实上传一首歌后经专辑页播放（e2e 只覆盖前端按 ID 播放）。

## 批次 43：房间被解散或登出时，不论在哪个页面都离开房间（2026-12-24）

**问题**：
- T-WEB-14：收到 `room_disband` 时，RoomContext 只派发一个 `room-disbanded` 事件，只有 RoomView 监听它（退出听歌模式、提示），房间状态与 WebSocket 都没清理。用户不在房间页时没有任何反应：
  - 播放器停在听歌模式，按已解散房间的歌单切歌；
  - 房间状态一直留着。
- T-WEB-16：登出时 RoomContext 什么都不做。
  - 房间的 WebSocket 仍以上一个账号的身份连着；
  - 播放器停在听歌模式，持有上一个账号的个人播放快照；
  - 同一标签页登录的下一个账号离开房间时，会拿到上一个账号的个人歌单。
- 离开房间、解散房间各写一遍同样的五行清理。

**改动**（`RoomContext.tsx`、`RoomView.tsx`）：
- `resetRoom()`：断开连接、清空房间、成员、歌单与我的成员信息。离开房间、自己解散、收到 `room_disband`、登出四处共用。PlayerContext 随后收到"不在房间"的 `room-playlist-update`（T-WEB-12 的机制），退出听歌模式、恢复进房前的个人状态。
- `room_disband`：`resetRoom()` 并提示"房间已被房主解散"；自己解散时（`disbandRoom` 已标记手动断开）不提示。
- 登出（含 401 被动登出）：`currentUser` 变空且仍在房间时 `resetRoom()`。令牌已清除，不再请求 `/api/rooms/leave`，服务端随连接断开把成员标为离线。
- 删除 `room-disbanded` 事件与 RoomView 里的处理（它的退出听歌模式与提示已由上面两处承担）。

**e2e**：
- 夹具服务器新增 `openSockets()`，列出仍连着的 WebSocket。`openListeningRoom` 可以带进房前的个人播放状态；它的成员模式由批次 41 加入。
- 新增"房间被房主解散：不在房间页时也退出听歌模式、断开房间连接并提示"：
  - 成员进房、切到听歌模式后跳到曲库页，夹具推送 `room_disband`；
  - 要看到提示，并恢复个人播放列表（本地歌 3）；
  - 房间 WebSocket 断开，3 秒内不重连。
- 新增"在房间里登出：断开房间连接，播放器恢复个人播放列表"：房主进房后点 Logout，房间 WebSocket 断开、3 秒内不重连，播放器回到进房前的个人状态（暂停）。
- 对旧代码（只换回这两个文件）：两个用例都失败，前者等不到提示，后者等不到连接断开。
- 变异："收到 `room_disband` 不调用 `resetRoom`"失败，等不到恢复个人播放列表。
- 没有覆盖：自己解散时不重复提示。夹具应答解散请求后连接立即关闭，推送无法送达。

**另记**（T-WEB-27，待确认）：登出后播放器状态仍留在 localStorage，同一标签页登录的下一个账号会看到上一个账号的当前歌曲；清空它的代价是同一账号重新登录后不能从原进度继续。

**独立审查**：未做（两个文件约 30 行，由新旧代码对照与变异确认）。

**验证**（本机 macOS，负载 4.7–5.6）：`make check` 退出码 0，e2e 26/26 通过。
**未验证**：真实后端解散房间时的消息顺序（房主先收到广播还是先收到接口应答）；真实服务端对登出后断开连接的处理。

## 批次 44：元素没有媒体数据时点播放重新加载；进出听歌模式时卸下音源（2026-12-24）

**问题**：
- T-WEB-10：刷新后的恢复路径挂音源失败（hls.js 分块下载失败、流暂时打不开）时只打一条警告，元素没有可播放的数据。此后点播放只调用 `audio.play()`，什么都不会发生，只能换一首歌。e2e 里先让流返回 404、恢复失败后再让它可用，旧代码点播放后进度一直停在 0。
- 本批次发现：退出听歌模式时，`exitRoomMode` 把播放器显示的歌恢复成进房前的个人歌曲，只暂停，元素上仍是房间歌曲的音源。再点播放，播的是房间歌曲，显示的却是个人歌曲的标题与进度。e2e 实测：房主播放 30 秒的房间歌曲，暂时离开后点播放，显示 personal-long，时长却是 30 秒。
- `stopTrack` 由 Context 导出，没有任何调用方。

**改动**（`PlayerContext.tsx`、`utils/hls.ts`）：
- `togglePlayPause`：元素的 `readyState` 为 `HAVE_NOTHING` 时，调用 `playTrack(currentTrack, 保存的进度)`，否则照旧 `audio.play()`。适用于三种情况：恢复失败、恢复尚未完成就点了播放、上一次播放失败后重试。失败时由 `playTrack` 提示。
- `playTrack(track, startAt = 0)`：`startAt` 交给 `HlsAttachment.attach`。
- `releaseAudio()`：作废进行中的 `playTrack`，卸下音源并暂停。`enterRoomMode`、`exitRoomMode` 改用它。原先只暂停，进行中的房间歌曲加载在退出后仍可能开始出声。
- 登出仍只暂停：显示的歌不变，音源仍是它的。而且登出分支在首次渲染（登录态尚未读出）时也会运行，卸下音源会作废刷新后的恢复。第一版这样做过，e2e 有 8 个恢复相关的用例失败。
- `HlsAttachment` 在原生 HLS（iOS Safari，不用 hls.js）时记住挂了音源的元素，卸下时清掉它的 `src`。原先 `detach()` 只销毁 hls.js 实例，原生分支的音源一直留着。
- 删除没有调用方的 `stopTrack`。

**e2e**：
- 夹具服务器可以按路径强制状态码（`statuses`），与按路径延迟同样用完即删。
- 新增"刷新后音源没挂上（流暂时打不开）：点播放重新加载这首歌，从保存的进度继续"：
  - 恢复时流返回 404，之后恢复可用；
  - 点播放后要播放 20 秒的本地歌 3；
  - 约 1.5 秒后进度在 7.5–11 秒之间（从保存的第 7 秒继续）。
  - 第一版断言"进度越过 8 秒且小于 15 秒"太宽：从 0 开始放 8 秒也能满足，变异"不传 `startAt`"抓不住，已收紧。
- 新增"离开房间后点播放：播放恢复出来的个人歌曲，而不是元素上残留的房间歌曲"：房主进房、播放房间歌曲（30 秒），暂时离开后点播放，要播放个人歌曲（20 秒）。
- 对旧代码：两个用例都失败，前者进度停在 0，后者时长 30 秒。
- 变异，均被抓住：
  - 不传 `startAt`（进度 0.66）；
  - `exitRoomMode` 只暂停（时长 30 秒）；
  - 去掉 `HAVE_NOTHING` 分支（卸下后点播放没有任何反应，时长 0）。

**独立审查**（frontend-architect，只读）提出四点，前三点已修复：
1. 退出听歌模式后进度归 0。`detach()` 让元素重置，位置归 0 并触发 `timeupdate`，覆盖了 `exitRoomMode` 刚恢复的进度；再点播放从 0 开始。上面的离开房间用例用的保存进度是 0，所以没抓到。
   - 修复：元素没有媒体数据（`HAVE_NOTHING`）时的 `timeupdate` 不更新进度；`playTrack` 开始时显式设置进度（`startAt`，时长 0）；进入听歌模式时进度与时长都清零。
   - 个人快照改存播放器显示的进度与时长（`progress.get()`），不再取元素的 `currentTime`：恢复没成功时元素上是 0。
   - 曾同时给 `durationchange` 加了"时长为 NaN 时忽略"。变异去掉它后用例照样通过：Chrome 卸下音源不会让这个处理函数改写时长。按删除测试删掉。
2. 加载期间点播放会重新开始加载。`playTrack` 加载时元素也是 `HAVE_NOTHING`、`isPlaying` 为 false，点播放又调用一次 `playTrack`，前一次被作废；BotView 等着 `playTrack` 结果的调用因此报"播放失败"。
   - 修复：`loadingSeqRef` 记下正在加载的 `playTrack` 的序号，等于 `playSeqRef` 时视为加载中，此时点播放什么也不做（加载完成后它自己开始播放）。切歌、进出听歌模式、登出推进序号，标记随之失效，不会卡住。
3. RoomView 切歌后用 500/1000 毫秒的定时器等"加载完成"，再 `seekTo` 与 `resumeTrack`/`pauseTrack`；这期间退出听歌模式，定时器仍会把个人歌曲的进度改成房间的，并对没有音源的元素调用 `play()`，把 `isPlaying` 置为 true。
   - 修复：删掉这两个定时器。`playTrack(track, { startAt, autoplay })`：同步消息里的进度与播放状态随这次加载一起传入。退出听歌模式的 `releaseAudio()` 作废这次加载，不需要另外取消。
   - 顺带修复：切歌者暂停时，旧实现在 500 毫秒时调用 `pauseTrack`，如果歌还没加载完，加载完成后照样开始播放。现在 `autoplay: false` 只加载到可以播放。
   - `resumeTrack` 与播放按钮共用一个实现：没有媒体数据时按显示的歌与进度重新加载，加载中什么也不做。原先的 `resumeTrack` 无条件调用 `audio.play()` 并把 `isPlaying` 置为 true，不看结果。
   - 代价：听众的房间歌曲加载失败后，房主每 5 秒一次的同步会重试一次加载，每次失败都提示一次。原先是静默失败，且 `isPlaying` 显示为播放中。
4. 旧版 iOS 的原生 HLS 在 `play()` 之前 `readyState` 可能一直是 0，播放按钮因此总是走 `playTrack`。它不在点击手势内同步调用 `play()`，可能被自动播放策略拦下。没有设备，未验证；列表点歌走的也是 `playTrack`，机制相同。

**审查修复的 e2e**：
- "刷新后音源没挂上"用例加一段：流恢复后加载放慢 1 秒，加载期间再点两次播放，流只探测一次。
- "离开房间后点播放"：保存进度改为第 7 秒。离开后、点播放前，显示的进度应为第 7 秒、时长 20 秒；点播放后约 1.5 秒，进度在 7.5–11 秒之间。
- 新增"听歌模式：切歌时切歌者处于暂停，只加载到切歌时的进度，不出声"：房间歌曲加载放慢 800 毫秒，切歌消息的 `isPlaying` 为 false、进度为第 4 秒。加载完成 1.5 秒后仍未播放，停在第 4 秒。
- 新增"听歌模式：切歌加载期间切回聊天模式，迟到的加载不出声，个人歌曲的进度不被改写"：个人歌曲刷新后恢复失败（元素上是 0，第 7 秒只在显示里）。房间歌曲加载放慢 1.5 秒，切歌后立即切回聊天模式，2.5 秒后仍未播放，停在个人歌曲的第 7 秒。
- 对审查前的代码，四个用例都失败：离开后显示第 0 秒、时长 0；加载期间探测 3 次；暂停切歌后出声；切回聊天模式后出声。
- 变异，均被抓住：
  - 去掉 `timeupdate` 的 `HAVE_NOTHING` 判断：离开后显示第 0 秒；
  - 去掉加载中判断：探测 3 次；
  - 忽略 `autoplay`：暂停切歌后出声；
  - 快照改回取元素的 `currentTime`：停在第 0 秒。

**第二轮独立审查**（frontend-architect，只读）对上面的修复又提出三点，已修复：
1. 中，第一轮修复引入的回归：加载期间收到的播放指令被丢掉。
   - 场景：听歌模式下房主点了一首歌（不经过 `song_change`）。房主自己加载期间是暂停的，先上报暂停；听众按 `autoplay: false` 加载。房主加载完开始播放后再上报播放，这时听众多半还在加载，`resumeTrack` 因为正在加载直接返回。听众要等房主每 5 秒一次的兜底上报才出声。
   - 反方向是旧问题：听众按自动播放加载期间房主暂停了。RoomView 只在 `!audio.paused` 时才调用 `pauseTrack`，而加载中的元素本来就是暂停的，听众加载完照样出声；房主暂停时没有兜底上报，两边一直不一致。
   - 修复：进行中的加载记成 `PendingLoad { autoplay, controller }`。加载期间 `resumeTrack` / `pauseTrack` 改写 `autoplay`，加载完按最新的值决定是否出声。RoomView 同一首歌的分支直接按房主的状态调用 `resumeTrack` 或 `pauseTrack`，两者都可以重复调用：已在播放或已暂停时不改状态，避免每 5 秒一次的同步造成多余的重渲染。
   - 序号 `playSeqRef` 与 `loadingSeqRef` 一起删掉。"这次调用是否被取代"改为看 `pendingLoadRef` 是否还是它自己。
2. 低到中：加载状态没有时长上限。流地址探测（HEAD）没有超时，被取代时也不会中止。连接挂住时加载状态一直不结束，播放按钮点了没有反应，这也是第一轮的加载中判断带来的。
   - 修复：每次加载一个 `AbortController`。探测请求 15 秒超时，超时后按播放失败提示。切歌、进出听歌模式、登出时（`cancelLoad`）中止探测，并中止 `waitUntilPlayable` 的等待（新增可选的 `signal` 参数）。原先被取代的等待要等满 10 秒才结束，等着 `playTrack` 结果的调用方（BotView 的"处理中"、Collections 的加载状态）会滞后 10 秒。
   - 没有做：加载期间播放按钮没有加载指示，仍显示"播放"。这是改动前就有的。
3. e2e："切歌时切歌者处于暂停"一条对第 4 秒的断言是空的。`playTrack` 开始时就把进度设成第 4 秒，不出声就没有 `timeupdate`，保存的值必然是 4；它也证明不了加载已完成。已补上：点播放，约 1.5 秒后进度在 4.3–6.5 秒之间，且没有"无法播放"的提示。播放时每秒保存一次，读到的值可能滞后近 1 秒，下界因此是 4.3，而不是 4.8。

**第二轮的 e2e**：
- 新增"听歌模式：房主切歌后、歌还在加载时改变了播放状态，加载完以最新的状态为准"。两段 `master_sync`，加载各放慢 1.5 秒：
  - 切到歌曲 2 时房主暂停，0.5 秒后改为播放：加载完 1.5 秒内要出声；
  - 切到歌曲 4 时房主播放，0.5 秒后暂停：加载完 1.5 秒后仍未出声。
- 新增"流地址探测一直没有响应：超时后提示无法播放，之后点播放能重新加载"：探测延迟 60 秒，15 秒后要提示无法播放；去掉延迟后点播放，要重新探测并播放。这一条用时约 16 秒。
- "加载期间切回聊天模式"一条等待从 2.5 秒延长到 4.5 秒。探测与 playlist 请求各慢 1.5 秒，迟到的加载要约 3 秒后才出声，原先的 2.5 秒抓不住"`releaseAudio` 不作废加载"这一变异。
- "离开房间后点播放"一条在点播放前只检查进度，不再检查时长。显示的时长取决于个人歌曲在自动进入听歌模式之前是否已经恢复完，会偶发失败。
- 对第一轮的代码："加载期间改变播放状态"一条失败（等不到出声）。
- 变异，均被抓住：
  - `resumeTrack` 加载中直接返回（等不到出声）；
  - `pauseTrack` 不改写加载完是否出声（加载完出声）；
  - 加载完按调用时的 `autoplay` 决定（等不到出声）；
  - RoomView 只在元素播放时才暂停（加载完出声）；
  - `releaseAudio` 不作废加载（切回聊天模式后出声）；
  - 探测请求不带中止信号（等不到超时提示）。
- 第一轮的两个变异在第二轮代码上重跑，仍被抓住：去掉 `timeupdate` 判断、快照取元素的 `currentTime`。

**验证**（本机 macOS，负载 2.7–4.0）：`make check` 退出码 0，e2e 32/32 通过。听歌模式的 4 条用例连续 3 次通过。
**未验证**：
- 旧版 iOS 原生 HLS 的播放按钮（上面第 4 点）；
- 真实后端首次生成网易云流时，探测请求的耗时是否会超过 15 秒。超过时会提示无法播放，再点一次即重新加载。

## 批次 45：播放列表的加入与移除只有一套实现，按来源与 ID 认歌（2026-12-24）

**问题**：
- T-WEB-26：Bot 页的"加入播放列表"自己实现了一遍：
  - 直接发 `POST /api/playlist`，遇到 5xx 每隔 50 毫秒重试，最多 5 次。这个 POST 不是幂等的，服务端写入后才失败时会把同一首歌加两次。
  - 不带 `backendUrl` 前缀，不处理 401，请求体不带封面。
  - 成功后只往本地状态追加一项，不重新取播放列表。
  - 已在列表里的歌再点一次是"移除"，但只改本地状态、不请求服务端，刷新后歌又回来了。
- 本批次发现："是不是同一首歌"在五处各写一遍，都只比较不带来源的 ID：
  - 播放列表面板：高亮当前歌、删除；
  - 曲库列表项 `TrackListItem`、歌曲卡片 `SongCard`：是否已在列表、是否当前歌；
  - Bot 页。
  - 本地曲目与网易云歌曲的 ID 可能相同。e2e 实测：列表里有本地曲目 2 和网易云歌曲 2，正在播放网易云歌曲 2 时两行都高亮；点网易云歌曲 2 的删除，发出的是 `DELETE ?trackId=2`，删掉的是本地曲目 2。
- 后端 `RemoveTrackFromPlaylist` 也不区分来源：`trackId` 和 `neteaseId` 两个参数解析成同一个数，删第一条 `TrackID` 或 `NeteaseID` 等于它的项。即使前端传对了 `neteaseId=5`，排在前面的本地曲目 5 也会被删掉。
- 播放器 Context 导出的 `currentSongId` 没有调用方（歌词页有自己同名的局部变量）。
- `utils/retry.ts` 只有 Bot 页这一个调用方。

**改动**：
- `utils/stream` 新增 `sameStream(a, b)`：来源与 ID 都相同才算同一首歌（比较两者的 `trackStreamUrl`），任一方为空或没有 ID 时为否。上面五处与 `addToPlaylist` 的去重都改用它。
- `removeFromPlaylist(track)`：接收歌曲而不是一个 ID，按 `trackStream` 的来源发 `trackId=` 或 `neteaseId=`。删除的是当前歌时切到下一首，判断同样用 `sameStream`。
- `addToPlaylist` 返回是否加入了。Bot 页据此决定是否展开播放列表，与原先只在成功后展开一致。
- Bot 页：加入与"再点一次即移除"都经过 PlayerContext，提示也由它给出；删掉自带的请求、重试与本地状态改写。播放与加入共用一个 `songToTrack`。
- 后端：`RemoveTrackFromPlaylist(ctx, userID, model.StreamKey)`。播放列表项对应的流由 `playlistItemStream` 决定：有网易云 ID 的是网易云歌曲，否则是本地曲目，与加入、返回播放列表时的判断一致。处理函数按参数名构造 `LocalStream` 或 `NeteaseStream`。
- 删除 `currentSongId` 与 `utils/retry.ts`。
- 删除 `PlaylistHandler`、`AddAllTracksToPlaylistHandler` 各自设置的 CORS 头与 `OPTIONS` 分支。路由中间件对匹配到的请求已经设置了同样的头；这两条路由不接受 `OPTIONS`，预检请求由兜底的 `PathPrefix("/")` 路由经中间件应答，这两个分支走不到。

**测试**：
- 新增 `cache/playlist_cache_test.go`，用真实 Redis：
  - 地址：优先 `TEST_REDIS_ADDR`（CI 的服务容器），否则在随机端口启动本机 `redis-server`，都没有则 Skip，按 ADR 0001。
  - 列表为本地曲目 5、网易云歌曲 5、本地曲目 7。删网易云歌曲 5 后剩两首本地曲目；再删一次网易云歌曲 5 应报错；删本地曲目 5 后剩本地曲目 7。
  - 换回旧的匹配逻辑后失败：删网易云歌曲 5 时删掉的是本地曲目 5。
- e2e 新增"播放列表：本地曲目与网易云歌曲 ID 相同时，高亮与删除只针对那一首"：
  - 列表为本地曲目 2 与网易云歌曲 2，正在播放后者；
  - 只有网易云歌曲 2 那一行高亮；
  - 点它的删除，只发出 `DELETE /api/playlist?neteaseId=2`。
- e2e 新增"Bot 页：加入播放列表经过服务端；已在列表里的歌再点一次，从服务端的播放列表移除"：
  - 列表为空时点加入：提示已加入，只请求一次 `POST`；
  - 列表里已有这首歌时再点：发出 `DELETE /api/playlist?neteaseId=2`。
- e2e 夹具的接口替身补上 `Access-Control-Allow-Methods`，与后端的 CORS 中间件一致。原先没有这个头，带令牌的 `DELETE` 过不了预检；`GET`、`POST` 是预检默认允许的方法，所以之前的用例没有暴露这个问题。

**另记**：
- T-REL-09：路由 `/api/playlist` 只接受 GET/POST/DELETE。播放器"随机播放"发的 `PUT ?shuffle=true` 落到兜底的静态文件服务，从未到达 `ShufflePlaylistHandler`。
- T-WEB-28：拖拽排序只改本地状态；后端 `UpdatePlaylistOrder` 按不带来源的 ID 建映射，本地曲目与网易云歌曲会互相覆盖。

**独立审查**（frontend-architect，只读）：没有发现破坏功能的正确性问题。逐项核对过的内容：
- 各种来源的歌（服务端歌单、本地保存、房间、曲库、专辑、歌曲卡片）都分类正确，删除时带的参数与后端 `playlistItemStream` 一致；
- 删掉的 CORS 分支确实走不到（读了 mux v1.8.1 的源码）；
- 新测试换回旧代码都会失败，不是空跑。

提出的问题与处理：
1. 中：Bot 页的"+"现在真的会从服务端删歌，删的是当前歌时还会切到下一首。按钮却始终显示"添加到播放列表"和加号，看不出点了是删除。原先走不到这条路：服务端返回的歌没有 `id`，`track.id === song.id` 匹配不上。
   - 已修复：已在列表里时显示对勾图标，标题为"从播放列表移除"，并带 `aria-pressed`。
2. 低：Bot 页点"播放"时，提前返回的条件变宽了。当前歌是从播放列表、房间或刷新后恢复的，而且处于暂停或音源没挂上时，点播放只提示"播放中..."。
   - 已修复：在放才提示，否则调用 `resumeTrack` 继续播放。
3. 低：SongCard 每次渲染调用 N+1 次 `toTrack()`。已改为只算一次。
4. 低：播放列表的删除按钮没有 `aria-label`，测试靠"行里第一个按钮"找它。已加上"从播放列表移除"，测试改为按这个 label 查找。
5. 改动前就有的问题：`RemoveTrackFromPlaylist` 把解析出的项重新序列化后再 `ZRem`，也不看删掉几条。旧数据带着现在已删除的字段（如 `hlsPlaylistUrl`）时，重新序列化的字节与存的不同，删不到，接口却返回成功。
   - 已修复：按 Redis 里原样的成员删除，删掉 0 条时报错。
   - 新增测试 `TestRemoveTrackFromPlaylistRemovesLegacyMember`：直接写入一条带 `hlsPlaylistUrl` 的旧成员再删除。审查前的代码删完后 `legacy-9` 仍在列表里。
6. 缺少覆盖：删除当前歌。播放列表用例已补上：删掉当前的网易云歌曲 2 后切到下一首本地曲目 2。顺序播放时删掉最后一首会停下（原有行为），所以用例把当前歌排在前面。

**审查修复的变异**，均被抓住：
- 当前歌暂停时点播放只提示：等不到继续播放；
- 按钮标题固定为"添加"：等不到显示为移除。

**验证**（本机 macOS，负载 4.4–5.3）：`make check` 退出码 0，e2e 34/34 通过，`cache` 包的两个测试用本机启动的 `redis-server` 实际运行。
**未验证**：真实后端与 Redis 里的历史数据（只用构造的旧成员验证了按原样删除）。

## 批次 46：打乱播放列表能到达服务端，打乱的是播放列表项本身（2026-12-24）

**问题**（T-REL-09，批次 45 发现）：
- 播放列表面板的"打乱"发 `PUT /api/playlist?shuffle=true`，而路由 `/api/playlist` 只注册了 GET/POST/DELETE。PUT 落到 `server.go` 最后的 `PathPrefix("/")` 静态文件服务，拿到 `404 page not found`，从未到达 `ShufflePlaylistHandler`。前端只在控制台记一条错误。
- 服务端的打乱本身也有问题，只是因为走不到才没有造成损害：
  - `ShufflePlaylist` 先取出每项的 ID，打乱 ID 列表，再交给 `UpdatePlaylistOrder`。后者按不带来源的 ID 建 `map[int64]PlaylistItem`，本地曲目与网易云歌曲 ID 相同时互相覆盖。测试实测：本地曲目 1–4 与网易云歌曲 1–4 打乱后，列表变成每首网易云歌曲各两份，本地曲目全部丢失。
  - "洗牌"用 `time.Now().UnixNano() % (i+1)` 取下标。循环里时间几乎不变，结果接近固定。
  - 重写列表是先 `DEL` 再逐条 `ZADD`，中途的读请求会看到空的或残缺的列表。
- `UpdatePlaylistOrderHandler`（PUT 不带 `shuffle`）同样走不到，前端也没有调用方。
- 前端打乱后用的是打乱前的列表：`handleShuffleNext` 等 `fetchPlaylist()` 返回后读的是闭包里的 `playerState.playlist`，按旧位置找"下一首"。

**改动**：
- `RegisterPlaylistRoutes`：与房间、公告的路由注册方式一致，列出每条路由接受的方法，`/api/playlist` 加上 PUT。PUT 只支持 `?shuffle=true`，否则返回 400。
- `ShufflePlaylist`：用 `math/rand/v2` 的 `rand.Shuffle` 打乱播放列表项本身，交给新的 `writePlaylist` 写回。
- `writePlaylist`：按给定顺序整体重写，位置从 0 编号。`DEL` 与所有 `ZADD` 在一个事务（`TxPipelined`）里完成。删歌后的重新编号（`reorderPlaylist`）也改用它。过期时间的行为与改动前一致，不设置（见下面的 T-DB-03）。
- 删除 `UpdatePlaylistOrder` 与 `UpdatePlaylistOrderHandler`。拖拽排序以后需要持久化时，按来源与 ID 重新设计（T-WEB-28）。
- 前端：`fetchPlaylist` 返回取回的列表（失败为 null）。打乱后在新列表里按 `sameStream` 找到当前歌，播放它后面的一首；当前歌不在列表里时从第一首开始。打乱失败时提示，原先只记控制台。
- 测试用的真实 Redis 连接抽成 `internal/testredis`（`Use(t, &cache.RedisClient)`），`cache` 与 `server` 两个包的测试共用。它只被测试导入，从 `main` 不可达，`make go-dead` 因此把这个包排除在外。验证过排除后门禁仍能抓住新增的不可达函数。

**测试**（都用真实 Redis）：
- `TestShufflePlaylistKeepsEverySongAndRenumbers`：本地曲目 1–4 与网易云歌曲 1–4 共 8 首。每次打乱后歌曲集合不变、位置从 0 连续编号；5 次之内顺序至少变一次。旧实现失败：列表变成网易云歌曲各两份。
- `TestPlaylistShuffleIsRouted`：只注册 `RegisterPlaylistRoutes` 和兜底的 `PathPrefix("/")`。带令牌的 `PUT ?shuffle=true` 要得到处理函数的 200 JSON；不带 `shuffle` 的 PUT 要得到 400。去掉 PUT 后失败，拿到兜底路由的 404。
- e2e 新增"播放列表：点打乱后按服务端打乱后的顺序播放当前歌的下一首"：
  - 替身后端收到打乱请求之后，播放列表接口返回打乱后的顺序（本地歌 3、网易云 4、网易云 2）；
  - 点"打乱"后要播放网易云歌曲 4（5 秒），播放器里的列表换成新顺序。
  - 旧前端失败：按打乱前的列表播放了网易云歌曲 2。

**另记**（T-DB-03，待确认）：个人播放列表的过期时间前后不一。加歌把过期时间重设为 24 小时；删歌、打乱时整体重写，过期时间被去掉，列表从此不过期。用户是否预期播放列表一天不动就消失，需要产品决定。

**独立审查**（backend-architect，只读）：没有阻塞合并的问题。审查者自己跑了 `go test -race ./cache ./server ./internal/...`，退出码 0，确认 4 个 Redis 测试实际执行，没有被跳过。确认无误的部分：
- 重写列表只会丢掉结构体里已经没有的字段，返回播放列表时按来源与 ID 派生地址，不读它们；
- `TxPipelined` 用法正确，空列表跳过 `ZADD`；
- 前端所有 POST/PUT/DELETE 调用都能路由到处理函数，没有第二个落到兜底路由的；
- `fetchPlaylist` 的其余 4 个调用方忽略返回值，不受影响。

提出的问题与处理：
1. 中，这次修复之后才能触发：听歌模式下，"打乱"会把房间切到房主的个人歌。
   - 进入听歌模式时播放器的列表被清空，"打乱"不可用。但"添加全部"之后 `fetchPlaylist` 把个人列表写回了播放器显示的列表，"打乱"随即可用。
   - `handleShuffleNext` 直接 `playTrack`，不像 `handleNext` 那样先判断是否在听歌模式。房主点了以后，`RoomView` 立即上报新歌，全房间切走。
   - 以前 PUT 拿 404，走不到 `playTrack`。
   - 根因修复：听歌模式下 `fetchPlaylist` 取回的列表写进进房前的快照，退出时恢复，不替换播放器显示的列表。
   - 另外：`handleShuffleNext` 在听歌模式下直接返回。重新加入仍在听歌模式的房间时，播放器仍显示个人列表，"打乱"可以点。
   - 新增 e2e"听歌模式下点添加全部：个人播放列表写进进房前的快照，不显示在播放器里，打乱不可用；离开房间后恢复出来"。修复前失败：听歌模式下播放器显示 2 首个人歌，"打乱"可用。
   - 听歌模式下个人播放列表的其余不一致记为 T-WEB-29：去重查不到、"已在列表里"的显示、删后切歌会切房间的歌。
2. 低到中：先读后写有并发丢失。打乱或删歌后的重新编号读完列表、提交之前，另一个请求加的歌会被清掉。不比以前差：窗口从"清空加逐条写入"缩短到"读到提交"。记为 T-REL-10，附审查建议的 `WATCH` 方案。
3. 低：`handleShuffleNext` 在两次请求之后读的是点击那一刻的当前歌。请求期间若自动切到下一首，会接着旧歌往后找。已改为读 `playerStateRef`。
4. 低：`testredis` 启动 redis-server 失败时，只能看到"5 秒内没有就绪"。已改为收集 redis-server 的输出，失败时先结束进程、再一并打印。先占端口再释放、再交给 redis-server 之间有被抢占的窗口，这一点保留，失败时能从输出里看出原因。
5. 审查顺带提到："打乱"会立即切到下一首，暂停中也会开始播放。这沿用了旧代码的意图，没有改。

**验证**（本机 macOS，负载 4.0–4.2）：`make check` 退出码 0，e2e 36/36 通过。`cache`、`server` 包的 4 个 Redis 测试用本机启动的 `redis-server` 实际运行。
**未验证**：真实后端上的打乱（只在测试路由与真实 Redis 上验证）；CI 上共用 Redis 的运行（`TEST_REDIS_ADDR` 分支本机没有跑）。

## 批次 47：删歌与打乱经过同一个带 WATCH 的整体重写（2026-12-24）

**问题**（T-REL-10，批次 46 审查指出）：
- 删歌后的重新编号和打乱都是先读列表、再在事务里整体重写。读到提交之间另一个请求加的歌会被清掉，加歌请求却返回成功。
- 快速连删两首时，第一次删除后的重新编号可能把第二首写回去。
- 删歌本身有三个特殊情况：
  - 按 Redis 里原样的成员 `ZREM`（旧数据带已删除字段，重新序列化后字节不同）；
  - 删除条数为 0 时报"被并发删除"；
  - 只有删的不是最后一首才重新编号。

**改动**（`cache/playlist_cache.go`）：
- 新增 `updatePlaylist(ctx, userID, change)`：
  - 在 `WATCH playlist:<userID>` 下读出列表，交给 `change`，按返回的顺序在一个 `MULTI/EXEC` 里 `DEL` 加 `ZADD`，位置从 0 编号；
  - 读到提交之间列表被改过，`EXEC` 不执行，go-redis 返回 `redis.TxFailedErr`。这时从头重读，最多试 3 次（`playlistUpdateAttempts`），仍失败就返回错误，处理函数回 500。
- `RemoveTrackFromPlaylist`：在列表里按来源与 ID 找到第一首匹配的歌，去掉后整体重写；找不到时报错，不写入。上面三个特殊情况连同 `reorderPlaylist`、`writePlaylist` 一并删除。
- `ShufflePlaylist`：在 `change` 里 `rand.Shuffle`。
- `GetPlaylist` 与 `updatePlaylist` 共用 `readPlaylist(ctx, redis.Cmdable, key)`。
- `AddTrackToPlaylist` 去掉了永远不成立的 `redis.Nil` 判断（`ZRANGEBYSCORE` 对不存在的键返回空数组），新歌位置写成"现有最大位置加 1"的一个循环。

**行为变化**：
- 删的是最后一首、打乱只有一首的列表时，也会整体重写，过期时间被去掉（以前保留）。已并入 T-DB-03 待确认。
- 删歌会把列表里其余的旧成员重写成当前结构，丢掉结构体里已经没有的字段。打乱从批次 46 起就是这样；返回播放列表时不读这些字段。

**未处理**：两首歌同时加入仍可能拿到相同位置。两首都在，相对顺序不定。

**测试**（真实 Redis）：
- `TestUpdatePlaylistRetriesWhenPlaylistChangesConcurrently`：`change` 第一次被调用时用另一条连接加一首歌，要求 `change` 被调用 2 次，最终倒序结果包含新歌。
- `TestUpdatePlaylistGivesUpWhenPlaylistKeepsChanging`：每次 `change` 都加一首歌并返回空列表，要求返回 `redis.TxFailedErr`、尝试 3 次，且清空列表的重写一次也没有提交（剩 3 首）。
- 原有的删歌、旧成员删除、打乱 3 个测试不改断言，继续通过。

**变异**，都被抓住：
- 不 `WATCH` 键：两个新测试失败（`change` 只调用 1 次；列表一直变也不报错）；
- 不重试：两个新测试失败；
- 不重新编号（按旧位置作分数）：打乱测试与重试测试失败；
- 删歌只比 ID 不比来源：删歌测试失败。
- 包装重写错误时误用 `%v`（重试判断失效）：两个新测试失败。

**独立审查**（general-purpose，只读）：没有发现这次改动引入的正确性问题。审查者对照 go-redis v8.11.5 源码确认：
- `EXEC` 返回 nil 时，`TxFailedErr` 不经包装从 `Client.Watch` 返回，`errors.Is` 能匹配；
- `Watch` 期间占用一条固定连接，连接坏掉时不会换一条没有 `WATCH` 的连接去执行 `EXEC`；
- 每次尝试都重新分配切片，`slices.Delete`、`rand.Shuffle` 原地修改不会串到下一次；
- 旧代码的 `redis.Nil` 分支本来就走不到，空列表时新旧代码都返回 nil，处理函数转成空数组。

审查者还在本机跑了 `go test -race -count=1 -run Playlist -v ./cache`（退出码 0），并用 `go test -overlay` 复现了去掉 `WATCH`、只试 1 次两个变异，都被抓住。

提出的问题与处理：
1. 小回退：删最后一首、打乱只有一首的列表时，过期时间被去掉。已写进上面的"行为变化"，并入 T-DB-03。
2. 小问题：重写失败的错误少了 `failed to rewrite playlist` 前缀。已用 `%w` 补上，变异确认包装后重试判断仍然有效。
3. 新的失败方式："添加全部"逐首加歌期间，同一用户的打乱或删歌可能试满 3 次后返回 500。以前返回成功但丢歌。记为 T-PERF-09："添加全部"改为一次整体写入，等 T-DB-03 定下过期时间再做。
4. 改动前就有：两首歌同时加入可能拿到相同位置。已写进上面的"未处理"。

**验证**（本机 macOS，负载 3.6–4.0）：
- `make check` 退出码 0，e2e 36/36 通过，`cache` 包的 5 个 Redis 测试用本机启动的 `redis-server` 实际运行；
- 补上错误前缀后，`go test -race -count=1 -run Playlist ./cache` 退出码 0。

**未验证**：真实后端上同一用户多个标签页的并发操作；CI 上共用 Redis 的运行。

## 批次 48：房间歌单与个人播放列表共用一份存储，改动后广播完整歌单（2026-12-24）

**问题**（T-ROOM-02，另有一处同源问题在本批发现）：
- 房间歌单删歌后位置不压缩，加歌以 `ZCARD` 作分数。删后再加会出现同分，Redis 同分时按成员 JSON 字典序排。
  - 旧代码实测：[a, b, c] 删 b 后加 d（songId `netease_1`），服务端是 `[a@0 d@2 c@2]`，前端按追加顺序显示 [a, c, d]。
  - 后果：预热的下一首与前端切到的不同。
- 增量广播 `song_add` 发的是 `SongData`，位置为 0 时 `omitempty` 省掉。前端追加的这首歌 `position` 为空，点删除发出的是 `{"position": undefined}`，序列化后为 `{}`。服务端按位置 0 删掉第一首，再广播 `song_del` 位置 0，所有人都删掉第一首。点的那首还留着，直到刷新。
- 房间歌单的排序用非事务的管道"先读、再清空、再逐条写入"，中途读到的是空的或残缺的歌单。
- 个人播放列表（批次 47）与房间歌单是同一种数据结构（`PlaylistItem` JSON 的有序集合，分数为位置），读写却各写一套，规则也不同：房间读取时跳过解析失败的成员，个人则报错。

**改动**：
- 新文件 `cache/playlist_store.go`：`playlistStore{client, key, ttl}`，两种歌单共用。
  - `read`：按播放顺序读出，空歌单是空数组。
  - `update(change)`：批次 47 的带 `WATCH` 的整体重写，位置从 0 编号，返回写入的歌单。`ttl` 非 0 时在同一事务里重设过期时间。
- 个人播放列表：`personalPlaylist(userID)`，`ttl` 为 0，行为与批次 47 相同。
- 房间歌单：`roomPlaylist(roomID)`，`ttl` 为 `roomTTL`（24 小时）。
  - `AddToRoomPlaylist`：追加到末尾。
  - `RemoveFromRoomPlaylist`：按存下的位置找。改动前写入的歌单位置可能不连续，不能当下标用。删歌也会重设过期时间，以前不会。
  - `ReorderRoomPlaylist`：与前端拖拽的 `splice` 相同。
  - 三个函数都返回写入后的歌单。
  - 读取时成员解析失败改为报错，与个人播放列表一致。成员都由同一个结构体序列化写入。
- `RoomManager` 的 `AddSong`、`RemoveSong`、`ReorderPlaylist` 经过 `changePlaylist`：在 `playlistMu` 下完成改动，成功后把写入的完整歌单作为 `playlist` 消息发给全房间。
  - 这个消息类型以前定义了但从未发送，前端一直有处理。
  - 它替代 `song_add`、`song_del`、`playlist_reorder` 三种增量广播。
  - `broadcastSongAdd`、`broadcastSongRemove`、`broadcastPlaylistReorder` 删除。
- 前端 `RoomContext` 以服务端发来的歌单为准。
  - 收到 `song_add`、`song_del`、`playlist_reorder` 时不再自己推算，改为重新取一次房间歌单（`fetchRoomPlaylist`，与进房时共用）。这只为前端先于后端上线的那段时间，后端上线后删除（T-ROOM-04）。
  - 删歌与拖拽排序的消息加上这首歌的 `songId`：`song_del {position, songId}`、`playlist_reorder {fromIndex, toIndex, songId}`。
  - 拖拽排序仍先在本地调整，随后被服务端歌单覆盖。
- 删歌与排序的 `songId` 校验（`cache/room_cache.go`）：每次删歌都重新编号，发起者看到的歌单若已被别人改过，同一个位置上可能已是另一首。`songId` 对不上就报错、不动。旧版前端不带 `songId`，只按位置找。
- `song_play` 直接用 `AddSong` 返回的歌单取刚加的歌。以前加完另读一次歌单、取最后一首，期间别人加的歌会被当成这首（改动前就有）。
- `GetPlaylistHandler` 里 `playlist == nil` 的判断删除，`read` 不再返回 nil。
- 房间歌单的删除按钮加上 `title`、`aria-label`（"从房间歌单移除"）。

**混合版本**：前端合并后用 scp 直接发布，后端要先构建镜像，所以前端几乎一定先上线。
- 新前端配旧后端：旧后端只发增量消息，前端收到就重新取歌单，与服务端一致。e2e 覆盖。
- 旧前端配新后端：旧前端本来就处理 `playlist`（只是以前从没收到过）。已用第 1 轮审查前的版本验证（当时只发完整歌单）。旧前端发的 `song_del` 不带 `songId`，服务端只按位置删，与以前相同。

**测试**（Go 测试都用真实 Redis）：
- `TestPlaylistChangesBroadcastFullPlaylist`（`core/room`）：真实的 `RoomHub`、`RoomCache` 与 `RoomManager`，房主依次加 3 首、删位置 1、加 d、把第 2 首移到最前。
  - 每一步都要收到 `playlist` 广播，内容依次为 `[a@0 b@1 c@2]`、`[a@0 c@1]`、`[a@0 c@1 d@2]`、`[d@0 a@1 c@2]`；
  - 存下的歌单与最后一次广播相同。
  - 删歌时 `songId` 与位置上的歌不同，要报错且不广播。
- `TestConcurrentAddSongBroadcastsInCommitOrder`（`core/room`）：20 个协程同时加歌，每首都要加进去；收到的 20 条广播一条比一条多一首；最后一条与存下的歌单相同。
- `TestRemoveFromRoomPlaylistMatchesStoredPositionAndSong`（`cache`）：写入位置为 0、2、3 的旧歌单。
  - 删位置 1 要报错，不能按下标删掉位置 2 的歌；
  - 位置 3 配不上的 `songId` 要报错；
  - 删位置 2 后为 `[x@0 z@1]`，过期时间重设为 24 小时；
  - 不带 `songId` 时只按位置删。
- `TestReorderRoomPlaylistChecksMovedSong`（`cache`）：`songId` 对不上第 `fromIndex` 首时报错；对上时得到 `[b@0 c@1 a@2]`。
- 旧代码复现：用 `go test -overlay` 换回旧的 `room_cache.go`，删后再加得到 `[a@0 d@2 c@2]`。
- e2e 新增"房间歌单：按服务端发来的完整歌单显示，删除时发送这首歌的位置与 songId；旧版后端的增量消息让前端重新取歌单"。
  - 推送 3 首的 `playlist` 后显示 3 首；点新加那首的删除，发出 `song_del {position: 2, songId: "netease_4"}`；推送 2 首后显示 2 首。
  - 推送旧版 `song_add`、`song_del` 后，各重新取一次歌单，按取到的显示。
  - HEAD 与第 1 轮的前端都失败：发出的是 `{"position":2}`。最终代码去掉重新取歌单后失败：收到 `song_add` 后等不到 3 首。

**变异**，都被抓住：
- 删歌后不广播：等不到广播；
- 删歌按下标而不是存下的位置：位置 1 被当成下标删掉了 y；
- 房间歌单不设过期时间：过期时间为 -1；
- 排序插到错误位置：得到 `[a@0 d@1 c@2]`；
- 改动后仍发增量 `song_add`：收到的类型不是 `playlist`；
- 去掉 `playlistMu`：并发用例 5 次都失败，有一首加歌试满 3 次 `WATCH` 后报错；
- 删歌不校验 `songId`：两个测试失败；排序不校验：排序测试失败；
- 不带 `songId` 时也要求匹配：旧版前端按位置删除失败。

**独立审查**（general-purpose，只读）：审查者跑了 `go test -race -count=1 -run Playlist -v ./cache ./core/room` 与新 e2e，都通过。确认空歌单在 HTTP 与 WS 里都是 `[]`；预热与前端切歌按 `songId` 找歌，不受影响。提出的问题与处理：
1. 中，部署顺序：前端用 scp 发布，几乎一定先于后端镜像上线；新前端配旧后端时，歌单停在进房时那份。已修复：收到旧的增量消息就重新取歌单，后端上线后删除（T-ROOM-04）。
2. 中低，并发删错歌：每次删歌都重新编号，别人刚删过时，按位置删会删到另一首。改动前不重新编号，不会这样。已修复：删歌与排序带上 `songId` 校验。
3. 低，广播乱序：两次改动从提交到写进广播通道之间没有串行，后提交的那份可能先到。已修复：`RoomManager` 的 `playlistMu` 把改动与广播串在一起。hub 是进程内单实例，所以一把锁就够。
4. 低，同时写入超过 3 个时加歌失败，WS 加歌忽略错误、前端照样提示已添加。同一进程内已由 `playlistMu` 串行，不再在 `WATCH` 上冲突。并发测试去掉锁时就复现了这个失败。
5. nit，发起拖拽的人界面会闪回：连续两次拖拽时，第一份回显会短暂打回。保留，下一份到达即恢复。
6. 改动前就有，`song_play` 播错歌：已修复，见上。
7. nit，e2e 在 HEAD 上也会通过：已扩展，见上，HEAD 与第 1 轮都失败。
8. nit：`playlist == nil` 判断已删除；读房间歌单遇到坏成员改为报错，成员都由 Go 序列化写入，风险可以忽略。

**未处理**：
- 多个后端进程时 `playlistMu` 只管本进程。目前部署是单实例（hub 也是进程内的）。
- 拖拽排序的闪回（见审查第 5 条）。

**验证**（本机 macOS，负载约 4）：`make check` 退出码 0，e2e 37/37 通过；`cache`、`core/room` 包的 Redis 测试用本机启动的 `redis-server` 实际运行。
**未验证**：真实后端上多人同时改房间歌单；前端先于后端上线的真实部署过程（只用替身后端推送旧版增量消息验证）；CI 上共用 Redis 的运行。

## 批次 49：个人播放列表的拖拽排序保存到服务端（2026-12-24）

**问题**（T-WEB-28，批次 45 发现）：播放列表面板里拖拽排序只改本地状态。刷新或换设备后回到服务端的顺序；"下一首"在本页按拖动后的顺序走，在别处按服务端的顺序走。批次 46 删掉了按不带来源的 ID 排序的旧接口，服务端一直没有排序接口。

**方案**：一次拖拽就是"把这首歌移到第 N 首"。

- 接口：`PUT /api/playlist?trackId=<ID>&position=N`（网易云歌曲用 `neteaseId`），与删歌指定歌曲的方式相同。
- 选它而不是"提交完整顺序"：按来源与 ID 找歌，期间别的标签页加了或删了歌，动的仍是这一首，别人刚加的歌不会因为不在提交的顺序里而被排到奇怪的位置。代价是并发时目标位置可能偏一两位。
- `?shuffle=true` 不变，其余 PUT 仍为 400。

**改动**：
- `cache.MovePlaylistItem`：经批次 47 的带 `WATCH` 的整体重写，按来源与 ID 找到歌，移到第 N 首，超出列表时移到最后，不在列表里报错。
- `MovePlaylistItemHandler`：`position` 不是非负整数时 400，与删歌一样，找不到歌时 500。
- 删歌与排序都要从查询参数里认歌，解析收成 `streamFromQuery`；前端拼接收成 `utils/stream.ts` 的 `playlistStreamQuery`。
- 前端 `movePlaylistItem(from, to)` 取代 `updatePlaylist(newPlaylist)`。
  - 先在本地调整，再发请求；401 时登出；其余失败时提示"调整播放列表顺序失败"，并重新取服务端的列表。
  - 排序请求依次发出（`playlistMoveQueueRef`）。每次带的是绝对位置，两次移动交换先后结果不同。失败后重新取列表也排在队尾，等已排队的请求生效后再取，否则后面那些请求生效后界面又对不上。
  - 本地调整按这首歌的来源与 ID 找它，被拖动的歌取自 `playerStateRef`，不用渲染时闭包里的列表。
  - 听歌模式下不动，与打乱相同。此时面板若显示个人列表（重新加入仍在听歌模式的房间），退出时恢复的是进房前的快照。
  - 桌面拖拽与触摸拖拽原来各自 `splice` 一遍，现在都只调用它。
- 个人模式的下一首、上一首、随机播放与歌曲结束后的切歌，改为按来源与 ID 找当前歌（`currentPersonalIndex`）。
  - 以前用当前歌开始播放时记下的 `position`，拖动、删歌、打乱后列表重新编号，它就过时了（改动前就有，排序持久化后更容易遇到）。
  - 例：正在放第 1 首，把第 3 首拖到最前，放完后按位置 0 找下一首，找到的是重新编号后位置 1 的自己，重放一遍。
  - 歌曲结束后的切歌原来按播放模式把下一首的规则又写了一遍，现在除单曲循环外都交给 `handlePersonalNext`，没有下一首时停下。
- 听歌模式下只有房主在歌结束时切到房间歌单的下一首（改动前就有的问题，整理歌曲结束的处理时发现）。
  - 以前非房主会落到个人模式的规则里：有切歌权限的成员会切房间的歌并广播，与房主各切一次，房间跳过一首；单曲循环的成员会自己重放房间的歌。
- e2e 替身接口：可以指定 `status` 与 `delay`（推迟应答），三者都能按请求方法应答。带令牌的跨源请求会先发 OPTIONS 预检，也会经过替身。拖拽事件收成 `dragPlaylistRow`；`openPlaylistAndClickFirst` 可以带替身接口。

**测试**：
- `TestMovePlaylistItemMatchesSourceAndID`（真实 Redis）：本地曲目 5、网易云歌曲 5、本地曲目 7。
  - 把网易云歌曲 5 移到最前，本地曲目 5 不动；
  - 把本地曲目 5 移到位置 99，排到最后并重新编号；
  - 移动不在列表里的网易云歌曲 7 报错。
- `TestPlaylistPutIsRouted`（原 `TestPlaylistShuffleIsRouted`）：打乱 200；6 种缺参数、参数非法、负数位置的 PUT 都是 400；`?neteaseId=1&position=0` 200，并且真的把它移到最前；不在列表里的歌 500。
- e2e 新增"播放列表：拖动排序后让服务端按来源与 ID 移这首歌；服务端失败时提示，并恢复成服务端的顺序"。
  - 在面板里把第 3 首（网易云歌曲 4）拖到第 1 首。每个拖拽事件之间让出一帧，与真实拖动一样，React 先提交 `dragstart` 记下的被拖动项，`drop` 才读得到。
  - 成功时只发一次 `?neteaseId=4&position=0`，面板按拖动后的顺序显示，半秒后仍然如此。
  - 服务端回 500 时提示失败，PUT 之后重新取一次列表，面板恢复成服务端的顺序。
  - 断言读面板的 DOM 顺序。localStorage 里的播放器状态每秒才保存一次，读它会在"恢复"这一步误判通过（第一版就是这样放过了"失败不恢复"的变异）。
  - HEAD 的前端失败：拖动后不发请求。
- e2e 新增"播放列表：连续拖动两次，第二次的请求等第一次应答后才发出"：替身对第一次排序请求晚 1.5 秒应答。要求两次请求依次是移动网易云 4、网易云 2，间隔至少 1.4 秒，面板顺序为 [网易云 2, 网易云 4, 本地 3]。
- e2e 新增"播放列表：拖动后当前歌放完，按拖动后的顺序接下一首，不重放当前歌"：正在放本地歌 1（3 秒），把第 3 首拖到最前。放完后要接本地歌 3，本地歌 1 只加载一次。
  - 审查前的代码先重放一遍本地歌 1，第二遍放完才接上本地歌 3，正好在超时之内，只看"接上了没有"会误判通过。所以加了"只加载一次"的断言，审查前的代码因此失败（加载 2 次）。
- e2e 新增"房间模式：有切歌权限的成员的歌结束后不自己切歌，等房主的切歌消息"：个人列表里本地歌 1 后面还有一首，进入听歌模式（有切歌权限，不是房主）。
  - 在面板里拖动不发请求、顺序不变；
  - 歌放完 5 秒内不派发切歌事件，当前歌不变。
  - 审查前的代码失败：派发了切歌 `["2"]`。

**变异**，都被抓住：
- 前端：失败后不重新取列表；不先在本地调整；请求里发拖动前的位置；排序请求不排队（间隔 60ms）；听歌模式下照样拖（发出了排序请求）；听歌模式下非房主照旧走个人规则（切到了个人列表的下一首）。
- 后端：只比 ID 不比来源（两个测试失败）；位置超出列表时不夹到末尾（panic）；不拒绝负数位置（panic）。

**独立审查**（general-purpose，只读）：没有阻止合并的 bug。审查者跑了 `go test -race`、`go vet`、`yarn typecheck`，新 e2e 连跑 5 次都通过，全量 e2e 38 个通过。确认无误的部分：
- 面板直接按 `playerState.playlist` 渲染，前端与服务端都是"先删后插、超出就放到末尾"，下标语义一致；
- 进入听歌模式时列表清空，不会拿房间列表的下标去改个人列表；
- `url.Values.Has` 从 Go 1.17 起可用；仓库里没有别的 PUT 调用方；
- 替身接口多传一个参数不影响已有用例。

提出的问题与处理：
1. 低：连续快速拖动时，两个 PUT 并发发出，到达服务端的顺序颠倒就与界面不一致；失败触发的重新取列表可能盖掉第二次的本地调整。已修复：请求排队，失败后的重新取列表排在队尾。
2. 低：重新加入仍在听歌模式的房间时，面板显示个人列表，可以拖；成功时退出听歌模式会恢复旧快照，失败时界面停在错误的顺序。已修复：听歌模式下不动。
3. 改动前就有，这次更容易遇到：拖动后"下一首"用过时的 `position`，会重放当前歌。已修复：按来源与 ID 找当前歌，随机播放与歌曲结束后的切歌一并改。整理歌曲结束的处理时，另发现并修复了听歌模式下非房主也切歌的问题（见上）。
4. nit：被拖动的歌取自渲染时的闭包，本地调整用的是 `prev`。已改为从 `playerStateRef` 取歌，本地调整按这首歌找位置。

**验证**（本机 macOS，负载 3.6–4.2）：`make check` 退出码 0，e2e 41/41 通过；`cache`、`server` 包的 Redis 测试用本机启动的 `redis-server` 实际运行。
**未验证**：真实后端上的拖拽排序与多标签页同时排序；触摸拖拽（只验证了桌面拖拽，两者调用同一个 `movePlaylistItem`）；CI 上共用 Redis 的运行。


## 批次 50：个人播放列表只有一份状态，听歌模式不再清空它（2026-12-24）

**问题**（T-WEB-29，批次 46 审查发现）：进入听歌模式时，个人播放列表被存进"进房前的快照"，`playerState.playlist` 清空；退出时再拿快照恢复。听歌模式期间个人列表有两份，读的地方都读到了空的那份：
- Bot 页、歌曲卡片、曲库列表看不出歌已在个人列表里，按钮显示"添加"；
- `addToPlaylist` 的去重查不到，同一首歌会再加一次；
- 删个人列表里的歌时，若它恰好与房间正在放的是同一首，`removeFromPlaylist` 会调用 `handleNext`，切走房间的歌（房主会广播给全房间）。

另外两条进入路径的表现不同：从房间页进入时清空列表；重新加入仍在听歌模式的房间时只存快照、不清空，面板继续显示个人列表，可以点歌、拖动。批次 46 为此给 `fetchPlaylist` 加了"听歌模式下写进快照"的分支，批次 49 给拖拽加了听歌模式的守卫，都是这份重复状态带来的特殊情况。

**改动**（`web/ui/src/contexts/PlayerContext.tsx`、`components/player/Player.tsx`）：
- `playerState.playlist` 始终就是个人播放列表。
  - 进房前的快照只存当前歌与进度（`PersonalSnapshot{track, progress}`）。
  - 进入听歌模式只卸下个人歌曲的音源、清空当前歌；退出时恢复当前歌与进度，列表不动。
- `fetchPlaylist` 去掉"听歌模式下写进快照"的分支，取回的列表总是写进状态。
- 渲染用的 `roomSkip` 改为 `roomMode: {canSkip} | null`，并新增 `isListenMode` 导出。面板在听歌模式下不显示个人列表，两条进入路径的表现因此一致。从房间页进入时看到的和以前一样（空列表、打乱不可用、"添加全部"照常加进个人列表）。
- `removeFromPlaylist` 只在个人模式下删的是当前歌时切下一首。
- 拖拽排序去掉听歌模式的守卫：面板此时没有可拖的行，个人列表也不再有退出时被快照覆盖的问题。

**测试**：
- e2e 新增"听歌模式下 Bot 页按个人播放列表判断歌在不在列表里；删掉与房间正在放的同一首歌，不切房间的歌"。经房间页进入听歌模式（`enterRoomMode` 这条路径），房间切到网易云歌曲 2，它也在个人列表里。在应用内切到 Bot 页搜它：
  - 按钮要显示为"从播放列表移除"；
  - 点击后只发 `DELETE ?neteaseId=2`；
  - 1.5 秒内不发切歌消息，房间的歌不变。
  - HEAD 的前端失败：按钮显示的是添加。
- 批次 46 的"听歌模式下点添加全部"改为断言面板里没有行、打乱不可用，不再读 localStorage 里的列表长度。现在听歌模式下 localStorage 里存的也是个人列表。
- 批次 49 的成员用例：重新加入路径下，面板不显示个人列表。

**变异**，都被抓住：
- 删后切歌不看是否在听歌模式：发出了切歌（`["1"]`）；
- 听歌模式下面板照样显示个人列表：面板 2 行，打乱可用。
- 退出听歌模式时不恢复当前歌：离开房间后当前歌没有变回进房前的。

**没被抓住的变异**：退出听歌模式时不调用 `refreshRoomMode`。原因是行为判断都读 `personalSnapshotRef`，`roomMode` 只影响渲染。切换模式的 POST 成功后，RoomContext 立即派发 `room-playlist-update`，其中又调用一次 `refreshRoomMode`。这个变异只在 POST 返回前让面板继续显示"听歌模式"，属于冗余覆盖，所以没有为这段时间单独写测试。

**独立审查**（general-purpose，只读）：没有产品 bug。提出的问题与处理：
1. 批次 46 的"添加全部"用例改动后变弱，而且自己写了一遍加入房间的流程。已改为使用 `openListeningRoom`，断言面板里没有行、打乱不可用、显示提示；离开后按 DOM 断言面板显示取回的最新列表，当前歌恢复。
2. 体验：听歌模式下面板空着，用户看不出原因。已加提示"听歌模式下播放跟随房间歌单，个人播放列表在离开听歌模式后显示"。
3. 格式：本批次补丁吃掉了 `handleRoomPlaylistUpdateRef =` 后面的空格；批次 49 丢了 `// 个人播放列表 - 下一首` 的缩进。都已修复，补丁工具也已改成只容忍行间的尾随空白。
4. 记录：T-WEB-28 的描述提到的听歌模式守卫本批次已删除，已在任务池里注明。

**验证**（本机 macOS，负载约 4）：`make check` 退出码 0，e2e 42/42 通过。
**未验证**：真实后端；重新加入听歌模式房间时的真实 WebSocket 时序；多标签页同时修改个人列表。


## 批次 51：AI 聊天的流式回复不重复、不丢歌曲卡片，连接只有一个写者（2026-12-24）

**来源**：批次 50 之后做了一轮前后端熵扫描（两个只读子代理，一个看后端，一个看前端）。逐条对照代码核实后，新增 19 项任务写进任务池：
- 安全：T-SEC-10、T-SEC-11；
- 稳定性：T-REL-11 至 T-REL-15；
- 结构：T-ROOM-05、T-NET-04、T-DEAD-03；
- 前端：T-WEB-30 至 T-WEB-38。

标"待核实"的几项还没有沿代码路径读完。本批次处理其中唯一的 P0 稳定性问题 T-REL-11。

**问题**（`server/chat_handler.go`，`core/agent/music_agent.go`）：模型按提示词在回复末尾写 `<search_music>歌名 歌手</search_music>` 请求搜歌。
1. **正文重复，夹着标签残片**：流式转发时，一旦累积文本里出现完整的标签，就把"去掉标签后的累积全文"作为一段 `content` 再发一次。前端逐段拼接，而此前标签的各个碎片已经原样发出，所以用户看到的是"前文 + `<search_music>稻香 周` + 前文"。刷新后读聊天记录才是对的。
2. **歌曲卡片多半丢失**：搜歌放在协程里跑，主流程不等它，直接读结果、存库、发 `end`。标签在回复末尾，流几乎总是先结束，所以存进库的消息没有歌。`songs` 晚于 `end` 到达时，前端把它暂存起来，下一次 `start` 时清空。
3. **并发写同一个连接**：`pingLoop`、`timeoutWatcher`、搜歌协程与主协程都往同一个 gorilla 连接写。gorilla 检测到并发写会 panic，panic 发生在非 handler 协程里，会让整个进程退出。
4. **回退后回复为空**：流式请求失败时回退到非流式请求，但回退得到的回复不经回调发出，前端显示一个空回复。

**改动**：
- 新增 `core/agent/reply.go`，其中的 `Reply` 负责标签协议，替代 `ParseSearchMusic`：
  - `Add(chunk)` 返回现在可以给用户看的部分。结尾可能是标签开头的部分先扣下；出现标签开头后，后面的内容不再转发。
  - `Finish()` 返回剩下的可见文本与第一个标签里的搜索词。
  - `Text()` 是存进聊天记录的回复。
  - 标签被拆在任意位置，用户看到的拼起来都等于去掉标签后的回复。
- `ChatStream` 只返回错误，回复的全部内容就是经回调发出的各段：
  - 没有发出过任何内容（流式失败或为空）时，回退到非流式请求，整段经回调发出；
  - 已经发出过内容，就不再换成另一次请求的回复。
  - `chatStreamInternal` 里只为日志存在的全文 `strings.Builder` 改为字节计数。
- `handleChatMessage` 的回复顺序固定为 `start`、`content`（若干段）、`songs`（有结果时）、`end`。搜歌在流结束后同步进行，歌曲卡片随回复一起存库。
  - 删掉流中检测、搜歌协程、兜底解析、对已经只搜一首的结果再截断等逻辑。
  - 写入统一经过 `chatConn`：一把锁串行化，ping 改用可以并发调用的 `WriteControl`。
  - `timeoutWatcher` 的 `softNotified` 标志删掉：软超时是一次性的 `Timer`，不会触发第二次。
- 流式回复中途失败（已经发出部分内容）时：
  - 以前回退到另一次非流式请求，用户看到半截回复，存进库的却是另一份完整回复；
  - 现在把用户已经看到的半截回复收尾（`end`）并存库，再发错误。扣下的内容可能是半截标签，不补发，也不搜歌。
- 标签正则加 `(?s)`：搜索词里有换行时，以前整个标签原样留给用户，也不搜歌（改动前就存在）。
- 读超时改为从处理完一条消息算起。处理期间（模型回复加同步搜歌，可能超过 60 秒）不读连接，pong 也得不到处理；以前从收到消息算起，处理一长，下一次读就直接超时断开。
- 超时提示的两个时长放进 `ChatHandler`，测试可以调短。
- `ChatMessageWithSongs` 的 `Content` 从来不赋值，改为 `ChatSongsMessage{Type, Songs}`。
- `architecture.md` 的聊天时序图、`claudedocs` 两份说明里的"实时触发搜索"按新流程改写。

**测试**：
- `core/agent/reply_test.go`：
  - 把一条带标签、标签后还有文字的回复在任意两个字节处切成三段，流中发出的都不含 `<`，拼起来等于去掉标签后的回复，搜索词正确；
  - 没有标签、不是标签的尖括号、结尾像标签开头、标签没闭合这四种情况；
  - `Text()` 去掉标签与首尾空白。
- `server/chat_handler_test.go`：经真实的 WebSocket 连接（`httptest` 加 gorilla 客户端，走 `authenticator.Require`）测试。替身有三个：本地的 OpenAI 兼容服务（流式时按 SSE 分段推送）；记录搜索词、搜索耗时 50ms 的音乐插件；内存里的聊天记录（本机的 `mysqld` 缺少动态库，起不来）。
  - 流式回复：标签被拆在三段里，标签后还有文字。断言如下：
    - 用户看到的正文是 `好的！推荐你听《稻香》，祝你开心`；
    - 消息顺序为 start、content…、songs、end；
    - 卡片带详情里的封面；
    - 按 `稻香 周杰伦` 只搜一次；
    - 聊天记录里的回复与用户看到的一致，并带着卡片；
    - 流式成功时不再发非流式请求（替身对非流式请求返回另一份回复，出现就失败）。
  - 回退：替身对流式请求返回 500，非流式回复照样发给用户（去掉标签），卡片在 `end` 之前到达。
  - HEAD 的代码两个都失败：
    - 正文为 `好的！推荐你听《稻香》<search_music>稻香 周好的！推荐你听《稻香》，祝你开心`；
    - 回退后的正文为空。

**变异**，8 个都被抓住：
- `Reply`：不扣下像标签开头的结尾；流中不在标签处停；结束时补发的部分不去标签；
- 处理器：`end` 先于歌曲卡片发出；存库不带卡片；卡片不取详情里的封面；
- `ChatStream`：回退时不把回复发给用户；已经发出内容仍然回退。

**独立审查**（general-purpose，只读）：`Reply`、写入串行化、协程生命周期都没有发现缺陷。审查者用 20 万组随机输入验证了 `Reply`：随机拼接标签、尖括号、中文、换行，在随机字符边界切段。结果是流中每段都不含标签、都是合法的 UTF-8，拼起来等于去掉标签的原文。提出的问题与处理：
1. 中：流中途失败时，已显示的文字消失，也不存库，下一轮历史里会有两条连续的用户消息。已修复，见上。
2. 低：`chatConn` 的锁、"已经发出内容就不再回退"这两条承诺都没有测试。已补测试，见下。
3. 低，改动前就存在：标签里有换行时不识别。已加 `(?s)`。
4. 低，改动前就存在，这次更容易触发：处理时间超过读超时就断开连接。已改为处理完再设读超时。
5. 很低，改动前就存在：计时器恰好与 `cancel` 同时触发时，`slow`/`timeout` 可能在 `end` 之后发出，前端会残留提示。没有修复，记录在这里。
6. 文档与注释过时（时序图、两份说明、测试里描述旧设计的注释、`ChatMessageWithSongs.Content`）。已更新。

**第一轮修复后补的测试**：
- `TestChatStreamFailureKeepsShownReply`：替身发三段（最后一段是半截标签）后断开连接。用户收到半截回复，在报错前收到 `end`；聊天记录里存的是这段半截回复；不发非流式请求，不搜歌。
- `TestChatSlowHintSharesTheConnection`：软超时调成 20ms，替身的第一段晚 200ms 到。先收到 `slow` 再收到回复。超时提示与回复由两个协程写同一条连接，`-race` 下检查两者是串行的。
- `reply_test.go`：标签里有换行；`Text()` 在 `Finish` 前后的含义。
- 这一轮的变异，5 个都被抓住：写入不加锁（`-race` 报数据竞争）；中途失败不收尾存库；`Text()` 取全部原文（存进去的是半截标签）；标签正则不跨行；已经发出内容仍然回退（10 秒内等不到错误）。

**没有测试覆盖**：
- 读超时从处理完算起：`pongWait` 是 60 秒，测试要等这么久，没有写。
- ping 改为 `WriteControl`：ping 间隔 54 秒，测试没有走到；gorilla v1.5.1 的文档写明 `WriteControl` 可以与其他方法并发调用。

**验证**（本机 macOS）：
- `COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make check`：退出码 0，e2e 42/42 通过。
- 与批次 52 的 `core/room/hub.go` 改动在同一个工作区里运行，两个批次分开提交。
- 审查前的版本单独跑过一次：退出码 0，e2e 42/42。

**未验证**：真实的模型接口与网易云搜索；真实的 MySQL 聊天记录；前端聊天页在真实后端上的显示（前端没有改，协议的消息类型与字段不变，`songs` 现在保证在 `end` 之前到达）。

## 批次 52：房间 WebSocket 一条消息一帧（2026-12-24）

**问题**（T-REL-12）：房间 `WritePump` 每发一条消息，会把发送队列里此刻积压的消息用换行接在同一帧里。前端 `RoomContext.handleWSMessage` 对整帧做一次 `JSON.parse`，几条消息拼在一起时解析失败，整帧只打一条日志就丢掉了。转让房主时连发的两条 `role_update` 会触发；网络慢、几条广播（`master_sync`、`playlist`、`pong`）挤在一起时也会。

**改动**（`core/room/hub.go`）：删掉合并逻辑，每条消息用一次 `WriteMessage` 单独成帧。前端不需要改。

**测试**：新增 `core/room/writepump_test.go` 的 `TestWritePumpSendsOneMessagePerFrame`，经真实的 WebSocket 连接（`httptest` 加 gorilla 客户端）测试：先在客户端的发送队列里积压三条消息，再启动 `WritePump`。客户端要收到三帧，每帧是一条完整的 JSON。HEAD 的代码失败：第一帧是三条消息用换行拼起来的。

**验证**（本机 macOS）：`COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make check` 退出码 0，e2e 42/42 通过（与批次 51 在同一次运行里验证）。
**未验证**：真实后端上房主转让、慢网络时的消息到达。

## 批次 53：房间 WebSocket 断线后真正重连，被替换后不重连；聊天助手卸载后不再连回（2026-12-24）

**问题**（T-WEB-30、T-WEB-31）：
1. **房间断线后的自动重连从不生效**：`attemptReconnect` 的依赖只有 `getReconnectDelay`，整个生命周期只创建一次，定时器里调用的是首次渲染时的 `connectWebSocket`。那时 `AuthProvider` 还没把登录态写进来（在 effect 里才写），函数一进来就因为没有 `currentUser`、`authToken` 返回。界面停在"连接断开，1 秒后重连 (1/10)"，倒计时走完也连不回去。只有切回标签页、网络恢复这两个处理拿到的是最新的 `connectWebSocket`，才能连上。
2. **修好第 1 条会暴露出另外两个问题**，原来被它掩盖：
   - `onclose` 判断要不要重连时，读的是建连那一刻闭包里的 `disconnectReason` 状态（总是 null）。后端用同一账号的新连接替换旧连接时，先发 `connection_state`（`reason: replaced_by_new_connection`），再关闭旧连接。旧标签页把这次关闭当成意外断线去重连，又把新标签页顶掉，两个标签页会互相顶来顶去。
   - 换新连接、离开房间时直接 `close()` 旧连接，旧连接的 `onclose` 要等关闭握手结束才异步触发。那时它会把连接标志改成未连接，清掉新连接的心跳定时器；如果房间号相同，还会发起重连，再把新连接换掉。
3. **聊天助手卸载后会重新连上**：`ChatChannel` 卸载时 `close()`，`onclose` 在 cleanup 之后才执行，闭包里还拿着令牌，3 秒后重新连上。每进出一次 Bot 页的聊天助手就多一条连接；登出后也会按旧令牌一直重连。

**改动**：
- 新增 `web/ui/src/utils/socket.ts` 的 `closeQuietly(ws)`：主动关闭不再需要的连接时，先摘掉四个回调再关闭。需要 `onclose` 照常处理的关闭（心跳超时后主动断开以触发重连）仍然直接调用 `ws.close()`。
- `RoomContext`：
  - 重连定时器经 `connectWebSocketRef` 调用最新的 `connectWebSocket`；
  - 断线原因记在 `closeReasonRef` 里。收到 `connection_state` 断开通知、心跳超时时写入，建新连接时清空，`onclose` 读它。`disconnectReason` 状态只用于显示。
  - `cleanup`（离开、解散、登出、房间消失）与 `connectWebSocket` 换新连接时，都用 `closeQuietly` 关闭旧连接。
- `ChatChannel`：卸载时用 `closeQuietly` 关闭。

**e2e 夹具**（`web/ui/e2e/harness.mjs`、`run.mjs`）：
- 夹具服务器新增 `wsOpened`，按顺序记录每次接受的 WebSocket 路径；
- 新增 `closeSockets(match, { abrupt })`：`abrupt` 时直接断开 TCP，浏览器看到 1006；否则与 gorilla 一样先写不带状态码的关闭帧再关闭，浏览器看到 1005。
- preview 服务器关闭前，先断开所有升级过的连接。代理的 WebSocket 由后端先关闭时，代理不会结束浏览器一侧的连接（那一侧暂停读取，读不到 EOF），`httpServer.close` 会一直等下去。第一版的"被替换"用例就卡在这里：用例本身通过了，整个进程却退不出。

**测试**（e2e 新增 3 个）：
- "房间连接意外断开：按退避自动重连，重连后只有一条连接"：直接断开房间连接，5 秒内要新开一条且只剩一条；再等 2.5 秒，仍然只新开过一条。HEAD 的前端失败：5 秒内没有重连。
- "本页的房间连接被同一账号的新连接替换：不再重连，提示在其他地方登录"：与后端 `RoomHub.registerClient` 一样，先发被替换的通知再关闭连接。页面要提示"您在其他地方登录"，3 秒内不新开连接。HEAD 的前端能通过（它本来就连不回去）。这个用例防的是修好重连之后，两个标签页互相顶掉。
- "离开聊天助手后不再连回聊天 WebSocket"：在 Bot 页打开聊天助手、连上 `/ws/chat` 后切到曲库页。连接要断开，4 秒内不再连回，前后只连过一次。HEAD 的前端失败：共连过 2 次。

**变异**：
- 被抓住：
  - 重连定时器直接调用 `connectWebSocket`：5 秒内没有重连；
  - `onclose` 读建连时的断线原因状态：被替换后又连回了房间；
  - 收到被替换通知时不记下原因：同上；
  - 聊天助手卸载时直接 `close()`：共连过 2 次。
- 没被抓住：
  - 换新连接时直接 `close()` 旧连接；
  - 离开房间时直接 `close()`。
  - 两者只在"旧连接的 `onclose` 晚于新连接建立"时出错，触发条件是：替换一条正在关闭的连接（心跳超时后标签页切回前台或网络恢复），或离开后在关闭握手完成前重新进房。e2e 里要延迟升级或等 30 秒心跳超时才能造出来，没有写稳定的用例。保留 `closeQuietly` 的理由是：所有主动关闭都走同一个函数。

**独立审查**（general-purpose，只读）：没有发现会造成重复连接，或迟到的回调改写新连接状态的路径。逐条核对过的路径：
- 登出时还有重连定时器没触发；
- 倒计时的 interval；
- `onerror`；
- 已连接时再进房；
- ChatChannel 在 `authToken` 变化时的 cleanup；
- 渲染期间给 ref 赋值（与 `PlayerContext` 的写法一致）。

提出的问题与处理：
1. 中：被替换后，标签页切回前台、网络恢复这两个处理照样会重连，于是"切到哪个标签页，哪个就接管"。HEAD 的切回前台处理本来就这样做（它拿到的是最新的 `connectWebSocket`），要不要改是产品选择，本批次保留。用例名改成"不当作断线自动重连"，以免读成"再也不会重连"。
2. 低，改动前就存在：心跳超时后用 `close()` 触发重连，链路真断时要等关闭握手超时。记为 T-WEB-40。
3. 低，这次新出现：被替换时连弹两条提示（`connection_state` 一条，`attemptReconnect` 又一条）。已删掉后一条。
4. 低：`onclose` 里按关闭码推算断线原因的几行是死代码。1000/1001 本来就不重连，`|| 'network_error'` 也取不到。已收成 `attemptReconnect(roomId, closeReasonRef.current ?? undefined)`。
5. 低：退避注释写"±20%"，按公式实际是 ±10%。注释与用例里的说明都已改正。
6. 改动前就存在，修好重连后才走得到：重连上之后不重新同步歌单与成员；断线期间房间被解散的话，前端会重试 10 次后停在"连接失败"。记为 T-WEB-39。

**验证**（本机 macOS）：
- 审查前的版本：`make check` 退出码 0，e2e 45/45。
- 审查修复后：与批次 54 在同一次 `COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make check` 里验证，退出码 0，e2e 45/45。

**未验证**：真实后端上的断线重连与多标签页替换；移动端浏览器的后台与前台切换。

## 批次 54：专辑接口只对主人开放，删除没有调用方的 4 条专辑路由（2026-12-24）

**问题**（T-SEC-10，P0）：前端在用的 4 个按 ID 访问的专辑接口都不读当前用户，任何登录用户按 ID 就能操作别人的专辑：
- `GET /api/albums/{id}`：查看别人的专辑；
- `DELETE /api/albums/{id}`：删除别人的专辑（`DELETE FROM albums WHERE id = ?`）；
- `GET /api/albums/{id}/tracks`：查看别人的曲目。这个 GET 还会给缺封面的曲目写回专辑封面，等于改写别人的曲目；
- `DELETE /api/albums/{id}/tracks/{track_id}`：把别人的曲目移出专辑。

只有上传接口检查了归属，而且返回的是 403。另有 4 条路由在前端没有调用方，其中两条同样不查归属：
- `GET /api/albums/user`：与 `GET /api/albums` 重复注册；
- `PUT /api/albums/{id}`；
- `POST /api/albums/{id}/tracks`；
- `PUT /api/albums/{id}/tracks/{track_id}/position`。

**改动**：
- `server/album_handler.go` 新增 `RegisterAlbumRoutes`，与 `RegisterPlaylistRoutes` 一样列出每条路由，`server.go` 改为调用它。
- 新增 `ownedAlbum(w, r, rawID)`：
  - 解析 ID，不合法写 400；
  - 取专辑，专辑不存在或属于别人都写 404，不区分两者，免得按 ID 探测别人的专辑；
  - 查看、删除、看曲目、移除曲目、上传这 5 个处理函数都经过它。
  - 上传接口对别人的专辑从 403 变为 404，前端只看 `response.ok`，不受影响。
- 删除 4 条无调用方的路由，以及只为它们存在的代码：处理函数 `UpdateAlbumHandler`、`AddTrackToAlbumHandler`、`UpdateTrackPositionHandler`；仓库方法 `UpdateAlbum`、`AddTrackToAlbum`、`UpdateTrackPosition`（接口与 MySQL 实现）。
- 保留下来的处理函数去掉了逐个重复的 ID 解析、路由已经限定的方法检查和冗长日志。专辑相关代码净减 439 行。

**测试**：新增 `server/album_routes_test.go` 的 `TestAlbumRoutesOnlyServeTheOwner`，经 `RegisterAlbumRoutes` 和真实的认证中间件访问，最后挂上与 `server.go` 相同的兜底路由；专辑数据用内存替身（本机的 `mysqld` 起不来）。
- 别人的 GET、GET 曲目、DELETE 曲目、DELETE 专辑、上传都是 404，专辑与曲目不变；
- 已删除的 3 条写接口落到兜底路由（404）；
- 主人照常可以：查看与看曲目 200；上传通过归属检查，因为没带文件返回 400；移除曲目、删除专辑 204，删除后数据确实没了。

**变异**，6 个都被抓住：5 个处理函数逐个换成不查归属的取专辑（各自对应的断言失败）；`ownedAlbum` 不比对主人。

**验证**（本机 macOS）：`COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make check` 退出码 0，e2e 45/45 通过（与批次 53 的审查修复在同一次运行里验证）。
**未验证**：真实 MySQL 上的删除（专辑曲目关联是否级联）；有没有前端以外的调用方用到已删除的 4 条路由（仓库里只有前端）。

## 批次 55：房间里的接口与 WebSocket 只对成员开放（2026-12-24）

**问题**（T-SEC-11，P1）：URL 带房间号的接口只校验登录，不校验是不是这个房间的成员。房间号只有 6 位、可以枚举，任何登录用户都能：
- `GET /api/rooms/{id}`、`/playlist`、`/playback`、`/messages`：读别人房间的成员、歌单、播放状态和聊天记录；
- 接入 `/ws/room/{id}`：`Connect` 在查不到成员时照样注册，之后能收全部广播，也能用 WS 的 `song_add` 往歌单加歌、发聊天消息；
- 只有 HTTP 加歌在处理函数里检查了成员身份，同一件事两条路径不一致。

另外，房间不存在时 `GET /api/rooms/{id}` 与 WS 握手回 404、存在时回 200 或 101，能据此探测哪些房间号有效。

**改动**（`server/room_handler.go`）：
- 新增 `memberOnly`：取当前用户，按 URL 里的 `room_id` 查 `IsMember`。查询出错回 500（日志带房间号与用户）；不是成员回 403 “您不是该房间的成员”。房间不存在也是“不是成员”，这些路由同样回 403。
- `RegisterRoomRoutes` 里所有带 `{room_id}` 的路由（4 个 GET、HTTP 加歌、WebSocket）都改用 `member(...)` 注册，成员校验在路由表里一处完成；WebSocket 在升级前就被拒绝，非成员的连接不会进入 hub。
- 删除 `AddSongHandler` 里的成员检查（已由路由完成），以及 3 个处理函数里永远不成立的 `roomID == ""` 判断（mux 的 `{room_id}` 不匹配空段）。

**为什么不影响现有功能**：
- 前端读取房间接口与建立 WebSocket 都在 `POST /api/rooms/join` 之后；创建房间时房主就是成员。
- 离开房间只清在线状态，成员记录保留到房间解散，所以离开后重新进入、断线重连都仍是成员。
- 前端没有在加入之前读取房间信息的页面。

**测试**：
- 新增 `server/room_routes_test.go` 的 `TestRoomRoutesOnlyServeMembers`：经 `RegisterRoomRoutes`、真实的认证中间件和真实的 hub 启动 HTTP 服务；歌单与在线成员走真实 Redis，房间、成员与聊天记录用内存替身（本机的 `mysqld` 起不来）。
  - 非成员访问：用 `mux.Router.Walk` 列出路由表里每一条带 `{room_id}` 的路由，逐条访问存在与不存在的房间，都是 403，响应里没有聊天内容。以后新加的房间路由忘了经过成员校验，这条测试会失败。
  - 非成员发起真实的 WebSocket 握手：升级前回 403，hub 里没有这个连接；加歌请求没有改动歌单。
  - 成员照常可以：4 个 GET 与加歌都是 200，能读到聊天记录；WebSocket 接入后先收到 `connection_state`，hub 里有这个连接。
- `server/authn_test.go` 的 `TestRoomWebSocketRejectsImpersonation` 原来用空的 `RoomHandler{}`，现在要过成员校验，改为让 carol 成为成员。原来两个子用例都接受“401 或 403”，现在各自断言确切的状态码与响应内容：没有 token 是 401；userId 与 token 不一致是 403 “用户身份与登录态不一致”。
- 把新测试放到 HEAD 的处理函数上运行，失败 10 处：非成员读到了 4 个接口的内容，WebSocket 升级成功（101），不存在的房间回 404。

**变异**，12 个都被抓住：
- 6 条路由逐条改回只认证、不查成员；
- `memberOnly` 放行非成员；
- `memberOnly` 读错路由变量；
- `memberOnly` 不调用下一个处理函数；
- 新增一条不经成员校验的 `{room_id}` 路由；
- 审查提出的两个：认证与成员校验的顺序反过来（原来所有请求都是 401，宽松断言发现不了）；删掉 userId 与 token 的一致性检查。

**独立审查**结论：没有引入 bug，前端流程不受影响。采纳或记录的意见：
- 注释原来说“不让枚举的人分辨哪个房间号有效”，说过头了：知道房间号就能调用 `/join` 成为成员；`/join` 与 `/disband` 的错误信息仍能区分房间号是否有效。注释已改为只描述这些路由的行为，房间的加入模型记为待确认的 T-SEC-D2。
- `Connect` 查不到成员仍然注册，现在只靠路由层一道检查：并入 T-REL-13，那一批要重写 `Connect` 的在线状态逻辑。
- 从请求体读房间号的 `/mode`、`/control` 不检查目标是否为成员：记为 T-ROOM-06。
- 审查担心成员加歌产生的广播先于 `connection_state` 到达，导致测试不稳定。这种情况不会发生：`registerClient` 注册时先同步发出 `connection_state`，连接从这之后才开始收广播。

**验证**（本机 macOS）：
- 审查前：`COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make check` 退出码 0，e2e 45/45 通过。
- 审查修复只改了 Go 代码的注释、日志字段与测试断言，之后重跑 `GOTOOLCHAIN=local make go-check`，退出码 0。
**未验证**：真实 MySQL 上的成员记录（`left_at IS NULL` 的行为；仓库里没有任何地方写 `left_at`）；部署后的真实前端流程。

## 批次 56：一起听的同步不随房间页卸载（2026-12-24）

**问题**（T-WEB-32，P1）：听歌模式跨页面保留，但一起听的同步引擎整个挂在 `/room` 页面的 `RoomView` 上。用户一离开房间页（比如去曲库挑歌加进房间），RoomView 卸载，同步跟着停：
- 听众不再跟随房主的 `master_sync`，也不跟有权限成员的 `song_change` 切歌；
- 房主退出听歌模式时，听众不跟着退出；
- 房主不再在播放、暂停、拖动、切歌时上报，5 秒一次的兜底上报也停了；
- 房主不应答新成员的 `master_request`，新进来的听众拿不到房主的进度。

另有一个由组件作用域带来的副作用：进房时自动切换模式的标记放在 RoomView 的 ref 里，每次回到房间页都重新执行一遍。房主自己切回聊天模式后，再回到房间页又会被自动切回听歌模式。

**改动**：
- 新增 `web/ui/src/contexts/roomListenSync.ts` 的 `useListenSync`。RoomView 里的同步引擎原样移进来，由 RoomProvider 调用一次（PlayerProvider 在 RoomProvider 外层，可以直接用 `usePlayer`）。移过来的包括：房主上报、应答状态请求、跟随房主、跟随切歌、切歌静默期、房主模式变更、进房自动切换。只做了两处等价的简化：
  - 上报的 `setInterval` 改用局部变量，不再放在 ref 里；
  - 两个按模式过滤的处理函数，改为在 effect 里决定挂不挂监听，不再每次触发时判断。
- 模式切换只剩一种写法。RoomContext 对外的 `switchMode` 现在就是 RoomView 原来的 `changeMode`：先切播放器，再通知服务端，失败时撤销并提示。只通知服务端的那一半改名为内部的 `postMode`，不再导出，之前只有 RoomView 调用它。
- RoomContext 新增 `isSyncing`，RoomView 用它显示“同步中”。RoomView 删掉约 390 行，只剩界面。
- `isOwner` 改为 `!!currentRoom && currentRoom.ownerId === currentUser?.id`。原来不在房间又未登录时，它是 `undefined === undefined`，结果为 true。RoomView 只在登录后的房间页挂载，所以碰不到；同步引擎常驻之后就会碰到。
- 更新了过时的注释：`PlayerContext.tsx` 两处、`RoomContext.tsx` 一处；`docs/governance/FIRST_PRINCIPLES.md` 里房主上报的位置也改了。
- RoomContext 与 `useListenSync` 之间的 4 个 window 事件，现在只剩一个发送方和一个接收方，记为 T-WEB-41，以后改为直接调用。这一批不动它，保持只搬位置。

**审查后追加的修复**（三处都是原有问题；同步引擎改为在任何页面运行后，触发面变大了）：
- 房主在聊天模式下也跟着成员切歌、也应答状态请求。
  - 原代码让房主跟随切歌，是为了让房主上报新歌，而房主只在听歌模式下上报。所以在聊天模式下，跟随只会用房间的歌顶掉房主的个人歌。
  - 应答状态请求更糟：房主会拿个人歌去回答，听众跟着放房主的个人歌。
  - 现在两处都要求处于听歌模式。
- 房主切回聊天的那一刻，把换回的个人歌当作房间的歌上报一次（`position: 0`），服务端照常作为 `master_sync` 发给听众。
  - 原因：播放器在请求发出前就乐观地切了模式，同步引擎却按服务端确认前的 `myMember.mode` 判断，房主的换歌上报 effect 在这一瞬间仍认为是听歌模式。
  - 新增的 e2e 用例先暴露了这个问题。
  - 现在 hook 记下进行中的切换（`pendingMode`），同步引擎一律按 `myMode = pendingMode ?? myMember.mode` 判断，与播放器保持一致。进房自动切换仍按服务端确认的模式判断。
- `switchMode` 请求失败要撤销时，先确认还在发起切换时的房间；请求期间已离开或登出的，不再把播放器切回听歌模式。这个窗口很窄，没有自动测试覆盖。

**测试**（e2e，`web/ui/e2e/run.mjs`）：
- 新增 `openLibraryInApp`：点导航栏切到曲库页，不刷新页面。聊天助手那条用例原来手写了同样两行，改为调用它。
- “一起听跨页面：听众……”：成员进房切到听歌模式，再去曲库页。在曲库页依次验证三件事：
  - 收到 `master_sync`，按房主的歌开始播放；
  - 收到 `song_change`，切到新歌；
  - 收到房主的 `master_mode: chat`，发出 `mode_sync: chat`。
- “一起听跨页面：房主……”：房主进房，跟着 `song_change` 播放本地歌 3，等切歌后暂停 3 秒的上报恢复（收到那条 `master_report`），再去曲库页。
  - 在曲库页点暂停，应当上报一次 `isPlaying: false`；
  - 暂停时没有兜底上报，所以收到 `master_request` 后的那次上报只可能来自应答。
- “一起听：房主切回聊天模式后……”：房主进房（进房前有个人歌），点按钮切回聊天，播放器恢复个人歌。之后收到成员的 `song_change` 和听众的 `master_request`，1.5 秒内个人歌不变，也没有任何 `master_report`。
- 房主那条用例原先用 `sleep(3500)` 等待，按审查意见改为等“恢复上报”的那条消息，不再依赖 3 秒这个常量。
- 在 HEAD 的源码上，前两条都失败：听众在曲库页等不到播放；房主在曲库页暂停后没有上报。第三条在审查修复之前失败，失败信息是房主切回聊天时上报了一次个人歌。

**变异**，8 个都被抓住：
- 同步引擎 5 个：不应答状态请求；不在暂停时上报；不跟随 `master_sync`；听众不跟随 `song_change`；房主退出听歌模式时不跟着退出。
- 审查修复 3 个：不记进行中的切换；房主在聊天模式下仍跟随切歌；房主在聊天模式下仍应答。

**独立审查**结论：搬迁前后行为等价。本节“审查后追加的修复”之外的意见：
- 重渲染不是实际问题。RoomProvider 现在订阅 PlayerContext，播放、暂停、换歌、调音量时，`useRoom` 的使用方会多渲染一次；播放进度走独立的 store，不受影响。批次 37 的渲染计数用例照常通过。
- 进房自动切换改为每次进房只执行一次。房主切回聊天后离开房间页再回来，不再被强制切回听歌模式，这是修正。代价是：自动切换请求失败后，要离开房间再进入才会重试，期间用户可以手动切换。
- 每 5 秒一次的兜底上报在别的页面是否照常，没有单独的用例覆盖。

**验证**（本机 macOS）：
- 审查前：`COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make check` 退出码 0，e2e 47/47 通过（含批次 37 的渲染计数用例）。
- 审查修复后重跑同一命令，退出码 0，e2e 48/48 通过。
**未验证**：真实后端上的多人同步（e2e 的 WebSocket 由夹具服务器推送）；手机浏览器切到后台时的计时器节流。

## 批次 57：房间里谁在线以连着的 WebSocket 为准（2026-12-24）

**问题**（T-REL-13，P1）：“谁在房间里”有三份数据——数据库成员记录、Redis 在线表 `room:{id}:members`、hub 里的连接，彼此不同步：
- Redis 在线表只在主动点“离开房间”时清除。关掉标签页、断网、进程重启后人一直“在线”（24 小时过期，每次写入还刷新过期时间），成员列表里留着走了的人，房间按这些人算满。
- `JoinRoom` 先按在线人数判断“房间已满”，再判断是否已是成员；被走了的人占满后，原来的成员也回不来。
- 主动离开后直接接入 WebSocket 回来的人不在在线表里：收得到全部广播，却不在成员列表里，也没有播放与歌单的权限。
- `Connect` 查不到成员记录时照样注册（批次 55 审查：只靠路由层 `memberOnly` 一道检查）。
- 加入时广播的 `join` 只带用户名，前端一律按无权限的普通成员显示。

**决策**见新增的 ADR 0004（`docs/adr/0004-room-presence-from-connections.md`），`docs/governance/README.md` 的硬规则加了第 3 条。

**改动**：
- `core/room/hub.go`：
  - `registerClient` 在同一把锁里用新连接替换旧连接；只有用户在房间的第一条连接注册时才向其他人发 `join`，`data` 是成员信息。
  - `removeClient` 在用户的最后一条连接断开时发 `leave`；被替换的旧连接稍后注销时不发。
  - 新增 `announceJoin`、`announce`（只发给房间里的其他用户，发送缓冲满的连接这次收不到，不在这里断开它）、`onlineMember`。
  - `Client` 新增 `member` 字段：接入时的成员记录，只用于上线宣布。
  - 删除没有发送方的 `MsgTypeMemberList`（前端的 `member_list` 分支与类型一起删除）。
- `core/room/manager.go`：
  - `GetRoomInfo` 的在线成员由 `onlineMembers` 计算：hub 里的连接对上数据库的成员记录，按加入时间排序（hub 的 map 遍历顺序随机）。查询出错时返回错误，不再返回空列表。
  - 新增 `canControl`，播放、删歌、排序、切歌的权限检查都改读数据库成员记录。
  - `JoinRoom`：已是成员的直接返回，不做人数检查；新成员按此刻连着的人数判断是否已满；不再写在线表、不再广播。去掉一直传空字符串的 `avatar` 参数。
  - `LeaveRoom` 不再广播离开，由前端关闭连接触发 hub 的宣布。`TransferOwner`、`GrantControl`、`SwitchMode` 不再同步在线表。删除 `broadcastMemberJoin`、`broadcastMemberLeave`。
  - `Connect` 查不到成员记录时返回新的 `ErrNotMember`，不注册。
- `cache/room_cache.go`：删除在线表的 8 个方法（`SetMemberOnline`、`RemoveMemberOnline`、`GetMemberOnline`、`GetMembersOnline`、`GetOnlineMemberCount`、`UpdateMemberMode`、`UpdateMemberControl`、`UpdateMemberRole`）与 `roomMembersKey`。线上已写入的 `room:{id}:members` 不再有读写方，24 小时内自然过期。
- `repository/room_repository.go`：`CountActiveMembers` 换成 `ListMembers`（`left_at IS NULL`）。
- `server/room_handler.go`：`Connect` 拒绝时关闭连接，不是成员用 1008，查询出错用 1011。
- `web/ui/src/contexts/RoomContext.tsx`：
  - 收到 `connection_state: connected` 后重新取房间信息与歌单。
  - 成员增量（`join`、`leave`、`role_update`、`grant_control`）统一经纯函数 `applyMemberEvent` 处理；`join` 按服务端带来的成员信息替换同一用户，不带 `data` 的旧格式仍按普通成员显示。
  - 取成员快照期间收到的增量先记下来，快照到了以后在快照上按顺序重放；只采用最近一次发起的快照。
  - `fetchRoomPlaylist` 只取不写，新增 `refreshRoomPlaylist`：取回时仍在这个房间才采用，换房间后旧房间的歌单不会盖掉新房间的。
- 新增 `internal/testrepo`：`RoomRepository` 的内存替身，供 `core/room` 与 `server` 的测试共用；`server/room_routes_test.go` 原来的 `memoryRoomRepo` 删除。`Makefile` 的 deadcode 过滤与 archtest 的新 `isTestCode` 都把 `internal/test*` 当作测试代码；生产代码导入它时 `TestPackageLayering` 报 “has no layer”（用探针文件确认过）。

**测试**：
- `core/room/presence_test.go`（新增）：
  - 第一条连接上线宣布并带成员信息、替换连接不宣布、最后一条断开宣布离开；
  - 只加入不算在线、两人在线且上限 2 时新成员被挡、断开后名额空出、已是成员的人在房间满时也能回来；
  - 在线成员按加入时间排序；
  - 替换连接的过程中房间里始终只有一条他的连接（2000 次替换并发读）；
  - 非成员接入返回 `ErrNotMember` 且不注册；
  - 控制权限来自成员记录。
- `core/room/hub_test.go`：两个用例按新的上线、离开消息调整（`drain`；驱逐用例的断言与 map 遍历顺序无关）。
- e2e：
  - “房间连接注册好后重新取在线成员与歌单……”：连接注册前 0 人在线，`connected` 后 1 人并重新取歌单；dj 上线后成员列表按 `data` 显示“有控制权限”，再次上线时按新信息替换、仍是 2 人；离开后 1 人。
  - “……取成员快照的期间有人上线、离开……”：快照晚 1.5 秒到，期间 dj 上线、ghost7 离开，快照到后列表是自己与 dj。
- 在 HEAD 的 RoomContext 上第一条 e2e 失败；在审查前的 RoomContext 上第二条失败。

**变异**，全部被抓住：
- Go 13 个：替换时也宣布上线；最后一条断开不宣布离开；宣布也发给自己；上线消息不带角色；已是成员也做人数检查；人数检查差一；非成员也能接入；授权不看 `CanControl`；在线列表含没连着的成员；在线列表不排序；只按用户 ID 排序；查不到成员记录时仍可控制；替换连接不在同一把锁里（审查前的 `registerClient`）。
- 前端 6 个：`join` 忽略服务端成员信息；`join` 追加不去重；连接注册后不刷新成员；不刷新歌单；快照上不重放增量；取快照期间不记增量。

**独立审查**（backend-architect，只给 diff）：hub 的加锁与宣布没有问题。采纳并修复：
- 替换连接时，解锁到移除旧连接之间房间里同时有新旧两条连接，`GetRoomInfo` 会把同一用户列两次（审查在副本里 20000 次替换观察到 30235 次重复）→ 同一把锁里替换。
- 重连后的成员快照会盖掉快照之后才到的 WebSocket 增量 → 记下增量在快照上重放。
- 换房间后，旧房间的歌单请求晚到会盖掉新房间的歌单 → `refreshRoomPlaylist` 核对房间号。没有自动测试覆盖。
- 成员查询出错时 `GetRoomInfo` 返回空成员，重连后会清空列表 → 返回错误，前端保留原列表。
- 查询出错也以 1008 “not a room member” 关闭 → 分成 1008 与 1011。

记为待办：人数上限的语义（`T-ROOM-D1`，DECIDE）；`GET /api/rooms/{id}` 读全部成员记录（`T-PERF-10`）；RoomContext 里没有来源的字符串 `data` 分支（`T-WEB-42`）。

审查列出的测试缺口：宣布不会发到别的房间；转让房主后的权限（`testrepo` 没有实现 `TransferOwner`）；服务端 1008 这条路径（`memberOnly` 先挡掉了）。这三处仍没有测试。

**发布注意**：浏览器里还开着旧版前端的人连上新后端时，不会在连接注册后重新取成员，自己不在成员列表里，刷新页面后恢复。

**未验证**：真实 MySQL 上的 `ListMembers`（本机 mysqld 起不来，测试用 `internal/testrepo` 的内存替身）；真实后端上的多人在线与重连；多实例部署（单实例前提见 ADR 0004）。

**验证**（本机 macOS，1 分钟负载约 3.5–4.5）：
- 审查前：`COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make check` 第一次在 archtest 失败（`internal/testrepo` 的 `AddRoom`、`AddMessage` 没有生产引用），加 `isTestCode` 后重跑，退出码 0，e2e 49/49。
- 审查修复后重跑同一命令，退出码 0，e2e 50/50。

## 批次 58：一起听的消息只按连接的模式路由，删除订阅表单例（2026-12-24）

**问题**（T-ROOM-05，P2）：“谁在听歌模式”有两份记录。
- `core/room/subscription.go` 的全局单例 `PlaybackSubscription` 记了两张表：
  - 每个房间的订阅者（`subscribers`）；
  - 处于听歌模式的房主（`masters`）。
- hub 里每条连接也有模式（`client.mode`，接入时从成员记录恢复）。

`master_sync` 先发给订阅者，没有订阅者时再按连接的模式广播；切歌、播放状态只按连接的模式广播。两份记录同时维护，带来三个问题：
- 房主在听歌模式时，成员切歌后他收到两次 `song_change`：一次来自对听歌模式的广播，一次来自另给房主单发的一份。前端因此加载两次新歌。
- 房主在聊天模式时，单发给他的那份没有用处：批次 56 之后前端只在听歌模式下处理 `song_change`，房主也只在听歌模式下上报。
- `masters` 只存在进程内存里。进程重启后，房主重新连上，连接恢复了听歌模式，但 `masters` 是空的。后果有两个：
  - 成员切到听歌模式时，服务端不再请房主上报进度；
  - 听歌模式的房主点播一首歌，只会加进歌单，不会成为房间正在放的歌。

**改动**：
- 删除 `core/room/subscription.go`（201 行）。`hub.removeClient` 不再从订阅表摘掉连接。`LeaveRoom`、`CloseRoom`、`restoreMode` 里的订阅调用都删掉了。
- 新增 `RoomManager.isListening`：看用户此刻是否连着房间、并且处于听歌模式。
  - `SwitchMode` 改为一个 `switch`：房主切换时广播 `master_mode`；听众切到听歌模式、且房主正在听歌模式时，请房主上报一次进度。
  - `requestMasterStateForUser` 直接接收房主 ID，不再自己查一次房间。
- 房主点播（`song_play`）时，按房主连接的模式判断是否“立即播放”。
- `broadcastMasterSyncToListeners` 只剩一种走法：经 hub 广播给听歌模式的人，不发回上报的房主。现在它和切歌、播放状态在 hub 的 Run 里按先后顺序发出；原来直接写入发送缓冲，可能排到前面已经在排队的切歌之前。
- `broadcastSongChange` 只广播给听歌模式的人。删掉了另给房主单发的那份、逐个客户端打的 Info 日志，以及为此做的一次房间查询。
- 文档：
  - `architecture.md`：目录树去掉 Subscription；“房间协同流程”时序图按现在的接入、宣布、模式与广播重画；删掉“单例模式”一节；`NewRoomManager` 的参数改成现在的 5 个。
  - ADR 0004 增加“听歌模式也看连接”一条；`docs/governance/README.md` 硬规则第 3 条同步修改。
- 改正 `handleMasterReport` 里与现状相反的注释（原注释写“即使房主在聊天模式也能同步”）。

**测试**：
- 新增 `core/room/listen_sync_test.go`，场景是：房主 1、能切歌的成员 2 在听歌模式，成员 3 在聊天模式。模式取自成员记录，接入时恢复，与进程重启后大家重新连上的情形相同。测试连的是真实 Redis，用 `internal/testredis`。
  - 成员切歌：切歌的人自己收到一次；听歌模式的房主收到一次；聊天模式的房主和成员都收不到。
  - 房主上报：只有听歌模式的成员收到，房主自己和聊天模式的人都收不到。
  - 听众切到听歌模式：房主在听歌模式时收到一次 `master_request`，在聊天模式时什么也收不到。
  - 房主点播：听歌模式时成为房间正在放的歌，聊天模式时只加进歌单。
- `core/room/hub_test.go`：删掉两个用例里关于订阅表的断言，连接替换与重连后按模式广播的断言保留。
- 在旧实现上的结果：
  - 切歌的两个子用例都失败：听歌模式的房主收到两次，聊天模式的房主收到一次；
  - 听众切换的 listen 子用例失败：房主没收到请求；
  - 房主点播的 listen 子用例失败：没有播放状态；
  - 房主上报那条新旧都通过，它只记录现有行为。

**变异**，9 个都被抓住：
- 切歌发给所有人；
- 不看房主模式就请求上报；
- `isListening` 不看模式；
- 听歌模式的房主点播不播放；
- 聊天模式的房主点播也播放；
- 播放状态发回房主；
- 播放状态发给聊天模式的人；
- 接入时不恢复听歌模式；
- 听众切到听歌模式时不请求上报。

**独立审查**（backend-architect，只给 diff）结论：没有正确性问题，两条路径等价成立，进程重启后的行为也确实修好了。审查逐项核对过、没有问题的地方：
- 房主断线、房主离线时有人进入听歌模式、离开后重连、解散、转让房主（原来 `masters` 里留着前任房主）。
- 消息顺序与慢连接的驱逐。
- `SwitchMode` 的各种组合。
- 前端只在听歌模式下处理这些消息。

采纳的意见：
- 测试改为显式收掉上线宣布，不再固定等 20 毫秒；
- 补上“聊天模式的房主不再收到切歌”的子用例；
- 改正矛盾的注释和 `architecture.md` 里不准确的两处。

记为待办：
- 切换模式走 HTTP 与 WS 两条路，服务端执行两次（`T-ROOM-07`）；
- 房主不在听歌模式期间有人切过歌，房主回来后的上报会一直被丢掉（`T-ROOM-08`，待核实）。审查还指出，新代码让这种情况多了一种来源：房主从聊天切到听歌模式的那次 HTTP 往返期间，原来能靠单发的那份收到切歌，现在收不到。

**验证**（本机 macOS）：
- 采纳审查意见前：`COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make check` 退出码 0，e2e 50/50。
- 采纳后只改了 Go 测试、一行注释和文档：`GOTOOLCHAIN=local make go-check` 退出码 0；新增用例 `-count=10` 通过。

**未验证**：真实前后端联调下的多人一起听（e2e 的 WebSocket 由夹具服务器推送）。

## 批次 59：切换模式只走 HTTP；收到服务端的注册通知才算连上（2026-12-24）

**问题**（T-ROOM-07，P3，批次 58 审查指出）：前端 `postMode` 先发 `POST /api/rooms/mode`，成功后再经 WebSocket 发一次 `mode_sync`，服务端两次都执行 `SwitchMode`。后果：
- 写两次库；
- `master_mode` 广播两次；
- 听众切到听歌模式时，房主收到两次 `master_request`，上报两次。

**删除 `mode_sync` 时发现它兜住了一个时序问题**：
- 前端在 WebSocket 握手完成（`onopen`）时就把 `isConnected` 置为真。
- 进房自动切到听歌模式的 effect 随即发出 HTTP 请求。
- 服务端握手之后还要查成员记录、把连接注册进 hub。HTTP 先到时，`UpdateClientMode` 找不到连接，这条连接停在聊天模式：收不到一起听的广播，房主也不会被当作在听歌模式。
- 原来随后的 `mode_sync` 经同一条 WebSocket 到达，那时连接已注册，碰巧把模式补上了。

**改动**：
- 前端：
  - `postMode` 不再发 `mode_sync`；`RoomWSMessageType` 去掉 `mode_sync`。
  - `isConnected` 改为收到 `connection_state: connected`（服务端已把连接注册进房间）时才置为真，`onopen` 只表示握手完成。旧版后端注册后同样发这条通知（`master` 分支的 `hub.go` 已有），前端先上线不受影响。
- 后端：删除 `HandleMessage` 的 `MsgTypeModeSync` 分支与 `MsgTypeModeSync`。旧版前端仍会发 `mode_sync`，新后端对未知消息类型不做处理，模式已经由它之前的 HTTP 请求切好。
- e2e 夹具（`web/ui/e2e/harness.mjs`）：
  - 与真实后端一样，接受连接后马上推送 `connection_state: connected`；
  - 新增 `holdRegistration()`，让下一条连接不自动推送；
  - 新增导出的 `connectedMessage()`。
  - 页面请求记录增加 `postData`。
- `web/ui/e2e/run.mjs`：
  - 拆出 `enterRoom`（进房不等切模式）；新增 `postedModes(page)`。
  - `openListeningRoom` 改为等界面上的模式按钮变成“听歌模式”，并断言是经 HTTP 切换的、没有发 `mode_sync`。
  - 原来按 `mode_sync` 判断切回聊天的 2 处，改为按 HTTP 请求体判断。
  - 批次 57 的两条用例改用 `enterRoom` 与 `holdRegistration`。
- ADR 0004 补上“收到注册通知才算连上”；`architecture.md` 时序图去掉 `mode_sync`。

**测试**：
- 新增 e2e“进房后等服务端把连接注册进房间，再自动切到听歌模式……”：
  - 扣住注册通知，800 毫秒内不应发出切换模式的请求，界面仍是聊天模式；
  - 推送通知后切到听歌模式，且只经 HTTP 切换一次。

**变异**，3 个都被抓住：
- 仍经 WebSocket 发 `mode_sync`：`openListeningRoom` 的断言抓住。
- 切换成功后不更新 `myMember`：等不到听歌模式。
- 握手完成就算连上：新用例抓住，注册前就发出了切换请求。

**验证**（本机 macOS）：
- 只删 `mode_sync` 时：`COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make check` 退出码 0，e2e 50/50。当时的夹具不推送注册通知，前端在握手完成时就算连上，所以没暴露上面的时序问题。
- 加上“收到注册通知才算连上”与夹具改动后重跑同一命令，退出码 0，e2e 51/51。

**未验证**：真实后端上 HTTP 切换与连接注册的先后（e2e 的 WebSocket 由夹具服务器应答）。

## 批次 60：房间歌单的时长统一为秒，时长格式化收成一份（2026-12-24）

**问题**（T-WEB-33，P2）：后端 `cache.PlaylistItem.Duration` 注明是秒，房间歌单按秒显示，但加歌的 4 个入口里两个写毫秒：
- 曲库页（`MusicLibraryView`，`Track.duration`）、房间歌单的搜索框（`RoomPlaylist`，除以 1000）：写秒；
- 收藏页（`Collections`，网易云的 `dt`）、聊天里的搜歌卡片（`RoomChat`）：写毫秒。一首 4 分钟的歌在房间歌单里显示成 `4000:00`。

另外：
- `m:ss` 格式化有 6 份副本：4 份按毫秒、2 份按秒。分别在 `Collections`、`RoomChat`、`RoomPlaylist`、`SongCard`、`BotView`、`PlaybackProgress`。
- `PlayerContext.dispatchSongChangeEvent` 把房间歌单里的秒原样放进切歌消息，而 `SongChangeData.Duration` 注明是毫秒。目前前端不读这个字段，后端只把它存进播放状态。

**改动**：
- 新增 `web/ui/src/utils/duration.ts` 的 `formatDuration(seconds)`；6 份副本删除，按毫秒的调用方先除以 1000。房间歌单对未知时长仍显示 `--:--`。
- 收藏页与聊天搜歌卡片加进房间时换算成秒（`Math.round(ms / 1000)`）。
- 切歌消息的时长乘以 1000，换成毫秒。
- 已经存进房间歌单的毫秒值不做换算：没有可靠的办法区分旧数据里的秒和毫秒。这些歌删掉重加后显示正常。浏览器里还开着旧版前端的人，刷新之前仍会写毫秒。

**测试**：新增 e2e“房间歌单的时长是秒……”：
- 推送一条聊天搜歌结果（240000 毫秒），卡片显示 4:00；
- 点“添加到播放列表”，发出的 `song_add` 时长是 240；
- 推送含这首歌的歌单，切到歌单标签后显示 4:00，页面上没有 `4000:00`。

把 `RoomChat.tsx` 换回改动前的版本，用例失败：“加进房间歌单的时长应为 240 秒，实际 240000”。收藏页的入口没有 e2e，它的换算与聊天卡片相同。

**验证**（本机 macOS）：`COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make check` 退出码 0，e2e 52/52。

## 批次 61：房间歌单的“正在播放”与歌词页按来源判断，点播复用 PlayerContext（2026-12-24）

**问题**（T-WEB-34，P2）：
- 房间歌单自己判断哪首正在播放：把 `songId` 去掉 `netease_` 前缀后，同时与 `currentTrack.id`、`neteaseId` 比较。
  - 本地歌的 `local_1` 去不掉前缀，永远对不上，所以本地歌从不显示“正在播放”；
  - 播放本地歌 1 时，歌单里的网易云歌曲 1 反而亮起。
- 房间歌单的点播手写了一遍 Track（来源按 `item.source`）和 `player-song-change` 事件。PlayerContext 的 `handleRoomStep` 已经用 `roomItemToTrack` 和 `dispatchSongChangeEvent` 做同一件事；点播那份发出的时长是秒，切歌消息约定的是毫秒。
- 播放器封面按 `neteaseId || id` 打开歌词页，本地歌 3 会打开 `/lyric/3`，请求的是网易云歌曲 3 的歌词。歌词页也按 `neteaseId || id` 判断页面上的歌是不是正在播放的这首，于是把本地歌的标题、封面显示在网易云歌曲 3 的歌词上。

**改动**：
- `utils/stream.ts` 新增 `neteaseSongId(track)`，按 `trackStream` 的规则取网易云 ID，本地歌返回 null。播放器封面与歌词页共用它：
  - 播放器封面只对网易云歌曲打开歌词页，本地歌提示“本地歌曲没有歌词”；
  - 歌词页去掉了与 `isCurrentSong` 重复的 `showsPlayingTrack`。
- PlayerContext 导出 `playRoomItem(item)`，即播放并派发切歌，`handleRoomStep` 也改为调用它。房间歌单的点播改为调用它，封面传补全过的那张；原来手写的 Track 与事件删除。
- 房间歌单的高亮改用 `sameStream(currentTrack, roomItemToTrack(item))`。

记为待办 T-WEB-43：上一首、下一首从哪里算起（`getCurrentRoomIndex`）以及后端预热的 `nextRoomSong`，仍然只比 ID、不比来源。两边规则一致，有测试锁定，要一起改。

**测试**（e2e，两条新用例）：
- “房间歌单的‘正在播放’按来源与 ID 判断……”：
  - 歌单里有本地歌 1 和网易云歌曲 1。切到本地歌 1 后，只有本地歌 1 亮起。
  - 点播网易云歌曲 1，发出的 `song_change` 是 `songId: '1'`、网易云的 `hlsUrl`、时长 30000 毫秒，之后它亮起、本地歌 1 不亮。
- “本地歌没有歌词……”：
  - 播放器里是本地歌 3，点封面后提示“本地歌曲没有歌词”，不跳页，也不请求歌词。
  - 直接打开 `/lyric/3`，标题是“歌曲 3”，不是本地歌的标题。
- 在改动前的 5 个文件上，两条都失败。

**变异**，3 个都被抓住：歌词页按 `neteaseId || id` 判断；房间歌单只按 ID 判断；点播不通知房间切歌。

**验证**（本机 macOS）：`COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make check` 退出码 0，e2e 54/54。

## 批次 62：房间里“当前是哪首”全部按来源与 ID 判断，前端切歌与后端预热一致（2026-12-24）

**问题**（T-WEB-43，P3）：房间歌单的高亮从批次 61 起按来源与 ID 判断，其余几处仍只比 ID。本地歌 N 与网易云歌曲 N 同时出现时会认错：
- PlayerContext 的 `getCurrentRoomIndex`（上一首、下一首从哪里算起）找到排在前面的同号歌。
  - 歌单是“网易云 1、本地 1、网易云 2”，正在放本地 1 时，下一首又是本地 1，上一首是网易云 2。
- 听众收到 `master_sync` 时，代码注释写着“按来源与 ID 比较”，代码实际只比 ID。
  - 房主从本地歌 1 换到网易云歌曲 1，听众不跟着换，只同步进度。
  - `song_change` 的“同一首歌，跳过”也一样。
- 房主换歌后立即上报一次，收到切歌后恢复上报时也要认新歌，这两处都按 ID 认歌。
- 后端预热的 `nextRoomSong` 规则与前端相同，也只比 ID：正在放本地歌 N 时，按网易云歌曲 N 的位置找下一首。

**改动**：
- 前端：
  - `getCurrentRoomIndex` 改用 `sameStream(currentTrack, roomItemToTrack(item))`。
  - `roomListenSync` 有 4 处改为按流地址（`trackStreamUrl`，即来源加 ID）判断：
    - 听众的 `master_sync`、`song_change` 两处判断改用 `sameStream`。
    - 记录上次上报哪首歌的 ref 改存流地址（`lastReportedStreamRef`），立即上报与恢复上报都按流地址认新歌。
  - `roomSongIdOf` 只剩一个用途：拼上报消息里不带来源的 `songId`。
- 后端：
  - `parseRoomSongID` 换成返回 `model.StreamKey` 的 `roomSongStream`。
  - `nextRoomSong(playlist, current model.StreamKey)` 按流比较。
  - `preheatNext` 用 `model.ParseStreamPath` 解析上报的 `hlsUrl`，作为当前歌；解析不了就不知道在放哪首，不预热。

**测试**：
- Go：
  - `TestNextRoomSongMatchesFrontendRule` 改为按流的用例，歌单里有同号的本地歌与网易云歌曲。
  - 新增 `TestPreheatNextFindsCurrentSongByStream`（真实 Redis）：
    - 上报没有流地址时不预热；
    - 上报本地歌 186016 时，预热排在它后面的网易云歌曲 186017。
  - 在改动前的 `preheat.go` 上，后一条失败（没有为 186017 请求上游地址）。
- e2e：
  - 新增 5 秒的夹具 `streams/netease/1`，与本地歌 1 同号。
  - 新用例“上一首、下一首按来源与 ID 找当前歌……”：在上述歌单里依次点上一首、下一首、下一首，应依次放网易云 1、本地 1、网易云 2。
  - 新用例“房主同步与切歌消息里的歌按来源与 ID 判断……”：听众依次收到本地 1 的 `master_sync`、网易云 1 的 `master_sync`、本地 1 的 `song_change`，每次都切歌。
  - 已有用例“切歌消息里的本地歌按 hlsUrl 播放……”补了一条断言：房主收到切歌后至少 2500ms 才上报（暂停定时器是 3000ms，审查实测 3425ms）。
  - 在改动前的两个前端文件上，两条新用例都失败，实际分别放了 `room-netease` 和停在 `room-local`。

**变异**：
- 前端 6 个，抓住 4 个：
  - `master_sync` 只按 ID 判断；
  - `song_change` 只按 ID 判断；
  - 歌单当前歌只按 ID 找；
  - 换歌立即上报只按 ID 认新歌。这一个最初没被抓住，补了上面那条“3 秒内不上报”的断言后才抓住。
- 前端存活 2 个，都判为不改变可观察结果：
  - 恢复上报时按 `songId` 认新歌：切歌成功后，两种比较的结果相同。
  - 去掉“房主同步没有流地址时不切歌”的守卫：这是改动前就有的判断，本批没有改它的语义。
- 后端 4 个全部抓住：
  - 只按 ID 认当前歌；
  - 没有流地址也预热；
  - `local_` 当成网易云；
  - 预热不跳过本地歌。

**独立审查**：没有引入正确性 bug。审查指出的问题按下面处理：
- 房间歌单补查的封面缓存按裸 ID 取：没有封面的本地歌 N 会显示网易云歌曲 N 的封面。
  - 本批修复：`getCover` 只对网易云歌曲取缓存。
  - 新 e2e“房间歌单补查的封面只给网易云歌曲……”在改动前的文件上失败，本地歌 1 也显示了那张封面。
- 新用例“上一首、下一首……”原用 3 秒的本地歌 1，机器慢时歌会先放完、自动切到下一首。
  - 改用本地歌 3 与新增的 20 秒夹具 `streams/netease/3`。
- `handleMasterReport` 丢弃过时上报时只比 `songId`。
  - 根子是 `CurrentSong` 为 `interface{}`，有两种形状；写它的 `next`、`prev`、`song_play` 等六种消息前端都不发。
  - 记为 T-ROOM-09，单独做一批。
- `shouldPreheat` 的 `IsProcessing` 受只按 ID 的处理锁影响：并入 T-REL-14。
- 旧版前端（部署前打开、没刷新的标签页）上报的 `hlsUrl`：
  - 曲库来的歌是 `/static/streams/...`，Bot 页来的歌是绝对地址；
  - `ParseStreamPath` 解析不了，于是不预热，刷新页面后恢复。预热只是优化，不影响播放。

**核实**：T-REL-14 从“待核实”改为已核实。流处理层的处理锁、渐进式状态、临时目录、Redis 分片键都只用裸 ID；`StreamGet` 只有 MinIO 一级按来源区分。仍记在 T-REL-14，没有并进本批：要改的是转码核心，而网易云歌曲 ID 多为 6 位以上，实际撞号的概率低。

**验证**（本机 macOS，负载约 3.8）：`COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make check` 退出码 0，e2e 57/57。审查前也跑过一次，退出码 0，e2e 56/56。

## 批次 63：流处理按来源与 ID 区分每一路流，本地曲目 N 与网易云歌曲 N 不再串流（2026-12-24）

**问题**（T-REL-14，P2，批次 62 核实）：
- 流的 URL、对象存储路径早就由 `model.StreamKey`（来源 + ID）派生。
- 流处理层内部却只用裸 ID，下面这些都按 ID 记：
  - 处理锁；
  - 渐进式 HLS 状态；
  - 本地临时目录 `temp/streams/<id>`；
  - Redis 分片键 `segment:<id>:<file>`。
- 结果：
  - 本地曲目 N 转码期间，`/streams/netease/N/playlist.m3u8` 被当成"正在处理"，拿到的是本地曲目的渐进式播放列表；
  - 本地曲目 N 转完后的 15 分钟内，网易云歌曲 N 从共用的临时目录、Redis 键读到本地曲目的文件；
  - 预热判断"当前歌在不在转码"时，也会被同号的另一路流挡住（批次 62 审查指出）。
- `StreamGet` 的三级里只有 MinIO 一级按来源区分。

**改动**（`core/audio` 不再出现"裸 ID + `isNetease`"这对参数）：
- `model.StreamKey.dir()` 导出为 `Dir()`。
- 由 `StreamKey` 派生：
  - 处理锁与渐进式状态的表以 `model.StreamKey` 为键；
  - 渐进式播放列表里的分片地址由 `key.BaseURL()` 派生，不再另存 `baseURL`；
  - 临时目录是 `<StaticDir>/transcode/` 加 `key.Dir()`，根目录从 `temp` 换成 `transcode`（见下面的独立审查）；
  - Redis 键由 `segmentCacheKey(key, file)` 统一生成，即 `"segment:" + key.ObjectKey(file)`，原来在流水线和 `StreamGet` 里各拼一份。
- 接口签名：
  - `IsProcessing(key)`、`StreamGet(key, file)`、`ProcessWithPipeline(ctx, key, input, tempDir)`、`CreateState(key, segDur)`、`GetState(key)`、`RemoveState(key)` 都改为接收 `StreamKey`；
  - `StartLocal(trackID int64, input)` 接收曲目 ID，自己构造本地流，传不进网易云的流；
  - `StartNetease(songID)` 不变。
  - `SegmentTask.StreamID` 只用于日志，删除。
- 调用方：
  - `server/stream_handler.go` 直接传请求解析出的 `req.key`；
  - 上传处理按曲目 ID 调 `StartLocal`。
- 预热：`StreamPreparer.IsProcessing` 接收 `StreamKey`，`shouldPreheat(report, current)` 判断的是上报里正在放的那一路流。
- 约束：
  - archtest `TestStreamPathsBuiltOnlyByStreamKey` 原来只拦字面量 `"streams/"`，现在也拦单独的 `"streams"` 路径段；
  - 原来的 `filepath.Join(…, "temp", "streams", id)` 就是这样绕过检查的。
- 删除：`server.go` 启动时创建的 `<StaticDir>/streams` 目录从来没有读写方（`/static/` 由 MinIO 提供），不再创建；已有的目录不动。`config.StaticDir` 的注释按实际用途改写。

**兼容**：
- 对外的 URL、MinIO 对象键、数据库里的 hls 路径都不变。
- Redis 分片缓存换了键：部署后旧键不再命中，30 分钟后过期；这期间回落到 MinIO 读取，并按新键回填。
- 临时目录换到 `<StaticDir>/transcode/`。部署前 `<StaticDir>/temp/streams/` 下的目录不再被读取，可以手动删除；刚转完、还没进 MinIO 的歌会在下次请求时重新处理。`.gitignore` 加上 `static/transcode`。

**测试**：
- 新增 `TestLocalAndNeteaseStreamsWithSameIDStaySeparate`（真实 ffmpeg + MinIO），流程如下：
  - 本地曲目 N 转码期间，网易云歌曲 N 不算正在处理；
  - 转完后网易云歌曲 N 读不到播放列表；
  - 网易云歌曲 N 能开始自己的处理；
  - 两边转完后，各自的播放列表只引用自己的分片。
- 在改动前的代码上：第一条断言就失败；去掉第一条后，网易云歌曲 N 读到了本地曲目的播放列表。
- `TestShouldPreheatWaitsForCurrentSongTranscode` 加一条：在放本地歌 186016 时，同号的网易云歌曲在转码不挡预热。
- 其余测试按新签名改写调用。

**变异**（5 个全部抓住）：
- 网易云歌曲的流当成本地；
- 临时目录只按 ID：新测试与 archtest 都抓住；
- Redis 键只按 ID：本机默认的 Redis 是不可达地址，所以起了一个真实 redis-server 并设置 `TEST_REDIS_ADDR` 后才抓住；CI 有真实 Redis；
- 预热按网易云的流判断转码。

另外，在真实 Redis 下跑 `core/audio`、`server` 两个包：`TEST_REDIS_ADDR=127.0.0.1:6391 GOTOOLCHAIN=local go test -race -count=1 ./core/audio ./server` 通过。

**独立审查**：没有正确性 bug。审查指出的 4 条都已处理：
- 部署前留在 `temp/streams/<id>` 的网易云目录，部署后会被当成本地曲目 N 读到。
  - 原因：重启会丢掉到期清理的定时器，启动时也不清理，这些目录一直留着，正是本批要修的串流，而且不会自愈。
  - 处理：把本地分片的根目录换成 `<StaticDir>/transcode`，旧目录从此不再被读取。没有在启动时删文件。
  - "重启后目录不再过期"是原有问题，记为 T-REL-16。
- 新测试最后的循环读的是临时目录，碰不到 Redis。
  - 处理：循环前删掉两边的临时目录，改为从 Redis（CI）或 MinIO 读。
- archtest 能被 `"/streams"`、反引号的 `` `streams` `` 绕过。
  - 处理：先 `strconv.Unquote` 再判断，去掉首尾 `/` 后等于 `streams` 的也拦；两种写法的变异都被抓住。
- 日志字段：`processNetease` 里剩下的 `songId` 也改为 `stream`。
  - 仓库里没有读取日志字段 `streamId` 的配置；仓库外的仪表盘无法核对。
- 改根目录后跑测试时发现：`server/stream_handler_test.go` 有两个测试手工拼了旧的 `temp/streams` 路径，已改为新布局。

**验证**（本机 macOS）：
- `TEST_REDIS_ADDR=127.0.0.1:6391 GOTOOLCHAIN=local go test -race -count=1 ./core/audio ./server ./core/room ./internal/archtest`：全部 ok。
- 不设 `TEST_REDIS_ADDR` 跑 `./server`：ok。
- `make check`：见下一行。
- `COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make check` 退出码 0，e2e 57/57。审查前也跑过一次，退出码 0。

## 批次 64：令牌与 401 只由拦截器处理，删掉 36 处手写的 Authorization 头与 10 处 401 分支（2026-12-24）

**问题**（T-WEB-35，P2）：
- `authInterceptor` 早就接管了 `fetch`：给发往本站与后端的请求附上令牌，收到 401 时清除登录态并跳到登录页。
- 但 14 个组件和 context 里还各自做了一遍：
  - 36 处手写 `Authorization: Bearer …`，写法有三种；
  - 10 处手写 `if (response.status === 401) { authInterceptor.triggerUnauthorized(); return; }`。
- 这 10 处分支要等拦截器处理完才会执行，于是登录态被清两次、跳转也发两次。分支存在的真正理由是"提前返回，免得跳走前提示加载失败"。
- 拦截器只在模块被导入时、作为副作用装上。碰巧有 3 个文件导入了它，所以一直装着；哪天这 3 处都删了，令牌就悄悄没了。

**改动**：
- `utils/authInterceptor.ts`：
  - 改为导出 `installAuthInterceptor()`，由 `main.tsx` 在渲染前显式安装。
  - 收到 401 且要跳登录页时，不把响应交还给调用方：返回一个不会结束的 Promise，页面随即整页跳走。已经在登录页、注册页时不跳转，照常返回 401。登录、注册接口的 401 仍交给调用方显示。
  - 没人调用的 `checkTokenValidity`、`createAuthInterceptor`、默认导出的类、只打日志的 `onUnauthorized` 回调都删掉。
- 36 处手写的头与 10 处 401 分支删除。
  - 只为拼头存在的变量删除：`const token = authToken`、`useAuth()` 里没人读的 `authToken`。
  - 只为拼头写进依赖数组的 `authToken` 删除；`fetchRoomPlaylist`、`fetchRoomInfo` 因此不再随令牌重建，没有 effect 依赖它们在登录时重新执行。
  - "未登录就不请求"的守卫保留，如 `if (!authToken) return`。
  - WebSocket 地址里的 `token=` 保留：WebSocket 带不了请求头。
- e2e harness 记录页面请求的请求头。

**测试**（e2e）：
- 新用例"401 要跳登录页时不把响应交还给调用方……"：
  - 把登录页的响应推迟 1.5 秒，这段时间旧页面还在。在曲库页上发一个回 401 的请求，500ms 内它应仍未结束。
  - 在登录页上发同样的请求，应照常拿到 401。
  - 在改动前的前端上失败，实际是 `returned 401`。
- 新用例"组件发出的接口请求都由拦截器带上令牌……"：
  - 进房间并切到听歌模式后，除 CORS 预检外的 `/api/` 请求都带 `Bearer e2e-token`；
  - 其中必须包括加入、房间信息、房间歌单、切换模式。
  - 改动前的代码上也通过，因为头是手写的。它守的是"删掉手写的头后令牌还在"。
- 原用例"401 跳到带部署前缀的登录页……"改为 `void fetch(...)`：要跳登录页时这次请求不会结束。

**变异**（3 个全部抓住）：
- `main.tsx` 不安装拦截器：13 个请求没带令牌；
- 跳登录页时照样交还 401；
- 不跳转时也不交还。

**独立审查**：没有阻塞合入的问题。指出的问题都在本批修了：
- 多标签页时 HTTP 与 WebSocket 的令牌来源不一致。WebSocket 地址用本页 `AuthContext` 的令牌，HTTP 改读所有标签页共用的 `localStorage` 后，标签页 B 登录了别的账号，标签页 A 的加入房间、删歌、上传就以 B 的账号执行。改动前，大部分 HTTP 请求用的是本页的令牌。
  - 处理：拦截器改用本标签页的令牌。它存在模块里：安装时取 `localStorage` 的值，由 `AuthContext` 在加载、登录、注册、登出时通过 `setSessionToken` 同步，401 时清掉。
  - 新 e2e"另一个标签页换了账号……"：页面里改写 `localStorage` 的令牌后，请求仍带本页的令牌。
  - 新 e2e"从登录表单登录……"：登录后的请求带登录接口给的令牌，登出后不再带。原来没有用例走登录表单。
- 不会结束的 Promise 不理会调用方的 `signal`：`PlayerContext` 探测流地址的 HEAD 带超时，401 时会一直等下去。
  - 处理：改为在 `signal` 中止时以中止原因结束。用例里 `AbortSignal.timeout(200)` 的请求以 `TimeoutError` 结束。
- 跳去登录页后按后退键，浏览器可能从往返缓存（bfcache）原样恢复原页面，半路的请求永远不结束。
  - 处理：`pageshow` 时如果 `event.persisted` 且本页已为 401 跳走，就整页重新加载。
  - 这一处没有 e2e 覆盖：headless Chrome 是否把页面放进往返缓存不确定。
- 写进 `sessionStorage` 的 `redirectUrl` 全仓库没有读取方，删除。这是改动前就有的问题。
- e2e 偏弱，已加强：
  - "不交还 401"的用例在 `pending` 时同时检查登录态已清除，证明 401 已经到达；
  - "都带令牌"的用例多走曲库、专辑、专辑详情、个人资料、设置、收藏几页，并要求出现 `/api/tracks`、`/api/albums`、`/api/albums/1`、`/api/user/profile`。
- 完整跑 `make check` 时还发现一个问题：登录页替身推迟应答期间，用例已经关掉了页面，定时器到点后向关闭的会话应答，抛出的异常让整个 e2e 进程崩溃。
  - 处理：改为等跳到登录页后再关页面，推迟时间从 3 秒缩到 1.5 秒。

**变异**（第二轮，5 个抓住 4 个）：
- 抓住：读共用的 `localStorage`；不理会 abort；登录不同步令牌；登出不清令牌。
- 存活：401 时不清本页的令牌。页面马上跳走，本页的状态随之丢弃；只有停在登录页时会多带一个已失效的令牌，登录接口不看它。判为不影响结果，保留这一行，让"清除登录态"的语义完整。

**验证**（本机 macOS）：`COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make check` 退出码 0，e2e 61/61。审查前也跑过一次，退出码 0，e2e 59/59。

**未验证**：
- 从往返缓存恢复时的整页重新加载。
- 真实后端的 401：e2e 的 401 来自夹具服务器的替身。

## 批次 65：测试辅助函数收进 internal/test*，core/audio 的测试改连真实 Redis（2026-12-24）

**问题**（T-TOOL-04，P3）：
- 三个测试辅助函数各有两份：
  - `requireFFmpeg`、`sineWave`：`core/audio/pipeline_processor_test.go` 与 `server/stream_handler_test.go`；
  - `useUnreachableRedis`：`server/stream_handler_test.go` 与 `core/room/preheat_test.go`。
- 副本的注释都写着"测试辅助无法跨包共享，放进非测试代码会被 make go-dead 判为不可达"。但批次 57 起 `internal/test*` 就是测试支撑包，`go-dead` 和 archtest 都不把它算作生产代码。
- 副本已经各改各的：`requireFFmpeg` 一份用 `skipUnlessCI`，一份自己判 `CI`，报错文字也不同。
- `core/audio` 的 `useRedis` 未设置 `TEST_REDIS_ADDR` 时悄悄退回不可达地址，与 ADR 0001 第 4 条不一致。ADR 0001 的约定是先用 `TEST_REDIS_ADDR`，否则在本机起 redis-server，都没有才 Skip。结果两头都有空白：
  - 本机（有 redis-server）跑不到 Redis 这一级。批次 63 的 Redis 键变异只有在设置了 `TEST_REDIS_ADDR` 时才抓得住。
  - CI（有 Redis）里"同号两路流"的读取全落在 Redis，跑不到 MinIO 这一级。

**改动**：
- 新包 `internal/testffmpeg`：
  - `Require(t)` 返回 ffmpeg 路径。缺 ffmpeg 或 ffprobe 时，本机跳过，CI 中失败。
  - `SineWave(t, ffmpegPath, seconds)` 生成测试音频。
- `internal/testredis`：
  - 新增 `Unreachable(t, &client)`：让缓存操作都在 200ms 内失败、不重试。给不依赖 Redis 的测试用，它们不必为此启动 Redis，本机没有 Redis 也不会跳过。
  - 与 `Use` 共用"换上、结束时关闭并恢复"的 `swap`。
- 调用方改为使用这两个包，三组副本删除：
  - `core/audio` 的 `useRedis` 删除，改用 `testredis.Use`；
  - 只剩 MinIO 一处使用的 `skipUnlessCI` 内联到 `startMinIO`。
- "同号两路流"的用例（`TestLocalAndNeteaseStreamsWithSameIDStaySeparate`）删掉临时目录后先从 Redis 读，再用 `testredis.Unreachable` 断开 Redis 从 MinIO 读，两级都要按来源区分。
- archtest：
  - 新规则 `TestRedisClientsCreatedInOnePlace`：Redis 客户端只在 `cache/redis.go`（生产）与 `internal/testredis`（测试）里创建。
  - 新规则 `TestTestHelpersNotCopiedAcrossPackages`：不同包的测试文件里不许有同名的未导出函数，共用的放进 `internal/test*`。
  - `packageRefs` 由导入路径推断包名时原来用 `path.Base`，`github.com/go-redis/redis/v8` 被当成包 `v8`，带主版本后缀的导入一律认不出。改为按 goimports 的约定推断：去掉 `/vN`、`go-` 前缀，截到第一个非标识符字符。现有规则只看模块内路径与 `net/http`，结果不变。

**验证"本机跑不到 Redis、CI 跑不到 MinIO"这两个空白已经补上**（变异在 `/private/tmp/bt1q/mut/b65-tree` 副本里做）：
- Redis 键不分来源（`segmentCacheKey` 只用裸 ID）：本机未设置 `TEST_REDIS_ADDR`，被新测试抓住。改动前在本机存活。
- MinIO 读取路径不分来源（`StreamGet` 第三级固定读网易云路径）：被新测试抓住，报"从 MinIO 读到的 …/playlist.m3u8 播放列表应引用它自己的分片"。改动前的测试在 CI 的配置下（真实 Redis，`TEST_REDIS_ADDR=127.0.0.1:6391`）存活。
- `testffmpeg.Require`：`PATH` 里只留 go 时，本机两个用例 `SKIP`（"未安装 ffmpeg"）；加 `CI=1` 时两个用例 `FAIL`（"CI 中缺少 ffmpeg……"）。
- 两条新 archtest 规则放到改动前的测试文件上：报出 3 处 `redis.NewClient` 与 3 组同名辅助函数，共 6 处。把包名推断改回 `path.Base` 后，Redis 那条规则通过，说明不修这一处这条规则等于没有。
- `core/audio`、`server`、`core/room` 的用例在本机全部真正执行，没有 `SKIP`。

**独立审查**：没有阻塞合入的问题，以下几处已在本批修复：
- **缺 Redis 时 CI 会悄悄跳过测试（应修）**：
  - 原因：`core/audio` 的 5 个流水线测试改用 `testredis.Use` 后多依赖了一个 Redis。`Use` 在没有 Redis 时直接 `Skip`，不看 `CI`。
  - 后果：CI 删掉 Redis 服务、runner 上又没有 redis-server 时，这 5 个测试会全部跳过，包结果仍是 `ok`。改动前它们照常运行。同一批测试缺 ffmpeg 或 minio 时在 CI 中会失败。
  - 处理："本机缺依赖跳过、CI 中失败"原来在 `testffmpeg`、`startMinIO` 里各写一份，现在收为 `internal/testenv.SkipUnlessCI`，`testredis.Use` 也改用它。ADR 0001 第 4 条已补上这一句。
  - 验证：`CI=1`，没有 `TEST_REDIS_ADDR`，`PATH` 里没有 redis-server 时，`TestPipelinePersistsCompleteStream` 报 FAIL；去掉 `CI` 后报 SKIP。
- **从 Redis 读的那一步证明不了读的是 Redis**：Redis 未命中时会落到 MinIO，"播放列表根本没写进 Redis"这种错误抓不到。处理：读之前先断言两路流的播放列表都已在 Redis 里。
- **MinIO 那一步有竞态窗口**：在测试中途把客户端换成不可达的，从 MinIO 读到后起的回填 goroutine 可能晚于测试结束才执行，这时 `cache.RedisClient` 已被还原（最坏情况是 nil）。处理：
  - 不再换客户端，改为用真实客户端删掉 Redis 里的两份播放列表再读；
  - 然后等回填写回 Redis，既锁住回填行为，也保证后台写入在测试结束前完成；
  - `-race -count=8` 通过。
- **其他**：
  - `packageRefs` 的文档注释被插进来的 `assumedPackageName` 占走了，已移回；
  - Redis 规则补上 `NewRing`，以及 v9 的模块路径 `github.com/redis/go-redis`；
  - `Makefile` 与 archtest 注释里列举的"（testredis、testrepo）"改为不列举。
- **已知漏报**：重复辅助函数的规则只按函数名比对。`core/room` 的 `waitIdle` 与 `core/audio` 的 `waitUntilIdle` 是近似副本，但超时一个 5 秒、一个 2 分钟，各有理由，保留。

**变异**（修复后重跑，4 个全部抓住）：
- Redis 键不分来源：报"网易云歌曲还没处理过，不应读到播放列表"；
- MinIO 读取路径不分来源：报"从 MinIO 读到的……应引用它自己的分片"；
- 播放列表不写进 Redis：报"……的播放列表应已写进 Redis"；
- MinIO 命中后不回填：报"……后应回填 Redis"。

两条 archtest 规则用改动前的测试文件重跑，仍报出 6 处。

**验证**（本机 macOS）：`COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make check` 退出码 0，e2e 61/61。审查前也跑过一次，同样退出码 0，e2e 61/61。

## 批次 66：搜歌生成歌曲卡片只剩一份实现，封面一次批量查齐（2026-12-24）

**问题**（T-NET-04，P2）："搜歌 → 转成歌曲卡片 → 逐首查详情换封面"写了两份：
- 房间的 `/netease` 命令：`core/room/manager.go` 的 `handleNeteaseSearch` 直接调 `netease.Client`。搜 3 首时上游请求 1 + 3 = 4 次。
- AI 推荐：`server/chat_handler.go` 的 `convertToSongCardsWithDetail` 经 `plugin.MusicPlugin` 调。中间多一层 `plugin.PluginSong`，它与 `model.SongCard` 字段完全相同，先转成它再转回卡片。查封面用的 `MusicPlugin.GetDetail` 与 `MusicAgent.GetMusicPlugin` 只为这一处存在。
- 批量接口 `GetSongDetails` 已经存在，两处都没用。

**改动**：
- `core/netease`：新增 `SearchSongCards(keyword, limit)`，是唯一的实现。
  - 先搜索一次，再用一次 `GetSongDetails` 查齐封面。
  - 详情里有封面就用详情的；详情里没有这首、没有封面，或详情查询失败，都沿用搜索结果的封面。
  - 详情查询失败时新增一条 `Warn`，原来两处都是悄悄忽略。
- 房间：`handleNeteaseSearch` 改用 `SearchSongCards(keyword, 3)`，上游请求从 4 次降到 2 次。
- AI 推荐：
  - `MusicPlugin.Search` 直接返回 `[]model.SongCard`，`NeteasePlugin.Search` 只是转调 `SearchSongCards`；
  - `searchSongCards` 取第一张卡片；
  - 删除 `PluginSong`、`MusicPlugin.GetDetail`、`NeteasePlugin.GetDetail`、`MusicAgent.GetMusicPlugin`、`convertToSongCardsWithDetail`；
  - 上游请求仍是 2 次（只搜 1 首）。
- 对外不变：
  - 房间 `song_search` 消息的 `SongCardData`，仍是数字 `id`；
  - 存库的 `SongCardList`；
  - 聊天的 `songs` 消息；
  - `/api/netease/*` 接口。
- archtest 新规则 `TestSongCardsBuiltOnlyBySearch`：`model.SongCard` 字面量只许出现在 `core/netease/song.go`。用改动前的代码跑，报出 `core/room/manager.go` 与 `server/chat_handler.go` 两处。

**测试**：
- 新用例 `TestSearchSongCardsLooksUpCoversInOneBatch`：上游替身的 `/song/detail` 打乱顺序，缺一首，另有一首没有封面。用例检查以下几点：
  - 上游只请求搜索 1 次、详情 1 次，详情的 `ids=1,2,3`；
  - 卡片的 ID、歌手、专辑、时长、封面、流地址、来源逐字段相等；
  - 详情返回 502 时搜索仍成功，所有封面沿用搜索结果。
- 聊天的替身插件改为直接返回带封面的卡片。封面规则改由上面的用例负责。

**变异**（4 个全部抓住）：
- 逐首查详情：报"详情 3 次"；
- 搜索封面优先于详情封面；
- 详情查询失败就整体失败；
- 详情的空封面覆盖搜索封面。

**独立审查**：没有阻塞合入的问题。
- **应修，已在本批修复**：archtest 规则只看字面量最外层的类型名，漏掉了 `[]model.SongCard{{…}}`、`model.SongCardList{{…}}`、`map[string]model.SongCard{…}`。内层元素省略了类型，`Type` 为 nil。
  - 处理：字面量的类型里任何位置出现 `SongCard` 或 `SongCardList`，且字面量非空，就报告。
  - 验证：在副本里放这 3 种写法，3 处全部报出；空的 `[]model.SongCard{}` 不报。
- **用例缺口，已补上**：
  - 搜索要带上 `limit`。聊天靠 `limit=1` 让详情只查一首；把 limit 写死为 30 时，现在会报"limit=30"。
  - 没搜到时返回 nil、nil，且不再查详情。变异"空结果仍查详情"被抓住。
  - 详情返回业务码 400 的 JSON 时，封面沿用搜索结果。去掉业务码检查的变异存活：业务码 400 的响应里本来就没有 `songs`，结果相同，按等价变异处理。
- **测试文件的导入分组**：已改正。
- **没改的两点**：
  - 聊天入口少了插件里那两条 Info 日志（"[NeteasePlugin] 搜索歌曲 / 搜索完成"）。`[MusicAgent] 执行音乐搜索` 仍在，失败和没搜到时也照旧记日志。
  - 审查者回忆真实代理的 `/search` 在 `album` 里只有 `picId`、没有 `picUrl`。若属实，线上"搜索结果的封面"多半是 `SearchSongs` 退回的歌手图，这也正是要批量查详情的原因。本机没有可用的网易云代理，**未验证**；本批没有改变这条退回规则。

**验证**（本机 macOS）：`COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make check` 退出码 0，e2e 61/61。审查前也跑过一次，同样是退出码 0、e2e 61/61。

## 批次 67：丢弃过时的房主上报时按流比较，本地歌 N 与网易云歌曲 N 不再混淆（2026-12-24）

**问题**（T-ROOM-09 的一部分，P2）：
- 有授权用户切歌后，缓存的播放状态版本号会加 1。之后房主路上还在途中的旧上报（`master_report`）要丢掉，否则会把听众拉回切歌前的那首。
- `handleMasterReport` 原来用缓存里那首歌的 `songId` 去比上报的 `songId`。这两条消息里的 `songId` 都不带来源（`web/ui/src/utils/stream.ts` 的约定），来源只在 `hlsUrl` 里。
- 结果：有人从本地歌 7 切到网易云歌曲 7 后，房主那条本地歌 7 的旧上报照样通过检查，覆盖缓存并广播给听众。

**改动**：
- 判断收成 `supersededReport(state, reportedHlsURL)`，满足以下全部条件才丢弃：
  - 版本号大于 0；
  - 缓存与上报都能从 `hlsUrl` 认出流；
  - 两边的流（来源与 ID）不同。
- 认不出流时照常接受，与原来"取不到歌曲 ID 就接受"同一口径。前端两种消息都带相对路径的 `hlsUrl`（`streamPlaylistUrl`），`ParseStreamPath` 认得出。
- 与原来不同的一处：`next`、`prev`、`song_play` 写入的歌单项没有 `hlsUrl`。原来那里 `songId` 带前缀、上报不带，两边永远对不上，版本号大于 0 时房主的上报会一直被丢弃；现在照常接受。前端不发这三种消息（T-ROOM-D2）。
- 没做的部分：`CurrentSong` 定成结构体要等 T-ROOM-D2，理由写在 T-ROOM-09。

**测试**：新用例 `TestStaleMasterReportIsDroppedByStream`，用真实 Redis 和真实的房间连接：
- 没人切过歌时，房主换歌的两次上报都发给听众；
- 成员切到网易云歌曲 7 后，房主那条本地歌 7 的上报不发给听众，也不覆盖缓存；
- 房主跟上网易云歌曲 7 后，上报照常发给听众。

在改动前的代码上，这个用例失败，报"实际 [master_sync]"。

**变异**（4 个全部抓住）：
- 只比 ID；
- 从不丢弃；
- 不看版本号：没人切过歌时房主的换歌被丢掉；
- 丢弃后仍广播。

**独立审查**：没有阻塞合入或应修的问题。审查者用 `go test -overlay` 把新用例套在改动前的 `manager.go` 上跑，用例失败在要测的那一步（"实际 [master_sync]"），说明用例不会空过。新旧判定不同的几种情形如下：
- 缓存是网易云歌曲 7、上报本地歌 7：旧代码接受，新代码丢弃。这就是本批要修的问题。
- 流相同、但 `songId` 是 `"undefined"`：旧代码一直丢弃，新代码接受。部署前没刷新的旧前端上报本地歌时就是这样，新代码顺带修好了。
- 缓存是 `next`、`prev` 写入的歌单项：旧代码一直丢弃，新代码接受。
- 上报的 `hlsUrl` 认不出、且歌已经换了：旧代码丢弃，新代码接受。

已处理的 nit：
- 丢弃时的日志补上缓存一侧的流（`cachedStream`）；
- 给"认不出流时照常接受"的两条分支补上测试：上报没有 `hlsUrl`，以及它写进缓存后缓存一侧也认不出。把规则收紧成"上报认不出就丢"的变异被这两条测试抓住。

没有采纳的建议：审查者倾向于收紧成"缓存认得出流、上报认不出就丢"，我保留了宽松的判定。
- 当前前端上报的都是能解析的相对路径。
- 部署过渡期没刷新的旧前端会上报绝对地址（`${backendUrl}/streams/...`）或 `/static/streams/...`。收紧以后，只要有人切过歌，这类房主的正常上报就会一直被丢，听众再也收不到房主同步，与 T-ROOM-08 一样。
- 宽松的代价只是放过一条旧上报，而且前端还有两道缓冲：听众收到切歌后有 5 秒静默期，房主收到切歌后有 3 秒不上报。

**验证**（本机 macOS）：`COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make check` 退出码 0，e2e 61/61。

## 批次 68：删除零调用方的仓库方法、参数与配置项，上传不再为一条 INSERT 开事务（2026-12-24）

**问题**（T-DEAD-03，P3）：以下几项没有调用方。archtest 是按名字检查的，同名的方法在别处出现过，所以没报出来：
- `RoomRepository.Update`、`RoomRepository.GetMessages`。消息列表走的是 `GetMessagesWithUser`。
- `RoomManager.LeaveRoom` 的 `transferTo` 参数，以及 `LeaveRoomRequest.TransferTo`。离开房间早就不转让房主了，函数体从不读这个参数，前端也不发。
- `UploadConfig` 的 `RetryAttempts`、`RetryDelay`。只赋值，没人读。
- `TrackRepository` 的 `BeginTx`、`RollbackTx`、`CommitTx`、`CreateTrackWithTx`。有调用方，但上传只用它们包一条 INSERT，而且这条 INSERT 与 `CreateTrack` 的逐字相同。

**改动**：
- 以上各项全部删除，上传改用 `CreateTrack`。
  - 单条语句自动提交，与只含这一条语句的事务效果相同。
  - 原来唯一键冲突回 409、其他错误回 500，这两条保持不变。
  - 原来"开始事务失败""提交事务失败"会回 500，这两种情形本身已经不存在。
- `POST /api/rooms/leave` 仍接受旧客户端带上的 `transferTo`：JSON 解码忽略未知字段。唯一的差别是，`transferTo` 类型不对时原来回 400，现在照常离开。

**验证**：
- 纯删除，靠 `go build`、`go vet` 与 deadcode 兜底，没有另起审查。
- 上传没有自动化测试，需要 MySQL。这里的等价性靠逐字比对两条 INSERT 得出。
- 本机 macOS 运行 `COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make check`，退出码 0，e2e 61/61。

**后续**：T-TOOL-05（P3）把按名字检查改为按类型检查，才能堵住这类漏报。

## 批次 69：前端删掉没人用的导出与 context 字段，check-conventions 按类型检查这两类（2026-12-24）

**问题**（T-WEB-36，P3）：
- context 的 value 里有 10 个字段没有任何读取方（属性访问或解构），由类型检查器统计：
  - PlayerContext 的 `setPlayerState`、`fetchPlaylist`、`currentTrack`、`isPlaying`；
  - RoomContext 的 `serverTimeDiff`、`transferOwner`、`sendSongChange`、`reportMasterPlayback`；
  - ToastContext 的 `toasts`、`removeToast`。
- ToastContext 的 value 是每次渲染新建的对象，里面带着 `toasts`。弹出或消失一个 toast，所有调用 `useToast` 的组件都会重渲染。它的注释说"两个函数身份稳定，免得 effect 重跑"，但 value 本身并不稳定。
- 20 个导出没有别的文件导入：
  - 7 个接口没人用：`ApiResponseError`、`UploadResponse`、`PlaylistResponse`、`UpdateAlbumRequest`、`AlbumResponse`、`AlbumsResponse`、`RoomMessage`；
  - 13 个只在本文件用，例如 `PlayOptions`、`StreamRef`、`parseStreamUrl`、`LyricData`、`env.d.ts` 的 `RuntimeEnv`。
- `RoomWSMessageType` 里有 9 种消息前端既不发也不处理：`sync`、`play`、`pause`、`seek`、`next`、`prev`、`playback`、`song_play`、`transfer_owner`。前端发 `transfer_owner` 的唯一入口就是上面那个没人调用的 `transferOwner`。

**改动**：
- 10 个字段从 context 的类型与 value 里删掉。
  - 只在 Provider 内部用的函数照旧保留：`fetchPlaylist`，以及传给 `useListenSync` 的 `reportMasterPlayback`。
  - `transferOwner` 整个删除。
  - `serverTimeDiff` 连同 pong 里算时间差的代码一起删除；pong 清掉超时定时器的逻辑保留。
- ToastContext 的 value 改成 `useMemo(() => ({ addToast }), [addToast])`，弹出 toast 时消费方不再重渲染。
- 7 个接口删除，13 个导出去掉 `export`，9 种消息类型从联合类型里删除。
- `PlayerContextType` 里 `playTrack` 前重复的一行旧注释删除。
- `check-conventions.mjs` 新增两条规则。两条都靠类型检查器解析别名，脚本运行时间约 1.2 秒：
  - 规则 5：导出要有别的文件导入。静态导入、转导出、`import()` 都算，入口 `main.tsx` 除外。
  - 规则 6：`createContext<T>` 的 `T` 里每个字段都要有读取方。

**验证**：
- 改动后 `check-conventions` 与 `yarn typecheck` 都是退出码 0。
- 变异：在 ToastContext 里加回 `toasts`，同时给 `parseStreamUrl` 加回 `export`，规则 6、规则 5 分别报出对应位置。
- 懒加载视图的默认导出只经 `import()` 使用，没有被误报。

**独立审查**：没有阻塞合入的问题，运行时行为也没有丢失。审查核对了以下几点：
- 删掉的 context 字段，所有消费方都是显式解构，没有展开或整体传递的写法；
- pong 里只删了时间差的计算；
- Toast 的两个函数身份稳定，自动消失照旧；
- 保留的 22 种消息都有发送方或处理分支。

**应修，已在本批修复：规则 5 拦不住没人导入的转导出桶文件**
- 仓库里正好留着一个：`components/room/index.ts`，有 6 个 `export { default as RoomView } from './RoomView'` 这类转导出，没有任何文件导入它。
- 原因：比较时用 `getAliasedSymbol` 一路解析到最终声明。桶里的转导出把组件的默认导出记为已用，桶自己的导出又解析到同一个声明，两者互相"证明"有人用。
- 处理：只解析一跳别名（`getImmediateAliasedSymbol`），直接按每个模块自己的导出符号检查。改完后这个桶报出 6 个导出，已删除。

**同时修的 nit**：
- 规则 5：
  - 认出类型位置的 `import('./t').T`，原来会误报；
  - 入口豁免改为按路径 `<root>/main.tsx` 判断，原来任何叫 `main.tsx` 的文件都豁免。
- 规则 6：
  - `React.createContext` 也检查；
  - 只收集声明在 root 里的字段，`createContext<string[]>` 原来会把数组的库方法全报出来；
  - 赋值 `ctx.x = 1` 不再算读取。
- 头部注释里写错的数字删除。

上面这些修改都在 `/private/tmp/bt1q/b69-fixtures` 的夹具上逐条验证过。

**已知局限**（写在规则注释里）：
- `import * as`、`export *`、`import()` 按整个模块算已用：给懒加载视图加一个具名导出，这条规则不会报。
- 只被 root 之外导入的导出会误报：例如 `e2e/hls-harness.html` 导入 `HlsAttachment`，现在 `PlayerContext` 也导入它，所以没有报。
- 规则 6 把元素访问、展开不算作读取，判定偏严。

**验证**：
- 在本机 macOS 运行 `COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make check`，退出码 0，e2e 61/61。审查前也跑过一次，结果相同。
- 审查后这次运行时，工作区里还有第 70 批的 Go 改动（`core/room`）。本批没有改 Go 代码，e2e 用的是夹具服务器，所以只看本批的结果不受影响。

## 批次 70：切换模式与授权要求是房间成员，成员检查收成一处（2026-12-24）

**问题**（T-ROOM-06，P3）：
- `POST /api/rooms/mode`、`/api/rooms/control` 的房间号从请求体读取，不经过路由层的 `memberOnly`。
- 数据库按 `room_id` + `user_id` 更新，成员记录不存在时只是更新 0 行，不报错。
- 后果：
  - 不是成员的人切换模式会得到 200"模式切换成功"。切到听歌模式、且房主正在听歌模式时，还会以他的名义向房主发 `master_request`，可以反复触发房主上报。
  - 房主给不是成员的人授权，同样回成功，还会向全房间广播一条 `grant_control`。
- 另外，"查成员记录、没有就报错"在 `LeaveRoom`、`canControl`、`TransferOwner`、`Connect` 里各写了一遍，报错文字有三种。

**改动**：
- 新增 `memberOf(ctx, roomID, userID)`：查询失败时返回包装后的错误；没有成员记录时返回已有的 `ErrNotMember`。
- `SwitchMode` 先确认调用者是成员，`GrantControl` 先确认目标是成员；不是成员时返回 `ErrNotMember`，不改库，也不广播。
- `LeaveRoom`、`canControl`、`TransferOwner`、`Connect` 改用 `memberOf`。`JoinRoom` 里"不是成员就当新成员"、`IsMember` 返回布尔值，这两处语义不同，保留原样。
- 对外的变化只有错误文字："用户不在房间中"变为"用户不是房间成员"，"目标用户不在房间中"变为"目标用户: 用户不是房间成员"。前端不展示这些接口的错误文字。HTTP 状态码不变，仍是 400。

**测试**：新增用例 `TestModeAndControlChangesRequireMembership`，用真实 Redis 和真实的房间连接：
- 不是成员的人切到听歌模式，返回 `ErrNotMember`，房主收不到任何消息；
- 给不是成员的人授权，返回 `ErrNotMember`，成员收不到广播；
- 给成员授权照常，成员收到授权，成员记录也已更新。

在改动前的 `manager.go` 上跑，这个用例失败，报"实际 <nil>"。

**变异**（3 个全部抓住）：
- `SwitchMode` 不查成员；
- `GrantControl` 不查目标；
- `memberOf` 把"没有记录"当成员。

**审查**：本批只改了一个辅助函数和两处检查，由我自查，没有另起审查代理。自查核对了以下几点：
- `canControl` 的三个调用方（`UpdatePlayback`、`RemoveSong`、`handleSongChange`）都只看"出错或无权限"，错误文字变化不影响行为；
- `Connect` 拒绝非成员时仍返回 `ErrNotMember`，握手阶段按 `errors.Is` 映射为 `ClosePolicyViolation`。

**验证**（本机 macOS）：`COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make check` 退出码 0，e2e 61/61。这次运行与第 69 批审查后的那次是同一次，当时工作区已含本批改动。

## 批次 71：archtest 按类型检查"导出的方法、接口方法与类型要被引用"（2026-12-24）

**问题**（T-TOOL-05，P3）：
- 原来的 `TestExportedMethodsAndTypesAreReferenced` 按名字统计引用：生产代码里出现任何同名标识符，就算被引用。
- 所以 `RoomRepository.Update` 会因为别处有别的 `Update` 而漏报，T-DEAD-03 的 6 个零调用方都是这样漏掉的。
- `make go-dead` 把"类型转成过某个接口"的实现视为可达，也不报这类问题。

**改动**：新文件 `internal/archtest/references_test.go`，原来的按名字检查删除，`externalInterfaceMethods` 移过去：
- **类型检查的方式**：`go list -export -deps -json` 按依赖在前的顺序列出全部包。
  - 模块里的生产包（不含测试文件与 `internal/test*`）逐个从源码类型检查，互相导入时用这里检查出的同一份对象。
  - 模块外的依赖用标准库 `importer.ForCompiler(fset, "gc", …)` 读导出数据，导出数据来自构建缓存。
- **统计方式**：按对象统计 `types.Info.Uses`。
  - 用到的接口方法，传给模块里实现了这个接口的类型的同名方法。未导出的实现类型（如 `mysqlTrackRepository`）也算在内。
  - 接口方法本身也作为声明检查：接口里有、却没人经接口调用的方法会被报出。
- **耗时**：全模块 21 个包约 0.8 秒，`-race` 下相同。不新增依赖。

**验证**：
- 当前代码零报告。
- 把新检查放到批次 68 之前的代码（`99a0f20`）上跑，报出 4 处：`RoomRepository.Update`、`RoomRepository.GetMessages` 各自的接口方法与实现。同样的代码上，原来按名字的检查通过。
- 变异：给 `model.Track` 加一个没人调用的导出方法 `Close`（别处有别的 `Close` 被调用），被报出。
- 本批只改测试代码，靠上面的旧代码回放与变异验证，没有另起审查代理。
- 本机 macOS：`COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make check` 退出码 0，e2e 61/61。

## 批次 72：一起听的四种消息直接交给 useListenSync；房间消息的 data 不再按字符串解析；删除没有来源的消息类型与常量（2026-12-24）

**问题**：
- T-WEB-41（P3）：RoomContext 收到 `master_sync`、`master_request`、`master_mode`、`song_change` 后，经 window 自定义事件转给 `useListenSync`。两者在同一个 Provider 里，事件总线只有一个发送方和一个接收方，类型靠 `CustomEvent<T>` 断言。
- T-WEB-42（P3）：RoomContext 里 10 处 `typeof message.data === 'string' ? JSON.parse(message.data) : message.data`。
- 服务端从没发送过 `error` 消息：`MsgTypeError` 自 `b4753ec` 起只有声明，前端却有处理分支。
- archtest 的引用检查只管类型与方法，没人用的导出常量、变量一直留着。

**核实**：服务端发给房间连接的每种消息，`Data` 都是对结构体或 map 做 `json.Marshal` 的结果，没有一处转发客户端的原始 `data`。核对范围是 `core/room` 里全部 `WSMessage{` 构造与发送路径：`announce`、`BroadcastWSMessage`、`SendToUser`、`replyPong`、`connection_state`。字符串形式的 `data` 只出现在反方向：前端 `sendWSMessage` 序列化两次，服务端 `HandleMessage` 开头解开，记为 T-WEB-44。

**改动**：
- `useListenSync`：
  - 原来四个挂、摘 window 监听的 effect，改为四个处理函数，在调用时按身份、模式判断要不要处理。
  - 返回一个不变的 `handleMessage`，经 ref 调到最近一次渲染的处理函数。连接的 `onmessage` 在建连时绑定一次，所以不能直接用每次渲染新建的函数。
- RoomContext：
  - `postMode`、`reportMasterPlayback`、`isOwner` 与 `useListenSync` 的调用移到 `handleWSMessage` 之前。
  - 四种消息直接交给 `handleListenMessage`，四个事件名删除。
  - 其余消息直接使用 `message.data`。
  - `song_search` 去掉逐字段照抄的 `.map`：字段与服务端的 `SongCardData` 一一对应。
- 删除：
  - 前端的 `'error'` 消息类型与处理分支；
  - `core/room/hub.go` 的 `MsgTypeError`、`MsgTypeSync`；
  - `model/room.go` 的 `RoomRoleAdmin`、`RoomMsgTypeSystem`、`RoomMsgTypeSongAdd`。这三个值从没有代码写入过，对应的列是 `varchar(20)`，字段注释改为实际写入的取值。
- 防回归：archtest 的引用检查扩展到导出的包级常量与变量，改名为 `TestExportedDeclarationsAreReferenced`。

**新记录的任务**：
- T-WEB-44：前端发送时两次序列化 `data`。
- T-ROOM-10：聊天搜歌卡片在广播与历史消息里是两种形状（`id` 一个是数字一个是字符串），RoomChat 还处理服务端从没写过的消息类型。
- T-ROOM-D2 补充：`transfer_owner` 的 WebSocket 处理自批次 69 起没有发送方。

**审查**（独立审查代理，只给代码与要核实的问题）：未发现正确性问题，确认了服务端不发字符串 `data`、删掉的常量没有依赖方、hook 顺序与 effect 执行顺序不变。两处低严重度的行为变化已修：
- 四种消息原来有 `if (message.data)`，去掉后缺 `data` 的消息会让处理函数抛错（现在的服务端一定带 `data`）。已在 `handleMessage` 里补回判断。
- 处理函数原来挂在 window 事件上，抛出的异常是未捕获异常，e2e 的"页面没有异常"断言能看到；改为直接调用后，异常被 `handleWSMessage` 外层的 try 吞掉，只剩一条"解析失败"日志。已把 try 收窄到只包 `JSON.parse`：处理中的异常照常抛出（浏览器里 `onmessage` 抛错不影响连接）。变异"`onMasterMode` 做完事后抛错"被 e2e 以"页面异常：Error: M5"抓住。
- 审查还指出：引用检查报错时让人"删掉"，若删的是 iota 块中间的常量，后面的值会整体移位。模块里只有一处未导出的 iota（`core/netease/client.go`），暂不处理。

**验证**（本机 macOS）：
- 审查修正后 `COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make check` 退出码 0，e2e 61/61（修正前也跑过一次，结果相同）。
- 前端变异（4 个全部抓住，在 `/private/tmp/<user>/mut/b72-*` 副本里只跑相关用例）：
  - 转发列表漏掉 `song_change`：7 个用例失败。
  - 房主在聊天模式也应答状态请求：失败 1 个。
  - 聊天模式也跟随切歌：失败 1 个。
  - `handleMessage` 不经 ref、直接用首次渲染的处理函数：2 个跨页面用例失败。
- archtest：
  - 把扩展后的检查放到本批之前的代码（`702138c`）上跑，正好报出本批删掉的 5 个常量。
  - 变异：加一个没人用的导出变量，被报出。

## 批次 73：断线期间房间被解散，重连时服务端以 4404 关闭，前端退出房间、不再重连（2026-12-24）

**问题**（T-WEB-39 剩下的部分，P2）：
- 断线期间房间被房主解散，前端按退避重试 10 次（约 3 分钟）后停在"连接失败"，界面还留在已经不存在的房间里。
- 拒绝重连的是 `WebSocketHandler` 升级前的 `GetRoom` 检查：已解散的房间回 HTTP 404。浏览器的 WebSocket 看不到握手的状态码，只得到 1006，分不出是房间没了还是网络断了。
- 解散只改房间状态、不删成员记录，所以前面的 `memberOnly` 照样通过。任务池原来以为是 `memberOnly` 回 403，已更正。
- 测试替身 `testrepo.Rooms.GetByID` 不按状态过滤，与 MySQL 实现（只返回 `status = active`）不一致，所以测试里看不到这个问题：用旧替身时，接入已解散的房间反而会成功。

**方案**：没有按任务池原来的方案在重连失败后另查 `GET /api/rooms/{id}`，而是让服务端直接告诉前端房间没了。这样少一次请求，前端也不用猜 1006 的含义。
- 后端：
  - 房间检查从升级前移到升级后的 `Connect`：房间不存在或已解散时返回 `ErrRoomClosed`，`WebSocketHandler` 以应用关闭码 4404（`room.CloseRoomClosed`）关闭。升级前不再重复查房间。
  - 非成员仍在升级前被 `memberOnly` 以 403 拒绝，`TestRoomRoutesOnlyServeMembers` 不变。
- 前端：
  - `onclose` 收到 4404 时不再重连，调用 `leaveDisbandedRoom`：退出房间，并提示"房间已被房主解散"。
  - 收到 `room_disband` 消息时也走这个函数，原来那段内联的处理删除。
- 替身：`testrepo.Rooms.GetByID` 与 MySQL 实现一样只返回进行中的房间；新增 `Close`，与 MySQL 实现一样只改状态。
- 契约：新增 `core/room/contract_test.go`，读 `RoomContext.tsx` 里的 `ROOM_CLOSED_CLOSE_CODE`，与 `CloseRoomClosed` 比对。
- e2e 夹具：`closeSockets` 增加 `code` 选项，用来发送带关闭码的关闭帧。

**测试**：
- `TestReconnectToDisbandedRoomIsClosedWithRoomClosed`（真实路由与 hub，Redis 用 `testredis`）：
  1. 房主经接口解散房间；
  2. 成员重新接入时升级成功；
  3. 随后收到 4404 关闭，连接没有注册进房间。
- e2e"断线期间房间被解散：重连时服务端以 4404 关闭，退出房间并提示，不再重连"：
  1. 连接意外断开后自动重连；
  2. 服务端不注册这条连接、以 4404 关闭；
  3. 前端提示解散，恢复个人播放列表，3 秒内不再重连，页面没有异常。

**验证**（本机 macOS）：
- 旧代码回放：
  - 新的 Go 测试放到本批之前的后端（`ed5ea0b`）上，用旧替身时失败（收到 `connection_state: connected`），用新替身时也失败（握手 404）。
  - 新的 e2e 放到旧的 `RoomContext.tsx` 上失败（等不到解散提示）。
- 变异（3 个全部抓住）：
  - `Connect` 不查房间：Go 测试收到 `connected`。
  - `WebSocketHandler` 不映射 `ErrRoomClosed`：收到 1011。
  - 前端常量改成 4403：契约测试报出两边不一致。
- 新记录 T-ROOM-11：已解散房间的 HTTP 接口对原成员照常开放，加歌会重新写出这个房间的 Redis 歌单；解散时服务端不断开房间里的连接。
- `COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make check` 退出码 0，e2e 62/62。
- 审查：本批由我自查，没有另起审查代理，靠上面的旧代码回放与变异验证。自查核对了以下几点：
  - 兼容：前端先于后端上线（或旧页面没刷新）时，旧前端收到 4404 当作异常关闭，照旧重试，与原来收到 1006 一样。
  - 开销：`Connect` 多的一次按主键查房间，正是升级前删掉的那一次，总数不变。
  - 自己解散时 `isManualDisconnectRef` 已置位，`onclose` 不会重复处理。

## 批次 74：聊天搜歌卡片在广播与聊天记录里统一为 model.SongCard；房间聊天等播放结果再提示；删除没有来源的消息类型与 admin 角色（2026-12-24）

**问题**：
- T-ROOM-10（P3）：
  - `song_search` 广播用 `SongCardData`，`id` 是数字，要经 `parseSongID` 转换。历史消息接口返回的是存进库的 `model.SongCard`，`id` 是字符串。RoomChat 因此只能把 `id` 声明成 `number | string`。
  - RoomChat 读历史时还处理 `system`、`song_add` 两种消息类型，服务端从没写过。
  - 前端的成员角色里还有 `admin`，服务端同样从没写过。
- T-WEB-38（P3）：聊天房间里点歌曲卡片，不等播放结果就提示"开始播放"，放不了时先后弹出成功与失败两条提示。
- 同一份"卡片转播放器歌曲"的逻辑写了 3 遍：`SongCard.tsx` 的 `toTrack`、RoomChat 的内联对象、`BotView` 的 `songToTrack`。
- `songMeta.ts` 的 `neteaseIdOf` 与 `stream.ts` 的 `neteaseSongId` 逐行相同。

**改动**：
- 后端：
  - `SongSearchData.Songs` 改为 `model.SongCardList`，直接放 `SearchSongCards` 的结果。
  - `SongCardData`、`parseSongID` 删除。
- 前端：
  - `common/SongCard.tsx` 导出 `songCardToTrack`，聊天助手的卡片与 RoomChat 共用。原来的 `trackId: song.id` 没有作用，已删除（流由 `id` 与 `source` 决定）。歌手按 `songMeta` 的写法用逗号连接。
  - RoomChat：
    - 用 `SongCardData`，删掉本地的 `SongCard` 接口与 `picUrl`（服务端从不发）。
    - 删掉 `system`、`song` 两种消息类型与系统消息的渲染分支。
    - `handlePlay` 等 `playTrack` 的结果再提示成功。
    - 加歌的来源取卡片的 `source`，原来写死 `'netease'`。
  - 成员角色只剩 `owner | member`：`RoomMembers` 的管理员图标、底色与图例删除，`RoomPlaylist` 的权限判断去掉 `admin`。`role_update` 的类型改为 `Pick<RoomMemberOnline, 'userId' | 'role'>`。
  - `neteaseIdOf` 删除，3 个调用方改用 `neteaseSongId`。
- 替身：`testrepo.Rooms` 新增 `CreateMessage`。
- 兼容：旧前端收到字符串 `id` 照样能用，原来就对 `id` 先 `Number()` 或 `String()` 再用；历史消息早已是字符串。

**测试**：
- `TestSongSearchBroadcastMatchesHistory`：广播里的卡片 JSON 与聊天记录接口返回的相同。
- e2e"房间聊天里点搜歌卡片播放：等播放结果再提示，放不了的歌只提示无法播放"：
  1. 一张卡片的流不存在、一张存在；
  2. 点前者，只出现"无法播放"；
  3. 点后者，加载好后提示开始播放。
- 原有的搜歌卡片 e2e 改用字符串 `id`，与新契约一致。

**验证**（本机 macOS）：
- 旧代码回放：
  - 新的 Go 测试放到本批之前的后端（`a3f5633`）上失败：广播的 `id` 是数字。
  - 新的 e2e 放到旧的 `RoomChat.tsx` 上失败：放不了的歌也提示了开始播放。
- 变异：`songCardToTrack` 的来源写死为 `local`，e2e 失败。
- 本批由我自查，没有另起审查代理，靠上面的旧代码回放与变异验证。
- 新记录 T-WEB-45：Bot 页的 `/api/netease/search` 是第三种形状，`BotView.songToTrack` 仍是单独一份。
- `COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make check`：第一次退出码 2，新 e2e 失败（"应在放 card-ok，实际 card-missing"）。原因：播放器状态改动后防抖 50 ms 才写进 localStorage，用例在提示出现后立即读，读到的是旧值。改为等待 localStorage 里的当前歌变成 card-ok 后，单独连跑 3 次都通过；再跑 `make check` 退出码 0，e2e 63/63。

## 批次 75：已解散的房间不再对原成员开放 HTTP 接口；解散时服务端断开房间里的连接（2026-12-24）

**问题**（T-ROOM-11，P3，批次 73 发现，改动前就存在）：
- 解散只改房间状态、不删成员记录。`memberOnly` 只查成员记录，所以带 `{room_id}` 的 HTTP 接口对原成员照常开放。
  - 变异 H3 证实：解散后 `POST /api/rooms/{id}/playlist` 会在 `ClearRoom` 之后重新写出这个房间的 Redis 歌单，没人再读，也不会被清理。
- 解散时服务端不断开房间里的连接，靠前端收到 `room_disband` 后自己断开。不处理这条消息的客户端，仍能在已解散的房间里发消息、加歌。
- `DisbandRoom` 先广播解散、再改库。改库失败时，大家已经离开了一个还在的房间。

**改动**：
- `server/room_handler.go`：新增中间件 `openRoomOnly`，接在 `memberOnly` 之后，用在 5 条带 `{room_id}` 的 HTTP 路由上。
  - 已解散的房间对原成员回 404。原成员知道这个房间号，不需要与"不是成员"混淆。
  - 非成员仍在 `memberOnly` 被 403 挡下，防枚举不变（变异 H4：顺序颠倒后，非成员对不存在的房间得到 404，被 `TestRoomRoutesOnlyServeMembers` 抓住）。
  - WebSocket 路由不经过 `openRoomOnly`：它要升级后以 4404 关闭（批次 73）。
- `core/room/hub.go`：
  - `RoomHub.CloseRoom(roomID, farewell)` 在 Run goroutine 里给房间的每条连接先发 `farewell`，再以 `CloseRoomClosed` 关闭。同一个发送通道保证解散消息在关闭帧之前到达。
  - 先关掉全部连接，再逐个移除，所以移除时宣布的离开消息不会发给正在被关闭的人。
  - `Client.closeSend(frame)` 记下关闭帧，`WritePump` 发出它；原来固定发不带关闭码的关闭帧，其余调用方传 `nil`，行为不变。
- `DisbandRoom`：先关闭房间（改库、清缓存），成功后调用 `hub.CloseRoom` 发送解散消息并断开连接。`broadcastRoomDisband` 删除。
- 前端不用改：
  - 收到 `room_disband` 时走 `leaveDisbandedRoom`；漏掉它时，4404 走同一个函数。
  - 房主自己解散时 `isManualDisconnectRef` 已置位，既不提示，也不重连。

**测试**：`TestDisbandDisconnectsMembersAndClosesRoomRoutes`，真实路由与 hub，Redis 用 `testredis`：
1. 成员连着时房主解散房间；
2. 成员先收到 `room_disband`，再收到 4404 关闭，连接离开 hub；
3. 逐条访问路由表里的 HTTP `{room_id}` 路由：原成员 404，非成员 403；
4. 加歌请求没有重新写出 Redis 歌单。

**验证**（本机 macOS）：
- 旧代码回放：放到本批之前的后端（`5c7ba99`）上失败，收到解散消息后一直等不到关闭。
- 变异（4 个全部抓住）：
  - H1：不发 `farewell`，先收到的是 4404。
  - H2：`WritePump` 不用记下的关闭帧，收到 1005。
  - H3：加歌路由不经过 `openRoomOnly`，返回 200，且重新写出了歌单。
  - H4：中间件顺序颠倒，非成员得到 404。
- 已知的窄窗口，未处理：`Connect` 查房间通过后、注册进 hub 之前房间被解散，这条连接会留在已解散的房间里。要关掉这个窗口，hub 得记住已解散的房间号。
- 本批由我自查，没有另起审查代理，靠上面的旧代码回放与变异验证。
- `COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make check`：第一次 `go-fmt` 失败，删除 `broadcastRoomDisband` 后多留了一个空行；`gofmt -w` 修正后退出码 0，e2e 63/63。

## 批次 76：房主上报的过时检查只在切歌后 10 秒内生效，切过一次歌后房主换的歌不再一直被丢掉（2026-12-24）

**问题**（T-ROOM-08，P3，原标"待核实"，本批核实）：
- `handleMasterReport` 的过时检查是"版本号 > 0（有人切过歌）且上报的不是缓存里那首，就丢掉"。版本号只增不减，房间里切过一次歌，这条检查就一直生效。
- 房主在听歌模式下换歌，有两条路径：
  - 房间歌单与上一首、下一首走 `playRoomItem`，发切歌消息，缓存跟着变。
  - 在聊天里点搜歌卡片、在别的页面点歌，直接调用 `playTrack`，不发切歌消息，只靠房主的上报传给听众。
- 没人切过歌时，第二条路径正常（以房主为准）；切过一次之后，这条路径上的上报全被丢掉。房主一个人在放，听众一直停在别人切的那首，同一个操作前后表现不一样。
- 任务池原来写的场景是"房主切回听歌模式后上报的是自己在放的歌"。核实后发现 `enterRoomMode` 会清空当前歌，切回时手上没有歌、不上报，问题出在之后换的歌上。

**为什么用时间窗口**：这条检查的本意只是挡住切歌那一刻已经在路上的旧上报（代码注释："防止授权用户切歌后被房主的旧状态覆盖"）。
- 前端收到切歌消息后暂停上报 3 秒，恢复后只上报新歌（`roomListenSync.ts`）。
- 同一条 WebSocket 连接上的消息按顺序到达，所以旧上报最多比切歌晚一个往返。
- 切歌后 10 秒（`staleReportWindow`）足以覆盖慢网络；过了这段时间，房主上报别的歌就是他自己换了歌，以房主为准。
- 考虑过让房主在上报里带上"见过的版本号"，服务端按版本比较。这样更精确，但从聊天模式切回来的房主收不到期间的切歌消息（切歌只发给听歌模式的人），还得另给他补版本号，前后端协议都要改，复杂度不匹配。

**改动**：
- `model.RoomPlaybackState` 新增 `SongChangedAt`（毫秒），切歌时记下，房主上报写回缓存时原样保留。
- Redis 播放状态 hash 新增字段 `song_changed_at`。本批之前写入的状态没有它，读出来是 0，按很久以前切过歌处理。部署那一刻在路上的旧上报可能放过一条，下一次切歌后恢复正常。
- `supersededReport` 改为在 `now - SongChangedAt` 不超过 10 秒时才比较流，不再看版本号。版本号照常递增，`GET /playback` 与 `playback` 广播里仍有它；新字段带 `omitempty`，只是新增，前端不读。

**测试**：
- 原有的 `TestStaleMasterReportIsDroppedByStream` 不改，照常通过：切歌后立即到达的旧上报被丢掉。
- 新增 `TestOwnerReportLongAfterSongChangeIsAccepted`（真实 Redis）：
  1. 成员切歌；
  2. 把切歌时间挪到 11 秒前；
  3. 房主上报另一首，听众收到 `master_sync`，缓存换成房主的歌，切歌时间保留。

**验证**（本机 macOS）：
- 新测试依赖新字段，放到旧代码上编译不过，改用变异验证（3 个全部抓住）：
  - V1：换回"版本号 > 0 就丢"，新测试失败（听众收不到）。
  - V2：上报写回时不保留切歌时间，新测试失败。
  - V3：缓存不写 `song_changed_at`，原有的过时检查测试与新测试都失败。
- 本批由我自查，没有另起审查代理。
- `COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make check` 退出码 0，e2e 63/63。

## 批次 77：听歌模式下刷新页面，恢复的是进房前的个人歌曲与进度（2026-12-24）

**问题**（T-WEB-37，P3）：
- 听歌模式下，localStorage 的 `playerState` 存的是正在放的房间歌曲；进房前的个人状态只在内存里（`personalSnapshotRef`）。
- 刷新后，播放器恢复成房间放过的歌。之后重新加入房间，"进房前的个人状态"取的也是这首。离开房间后，个人的当前歌变成了房间放过的最后一首。

**改动**（`web/ui/src/contexts/PlayerContext.tsx`）：
- 进房前的个人歌曲与进度另存在 localStorage 的 `personalSnapshot`，字段与 `playerState` 同名（`currentTrack`、`currentTime`、`duration`）：
  - 在听歌模式时，`persistPlayer` 随播放器状态一起写这个键；
  - 不在听歌模式时，删掉它。
- `loadSavedPlayer` 在有这个键时，用它覆盖 `playerState` 的当前歌与进度：刷新后已不在房间里，直接恢复个人状态。之后重新进房，保存的快照就是正确的个人状态。
- `playerState` 照旧存正在放的歌，格式不变。e2e 有几十处靠它观察听歌模式下的播放器，改它的内容要连带改大量用例；新增一个键，原有数据照常能读。
- 考虑过在 `savePersonalSnapshot` 里马上保存一次，按删除测试去掉了：重新加入听歌模式时不改播放器状态，那时 `playerState` 里还是个人歌曲，刷新后的结果相同。

**测试**：e2e"听歌模式下刷新页面：恢复进房前的个人歌曲与进度，而不是房间放过的歌"：
1. 进房前在第 7 秒，听歌模式下放房间的网易云歌曲 2；
2. 刷新后，当前歌是个人的本地歌 3，进度第 7 秒，没有在播放，个人播放列表不变；
3. 快照键已删除。

**验证**（本机 macOS）：
- 旧代码回放：新用例放到旧的 `PlayerContext.tsx` 上失败（等不到个人歌曲）。
- 变异：不删快照键，新用例失败。
- 本批由我自查，没有另起审查代理。
- `COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make check` 退出码 0，e2e 64/64。

## 批次 78：心跳超时后不等关闭握手，立即按断开处理并重连（2026-12-24）

**问题**（T-WEB-40，P3，批次 53 审查指出，改动前就存在）：
- 心跳超时后，前端调用 `close()`，等 `onclose` 去重连。
- 链路真的断了时关闭握手完成不了，`onclose` 要等浏览器的关闭握手超时（真实时间，不在页面里计时）才来。
- 这段时间里 `isConnected` 仍为真，网络恢复的处理也不重连，房间连接处于"看起来连着、实际收不到消息"的状态。

**改动**（`web/ui/src/contexts/RoomContext.tsx` 的 `connectWebSocket`）：
- 把 `onclose` 里的处理抽成同一连接内的 `handleClosed(code)`：
  - 置 `isConnected` 为假，清心跳计时器；
  - 4404 时退出已解散的房间；
  - 其他非正常关闭且仍在本房间时重连。
- `onclose` 只记日志并调用 `handleClosed(event.code)`。
- 心跳超时分支改为 `closeQuietly(ws)`（这条连接的回调不再触发，避免之后迟到的 `onclose` 再处理一次），然后 `handleClosed(1006)`。
- 两条路径用同一段处理，不复制。

**测试**：
- 夹具服务端新增 `stallSockets(match)`：这些连接之后收到的一切（含客户端的关闭帧）都不处理、不回应，TCP 连接留着，模拟链路已断。
- e2e"房间连接心跳超时而链路已断（关闭握手完成不了）：不等关闭握手，立即按断开处理并重连"：
  1. 进房后停住这条房间连接；
  2. 用 `Emulation.setVirtualTimePolicy`（`advance`，`budget: 60000`）让页面计时器快进 60 秒虚拟时间后停住：够心跳超时（约 50 秒）加一次重连退避（1 秒），不够新连接再超时一次（约 101 秒），所以断言恰好多一条连接；
  3. 5 秒真实时间内看到新的房间连接；
  4. 用例结束时断开停住的连接：夹具服务端各用例共用，留着会被后面的用例当成本页的房间连接（第一次 make check 因此连带 3 个用例失败）。
- 不加 `budget` 时虚拟时间 2 秒真实时间里跑了约 80 小时、重连 126 次，断言没法精确。

**验证**（本机 macOS）：
- 旧代码回放：新用例与新夹具放到旧的 `RoomContext.tsx`（HEAD `cee84ae`）上失败（等待超时（5000ms）：心跳超时后立即重连）。
- 本批由我自查，没有另起审查代理。
- `COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make check` 退出码 0，e2e 65/65。

## 批次 79：房间 WebSocket 消息的 data 直接发对象，不再先序列化成字符串（2026-12-24）

**问题**（T-WEB-44，P3，批次 72 发现）：
- 前端 `sendWSMessage` 把 `data` 先 `JSON.stringify` 一次再放进消息，整条消息又序列化一次：协议里的 `data` 是"JSON 里套着的 JSON 字符串"。
- 服务端 `HandleMessage` 开头专门把字符串形式的 `data` 解开；e2e 的 `sentOfType` 也要再 `JSON.parse` 一次。
- 服务端发出的 `data` 一直是对象：两个方向的形状不一致，以后接别的客户端（移动端、机器人）也得照抄这个怪规矩。

**改动**：
- `web/ui/src/contexts/RoomContext.tsx`：`sendWSMessage` 直接放 `data`（`undefined` 时 `JSON.stringify` 自然省掉这个字段）。
- `web/ui/e2e/run.mjs`：`sentOfType` 只按类型筛选，不再解第二层。
- `core/room/manager.go`：服务端解开字符串的分支**保留**。前端用 scp 单独发布，打开着的旧页面不刷新就一直发字符串，它们是真实的调用方。注释写明保留原因，删除任务记为 T-WEB-46（要看部署状态，与 T-ROOM-04 同类）。
- 批次 72 记录的打算是"单改前端不删代码，等别的改动经过时一起做"。现在任务池里能独立做的已不多；而且不先改前端，服务端这个分支永远删不掉。所以把它作为两步删除的第一步先做。

**测试**：
- Go：`TestStringEncodedDataFromOldFrontendIsDecoded`（`core/room/listen_sync_test.go`）：按旧前端的形状发字符串形式的切歌消息，切歌的人收到 `s1` 的切歌。守着兼容分支直到 T-WEB-46 删除。
- e2e：原有用例经 `sentOfType` 读前端发出的 `data` 字段，现在要求它是对象。

**验证**（本机 macOS）：
- 旧代码回放：旧的 `RoomContext.tsx`（HEAD `962a1dc`）配新的 e2e，房间相关的 27 个用例里 5 个失败（读到的 `data` 是字符串）。
- 变异：去掉服务端解开字符串的分支，新 Go 测试失败（"字符串形式的 data 没被处理"）。
- 本批由我自查，没有另起审查代理。
- `COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make check` 退出码 0，e2e 65/65。

## 批次 80：登录、注册失败时表单显示服务端的错误（2026-12-24）

**问题**（T-WEB-47，P1，批次 79 之后的前端扫描发现，本批核实）：
- `AuthContext` 的 `isLoading` 有两个用途：启动时从 localStorage 恢复登录态，以及 `login`/`register` 进行中。
- `App` 在 `isLoading` 为真时用“Initializing System...”代替整个 `<Router>`。于是提交登录表单就卸下了表单；请求失败时表单 `catch` 里设的错误落在已卸下的组件上，回来的是一张空表单。
- 结果：密码错了用户什么提示都看不到。`authInterceptor` 专门放过了登录接口的 401（`ownsUnauthorized`），就是要让表单处理它，但表单已经不在了。
- 注册成功：服务端随注册返回令牌，前端随即算作已登录，`/register` 路由直接跳到曲库页；表单的“Registration successful! Please login.”从来显示不出来。它 2 秒后的 `navigate('/login')` 还会把这期间去了别的页的用户拽走。
- `login` 与 `register` 是两份几乎一样的代码（请求、检查、存令牌、设状态）。

**改动**：
- `web/ui/src/contexts/AuthContext.tsx`：
  - 两份合成一个 `authenticate(path, body, fallbackError)`，`login`、`register` 各一行；
  - 不再改 `isLoading`，它只表示启动时恢复登录态；表单自己有 `isLoading` 管按钮；
  - 删掉只把错误原样再包一层的 `try/catch` 与 `setItem` 之前多余的 `removeItem`。
- `web/ui/src/components/auth/RegisterForm.tsx`：注册成功与登录一样 `navigate('/music-library')`；删掉显示不出来的成功提示及其状态、清空表单与 2 秒后的跳转。最终停在曲库页，与原来一样。

**测试**（e2e）：
- “登录或注册失败：表单留在原处，显示服务端给的错误”：登录 401、注册 409，表单都显示服务端的错误文字、留在原路径、保留输入。
- “注册成功即已登录：进曲库页并留在那里，不再过两秒跳回登录页”：注册后进曲库页，随即去专辑页，2.5 秒后仍在专辑页。

**验证**（本机 macOS）：
- 旧代码回放：两个新用例放到旧的 `AuthContext.tsx`、`RegisterForm.tsx` 上都失败：
  - 等不到登录失败的错误提示；
  - 注册后被带到 `/1qfm/login`。
- 本批由我自查，没有另起审查代理。
- `COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make check` 退出码 0，e2e 67/67。

## 批次 81：上传的封面不再互相覆盖（2026-12-24）

**问题**（T-REL-17，P1，批次 79 之后的后端扫描发现，本批核实）：
- 两条上传路径都按元数据给封面取 MinIO 对象名：
  - `POST /api/upload` 的 `coverFile` 用 `generateSafeFilenamePrefix(title, artist, album)`；
  - `POST /api/upload/cover` 用 `generateSafeFilenamePrefix(artist, album, "") + "_cover"`。
- `generateSafeFilenamePrefix` 滤掉 `[a-zA-Z0-9_\-\.]` 以外的全部字符。中文元数据只剩分隔符，例如周杰伦的《叶惠美》《七里香》两张专辑封面都叫 `covers/_-__cover.png`。
- 后传的覆盖先传的。之前存了这个地址的曲目、专辑都变成显示别人的封面，专辑的封面还会复制给它的曲目。元数据相同的两个用户也互相覆盖。
- 即便没撞名，原地覆盖也看不到：`/static/` 回 `Cache-Control: max-age=31536000`，浏览器一年内都用旧图。

**改动**：
- `server/track_handlers.go`：新增 `newCoverObject(uploadName)`，每次上传取 `uuid.NewString()` 加上传文件的扩展名（没有时 `.jpg`），返回 MinIO 对象路径与 `/static/` 地址，两条上传路径共用。
- 已存的封面地址不变，照常能读；已被覆盖的旧封面找不回来。
- 重新上传封面时旧对象留在 MinIO 里不删：哪些行还引用它要查库才知道，留给以后需要时清理。
- 曲目的 `FilePath` 仍由 `generateSafeFilenamePrefix` 算出，那一列归 T-REL-15。
- `internal/testminio`（新）：`core/audio` 测试里连真实 MinIO 的 `useMinIO`、`readObject` 移过来，成为 `testminio.Use`、`testminio.Read`，`server` 的测试也要用。archtest 不许同一个测试辅助在多个包里各定义一份。

**测试**：`server/cover_upload_test.go` 的 `TestCoversWithNonASCIIMetadataDoNotOverwriteEachOther`（真实 MinIO）：按 AlbumsView 的表单形状上传两张中文元数据的封面，两个地址不同，各自读回自己的内容。

**验证**（本机 macOS，`/opt/homebrew/bin/minio`）：
- 旧代码回放：新测试放到旧的 `track_handlers.go` 上失败（两张封面得到同一个地址 `/static/covers/_-__cover.png`）。
- 本批由我自查，没有另起审查代理。
- `COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make check` 退出码 0，e2e 67/67。

## 批次 82：`/static/` 对不存在的对象回 404，不再回 200 并缓存一年（2026-12-24）

**问题**（T-REL-18，P2，批次 79 之后的后端扫描发现，本批用真实 MinIO 核实）：
- `StaticHandler` 只在 `GetObject` 出错时回 404。minio-go v7.0.92 的 `GetObject` 只校验桶名与对象名，不发请求（`api-get-object.go` 返回惰性的 `*Object`）。
- 对象不存在或 MinIO 读失败，错误要到 `io.Copy` 第一次读时才出现。那时已经写出 200 与 `Cache-Control: public, max-age=31536000`：浏览器把一个空响应当封面缓存一年，错误只进日志。
- `detectContentType` 按路径前缀定类型，封面一律 `image/jpeg`，PNG、WebP 也不例外；上传时其实已把请求里的类型存进了 MinIO。
- 启动时 `InitMinio` 的“测试读取权限”同样只调用 `GetObject`、不读，没有读权限也打印“读写删权限验证通过”。

**改动**：
- `server/static_handler.go`：
  - 写响应头之前先 `object.Stat()`。它发出的就是这次 GET，内容留给之后的 `io.Copy`，不多一次往返；
  - `NoSuchKey` 回 404，其他错误记日志并回 500，都不带缓存头；
  - Content-Type 用 `info.ContentType`，删掉 `detectContentType`。曲目音频不经 `/static/`（上传的音频不进 MinIO，流走 `/streams/`），删掉它的 `audio/` 分支不影响任何地址。
- `storage/minio.go`：读权限检查真的读出测试文件，并与写入的内容比对。

**测试**（`server/static_handler_test.go`，真实 MinIO）：
- `TestStaticMissingObjectIsNotFoundAndNotCached`：不存在的对象回 404，不带 `Cache-Control`。
- `TestStaticObjectIsServedWithStoredContentType`：经上传接口存一张 PNG 封面，读回 200、原内容、`image/png`、长期缓存。

**验证**（本机 macOS，`/opt/homebrew/bin/minio`）：
- 先写测试再改：两个新测试在改动前都失败，分别是“不存在的对象应回 404，实际 200”和“Content-Type 应为上传时的 image/png，实际 "image/jpeg"”。
- 启动时的读权限检查没有自动化测试：要一个有写权限、没有读权限的 MinIO 用户才能测，这里只经 `testminio.Use`（每个 MinIO 测试都调用 `InitMinio`）确认正常路径不受影响。
- 本批由我自查，没有另起审查代理。
- `COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make check` 退出码 0，e2e 67/67。

## 批次 83：只能把自己的、没删掉的曲目加进播放列表（2026-12-24）

**问题**（T-SEC-12，P1，批次 79 之后的后端扫描发现，本批核实）：
- `POST /api/playlist` 带 `trackId` 时只检查曲目在不在。曲目 ID 自增，任何登录用户都能把别人的曲目加进自己的播放列表，`GET /api/playlist` 随后读回它的标题、歌手与封面地址。
- 已删除（`state = 0`）的曲目也能加。
- 曲目是私有的：T-SEC-04 删除了按 ID 拉任意曲目的流接口，T-SEC-10 让专辑接口检查归属。这里是漏掉的一处。
- 前端没有加别人曲目的入口：
  - `addToPlaylist` 的调用方里，本地曲目只来自曲库页（自己的）与专辑页（已检查归属）；
  - 房间与播放器组件不调用它。
  - 所以加上检查不影响现有功能。

**改动**：
- `server/playlist_handler.go`：曲目不存在、不属于当前用户或不是 `model.TrackActive`，一律回 404 "Track not found"。别人的曲目与不存在的一样，不透露它在不在。
- `model/track.go`：新增 `TrackActive`、`TrackDeleted`，取代 `State` 的魔数；`DeleteTrackHandler` 用 `model.TrackDeleted`。删除接口对别人的曲目仍回 403，这是现有行为，不改。

**测试**：`server/playlist_add_test.go` 的 `TestAddToPlaylistAcceptsOnlyOwnActiveTracks`（真实 Redis）。假的曲目仓库里有自己的、别人的、自己已删除的三首：
- 只有自己的回 200；
- 另外两首与不存在的 ID 都回 404；
- 播放列表里只有自己那首。

**验证**（本机 macOS）：
- 先写测试再改：改动前，加别人的曲目 2 回 200，测试失败。
- 本批由我自查，没有另起审查代理。
- `COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make check` 退出码 0，e2e 67/67。

**没做的**：
- 专辑页仍列出已删除的曲目（`GetAlbumTracks` 不过滤 `state`），记为 T-REL-19。要改 SQL，需要真实 MySQL 验证。
- 本机没有可用的 MySQL：
  - Homebrew 的 `mysqld` 9.4 与 8.0.44 都因依赖的动态库已升级而启动不了；
  - colima 没有运行；
  - `neo-hs` 连不上。
- 补 `internal/testmysql` 记为 T-TOOL-06（BLOCKED，要负责人修好本机 MySQL 或同意启动 colima）。

**任务池**：
- 批次 79 之后前后端两个扫描代理的结果已写进任务池：T-WEB-48～53、T-PERF-11、T-REL-20～21、T-API-01～02、T-DEAD-04～06、T-TOOL-06。没核实过的都标着“待核实”。
- 顺带修了 TASKS.md 的表格：
  - 工具链表里的 54 行前端与房间任务是 6 列，而表头只有 5 列，渲染时“方案”一列被丢掉。现在另起“前端与房间（WEB / ROOM）”一节，表头 6 列。
  - 结构熵表头改为 6 列，原来 5 列的行补一个空的“证据”。

## 批次 84：房间里我的权限变了，立即按新权限生效（2026-12-24）

**问题**（T-WEB-48，P1，批次 79 之后的前端扫描发现，本批核实）：
- 收到 `grant_control`、`role_update`，RoomContext 只改在线成员列表 `members`，不改 `myMember`。
- 而权限判断都读 `myMember`：
  - RoomPlaylist 的点播、拖动排序、移除；
  - 交给 PlayerContext 的 `canControl`（上一首、下一首）；
  - 听歌同步。
- 结果：被房主授权的人要离开再进房才能控制，被收回权限的人在这之前也照样能点。
- 断线期间错过的授权，重连后取的成员快照同样只更新 `members`。
- 扫描代理建议把 `myMember` 改成由 `members` 算出。没有采用：`members` 只有在线成员，进房后到服务端注册好连接之前里面没有自己，而 `myMember` 在加入时就由接口给出，算出来会在这段时间变成空。

**改动**（`web/ui/src/contexts/RoomContext.tsx`）：
- 新增 `memberChange(message)`：取出角色与权限变化消息改的是谁、改成什么。
- `applyMemberEvent` 的两个分支改用 `memberChange`；收到这两种消息时，若改的是我，`myMember` 按同一份结果改。两边不会改得不一样。
- 重连后的成员快照到了，按快照里的我补上 `myMember` 的角色与权限。模式以本页为准，由 `switchMode` 管。

**测试**（e2e）：“房间里我的权限变了（授权、收回、成为房主）：歌单的操作立即按新权限显示；断线期间错过的授权按重连后的成员快照补上”。以没有权限的成员进入听歌模式，依次：
1. 授权给别人：仍不显示移除按钮；
2. 授权给我：立即显示；
3. 收回：不显示；
4. 成为房主：显示；不再是房主：不显示；
5. 断开连接时服务端已给我授权：重连后按成员快照显示。

**验证**（本机 macOS）：
- 旧代码回放：新用例放到旧的 `RoomContext.tsx` 上失败（被授权后立即显示移除按钮）。
- 变异：去掉按成员快照补 `myMember`，新用例失败（重连后按成员快照补上授权）。
- 本批由我自查，没有另起审查代理。
- `COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make check` 退出码 0，e2e 68/68。

## 批次 85：往房间加歌只有一种转换，曲库里的本地曲目能加进房间了（2026-12-24）

**问题**（T-WEB-49，批次 79 之后的前端扫描发现，本批核实后由 P2 升为 P1）：
- 往房间歌单加歌有四份载荷构造，各写各的：
  - Collections：HTTP，`netease_` 前缀，`Math.round`；
  - MusicLibraryView：HTTP，`local_` 前缀，`duration: track.duration`；
  - RoomPlaylist：WebSocket，`Math.floor`；
  - RoomChat：WebSocket，**不带前缀**。
- 本地曲目的时长来自 ffprobe，带小数，而服务端 `AddSongRequest.Duration` 是 `int`。本批用服务端的结构体实测，旧载荷解码失败：`json: cannot unmarshal number 213.6 into Go struct field AddSongRequest.duration of type int`。
- 结果：从曲库往房间加本地曲目，几乎每首都回 400，只提示“添加歌曲失败”。
- RoomChat 是最后一个写不带前缀 songId 的地方。
- 前端发的 `hlsUrl` 服务端解码后丢弃：`SongData` 与歌单条目都没有这个字段。前端 `RoomPlaylistItem.hlsUrl` 也没有人读。

**改动**：
- `web/ui/src/utils/stream.ts`：新增 `trackToRoomSong(track)`，是 `roomItemToTrack` 的逆运算：
  - songId 按 `trackStream` 带来源前缀；
  - 时长四舍五入为整秒；
  - 没有歌曲 ID 时返回 null。
- `RoomContext` 的 `addSong`（WebSocket）与 `addSongToRoom`（HTTP）都改为接收 `Track`，在里面转换。删掉 `AddSongToRoomParams`。
- 四个调用方只给出自己手里的 `Track`：
  - MusicLibraryView 直接给曲目；
  - Collections 用已有的 `convertSongToTrack`，删掉重复的标题拼接；
  - RoomChat 用 `songCardToTrack`；
  - RoomPlaylist 把搜索结果写成 `Track`。
- 删掉前端 `RoomPlaylistItem.hlsUrl` 与服务端 `AddSongRequest.HlsURL`。还没刷新的旧页面照样发 `hlsUrl`，已实测：未知字段被忽略，整数时长的旧载荷照常解码。
- `parseRoomSongId` 对不带前缀 songId 的兜底保留：Redis 里已存的房间歌单可能有旧数据。现在已经没有写入方产生这种 songId。

**测试**（e2e）：
- 新增“曲库页把本地曲目加进房间”：时长 213.6 秒的本地曲目 7 经添加菜单加进我的房间。请求体：
  - songId 为 `local_7`、来源 `local`；
  - 时长 214；
  - 不带 `hlsUrl`；
  - 页面提示成功。
- “房间歌单的时长是秒”增加断言：聊天卡片加进房间的 songId 为 `netease_186016`。

**验证**（本机 macOS）：
- 旧代码回放：7 个前端源文件换回旧版，两个用例都失败：
  - “时长应取整为 214 秒，实际 213.6”；
  - “songId 应带来源前缀，实际 186016”。
- 本批由我自查，没有另起审查代理。
- `COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make check` 退出码 0，e2e 69/69。

## 批次 86：搜歌只请求上游一次，不再为每条结果取动态封面（2026-12-24）

**问题**（T-PERF-11，P2，批次 79 之后的后端扫描发现，本批核实）：
- `/api/netease/search` 拿到搜索结果后，为每条结果用站点账号各调用一次 `/song/dynamic/cover`（8 路并发），填进 `videoUrl`。
- 房间加歌每次搜 20 条：一次搜索 = 1 次搜索 + 20 次动态封面。本批用旧代码实测为 `map[/search:1 /song/dynamic/cover:20]`，至少多 3 轮上游往返的延迟。
- 前端从不读 `videoUrl`：BotView 抄进状态后没有任何地方用它。也不能用：`check-conventions` 规定播放元素只有 PlayerContext 的一个，不许渲染 `<video>`（T-WEB-07）。
- 这是“压根没有存在的必要”的一段：每次搜歌都在消耗站点账号的上游配额与延迟，换来一个没人读的字段。

**改动**：
- `server/netease_handler.go`：删掉 `fillDynamicCovers`、`dynamicCoverConcurrency` 与 `searchSongItem` 的 `VideoURL`、从不赋值的 `URL`。两个字段都是 `omitempty`：没有动态封面的歌本来就不带它们，调用方必须已经能处理字段不存在。
- `web/ui/src/components/views/BotView.tsx`：删掉 `videoUrl`。
- 按需取动态封面的 `GET /api/netease/song/dynamic/cover` 暂时保留：仓库里没有调用方，删除与否要确认仓库外有没有调用方，并入 T-DEAD-04。以后真要做动态封面，按需请求单首也比搜索时全取合理。

**测试**（`server/netease_handler_test.go`）：
- 删掉检查动态封面并发与顺序的 `TestSearchFetchesDynamicCoversConcurrentlyAndKeepsOrder` 及其上游替身。
- 新增 `TestSearchMakesOneUpstreamRequest`：搜 20 条只向上游请求 `/search` 一次，结果顺序不变。
- `TestNeteaseRequestsUseTheRightIdentity` 原来靠搜索间接请求 `/song/dynamic/cover` 来检查它带站点账号，现在直接调用动态封面接口检查。

**验证**（本机 macOS）：
- 旧代码回放：新测试放到旧的 `netease_handler.go` 上失败（`map[/search:1 /song/dynamic/cover:20]`）。
- 本批由我自查，没有另起审查代理。
- `COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make check` 退出码 0，e2e 69/69。

## 批次 87：可为 NULL 的文字列写成字符串或 null，专辑页不再显示 [object Object]（2026-12-24）

**问题**（T-API-01，P2，批次 79 之后的前后端扫描发现，本批核实）：
- `model.Album.Description` 与 `model.User` 的 `Phone`、`Preferences`、`NeteaseUsername`、`NeteaseUID` 是 `sql.NullString`，JSON 是 `{"String":…,"Valid":…}`。
- 专辑页 `String(album.description || '暂无简介')`：对象总是真值，**每张**专辑（有没有简介）都显示 `[object Object]`。
- 登录响应的这几个字段也是对象，前端为此在 Navbar、SettingsView、ProfileView 各写了一份 `getStringValue`，三份对空串的处理还不一样。
- 创建专辑先按 `model.Album` 解码，前端总带 `description: ''`，所以必然失败，每次记一条 Error（还先把整个请求体记进 Debug 日志），再换第二个解码器。
- 本批用旧代码实测：
  - 响应为 `"description":{"String":"一张专辑","Valid":true}`；
  - 日志 `cannot unmarshal string into Go struct field Album.description of type sql.NullString`。

**改动**：
- 后端：
  - 新增 `model.NullString`：嵌入 `sql.NullString`，读写数据库不变（编译期断言实现 `sql.Scanner` 与 `driver.Valuer`）；`MarshalJSON` 把 NULL 写成 `null`，其余写成字符串；`NewNullString` 把空串记为 NULL。
  - `model.Album`、`model.User` 的可为 NULL 字段改用它。注册时的 `Phone` 用 `NewNullString`。
  - 创建专辑只解码进一个请求结构（`releaseTime` 是 `time.Time`，与原来按 `model.Album` 解码的语义相同）。删掉二次解码、请求体的重读与 Debug 日志。
  - archtest 的外部接口方法表登记 `MarshalJSON`（`json.Marshaler`）。
- 前端：
  - 三份 `getStringValue` 与 ProfileView 的 `NullString` 接口合成 `utils/nullableText`，专辑页也用它。
  - 它兼容两种形状：前后端分开发布，前端先上线时后端还在发对象；那之前登录、存在 localStorage 里的 `currentUser` 也是对象。
  - NULL、空串与缺省都给占位文字。
  - `User` 与 `Album` 的这些字段类型改为 `NullableText`。
- 登录响应里没有值的字段原来是对象，前端显示“N/A”；现在是 `null`，仍显示“N/A”。

**测试**：
- Go：
  - `model/nullstring_test.go`：JSON 为字符串或 null；`Scan([]byte)`、`Scan(nil)` 与 `Value()` 与 `sql.NullString` 一致。
  - `server/album_create_test.go`：按 AlbumsView 的请求体创建专辑，存入的简介、用户与发行时间正确，响应的 `description` 为字符串或 `null`；发行时间不是 RFC 3339 时回 400。
- e2e：“专辑页的简介”四种情况：新后端的字符串、旧后端的有效对象、旧后端的无效对象、null，都显示正确的文字，不显示 `[object Object]`。

**验证**（本机 macOS）：
- 旧代码回放：
  - 在 `git archive HEAD` 的旧代码树里，用兼容旧代码的探针调用旧的创建专辑接口：响应是对象，且记 Error；
  - 新 e2e 放到旧的 `AlbumDetailView.tsx` 上失败（旧后端的有效对象显示成 `[object Object]`）。
- 仓库层读写这两个模型的 SQL 没有用真实 MySQL 验证（T-TOOL-06）。`Scan`/`Value` 由嵌入的 `sql.NullString` 提供，单元测试覆盖了驱动会给的 `[]byte` 与 `nil`。
- 本批由我自查，没有另起审查代理。
- 第一次 make check 因 archtest 报 `MarshalJSON` 没有被生产代码引用而失败：它由 `encoding/json` 经接口调用。登记后 `COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make check` 退出码 0，e2e 70/70。

## 批次 88：房间里搜歌失败不再把上游错误原文发给所有人，搜歌也不再卡住读循环（2026-12-24）

**问题**（T-REL-20，批次 79 之后的后端扫描发现，本批核实后由 P3 升为 P2）：
- 房间里 `/netease` 搜歌失败时，`"搜索失败: "+err.Error()` 作为发起人自己的聊天消息存库并广播。
- `httpClient.Do` 返回的 `*url.Error` 带着完整的请求地址。本批实测，房间里每个人看到、聊天记录里存着：`搜索失败: 请求 /search 失败: Get "http://127.0.0.1:60911/search?keywords=…": dial tcp …: connection refused`。生产上这个地址就是内网的网易云代理地址。
- 搜歌在 `ReadPump` 里同步执行：
  - 上游一次最长 30 秒，搜歌还要再查一次详情；
  - 等的这段时间读不到浏览器的 pong 帧，而读超时只靠 pong 延长；
  - 上游慢时连接会被服务端当成断开，前端的心跳也会判定超时。

**改动**（`core/room/manager.go`）：
- 失败时房间里只看到“搜索失败，请稍后再试”，错误详情只进日志。消息仍以发起人的名义存库并广播，这是原来的行为，不改。只发给发起人的提示要前端新增一种消息类型，批次 72 删掉了从没被服务端发过的 `error` 类型，这里不新开。
- `HandleMessage` 用 `go` 调用 `handleNeteaseSearch`，不在读循环里等上游。`SendMessage` 与广播本来就被多个连接的读循环并发调用。

**测试**（`core/room/song_search_test.go`）：
- `TestFailedRoomSearchDoesNotExposeUpstreamError`：上游连不上，广播与聊天记录都以“搜索失败”开头，不含上游地址。
- `TestRoomSearchDoesNotBlockReadLoop`：上游的 `/search` 卡住时 `HandleMessage` 在 1 秒内返回；放行后房间照样收到 `song_search`。

**验证**（本机 macOS）：
- 先写测试再改：两个测试在改动前都失败，分别是：
  - 广播里是带地址 `127.0.0.1:60911` 的错误原文；
  - “HandleMessage 在等上游搜索：读循环被卡住”。
- `go test -race` 通过。
- 本批由我自查；批次 78～87 的独立审查代理在后台运行中。
- `COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make check` 退出码 0，e2e 70/70。

## 批次 89：曲库页按来源与 ID 判断当前的歌；个人资料页退出留在应用里（2026-12-24）

**问题**（T-WEB-52，P3，批次 79 之后的前端扫描发现，本批核实）：
- `MusicLibraryView` 判断“正在播放”“当前选中”只比 ID：当前是网易云歌曲 N 时，曲库里的本地歌 N 也点亮。同一判断写了两遍，各带一个 `@ts-ignore`（`trackId` 本就是 `Track` 的字段，什么也没压住）。其余页面早已用 `sameStream`。
- `ProfileView` 完整档案里的“退出”在 `logout()` 后 `window.location.href = '/login'`：整页跳到站点根下的 `/login`，离开了 `/1qfm`。Navbar 的退出用 `navigate`，没有这个问题。

**改动**：
- `MusicLibraryView`：`isTrackSelected = sameStream(playerState.currentTrack, track)`，`isCurrentlyPlaying` 由它加上 `isPlaying` 得出。
- `ProfileView`：退出只调用 `logout()`。`/profile` 的路由守卫随即按带前缀的 basename 跳到登录页。

**测试**（e2e）：
- “曲库页按来源与 ID 判断当前的歌”：当前是网易云歌曲 100 时本地歌 100 的卡片不点亮，当前是本地歌 100 时点亮。
- “个人资料页的完整档案里点退出”：退出后在 `/1qfm/login`，登录表单渲染，令牌已清除。

**验证**（本机 macOS）：
- 旧代码回放：两个新用例放到旧的 `MusicLibraryView.tsx`、`ProfileView.tsx` 上都失败：
  - “当前是 netease-100 时本地歌 100 不应点亮”；
  - 等不到应用里的登录页。
- 本批由我自查。
- `COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make check` 退出码 0，e2e 72/72。

## 批次 90：“添加到聊天室”菜单显示房间的真实人数，“我的房间”只有一种取法（2026-12-24）

**问题**（T-WEB-50，P3，批次 79 之后的前端扫描发现，本批核实）：
- `AddToTargetMenu` 读 `room.members?.length`，`/api/rooms/my` 返回的是 `memberCount`，没有 `members`，所以每个房间都显示“0 人在线”。
- `/api/rooms/my` 在 `MyRoomList` 和 `AddToTargetMenu` 各取一次，各写一份类型（`UserRoomInfo`、`RoomListItem`）。
- `AddToTargetMenu` 的 `position` 属性没有调用方传，定位分支从未走到。

**改动**：
- `UserRoomInfo` 移进 `types/index.ts`；新文件 `web/ui/src/api/rooms.ts` 的 `fetchMyRooms()` 取“我加入的房间”，失败时抛出。两个组件都改用它。
- 菜单显示 `{memberCount} 人`。这个数是成员数，不是在线人数，所以不再写“在线”。
- 删掉 `position` 属性及其定位分支、`RoomListItem`。

**测试**（e2e）：“曲库页把本地曲目加进房间”的房间夹具 `memberCount: 2`，新增断言菜单里的房间显示“2 人”。

**验证**（本机 macOS）：
- 旧代码回放：新断言放到旧的 `AddToTargetMenu.tsx` 上失败（“房间应显示 2 人”）。
- 本批由我自查。
- `COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make check` 退出码 0，e2e 72/72。

## 批次 91：封面按文件内容判断类型，/static 只按位图类型返回，堵住 SVG 封面的存储型 XSS（2026-12-24）

**问题**（T-SEC-13，P0，批次 78–87 的独立审查发现，本批核实并复现）：
- 批次 82 让 `/static` 照原样返回 MinIO 里记下的 Content-Type（原来封面一律 `image/jpeg`）。
- 这个类型来自上传请求里客户端自填的 multipart 头。两个上传入口（`POST /api/upload` 的 `coverFile`、`POST /api/upload/cover`）只检查它是否以 `image/` 开头，不看内容。
- 后果：任何登录用户把 `<svg><script>…</script></svg>` 以 `image/svg+xml` 传成封面（文件名写 `x.png` 也行），把返回的 `/static/covers/<uuid>.png` 发给别人。对方打开链接，脚本在本站执行，能读走 `localStorage.authToken`。响应还带一年缓存、没有 `nosniff`。
- 批次 82 之前已在存储里的封面也是这样记的类型，单改上传一侧不够。

**改动**：
- 新文件 `server/cover_image.go`：
  - `coverImageExt`：封面允许的类型与扩展名（JPEG、PNG、GIF、WebP）。
  - `sniffCoverImage`：按前 512 字节用 `http.DetectContentType` 判断，然后把文件指针放回开头。
  - `newCoverObject(contentType)`：从 `track_handlers.go` 移来，扩展名改由判断出的类型决定，不再用客户端的文件名。
- 两个上传入口改用它们：不是这四种的回 400，存进 MinIO 的是判断出的类型。
- `/static`：
  - 新函数 `servedContentType`：存储的类型在 `coverImageExt` 里才照返回，其余一律 `application/octet-stream`。
  - 一律加 `X-Content-Type-Options: nosniff`。
  - 存储里已有的 SVG 因此不会再被渲染。批次 82 之前所有对象都按 `image/jpeg` 或 `application/octet-stream` 返回，所以这不比原来少显示什么。
- 前端：新文件 `web/ui/src/utils/upload.ts` 的 `COVER_IMAGE_ACCEPT`。`AlbumsView` 与 `UploadForm` 两个封面选择框的 `accept` 从 `image/*` 改为这四种，用户不会选到服务端不收的格式。
- 新增 `testminio.Put`，用来模拟存储里已有的对象。

**行为变化**：
- 封面不再收 SVG、BMP、AVIF、HEIC 等。只有 SVG 有安全问题，其余是 `http.DetectContentType` 不认（AVIF）或浏览器多半不显示（HEIC）。需要时在 `coverImageExt` 加一行，配一个按内容的判断。
- 存储里已有的 BMP 等封面改按 `application/octet-stream` 返回。按 Fetch 规范，`nosniff` 只约束脚本与样式，同源 `<img>` 按内容解码，应照常显示。这一点没有实测。

**测试**（`server/cover_upload_test.go`、`server/static_handler_test.go`）：
- `TestNonRasterCoverIsRejected`：SVG 自称 `image/svg+xml` 或 `image/png` 都回 400。
- `TestCoverTypeComesFromContent`：自称 `image/jpeg`、没有扩展名的 PNG 存成 `.png`，按 `image/png` 返回。
- `TestStaticNeverServesStoredSVGAsSVG`：存储里以 `image/svg+xml` 记下的对象按 `application/octet-stream` 返回，带 `nosniff`。
- `TestStaticCoverIsServedWithStoredImageType` 增加 `nosniff` 断言。原有用例的封面内容改为以 PNG 文件头开头。

**验证**（本机 macOS）：
- 用例实际连本机 MinIO 运行（`-v` 全部 PASS，没有 SKIP）。
- 旧代码回放：把 `track_handlers.go`、`static_handler.go` 换回 HEAD、去掉 `cover_image.go`，四条新断言全部失败：
  - SVG 上传回 200；
  - PNG 存成 `.jpg`；
  - 没有 `nosniff`；
  - 存储里的 SVG 按 `image/svg+xml` 返回。
- `COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make check` 退出码 0，e2e 72/72。

**审查的另两条**（都是低危，记为 T-WEB-54、T-WEB-55）：
- `role_update` 之后 `isOwner` 与 `myMember.role` 不一致；
- 心跳 e2e 失败时留下停住的连接。

## 批次 92：房主身份只有一个来源，转让房主后一起听与切歌权限立即跟上（2026-12-24）

**问题**（T-WEB-54，P3，批次 78–87 的独立审查发现，本批核实）：
- 前端判断“我是房主”有两个来源：
  - `RoomContext.isOwner` 按 `currentRoom.ownerId`，一起听（`useListenSync`）与 PlayerContext 用它；
  - 歌单与成员面板按 `myMember.role === 'owner'`。
- 转让房主时服务端（`TransferOwner`）在一个事务里改 `owner_id` 和两人的成员记录，然后只广播两条 `role_update {userId, role}`。前端按它改了 `myMember.role`（批次 84），但 `currentRoom.ownerId` 没有任何消息更新。后果：
  - 新房主在歌单看到房主操作，一起听却仍当他是听众，不发 `master_report`；
  - 原房主继续发，服务端按 `room.OwnerID` 丢弃，一起听的同步断开。
- 事务同时把原房主的 `can_control` 改为 false、新房主的改为 true，`role_update` 却不带这一项：原房主转让前若有切歌权限，页面上仍显示可以切歌，操作被服务端拒绝。
- 界面上的“转让房主”按钮已注释掉，直接发 WebSocket `transfer_owner` 或调 `POST /api/rooms/transfer` 时触发。

**改动**：
- 服务端：`broadcastRoleUpdate` 增加 `canControl`。`TransferOwner` 发出的两条分别是 `owner/true`、`member/false`，与仓库事务改的一致。只是新增字段，旧页面忽略它。
- 前端：
  - `isOwner = myMember?.role === 'owner'`。服务端判断切歌权限按的也是成员记录（`canControl` 看 `Role == owner || CanControl`），房主的成员记录自建房起就是 `owner`，离开房间不删成员记录，与 `owner_id` 由同一事务改。
  - `memberChange` 处理 `role_update` 时一并改 `canControl`。
  - `RoomMembers`、`RoomPlaylist` 改读 `isOwner`，不再各自比较 `role`。
- `testrepo.Rooms` 增加 `TransferOwner`，与 MySQL 实现一样改房主与两人的成员记录。

**测试**：
- `core/room/presence_test.go` `TestTransferOwnerAnnouncesRoleAndControl`：两人都收到 `2: owner/true`、`1: member/false`，转让后 `canControl` 按新的成员记录判断。
- e2e “房间里我的权限变了”改为按服务端顺序发两条带 `canControl` 的 `role_update`：
  - 先听房主的歌并被授权；
  - 成为房主后应上报 `master_report`、显示移除按钮；
  - 转出房主后不再显示移除按钮。

**验证**（本机 macOS）：
- 旧代码回放：
  - Go 用例放到旧的 `manager.go` 上失败（`role_update 应带 canControl，实际 {"role":"owner","userId":2}`）；
  - e2e 放到旧的 `RoomContext.tsx`、`RoomMembers.tsx`、`RoomPlaylist.tsx` 上失败（“成为房主后上报播放进度”超时）；
  - 只去掉前端的 `canControl` 补丁也失败（“转出房主后失去切歌权限”超时）。
- `COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make check` 退出码 0，e2e 72/72。

## 批次 93：e2e 运行器在每个用例之后收尾，失败的用例不再拖垮后面的用例（2026-12-24）

**问题**（T-WEB-55，P3，批次 78–87 的独立审查发现，本批核实）：
- 夹具服务端（房间 WebSocket）与 Chrome 在全部用例间共用，收尾原来靠各用例自己写：`page.close()`、心跳用例的 `closeSockets(isRoom, { abrupt: true })`。
- 用例一旦失败就走不到收尾。心跳用例被 `stallSockets` 停住的连接不会自己断开，失败的用例的页面也一直开着。
- 后面断言“进房后连着一条房间连接”的用例跟着失败，掩盖了真正失败的那一条。

**改动**：
- `harness.mjs`：
  - `launchChrome` 记下打开过的页面，新增 `closePages()`；
  - `Page.close()` 可重复调用（缓存第一次的结果），用例自己关过也不会出错。
- `run.mjs`：运行器在每个用例的 `finally` 里依次做三件事：
  1. 关掉它打开的全部页面；
  2. 以 `abrupt` 断开全部夹具连接；
  3. 等到 `openSockets()` 为空。
- 心跳用例末尾的手动收尾随之删掉。

**验证**（本机 macOS）：
- 注入回放：在心跳用例的 `stallSockets` 之后临时加一行 `throw` 跑全量。
  - 旧的运行器：4/72 失败。除了注入的那条，还有“断线期间房间被解散”“被同一账号的新连接替换”“在房间里登出”三条，都因为多出来的连接失败。
  - 新的运行器跑了两次：一次 1/72，只有注入的那条；另一次 2/72，多出“流地址探测一直没有响应”。
  - 这条多出来的失败与本改动无关：它单独跑 3 次都通过，另一次全量也通过。它按 15 秒探测超时计时，当时本机 1 分钟负载约 6。我判断是负载下的计时抖动，只记录，不处理。
- 临时注入已删掉，`grep -c 故意失败` 为 0。
- `COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make check` 退出码 0，e2e 72/72。

## 批次 94：房间页只渲染当前宽度的布局；e2e 默认按桌面端宽度运行（2026-12-24）

**问题**（T-WEB-51，P3，批次 79 之后的前端扫描发现，本批核实）：
- `RoomView` 的移动端与桌面端两棵组件树都挂载，只靠 `md:hidden` / `hidden md:flex` 藏起一棵。
- 移动端默认在“聊天”标签，所以任何宽度下都有两份 `RoomChat`：
  - 各取一次聊天记录（`/api/rooms/<id>/messages`）；
  - 各监听一份 `room-chat-message`。
- 同步状态、模式切换、离开按钮也写了两份。两份样式略有不同，模式按钮的 `title` 一份写状态（“听歌模式”），一份写动作（“切换到聊天模式”）。
- 测试保真度问题：
  - e2e 的无头 Chrome 默认视口只有 756px，低于 `md` 断点，页面上看得见的是移动端布局；
  - 房间相关的用例实际点的是 CSS 藏起来的桌面端歌单和移动端模式按钮。只渲染一棵之后，这类用例立刻失败，暴露了这个问题。

**改动**：
- 新文件 `web/ui/src/hooks/useMediaQuery.ts`：基于 `useSyncExternalStore` 与 `matchMedia`，窗口变化时更新。
- `RoomView` 按 `useMediaQuery('(min-width: 768px)')`（Tailwind 的 `md`）只渲染桌面端或移动端一棵，去掉四处 `md:` 显隐类。
- 同步状态、模式切换、离开按钮合成本文件里的 `RoomActions`，`compact` 是移动端样式：
  - `title` 统一写动作：“切换到聊天模式” / “切换到一起听模式”；
  - 按钮上的字照旧写当前模式。
- `e2e/harness.mjs`：Chrome 以 `--window-size=1280,900` 启动，页面默认按桌面端渲染。要测移动端的用例自己改宽度。
- `e2e/run.mjs`：6 处模式按钮选择器改为新的 `title`。

**测试**（e2e）：新增“房间页只渲染当前宽度的布局”：
- 1280px 与 390px 下各进一次房，都只取一次聊天记录，一条聊天消息在整页 `textContent` 里只出现一次（CSS 藏起的元素也算在内）；
- 桌面端窗口变窄到 390px 后换成移动端的标签页。

**验证**（本机 macOS）：
- 旧代码回放：新用例放到旧的 `RoomView.tsx` 上失败（“1280px：应只取一次聊天记录，实际 2 次”）。
- 全部房间用例（`E2E_ONLY=房间`）30/30 通过。
- `COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make check` 退出码 0，e2e 73/73。
- 没有截图比对两种布局的外观。按钮只合并了样式，类名逐项保留了原来的取值；唯一的差别是桌面端按钮组多了 `flex-shrink-0`。

## 批次 95：删掉只有一个实现的 core/plugin，MusicAgent 直接接收搜索函数（2026-12-24）

**问题**（T-DEAD-05，P3，批次 79 之后的后端扫描发现，本批核实）：
- `core/plugin` 有两个文件，共 30 行：
  - 接口 `MusicPlugin`，只有一个方法 `Search`；
  - 唯一实现 `NeteasePlugin.Search`，只是转调 `netease.Client.SearchSongCards`。
- 唯一使用方是 `MusicAgent.SearchMusic`。房间的 `/netease` 搜索直接调用同一个函数。
- 为这个包，archtest 的分层表与 ADR 0002 各多两条同层例外（`core/plugin -> core/netease`、`core/agent -> core/plugin`）。
- 按删除测试：删掉它，复杂度不会转移到别处，调用方只是少绕一层。

**改动**：
- `NewMusicAgent(config, searchSong func(query string, limit int) ([]model.SongCard, error))`。服务端（`server/server.go`）传 `neteaseClient.SearchSongCards`。
- 删掉 `SearchMusic` 里“插件未初始化”的 nil 检查：唯一的生产调用方与测试都传了函数。
- 测试替身 `recordingPlugin` 改名为 `recordingSearch`，传它的 `Search` 方法值。
- 删除 `core/plugin/`。同时删掉 archtest 分层表里的 `core/plugin` 与两条同层例外，以及 ADR 0002 里对应的两条。
- `architecture.md` 去掉 `plugin/` 一节。`FIRST_PRINCIPLES.md` 的“更多音源”改为：有第二个音源时，再在使用方定义接口。

**验证**（本机 macOS）：
- 行为不变的重构，没有新增用例：现有聊天用例（`server/chat_handler_test.go`）断言 AI 回复里的关键词经这个函数搜到歌，照常通过。
- `COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make check` 退出码 0（第一次因 archtest 的 map 对齐没有 gofmt 失败，gofmt 后通过），e2e 73/73。

## 批次 96：server 包的 JSON 响应全部经 writeJSON 写出，并由 AST 检查守住（2026-12-24）

**问题**（T-API-02，P3，批次 79 之后的后端扫描发现，本批核实）：
- `server/respond.go` 的 `writeJSON` 注释写着“server 包写 JSON 响应的唯一方式”，但 album、chat、playlist、room、track、user 六个 handler 文件里还有 35 处直接 `json.NewEncoder(w).Encode(...)`：
  - 32 处忽略编码错误；
  - 8 处只写 `w.WriteHeader` 不设 Content-Type（离开房间、切换模式、转让房主、授权、解散房间、清空聊天记录、上传曲目、删除曲目），响应按 `text/plain` 发出；
  - `user_handler` 3 处另设 `Access-Control-Allow-Origin: *`，路由的 CORS 中间件已经设过。

**改动**：
- 35 处全部换成 `writeJSON(w, 状态码, 内容)`。状态码沿用原来的 `WriteHeader`，没有写的按 200。同时删掉它们前面的 Content-Type 与 CORS 设置。
- 用脚本按括号配对改写，逐处核对了 diff：响应内容与状态码不变，只多了 Content-Type，编码失败改为记日志。
- 新增 `TestServerWritesJSONOnlyThroughWriteJSON`（`internal/archtest`）：server 包在 `respond.go` 之外不许引用 `json.NewEncoder`。

**验证**（本机 macOS）：
- 把旧的 `chat_handler.go` 放回，检查报出 3 处（91、113、131 行）后失败；换回新文件后通过。
- `COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make check` 退出码 0，e2e 73/73。

## 批次 97：上传的音频在回应前交给流处理器，不再整份复制进内存；表单解析去掉竞速（2026-12-24）

**问题**（T-REL-21，P3，批次 79 之后的后端扫描发现，本批核实）：
- `UploadTrackHandler` 在 goroutine 里调用 `r.ParseMultipartForm`，用 `select` 与 5 分钟的 `parseCtx` 赛跑：
  - 服务端 `ReadTimeout` 也是 300 秒，而且更早开始计时，超时总是先以 i/o timeout 从解析返回；
  - 客户端断开时 `parseCtx` 先结束，handler 返回，goroutine 却还在读请求体（net/http 不允许 handler 返回后再用 Request）。
- `ParseMultipartForm` 的内存上限设成 `MaxFileSize`（100 MB），注释写着“设置较大的内存限制来处理大文件”，其实是让整个文件留在内存。回应后又整份复制进 `bytes.Buffer`，再起 goroutine 调用 `startTrackStream`，后者再写一次临时文件。单个上传最多同时占约 200 MB 内存，5 个并发约 1 GB。
- 先回 201 再处理：临时文件写不进去之类的失败，客户端早已收到“上传成功”。
- `UploadTracksToAlbumHandler` 是同一套“复制进缓冲区 + goroutine + 写状态”的另一份拷贝，还算出一个 `fileExt` 不用。
- `UploadConfig.UploadTimeout` 只给那段赛跑用。

**改动**：
- 直接 `r.ParseMultipartForm(uploadFormMemory)`。新常量 `uploadFormMemory = 32 << 20`，专辑上传原来就是这个值，两处共用；文件超出的部分由 net/http 写进临时文件。
- 原来的三类错误判断（网络、过大、其他）保留。删除 `UploadTimeout`。
- `startTrackStream` 一并按结果把曲目状态写成 `completed` / `failed`。原来的逻辑移进 `streamTrack`，两个上传入口不再各写一份状态。
- 两个入口都在回应之前同步调用它：写临时文件是本机拷贝，转码仍在流处理器的后台进行。
  - 曲库上传失败时回 500。
  - 专辑上传里处理失败的那首不加进专辑。原来是加进去、状态为 failed、放不出来。
- 删除 `bytes.Buffer` 二次缓冲、两个 goroutine 与专辑上传里没用的 `fileExt`。
- 状态的含义（交给流处理器即写 `completed`，并不等转码完成）没有变，仍归 T-REL-08。

**测试**（`server/track_stream_test.go`）：
- `TestUploadedTrackIsHandedToStreamBeforeResponse`：经 `UploadTrackHandler` 上传，回 201 时播放列表地址与 `completed` 状态都已写好。
- `TestUploadReportsAudioProcessingFailure`：临时目录不存在时回 500，曲目记为 `failed`。
- `TestUploadedTrackStreamIsAddressedByTrackID` 增加状态断言。测试替身 `recordingTrackRepo` 增加 `CreateTrack` 与 `UpdateTrackStatus`。

**验证**（本机 macOS）：
- 旧代码回放：三条用例放到旧的 `track_handlers.go`、`album_handler.go` 上都失败：
  - 状态为空；
  - 回应时地址与状态都没写；
  - 处理失败仍回 201。
- `COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make check` 退出码 0（含 `go test -race`），e2e 73/73。

## 批次 98：删掉五个没人读的配置字段，archtest 检查 Config 的每个字段都有人读（2026-12-24）

**问题**（T-DEAD-06 的一部分，P3，批次 79 之后的后端扫描发现，本批核实）：
- `config.Config` 有五个字段只在 `config.Load` 里赋值，没有任何代码读取：
  - `AudioBitrate`、`HLSSegmentTime`：码率与分片时长其实是常量 `hlsAudioBitrate = "192k"`、`hlsSegmentSeconds = 4`；
  - `SourceAudioDir`；
  - `MinioAPI`、`MinioPath`。
- `.env.example` 还写着 `HLS_SEGMENT_TIME=10`，部署时照着设置了也不起作用。
- `TestExportedDeclarationsAreReferenced` 不检查结构体字段，所以这类字段一直没被发现。

**改动**：
- 删掉这五个字段和对应的环境变量读取。从 `.env.example` 删掉 `AUDIO_BITRATE`、`HLS_SEGMENT_TIME` 两行。原来就没有代码读它们，所以行为不变。
- 新增 `TestConfigFieldsAreRead`（`internal/archtest/references_test.go`）：
  - `config.Config` 的每个字段都要在生产代码里以 `x.Field` 被读取，`Load` 里的复合字面量赋值不算；
  - 实现上 `typeCheckModule` 多收集 `types.Info.Selections`，只数字段选择。

**未做**（记在 T-DEAD-06）：`UploadDir` 等三个上传目录与 `/uploads/` 文件服务。它们有人读（`server.go` 建目录、挂文件服务），但自从上传改走 MinIO 就没有人写。删之前要查库，确认没有曲目或专辑的路径以 `/uploads/` 开头。本机没有 MySQL（T-TOOL-06）。

**验证**（本机 macOS）：
- 新检查放到删除之前的代码上，恰好报出这五个字段；删除后通过。
- `COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make check` 退出码 0，e2e 73/73。

## 批次 99：主题只有一份定义（utils/theme.ts），保存的主题按类名套用当前颜色（2026-12-24）

**问题**（T-WEB-53 的一部分，P3，批次 79 之后的前端扫描发现，本批核实）：
- 主题初始化写了两份：
  - `main.tsx` 在启动时读 `localStorage.selectedTheme`，照存下的 `colors` 写 CSS 变量；没存时只加 `theme-minimal` 类；
  - `SettingsView` 有自己的 `initializeTheme`，进设置页时再套用一次并写回存储。
- 颜色有三个来源：
  - `SettingsView` 的 `themes`；
  - 存储里的旧颜色。改了定义也一直沿用旧颜色，因为启动时照存下的 `colors` 写；
  - `index.css` 的三段主题变量，三段都不起作用或只起一部分作用：
    - `.theme-cyber` 与类名 `theme-cyberpunk` 对不上，从未生效；
    - `.theme-dark`、`.theme-retro` 被行内变量盖住，只剩 `--cyber-red` 一项起作用，`themes` 里没有这一项；
    - `.theme-dark` 写的颜色与 `themes` 也不一样（`#0D1117` 对 `#1A1A1A`）。

**改动**：
- 新文件 `web/ui/src/utils/theme.ts`，主题的唯一定义：
  - `themes`：每个主题加上 `cyber-red`，取原来实际生效的值（极简与赛博朋克 `#EF4444`、暗夜 `#F85149`、复古 `#DC143C`）；
  - `storedTheme()`：只认存储里的 `className`，颜色取当前定义；读不出或不认识时用极简主义；
  - `applyTheme(theme)`、`selectTheme(theme)`（套用并保存）。
- 存储形状不变，仍是整个主题对象：旧版页面启动时读 `className` 与 `colors`，换成别的形状会让旧标签页出错。
- `main.tsx`：`applyTheme(storedTheme())`。
- `SettingsView`：用 `storedTheme` 作初始值，换主题时调 `selectTheme`。进设置页不再写回存储。
- `index.css`：删掉 `.theme-cyber`、`.theme-dark`、`.theme-retro` 三段，只留 `:root` 上的默认值（与极简主义相同）。
- 设置页每个主题卡片的色块多一个红色（`cyber-red` 进了 `colors`）。

**测试**（e2e）：新增“主题”用例：
- 存储里是旧版保存的暗夜模式（颜色已过时）：套用 `theme-dark`，`--cyber-bg` 为当前定义的 `#1A1A1A`，`--cyber-red` 为 `#F85149`；
- 在设置页点“复古风格”：类名换成 `theme-retro`，存储里是带 `className` 与 `colors` 的对象；
- 没存过主题时套用极简主义，背景 `#FFFFFF`。

**验证**（本机 macOS）：
- 旧代码回放：用例放到旧的 `main.tsx`、`SettingsView.tsx`、`index.css` 上失败（“暗夜模式的背景应为当前定义的 #1A1A1A，实际 #123456”）。
- `COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make check` 退出码 0，e2e 74/74。

## 批次 100：公告接口只有一个 request()，失败时显示服务端给的原因（2026-12-24）

**问题**（T-WEB-53 的一部分，P3，批次 79 之后的前端扫描发现，本批核实）：
- `web/ui/src/api/announcement.ts` 的七个函数各写一遍 `fetch`：
  - 六个在 `!response.ok` 时抛 `HTTP 403: Forbidden` 这样的错误，不读响应体；
  - `updateAnnouncement` 另有一套，捕获错误后包成 `{success: false, message}` 返回。
- 服务端（`server/announcement_handler.go`）失败时回的是 `{success: false, message: "需要管理员权限"}` 之类，公告管理页只能显示状态码。
- `getUnreadAnnouncements` 在前端没有调用方。

**改动**：
- 一个 `request<T>(path, method, body?)`：先解析 JSON；状态码不是 2xx 或解析不出时，抛出服务端的 `message`，没有 `message` 时抛“公告接口请求失败：HTTP <码>”。各个接口都改成一行调用。
- `updateAnnouncement` 改为与其余接口一样抛出错误。调用方原来就是把 `success: false` 转成 `throw`，页面上的表现不变。
- 删掉前端的 `getUnreadAnnouncements`。服务端的 `/api/announcements/unread` 保留，可能有外部调用方，与 T-DEAD-04 一起确认。
- 去掉 `credentials: 'include'` 和不带请求体时的 `Content-Type`：同源请求默认带 cookie，令牌由拦截器加。

**测试**（e2e）：新增“公告管理页”用例：接口回 403 `{success: false, message: "需要管理员权限"}` 时，页面显示“需要管理员权限”，不只显示状态码。

**验证**（本机 macOS）：
- 旧代码回放：用例放到旧的 `announcement.ts` 上失败（等不到“需要管理员权限”）。
- `COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make check` 退出码 0，e2e 75/75。

## 批次 101：带透明度的主题色类生成样式，源码里的 Tailwind 类必须在产物 CSS 里有规则（2026-12-24）

**问题**（T-WEB-53 的一部分，P3。扫描估计约 30 处，本批按构建产物核实，实际多得多）：
- `tailwind.config.js` 把 cyber 主题色定义成 `'var(--cyber-x)'`。Tailwind 3 不能给这种颜色加透明度，`border-cyber-secondary/20`、`bg-cyber-bg-darker/50`、`text-cyber-secondary/70` 这类写法一律不生成样式，也不报错（Context7 的 Tailwind v3 文档：CSS 变量颜色要写成色值通道或带 `<alpha-value>`，透明度修饰才可用）。
- 另有几种从未定义的类：
  - `text-cyber-muted` / `placeholder-cyber-muted`：二十多处；
  - `shadow-glow`：Navbar 8 处；
  - `text-shadow-lg`：Tailwind 3 没有；
  - `scrollbar-*`：没装插件；
  - `from-white/8`：透明度档位里没有 8。
- 按 TypeScript AST 统计，旧配置下共 375 处类没有效果，房间、聊天、个人资料、Bot 各页都有。深色主题下最明显：输入框是浏览器默认的白底，边框也是白色。

**改动**：
- `tailwind.config.js`：主题色改为 `color-mix(in srgb, var(--cyber-x) calc(<alpha-value> * 100%), transparent)`。Tailwind 把 `<alpha-value>` 换成透明度，不带透明度时为 1，与原来的颜色相同。
  - CSS 变量仍是十六进制，`utils/theme.ts`、`index.css` 都不用改。
  - 浏览器要求 Chrome 111、Safari 16.2、Firefox 113 起。
  - 实测 Tailwind 3.4 生成 `.border-cyber-secondary\/20 { border-color: color-mix(... calc(0.2 * 100%), transparent) }`。
- 新增别名 `cyber-muted`，取次要文字色 `cyber-secondary`，与已有的 `cyber-accent` 别名同一做法。
- 没有任何定义说明应该长什么样的，直接删掉，外观与原来相同：
  - `shadow-glow` 8 处；
  - `text-shadow-lg` 1 处；
  - `scrollbar-*` 共 5 个类（`index.css` 已有全局滚动条样式）。
- `from-white/8` 改为 `from-white/[0.08]`。
- 新增 `web/ui/scripts/check-tailwind-classes.mjs`，由 `make web-check` 在 `yarn build` 之后运行（CI 的 `ci.yml` 与 `frontend-deploy.yml` 都跑 `make web-check`）：
  - 取 `.ts/.tsx` 里全部字符串字面量（含模板字符串各段），只看以颜色、阴影等工具类前缀开头的词；
  - 产物 CSS 里没有对应选择器就报错；
  - 布局类（`flex`、`p-4`…）不检查。

**外观变化，请确认**：改动前后的截图（极简与暗夜两种主题，登录、房间入口、曲库、个人资料四页）放在 `~/bt1qfm-review/2026-12-24-tailwind-opacity/`。
- 极简主题：次要文字变灰，按钮与输入框有了浅底色。
- 暗夜主题：输入框从白底白边变成深色底、淡边框。
- 这些都是源码里早已写好的样式，所以直接实施了。不想要时回退 `tailwind.config.js` 一个文件即可。

**验证**（本机 macOS）：
- 新检查放到旧配置的构建产物上报出 375 处；新配置下为 0。
- `COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make check` 退出码 0，e2e 75/75。

## 批次 102：上传失败不留下放不了的曲目，专辑全部失败如实回 500，封面类型前后端一致（2026-12-24）

**问题**（批次 90–97 独立审查的 3 条低风险发现，均已复现）：
- 专辑上传的文件一首都没处理成时，仍回 200 和 `{"count":0,"message":"Tracks uploaded successfully"}`，前端提示上传成功。
- 单曲上传处理失败回 500 后，数据库里留下一行 `status = failed` 的曲目。`GetAllTracksByUserID` 只按 `state` 过滤，曲库里多出一首放不了的歌；专辑上传失败的曲目同样留在曲库。
- 上传表单的封面检查是 `file.type.startsWith('image/')`，比服务端（批次 91，只收 JPEG/PNG/GIF/WebP）宽：选了 SVG 要等整首歌上传完才被拒。专辑页的封面选择框只靠 `accept`，没有检查。

**改动**：
- `startTrackStream` 失败时，写完 `failed` 状态再把曲目软删除（`UpdateTrackState(trackID, model.TrackDeleted)`，与用户删除曲目同一条路径）。`failed` 状态照旧写，日志与排查仍看得到。
- `UploadTracksToAlbumHandler`：一首都没处理成时回 500，不调用 `AddTracksToAlbum`；部分成功时照旧回 200，响应多一个 `failed` 字段（前端不读，不影响现有调用方）。
- `utils/upload.ts`：`COVER_IMAGE_TYPES` 是唯一的类型表，`COVER_IMAGE_ACCEPT`、`isCoverImage`、`COVER_IMAGE_HINT` 都由它而来；上传表单与专辑页都用 `isCoverImage`，选错当场提示。

**测试**（`server/track_stream_test.go`、`web/ui/e2e/run.mjs`）：
- `TestUploadReportsAudioProcessingFailure` 增加断言：失败的曲目已软删除。
- 新增 `TestAlbumUploadFailsWhenNoTrackCouldBeProcessed`：两首都处理失败（临时目录不存在）时回 500，两首都软删除、不加进专辑。
- 新增 e2e“上传表单：封面只收服务端接受的 JPEG、PNG、GIF、WebP…”：选 SVG 当场提示、不选上；选 PNG 正常选上。

**验证**（本机 macOS）：
- 换回旧代码复跑：两条 Go 测试都失败，旧的专辑上传回 `200 {"count":0,...}`；旧的上传表单选 SVG 不提示，e2e 失败。
- `COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make check` 退出码 0，e2e 76/76。

## 批次 103：e2e 用例之后的收尾出错记为该用例失败，不再中断整轮（2026-12-24）

**问题**（批次 90–97 独立审查）：批次 93 把收尾放进运行器的 `finally`：关页面、断开夹具连接、等断净。但收尾本身抛错时，异常逃出循环。后面的用例全都不跑，也不打印汇总，只留下一段 Node 的未捕获异常。`closePages` 用 `Promise.all`，一个页面关不掉，其余页面的结果也不等了。

**改动**：
- `harness.mjs` `closePages`：改用 `Promise.allSettled`，照常清空页面集合（关不掉的页面不留到下一个用例再关一次），关不掉的汇总成一个错误抛出。
- `run.mjs`：收尾提成 `resetAfterTest`，关页面失败时照样断开夹具连接。每个用例的错误收进一个列表：用例本身的错误与收尾的错误（前缀“用例之后的收尾失败”）一起打印，记为这个用例失败，照常跑下一个。

**验证**（本机 macOS）：
- 注入一条临时用例：它自己销毁页面的浏览器上下文，收尾时就关不掉。与“公告管理页”用例一起跑：
  - 旧运行器：抛出 `Target.disposeBrowserContext: Failed to find context` 后退出，第二条用例没跑，没有汇总；
  - 新运行器：注入的用例记为失败，原因是“用例之后的收尾失败：1 个页面关不掉…”，第二条照常通过，汇总为 `1/2 个测试失败`。
- 临时用例已删除。`COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make check` 退出码 0，e2e 76/76。

## 批次 104：删掉 index.css 里没人用的样式，检查脚本加反向检查（2026-12-24）

**问题**（T-WEB-53 剩下的部分）：
- `web/ui/src/index.css` 共 309 行，其中 20 个类在源码里没有任何地方用到：`cyber-button`、`cyber-button-secondary`、`cyber-card`、`cyber-input`、`cyber-tag`、`tooltip`、`tooltip-text`、`loading-spinner`、`neon-text`、`neon-border`、`glass-effect`、`hover-glow`、`gradient-bg`、`mobile-menu`、`no-scroll`、`bot-view-container`、`messages-container`、`toast-item`、`animate-fadeIn`、`accent-cyber-primary`。
- 整段 `.theme-minimal .xxx` 覆盖只针对这些类，同样不生效。
- 另有完全重复的规则：`* { transition }` 写了两遍，`.animate-pulse` 与 `@keyframes pulse` 跟 Tailwind 自带的一字不差。
- `MusicLibraryView` 挂载时往 `<head>` 注入一段 `.toast-container` 样式，这个类没有任何地方用到。
- 读样式时分不清哪些还在生效，比如以为改 `.theme-minimal .cyber-button` 能改极简主题的按钮。

**改动**：
- `index.css` 从 309 行减到 105 行，只留下：主题变量、`body`、滚动条、`border-cyber-primary` 覆盖、`animate-fade-in`、`nav`、`messages-scroll-area`。
- `border-cyber-primary` 覆盖照旧保留，补注释说明它不跟随主题；是否改为跟随主题记为 T-WEB-D1 待确认。去掉其中多余的 `--tw-border-opacity: 1`，Tailwind 自己的同名规则已经设置。
- 删掉 `MusicLibraryView` 注入样式的 `useEffect`。
- `scripts/check-tailwind-classes.mjs` 加反向检查：`src/index.css` 选择器里的类，必须在源码的字符串字面量里出现（去掉 `hover:` 等变体）。

**验证**（本机 macOS）：
- 用 Tailwind CLI 分别编译新旧 `index.css`，逐条比较生成的规则。旧的独有：上面 20 个类与 `.theme-minimal` 覆盖的规则，以及 `@keyframes fadeIn/fadeOut`、重复的 `* { transition }`、`.animate-pulse`、`@keyframes pulse`、`@keyframes spin`。重复的这几条，新的里由 Tailwind 生成的同名规则仍在。新的独有：只有去掉 `--tw-border-opacity` 后的 `border-cyber-primary` 覆盖。源码用到的类，生效的样式不变。
- 把旧的 `index.css` 放进源码副本跑新检查，正好报出这 20 个类；新的报 0 个。

- `COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make check` 退出码 0，e2e 76/76。

## 批次 105：仓库层有了真实 MySQL 测试；删掉的歌不再出现在专辑与播放列表；新建的库能上传（2026-12-24）

**问题**：
- T-TOOL-06：仓库层的 SQL 从没在真实 MySQL 上跑过。T-REL-19、T-REL-15、T-PERF-10 都卡在这里。
- T-REL-19：删除曲目只置 `state = 0`。`GetAlbumTracks` 不过滤，删掉的歌仍出现在专辑页。`GetTrackByID` 也不过滤：加进播放列表时调用方得自己再查 `state`，`GET /api/playlist` 仍补全它的详情。歌还留在主人的个人播放列表里，照样能点开播放：前端按 `trackId` 推出流地址，流接口不查数据库。
- T-REL-15：在真实 MySQL 8.0.46（默认 `STRICT_TRANS_TABLES`）上证实，用服务自己的 `db.InitDB` 新建的库，每次上传都报 `Error 1364 (HY000): Field 'file_path' doesn't have a default value`。
  - 原因：建表语句里 `file_path` 是 `NOT NULL` 且与 `user_id` 联合唯一。
  - 而 2025-06 的 d1ce292（“移除track的file_path字段，为后续优化音频播放准备”）起，INSERT 就不再写这一列。
  - 上传处理仍为它算出 `/static/audio/<安全文件名>`，写进不落库的 `Track.FilePath`；`minioTrackPath` 只用来打日志。原始音频实际不落盘，只留 HLS。

**改动**：
- 新增 `internal/testmysql`：`Use(t)` 读 `TEST_MYSQL_DSN`（不带库名），为每个测试新建 `bt1qfm_test_<随机>` 库，用 `db.InitDB` 建表（与服务启动同一份语句），让 `db.DB` 指向它；结束后删库、恢复。没有 DSN 按 `testenv.SkipUnlessCI` 处理。本机不自动起 mysqld。ADR 0001 第 4 条补上 MySQL。
- CI 的 go 任务加 `mysql:8.0` 服务容器和 `TEST_MYSQL_DSN`。健康检查走 TCP：在 mac-air 上看镜像日志，初始化期间的临时服务器是 `port: 0`，正式服务器才是 `port: 3306`。
- `GetTrackByID`、`GetAlbumTracks` 只取 `state = model.TrackActive`，删掉的与不存在的一样。`GetAllTracksByUserID` 原来写死的 `state = 1` 也改为同一个常量参数。`AddToPlaylistHandler` 里调用方自己再查 `state` 的判断删掉。
- `DeleteTrackHandler` 软删除后，从主人的个人播放列表里拿掉这首（`model.LocalStream(id)`，同 ID 的网易云歌曲不受影响）。只有主人能把自己的曲目加进播放列表（T-SEC-12），所以只需处理主人的。不在播放列表里是常态，不记日志；为此给 `cache` 加了 `ErrNotInPlaylist`，删除与移动共用。房间歌单里的同一首不动，记为 T-REL-24。
- `createTracksTable` 去掉 `file_path` 与 `uq_user_filepath`。`CREATE TABLE IF NOT EXISTS` 不改已有的表，生产库与数据都不动。同时删掉只为算这个路径的 `generateSafeFilenamePrefix`、两个正则、五个变量和 `model.Track.FilePath`。
- 真实 MySQL 测试顺带发现：`CreateAlbum` 写零值发行时间会被 `NO_ZERO_DATE` 拒绝（`Error 1292`）。前端总是带上发行时间，只影响其他调用方，记为 T-REL-23。

**测试**：
- `repository/track_state_test.go`（真实 MySQL）：
  - `TestDeletedTrackIsNotReturned`：删掉的曲目按 ID 取不到，也不在专辑与曲库里；没删的照常。
  - `TestCreateTrackOnFreshSchema`：新建的库上，同一用户能建两首同名的歌。
- `server/track_delete_test.go`（真实 Redis）：`TestDeletedTrackLeavesOwnersPlaylist`。删掉播放列表里的曲目后，列表只剩同 ID 的网易云歌曲；删掉不在列表里的曲目照常回 200。
- `TestAddToPlaylistAcceptsOnlyOwnActiveTracks` 去掉“已删除”一例，这一点改由仓库层的测试守着。

**验证**：
- MySQL 测试在 mac-air 上跑（本机 Homebrew 的 mysqld 起不来）：
  - 环境：在 mac-air 上启动 colima，用 `docker.m.daocloud.io/library/mysql:8.0` 镜像跑 8.0.46。colima 配置的镜像源 `45.45.218.75:51000` 拒绝连接，所以换了镜像源。
  - 命令：`TEST_MYSQL_DSN="root:test@tcp(127.0.0.1:3306)/" go test -count=1 -run 'TestDeletedTrackIsNotReturned|TestCreateTrackOnFreshSchema' -v ./repository/`。两条都通过，退出码 0。
  - 同一 DSN 下 `go test -count=1 ./...` 退出码 0。mac-air 没有 Xcode CLT，不能加 `-race`。
- 换回旧代码复跑：
  - 只换回旧建表语句：两条都报 `Error 1364`；
  - 只换回旧的两条查询：删掉的曲目按 ID 仍取得到；
  - 只换回旧的专辑查询：专辑里仍是两首；
  - 本机去掉删除时移出播放列表的那一步：播放列表里仍有这首。

- 本机 `COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make check` 退出码 0（MySQL 测试在本机按规则跳过），e2e 76/76。

## 批次 106：房间详情只读在线成员的记录（2026-12-24）

**问题**（T-PERF-10）：`onlineMembers` 以 hub 里的连接为准列出在线成员，却先用 `ListMembers` 读出房间里所有没离开的成员记录，再在内存里挑出在线的几个。成员记录从不删除（T-SEC-D2），来过一次的人都会被读出来。进房与每次重连都要请求一次 `GET /api/rooms/{id}`。

**改动**：
- `RoomRepository.ListMembers(ctx, roomID, userIDs)`：加上 `user_id IN ?`，只取在线用户的记录。`onlineMembers` 传入此刻连接着的用户；没有连接时仍不查库。`internal/testrepo.Rooms` 同步按名单筛选。
- 房间表的模型列表收进 `db.MigrateRoomTables()`，服务启动与 `internal/testmysql` 共用。`AutoMigrateModels` 只有这一个调用方，删掉。
- `ConnectGormDB` 拆出 `OpenGormDB(dialector)`。服务按配置拼 DSN；`testmysql.Use` 在测试库已有的连接上打开 GORM（`mysql.New(mysql.Config{Conn: conn})`，按 GORM 文档的写法），连接配置只有一份。`Use` 现在同时建房间表，测试期间 `db.GormDB` 也指向测试库。

**测试**：`repository/room_members_test.go` 的 `TestListMembersReturnsOnlyRequestedUsers`（真实 MySQL）。房间里有 1、2、3 号成员，以及已离开的 4 号；按 `[1, 3, 4]` 查询，只返回 1 和 3。

**验证**：
- mac-air 的 MySQL 8.0.46 上，`TEST_MYSQL_DSN="root:test@tcp(127.0.0.1:3306)/" go test -count=1 -v ./repository/`：三条真实 MySQL 测试都通过，退出码 0。
- 在远端副本里把查询换回旧的（不按用户筛选）：返回 `[1 2 3]`，测试失败。

- 本机 `COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make check` 退出码 0，e2e 76/76。

## 批次 107：不带发行时间也能创建专辑（2026-12-24）

**问题**（T-REL-23，批次 105 的真实 MySQL 测试发现）：`POST /api/albums` 不带 `releaseTime` 时写入零值时间。MySQL 8 默认的 `NO_ZERO_DATE` 拒绝 `'0000-00-00'`，回 500。前端总是带上发行时间（默认今天），只影响其他调用方。

**改动**：`CreateAlbumHandler` 在没带发行时间时取当前时间，与专辑页的默认值一致。列可为 NULL，但读取时扫进 `time.Time`，所以不写 NULL。

**测试**：`server/album_create_test.go` 的 `TestCreateAlbumWithoutReleaseTime`，经真实专辑仓库与 MySQL 创建专辑，不带发行时间：回 201，读回的发行时间是今天。

**验证**（mac-air，MySQL 8.0.46）：
- 新代码：`TEST_MYSQL_DSN="root:test@tcp(127.0.0.1:3306)/" go test -count=1 -run TestCreateAlbum -v ./server/` 通过。
- 去掉缺省值复跑：回 `500 Failed to create album`，测试失败。
- 第一次复跑无效：在 mac-air 上调用 python3 改文件，但 mac-air 没有 Xcode CLT，`/usr/bin/python3` 只是占位程序，没有执行，反而弹出了安装开发者工具的对话框。改为在本机生成修改后的文件，经 ssh 写过去，再复跑。

- 本机 `COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make check` 退出码 0，e2e 76/76。

## 记录：新建的库缺四张表（T-DB-04，待确认，未改代码）（2026-12-24）

- 统计仓库层 SQL 用到的表：`announcements`、`user_announcement_reads`、`chat_sessions`、`chat_messages` 四张表在 `InitDB`、GORM 迁移、`db/migrations` 里都没有建表语句。用 `git log --all -S'TABLE IF NOT EXISTS <表名>'` 查，历史上也从没有过。
- 在 mac-air 的 MySQL 8.0.46 上用一条临时测试确认（只放在远端副本，跑完即删，未提交）：按仓库新建的库，`GetAnnouncements` 报 `Error 1146 (42S02): Table '….announcements' doesn't exist`，`GetOrCreateSession` 报 `….chat_sessions' doesn't exist`。
- 表结构只能以生产库为准，记为 T-DB-04，写明了要在生产库执行的 `SHOW CREATE TABLE` 语句。

## 批次 108：“全部加入播放列表”一次写完，取曲目失败不再清空播放列表（2026-12-24）

**问题**（T-PERF-09）：`POST /api/playlist/all` 先清空播放列表，再逐首调用 `AddTrackToPlaylist`。
- 每次加歌都读出整个列表来算位置：N 首要 N 次往返、约 N²/2 次 JSON 解析。期间读播放列表会看到加了一半的列表。
- 先清空再取曲目：取曲目失败时，用户原来的播放列表已经没了，只剩空列表。

这一项原来记为“等 T-DB-03 定下过期时间”。实际上原来逐首加入后，列表的过期时间是 24 小时（每次加歌都重设），整体替换时照样设 24 小时，行为不变，不必等。

**改动**：
- `cache.ReplacePlaylist(ctx, userID, items)`：经 `playlistStore.update` 一个事务替换整个列表，过期时间在同一事务里设置。`personalPlaylistTTL`（24 小时）由它与 `AddTrackToPlaylist` 共用，原来是写死的 `24*time.Hour`。
- `AddAllTracksToPlaylistHandler`：先取曲目，再一次替换。替换失败回 500，不再“跳过失败的曲目”、返回部分成功的数量。响应形状不变（`message`、`count`）。

**测试**：`server/playlist_all_test.go` 的 `TestAddAllTracksReplacesPlaylistAtOnce`（真实 Redis）：
- 取曲目失败时回 500，原来的播放列表不动；
- 成功时列表按曲库顺序换成全部曲目，TTL 在 23 到 24 小时之间。

**验证**（本机）：
- `GOTOOLCHAIN=local go test -count=1 -race -run TestAddAllTracksReplacesPlaylistAtOnce -v ./server` 通过。
- 换回旧的 handler 复跑：取曲目失败后播放列表为 `[]`，测试失败。

- `COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make check` 退出码 0，e2e 76/76。

## 批次 109：HTTP 方法只在路由上限定，删掉处理函数里走不到的 405 分支（2026-12-24）

**问题**：`server` 有 9 个处理函数开头自己比较 `r.Method`、回 405，各写一套错误文案。而这 9 个路由都已用 `.Methods(...)` 限定了同一个方法：50 个路由里，除两个 WebSocket 外全部带 `.Methods`。用一条临时测试确认（跑完即删）：
- 有兜底的 `PathPrefix("/")` 时（与 `server.go` 一样），`GET /api/playlist/all` 落到兜底路由，处理函数没被调用；
- 没有兜底路由时，mux 回 405。

两种情况处理函数都收不到方法不对的请求，这些分支走不到，却让人以为方法是在处理函数里把关的。

**改动**：
- 删掉这 9 处判断。`/api/playlist` 按方法分派的 `switch r.Method` 不动。
- archtest 新增 `TestServerRoutesDeclareMethods`：
  - `server` 里每个 `HandleFunc`/`Handle` 都要接 `.Methods(...)`（`/ws/` 除外）；
  - 处理函数里不许出现 `r.Method != …`。

**验证**：
- 新规则放到旧代码上，正好报出这 9 处。
- 临时去掉 `/api/playlist/all` 的 `.Methods`，规则报出“route without .Methods”；已恢复。

**另记**：方法不对的 API 请求落到兜底的静态文件服务，而不是回 405。这是改动前就有的行为，本批不改。

- `COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make check` 退出码 0，e2e 76/76。

## 批次 110：仓库层不打日志、错误带上下文；专辑上传一个文件失败不再中断整批（2026-12-24）

**问题**：
- `album_repository.go` 的每个方法进出都打日志（82 行 logger 调用），出错时仓库记一条、处理函数再记一条，返回的是不带上下文的原始错误。其余仓库都不打日志。`track_repository.go` 另有 5 条成功日志，与处理函数的日志重复。
- `GetAlbumsByUserID`、`GetAlbumTracks` 不查 `rows.Err()`：遍历中途出错时，把部分结果当成功返回。
- 专辑上传：打不开文件或建曲目失败时直接回 500，同一请求里已处理好的曲目不加进专辑，只留在曲库里。循环里的 `defer file.Close()` 让所有文件一直开到 handler 返回。

**改动**：
- 专辑仓库重写为不打日志、`fmt.Errorf … %w` 带上下文，补上 `rows.Err()`；`albumColumns` 与 `scanAlbum` 取代两份相同的字段列表。362 行减到 191 行。
- 删掉曲目仓库的 5 条成功日志。专辑上传在 `AddTracksToAlbum` 出错时补记一条日志（原来那里不记）。
- 专辑上传的单个文件提成 `addUploadedAlbumTrack`（自己 `defer Close`）。任何一步失败都只计入 `failed`，其余文件照常处理；一首都没成时仍回 500。
- archtest 新增 `TestRepositoriesDoNotLog`：`repository` 包不许导入 `Bt1QFM/logger`。

**测试**：
- `TestAlbumUploadSkipsFileWhoseTrackCannotBeSaved`：两个文件里一个建曲目失败，回 200，`count` 1、`failed` 1，另一个加进专辑。换回旧代码复跑回 `500 Failed to save track`。
- `TestAlbumRepositoryRoundTrip`（真实 MySQL）：覆盖重写后的列出、移出、删除。新旧仓库上都通过，说明行为不变。
- 新规则放到旧代码上，报出两个仓库文件。

**验证**：
- mac-air 的 MySQL 8.0.46 上，5 条真实 MySQL 测试全部通过。之后删掉测试容器、停掉 colima，docker context 恢复为 default。

- `COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make check` 退出码 0，e2e 76/76。

## 批次 111：主题色不依赖 color-mix；删歌删掉列表里的每一份；上传结果显示失败数（2026-12-24）

批次 102–110 的独立审查没有发现高危或安全问题，本批处理其中的中低风险项。

**问题**：
- 批次 101 的 cyber 主题色用 `color-mix`，Vite 默认构建目标（Safari 14、Chrome 87）的浏览器不认它，丢掉整条颜色声明（T-WEB-57）。
- `check-tailwind-classes.mjs` 用子串判断，`border-cyber-secondary/2` 漏报；反向检查把开头的点算进类名。
- 从曲库删歌只删播放列表里的第一份，重复的那份留着（T-REL-25）。
- 前端不读专辑上传返回的 `failed`；`UploadForm` 留着死属性与分支（T-WEB-58）。

**改动**：
- `theme.ts` 写入 RGB 分量（`rgbChannels`），`tailwind.config.js` 写成 `rgb(var(--x) / <alpha-value>)`，`index.css` 的默认值与 8 处 `var(--x)` 一起改。localStorage 里的主题仍存十六进制。
- 检查脚本从产物解析出准确的类名集合再比对，并且产物里出现 `color-mix(` 就报错。
- 新增 `cache.PurgeFromPlaylist`，删除曲目时用它；`ErrNotInPlaylist` 改为包内的 `errNotInPlaylist`。
- `AlbumTrackUploadForm` 有失败时提示“已上传 N 首，M 首处理失败”，不再发 `isBatch`；`UploadForm` 删掉 `albumId`/`isBatch` 与对应分支，只走 `/api/upload`。

**记录但不改**：
- 从曲库删歌会整体重写播放列表，去掉过期时间：并入 T-DB-03。
- 重复删除回 404、批次 105 之前的残留：T-REL-26。
- 次要文字对比度：T-WEB-D2，等设计决定。

**测试**：
- `TestDeletedTrackLeavesOwnersPlaylist` 的列表里放两份曲目 1。换回只删一份的旧写法复跑失败，剩下一份 `{TrackID:1}`。
- 主题 e2e 改为等到背景与红色文字变成目标值（`rgb(26, 26, 26)`、`rgb(248, 81, 73)`、`rgb(255, 255, 255)`），并通过。
- 检查脚本：用旧的 `color-mix` 配置构建，新脚本报出 `color-mix(`；在页面里加 `border-cyber-secondary/2`，新脚本报出，旧脚本退出码 0。


**验证**：`COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make check` 退出码 0，e2e 76/76。

## 批次 112：注册、登录、用户资料返回同一个用户形状；新库的 users 表补上网易云两列（2026-12-24）

**问题**：
- 三个接口各拼一份用户（T-API-03）。注册只回 `id`、`username`、`email`（有手机号时再加 `phone`），没有 `createdAt`，注册后顶栏的注册时间显示 N/A；登录把网易云信息写成 null；`/api/user/profile` 省略为 NULL 的列。
- 写真实 MySQL 测试时发现：`users` 的建表语句没有 `netease_username`、`netease_uid`，而用户仓库的插入与每条查询都用到它们。按仓库新建的库上注册回 500（Error 1054）。`db/migrations` 里也没有加这两列的语句，生产库应是手工加的。

**改动**：
- 登录与注册共用 `authResponse{Token, User model.User}`；注册在建好用户后用 `GetUserByID` 读回，再签发 token；资料接口的 `data` 直接是 `model.User`。删掉两份手拼的 map 与三行空注释。
- `model.User` 去掉四个 `NullString` 字段上不起作用的 `omitempty`（结构体类型不会被省略），注释写明 NULL 是 null。
- `createUsersTable` 补上两列，只影响新建的库；生产库的列类型记进 T-DB-04 待核对。

**兼容性**：
- 只增加字段，或把资料接口里“省略”的字段改成 `null`。前端读这些字段都用 `|| ''`、真假判断或 `nullableText`，两者等价。

**测试**：
- `TestRegisterLoginAndProfileReturnTheSameUser`（真实 MySQL）：注册、绑定网易云、登录、读资料。登录与资料的用户完全相同，注册的用户除网易云与 `updatedAt` 外相同。
- 保留新建表语句、换回旧的三个文件复跑，失败：注册只回 `map[email id username]`。
- 不补两列时，新代码在新库上注册回 500（Error 1054）。

**验证**：
- mac-air 的 MySQL 8.0 上 `TEST_MYSQL_DSN=… go test -count=1 ./...` 退出码 0。之后删掉测试容器、停掉 colima，docker context 恢复为 default。
- 本机第一次 `COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make check` 退出码 2：3/76 个 e2e 用例超时，都与本批改动无关（记为 T-WEB-59）。三条单独重跑都通过，第二次完整运行退出码 0，e2e 76/76。

## 批次 113：曲库删除共用一个 deleteTrack，404 算已删除（2026-12-24）

**问题**：
- 曲库页的单曲删除与批量删除各写一份请求与判断。
- 批次 105 起，删除已删除的曲目回 404。别的标签页刚删过、列表还没刷新时，批量删除把它算作失败，提示“失败 1 首”（T-REL-26）。

**改动**：
- 模块级 `deleteTrack(trackId)`：返回曲目是否已不在曲库里，`ok` 与 404 都算。单曲删除与批量删除都用它；单曲删除从 try/throw 改成直接按结果提示。
- 去掉无请求体的 DELETE 上多余的 `Content-Type`。
- 批量删除保持逐首发送，注释写明原因：服务端每删一首都要改写主人的播放列表，并发会冲突，重试用完的那首会留在播放列表里。

**测试**：
- e2e“曲库批量删除：服务端回 404 的歌…”：三首里第 2 首回 404，提示“成功删除 3 首歌曲”。换回旧代码复跑失败，提示“成功删除 2 首歌曲，失败 1 首”。
- 把循环改成 `Promise.all` 复跑失败，“最多同时 3 个请求”，说明逐首删除的断言有效。


**验证**：
- 第一次 `make check` 跑到 e2e 时本机 1 分钟负载升到 40（别的进程），超过 10 分钟被终止，没有结果。mac-air 没有 ffmpeg、neo-hs 连不上，e2e 只能在本机跑；等负载回落到 10 以下后重跑。
- 本批没有 Go 改动（Go 部分沿用批次 112 的完整检查）。`COREPACK_HOME=/tmp/bt1q-corepack make web-check web-e2e` 退出码 0，e2e 77/77。

## 批次 114：仓库 SQL 与新库表结构的契约测试（2026-12-24）

**问题**：批次 105、107、112 与 T-DB-04 都是同一类：代码用到的表或列，`db.InitDB` 新建的库里没有，要等到新库上的请求才暴露。现有测试只覆盖被测到的那几条语句（T-DB-05）。

**改动**：新增 `repository/schema_contract_test.go`。
- `repositoryQueries` 解析本包的非测试源码，求出所有常量 SQL：字符串字面量、包级常量与它们的 `+` 拼接。SQL 片段与非常量拼在一起时报错，因为那样的语句检查不到。
- `TestRepositoryQueriesAreConstant`：不需要数据库。找到的 SQL 少于 40 条就失败，防止抽取逻辑失效后测试空转（现在 43 条）。
- `TestRepositoryQueriesPrepareOnFreshSchema`（真实 MySQL）检查三件事：
  - 每条语句在新库上 `PREPARE`，表或列不存在报 1146 / 1054；
  - 每条 `INSERT` 的列清单都包含 NOT NULL、无默认值、非自增、非生成的列（查 `information_schema.COLUMNS`），漏掉的列 `PREPARE` 不报错、执行时才报 1364；
  - T-DB-04 的四张表列在 `tablesWithoutDDL`，用到它们的语句必须报 1146；补上建表语句后测试失败，提醒删名单。

**复跑**（mac-air，MySQL 8.0）：
- 当前代码通过。
- 换回批次 112 之前的 `db/database.go`，报出用户仓库 5 条语句缺 `netease_username`（1054）。
- 换回批次 105 之前的，报出 `track_repository.go:35` 的 INSERT 漏写 `file_path`。
- 加一条 `"… IN (" + strings.Repeat(…) + "?)"`，报出“SQL 与非常量拼接”。

**验证**：
- mac-air 上 `TEST_MYSQL_DSN=… go test -count=1 ./...` 退出码 0。之后删掉测试容器、停掉 colima，docker context 恢复为 default。

- 本机 `COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make go-check`（含 `-race`、deadcode）退出码 0。本批不改前端，没有重跑 web-check 与 e2e。

## 批次 115：顶栏与设置页共用一个 formatDay（2026-12-24）

**问题**：`Navbar` 与 `SettingsView` 各有一份完全相同的 `formatDate`，调用时先用 `nullableText` 把缺省值换成 `'N/A'`，函数里再判断 `'N/A'`。`createdAt` 一直是时间字符串，不会是 `{String, Valid}`，这层转换没有必要。

**改动**：
- 新增 `utils/date.ts` 的 `formatDay`：有值按浏览器语言显示日期，没有值显示 N/A。
- 两处改为 `formatDay(…createdAt)`，删掉两份本地函数。对 undefined、空串与时间字符串，输出与原来相同。

**未改**：
- `ProfileView` 的 `formatDate` 用英文长格式带时间（如 “December 24, 2026, 09:00 PM”），界面其余部分是中文。
- `Collections` 的 `formatDate` 收毫秒时间戳，还靠 `split('/')[0]` 取年份。
- 统一这两处会改变显示格式，留给设计决定（并入 T-WEB-D2 一起看）。

**验证**：`COREPACK_HOME=/tmp/bt1q-corepack make web-check web-e2e` 退出码 0，e2e 77/77（其中“各页面直接打开”用例渲染设置页与资料页）。本批不改 Go。

## 批次 116：歌词时间按小数位数换算；解析移到 utils/lyrics（2026-12-24）

批次 115 之后派了前后端两个只读扫描，共 16 条发现，登记为 T-SEC-15、T-REL-27…31、T-API-05…06、T-DEAD-07、T-WEB-60…67（除本批处理的一条外未逐条复核）。

**问题**（T-WEB-60）：
- 歌词时间标签的小数一律乘 10。三位小数在网易云歌词里很常见，`[00:12.570]` 被算成 17.7 秒，`[00:12.900]` 排到 `[00:20.050]` 之后。主歌词与翻译小数位数不同时，翻译对不上。
- 这段解析写了两份。逐字歌词解析出的 `words` 无人渲染，字时长还多乘了 10。

**改动**：
- 新增 `utils/lyrics.ts` 的 `parseLyrics`：
  - 一个 `parseLrcLine`，小数补齐或截断到 3 位后当毫秒；
  - 逐字歌词只去掉 `(开始,时长,0)` 标记，按行显示。原来按字拼接，歌词里本身的括号会被吃掉；
  - 去掉不会抛错的 try/catch。
- `LyricView` 少了 118 行。删掉 `ParsedWord`、`words`、`roma`、`'yrc'` 模式，`renderWordByWord` 换成直接渲染 `line.text`。

**测试**：
- 新 e2e“歌词时间按小数位数换算…”：三位小数的主歌词配两位小数的翻译，另有一首逐字歌词配翻译。
- 换回旧代码复跑失败，行序是甲、丙、乙。


**验证**：`COREPACK_HOME=/tmp/bt1q-corepack make web-check web-e2e` 退出码 0，e2e 78/78。本批不改 Go。

## 批次 117：仓库列表方法不返回 nil，空列表在 JSON 里是 []（2026-12-24）

**问题**（T-REL-27，已复核）：
- 专辑、公告、聊天、房间仓库的 9 个列表方法用 `var x []T` 收集结果，没有行时返回 nil，`writeJSON` 写成 `null`。
- 没有专辑的用户 `GET /api/albums` 得到 `null`，`AlbumsView` 判 `!Array.isArray(data)` 后报 “Invalid response format”。

**改动**：
- 9 处改为 `make([]T, 0)`。
- `CreateMessage` 的 `songsJSON []byte` 不是返回值：nil 写进库是 NULL，空切片会写成空串、JSON 列拒收。所以它保持 nil，补了注释。
- archtest `TestRepositoryListsAreNeverNil`：仓库函数返回的标识符不能是函数内不带初值的切片声明。

**测试**：
- `TestEmptyAlbumListIsJSONArray`（真实 MySQL）：没有专辑的用户回 `200 []`。换回旧专辑仓库复跑，回 `200 null`。
- 新规则放到旧代码上，正好报出这 9 处，没有报 `songsJSON`。

**验证**：
- mac-air 的 MySQL 8.0 上 `TEST_MYSQL_DSN=… go test -count=1 ./...` 退出码 0，之后已清理。

- 本机 `COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make go-check`（含 `-race`、deadcode）退出码 0。本批不改前端。

## 批次 118：上游错误原文不再发给客户端（2026-12-24）

**问题**（T-SEC-15，已复核）：
- 网易云搜索、歌曲详情（单首与批量）、动态封面四个接口把上游错误原文写进响应。原文是 `*url.Error`，带着 `NETEASE_API_URL`，生产上是内网地址。
- 搜索接口不需要登录，前端还把这段文字显示在提示里。
- 聊天 WebSocket 的错误消息带着 AI 接口的错误原文。

**改动**：
- 五处只回固定文案，错误原文只记进各处已有的日志。
- `writeNeteaseData` 的注释写明本文件的这条规矩。

**测试**：
- `TestUpstreamFailureDoesNotLeakTheProxyAddress`：上游连不上（已关闭的端口），8 个网易云接口的响应都不含上游地址。
- 聊天流中途失败的用例改为断言错误消息只有 “Failed to get AI response”。
- 换回旧代码复跑：报出搜索、单首详情、批量详情、动态封面 4 个接口（响应里有 `http://127.0.0.1:…`），聊天错误消息是 `Failed to get AI response: failed to read stream: unexpected EOF`。


**验证**：本机 `COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make go-check`（含 `-race`、deadcode）退出码 0。本批不改前端。

## 批次 119：房间错误按类别回状态码，内部错误不带原文（2026-12-24）

**问题**（T-API-05，已复核）：
- `core/room` 的错误除 `ErrNotMember`、`ErrRoomClosed` 外都是 `fmt.Errorf` 字符串。13 个处理函数把 `err.Error()` 配一个写死的状态码返回：
  - 加入不存在或已满的房间、非房主解散都回 400；
  - `GET /api/rooms/{id}` 出任何错都回 404；
  - 数据库出错时把原文（如 `dial tcp …:3306`）发给客户端。
- `TransferOwner`、`GrantControl` 查库出错时也说成“只有房主可以…”。授权对象不是成员时，回的是 “目标用户: 用户不是房间成员”。

**改动**：
- 新增 `core/room/errors.go`：
  - `Error{Kind, Message}`，类别为 `NotFound`、`Forbidden`、`Conflict`、`Invalid`；
  - `ErrNotMember`、`ErrRoomClosed` 移到这里，也改用这个类型（`errors.Is` 照常可用）；
  - 原来的“房间不存在”统一成 `ErrRoomClosed`（“房间不存在或已解散”）。
- `requireOwner` 与 `requireTarget` 取代两份“查成员再判断房主”的写法。查库出错时原样返回内部错误；对象不是成员时回 `Invalid`（“目标用户不是房间成员”）。
- `server.writeRoomError` 按类别回 404/403/409/400 与消息；其余错误记日志，回 500 与固定文案。它取代 13 处 `http.Error(w, err.Error(), …)` 及其前面重复的日志。
- archtest `TestServerDoesNotEchoErrors`：server 包不许把 `.Error()` 写进 `http.Error`、`writeJSON`、`sendError`。
  - `parseSongIDs` 改为返回说明字符串而不是 error，规则因此没有例外。
  - 规则放到批次 117 的代码上报出 19 处：房间 13、网易云 5（含 `songDetails` 的上游错误）、聊天 1。

**测试**：
- `TestRoomErrorsMapToStatusCodes`（真实路由、Redis、内存房间仓库）覆盖 7 种情况：不存在、已满、非房主解散、非成员切换模式、无效模式、授权给非成员、数据库出错。
- 换回旧代码复跑，6 种失败：状态码都是 400，或带出 `dial tcp 10.0.0.5:3306…`。
- `TestModeAndControlChangesRequireMembership` 里“授权给非成员”的断言按新契约改为 `Invalid`，“报错且不广播”的要求不变。


**验证**：本机 `COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make go-check`（含 `-race`、deadcode）退出码 0。本批不改前端，e2e 拦截全部后端接口，没有重跑。

## 批次 120：改资料一条语句写完，用户名冲突回 409（2026-12-24）

**问题**（T-REL-31，已复核）：
- `PUT /api/user/profile` 改成别人的用户名或邮箱时回 500：`UpdateUserProfile` 没把 MySQL 1062 映射成 `ErrDuplicateUser`。前端对任何 HTTP 错误都提示“请检查网络连接”。
- 基本信息与网易云信息分两条语句更新，第二条失败时只改了一半。
- 用户名、邮箱为空串也照样写进库。

**改动**：
- `UpdateUserProfile(userID, repository.ProfileUpdate)` 一条 `UPDATE` 写完五个字段，空串的手机号与网易云信息用 `model.NewNullString` 写成 NULL。
- 1062 返回 `ErrDuplicateUser`，与 `CreateUser` 共用 `isDuplicateKey`。`UpdateNeteaseInfo` 也改用 `NewNullString`，删掉手拼的 `sql.NullString`。
- 处理函数：用户名、邮箱为空回 400，冲突回 409，其余记日志回 500。
- `ProfileView`：409 时提示“用户名或邮箱已被别人使用”，其余 HTTP 错误提示“更新失败，请重试”。

**未做**：改名后 JWT 里仍是旧用户名，房间广播用它。要么重新签发令牌（前端要存），要么连接房间时从库里读用户名，留在 T-REL-31。

**测试**：
- `TestProfileUpdate`（真实 MySQL）：
  - bob 改成 alice 回 409，库里一个字段都没变（同时提交的网易云 UID 也没写）；
  - 空用户名回 400；
  - 正常更新写全五个字段，清空的手机号是 NULL。
- 换回旧的仓库与处理函数复跑，失败：改成 alice 回 500。

**验证**：
- mac-air 的 MySQL 8.0 上 `TEST_MYSQL_DSN=… go test -count=1 ./...` 退出码 0，之后已清理。

- 本机 `COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make check` 退出码 0，e2e 78/78。

## 批次 121：转码结束时写回时长与状态（2026-12-24）

**问题**（T-REL-29、T-REL-08，已复核）：
- 上传曲目时 `UpdateTrackHLSPath(trackID, hlsPath, 0)` 写死时长 0。转码得到的 `PipelineResult.Duration` 只记进日志。
  - 上传的歌加进房间歌单都显示 `--:--`（前端发的是 `track.duration`）；
  - `GET /api/tracks` 的时长全是 0。
- `status` 在交接给流处理器后立即写成 completed，转码失败也一直是 completed。转码失败的曲目留在曲库里，永远放不出来。

**改动**：
- `StartLocal(trackID, inputPath, done)`：转码结束时调用 `done(duration, err)`，在处理锁释放之前调用，所以 `IsProcessing` 变为 false 时结果已经交出。`transcode` 返回时长。
- `server`：
  - `finishTrackStream` 成功时写回时长、记为 completed；
  - 失败时调用 `failTrack`，记为 failed 并软删除。它与交接失败共用一处，取代原来内联的两段；
  - 播放列表地址改在交接之前写，转码很快结束时不会用 0 覆盖写回的时长。

**测试**：
- `core/audio`：真实 ffmpeg 转码 6 秒正弦波，`done` 收到约 6 秒；空文件转码失败时 `done` 收到错误；被拒绝的 `StartLocal` 不调用 `done`。
- `server` 的 `TestUploadedTrackGetsDurationWhenTranscoded`（真实 ffmpeg、MinIO、Redis）：写回约 6 秒、记为 completed。
- 两条旧测试原来断言“交接后立即 completed”，这正是 T-REL-08 记下的错误行为。改为：交接时已记下地址；转码失败后是 failed 且已删除。
- 变异复跑：让 `finishTrackStream` 什么都不做、交接后立刻写 completed（即旧行为）。两条测试失败：时长是 0；转码失败后仍是 completed、没有删除。


**验证**：本机 `COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make go-check`（含 `-race`、deadcode）退出码 0。本批不改前端。

## 批次 122：删掉指向不存在页面的编辑按钮，未知地址回首页（2026-12-25）

**问题**（T-WEB-63，已复核）：
- 专辑卡片的铅笔图标与专辑详情的“编辑专辑”按钮跳到 `/album/:id/edit`。
- 这条路由不存在，服务端也没有更新专辑的接口。
- `App.tsx` 没有兜底路由，点了以后主区域一片空白。任何打错的地址也一样。

**改动**：
- 删掉两个按钮，以及随之不用的 `Edit2`、`useNavigate`。
- 加兜底路由：`*` 跳到 `/`，再按登录状态去曲库页或登录页。
- 专辑编辑要不要做留给产品决定，做时再补页面与接口。

**测试**：
- 新 e2e “未知地址回到首页…”：打开 `/album/1/edit` 被带到曲库页，专辑详情没有“编辑专辑”。
- 换回旧代码复跑失败：停在原地，等待超时。


**验证**：`COREPACK_HOME=/tmp/bt1q-corepack make web-check web-e2e` 退出码 0，e2e 79/79。本批不改 Go。

## 批次 123：聊天助手的歌曲卡片不再经状态更新函数附加（2026-12-25）

**问题**（T-WEB-65，已复核）：
- `ChatChannel` 用一个没人读的 state 暂存歌曲卡片。收到 `end` 时，在 `setPendingSongs` 的更新函数里调用 `setMessages`。
- 更新函数应当没有副作用：StrictMode（`main.tsx` 开着）在开发环境会调用两次，每条回复出现两遍。生产构建不调用两次，线上不出现。

**改动**：
- 卡片放进 `pendingSongsRef`，与 `streamingContentRef` 同法。`start` 时清空，`songs` 时写入，`end` 时取出并调用一次 `setMessages`。

**测试**：
- 新 e2e “聊天助手：回复与随后的歌曲卡片合成一条消息…”：夹具按后端顺序推 start、content、songs、end，正文与卡片各出现一次。
- e2e 用生产构建，旧代码在这里也通过。所以这条测试只保证改动没有弄丢卡片，开发环境下回复重复两遍的问题没有自动化复现。


**验证**：`COREPACK_HOME=/tmp/bt1q-corepack make web-check web-e2e` 退出码 0，e2e 80/80。本批不改 Go。

## 批次 124：等流就绪只剩一处，超时回 503 并带 Retry-After，客户端断开立即放弃（2026-12-25）

**问题**（T-REL-30，已复核）：
- `server/stream_handler.go` 的“等流可以开播”写了两份，结果不一致：
  - 正在转码的流：等 15 秒后回 202 加一段文字。前端播放前的 HEAD 探测（`PlayerContext.tsx`，超时 15 秒，`if (!probe.ok)`）把 2xx 当成功，hls.js 随后拿到的是这段文字而不是 M3U8。
  - 刚开始重新处理的网易云歌曲：等 30 秒后回 404。前端 15 秒时已经自己中止。
- 两份等待和等分片的 `waitForSegment` 都不看 `r.Context()`，听众切歌后服务端还要空等满时长。等待第一次检查要在 100 毫秒之后。

**改动**：
- 两处都改用 `servePlaylistWhenPlayable`，依次做这几步：
  1. 至多等 `playlistWait`（默认 12 秒，比前端探测的 15 秒短），能开播就返回渐进式播放列表；
  2. 客户端已断开就直接返回；
  3. 处理已结束就读存储；
  4. 仍在处理：回 503，带 `Retry-After: 2`；
  5. 处理失败：回 404。
- 新增 `poll(ctx, timeout, done)`：先检查一次，之后每 100 毫秒检查一次，ctx 结束就停。`waitForPlayable` 与 `waitForSegment` 都用它，等分片时客户端断开也不再写响应。
- `handleProgressivePlaylist` 和它单独的快速路径删掉，`waitForPlayable` 第一次检查就覆盖了快速路径。

**测试**：
- 新增 `TestPlaylistOfStreamNotYetPlayableIsUnavailable`：上游下载一直卡着，`playlistWait` 设为 300 毫秒。触发处理的请求与处理中的请求都在 5 秒内拿到 503 和 `Retry-After`。
- 原有 `TestNeteaseStreamIsProcessedOnDemandOnce`（3 个并发请求共用一次下载）与 `TestNeteaseStreamFailsFastWhenUpstreamUnavailable`（404，5 秒内）照常通过。
- 用旧 handler 回放（只补上 `playlistWait` 字段让测试能编译）：等满 30 秒后回 404，测试失败。

**未做**：前端探测收到 503 仍直接报错，不按 `Retry-After` 重试，登记为 T-WEB-68。重试的总时长要先定下来。

**验证**：`COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make go-check` 本机退出码 0（fmt、build、vet、`go test -race`、deadcode）。本批不改前端。

## 批次 125：两个上传接口用同一套规则，按文件内容判断音频格式（2026-12-25）

**问题**（T-API-06，已复核）：上传校验有三套规则。
- 曲库上传（`UploadTrackHandler`）查客户端声明的 Content-Type、单个文件大小与并发上限。macOS 上浏览器把 `.m4a` 声明为 `audio/x-m4a`，不在名单里，被拒为 400，界面只显示“上传失败”。声明为 `audio/mpeg` 的任何文件都会被收下。
- 专辑上传（`UploadTracksToAlbumHandler`）什么都不查：文本文件也建成曲目，回 `count:1, failed:0`。批次 121 之后转码失败的曲目会被作废，所以界面先提示上传成功，曲目随后消失。专辑上传也不占并发名额。
- 前端两个表单各有一份相同的判断，按 `file.type` 或扩展名放行。

**改动**：
- 新文件 `server/audio_upload.go`，是上传规则唯一的一处：
  - `audioSignatures` 按文件开头判断 MP3（ID3 或 MPEG 帧头）、AAC（ADTS）、WAV、FLAC、M4A（`ftyp`）；
  - `audioUploadProblem(file, size)` 检查单个文件不超过 `maxAudioFileSize`（100 MB）且格式在名单里；
  - `acquireUploadSlot` 管两个接口合计的并发上限（5 个请求）。
- 曲库上传改用这三样，删掉 `UploadConfig`、`DefaultUploadConfig` 与 `uploadSemaphore`。
- 专辑上传：先占并发名额；每个文件先过 `audioUploadProblem`，不合规则的不建曲目，计入 `failed`。全部不合规则时回 400，有处理失败的仍回 500。
- 前端 `utils/upload.ts` 新增 `AUDIO_ACCEPT` 与 `isAudioFile`，只按扩展名判断。两个表单删掉各自的判断，`accept` 从 `audio/*` 改成这五个扩展名。
- `testffmpeg.SineWave` 加格式参数，原有 6 处调用都传 `".wav"`。

**测试**：
- `TestSniffAudioRecognisesSupportedFormats`：ffmpeg 生成的五种格式都能认出；PNG、JPEG、SVG、文本、空文件认不出；判断完文件指针回到开头。
- `TestTrackUploadIsCheckedByContent`：声明为 `audio/mpeg` 的文本回 400 且不建曲目；声明为 `audio/x-m4a` 的真实 m4a 回 201。
- `TestAlbumUploadRejectsFilesThatAreNotAudio`：一个文本一个音频回 `count:1, failed:1`，只建一首；全是文本回 400。
- `TestUploadsShareTheConcurrencyLimit`：名额占满后两个接口都回 503。
- 原来用 `"not really mp3"` 当音频的上传测试改用 `silentWAV()`，这是测试里按 WAV 格式写出的 0.1 秒静音。
- 用旧 handler 回放：文本被收下（201），专辑回 `count:2, failed:0`；名额占满时曲库上传照常往下走，在空的流处理器上 panic。

**验证**：`COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make check` 本机退出码 0（Go：fmt、build、vet、`go test -race`、deadcode；前端：typecheck、lint、build、e2e 80/80）。

## 批次 126：登录用户的资料只存一份，改完顶栏立即更新（2026-12-25）

**问题**（T-WEB-61，已复核）：
- 个人资料页、设置页、收藏页各请求一次 `/api/user/profile`，各存一份。`AuthContext` 的 `currentUser` 与 localStorage 里的副本只在登录时写入。
- 改资料后只有个人资料页刷新自己那份，顶栏档案卡显示旧邮箱、手机号直到重新登录。收藏页还自己读 localStorage 的令牌。
- 批次 112 之后，登录与资料接口返回的都是 `model.User`，三份数据本来就是同一个形状。

**改动**：
- `AuthContext` 新增 `refreshUser()`：取一次资料，写入 `currentUser` 与 localStorage。失败时只记日志、沿用已有的副本。请求期间本页令牌变了（登出、401、换了账号）就丢弃结果，新增的 `getSessionToken()` 从拦截器读本页令牌。
- 三个页面打开时调用 `refreshUser()`，显示的都是 `currentUser`。个人资料页保存成功后也调用它。
- 个人资料页删掉 `profileData`，编辑表单改在点“编辑”时按 `currentUser` 填。
- 设置页删掉 `profileData` 与它的请求。
- 收藏页删掉 `userProfile` 与 `fetchUserProfile`，绑定的网易云账号从 `currentUser` 派生。可为 NULL 的字段统一用 `nullableText` 取。

**测试**：
- 新 e2e “改资料后顶栏的档案卡与保存的登录用户立即是新邮箱…”：在个人资料页把邮箱改成新的，检查 PUT 的内容、localStorage 里的 `currentUser`，以及鼠标移到 Settings 上出现的档案卡。
- 换回旧代码复跑失败：等待“保存的登录用户更新”超时。

**验证**：`COREPACK_HOME=/tmp/bt1q-corepack make web-check web-e2e` 本机退出码 0，e2e 81/81。本批不改 Go。

## 批次 127：进房取不到房间信息时报失败；删掉在放的歌后按删除后的列表接着放（2026-12-25）

**问题**（T-WEB-67 两项，都已复核）：
- `RoomContext.joinRoom`：`GET /api/rooms/:id` 失败时照样连 WebSocket 并返回 true。界面提示“加入房间成功”，`currentRoom` 却还是空的或上一个房间，页面停在加入表单。
- `PlayerContext.removeFromPlaylist`：删掉正在放的歌后调用 `handleNext`，它读的是删除前的列表。循环、单曲循环或随机播放时删掉唯一的一首，会把刚删的歌再加载、播放一遍。

**改动**：
- `joinRoom` 取不到房间信息时抛错“获取房间信息失败，请重试”，不连 WebSocket，返回 false。`myMember` 也等房间信息到了再写。
- `removeFromPlaylist` 删除前在本地算出删除后的列表，与服务端 `cache.PurgeFromPlaylist` 一样去掉这首的所有副本，交给新的 `playAfterRemoval` 选下一首：
  - 循环与单曲循环放原位置上的那首，到头回到第一首；
  - 随机播放任选一首；
  - 顺序播放删的是最后一首、或列表空了，就停下。
- 停止播放的两行抽成 `stopPlayback`，顺序播放放完最后一首时也用它。
- e2e 辅助函数 `openPlaylistAndClickFirst` 加 `playMode` 选项。

**测试**：
- 新 e2e “循环播放时删掉列表里唯一在放的歌…”：删除后停下，1.5 秒后仍未播放，列表为空。
- 新 e2e “加入房间时取不到房间信息…”：房间信息接口回 500 时提示失败，不提示加入成功，留在加入表单。
- 换回旧代码复跑，两条都失败：一条等“停止播放”超时，另一条等“提示获取房间信息失败”超时。

**验证**：`COREPACK_HOME=/tmp/bt1q-corepack make web-check web-e2e` 本机退出码 0，e2e 83/83。本批不改 Go。

## 批次 128：删掉永远为空的 RoomInfo.ownerName；日志级别可配置，默认 info（2026-12-25）

**逐项复核 T-DEAD-07**：
- `RoomInfo.ownerName`：唯一的调用方 `GetRoomHandler` 传 `""`，前端没有地方读它。删掉这个字段、`GetRoomInfo` 的 `ownerName` 参数，以及前端 `RoomInfo` 类型里的这一项。房主由 `ownerId` 与成员的 `role` 表示。`UserRoomInfo.ownerName` 由 SQL 连表填写，保留。
- `left_at`：经查要保留。最早的房间代码（`b4753ec`）离开房间时会写 `left_at`，库里可能有这样的旧记录，代表已经离开。查询里的 `left_at IS NULL` 是数据兼容需要的，在 `model.RoomMember.LeftAt` 上写明原因。
- `netease_song` 的两种写法：复核时发现两处真问题，拆成 T-REL-32 单独做。
  - `RecordSong` 先 UPDATE、改了 0 行再 INSERT。`updated_at` 只精确到秒，同一秒内重复写会撞主键。
  - 加入歌单是先查后插，与后台写入并发时回 500。
- 日志级别：`server.Start` 写死为 debug，AI 回复流式输出的每一行都记一条。

**改动**：
- `config.Config.LogLevel` 读 `LOG_LEVEL`，默认 `info`。`.env.example` 加了说明。
- `logger.Config.Level` 改成字符串，用 `zapcore.ParseLevel` 解析。认不出的写法按 info 处理，并记一条警告；原来认不出时退回 debug。删掉不再使用的 `LogLevel` 类型与四个常量。
- 行为变化：没设 `LOG_LEVEL` 的部署不再输出 debug 日志。排查问题时设 `LOG_LEVEL=debug`。

**测试**：
- 新增 `TestLogLevelComesFromConfig`，在子进程里初始化日志：info 不记 Debug，debug 都记，`verbose` 按 info 处理并警告。
- 变异回放：认不出时退回 debug，测试失败。
- `ownerName` 是纯删除。前端类型检查通过，e2e 替身里房间信息的 `ownerName` 一并删掉。

**验证**：`COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make check` 本机退出码 0（Go 全套与前端全套，e2e 83/83）。

## 批次 129：补上“不把错误原文写进响应”规则的漏洞，修掉 12 处（2026-12-25）

**问题**（T-SEC-16，做 T-REL-32 读代码时发现）：
- 批次 119 的 `TestServerDoesNotEchoErrors` 只认 `.Error()` 调用。`http.Error(w, fmt.Sprintf("...: %v", err), …)` 里没有 `.Error()`，规则抓不到。
- 这样写的有 12 处：
  - 播放列表 8 个处理函数，Redis 连不上时响应里是 `dial tcp <Redis 地址>: connect: connection refused`；
  - 曲目接口 4 处（封面处理、建曲目两处、取用户曲目），后者还带用户 ID 与数据库错误原文，而且没有记日志。

**改动**：
- 规则加一种认法：响应函数的参数里出现名为 `err` 或以 `Err` 结尾的变量就算违规，选择器的字段名（如 `http.Error`、`room.ErrRoomClosed`）不算。这是按命名判断，依赖 Go 的错误变量命名习惯，注释里写明了。
- 12 处改成固定文案，原来就有的日志保留；取用户曲目那处补上日志。前端只检查状态码，不读这些文案。

**测试**：
- 新增 `TestPlaylistFailureDoesNotLeakTheRedisAddress`：Redis 不可达时，播放列表的 5 个只依赖 Redis 的接口（取、打乱、排序、删一首、清空），响应里都没有 Redis 地址。
- 换回旧的 `playlist_handler.go` 复跑：5 个接口都带出 `dial tcp 127.0.0.1:1: connect: connection refused`。
- 换回旧的两个文件，扩展后的规则正好报出 12 处。

**验证**：`COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make go-check` 本机退出码 0（fmt、build、vet、`go test -race`、deadcode）。本批不改前端。

## 批次 130：netease_song 的写入换成两个单语句操作（2026-12-25）

**问题**（T-REL-32，已在真实 MySQL 上复现）：
- `netease.RecordSong`（播放时在后台写入歌曲详情）先 UPDATE，改了 0 行再 INSERT。`updated_at` 只精确到秒：同一秒内同样的内容再写一次时 UPDATE 改 0 行，接着的 INSERT 撞主键。
- 加入歌单（`AddToPlaylistHandler`）先查，没有再 INSERT，与后台写入并发时撞主键，回 500。请求里的标题不截断，超过 255 个字符时 MySQL 拒绝写入。
- 仓库里按 500 字节截断 `file_path` 的代码走不到，还会改掉调用方传进来的结构体。

**改动**：
- `repository.NeteaseSongRepository` 只保留两种写入，都是一条语句，共用 `neteaseSongInsert`：
  - `SaveNeteaseSong`：`INSERT … ON DUPLICATE KEY UPDATE`，以歌曲详情为准整条更新；
  - `EnsureNeteaseSong`：`ON DUPLICATE KEY UPDATE id = id`，已有就不动，然后读回库里的那条。
- 文字按字符截断到列宽（`fitColumn`，原来在 `core/netease` 的 `truncateChars`），两个写入方都经过它。`NeteaseSongColumnChars` 导出给 `RecordSong`，判断地址是否超长、要不要换成 `netease://` 占位。
- 读取时可为 NULL 的列用 `COALESCE` 读成空串与 0。
- 删掉 `InsertNeteaseSong`、`UpdateNeteaseSong`、`GetNeteaseSongByID` 与 500 字节截断。加入歌单改调 `EnsureNeteaseSong`。

**测试**：mac-air 上的真实 MySQL 8.0，`TEST_MYSQL_DSN=... go test ./repository/... ./server/... ./core/netease/...`，退出码 0。
- 新增 4 个仓库测试：
  - `TestSaveNeteaseSongTwiceInTheSameSecond`
  - `TestEnsureNeteaseSongKeepsTheExistingRecord`
  - `TestConcurrentNeteaseSongWritesDoNotCollide`：16 个并发写入，Ensure 与 Save 各半
  - `TestNeteaseSongTextIsTruncatedByCharacters`：替代原来 `core/netease` 里只测截断函数的单测，改成写库再读回
- 用旧仓库代码回放旧写法（临时测试文件，只放在 mac-air 上，未提交）：
  - 同一秒写两次：`Error 1062 Duplicate entry '186016'`；
  - 300 个字符的标题：`Error 1406 Data too long for column 'title'`。
- `TestRepositoryQueriesPrepareOnFreshSchema` 照常通过，新语句在新建的库上能 PREPARE。

**验证**：本机 `COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make go-check` 退出码 0；MySQL 测试见上（mac-air，测试后已删除容器并停止 colima）。本批不改前端。

## 批次 131：公告状态只存一份，弹窗标已读后铃铛立即更新；删掉 SongCard 与 TrackListItem 的死代码（2026-12-25）

**问题**（T-WEB-66，已复核）：
- 公告列表与已读状态在每个 `AnnouncementBell` 里各存一份。桌面和手机菜单各渲染一个铃铛，手机菜单打开时会再请求一次。
- `AnnouncementModal` 自己调接口标已读，再调 Navbar 的 `handleAnnouncementRead`，那个函数只打一行日志。在弹窗里点“我知道了”后，铃铛的未读数不变，要重新打开下拉才更新。
- `SongCard` 的大卡片布局与 `onPlay`、`onAdd` 回调没人用，唯一的调用方 `ChatChannel` 传 `compact`。`TrackListItem` 的 `isActive` 从不传入。

**改动**：
- 新文件 `hooks/useAnnouncements.ts`，由 Navbar 持有，提供 `announcements`、`loading`、`unreadCount`、`reload`、`markRead(ids)`：
  - `markRead` 在服务端确认后改本地，铃铛随即更新；
  - 未登录时不请求。
- `AnnouncementBell` 改为收 `state`，删掉自己的列表、加载与标已读。“全部已读”调 `markRead`。
- `AnnouncementModal` 不再调接口，改为收 `onAcknowledge`。Navbar 关闭弹窗并调 `markRead`，删掉 `showAnnouncementModal` 与 `handleAnnouncementRead`，弹窗是否显示看 `selectedAnnouncement`。
- `SongCard` 只留一行的布局，删掉 `compact`、`onPlay`、`onAdd`。`TrackListItem` 删掉 `isActive`。
- 新登记 T-WEB-69：`RoomChat` 里另写了一份歌曲卡片，与 `SongCard` 结构相同、动作不同。合并前要先确认样式以哪份为准，这次没有动。

**测试**：
- 新 e2e “公告弹窗里点‘我知道了’后铃铛的未读数立即清零…”：铃铛显示 1，打开下拉，点开公告，点“我知道了”。检查弹窗关闭、未读数消失，以及服务端收到了标已读请求。
- 换回旧的三个组件复跑失败：等待“铃铛的未读数清零”超时。
- `SongCard` 与 `TrackListItem` 是纯删除，由类型检查与原有 e2e 覆盖。

**验证**：`COREPACK_HOME=/tmp/bt1q-corepack make web-check web-e2e` 本机退出码 0，e2e 84/84。本批不改 Go。

## 批次 132：多选与“加到…”收进 useSelectAndAdd；批量加入播放列表只提示一次、只重取一次（2026-12-25）

**问题**（T-WEB-62，已复核）：
- 收藏页与曲库页各写了一份多选与“加到…”菜单的七个处理函数：切换选择模式、勾选、全选、打开单首与批量的菜单、加入个人播放列表、加入房间。
- 收藏页单首添加时，`addToPlaylist` 已经提示过，页面又提示一次“已添加”。歌已在列表里时，“已在播放列表中”和“已添加”会同时出现。
- 两页的批量添加都按选中数提示“已添加 N 首”，不看实际结果。
- `addToPlaylist` 每首歌各自补全元数据、POST、重取播放列表并弹提示。收藏页“添加全部”300 首要发 900 个请求、弹 300 个提示。

**改动**：
- `PlayerContext` 新增 `addTracksToPlaylist(tracks)`，作为加入个人播放列表的唯一实现。`addToPlaylist` 只是一首的批量：
  - 已在列表里的跳过，同一批里重复的歌也只加一次；
  - 网易云歌曲的元数据用一次 `getSongMeta` 批量补全；
  - 逐首 POST，服务端没有批量接口；
  - 有加入的歌时只重取一次播放列表，最后只给一条提示（`addedSummary`）：单首沿用原来的三种说法，批量给出加入、已在列表与失败的数目；
  - POST 的组装抽成模块级的 `postPlaylistItem`。
- 新文件 `hooks/useSelectAndAdd.ts`，管选择模式、勾选、全选、单首或批量的“加到…”菜单（`menuProps` 直接展开给 `AddToTargetMenu`）。
  - 加入个人播放列表走 `addTracksToPlaylist`。
  - 加入房间逐首调 `addSongToRoom`，按实际结果提示一次，部分失败时给 warning。
  - 批量添加后退出选择模式。
- 曲库页删掉自己的七个处理函数与四个 state。批量删除改用钩子给出的 `selectedItems`，即当前列表里被选中的歌。
- 收藏页同样删掉七个处理函数与四个 state。“添加全部”改为一次 `addTracksToPlaylist`。`convertSongToTrack` 移到模块级，改名 `neteaseSongToTrack`。
- `ToastContext` 导出 `ToastInput` 类型。

**测试**：
- 新 e2e “曲库批量加入播放列表…”：三首里 lib-2 已在播放列表。检查以下几点：
  - 只 POST lib-1 与 lib-3，只重取一次播放列表；
  - 提示“已添加 2 首到播放列表，1 首已在列表中”，没有逐首提示；
  - 添加后退出批量操作。
- 换回旧的四个文件复跑失败：等待“提示添加结果”超时。旧代码提示的是“已添加 3 首歌曲到播放列表”。
- 收藏页与曲库页走同一个钩子与 `addTracksToPlaylist`。收藏页的 e2e 要替身网易云账号与歌单接口，没有单独写。

**验证**：`COREPACK_HOME=/tmp/bt1q-corepack make web-check web-e2e` 本机退出码 0，e2e 85/85。本批不改 Go。

## 批次 133：前端只用同源地址，两条 WebSocket 由 wsUrl 统一构造，vite 开发服务器补上 /ws 代理（2026-12-25）

**问题**（T-WEB-64，已复核）：
- 后端地址有两套规则：
  - 5 个文件 15 处拼 `getBackendUrl()`（个人播放列表、歌词、收藏页、元数据批量补全、聊天助手）；
  - 13 个文件 26 处用相对地址（登录资料、房间、上传、专辑、公告），流地址也一直是相对的 `/streams/…`。
- 聊天助手的 WebSocket 按 `BACKEND_URL` 拼，房间的按页面地址拼。
- `getBackendUrl` 没有配置时回落到 `http://localhost:8080`。生产靠部署目录里单独放的 `config/env-config.js` 注入地址；`poll-config.js` 每个标签页每 30 秒取一次这个文件，内容变了就整页刷新。
- `vite.config.ts` 只代理了 `/api`、`/streams`、`/static`，没有 `/ws`。用 `vite` 开发时，房间与聊天的 WebSocket 都连不上。

**判断**：相对地址早已覆盖登录、房间、上传与全部流，生产能用，说明前端所在的源已经反代了后端。所以统一成同源：
- 生产行为只有一处变化：聊天助手的 WebSocket 改连页面所在的源；
- 少掉一个运行时配置文件和一个轮询；
- 改成全部走 `BACKEND_URL` 的话，原本能用的 26 处都要改，还要靠后端的 CORS。

**改动**：
- 15 处 `getBackendUrl()` 前缀去掉，改用相对地址。删掉 `utils/backend.ts`、`types/env.d.ts`（`window.__ENV__` 类型）、`public/config/env-config.js` 与 `poll-config.js`，以及 `index.html` 里加载它们的两个 `<script>`。
- `utils/socket.ts` 新增 `wsUrl(路径)`，按页面的协议与 host 拼出 WebSocket 地址。房间与聊天助手都用它，聊天助手原来的 `getWebSocketUrl` 删掉。
- 聊天助手连接前那条 `console.log('Connecting to WebSocket:', wsUrl)` 删掉：地址里带着令牌，规则 1 只认直接引用令牌变量，没查出这条。
- `authInterceptor` 的 `carriesToken` 只认本站：后端与页面同源，第二个源不存在了。
- `vite.config.ts`：
  - 四个前缀共用一份代理配置，新增 `'/ws': { ws: true }`；
  - 删掉 `remove-config-folder-after-build` 插件（`public/config` 没有了，构建产物里不会再有 `config/`），以及它用到的 `fs`、`path`。
- 前端约定检查新增规则 7：`new WebSocket` 的参数只能是 `wsUrl(...)` 调用。
- README 的“环境变量 / 运行时配置”一节改为“后端地址”：生产要求 nginx 在前端域名下反代四个前缀，`/ws` 要转发 `Upgrade` 头；`VITE_BACKEND_URL` 只用作开发服务器的代理目标。
- 登记 T-WEB-70（部署核对）：生产 nginx 的 WebSocket 反代要覆盖整个 `/ws/` 前缀，不能只写 `/ws/room`。

**测试**：
- e2e 不再给页面注入 `window.__ENV__`。下面这些用例改为经 preview 代理发往同源的 `/streams/…`，夹具服务器照样记录请求头：
  - “令牌只发给本站…”；
  - “另一个标签页换了账号…”；
  - 两条 401 用例；
  - 旧版本保存的歌；
  - 两条聊天助手用例。
  - `openAsBackend` 改名为 `openLoggedIn`。
- 换回旧的前端代码复跑：两条聊天助手用例失败，“等待超时（5000ms）：连上聊天 WebSocket”。旧代码在没有配置时连 `localhost:8080`。
- 开发服务器：
  - 用 `e2e/harness.mjs` 的 `serveStatic` 充当后端，`VITE_BACKEND_URL` 指向它，经 `vite` 开发服务器连 `/ws/room/1` 与 `/ws/chat`；
  - 新配置两条都连上，后端也收到了；
  - 旧配置两条都超时（3 秒），后端没有收到。
- 规则 7：在临时目录里的模板字符串与变量参数被报出，`wsUrl(...)` 不报。

**验证**：`COREPACK_HOME=/tmp/bt1q-corepack make web-check web-e2e` 本机退出码 0，e2e 85/85。本批不改 Go。

## 批次 134：身份只认用户 ID，房间里的用户名按 ID 从库里读（2026-12-25）

**问题**（T-REL-31 后半，已复核）：
- 令牌 7 天有效，`auth.Identity` 里的用户名取自令牌，改名后就过时了。
- 房间 WebSocket 的 `Client.Username` 用的是这个旧名，下面几处因此都显示旧名：
  - 上线广播；
  - `GET /api/rooms/{id}` 的在线成员；
  - 房间聊天的实时广播；
  - 房主同步与切歌消息里的名字。
- 聊天历史是 `GetMessagesWithUser` 连 `users` 表查出来的，显示新名。同一个人在房间里一会儿新名、一会儿旧名，持续到重新登录。
- 用到 `caller.Username` 的共 4 处，都在 `server/room_handler.go`：
  - 建房：不填房间名时默认“<用户名>的房间”，名字有实际作用；
  - 加入房间、加歌：只写进日志，`CreateRoom`、`JoinRoom` 的用户名参数也只进日志；
  - WebSocket 接入：名字有实际作用。
- 前端房间 WebSocket 的地址里带 `username=`，服务端从 `9735c33`（T-SEC-01）起不再读。

**改动**：
- `auth.Identity` 只留 `UserID`，`Tokens.Issue(userID, username)`。
  - `claims.username` 照写、不再读，注释写明：只为回滚到旧版本时，旧版本仍能从令牌里取用户名；
  - `TestClaimFieldNamesAreStable` 照样守着字段名。
- `RoomHandler` 增加 `users repository.UserRepository`，`server.go` 传入 `userRepo`。
  - 新方法 `displayName(w, userID)` 按 ID 读用户名：读库出错回 500“读取用户信息失败”，用户不存在回 401；
  - WebSocket 接入在升级前用它，不带房间名的建房也用它。
- `RoomManager.CreateRoom`、`JoinRoom` 删掉只写进日志的用户名参数，加歌接口的日志去掉用户名。
- 前端房间 WebSocket 地址去掉没人读的 `username=`。
- 新增 `internal/testrepo/users.go`：`UserRepository` 的内存替身，只实现 `GetUserByID`，与 `testrepo.Rooms` 同一写法。`newRoomRoutes` 发令牌时把用户写进替身。
- 测试里的 `auth.Identity{…, Username: …}` 与 `Issue(auth.Identity{…})` 随签名改掉。`TestRequire` 改为回显用户 ID。

**测试**：
- 新增 `TestRoomShowsRenamedUserByCurrentName`（`server/room_routes_test.go`）。成员 2 用 `old-name` 的令牌登录，库里已改名 `new-name`，然后检查两点：
  - 房主收到的上线广播是 `new-name`；
  - `GET /api/rooms/{id}` 的在线成员里有 `new-name`，没有 `old-name`。
- 换回旧的 `core/`、`server/` 复跑，只把测试辅助函数接到旧签名上，测试体不变。结果失败：“上线广播：userId=2 username="old-name"，应为 2 new-name”，在线成员也是旧名。

**验证**：`COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make check` 本机退出码 0（含 `go test -race ./...`、deadcode，e2e 85/85）。改动不涉及 MySQL 仓库。

## 批次 135：播放前的探测收到 503 时按 Retry-After 重试（2026-12-25）

**问题**（T-WEB-68，批次 124 登记）：
- 批次 124 起，流还在准备时后端每次请求最多等 12 秒。还不能开播就回 503，带 `Retry-After: 2`。
- 前端 `playTrack` 的 HEAD 探测把 503 和其他失败一样处理，直接提示“无法播放《…》”。
- 第一次点一首没缓存的网易云歌，上游下载慢于 12 秒时，用户要自己再点一次。

**改动**（`web/ui/src/contexts/PlayerContext.tsx`）：
- 探测抽成模块级的 `probeStream(url, controller)`：
  - 收到 503 时等 `Retry-After` 秒（没有这个头时按 2 秒）再探测；
  - 从第一次探测起最多等 `PROBE_TOTAL_MS` = 60 秒。下一次重试会超过上限时，把这次 503 原样返回，照旧提示无法播放；
  - 其他状态码照原样返回。
- 单次请求仍有 15 秒超时（`PROBE_TIMEOUT_MS`）。
- 等待用 `abortableSleep`。换歌、停止播放时 `cancelLoad` 中止 controller，等待立即结束，这次加载按被取代处理，不提示。
- **默认值说明**：60 秒是按“服务端每次等 12 秒、大约重试 4 次”定的，没有经过产品确认，改 `PROBE_TOTAL_MS` 即可调整。重试期间界面上没有“正在准备”的提示。

**测试**：
- `e2e/harness.mjs`：夹具服务器按 `statuses` 回 503 时带 `Retry-After: 1`，与后端一致，只是间隔改短。
- 新 e2e “流还在准备（503 带 Retry-After）…”：
  - 本地歌 3 的播放列表先回 503。点播后检查收到 503、隔一秒又探测了一次；
  - 随后把流设为可用，检查歌曲开始播放（20 秒），也没有出现“无法播放”。
- 换回旧的 `PlayerContext.tsx` 复跑失败：“等待超时（5000ms）：收到 503 后按 Retry-After 再探测一次”。
- 重试中途换歌的路径没有单独写 e2e。它走现有的 `superseded` 判断：等待被中止后抛错，`catch` 里看到已被取代就直接返回。

**验证**：`COREPACK_HOME=/tmp/bt1q-corepack make web-check web-e2e` 本机退出码 0，e2e 86/86。本批不改 Go。

## 批次 136：往房间加歌只走 HTTP，按服务端结果提示（2026-12-25）

**问题**（新发现，看 T-WEB-69 时复核）：`RoomContext` 有两条往房间歌单加歌的路：
- `addSong(track)`：经 WebSocket 发 `song_add`，发出就算完，没有结果。
  - 用在房间聊天的搜歌卡片与房间歌单的搜索框；
  - 两处都在发出后立刻提示“已添加…”。服务端加不进去时（如 Redis 出错），`HandleMessage` 只写日志，前端照样说已添加。
- `addSongToRoom(roomId, track)`：经 `POST /api/rooms/{id}/playlist`，返回是否成功，曲库页与收藏页的“加到房间”用它。
- 房间聊天卡片的加号 `title` 写的是“添加到播放列表”，实际加进的是房间歌单。

**改动**：
- 删掉 `RoomContext.addSong`，加歌只剩 `addSongToRoom`，注释说明原因。
- `RoomChat`：卡片的加号改调 `handleAddToRoom`，用 `addSongToRoom(currentRoom.id, …)`。成功提示“已添加《歌名》到房间歌单”，失败提示“添加《歌名》失败，请重试”。`title` 改为“添加到房间歌单”。
- `RoomPlaylist`：搜索框里加歌同样等服务端的结果。失败时提示，并留在搜索框里可以重试；成功时与原来一样关闭搜索框。
- 服务端的 WebSocket `song_add` 分支暂时保留，给批次 136 之前打开的页面用。登记 T-ROOM-12，等旧页面刷新后删掉。
- T-WEB-69（两份歌曲卡片）补记：行为已经一致，都是等结果再提示，剩下的只是样式取舍。

**测试**：
- “房间歌单的时长是秒…”改为检查 `POST /api/rooms/123456/playlist` 的请求体：时长 240 秒，`songId` 带 `netease_` 前缀。另外检查两点：
  - 出现“已添加《four-minutes》到房间歌单”；
  - 没有再发 WebSocket 的 `song_add`。
- 新 e2e “房间聊天里的搜歌卡片加进房间歌单失败…”：加歌接口 POST 回 500，应提示“添加《cannot-add》失败，请重试”，不出现“已添加”。
- 换回旧的 `RoomChat`、`RoomPlaylist`、`RoomContext` 复跑，按钮选择器临时换回旧的 `title`，两条都失败：
  - 前者：“等待超时（10000ms）：加进房间歌单”，旧代码不发 HTTP；
  - 后者：“等待超时（10000ms）：服务端拒绝后提示失败”。

**验证**：`COREPACK_HOME=/tmp/bt1q-corepack make web-check web-e2e` 本机退出码 0，e2e 87/87。本批不改 Go。

## 批次 137：操作按真实结果收尾（T-WEB-71）（2026-12-25）

**问题**（批次 136 之后的前端扫描，逐条读代码复核）：
- 聊天助手回复途中断线：`onclose` 只重置连接标志，`isLoading` 一直为 true。3 秒后自动重连并提示“已连接到聊天助手”，但输入框与发送键一直灰着，半截回复留在界面上，只能刷新页面。
- 房间歌单点歌：`playRoomItem` 丢掉 `playTrack` 的结果，`RoomPlaylist` 立即提示“正在播放: X”。放不了的歌会先后弹出“正在播放”和“无法播放”。房间聊天与 Bot 页在 T-WEB-38 已经改成等结果。
- 房主解散房间：
  - `RoomView` 在请求前就 `exitRoomMode()`，`disbandRoom` 在 `finally` 里 `resetRoom()`；
  - 接口回 500 时提示失败，但房主已经回到加入页，房间和其他成员都还在；
  - `isManualDisconnectRef` 一直是 true，之后断线不再重连。
- 清空个人播放列表、添加全部失败时只写 `console.error`；同一个文件里的移除与打乱失败时会提示。清除聊天记录在接口回非 2xx 时也没有任何提示。

**改动**：
- `ChatChannel`：
  - 新增 `awaitingReplyRef`（`onclose` 在 `connectWebSocket` 的闭包里，读不到最新的 `isLoading`）与 `finishReply()`；
  - `end`、`error` 与发送时连接已断三处都调用 `finishReply()`；
  - 回复途中断线时收尾，并提示“与聊天助手的连接断开，这条回复没有收完，请重新发送”。服务端只往原来的连接写，写失败就停止生成，已生成的部分存进聊天记录；
  - 清除聊天记录在非 2xx 时走失败提示。
- `PlayerContext.playRoomItem` 返回 `playTrack` 的结果。`RoomPlaylist` 等到开始播放才提示“正在播放”，失败时只剩 `playTrack` 的“无法播放”。
- `disbandRoom` 只在接口成功后 `resetRoom()`；失败时把 `isManualDisconnectRef` 复位再抛出。`RoomView` 在解散成功后才 `exitRoomMode()`；房间解散的广播先到也没关系，两者都可以重复调用。
- `clearPlaylist`、`addAllTracksToPlaylist` 失败时提示“清空播放列表失败”“添加全部歌曲失败”。

**同一次扫描登记、留待后续批次**：
- T-WEB-72：曲库删歌后个人播放列表不刷新；
- T-ROOM-13：重复的 `master_request`；
- T-ROOM-14：房间删歌、排序、授权经 WebSocket，发出就算成功。

**测试**：新增 4 条 e2e，换回旧的 5 个文件复跑全部失败。

| 用例 | 旧代码上的失败 |
|---|---|
| 聊天助手回复途中断线：发出消息、收到半截回复后断开连接，应提示没收完、输入框可用、半截回复消失 | 等待超时：提示回复没收完 |
| 房主解散房间失败：解散接口回 500，应仍在房间里、仍在听歌模式 | `{"joinForm":true,"listening":false}` |
| 房间歌单里点一首放不了的歌（流回 404）：只提示无法播放 | 放不了的歌不应提示正在播放 |
| 清空个人播放列表失败：DELETE 回 500，应提示失败、列表不变 | 等待超时：提示清空失败 |

**验证**：`COREPACK_HOME=/tmp/bt1q-corepack make web-check web-e2e` 本机退出码 0，e2e 91/91。本批不改 Go。

## 批次 138：转码只取第一路音频，带封面的歌不再整首落进一个分片（T-PERF-04）（2026-12-25）

**问题**（批次 137 之后的后端扫描，本机复现）：
- `ProcessToHLS` 的 ffmpeg 参数没有选流，ffmpeg 默认把输入里所有的流都带进输出。
- 上传的 MP3、FLAC 常带内嵌封面（`attached_pic`），这张图会被编码成一路 H.264 视频。HLS 封装器只在视频关键帧处切分片，封面只有一帧。
- 本机 ffmpeg 8.1、生产同样的参数下，带封面的 20 秒 MP3 与 FLAC 都只切出 1 个分片，播放列表是 `#EXT-X-TARGETDURATION:0`、`#EXTINF:0.000011`。
- 渐进式播放要 2 个分片才开播（`progressive_hls.go`），这类歌要等整首转码完才能放。没有封面的同一段音频切出 6 个分片。

**改动**：`ProcessToHLS` 在 `-i` 之后加 `-map 0:a:0 -vn`，只编码第一路音频。本机复测：带封面的 MP3 切出 6 个正常分片，与没有封面时相同。

**测试**：
- 新增 `testffmpeg.SineWaveWithCover(t, ffmpegPath, seconds, ext)`：先生成正弦波，再嵌一张 64×64 的 PNG 作为 `attached_pic`。
- 新增 `TestProcessToHLSIgnoresEmbeddedCoverArt`（`core/audio/ffmpeg_processor_test.go`），`.mp3` 与 `.flac` 两个子测试，各为 20 秒带封面的音频。要求切出 5 个以上分片，且播放列表含 `#EXT-X-TARGETDURATION:4`。
- 改动前先跑了这条测试，失败：“实际 1 个”。

**已存的数据**：批次 138 之前转码、带封面的歌，MinIO 里仍是单分片的流。是否扫描并重新处理要先确认，登记为 T-PERF-D2。网易云歌曲可以删掉后重新转码；本地上传的原文件已删除，只能重传。

**未验证**：
- 生产镜像（alpine 3.20）里的 ffmpeg 6.1 没有实测。`-map`、`-vn` 是 ffmpeg 很早就有的通用选项。
- 网易云的无损 FLAC 是否普遍带封面，没有统计。

**验证**：`GOTOOLCHAIN=local make go-check` 本机退出码 0（含 `go test -race ./...`）。新测试本机实际运行，没有跳过：`-v` 显示 `.mp3`、`.flac` 两个子测试都 PASS。

## 批次 139：从播放列表删歌删掉所有副本，与前端一致（T-REL-33）（2026-12-25）

**问题**（批次 137 之后的后端扫描，已复现）：
- 服务端加歌不去重，两个标签页各加一次，列表里就有两份同一首歌。
- 前端 `removeFromPlaylist` 按“删掉这首的所有副本”算出删除后的列表，并决定接着放哪首；注释里写的是服务端用 `PurgeFromPlaylist`。
- `DELETE /api/playlist` 实际调的是 `cache.RemoveTrackFromPlaylist`，只删第一份。列表 `[X, Y, X]` 删掉 X，界面显示 `[Y]`，下次取回又是 `[Y, X]`。
- 拖动一首已不在列表里的歌（别的标签页刚删过）回 500。

**改动**：
- `DELETE /api/playlist` 改用 `cache.PurgeFromPlaylist`，与曲库删除曲目时同一个函数。不在列表里时也回 200：删除可以重复做。
- 删掉 `RemoveTrackFromPlaylist`。`errNotInPlaylist` 导出为 `ErrNotInPlaylist`，现在只用于移动；`MovePlaylistItemHandler` 收到它时回 404。前端对拖动失败一律提示并重取列表，不用改。

**测试**：
- `cache`：`TestRemoveTrackFromPlaylistMatchesSourceAndID` 改为 `TestPurgeFromPlaylistMatchesSourceAndID`，列表里放两份网易云歌曲 5，删一次两份都没有；再删一次不报错，也不动本地曲目 5。旧数据用例改为调 `PurgeFromPlaylist`。移动不在列表里的歌，断言返回 `ErrNotInPlaylist`。
- `server`：新增 `TestPlaylistDeleteRemovesEveryCopyAndMoveOfMissingSongIs404`。经路由删 `[x, y, x]` 里的 x 应只剩 y，再删一次 200，拖动不在列表里的歌 404。
  - 换回旧的 `playlist_handler.go`、`playlist_cache.go` 复跑失败：删除后实际剩 `[y, x]`。
- `TestPlaylistPutIsRouted` 原来断言移动不在列表里的歌回 500，把这个错误行为锁住了，改为 404。

**验证**：`GOTOOLCHAIN=local make go-check` 本机退出码 0。本批不改前端。

## 批次 140：曲库删歌后重取个人播放列表（T-WEB-72）（2026-12-25）

**问题**（批次 136 之后的前端扫描，已复现）：服务端 `DELETE /api/tracks/{id}` 删曲目时已经 `cache.PurgeFromPlaylist`，把它从主人的播放列表里删掉；前端删除成功后只重取曲库，播放列表面板里还留着这首，下一首照样放到它（流已删，播放报错）。`fetchPlaylist` 只在 PlayerContext 内部用，页面拿不到。

**改动**：
- `PlayerContext` 新增 `refreshPlaylist`：重新取回个人播放列表，供“服务端在别处改过它”的场景调用。
- `MusicLibraryView` 单首删除、批量删除成功后，重取曲库之后再调 `refreshPlaylist()`。删除失败时不调。

**测试**：新增 e2e“曲库删掉一首在个人播放列表里的歌：重取播放列表，面板里不再有它”。桩与服务端一样，删曲目后播放列表里也没有它；断言本地保存的播放列表从 `lib-1,lib-2` 变为 `lib-2`。
- 换回旧的 `MusicLibraryView.tsx`、`PlayerContext.tsx` 复跑失败：等待超时（10000ms）：重取后播放列表只剩 lib-2。

**验证**：`COREPACK_HOME=/tmp/bt1q-corepack make web-check web-e2e` 本机退出码 0，e2e 92/92。本批不改后端。

## 批次 141：听众切到听歌模式后不再另发 master_request（T-ROOM-13）（2026-12-25）

**问题**（批次 136 之后的前端扫描，已复核）：听众点“切换到一起听模式”，`POST /api/rooms/mode` 成功后 `RoomView` 再等 500 ms 经 WebSocket 发一次 `master_request`。服务端 `RoomManager.SwitchMode` 已经在房主正在听歌模式时请他上报一次，于是房主上报两次，每次都转发给所有听歌模式的成员。这是 T-ROOM-07 去掉 `mode_sync` 时留下的：那时模式经 WebSocket 切换，延迟是为了等模式生效。

**改动**：
- `RoomView.handleSwitchMode` 删掉这次延迟请求；`RoomContext` 删掉 `requestMasterPlayback`（唯一调用方）。
- 本页的模式在发 POST 之前就已是听歌模式（`useListenSync.switchMode` 先设 `pendingMode`），服务端更新连接的模式之后才请房主上报，所以房主回的 `master_sync` 不会被本页丢掉。
- 服务端的 `MsgTypeMasterRequest` 客户端入口留给还没刷新的旧页面，记入 T-ROOM-12。

**测试**：新增 e2e“房间听众切到听歌模式：只经 HTTP 切换，不再经 WebSocket 另发 master_request”，切换后等 1 秒，断言本页没有发 `master_request`。服务端切换时请房主上报由 `core/room/listen_sync_test.go` 覆盖。
- 换回旧的 `RoomView.tsx`、`RoomContext.tsx`、`types/index.ts` 复跑失败：不应再发 master_request，实际 1 条。

**验证**：`COREPACK_HOME=/tmp/bt1q-corepack make web-check web-e2e` 本机退出码 0，e2e 93/93。本批不改后端。

## 批次 142：上传请求体封顶（T-SEC-17）（2026-12-25）

**问题**（批次 137 之后的后端扫描，已复现）：
- 曲库上传只按 `Content-Length` 预先检查，封面上传连这个也没有。分块传输的请求没有 `Content-Length`，`ParseMultipartForm` 多大都读完，超出 32 MB 的部分写进临时文件，直到 `ReadTimeout`（300 秒）。
- 曲库上传按单个音频的上限（100 MB）卡整个请求：100 MB 的音频带一张 2 MB 的封面直接回 413，与“单个文件不超过 100 MB”的规则不一致。
- 请求过大按错误文字（`request body too large`）识别，但从来没有设过 `MaxBytesReader`，这条分支走不到。

**改动**：
- 新增 `server/upload_form.go`：`parseUploadForm(w, r, limit)` 先按 `Content-Length` 预检，再用 `http.MaxBytesReader` 封顶，按 `*http.MaxBytesError` 与 `multipart.ErrMessageTooLarge` 回 413，连接问题回 408，其余回 400。曲库上传与封面上传共用，`uploadFormMemory` 移到这里。
- 上限：曲库上传 `maxTrackFormSize` = 音频 100 MB + 封面 10 MB + 字段余量 1 MB；封面上传 `maxCoverFormSize` = 10 MB + 1 MB。单个文件的检查不变。
- 封面上限 `maxCoverFileSize` 放在 `cover_image.go`，原来曲库上传写死 `10<<20`、封面上传另有一个局部常量。
- 封面上传解析失败的文案与状态码随之统一（原来一律 400 “Failed to parse form”）；前端对非 2xx 一律提示上传失败，不用改。
- 专辑上传一次带全部文件，整个请求的上限要先定方案，记为 T-SEC-D3。核对时确认 `/streams/` 不需要登录、网易云转码没有全局并发上限，记为 T-SEC-D4。

**测试**（新增 `server/upload_form_test.go`，请求体按需生成全零数据，不占内存）：
- `TestUploadBodyIsCappedWithoutContentLength`：两个接口各发一个比上限多 16 MB、没有 `Content-Length` 的请求，应回 413，读走的字节不超过上限加 64 KB。
- `TestTrackUploadLimitLeavesRoomForCover`：满额 100 MB 的“音频”带 2 MB 封面，不应被请求上限拒绝，应由内容检查拒为 400。
- 换回旧的 `track_handlers.go`、`cover_image.go` 复跑失败：曲库上传读了 127 MB、回 400；封面上传读了 27 MB、回 400；满额音频带封面回 413。

**验证**：`GOTOOLCHAIN=local make go-check` 本机退出码 0。本批不改前端。

## 批次 143：网易云代理报告失败时按失败处理（T-REL-34）（2026-12-25）

**问题**（批次 137 之后的后端扫描，已复现）：`core/netease` 的 `getJSON` 只在响应解析不了时才看 HTTP 状态。代理的失败响应也是 JSON（限流、风控时 HTTP 200，业务码 -460；或 HTTP 502 带同样的体），解析成功后字段全空：
- 搜索回 `{success: true, data: []}`，前端提示没有找到，不提示失败；
- 用户歌单、昵称查询回 `success: true`，`data` 是代理的错误体；
- 单首详情回“没有这首歌”（`{success: false, data: null}`）。
业务码检查散在 `GetSongURL`、`GetDynamicCover`、`GetLyric`、`songDetail` 的调用方四处，搜索、歌单、用户查询没有。

**改动**：
- `getJSON` 读完响应后先经 `upstreamFailure` 检查：HTTP 状态或响应里的 `code` 不是 200 都返回错误（带路径、状态、业务码与 `msg`/`message`），再解析。响应不是对象时只看 HTTP 状态。
- 删掉四处各自的业务码检查与只为它存在的 `Code`/`Msg` 字段（`LyricResponse.Code` 原样转发给前端，保留）。`songDetail` 不再返回业务码。
- `GetSongDetail` 只在代理正常应答、没有这首歌时返回 `ErrSongNotFound`；代理报告失败是普通错误，`/api/netease/song/detail` 回 500，与批量详情一致。前端不调用单首详情接口。
- 前端：搜索失败显示服务端的“搜索失败，请稍后再试”；绑定账号查不到 UID 的提示不变（原来拿到错误体里没有这个昵称，现在请求失败，两条路径都返回 null）。

**测试**：新增 `TestUpstreamRefusalIsAFailureNotAnEmptyResult`。代理分别以 HTTP 200 与 502 回 `{"code":-460,"msg":"Cheating"}`，搜索应回失败提示，其余 7 个接口应回 500。
- 换回旧的 `client.go`、`song.go`、`lyric.go` 复跑失败 8 处：两种状态下搜索都回成功 0 首；用户歌单、昵称查询回 200 且带错误体；单首详情回 200“没有这首歌”。
- 原有的 netease 测试（业务码 -460 的批量详情回 500、歌词失败保持结构）不改照样通过。

**验证**：`GOTOOLCHAIN=local make go-check` 本机退出码 0。本批不改前端。

## 批次 144：播放列表不再长期缓存（T-REL-35）（2026-12-25）

**问题**（批次 137 之后的后端扫描，已核对代码）：`StreamHandler` 从存储读到的文件一律 `Cache-Control: public, max-age=31536000`，播放列表也不例外。`StreamGet` 的第一级是本地临时目录，那里的播放列表不一定是最终的：
- 转码中途失败（ffmpeg 出错、超过处理时限）时，临时目录里留着没有 `#EXT-X-ENDLIST` 的播放列表；
- 转完但有分片上传失败时，`persistPlaylist` 按不变式不把播放列表存进 MinIO，临时目录里却有完整的一份。
两种情况都靠临时目录 15 分钟后清理、下一次请求重新处理来自愈；可浏览器已把播放列表缓存一年，hls.js 不再请求它，重新处理触发不了。

**改动**：
- `writeStream(w, fileName, data, contentType)` 按文件名决定缓存：播放列表一律 `no-cache, no-store, must-revalidate`，分片照旧长期缓存。播放列表只有几 KB，代价是每次播放多一次小请求。
- 删掉 `immutable` 参数：原来四个调用方三个写死 `true`，渐进式播放列表按“处理是否结束”算，现在都按文件名。`ProgressiveHLSState.IsProcessing` 随之没有调用方（archtest 指出），删掉；两个测试改为看播放列表是否以 `ENDLIST` 结尾。

**测试**：`TestStoredStreamFilesAreServedImmutable` 改为 `TestStoredStreamFileHeaders`：临时目录里的播放列表应为 `no-cache`，分片仍为一年。原测试把播放列表缓存一年当成契约锁住了。
- 换回旧的 `stream_handler.go` 复跑失败：播放列表的 `Cache-Control` 为 `public, max-age=31536000`。

**验证**：`GOTOOLCHAIN=local make go-check` 本机退出码 0。本批不改前端。

## 批次 145：用户名带 @ 的用户可以登录（T-REL-36）（2026-12-25）

**问题**（批次 137 之后的后端扫描，已复现）：注册不限制用户名里的字符，`dj@night` 这样的用户名能注册成功；登录时只要填的内容带 `@` 就只按邮箱查，这些用户永远登录不了（注册时拿到的令牌过期后就再也进不来）。`LoginHandler` 还判断了 `sql.ErrNoRows`，但仓库查不到时返回 nil, nil，这条判断走不到。

**改动**：
- 新增 `AuthHandler.findLoginUser`：带 `@` 时先按邮箱找，找不到再按用户名找；不带 `@` 只按用户名找。某人的邮箱恰好等于别人的用户名时仍按邮箱登录，与原来一致。
- 删掉走不到的 `ErrNoRows` 判断与 `database/sql` 导入。
- `internal/testrepo.Users` 加上 `GetUserByUsername`、`GetUserByEmail`，语义与 MySQL 实现一致（查不到返回 nil, nil）。

**测试**：新增 `server/login_test.go` 的 `TestLoginAcceptsUsernameContainingAt`，覆盖用户名带 `@`、邮箱、普通用户名、邮箱与别人的用户名相同（按邮箱）、密码错误、用户不存在。
- 换回旧的 `auth_handler.go` 复跑失败：用 `dj@night` 登录回 401。
- 起初按惯例写成真实 MySQL 测试（`testmysql.Use`），但这次没有能用的 MySQL：本机 Homebrew 的 `mysqld`（9.4.0 与 8.0.44）因依赖库升级起不来，修复要 `brew reinstall`，改动用户系统，没有做；mac-air 与本机的 Docker 都拉不到 `mysql:8.0` 镜像（镜像源拒绝连接或 503）；neo-hs 连不上。本机临时启动的 colima 已停掉，mac-air 的 colima 也已停掉。本批只改 handler 的查找顺序，仓库层 SQL 不变，所以改用 `testrepo.Users`，本机门禁可以跑到。

**验证**：`GOTOOLCHAIN=local make go-check` 本机退出码 0。本批不改前端。

## 批次 146：删掉前端几处死代码（T-WEB-73）（2026-12-25）

**问题**（批次 136 之后的前端扫描，已逐条复核）：
- `BotView` 的 `NeteaseSong.addedToPlaylist` 只在建对象时写成 false，没有任何地方读。
- `PlayerContext` 给音频元素挂的 `loadstart`、`canplay` 监听只打一行日志。
- `MyRoomList.handleQuickJoin`、`RoomJoin.handleJoin`、`RoomCreate.handleCreate` 的 catch 走不到：`joinRoom`、`createRoom` 把所有错误接住，写进 RoomContext 的 `error`（房间页据此提示）后返回 false / null。快速加入的 catch 里还有一条永远不会出现的“加入失败，请重试”提示，读代码的人会以为失败在这里提示。
- 扫描同时列出的 `MyRoomList.loadMyRooms` 的 catch 走得到（`fetchMyRooms` 在非 2xx 时抛错），保留。

**改动**：删掉上面的字段、监听和三处 catch；三个房间组件去掉 try/finally，按返回值收尾，注释写明失败由房间页按 `error` 提示。行为不变。

**验证**：`COREPACK_HOME=/tmp/bt1q-corepack make web-check web-e2e` 本机退出码 0，e2e 93/93（含“加入房间时取不到房间信息：提示失败、留在加入表单”）。本批不改后端。

## 批次 148：批次 140–145 的独立审查与回归修复（T-WEB-74）（2026-12-25）

**独立审查**：子代理只读审查 `ca90e40..c846e07` 的代码改动（不含文档），逐个区域读调用方。结论：
- 批次 140 有一个回归（下面修复）。
- 批次 141–145 没有发现问题：`master_request` 的删除与服务端 `SwitchMode` 等价；`parseUploadForm` 的上限与 413 判断成立；`getJSON` 的调用方正常响应都是 `code: 200`；全仓只有 `playlist.m3u8` 一个播放列表文件名；`findLoginUser` 删掉的 `ErrNoRows` 判断确实走不到。
- 两处低优先级：`getJSON` 的文档注释还是旧说法；用户歌单在上游失败时提示成“请检查网络连接”。本批一并改掉。

**回归**（已复现）：批次 140 让曲库删歌后重取播放列表。删的若是正在放的歌，取回的列表里没有它，`handlePersonalNext` 找不到当前歌（下标 -1），放完后从第一首放起；顺序播放删掉最后一首时不停，从头再放。从播放列表删歌会走 `playAfterRemoval` 接着放，曲库删除没有这一步。批次 140 的 e2e 删除时没有歌在放，覆盖不到。

**改动**：
- `PlayerContext.refreshPlaylist` 成为“服务端改过播放列表”的唯一入口：取回后，若正在放的歌不在列表里，按 `playAfterRemoval` 的规则接着放（原位置上的那首；随机播放任选；顺序播放删的是最后一首就停）。取回期间换了歌、或在听歌模式下，不动。读状态用 `playerStateRef`，不用渲染时的旧闭包。
- `removeFromPlaylist` 改用 `refreshPlaylist`，删掉本地另算的删除后列表，以服务端取回的列表为准。
- `core/netease/client.go` 的 `getJSON` 注释改成现在的行为。
- `Collections` 取用户歌单先看状态码：上游失败时服务端回 500 纯文本，原来 `response.json()` 抛错后提示“获取歌单失败，请检查网络连接”，现在提示“获取歌单失败”。

**测试**：
- 新增 e2e“曲库删掉正在放的歌：与从播放列表删歌一样接着放它后面的那首，不从第一首放起”。列表是网易云 2、本地 3、网易云 4，在放本地 3（列表中间），在曲库删掉它，应接着放网易云 4。换回批次 140 的 `PlayerContext.tsx` 复跑失败：等待超时，仍在放本地 3。
- 原有 e2e“本地曲目与网易云歌曲 ID 相同时……删的是当前歌时切到下一首”的替身在 DELETE 之后仍返回删除前的列表，与服务端不符（服务端已 `PurgeFromPlaylist`）。原来本地自己算删除后的列表，不受影响；现在以取回的列表为准，替身改成删除后不再返回这首，断言不变。

**验证**：`COREPACK_HOME=/tmp/bt1q-corepack make web-check web-e2e` 本机退出码 0，e2e 94/94。`core/netease/client.go` 只改注释。

## 批次 149：房间删歌、排序、授权改走 HTTP，按结果提示（T-ROOM-14）（2026-12-25）

**问题**（批次 136 之后的前后端扫描，都指出）：房间歌单的删歌、拖动排序和房主授权经 WebSocket 发出，前端随即提示“已移除”“已调整歌曲顺序”“已授权”。服务端 `HandleMessage` 丢掉 `RemoveSong`、`ReorderPlaylist`、`GrantControl` 的错误，失败时什么都不回、不广播；拖动的本地顺序也不回滚，这一页就一直显示一个与服务端不同的歌单。批次 136 已把加歌改成 HTTP，这三个是同类问题。

**改动**：
- 服务端：
  - 新增 `DELETE /api/rooms/{room_id}/playlist?position=&songId=`（`RemoveSongHandler`）与 `PUT /api/rooms/{room_id}/playlist`（`ReorderPlaylistHandler`，请求体 `fromIndex`、`toIndex`、`songId`），都经 `openMember`（成员、房间未解散）。`songId` 必填：新前端总会带上。
  - `cache` 新增 `ErrRoomPlaylistChanged`：删歌时那个位置上没有歌或不是这首、排序时下标越界或不是这首，都包着它返回。`RoomManager` 的 `playlistChangeError` 把它变成给用户看的 `Conflict`（409“歌单已经变了，请按最新的歌单再试”），其余仍是内部错误（500）。没有切歌权限照旧是 403。
  - WebSocket 的 `song_del`、`playlist_reorder`、`grant_control` 分支留给还没刷新的旧页面，记入 T-ROOM-12。
- 前端：
  - `RoomContext.removeSong`、`reorderPlaylist`、`grantControl` 改为 HTTP，返回 `Promise<boolean>`，共用 `sendRoomChange`。删歌、排序失败时重取房间歌单（排序先在本地调整，失败即恢复成服务端的顺序）。授权用已有的 `POST /api/rooms/control`（T-DEAD-04 原把它记为没有调用方）。
  - `RoomPlaylist`、`RoomMembers` 按结果提示成功或失败。成员管理按钮加上 `aria-label="管理 <用户名>"`。

**测试**：
- `server`：新增 `TestRoomPlaylistRemoveAndReorderOverHTTP`，经真实路由与 Redis 走一遍：拖动成功、按过时的歌单拖动 409、越界 409、缺 `songId` 400、按过时的歌单删歌 409、没有权限的成员删歌与拖动 403；房主删歌、授权后成员删歌 200。每一步之后核对歌单。新路由自动进入 `TestRoomRoutesOnlyServeMembers` 的非成员检查。换回旧的四个后端文件复跑失败：拖动回 405。
- e2e：原测试“删除时发送这首歌的位置与 songId”改为检查 `DELETE` 请求的地址、不再发 `song_del`。新增“房间歌单删歌与拖动排序经 HTTP 按结果提示……”（409 时提示失败、重取歌单、恢复顺序；200 时提示已调整；请求体与地址；不经 WebSocket）与“房主给成员授权经 HTTP 按结果提示……”（500 时提示失败、不提示已授权；200 时提示已授权；请求体）。
  - 换回旧的 `RoomContext.tsx`、`RoomPlaylist.tsx`、`RoomMembers.tsx`（只给旧版补上新的 `aria-label`，免得因为找不到按钮而失败）复跑，三个都失败：没有 `DELETE` 请求；等不到失败提示（两个）。

**验证**：`COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make check` 本机退出码 0，e2e 96/96。

## 批次 150：重叠的播放列表重取只采用最后一次（T-WEB-75）（2026-12-25）

**问题**（批次 136 之后前端扫描的未复核项；批次 148 之后删歌、曲库删除都会重取，调用方变多，已复现）：`fetchPlaylist` 谁后到用谁。在曲库页连着删两首：删第一首后的那次重取晚到，带着第二首覆盖掉删第二首后的结果，删掉的歌又回到播放列表，下一首照样放到它。播放器面板在重取期间显示加载动画、看不到行，面板里连删碰不到；曲库页重取期间仍可点删除。

**改动**：`fetchPlaylist` 只采用最后一次请求的结果。被后来的请求取代的那次不改状态，返回最后一次的结果，调用方（`refreshPlaylist` 接着放、打乱后找下一首）都按最新的列表做决定；`isLoadingPlaylist` 只由最后一次收尾。发请求的部分拆成 `requestPlaylist`。

**测试**：新增 e2e“曲库连着删两首：先发的播放列表重取晚到，也不会把删掉的歌放回播放列表”。替身与真实服务端一样按请求到达时的列表应答（在 `delay` 回调里记下快照），删第一首后的那次重取晚 1.5 秒；两次都应答后播放列表应只剩网易云歌曲 4。
- 换回旧的 `PlayerContext.tsx` 复跑失败：播放列表是 `lib-5,short-netease`，删掉的 lib-5 回来了。

**另记**：核对时确认两条 MySQL 连接解读时间的方式不同（`db.DB` 按 UTC，GORM 按进程时区），影响取决于生产的时区设置，记为 T-DB-06 待确认。

**验证**：`COREPACK_HOME=/tmp/bt1q-corepack make web-check web-e2e` 本机退出码 0，e2e 97/97。本批不改后端。

## 批次 151：同一时刻写入的聊天记录按 id 定先后（T-REL-37）（2026-12-25）

**问题**（批次 136 之后后端扫描的未复核项，本批在真实 MySQL 上复现）：房间聊天记录（`GetMessagesWithUser`）与 AI 聊天记录（`GetMessagesBySessionID`）只按 `created_at DESC` 排序，并列时顺序不确定。
- 房间消息按 `LIMIT ? OFFSET ?` 翻页，同一时刻的几条会在相邻两页重复出现、另一条被跳过。
- AI 聊天取最近 50 条再倒回时间顺序；一问一答落在同一秒时可能倒过来，下一轮作为上下文发给模型。

**改动**：两条查询都加 `id DESC` 作第二排序键。`id` 自增，与写入顺序一致。

**测试**：新增 `repository/room_messages_test.go` 的 `TestRoomMessagesWithSameTimeKeepInsertionOrder`：同一时刻写入 first、second、third，每页 1 条读三页，应为 third、second、first。
- 换回旧的 `room_repository.go` 在真实 MySQL 上复跑失败：读到 `[third second third]`。
- AI 聊天表在仓库里没有建表语句（T-DB-04），测试建不出这张表，只改查询。

**验证**：
- mac-air（MySQL 8.0.46 容器 `docker.m.daocloud.io/library/mysql:8.0`，colima）：`TEST_MYSQL_DSN='root:test@tcp(127.0.0.1:13306)/' GOTOOLCHAIN=local go test -race -count=1 ./...` 退出码 0。mac-air 没有 `redis-server`，Redis 测试在那里跳过。
- 本机：`GOTOOLCHAIN=local make go-check` 退出码 0（Redis 测试在本机运行，MySQL 测试跳过）。

**另记**：T-WEB-76（hls.js 致命网络错误无限重试）记为待确认：放弃之后停下并提示还是自动切歌，需要产品选定。

## 批次 152：复核批次 146–150 的两处问题（T-WEB-77）（2026-12-25）

**来源**：批次 146–150（`c846e07..741f95b`）的独立复核子代理。它只读运行了 `go vet`、相关 Go 测试与 `tsc --noEmit`，都通过；指出两处问题，其余部分（房间组件去掉的 try/catch、播放列表重取只采用最后一次、房间删歌排序授权的权限与状态码）没有发现问题。两处都已在本机复现。

**问题与改动**：
1. `refreshPlaylist` 选下一首没扣掉一起被删的歌。播放列表 `[A,B,C,D]` 在放 B，曲库批量删掉 A、B，重取得 `[C,D]`，原来按 B 原来的下标 1 放 D，C 被跳过；顺序播放时 `[A,B,C]` 删 A、B 会直接停下。改为取 B 前面还留在新列表里的歌数作为下一首的位置。`playAfterRemoval` 的参数从 `removedIndex` 改名为 `nextIndex`，与含义一致。
2. 房间歌单拖动排序断网失败：PUT 抛错，随后的重取也失败，界面停在本地乐观排好的顺序上，提示却说“已恢复成最新的歌单”。改为失败时先退回拖动前的歌单，只在期间没收到新歌单时才退，然后重取。提示改为“调整顺序失败，歌单没有改动”。

**测试**：
- e2e 替身（`e2e/harness.mjs`）新增 `fail`：为真时请求以 `InternetDisconnected` 失败，可以是按 URL 与方法返回的函数。应答部分改为具名的 `respond`。
- 新增 e2e“曲库批量删掉正在放的歌和它前面的歌：接着放它后面的那首，不多跳一首”。换回旧的 `PlayerContext.tsx` 复跑失败：放的是 `short-netease`，跳过了 `room-netease`。
- 原有 e2e“房间歌单删歌与拖动排序经 HTTP 按结果提示……”加上断网一步：排序与重取都失败，应退回拖动前的顺序，且重取没有成功。换回旧的 `RoomContext.tsx`、`RoomPlaylist.tsx` 复跑失败：等待超时，仍是拖动后的顺序。

**验证**：`COREPACK_HOME=/tmp/bt1q-corepack make web-check web-e2e` 本机退出码 0，e2e 98/98。本批不改后端。

## 批次 153：所有排序都以 id 收尾，并由 archtest 强制（T-REL-38）（2026-12-25）

**问题**：批次 151 修的是房间与 AI 聊天记录，同类查询还有 7 条：曲库、专辑列表、专辑里的歌（只按 `position`）、两条公告、我的房间。它们的排序键都可能并列，并列时的顺序由执行计划决定。
- 批量上传的一张专辑在同一秒写入，曲库每次刷新顺序可能不同。
- 真实 MySQL 上复现：同一时刻加入的三个房间，“我的房间”按最早加入的在前列出（`[R1 R2 R3]`），与“新的在前”相反。

**改动**：
- 7 条查询都加 `id` 作最后一个排序键（`id DESC`，专辑里的歌是 `at.id`）。`id` 是各表的自增主键，查询本来就读这一列。公告表没有建表语句（T-DB-04），只改查询，`a.id` 已在原查询的列里。
- 新增 archtest `TestSQLOrderEndsWithID`：非测试代码里 SQL 字符串的 `ORDER BY` 子句，以及 GORM 的 `Order("...")` 参数，最后一个键必须是 `id` 或 `<表>.id`。

**测试**：
- archtest 换回旧的四个仓库文件复跑失败，列出全部 7 处（含批次 151 之前的房间消息）。
- 新增真实 MySQL 测试 `TestUserRoomsWithSameJoinTimeKeepJoinOrder`，换回旧的 `room_repository.go` 复跑失败：`[R1 R2 R3]`。
- 曲库、专辑列表、专辑里的歌的查询由已有的 `repository/track_state_test.go` 在真实 MySQL 上执行。

**验证**：
- mac-air（MySQL 8.0.46 容器）：`TEST_MYSQL_DSN='root:test@tcp(127.0.0.1:13306)/' GOTOOLCHAIN=local go test -race -count=1 ./repository/ ./server/ ./internal/archtest/` 退出码 0。
- 本机：`GOTOOLCHAIN=local make go-check` 退出码 0。

**另记**：T-REL-28（重复加入房间写两条成员记录）改为待确认。最早的版本离开后再进会新插一行，生产库多半已有重复的 `(room_id, user_id)`，直接加唯一键会让迁移失败。要先在生产库查重复行。

## 批次 154：本地上传的歌没写进 MinIO 时转码算失败（T-REL-39）（2026-12-25）

**来源**：批次 152 之后的新一轮前后端扫描（两个只读子代理）。后端 5 项、前端 8 项，都不在任务池里。本批起逐项处理：能直接修的按批次实施，需要产品取舍或依赖别的任务的登记为 T-REL-40、T-ROOM-15、T-ROOM-16、T-WEB-78、T-WEB-79、T-WEB-80。

**问题**（后端扫描，已复现）：`persistPlaylist` 在分片不完整、读不到播放列表、播放列表没写进 MinIO 时只记日志，`ProcessWithPipeline` 照样返回成功。本地上传的歌于是记为 `completed`、带着时长，15 分钟内靠本地分片目录还能放，目录清理后永久 404。注释里“播放列表 404 会触发重新处理自愈”只对网易云歌曲成立：本地曲目的源文件转码后就删了，服务端也不重新处理本地流。

**改动**：
- `persistPlaylist` 返回错误，三种情况各有说明。原来第三种（`storeStreamFile` 返回 false）连日志都没有。
- `ProcessWithPipeline` 收到错误时清掉渐进式状态并返回错误。本地曲目经 `finishTrackStream` 走 `failTrack`：状态记为 `failed` 并软删除，曲库里不再多出一首放不了的歌。网易云歌曲照旧：本地分片目录还在时从那里读，清理后由下一次请求重新处理。
- 修正 `server/stream_handler.go` 的 `writeStream` 注释：只有网易云歌曲会重新处理。

**测试**：
- 新增 `TestLocalTranscodeFailsWhenStreamNotPersisted`：真实 ffmpeg 加真实 MinIO，桶名指向不存在的桶，MinIO 拒收每个分片，`done` 应收到错误。换回旧的 `pipeline_processor.go`（及其测试文件，旧版 `persistPlaylist` 没有返回值）复跑失败。
- `TestPersistPlaylistRefusesIncompleteStream` 加上返回值的断言。

**验证**：本机 `GOTOOLCHAIN=local make go-check` 退出码 0。

## 批次 155：聊天消息长度由一处约定，长消息不再让房间连接断开（T-ROOM-17）（2026-12-25）

**问题**（批次 152 之后的后端扫描，已复现）：房间 WebSocket 一帧的读上限是 4096 字节，聊天助手是 8192，两个输入框都不限长度。
- 在房间里粘贴约 1360 个汉字以上的一段话，连接以 1009 断开，`HandleMessage` 收不到这条消息。
- 前端把 1009 当成异常断线，马上重连，用户只看到闪断一下，消息没了也没有提示。

**改动**：
- `model/chat.go` 新增两项：
  - `ChatMessageMaxLength = 2000`：一条聊天消息最多的字符数，房间聊天与聊天助手共用；
  - `ChatFrameMaxBytes`：一帧的读取上限，按上面的字符数算：JSON 转义后最坏 6 字节一个字符，再加 4 KB 外层字段，共 16 KB。
- 两条聊天 WebSocket 的 `SetReadLimit` 都用 `ChatFrameMaxBytes`，删掉 `chat_handler.go` 的 `maxMessageSize`。聊天助手原来 8 KB 约能放 2700 个汉字，现在 2000 个字符的任何写法都放得下。
- 前端 `utils/socket.ts` 新增 `MAX_CHAT_MESSAGE_LENGTH = 2000`，房间聊天与聊天助手的输入框都设 `maxLength`。

**测试**：
- 新增 `core/room` 的 `TestReadPumpAcceptsLongestChatMessage`：经真实 WebSocket 发 2000 个控制字符，每个转义成 `\u0001`，一帧 12072 字节，处理函数要收到完整内容。换回 4096 的读上限复跑失败。
- 新增 `model` 的 `TestChatMessageMaxLengthMatchesFrontend`：读出前端的 `MAX_CHAT_MESSAGE_LENGTH`，与 `ChatMessageMaxLength` 比较。把前端改成 3000 复跑失败。

**验证**：`COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make check` 本机退出码 0，e2e 98/98。

## 批次 156：运维命令删除流目录时不再连带删掉同号开头的其他流（T-REL-41）（2026-12-25）

**问题**（批次 152 之后的后端扫描，已复现）：`1qfm_server minio -d -p streams/1` 调 `DeleteDirectory`。它把参数原样当前缀交给 `ListObjects`，`streams/10`、`streams/123` 也以 `streams/1` 开头，于是一起删掉，最后仍打印“成功删除目录 streams/1 及其下的 N 个文件”。
- T-PERF-D2 的处理方案正是逐首删除网易云流的目录。误删落到本地上传的流上无法恢复：源文件转码后已删除。

**改动**：`DeleteDirectory` 的参数按目录理解，补上结尾的 `/` 再列出对象。空目录名直接拒绝，原来空前缀会列出整个桶。命令行原本已拒绝空前缀，这里兜底。T-PERF-D2 补记：逐首删除前确认部署的是本批之后的版本。

**测试**：新增 `storage/minio_mc_test.go` 的 `TestDeleteDirectoryKeepsSiblingsWithSamePrefix`，用真实 MinIO：写入 `streams/1/` 下两个对象与 `streams/10/`、`streams/123/` 各一个，删除 `streams/1` 后只应删掉前两个；空目录名应被拒绝。换回旧的 `minio_mc.go` 复跑失败：`streams/10`、`streams/123` 都被删掉。这是 `storage` 包的第一个测试。

**另记**：同一命令不带 `-r` 列文件时打印“前缀: …”，但 `ListObjects()` 不接收前缀，列的是整个桶。只影响运维时的输出，没有改。

**验证**：本机 `GOTOOLCHAIN=local make go-check` 退出码 0。

## 批次 157：查公告时数据库出错回 500，不再当成公告不存在（T-REL-42）（2026-12-25）

**问题**（批次 152 之后的后端扫描，已复现）：`GetAnnouncementByID` 找不到时返回 `fmt.Errorf("公告不存在")`，其他错误原样返回，调用方分不开。标记已读、更新、删除共用的 `existingAnnouncement` 对任何错误都回 404“公告不存在”，也不记日志。数据库故障时，用户和运维都以为公告被删了。其他仓库都是找不到时返回 `nil, nil`。

**改动**：
- `GetAnnouncementByID` 找不到（含已软删除）时返回 `nil, nil`，错误带上公告 ID 包装后返回。
- `existingAnnouncement`：出错记日志、回 500“获取公告失败”；nil 回 404。
- `UpdateAnnouncement` 更新后重新读出：原来对 nil 不设防，现在为 nil（期间被删掉）时回 404，免得空指针。
- 顺手把 `announcement_repository.go` 的导入按标准库、本模块分组。

**测试**：新增 `server/announcement_lookup_test.go` 的 `TestAnnouncementLookupFailureIsNotNotFound`：仓库用一个已关闭的 `*sql.DB`，错误是 database/sql 的真实返回。标记已读应回 500。换回旧的两个文件复跑失败：回 404“公告不存在”。找不到时回 404 这条要有公告表才能测，仓库里没有它的建表语句（T-DB-04），没有测。

**验证**：本机 `GOTOOLCHAIN=local make go-check` 退出码 0。

## 批次 158：房间聊天里自己的消息以服务端广播为准（T-WEB-81）（2026-12-25）

**问题**（批次 152 之后的前端扫描，已复现）：前后端对“什么算命令”的判断不一致。
- 前端：以 `/` 开头的一律当命令，不在本地先行显示；收到广播时又滤掉自己发的普通消息，因为已经先行显示过。
- 服务端：只把 `/netease ` 加关键词当搜歌命令，其余都当普通聊天存库，并广播给房间里所有人，含发送者。
- 结果：`/哈哈` 这样的消息别人看得到，自己永远看不到；同一账号在另一个标签页发的消息也被当成“自己的”滤掉。

**改动**：`RoomChat` 不再先在本地显示，也不再过滤自己的消息，一律按服务端广播回来的显示。一条特殊情况与两处判断一起删掉，前端不必再知道哪些内容是命令。自己的消息要等一个往返才出现。

**测试**：新增 e2e“房间聊天里自己的消息以服务端广播回来的为准……”。替身与服务端一样把收到的聊天原样广播回来：
- `/哈哈`、`hello-self` 各应只显示一次；
- 同一账号从另一个标签页发的 `from-other-tab` 也应显示。

换回旧的 `RoomChat.tsx` 复跑失败：等待超时，自己发的 `/哈哈` 没有显示。

**验证**：`COREPACK_HOME=/tmp/bt1q-corepack make web-check web-e2e` 本机退出码 0，e2e 99/99。本批不改后端。

## 批次 159：点当前那首在放与暂停之间切换，不再从头重放（T-WEB-82）（2026-12-25）

**问题**（批次 152 之后的前端扫描，已复现）：曲库卡片、曲目列表项、播放器面板的行、聊天助手的歌曲卡片都显示当前歌在放还是暂停：卡片上是暂停图标和 Now Playing，列表项是暂停图标，歌曲卡片是高亮。点这首都直接 `playTrack`，于是重新加载、进度归零。
- 只有 Bot 页对当前歌另做了判断：在放就提示“播放中...”，暂停中继续播放。两套做法已经分叉。

**改动**：
- `PlayerContext` 新增 `playOrToggle(track)`：是当前歌就 `togglePlayPause`（暂停中从显示的进度继续，音源没挂上时按进度重新加载），否则 `playTrack`。
- 曲库卡片（两处）、`TrackListItem`、`Player` 的播放列表行、`SongCard` 都改用它。
- 统一成“切换”而不是 Bot 页的“在放就提示”：几处显示的就是暂停图标，点暂停图标却提示“播放中”，与图标不符。Bot 页的当前歌也改为 `togglePlayPause`，它另有准备提示与聊天消息，所以保留自己的判断。
- 房间聊天的歌曲卡片与收藏页不显示当前歌的状态，仍是“点了就放这首”，没有改。

**测试**：新增 e2e“曲库里点正在放的那首（显示着暂停图标）：暂停而不是从头重放，再点从原来的进度继续”：放过 1 秒后点 Now Playing，应暂停且进度不归零；再点 Play，应从原来的进度继续。换回旧的 6 个文件复跑失败：等待超时，点了以后仍在放（从头重放了）。

**验证**：`COREPACK_HOME=/tmp/bt1q-corepack make web-check web-e2e` 本机退出码 0，e2e 100/100。本批不改后端。

## 批次 160：删掉暂停中的当前歌，换上的下一首不出声（T-WEB-83）（2026-12-25）

**问题**（批次 152 之后的前端扫描，已复现）：`playAfterRemoval` 不看暂停状态，一律 `playTrack`，默认加载完即出声。昨天听到一半暂停的歌，今天在曲库或播放列表面板里把它删掉，下一首立刻响起来。

**改动**：`playAfterRemoval` 按删除时是否在出声决定。
- 判断依据：`pendingLoadRef.current?.autoplay ?? isPlaying`。还在加载的看加载完要不要出声，否则看是否在放。
- 不出声时用已有的 `autoplay: false`，只换上下一首、加载好。

**测试**：新增 e2e“曲库删掉暂停中的当前歌：换上它后面的那首，但不出声”。在放列表中间的本地歌 3，点曲库卡片暂停（批次 159 起点当前歌是切换），再在曲库删掉它。应换上网易云歌曲 4，1.5 秒后仍未出声。换回旧的 `PlayerContext.tsx` 复跑失败：换上的下一首出声了。

**验证**：`COREPACK_HOME=/tmp/bt1q-corepack make web-check web-e2e` 本机退出码 0，e2e 101/101。
- 第一次完整运行时 e2e 进程因替身的一个偶发竞争退出，重跑 101/101 通过；这个竞争在批次 161 修掉。本批不改后端。

## 批次 161：e2e 替身在关页之后应答请求时不再让整个进程退出（T-TOOL-07）（2026-12-25）

**问题**：批次 160 的一次完整运行中，e2e 进程以 `Fetch.failRequest: Session with given id not found` 退出，重跑 101/101 通过。
- 原因：替身对被拦下的请求调 `Fetch.fulfillRequest` 或 `Fetch.failRequest` 时，不接返回的 promise。
- 用例已经关页时（替身的 `delay` 到期，或关页前一刻才到的请求），会话已不在，CDP 返回错误，未处理的 rejection 让进程退出。
- 是否出现取决于关页与请求的先后，所以偶发。

**改动**：`e2e/harness.mjs` 的三处应答都经新的 `#answerPaused`。页面已关时忽略失败；页面还开着时失败是替身自己的问题，记进 `page.exceptions`，用例照常因页面异常失败，不被吞掉。

**测试**：用临时脚本确定性复现（只放在 `/tmp`，不进仓库）：替身推迟 500 ms 应答，请求发出后 100 ms 关页，再等 1 秒。
- 旧替身出现未处理的 rejection：`Fetch.fulfillRequest: Session with given id not found.`；
- 新替身没有。

**验证**：`COREPACK_HOME=/tmp/bt1q-corepack make web-check web-e2e` 本机退出码 0，e2e 101/101（与批次 160 同一次运行）。

## 批次 162：只发给一个人的房间提示；聊天存不下就不广播（T-ROOM-15）（2026-12-25）

**问题**（批次 152 之后的前后端扫描，已核对）：
- 后端：`SendMessage`、`SendSongSearchMessage` 写库失败只记 Warn，照常广播，返回值永远是 nil。在场的人看得到；之后进房或刷新的人在聊天记录里找不到这条。
- 前端扫描另指出：`/netease` 搜不到或失败时，结果以发起人的身份发成一条聊天并存档，别人看到他“说了”这句。T-REL-20 当时注明“只发给发起人的提示”没有做。

**改动**：
- 新增消息类型 `notice`：只发给房间里的一个人，不存进聊天记录。发送经 `RoomManager.notify`，内部用已有的 `hub.SendToUser`；他已断开时提示作废，记 Debug。
- 搜歌失败、没搜到：只用 `notify` 告诉发起人。搜歌结果存不下：记日志，并提示“搜索结果没有发出去”。
- `SendMessage`、`SendSongSearchMessage`：先存，存下了才广播；存不下返回带上下文的错误。`HandleMessage` 记日志并提示发送者“消息没有发出去”。批次 158 起自己的消息以广播回来的为准，没广播时发送者自己也看不到，所以必须告诉他。
- 前端：`RoomWSMessageType` 加 `notice`；`RoomContext` 收到后弹出提示，不放进聊天列表。还没刷新的旧页面不认识 `notice`，这段时间里搜歌失败时它们不会弹提示。

**测试**：
- 新增 `core/room/chat_send_test.go` 的 `TestChatNotBroadcastWhenNotStored`。聊天记录写进一个连着已关闭连接池的 GORM 仓库，错误是 database/sql 的真实返回；房间与成员仍用内存替身。发送者应收到提示，另一个成员收不到广播。
- `TestFailedRoomSearchDoesNotExposeUpstreamError` 改为 `TestFailedRoomSearchTellsOnlyTheSearcher`：发起人收到不带上游地址的提示，另一个成员什么也收不到，聊天记录为空。
- 换回旧的 `manager.go` 复跑，两条都失败：收到的是 `chat` 广播。
- 新增 e2e“房间里只发给我的提示（notice，如搜歌没结果）：弹出提示，不放进聊天列表”。换回旧的 `RoomContext.tsx` 复跑失败：等待超时，没有提示。

**验证**：`COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make check` 本机退出码 0，e2e 102/102。

## 批次 163：成员切换模式时广播给全房间，成员列表的模式图标跟着变（T-ROOM-16）（2026-12-25）

**问题**（批次 152 之后的前端扫描，已核对）：`SwitchMode` 只改 hub 里那条连接的模式，不告诉别人；前端 `postMode` 只更新 `myMember`。听众切到一起听后，成员列表里他那一行（他自己看到的、别人看到的都一样）还是聊天图标，重连或重进才变。

**改动**：
- 新增消息类型 `member_mode`（`{userId, mode}`）：`SwitchMode` 改完 hub 后经 `broadcastMemberMode` 广播给全房间，包括切换的人自己。
- 前端：`RoomWSMessageType` 加 `member_mode`；它和 join、leave、role_update、grant_control 一样算成员增量，进重连快照期间的重放队列。`applyMemberEvent` 只改 `members` 里那一行，不改 `myMember`：我自己的 `myMember.mode` 仍由 `postMode` 在服务端确认后更新，`roomListenSync` 的副作用依赖整个 `myMember` 对象，不该被广播再触发一次。
- `RoomMembers` 的模式图标加上 `title`（“一起听模式”“聊天模式”），鼠标悬停能看到含义，e2e 也靠它定位。
- 还没刷新的旧页面不认识 `member_mode`，直接忽略，和原来一样。

**测试**：
- 新增 `core/room/listen_sync_test.go` 的 `TestSwitchModeTellsEveryoneTheNewMode`：聊天成员切到一起听，房主、听众和他自己各收到一条 `member_mode {userId:3, mode:listen}`。去掉广播复跑失败。
- `TestListenerSwitchAsksListeningOwnerForState` 断言的是“收到哪些消息”，现在多了 `member_mode`，用 `slices.DeleteFunc` 滤掉后再比。
- 新增 e2e“房间成员切换模式（member_mode）：成员列表里那一行的模式图标跟着变”：打开左栏“成员”标签，先看到房主一起听、我聊天；推一条房主切到聊天的 `member_mode` 后，两行都是聊天。换回旧的 `RoomContext.tsx`（保留新的图标 title）复跑失败：等待超时，房主那一行没变。

**验证**：`COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make check` 本机退出码 0，e2e 103/103。

## 批次 164：AI 聊天的重试取消原来那次回复，重新回答同一条消息；等待提示与重试按钮显示得出来（T-REL-40）（2026-12-25）

**问题**（批次 152 之后的前端扫描，追代码时又发现前端那一半）：
- 服务端：读连接与回复在同一个循环里，回复期间不读。用户点了重试，要等原来那次在 2 分钟上限内回完才被读到；之后再存一份同样的用户消息，再回一遍。聊天记录与发给模型的上下文里这句话都出现两次。
- 前端：服务端开始回复时先发 `start`，前端一收到就把等待指示器（含慢响应提示与重试按钮）藏起来，而第一段正文还没到，流式气泡也不显示。真实环境里从 `start` 到第一段之间界面上什么都没有，`slow`、`timeout` 提示与重试按钮从来显示不出来。

**改动**：
- `ChatMessageRequest` 新增 `retry`：重新回答上一条用户消息，`content` 不用填。
- `WebSocketChatHandler` 把读请求（`readChatRequests`）与回复分开，每次回复是一个 `chatTurn`，在自己的协程里进行，同一条连接上同一时刻只有一次。新请求到达时，`nextTurn` 以 `errSuperseded` 取消还在进行的那次并等它退出，再开始下一次：
  - 被取代的那次不存档、不发 `end` 或 `error`。
  - 重试沿用它已经存下的用户消息，不再存一份。
  - 那次已经结束（用户已经收到 `end` 或 `error`，例如重试与 `end` 擦肩而过）时，重试什么也不做。
- 首段超时提示的协程随回复一起退出，不会晚于下一次的 `start`。
- 历史里按 id 去掉本轮的用户消息，原来只看最后一条。
- 回复期间照样读连接，pong 随时处理，去掉“处理完一条消息后重设读超时”的补丁。
- 连接断开时不取消正在进行的回复，照旧回完、存档，与原来一样。
- 前端 `ChatChannel`：
  - 等待指示器显示到收到第一段正文为止（`isLoading && !streamingContent`）；
  - 重试只发 `{retry:true}`，不改等待状态：若原来那次恰好刚回完，服务端什么也不做，再置成等待的话输入框会一直禁用；
  - 删掉 `isStreaming` 与 `lastMessage`，前者与“已有正文”重复，后者不再需要。
- 兼容：还没刷新的旧页面收到 `start` 后不显示重试按钮，不会发旧式的重试，没有兼容问题。

**测试**：
- 新增 `server/chat_handler_test.go`：
  - `TestChatRetryReplacesTheStalledReply`：模型替身的第一个流式请求一直不回；收到 `timeout` 后发重试。只收到一份新回复，之后 300ms 内没有别的消息。聊天记录是“用户:来首稻香、助手:重试后的回复”，发给模型的上下文里这句只出现一次。
  - `TestChatRetryAfterReplyEndedDoesNothing`：回完后再发重试，没有任何消息，模型只被请求一次，聊天记录不变。
- `chatOnce` 拆成 `dialChat` 与 `readChatUntil`，模型替身新增 `stallFirst`、流式请求计数，并记下最近一次请求发给模型的消息。
- 换回旧的 `chat_handler.go` 复跑（保留新的 `Retry` 字段）：
  - 前一条等满 2 分钟上限才失败（120s）；
  - 后一条收到 “Message content is required”。
- e2e：
  - 三个聊天助手用例的打开步骤收进 `openChat`。
  - 新增“聊天助手的重试：收到 start 后仍显示等待提示……”：收到 `start`、`slow`、`timeout` 后看得到重试按钮，点了只发 `{"retry":true}`，用户消息与重试后的回复各出现一次，输入框恢复可用。
  - 换回旧的 `ChatChannel.tsx` 复跑失败：等待超时，看不到重试按钮。

**验证**：`COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make check` 本机退出码 0，e2e 104/104。

**批次 151–162 的独立审查**（后台子代理，已读结论）：没有高严重度问题，新测试在没有修复时都会失败（两条 MySQL 测试子代理本机跑不了，批次 151、153 在 mac-air 上复现过）。登记 4 条：
- T-WEB-84：批次 159 的回归，“播放”按钮点当前歌会暂停；
- T-DB-07：公告 id 是 UUID，`id DESC` 只保证顺序固定；
- T-TOOL-08：`TestSQLOrderEndsWithID` 的漏报与潜在误报；
- T-WEB-85：房间聊天存不下时草稿丢失。

另有一处注释错误（`core/room/manager.go` 说 ctx 随连接结束，实际传的是 `context.Background()`），下一批顺手改。

## 批次 165：Bot 页与聊天助手的歌曲卡片，在放的当前歌显示暂停（T-WEB-84）（2026-12-25）

**问题**（批次 151–162 的独立审查，已核对）：批次 159 让这两处点当前歌时在放与暂停之间切换（`playOrToggle`、`togglePlayPause`），但它们的按钮始终是播放图标、title“播放”。用户点“播放”，音乐停了。Bot 页原来在放时点它只提示“播放中...”，所以这里是回归。

**改动**：`SongCard` 与 `BotView` 的歌曲按钮在“是当前歌且在放”时显示 `PauseCircle`，title“暂停”；其余情况仍是播放，与曲库卡片、`TrackListItem` 的写法一致。点击行为不变。

**测试**：
- e2e“Bot 页：……当前歌暂停时点播放继续播放”加了一段：继续播放后按钮是“暂停”，点它停下、按钮变回“播放”。
- 新增 e2e“聊天助手的歌曲卡片：是暂停中的当前歌时点播放继续，在放时按钮显示暂停、点它暂停”。`openChat` 新增可选的 `saved`（打开前的个人播放状态）。
- 换回旧的 `SongCard.tsx`、`BotView.tsx` 复跑，两条都失败：等待超时，看不到“暂停”按钮。

**验证**：`COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make web-check web-e2e` 本机退出码 0，e2e 105/105。这批只改前端，没有跑 go-check。

## 批次 166：排序规则看不出最后一个键时判失败；改正两处注释（T-TOOL-08、T-DB-07）（2026-12-25）

**问题**（批次 151–162 的独立审查，已核对）：
- `TestSQLOrderEndsWithID` 有两种漏报：
  - 以 `ORDER BY ` 结尾、排序列靠拼接补上的字面量，正则匹配不上；
  - `Order(变量)` 的参数不是字面量。
  两种都直接放过，规则最该拦的写法反而看不见。另有误报：`FOR UPDATE`、`;` 收尾，以及反引号包着的 `` `id` ``。
- 规则注释写“id（自增主键，与写入顺序一致）”，公告的 id 是 UUID，这个前提不成立。
- `core/room/manager.go` 搜歌处的注释写“ctx 随连接结束”，实际 `room_handler` 给 `ReadPump` 的是 `context.Background()`。

**改动**：
- 规则抽成 `sqlOrderProblems(fset, file)`：
  - 拼接补上排序列、`Order` 的参数不是字面量，都判失败，提示写成一个字面量；
  - 子句可以以 `FOR UPDATE` 或 `;` 结束；
  - 最后一个键可以写成 `` `id` ``。
- 子查询、窗口函数里的 ORDER BY 和链式 `.Order().Order()` 仍会误报，看不出 `xxx.id` 是不是唯一的。仓库里没有这些写法，出现时测试会失败、不会悄悄放过，写进了规则注释。
- 注释改为：id 收尾保证并列行顺序固定，自增表上也与写入顺序一致，公告只保证固定。公告真要按写入先后，需要加一个单调列，要改表，另议。
- 搜歌处的注释改成实际情况：发起人离开后，结果照样广播、存档，只发给他的提示作废。这里不该让 ctx 随连接取消，否则结果会被丢掉，其余成员本来看得到。

**测试**：
- 新增 `TestSQLOrderRuleCatchesHiddenKeys`：在一段手写的 Go 代码上跑规则，应只报不以 id 收尾、拼接、非字面量这三行，其余四种写法放过。
- 去掉新加的两个判失败分支复跑：只报出第 4 行，失败。
- 仓库现有的排序全部通过。

**验证**：`COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make go-check` 本机退出码 0。这批只改 Go 测试与注释，没有跑前端检查。

## 批次 167：加入个人播放列表在服务端查重；收藏页“添加全部”期间禁用按钮（T-WEB-79）（2026-12-25）

**问题**（批次 152 之后的前端扫描，已核对）：
- 去重只看前端渲染时的列表。服务端 `AddTrackToPlaylist` 读出列表、算好位置后直接 `ZAdd`，不查重，读和写也不在一个事务里。
- 收藏页对 300 首的歌单点“添加全部到播放列表”要逐首 POST，期间按钮不禁用、没有进度；再点一次，每首各加两份。
- `SongCard`、`TrackListItem` 的“+”快速双击、两个标签页各加一次，也会加两份。

**改动**：
- `cache.AddTrackToPlaylist` 改用已有的 `playlistStore.update`（WATCH 事务），查重与追加在一个事务里。同一首（来源与 ID 都相同）已在列表里时返回新的 `ErrAlreadyInPlaylist`，不写入，和 `ErrNotInPlaylist` 的用法一样；过期时间与原来一样设 24 小时。
- `POST /api/playlist` 的响应新增 `added`：新加的是 `true`，已在列表里的是 200 加 `false`。旧页面不读这个字段，没有兼容问题。
- 前端 `postPlaylistItem` 返回服务端是否真的加了；`addTracksToPlaylist` 把服务端说已在列表里的也算进“已在列表中”，并重取列表。
- 收藏页“添加全部”逐首请求期间禁用按钮，显示“正在添加…”。
- `PurgeFromPlaylist` 的注释改为：重复是批次 167 之前留下的旧数据（24 小时过期前还在），删除仍删掉所有副本。
- 这批没做批量接口（一个请求加一组歌），登记为 T-PERF-12。

**测试**：
- 新增 `cache` 的 `TestAddTrackToPlaylistKeepsOneCopy`：
  - 再加网易云歌曲 5 返回 `ErrAlreadyInPlaylist`；ID 相同的本地曲目 5 与它是两首；
  - 8 个协程同时加本地曲目 9，只成功一次，列表里只有一份。
- 新增 `server` 的 `TestAddToPlaylistTwiceKeepsOneCopy`：两次都是 200，`added` 依次为 true、false，列表里一份。
- 三个故意制造重复的已有测试（`TestPurgeFromPlaylistMatchesSourceAndID`、`TestPlaylistDeleteRemovesEveryCopyAndMoveOfMissingSongIs404`、`TestDeletedTrackLeavesOwnersPlaylist`）改用 `ReplacePlaylist` 写入旧数据，测的仍是删除时删掉所有副本。
- 换回旧的 `playlist_cache.go`（只补上 `ErrAlreadyInPlaylist` 变量）与 `playlist_handler.go` 复跑，两条都失败：再加时返回 nil，响应里没有 `added`。
- 新增 e2e“收藏页‘添加全部’……”，是收藏页的第一个 e2e：替身后端逐首加入、每首慢 300ms，第二首回 `added:false`。检查期间按钮禁用、再点不会再发，提示“已添加 1 首到播放列表，1 首已在列表中”，一共只 POST 两次。复跑了两次：
  - 两个文件都换回旧版本：按钮没有禁用，失败；
  - 只换回旧的 `PlayerContext.tsx`：提示里按 2 首新加算，失败。

**验证**：`COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make check` 本机退出码 0，e2e 106/106。

## 批次 168：房间聊天没发出去时把原文放回输入框（T-WEB-85）（2026-12-25）

**问题**（批次 151–162 的独立审查，已核对）：批次 162 起，聊天存不进聊天记录时不广播，只给发送者一条“消息没有发出去”的提示。但发送时输入框已经清空，而自己的消息以广播为准（批次 158），界面上没有残留可以复制，最长 2000 字要整段重打。

**改动**：
- 提示的数据定成 `room.NoticeData{content, draft}`。`notify` 改为接收它，四处调用都改了。只有“消息没有发出去”这一处填 `draft`，内容是没发出去的原文。
- 前端 `RoomContext` 收到带 `draft` 的 `notice` 时，照旧弹提示，再派发 `room-chat-draft` 事件，沿用 `room-chat-message` 的做法。
- `RoomChat` 收到后把原文放回输入框；已经在打下一条时不覆盖。
- 旧页面不读 `draft`，和原来一样只弹提示。

**测试**：
- `TestChatNotBroadcastWhenNotStored` 加了一条断言：提示带着原文 hello。换回旧的 `manager.go` 复跑失败：提示里没有 `draft`。
- 新增 e2e“房间聊天没发出去（notice 带着 draft）……”：发出一条后输入框清空，收到带原文的提示后放回输入框；改打下一条时再收到提示，不覆盖。换回旧的 `RoomContext.tsx`、`RoomChat.tsx` 复跑失败：等待超时，输入框没有放回原文。

**验证**：`COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make check` 本机退出码 0，e2e 107/107。

## 批次 169：启动时为已有的本地分片目录重新安排清理（T-REL-16）（2026-12-25）

**问题**（批次 63 审查指出，已核对）：转码的本地分片目录靠 `time.AfterFunc` 在 15 分钟后清理，定时器只在进程里。重启后，重启前刚转完的歌的目录一直留在磁盘上，一直被 `StreamGet` 当作第一级缓存读到；内容是对的，只是不再过期，磁盘越积越多。

**方案取舍**：任务里原来的建议是启动时清空 `<StaticDir>/transcode`，前提是先确认生产的 `static/` 是不是持久卷、有没有别的进程共用。改为按修改时间重新安排：
- 只删超过保留期没有再写入的目录；
- 正在写的目录修改时间是新的，不会被删；
- 刚转完的照样保留 15 分钟，继续当第一级缓存。
这样不依赖那个前提，用的也是原来那一套定时器加 `whenIdle`，没有第二种清理机制。

**改动**：
- `StreamProcessor.RearmTempCleanup`：列出磁盘上的流目录（`tempStreams`，父目录由 `tempDir(LocalStream(0))`、`tempDir(NeteaseStream(0))` 推出，不另写一份目录布局；名字不是数字 ID 的跳过，例如 `netease` 那一层）。按目录及其文件最新的修改时间（`lastWrite`）算剩余保留期，交给 `cleanTempAfter`；已过期的立即删。
- `scheduleTempCleanup` 改为调用 `cleanTempAfter(key, tempTTL)`。
- `server.go` 创建流处理器后调用一次。
- 部署前的 `<StaticDir>/temp/streams/` 仍然不读、不删，可以手动删除。

**测试**：
- 新增 `TestRearmTempCleanupAfterRestart`：
  - 一小时前写完的本地曲目 5 的目录立即删；
  - 刚写完的网易云歌曲 7 的目录在保留期内还在，到期后删；
  - 名字不是数字的目录不动。
- `TestTempCleanupSkipsStreamBeingReprocessed` 里同样的“等目录被删”循环改用新的 `waitRemoved`。
- 把 `RearmTempCleanup` 改成空函数复跑失败：一小时前写完的目录没有清理。

**验证**：`COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make go-check` 本机退出码 0。这批只改后端，没有跑前端检查。

## 批次 170：`/static` 只提供封面（T-SEC-16）（2026-12-25）

**问题**（批次 169 之后的扫描，已核对）：`StaticHandler` 把 `/static/` 后面的路径原样当作 MinIO 对象名读出来返回，不用登录。桶里除了封面，还有：
- 私有曲目的流分片（`streams/<id>/`）；
- 早年上传的音频原文件（`audio/`，2025-06 之前 `file_path` 记的是 `/static/audio/<文件名>`）。
扫描子代理用本机 MinIO 和真实的 `NewStaticHandler` 跑过，`/static/streams/7/segment_000.ts` 不带令牌回 200、3 MB。`/streams` 本身也不要求登录（T-SEC-D4，待确认），但这条旁路在 `/streams` 将来加上登录后照样能绕过去。

**谁还读 `/static`**：
- 现在生成的 `/static/` 地址只有封面（`newCoverObject`，`/static/covers/<uuid>.<ext>`）。
- 历史上还有两种：`/static/audio/<文件名>`（`file_path` 列已删）、批次 42 之前的 `hls_playlist_path`（`/static/streams/<文件名>/playlist.m3u8`）。T-DB-02 已核实前后端都不读后者，`web/ui/e2e/run.mjs` 第 1532 行附近的专辑用例断言前端不请求 `/static/`。
- 仓库里没有别的读取方。

**改动**：
- `ServeHTTP` 先 `path.Clean`，再只放行 `covers/` 前缀，其余回 404。拼 `..` 绕不过去，gorilla/mux 也会先清理路径重定向。
- `covers/` 前缀定成 `coverObjectPrefix`，`newCoverObject` 与 `/static` 共用。
- T-SEC-D4 补上扫描的新证据：本地私有曲目按自增 ID 不登录就能经 `/streams/` 下载。“本地流按主人或房间成员授权”作为③，与②一起定。

**测试**：
- 新增 `TestStaticServesOnlyCovers`：桶里放一个流的播放列表、一个音频文件，经 `/static` 请求都回 404，`/static/covers/../streams/...` 也是。
- 换回旧的 `static_handler.go` 复跑失败：回 200 和播放列表内容。
- 已有的三条封面测试照常通过。

**验证**：`COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make go-check` 本机退出码 0。这批只改后端，没有跑前端检查。

## 批次 171：网易云只给试听片段时不当整首处理（T-REL-43）（2026-12-25）

**问题**（批次 169 之后的扫描，已核对）：
- 没配 `NETEASE_COOKIE`（代码支持这种模式，只打一条 Warn）、cookie 过期或账号不是会员时，会员歌的 `/song/url/v1` 返回约 30 秒的试听片段，`data[0].freeTrialInfo` 不为 null。
- `GetSongURL` 只取 `url`，片段被当整首下载、转码、持久化进 MinIO。`processNetease` 看到流已存在就跳过处理，之后这首歌一直只放约 30 秒；换上有效的 cookie 也不再重新处理，界面上的时长却按整首显示。
- Context7 核对了上游代理（NeteaseCloudMusicApi Enhanced）：`data[0]` 是 `{id, url, type, level, freeTrialInfo, fee}`。它自己的“解灰”逻辑也按 `freeTrialInfo !== null` 判断歌曲被限制。

**改动**：`GetSongURL` 读 `freeTrialInfo`（`json.RawMessage`，不依赖它的具体结构）。不为空、不为 null 时返回 `errTrialOnly`，与地址为空（版权限制）一样：不下载、不转码、不缓存，前端照现有的“无法播放”处理。

**取舍**：另一种做法是照样播放片段，只是不持久化。那要改流水线的持久化步骤，片段放完就停，界面上的时长仍是整首，用户会以为放坏了。按“放不了”处理与版权受限的歌一致，所以选它。要播放试听片段的话，另开任务。

**已经缓存的片段**：代码认不出哪些已持久化的流是片段。知道是哪首时，用 `1qfm_server minio -d -p streams/netease/<id>` 删掉，下次点播重新处理（`DeleteDirectory` 递归删除，批次 156 有测试）。Redis 里的分片缓存最多再留 30 分钟。

**测试**：
- 新增 `TestGetSongURLRejectsTrialClip`：替身上游对歌曲 1 返回带 `freeTrialInfo` 的片段，应得到 `errTrialOnly`；歌曲 2 的 `freeTrialInfo` 为 null，照常返回地址。
- 去掉新加的判断复跑失败：拿到的是片段的地址。

**验证**：`COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make go-check` 本机退出码 0。这批只改后端，没有跑前端检查。

## 批次 172：收藏页取回全部网易云歌单，不再只有前 30 个（T-WEB-86）（2026-12-25）

**问题**（批次 169 之后的扫描，已核对）：`UserPlaylists` 请求 `/user/playlist` 只带 `uid`。上游的 `limit` 默认 30，Context7 核对了 NeteaseCloudMusicApi 文档：“limit : 返回数量 , 默认为 30；offset : 偏移数量，用于分页”。自建与收藏的歌单在同一个列表里，歌单超过 30 个的用户，后面的在收藏页永远看不到。前端不分页。

**改动**：
- `UserPlaylists` 按 `limit=30`（文档里的默认值，不会撞上上游可能有的上限）、`offset` 逐页取，`playlist` 按顺序拼起来；其余字段照第一页，`more` 存在时改为 false。
- 是否还有下一页：响应里有布尔的 `more` 就按它（文档没写这个字段，现有测试的替身带着它）；没有时按这一页是否取满。
- 最多 30 页（900 个歌单），超出时记 Warn。
- 没有歌单的用户照样得到 `playlist: []`，第一页没有 `playlist` 时原样返回。
- 前端照旧读 `data.data.playlist`，不改。

**测试**：
- 新增 `core/netease/collections_test.go`：
  - `TestUserPlaylistsFetchesEveryPage`：替身按 `limit`、`offset` 分页，共 65 个歌单，带 `more` 与不带 `more` 两种。都应按顺序拿到 65 个、请求 3 页，其余字段照第一页。
  - `TestUserPlaylistsWithoutAnyKeepsEmptyList`：没有歌单时是空数组。
- 已有的 `TestUserQueriesForwardTheUpstreamBody`（单页时原样转发）照常通过。
- 换回旧的 `collections.go` 复跑失败：只拿到 30 个，查询只有 `uid=42`。

**验证**：`COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make go-check` 本机退出码 0。这批只改后端，没有跑前端检查。

## 批次 173：批次 163–168 独立审查的跟进（2026-12-25）

**审查结论**（后台子代理，在独立的临时 worktree 里跑）：
- 没有高严重度问题。
- chat_handler 没有死锁、协程泄漏或重复 `end`；断线后回复照样回完、存档；`-race -count=30` 干净。
- 新测试在没有修复时都会失败。
- 列出 7 条低严重度问题。

**修了的**：
- **回复里的 panic 让整个进程退出**（批次 164 的回归）：原来回复跑在 net/http 的连接协程里，有它的 recover 兜底；批次 164 起回复在自己的协程里，没有。现在 `nextTurn` 的回复协程 recover：记日志（带堆栈），给用户一条固定的错误，连接照常可用。
- **读超时**：主循环取消上一次回复、等它退出期间，读协程阻塞在交请求那一步，pong 没人处理。那次回复正在搜歌这类取消不掉的阶段时，读超时可能过期，下一次读直接失败、断开连接。现在交出请求后重设读超时。
- **`TestChatRetryReplacesTheStalledReply` 偶发卡 120 秒**：重试到达时第一次回复的请求还没到替身，重试那次就成了“第一个”被卡住。现在等 `llm.streams` 为 1 再发重试。
- **`TestAddTrackToPlaylistKeepsOneCopy` 的判别力**：并发写入的项 JSON 完全相同，在有序集合里合并成一个成员，看不出重复。现在每个协程的标题不同。换成“先查重、再非事务 `ZAdd`”的错误实现跑 10 次，7 次失败；原来审查子代理跑 3 次，有 1 次漏过。
- **连发两条都没发出去时第二条的原文丢了**：现在输入框里已经有字时接在后面，不覆盖也不丢。e2e 改为断言“下一条”后面接着原文。换回上一版 `RoomChat.tsx` 复跑失败。
- **审查顺带指出的已有问题**：`ChatChannel` 回复途中断线后提示“请重新发送”，注释写“写失败就停止生成”。实际上 `MusicAgent.ChatStream` 遇到回调错误会继续生成，回复完整存档，照提示重发会在记录里多一份。改正注释，提示改为“完整的回复会存进聊天记录，重新打开聊天助手即可看到”。e2e 断言的“这条回复没有收完”没变。

**没改的，原因**：
- **格式不对的请求，错误会插进正在进行的回复中间**：官方页面只发非空内容或 `{retry:true}`，触发不了。要排在当前回复之后发，主循环就得等回复结束，那样又读不到重试。只有别的客户端会遇到，记在这里。
- **加歌在高并发下可能失败**：写进 T-PERF-12，批量接口一并消除。
- **收藏页 `addingAll` 全组件共用**：添加期间打开别的歌单，按钮也禁用。这是有意的，同一时刻只跑一批。
- **手机端切走聊天标签时提示到达**：`RoomChat` 已卸载，草稿只剩提示。提示在发送后一个往返内就到，切标签正好落在这个窗口里的可能很小。
- **房间的 `ReadPump` 同样没有 recover**：改动前就存在，登记为 T-REL-44。

**测试**：
- 新增 `TestChatReplyPanicOnlyFailsThatReply`：仓库第一次存消息时 panic，应收到固定的错误文案，下一条照常回答。换回上一版 `chat_handler.go` 复跑，整个测试进程以 `panic: 存消息时出了意外` 退出。
- `dialChat` 的仓库参数放宽为 `repository.ChatRepository`。

**验证**：`COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make check` 本机退出码 0，e2e 107/107。

## 批次 174：专辑页“创建”只建一个，封面上传失败时不建（T-WEB-87，2026-12-25）

**问题**（扫描子代理的发现 #4）：
- 提交按钮只在上传封面期间禁用。专辑请求进行中再点一次，或没选封面时连点，会建出两个同样的专辑。
- 选了封面但上传失败时，`handleCoverUpload` 提示失败后返回 `null`，`handleCreateAlbum` 照样建出一个没有封面的专辑，紧接着提示“专辑创建成功”。

**改动**（`web/ui/src/components/views/AlbumsView.tsx`）：
- `isUploadingCover` 换成 `isSubmitting`，覆盖上传封面加创建专辑的整个过程。期间提交按钮禁用，显示“创建中…”。按钮禁用后回车也不会隐式提交。
- `uploadCover` 失败时抛错。`handleCreateAlbum` 接到后提示“封面上传失败，专辑没有创建，请重试”，然后返回，不发 `POST /api/albums`。表单、已选封面和填好的字段都留着，可以直接再点“创建”。

**测试**：新增 e2e“创建专辑：封面上传失败时不建专辑、表单原样留着；专辑请求还没回来时再点‘创建’也只建一个”。流程如下：
1. 第一次上传封面返回 500，检查 0 次 `POST /api/albums`，表单与已选封面都在。
2. 第二次上传成功。专辑请求晚 800ms 应答，期间断言按钮禁用、显示“创建中”，再点一次。
3. 最后检查只有 1 次 `POST /api/albums`、2 次封面上传，并进入新专辑页。

**复跑**：
- 换回上一版 `AlbumsView.tsx`：卡在第一步，没有“专辑没有创建”的提示，接着就建出了专辑。
- 只把提交按钮改回不禁用：失败在“专辑请求进行中提交按钮应禁用”。

**验证**：`COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make web-check web-e2e` 本机退出码 0，e2e 108/108。

## 批次 175：运维命令行 `minio` 的列表、统计、目录树按 `-p` 递归列出；`netease` 接上 `-l`/`-o`（T-TOOL-09，2026-12-25）

**问题**（扫描子代理的发现 #9，已在真实 MinIO 上对照确认）：
- `1qfm_server minio -p music/`：前缀不起作用，只列得到桶顶层，把 `music/`、`streams/` 当成 0 字节的文件列出。
- `-s` 同样不递归：5 个对象、3.75 MB 的桶报成 3 个对象、1.25 MB，扩展名统计是“txt 1、unknown 2”。
- `-r -p music/`：`printDirectoryStructure` 用“目录名以前缀开头”过滤，`music` 不以 `music/` 开头，被跳过，直接放在 `music/` 下的 `a.mp3` 一个也没打印。
- 示例里的组合 `-p music/ -s -r` 走 else-if，只执行 `-r`。
- `netease` 的 `-l`/`-o` 声明了但没用，搜索固定取 5 条、偏移 0。`fmt.Scan` 的错误被忽略。

**改动**：
- `storage/minio_mc.go`：
  - 删掉 `ListObjects`、`GetBucketStats`（返回 `map[string]interface{}`）、`PrintBucketStats`、`ListObjectsRecursive`、`printDirectoryStructure`、`getFileExtension`；
  - 只留 `Objects(prefix)`：递归、带前缀，列出一次；
  - `DeleteDirectory` 复用 `Objects`，返回删了几个，不再自己往标准输出打印。
- `cmd/minio.go`：
  - 概况总是打印，`-s` 加上扩展名统计，`-r` 加上目录树，两者都没给时逐个列出文件；
  - 渲染函数写到 `cmd.OutOrStdout()`；
  - 扩展名改用 `path.Ext`，目录名里的点不再算进扩展名；统计多的在前，输出稳定；
  - 目录树按键排序后逐级比较上一项的目录，每级目录只打印一次。
- `cmd/netease.go`：
  - 搜索用 `-l`/`-o`，默认 10/0，即 flag 原本声明的默认值；
  - 输入不是有效编号时返回错误（退出码 1），原来打印后退出码 0；
  - 合并两段拼歌手名的代码为 `artistNames`。

**测试**：
- `storage`：新增 `TestObjectsListsNestedObjectsUnderPrefix`（真实 MinIO）。键放在以测试名开头的目录下，共用 MinIO 时不受别的测试影响。`TestDeleteDirectoryKeepsSiblingsWithSamePrefix` 增加断言删除个数为 2。
- `cmd`：新增 `TestWriteTreeShowsEveryObjectUnderItsDirectory`、`TestWriteTypeStatsCountsFileExtensions`。
- **新旧对照**：新旧两个二进制，对同一个临时 MinIO（5 个对象，带子目录）分别跑 `-p music/`、`-s`、`-r -p music/`、`-p music/ -s -r`，结果见上面的“问题”。新版四种都正确，`-d -p streams/1` 删 2 个，重复删报“为空或不存在”。
- `netease` 用本地替身服务记录请求：`-l 7 -o 14` 发出 `limit=7&offset=14`，不给时是 `limit=10&offset=0`。

**验证**：`GOTOOLCHAIN=local make go-check` 本机退出码 0。

## 批次 176：上传表单的“取消”真的中止上传；专辑上传在客户端断开后照样把建好的曲目加进专辑（T-WEB-88，2026-12-25）

**问题**（扫描子代理的发现 #8）：两个上传表单的“取消”都只调用 `onCancel`，父组件把表单关掉，`fetch` 照样传完。过一会儿弹出“歌曲上传成功”，`onUploadSuccess` 又重取一次列表。曲库页顶栏的“取消上传”同样只是关掉表单。

**改动**：
- 新增 `web/ui/src/hooks/useAbortableUpload.ts`，曲库上传与专辑上传共用：
  - `begin()` 返回交给 `fetch` 的 `signal`；`abort()` 中止；
  - 表单卸载时也中止，覆盖“取消”按钮、顶栏的“取消上传”、离开页面三条路径。
- 两个表单的“取消”先中止再关掉表单。`fetch` 带上 `signal`，被中止时只提示“已取消上传”，不提示失败，也不调用 `onUploadSuccess`。
- **服务端**（`server/album_handler.go`）：
  - 前端真的中止之后，专辑上传会出现新的半途状态：文件已经传完、曲目已建好，客户端这时断开，`AddTracksToAlbum(r.Context(), …)` 因 ctx 已取消而失败，这几首只留在曲库里、不在专辑里；
  - 改为 `context.WithoutCancel(r.Context())`；
  - 曲库上传在表单读完之后不用请求的 ctx，本来就会处理完。

**中止的边界**：
- 文件传完之前中止，服务端收不到完整的表单，什么也不建。
- 已经传完、服务端正在处理（转存封面、建记录，通常不到一秒）时中止，服务端照样处理完，这首歌会出现在曲库或专辑里，前端提示的仍是“已取消上传”。
- `fetch` 拿不到上传进度，前端分不清这两种情况，这里记下这个窗口。

**测试**：
- 新增 e2e“上传进行中点‘取消’中止请求……（曲库上传与专辑上传）”：
  - 替身上传接口晚 1.5 秒应答。点上传，等请求发出，再点取消；
  - 断言出现“已取消上传”；2 秒后没有“歌曲上传成功”，也没有重取列表；
  - 替身到点应答时 CDP 报 `Invalid InterceptionId`，每个表单恰好一次，证明请求真的被中止了，不只是界面关掉。
- 新增 `TestAlbumUploadFinishesAfterClientLeaves`：替身专辑仓库在查过专辑后取消请求的 ctx，`AddTracksToAlbum` 与 MySQL 仓库一样在 ctx 取消时失败。为此新增 `postAlbumTracksWithContext`。

**复跑**：
- 换回上一版的两个表单：等不到“已取消上传”，超时失败。
- 换回上一版 `album_handler.go`：500 “Failed to add tracks to album”，曲目没加进专辑。

**验证**：`COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make check` 本机退出码 0，e2e 109/109。

## 批次 177：个人资料页显示已保存的网易云绑定，取消编辑回到已保存的值（T-WEB-89，2026-12-25）

**问题**（扫描子代理的发现 #6）：
- 简化视图的网易云两栏 `value={editForm.…}`，不分是否在编辑。没进过编辑时 `editForm` 是初始的空串，绑定了也显示空；改了一半点取消，又显示改了一半的值。完整档案视图写的是 `isEditing ? editForm.x : 已保存的值`，两个视图不一致。
- `handleCancelEdit` 不清 `validationErrors`，“绑定网易云账号时UID为必填项”退出编辑后还挂着。
- 完整档案的“已绑定网易云账号”只看 `neteaseUsername`。用户名是选填、UID 才是必填，只填了 UID 的用户看不到已绑定。收藏页的判断是两者有一个就算。

**改动**（`ProfileView.tsx`）：
- 新增模块级的 `profileForm(user)`，按资料生成可编辑字段。`startEditing` 用它填表。
- 渲染时 `shown = isEditing ? editForm : profileForm(currentUser)`，两个视图的网易云两栏都读 `shown`。原来完整档案里两个各写一遍的三元表达式没有了，`neteaseUsername` 这个局部变量也删掉了。
- `neteaseBound` 按用户名或 UID 判断，与收藏页一致。
- 取消时清掉校验错误。

**测试**：新增 e2e“个人资料页：没在编辑时网易云两栏显示已保存的绑定……”，资料只有 UID 123，没有网易云用户名。
1. 简化视图的 UID 栏是 123。
2. 进入编辑，填网易云用户名、清空 UID，点保存，出现“UID 必填”。
3. 点取消，两栏回到 `['', '123']`，校验错误消失。
4. 完整档案显示 123 与“已绑定网易云账号”。

**复跑**：
- 上一版：卡在第 1 步，UID 栏是空的。
- 只去掉“取消时清校验错误”：失败在“取消编辑后不应还挂着校验错误”。
- 只把已绑定改回只看用户名：失败在最后一步。

**验证**：`COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make web-check web-e2e` 本机退出码 0，e2e 110/110。

## 批次 178：登录时邮箱、用户名两个候选都试，谁的密码对上就是谁（T-SEC-17，2026-12-25）

**问题**（扫描子代理的发现 #5）：批次早先的修复让带 @ 的登录名“先按邮箱找，找不到再按用户名找”。但找到了邮箱对应的用户就不再看用户名：用户 2 的邮箱是 `carol@example.com`，用户 3 的用户名恰好也是它，用户 3 用自己的密码登录，查到的是用户 2，密码对不上，回 401，永远登录不了。注册既不限制用户名里的字符，也不查用户名是否等于别人的邮箱。

**改动**：`findLoginUser(name)` 换成 `loginUser(name, password)`，把密码校验并进查找：
- 带 @ 时依次试邮箱、用户名，第一个密码对得上的候选就是登录的用户；
- 不带 @ 时只按用户名；
- 两人密码相同时仍按邮箱，与原来一致；
- 最坏情况多做一次 bcrypt 校验。

**测试**：`TestLoginAcceptsUsernameContainingAt` 改为：
- 用户 3 的密码不同（`pw3`），新增用 `pw3` 登录得到用户 3，用错误密码得到 401；
- 新增用户 4、5（4 的用户名等于 5 的邮箱、密码相同）：登录得到 5，即按邮箱。

换回上一版 `auth_handler.go` 复跑，失败在“用 carol@example.com 登录：401、用户 0，want 200、用户 3”。

**验证**：`GOTOOLCHAIN=local make go-check` 本机退出码 0。

## 批次 179：用户资料字段超出列宽时回 400、输入框按列宽截断（T-WEB-90，2026-12-25）

**问题**（扫描子代理的发现 #7）：注册、改资料、绑定网易云三个接口不查长度，超出 `users` 表列宽的值直接交给 MySQL。严格模式下报 Error 1406，接口回 500，前端只显示“更新失败，请重试”；非严格模式下截断后保存。前端输入框也没有 `maxLength`。

**改动**：
- 新增 `server/user_fields.go`：
  - 列宽常量 `maxUsernameLength` 等五个，取自 `db/database.go` 的建表语句，`VARCHAR` 按字符计；
  - `tooLongField(fields ...userField)` 用 `utf8.RuneCountInString` 计长度，返回第一个超长字段的提示（`<字段> is too long (at most N characters)`），字段名取请求体的 JSON 键。
- `RegisterHandler` 查用户名、邮箱、手机；`UpdateUserProfileHandler` 查五个字段；`UpdateNeteaseInfoHandler` 查两个网易云字段。超长回 400。
- 前端新增 `utils/userFields.ts` 的 `USER_FIELD_MAX_LENGTH`（与服务端一致，注释互相指向）：
  - 注册表单的 3 个输入框、个人资料两个视图的 10 个输入框加上 `maxLength`；
  - 注册页本来就显示服务端的错误文字，超长时能看到是哪个字段。

**测试**：
- `TestTooLongFieldCountsCharacters`：100 个汉字（300 字节）不超长；提示文案固定。
- `TestTooLongUserFieldsAreRejectedBeforeSaving`：三个接口各发一个超长字段，应回 400 并指明字段。用 `testrepo.Users`，它的写方法被调用即 panic，所以这条测试同时证明超长的值没有走到仓库。换回上一版的两个 handler 复跑，在仓库调用处 panic，FAIL。
- `TestUserFieldsUpToColumnWidthAreSavedLongerAreRejected`（真实 MySQL）：
  - 每个字段写到列宽为止（用户名 100 个汉字、网易云用户名 255 个汉字）都能照常保存、读回一致；多一个字符回 400；
  - 列宽比常量窄时，写到上限那一步就会失败，这条测试把常量和建表语句绑在一起。
  - **本机没有跑**：本机 `mysqld` 因为 Homebrew 的 abseil 版本不匹配起不来；Docker 守护进程没开，启动 colima 要起虚拟机，没有擅自启动；`neo-hs` 连不上。这条测试在 CI（`TEST_MYSQL_DSN`）里会跑。“原来回 500”是按 MySQL 严格模式的行为推断的，没有在本机复现。
- 新增 e2e“注册与改资料的输入框按 users 表的列宽截断……”：注册页三个输入框、改资料的 UID 输入框，输入超过上限 10 个字符后，值的长度等于上限。换回上一版的两个表单复跑，失败在“#usernameReg 应截断到 100 个字符，实际 110”。

**验证**：`COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make check` 本机退出码 0，e2e 111/111。真实 MySQL 的那条测试在本机被跳过（见上）。

## 批次 180：房间里一条消息处理时 panic 只让这一条失败（T-REL-44，2026-12-25）

**问题**（批次 173 登记，改动前就存在）：`room_handler` 用 `go client.ReadPump(...)` 把读循环起在自己的协程里。`HandleMessage` 一路下去（仓库、网易云搜歌、广播）任何一处 panic 都没有 recover，整个进程退出，所有房间、聊天助手和 HTTP 服务一起断开。仓库里非测试代码原来只有批次 173 给聊天助手加的那一处 `recover()`。

**改动**（`core/room/hub.go`）：
- 新增 `Client.handle`：`ReadPump` 把每条消息交给它，`defer recover`。panic 时记 Error 日志（房间、用户、消息类型、panic 值、堆栈），给发送者一条 `notice`“这条操作没有完成，请重试”，读循环照常继续。
- 新增 `noticeMessage(roomID, userID, notice)` 构造提示消息。`RoomManager.notify` 改用它，提示消息只在一处拼。
- 前端原本就处理 `notice`，旧页面同样能显示。

**没改的**：
- handler panic 时如果持有一把没用 `defer` 释放的锁，这把锁会一直占着。这只能逐处检查，recover 兜不住，但总比进程退出好。
- 房间里由 `time.AfterFunc` 等自己起的协程同样没有 recover，这次没有动。

**测试**：新增 `TestReadPumpSurvivesPanickingHandler`，经真实的 WebSocket 连接：
- 第一条消息让处理函数 panic，客户端应收到“这条操作没有完成”的提示，连接不断；
- 第二条照常交给处理函数。

`-race -count=3` 通过。换回上一版 `hub.go`、`manager.go` 复跑，整个测试进程以 `panic: 处理时出了意外` 退出。

**验证**：`GOTOOLCHAIN=local make go-check` 本机退出码 0。

## 批次 181：批量加入个人播放列表一个请求、一个事务（T-PERF-12，2026-12-25）

**问题**（批次 167 登记）：收藏页“添加全部”、曲库批量添加逐首 `POST /api/playlist`。300 首要发 300 个请求、走 300 次 WATCH 事务，期间看不到结果。几个标签页同时加时还会互相冲突重试，批次 163–168 的审查实测不间断并发时 20%–30% 在 3 次重试后失败。

**改动**：
- `cache.AddTracksToPlaylist(ctx, userID, items) ([]bool, error)`：
  - 一个事务里查重、按顺序追加，返回每一首是否真的加了；
  - 已在列表里的、这一批里排在前面已经加过的记为 false；
  - 一首都没加时不写 Redis（`errNothingToAdd`），过期时间不被重设，与单首加歌一致。
  - `AddTrackToPlaylist` 改为调用它，查重与追加只有一份实现。
- `server/playlist_handler.go`：
  - 抽出 `resolvePlaylistItem`：核对一首歌（网易云歌曲建档、本地曲目只能加自己的），返回存进列表的项或 `playlistItemProblem`（状态码与固定文案）。单首接口与批量接口共用。
  - 新增 `POST /api/playlist/batch`：body `{items: [...]}`，一次最多 `maxPlaylistBatch` = 500 首。回 `{results: [...]}`，与 items 一一对应：`added` 为 true 是新加的；为 false 且没有 `error` 是已在列表里；`error` 是不能加入的原因，文案与单首接口相同。
- 前端 `PlayerContext`：
  - `addTracksToPlaylist` 经 `postPlaylistItems` 每 500 首一个批量请求；单首添加也走它，只有一条路径；
  - 请求体由 `playlistItemBody` 生成；失败原因改用服务端回的文字，原来对纯文本错误解析 JSON 失败，提示成“Unknown error”。
- **兼容**：前端（`web/ui/**` 推到 master 即部署）可能先于后端上线，批量接口回 404/405 时，这一批及之后的逐首 `POST /api/playlist`。登记为 T-DEAD-08，后端上线后删除。

**测试**：
- `TestAddTracksToPlaylistSkipsListedAndRepeated`（真实 Redis）：
  - 已在列表的、批内重复的跳过；本地 1 与网易云 1 是两首；
  - 全部已在列表时 TTL 不被重设。
- `TestAddBatchToPlaylistReportsEachTrack`：新加、别人的曲目、没有 ID、批内重复、新加五种结果逐项对应，列表里只有能加的两首；空 items 与 501 首回 400。
- 原有单首加歌的测试（含 8 个协程并发加同一首只成功一次）照常通过。
- e2e：
  - “曲库批量加入播放列表”改为两轮：有批量接口时一个批量请求带 `[1,3]`、没有逐首 POST；批量接口回 404 时逐首 POST `[1,3]`。两轮都只重取一次播放列表、提示“已添加 2 首……1 首已在列表中”。
  - “收藏页‘添加全部’”改为断言只有一个批量请求、带歌曲 `[2,4]`，加入期间再点不会再发。
  - “Bot 页”的替身加上批量接口。
- 换回上一版 `PlayerContext.tsx` 复跑：“有批量接口：……实际批量 []、逐首 [1,3]”，FAIL。后端的新测试用到新函数，旧代码上编译不过。

**验证**：`COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make check` 本机退出码 0，e2e 111/111。

## 批次 182：批次 174–180 独立审查的跟进（服务端）（2026-12-25）

**审查结论**（后台子代理，在独立的临时 worktree 里跑）：
- HEAD 上 `make go-check`、`make web-check web-e2e` 都退出 0，e2e 111/111。
- 新增的测试换回改动前的代码全部失败。
- 列出 2 个中等问题、3 个低等问题、2 个改动前就有的问题。这一批修服务端的，前端的见批次 183。

**修了的**：
- **登录的账号混淆**（中等，批次 178 引入）：
  - 问题：“两个候选都试、谁的密码对上就是谁”让攻击者能把用户名注册成受害人的邮箱、配一个常见密码。受害人用自己的邮箱试错密码时，会登进攻击者的账号，页面上的用户名还正是自己的邮箱。
  - 改为：`findLoginUser` 恢复以邮箱为准，从源头挡住这种情况。新增 `identityTaken`：注册与改资料时，用户名等于别人的邮箱、或邮箱等于别人的用户名，回 409“Username or email already exists”，与原有的重复提示一致。
  - 改资料只查改了的那一项（先 `GetUserByID` 取当前值）：此前已经撞上的老用户只改手机号时不被挡住，他们可以用自己的邮箱登录。查不到当前用户回 404。
- **`/netease` 搜歌的协程没有 recover**（中等，批次 180 只修了读循环）：`handleNeteaseSearch` 由 `go` 另起，读循环的 recover 管不到。把记日志加提示抽成 `recoverMessage(roomID, userID, what, tell)`，`Client.handle` 与 `handleNeteaseSearch` 都 `defer` 它。
- **注册时密码超过 72 字节回 500**（改动前就有）：`auth.ErrPasswordTooLong`（即 `bcrypt.ErrPasswordTooLong`，x/crypto v0.38.0 里有）在注册时回 400。
- **`minio -r` 把目录占位对象打印成没有名字的文件**（低）：键以 `/` 结尾的对象不单独打印，目录随其中的对象打印。

**没改的，原因**：
- **不带 `-p` 的 `minio` 递归列出整个桶、HLS 分片刷屏**：示例写的就是“列出所有文件”，原来只列顶层是 bug。要看一部分就加 `-p`。
- **带 @ 的登录名 bcrypt 比较次数暴露同名用户名是否存在**：恢复以邮箱为准之后，邮箱命中时只比较一次，与原来一致。

**测试**：
- `TestLoginAcceptsUsernameContainingAt` 恢复以邮箱为准的期望：`carol@example.com` 配用户 3 的密码回 401，用户 3 用自己的邮箱登录成功。
- 新增 `TestRegisterAndProfileRejectLoginNameOfAnotherUser`：
  - 注册时用户名是别人的邮箱、邮箱是别人的用户名，回 409；
  - 注册时密码 73 字节，回 400；
  - 改资料把用户名改成别人的邮箱，回 409；
  - 老用户只改手机号回 200，且只写了这一次库。
- 新增 `TestRoomSearchPanicOnlyFailsThatSearch`：替身仓库存搜歌消息时 panic，发起人收到“这条操作没有完成”。
- `TestWriteTreeShowsEveryObjectUnderItsDirectory` 加上两个目录占位对象。

**复跑**：
- 换回上一版 `manager.go`：测试进程以 `panic: 存消息时出了意外` 退出。
- 换回上一版的两个 handler：登录失败在“用 carol@example.com 登录：200、用户 3，want 401”，注册冲突在仓库调用处 panic。
- 换回上一版 `cmd/minio.go`：目录树测试 FAIL。

**验证**：`GOTOOLCHAIN=local make go-check` 本机退出码 0。

## 批次 183：批次 174–180 独立审查的跟进（前端）（2026-12-25）

接批次 182，修审查里前端的问题。

**修了的**：
- **上传时点取消，服务端可能已经收下**（中等，批次 176 引入）：
  - 问题：文件传完、响应回来之前点取消，服务端照样处理完、收下这首歌（批次 176 特意用 `context.WithoutCancel` 让它做完），前端却提示“已取消上传”、不重取列表，用户以为没传上又传一份。
  - 改为：两个上传表单中止时提示“已取消上传；已经传完的文件服务端可能仍会保存”，并像上传成功时一样调 `onUploadSuccess` 让父组件重取列表，收下了就能看到。
- **读响应体时点取消，把成功当成取消**（低）：响应已经到了，这时中止只会让 `response.json()` 抛错。曲库上传不再读响应体（用不上）；专辑上传读不出来时按成功提示。
- **保存资料后闪回改之前的值**（低，批次 177 引入）：原来先退出编辑再 `refreshUser`，退出后显示的是 `currentUser`，取回之前这段时间是旧值。改为先取回再退出。
- **创建专辑时还能点“取消”**（低）：请求照样完成并跳到新专辑页，能取消只会让人以为没建。`isSubmitting` 时“取消”禁用。
- **注册时密码超过 72 字节**（与批次 182 服务端回 400 配套）：密码框 `maxLength` 72。按字符数限制，非 ASCII 的密码仍可能超出，由服务端的 400 兜底。

**没改的**：
- 建专辑失败后封面成了没有引用的对象：登记为 T-WEB-91（P3）。

**测试**：
- 改了“上传进行中点‘取消’”：期望新提示，并且取消后重取一次列表（原来断言不重取）。
- “创建专辑”加上请求进行中“取消”禁用的断言。
- “输入框按列宽截断”加上 `#passwordReg` 截断到 72。
- 新增“个人资料页：保存成功后等取回新资料再退出编辑”：保存之后的取回推迟 800ms，逐帧记下退出编辑后网易云用户名一栏的值，只应出现保存的 `nick`。

**复跑**：
- 换回上一版的 6 个前端文件重新构建，这 4 个测试全部 FAIL。
- 失败分别在：取消后重取次数、“取消”应禁用、出现过 `[""]`、`#passwordReg` 实际 82。

**验证**：`COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make web-check web-e2e` 本机退出码 0，e2e 112/112。

## 批次 184：建专辑失败后重试不再传一份封面（T-WEB-91）（2026-12-25）

**问题**：
- 创建专辑分两个请求：先 `POST /api/upload/cover`，再 `POST /api/albums`。
- 封面每次上传都存成新对象（`newCoverObject` 随机命名）。
- 专辑请求失败后点“创建”重试，会把同一张封面再传一份，前一份就没有专辑引用了。

**改法**：`AlbumsView` 用一个 ref 记下传上去的最后一个文件与路径，`uploadCover` 遇到同一个 `File` 直接返回已有路径。换了封面就是另一个 `File`，照常上传。

**没修的**：放弃表单留下的封面。要么服务端加删封面的接口，要么建专辑与传封面合成一个请求，都要改对外接口，收益只是省一点存储。

**测试**：批次 174 的“创建专辑”e2e 加了一步，在封面失败与创建成功之间：
- 封面成功、专辑请求回 500，提示“创建专辑失败”；
- 再点创建，专辑请求成功；
- 断言封面一共只传两次（失败一次、成功一次），两次建专辑都带同一个封面路径。

**复跑**：换回上一版 `AlbumsView.tsx`，FAIL 在“封面应上传两次……实际 3 次”。

**验证**：`COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make web-check web-e2e` 本机退出码 0，e2e 112/112。

## 批次 185：批次 181–184 独立审查的跟进，登记新一轮扫描（2026-12-25）

**审查结论**：后台子代理在独立的临时 worktree 里跑：
- `make go-check` 退出 0；`yarn typecheck`、`yarn build` 退出 0；原有 e2e 112/112。
- 没有高等问题，1 个中等、6 个低等。

**修了的**：
- **登录名首尾的空白**（低，批次 182 那一类的漏网）：
  - 问题：登录按填的原样找人，用户名能注册成 `" victim@example.com"`。按邮箱查不到时落到这个用户名上，受害人在登录框里多打一个空格、配上攻击者设的密码，就登进攻击者的账号。子代理的测试里注册回 200，登录回 200 并且是攻击者的账号。
  - 改为：新增 `paddedField`，注册与改资料时用户名、邮箱首尾带空白回 400。改资料只查改了的那一项，与 `identityTaken` 一致。
  - 前端：注册表单提交前去掉首尾空白；登录与注册的用户名框 `autoCapitalize="none"`（手机键盘默认首字母大写）。
  - 登录本身不去空白：已有的用户名若带空白，去掉后就登录不了。
- **批量加入播放列表没有请求体上限，库挂了时逐首去查**（低，批次 181）：
  - 请求体上限 1 MiB（`maxPlaylistBatchBody`），超出回 413。原来整个读完才按首数回 400。
  - 一首查库出错（5xx）后，其余的按同样的原因失败，不再逐首去查。原来库挂了时 500 首就要等 500 次驱动超时、打 500 行错误日志。
- **`identityTaken` 的 `selfID` 判断没有测试**：子代理去掉两处判断后测试照样通过。加上“把用户名改成自己的邮箱”回 200，去掉判断即回 409。
- **失败提示原样显示响应体**（低）：
  - 问题：后端重启时 nginx 回的 502 页面是一整页 HTML，会原样显示在提示里，以及登录、注册、建房间、加入房间的表单里。
  - 改为：新增 `utils/http.ts` 的 `responseErrorMessage`，只把 `text/plain`（后端 `http.Error`）当成给人看的话，别的显示调用方的通用文案。
  - 原来各自 `response.text()` 的五处都改用它：`PlayerContext`、`AuthContext.authenticate`、`RoomContext` 的建房、加入、解散。
- **创建专辑时还能从顶部按钮收起表单**（低，批次 183 只禁用了表单里的“取消”）：“创建新专辑”在 `isSubmitting` 时同样禁用。子代理的 e2e 复现：收起后照样跳到新专辑页。
- **`minio` 的目录占位对象**（很低，批次 182 只修了目录树）：
  - 列出对象后用 `files()` 去掉一次，概况、`-s` 的统计、逐个列出都不再把它们当文件。
  - `writeTree` 里的特殊情况随之删掉。
- **任务号重复**：批次 181 新登记的 T-DEAD-05 与批次 95 的重号，改为 T-DEAD-08（批次 181 的记录一并改正）。

**没改的**：
- **上传时文件已传完、响应回来前点取消**（中等，批次 183 的修复不够）：
  - 问题：服务端照样收下（专辑上传在全部文件处理完才挂进专辑），取消后立刻重取的列表看不到它。
  - 正确的改法是改用 XHR，按 `upload.load` 区分“没传完”（中止即真取消）与“已传完”（禁用取消、显示服务端处理中），见 T-WEB-98。
  - 本批先用临时 e2e 探针看了 CDP 拦截下 XHR 的上传事件：只触发 `upload.loadstart`，`upload.load` 直到应答也不触发，测试要另想办法。下一批做。
- **`AddTracksToPlaylist` 并发下仍可能三次 WATCH 都冲突**：子代理 8 个协程各 20 批交叠，160 批里有 4 批失败。T-PERF-12 的记录写“一并消除”言过其实，实为大幅减少。真实场景是一个用户自己的列表，并发极低。

**登记的新任务**（后端、前端扫描子代理各一个，都在独立的临时 worktree 里跑，已核对）：
- 安全：T-SEC-D5（房间加歌不核对歌曲，DECIDE）、T-SEC-18。
- 稳定性：T-REL-45（P1，重启时正在转码的曲目永久卡在 `processing`）、T-REL-46、T-REL-47。
- 性能：T-PERF-13～17。
- 前端：T-WEB-92～98。

**测试**：
- `TestRegisterAndProfileRejectLoginNameOfAnotherUser` 加上四个用例：注册时用户名前面带空格、注册时邮箱后面带空格、改资料把用户名改成带空格的，各回 400；改资料把用户名改成自己的邮箱，回 200。
- `TestAddBatchToPlaylistReportsEachTrack` 加上请求体超限回 413，以及库出错时三首都失败、库只查一次。
- `TestWriteTypeStatsCountsFileExtensions` 加上目录占位对象 `covers/`；目录树测试改为先经过 `files()`。
- e2e 替身：字符串的 `body` 原样以 `text/plain` 应答（与 `http.Error` 一样，原来按 JSON 序列化、多一对引号），新增可按请求求值的 `contentType`。
- “登录或注册失败”加上 nginx 502 页面的一步；“创建专辑”加上请求进行中“创建新专辑”禁用。

**复跑**：
- 换回上一版的四个服务端文件：注册带空格的用户名走到 `CreateUser`（替身仓库被调用即 panic），测试进程退出。
- 单独复跑批量接口测试：“请求体超过 1048576 字节应回 413，实际 200”“库出错后不应再逐首去查，实际查了 3 次”。
- 去掉 `selfID` 判断：“改资料：用户名改成自己的邮箱：回 409，want 200”。
- 换回上一版 `cmd/minio.go`（`files` 临时定义为原样返回）：类型统计里“（无扩展名）: 2 个文件”。
- 换回上一版 `AuthContext.tsx`、`AlbumsView.tsx` 重新构建：两个 e2e 都 FAIL，后者在“创建新专辑（收起表单）应禁用”。

## 批次 186：门禁在工具没跑起来时照样通过（T-TOOL-10）（2026-12-25）

**问题**：
- 批次 185 的 `make check` 日志里有一行 `go: golang.org/x/tools/cmd/deadcode@v0.38.0: loading deprecation ... goproxy.cn ... Service Unavailable`。
- 这次只是警告，`deadcode` 照常跑完：直接运行退出 0，`internal/test*` 以外没有不可达函数。
- 但 `go-dead` 写成 `out=$(go run deadcode ./... | grep -v ...)`，只看输出是否为空。工具下载不到、没跑起来时输出为空，门禁照样通过。`go-fmt` 也一样：`gofmt` 解析不了文件时退出 2、输出为空。

**改法**：两条都先检查工具的退出码（`|| exit 1`），再看输出。

**验证**（本机）：

| 情形 | 改动前 | 改动后 |
|---|---|---|
| `GOPROXY=off make go-dead`（工具下载不到） | 退出 0 | 退出 2 |
| `make go-dead`（正常） | — | 退出 0 |
| 放一个不可达函数 `model/zz_dead.go` | — | 列出它并退出 2 |
| `make go-fmt` | — | 退出 0 |
| 加入一个解析不了的 `.go` 文件 | — | 退出 2 |

临时文件都已删除。

## 批次 187：重启时正在转码的曲目永久卡住（T-REL-45）（2026-12-25）

**问题**（批次 184 之后的后端扫描，已核对）：
- 转码只在进程里跑。进程重启、崩溃或部署时，正在转码的本地曲目就断了：
  - 渐进式状态只在内存里；
  - `vod` 模式的播放列表转码结束才写出；
  - 源文件在 `os.TempDir`，没有任何记录指向它。
- 这首曲目的状态永远停在 `processing`。曲库、专辑里照样列出，能加进歌单和房间，播放列表却永远 404。
- 扫描子代理实测：40 秒的 MP3 转码到第 10 秒 SIGKILL，目录里只有两个分片，没有播放列表。

**不能照扫描的建议做**：
- 扫描建议启动时把 `processing` 一律按失败作废。
- 但 `processing` 是 status 列的默认值。2025-06 加这一列时（`db/migrations/000003_add_track_status.up.sql`：`ADD COLUMN status ... DEFAULT 'processing'`），已有的曲目全被填成了它。此后新建的曲目也不写这一列。
- 照做会把加列之前上传的全部曲目隐藏，其中能放的照样隐藏。

**改法**：
- 新增 `model.TrackStatusTranscoding` 等三个状态常量，替换散落的字符串。
- `CreateTrack` 明确写入 `transcoding`（原来 INSERT 不含 status 列），转码结束时照旧改为 `completed` 或 `failed`。两个上传处理函数里被忽略的 `Status: "processing"` 删掉。
- 新增 `TrackRepository.GetTrackIDsByStatus`，以及 `StreamProcessor.Persisted`（MinIO 里有没有这路流的播放列表）。按 `persistPlaylist` 的不变式，有播放列表就说明全部分片都在。
- 新增 `APIHandler.recoverInterruptedTracks`，在 `server.Start` 里建好处理器之后、接受请求之前调用。只看 `transcoding` 的曲目：
  - 有播放列表的（存好之后、写回状态之前进程退出）记为完成；
  - 没有的按 `failTrack` 作废（记为失败并软删除，与转码失败时一样）；
  - MinIO 查不了的先留着，下次启动再看。
- 前提是单实例部署：转码与处理锁本来就在进程里。

**没改的**：
- **批次 187 之前就卡住的曲目**：仍是 `processing`，与老曲目分不开，登记为 T-REL-D1（DECIDE），给出两种做法与核对办法。
- **崩溃留下的 `upload-*` 源文件**：没有记录指向它们，留在 `os.TempDir`，由系统清理临时目录。

**测试**：
- 新增 `TestRestartRecoversInterruptedTracks`，用真实 MinIO（本机二进制）。四首曲目：
  - 有播放列表的 `transcoding` → `completed`；
  - 没有的 `transcoding` → `failed` 并删除；
  - 旧的 `processing` 不动；
  - 已完成的不动。
- 同一个测试里，桶不存在、MinIO 查不了时，`transcoding` 的曲目留着。
- 新增 `TestNewTrackIsTranscodingUntilFinished`（真实 MySQL，本机跳过，CI 运行）：新建的曲目按状态能以 `transcoding` 列出，已完成的与已删除的不列出。
- archtest `TestRepositoryListsAreNeverNil` 拦下了 `GetTrackIDsByStatus` 里的 `var ids []int64`，改为 `make`。

**复跑**：`recoverInterruptedTracks` 换成空函数（相当于改动前）：
- “播放列表已存好的：状态 "transcoding"……want "completed"”；
- “没转完的：状态 "transcoding"……want "failed"、true”。

**验证**：`GOTOOLCHAIN=local make go-check` 本机退出码 0。MySQL 测试本机跳过（本机 mysqld 坏了），在 CI 运行。

## 批次 188：Redis 出错时分片缓存不再睡眠重试、吞掉错误（T-REL-47）（2026-12-25）

**问题**（批次 184 之后的后端扫描，追代码与 go-redis 源码）：
- `GetSegmentCache` 遇到 Redis 错误时，睡 100 ms 重试一次，最后把错误吞成“未命中”。
- Redis 不健康期间，每个分片请求都多等 100 ms。`StreamGet` 接着从 MinIO 读，再起一个注定失败的回填协程。日志里看不出 MinIO 读得多的原因。
- 判断键不存在的 `err.Error() == "redis: nil"` 本身没错：go-redis v8.11.5 的 `redis.Nil` 就是这段文字。这里改用 `errors.Is(err, redis.Nil)`。

**改法**：
- `GetSegmentCache`：键不存在回 nil, nil，其他错误原样返回。
- `StreamGet`：Redis 出错时记一条 Warn，降级到 MinIO，读到了也不回填。MinIO 读不到时日志带上错误。
- `SetSegmentCache` 不再自己记一条 Error：调用方都已记 Warn。

**测试**：
- 新增 `TestGetSegmentCacheReportsRedisErrors`（真实 Redis）：键不存在为未命中，能读到写进去的，`testredis.Unreachable` 时返回错误。
- 新增 `TestStreamGetFallsBackToMinIOWhenRedisIsDown`（真实 MinIO）：Redis 连不上时照样从 MinIO 读到分片。这是防回归的守卫，改动前也通过。
- archtest `TestRedisClientsCreatedInOnePlace` 拦下了测试里自己拼的 `redis.NewClient`，改用 `testredis.Unreachable`。

**复跑**：换回上一版 `cache/segment_cache.go`，FAIL 在“Redis 连不上时应返回错误，实际 ""、nil”。

**验证**：`GOTOOLCHAIN=local make go-check` 本机退出码 0。

**暂缓 T-PERF-13**（`interpolateParams`、去掉显式 `Prepare`、播放列表的批量查询）：
- 本机 mysqld 坏了；`neo-hs` 连不上；mac-air 的 colima 没在运行，启动它要先征得同意。
- 还没推送，CI 也没跑过。批次 179、187 的 MySQL 测试同样一次都没有真跑过。
- 这几项都只能在真实 MySQL 上验证，先不做。已核对驱动源码（go-sql-driver v1.9.3）：插值只对 big5、gbk、sjis 等多字节排序规则拒绝，没指定排序规则时握手用 `defaultCollationID`（utf8mb4）；时间参数在预处理与插值两条路径上都按 `cfg.Loc` 编码。

## 批次 189：前端三处白干的活（T-PERF-14 第一步、T-PERF-15、T-PERF-16）（2026-12-25）

**问题**（批次 184 之后的前端扫描，e2e 实测）：
- **拖音量条整棵树渲染两遍**：`setVolume` 当场写一次 `playerState`，随后播放元素的 `volumechange` 回调再写一个新对象，所有 `usePlayer()` 的组件（每一行歌）再渲染一遍。
- **收藏页打开歌单立刻请求全部封面**：300 首的歌单马上发出 300 个外网图片请求，视口里只有几张。全项目的 `<img>` 都没有 `loading="lazy"`。
- **打开设置、资料、收藏页时重取个人播放列表**：这几页挂载时 `refreshUser`，每次都换成一个新的 `currentUser` 对象。播放器拉播放列表的 effect 依赖 `[currentUser]`，跟着重跑；曲库、专辑页和房间的连接函数同样随之重建。

**改法**：
- **音量**：`handleVolumeChange` 在播放元素的音量、静音与 state 相同时返回原对象，React 放弃这次渲染。
  - 扫描建议删掉 `setVolume` 里的写入，只留 `volumechange`。这不行：音量条是受控输入，onChange 里不写 state，React 会先把滑块弹回旧值，等事件到了才跟上，拖动时会抖。
- **封面**：列表里每项一张的 12 处 `<img>` 加 `loading="lazy"`，即收藏页歌曲行与歌单卡片、房间聊天卡片、成员头像、房间歌单与搜歌结果、曲目行、歌曲卡片、专辑卡片、Bot 消息、曲库卡片、播放列表面板。单张的不加：歌单与专辑的标题封面、唱片、歌词页、播放器当前封面。
- **资料**：`refreshUser` 取回的资料与当前的 JSON 相同时，`setCurrentUser(prev => …)` 留着原对象。一处覆盖所有依赖 `currentUser` 的地方。

**留下的**：T-PERF-14 的根因是行组件消费整个 `PlayerContext`，暂停、静音、加载状态的变化仍会重渲染每一行。要改 11 个 `usePlayer()` 调用方，作为选项留在任务里。

**测试**（新增 3 个 e2e）：
- **“收藏页打开 300 首的歌单”**：数请求过的不同封面，应多于 0 张、少于 100 张。
- **“打开设置、资料、收藏页刷新资料”**：应用内跳转到三个页面，各刷新一次资料，个人播放列表只取一次。
- **“拖音量条：每改一次只渲染一遍”**：
  - 计数方法：经 `__REACT_DEVTOOLS_GLOBAL_HOOK__.onCommitFiberRoot`，数每次提交里真正渲染了的组件。与 React DevTools 一样，只往子节点链换过的地方走，带 `PerformedWork` 标志才算渲染过。已核对 react-dom 18.3.1 的源码：生产构建同样调用这个入口，放弃渲染时在设这个标志之前返回。
  - 只数提交次数不行：state 没变时 React 仍调用一次 Provider 再放弃，这次也算一次提交。初版断言按提交数，新代码上也是 20 次，因此改了计数方法。
  - 断言：改 10 次音量，有渲染的提交恰为 10 次。

**复跑**：换回上一版的 12 个文件重新构建，三个测试都 FAIL：
- “实际 300 张”；
- “实际取了 4 次”；
- “实际 20 遍”。

**验证**：`COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make web-check web-e2e` 本机退出码 0，e2e 115/115。

## 批次 190：专辑页“删除歌曲”实为移出专辑；部署前缀只写一处（T-WEB-93、T-WEB-97）（2026-12-25）

**问题**（批次 184 之后的前端扫描）：
- **专辑页的“删除歌曲”实际只是移出专辑**：`DELETE /api/albums/{id}/tracks/{trackId}` 只删 `album_tracks` 的一行（`repository/album_repository.go` 的注释写明“曲目本身不动”）。按钮、确认框、提示却都写“删除歌曲”，用户以为歌删掉了，它还在曲库里。
- **部署前缀有两个来源**：`App.tsx` 写死 `basename="/1qfm"`，`vite.config.ts` 是 `base: '/1qfm/'`，`authInterceptor` 用 `import.meta.env.BASE_URL`。只改 vite 时，路由整体匹配不上。

**改法**：
- `TrackListItem` 的 `onDelete` 改名 `onRemoveFromAlbum`：唯一的调用方是专辑页，不必为一个调用方把文案做成参数。
  - 按钮改为“移出专辑”，图标从垃圾桶换成 `ListMinus`。
  - 确认框改为“把《歌名》移出专辑？歌曲仍留在曲库里”，按钮“移出”。
  - 成功与失败的提示改为“已移出专辑”“移出专辑失败”。
- `App.tsx` 的 basename 取 `import.meta.env.BASE_URL` 去掉结尾的 `/`，为空时取 `/`。已核对 react-router 7.10.1 的 `stripBasename`：它按 basename 原样做前缀比较，带结尾斜杠时访问 `/1qfm` 返回 null。
- 删掉 `Navbar.tsx` 末尾“确保 App.tsx 中设置了 basename”的提醒注释。

**测试**：新增 e2e“专辑页把歌移出专辑”：
- 没有“删除歌曲”按钮；
- 确认框说明歌仍在曲库里；
- 点“移出”后发出 `DELETE /api/albums/7/tracks/3` 并提示“已移出专辑”。

basename 的取值与原来相同（`/1qfm`），由已有的 e2e 全部在 `/1qfm` 下运行覆盖。

**复跑**：换回上一版两个文件，FAIL 在“专辑里的歌带‘移出专辑’按钮”。

**验证**：`COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make web-check web-e2e` 本机退出码 0，e2e 116/116。

## 批次 191：聊天助手没连上时点发送（T-WEB-95）（2026-12-25）

**问题**（批次 184 之后的前端扫描，e2e 复现了第一条）：
- **断线后 3 秒内点发送，什么也不发生**：`onclose` 把 `wsRef` 置空，3 秒后才重连；`handleSendMessage` 开头 `!wsRef.current` 直接返回。输入框留着文字、没有任何提示。
- **连接中（CONNECTING）时点发送，留下一条没发出去的消息**：先把消息加进列表、清空输入框，然后才提示“连接已断开”。
- **每次连上都弹“已连接到聊天助手”**：进页面、每次重连都弹，输入框旁的圆点已经显示连接状态。

**改法**：
- `handleSendMessage` 在改任何状态之前统一判断 `!ws || ws.readyState !== WebSocket.OPEN`：提示“还没连上聊天助手，请稍后再发”，输入留着，不加进列表。
- 之后的发送不再分支，`finishReply` 也不再是它的依赖。
- 连上时不再弹提示。

**测试**：新增 e2e“聊天助手断线后等重连时点发送”：
- 连上时不弹提示；
- 断线后、重连前点发送，提示还没连上，输入留着、输入框可用；
- 列表里没有这条，也没有经 WebSocket 发出。

**复跑**：换回上一版 `ChatChannel.tsx`：
- 原样复跑，FAIL 在“连上时不应弹提示”。
- 再临时去掉这条断言复跑，FAIL 在“等待超时：提示还没连上”（点发送什么也没发生）。

**验证**：`COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make web-check web-e2e` 本机退出码 0，e2e 117/117。

## 批次 192：房间页反复弹出过期的错误（T-WEB-92）（2026-12-25）

**问题**：`RoomContext` 的 `error` 同时装两类东西，而且从不清掉（`resetRoom` 不清）：
- 操作失败（`createRoom`、`joinRoom` 的失败消息、“请先登录”）；
- 连接状态（服务端断开原因、“连接失败，请刷新页面重试”、重连倒计时、断网与恢复）。

`RoomView` 挂载时 `error` 有值就弹提示，靠 `includes('秒后重连')`、`includes('等待恢复')` 跳过重连状态。于是：
- 加入失败提示“房间不存在”后，切到曲库再回房间页又弹一次（e2e 复现）；
- 被服务端断开后，每次进房间页都再弹一遍断开原因。

`ConnectionStatusIndicator` 已经按 `connectionStatus`、`disconnectReason` 显示全部连接状态；它只在断开原因未知时退回 `error`。

**改法**：删掉 `error`，每条消息在出事的那一刻提示一次。
- `createRoom`、`joinRoom` 失败时由 `RoomContext` 直接 `addToast`。三个调用方（创建、加入表单与“我的房间”）的注释随之更新。
- 服务端发来 `connection_state: disconnected` 时按原因提示一次；重连次数用完时提示“连接失败，请刷新页面重试”。房间连接跨页面保留，这两条在任何页面都会提示。原来只在房间页提示，而且是回到房间页时才弹。
- 重连倒计时、断网与恢复、页面重新可见时的“正在重连”不再写消息，只由连接指示器显示：
  - 前两类原来就不弹；
  - 后两类原来在房间页弹一次，房间页上指示器同时显示“连接中”。
- 删掉 `RoomView` 的提示 effect。连接指示器在原因未知时显示“连接已断开”。
- `offline` 监听只剩写 `error` 这一件事，随之删掉。断网时重连的判断仍由 `attemptReconnect` 查 `navigator.onLine`。

**测试**：新增 e2e“加入房间失败只提示一次”。加入接口返回 404“房间不存在”，提示出现后开始数新出现的提示；切到曲库再点 Room 回到加入表单，断言没有再弹。已有的“在其他地方登录”“取不到房间信息”两个用例覆盖断开原因与加入失败的提示仍然出现。

**复跑**：换回上一版 `RoomContext.tsx`、`RoomView.tsx`、`ConnectionStatusIndicator.tsx`，FAIL 在“回到房间页又弹出了上次的失败消息 1 次”。

**验证**：`COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make web-check web-e2e` 本机退出码 0，e2e 118/118。

## 批次 193：网易云请求随调用方取消（T-SEC-18）（2026-12-25）

**问题**：`netease.Client.getJSON` 用 `http.NewRequest`，不带 ctx。`/api/netease/user/playlist` 不用登录，每次最多串行请求上游 30 页；浏览器断开后照样请求完。匿名循环请求一个歌单很多的 uid，代理出口 IP 会被网易云限流，所有人的搜歌、播放一起坏。

**改法**：`getJSON` 收 ctx、改用 `http.NewRequestWithContext`。`Client` 的公开方法第一个参数一律是 `ctx`，调用方传入手里已有的 ctx：

| 调用方 | 传入的 ctx |
|---|---|
| `/api/netease/*` 的 8 个处理函数 | `r.Context()` |
| 转码取播放地址（`SongURLProvider` 改为收 ctx） | 这次转码任务的 ctx（带 `processTimeout`） |
| 解析成功后后台记录元数据（`RecordSong`） | `context.Background()`，不随转码结束取消 |
| 房间 `/netease` 搜索 | 原有的 ctx（不随连接结束，见 `manager.go` 的注释） |
| AI 助手搜歌（`MusicAgent` 的 `searchSong`、`SearchMusic` 加 ctx） | 这一轮对话的 ctx |
| `1qfm_server netease` 命令 | `cmd.Context()`（cobra 1.8.0 在 `ExecuteC` 里设为 `context.Background()`） |

AI 助手的一个行为变化：这一轮回复在搜歌期间被重试或下一条消息取代、或者超过 2 分钟，搜歌随之取消，这条回复存进记录时不带歌曲卡片。原来照样搜完。

收藏类接口要不要登录是产品问题，记为 T-SEC-D6。

**测试**：
- `TestUserPlaylistsStopsWhenCanceled`：上游每页都说还有，取第二页时取消 ctx。断言返回 `context.Canceled`、只请求了 2 页。上游这一页等客户端断开；不理会 ctx 的客户端 5 秒后照常拿到应答。
- `TestNeteaseRequestsStopWhenTheBrowserGoesAway`：8 个处理函数各收一个已断开的请求，断言上游一个请求也没收到。

**复跑**：
- 把 `getJSON` 临时改成 `context.Background()`：FAIL，返回 nil、翻满 30 页、900 个歌单。
- 把处理函数临时改成传 `context.Background()`：FAIL，上游收到 8 个路径的请求。

**验证**：`GOTOOLCHAIN=local make go-check` 本机退出码 0（fmt、build、vet、test -race、deadcode、archtest）。

**防回归**：archtest 新增 `TestOutboundHTTPCarriesContext`。生产代码不许引用 `http.NewRequest`、`http.Get`、`http.Head`、`http.Post`、`http.PostForm`，测试与 `internal/test*` 除外。`http.Client` 的同名方法要类型信息才认得出，没有查；生产代码目前没有用到。把 `getJSON` 临时改回 `http.NewRequest`，这条测试 FAIL 并指出 `core/netease/client.go:54`。

## 批次 194：登出后的登录页不再加载上一位用户的歌（T-PERF-17）（2026-12-25）

**问题**：`PlayerProvider` 挂载时只要有保存的 `playerState`，就 `hlsAttachment.attach`，不看是否登录。登出只清登录态，`playerState` 留在 localStorage。之后打开的登录页（401 跳转、刷新）照样下载 hls.js（约 523 kB）、请求上一位用户那首歌的 `playlist.m3u8` 与 5 个分片。T-WEB-06 要的“登录页不加载 hls”在这条最常见的路径上没做到。

**改法**：把挂载时的恢复拆成两个 effect。
- 音量、静音照旧在挂载时设置。
- 挂音源改为等 `AuthContext` 读出登录态（`isLoading` 为假）后运行一次（`restoredRef`），没登录就不挂。登录态在 `AuthProvider` 的 effect 里才读出，首次渲染时总是未登录，所以不能只看挂载时的 `currentUser`。
- 没登录时没挂上的歌，登录后点播放由 `resumeTrack` 的 `HAVE_NOTHING` 分支按显示的歌与进度加载。已有 e2e“刷新后音源没挂上……点播放重新加载这首歌”覆盖这条路径。
- 代价：这种情况下第一次播放没有预缓冲。登录状态下刷新照旧预缓冲。

**测试**：新增 e2e“登出后打开的登录页不下载 hls.js、不预缓冲他的歌”。只留 `playerState`、不留登录态，打开登录页；断言没有 `/streams/` 请求，加载的脚本里也没有 hls.js。

**复跑**：换回上一版 `PlayerContext.tsx`，FAIL：登录页请求了 `/streams/3/playlist.m3u8` 与 5 个分片。

**验证**：`COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make web-check web-e2e` 本机退出码 0，e2e 119/119。

## 批次 195：房间聊天记录与之前收到的广播合并（T-WEB-96）（2026-12-25）

**问题**：
- 进房后 `RoomChat` 取最近 50 条聊天记录，回来后直接替换整个消息列表。记录回来之前收到的广播，如果服务端查记录时还没入库，就从界面上消失。
- 广播里没有消息 id，前端拿毫秒时间戳当 id：对不上记录，同一毫秒的两条也会重复 key。
- 换房间后，上一个房间的记录如果晚到，会替换掉新房间的列表。

**改法**：
- 服务端：`ChatData`、`SongSearchData` 带上存进聊天记录后的 `id`，与历史消息接口里的 id 相同。GORM 的 `Create` 会把新 id 写回 `msg`。`ChatData.ID` 是 `omitempty`：客户端发来的聊天也用这个结构，不带 id。
- `testrepo.Rooms.CreateMessage` 与 GORM 一样把新 id 写回 `msg`。原来不写回，替身与真实仓库行为不一致。
- 前端 `RoomContext`：广播的 id 取 `data.id`。旧版后端的广播没有 id，退回时间戳，后端上线后这条退路可以删。
- 前端 `RoomChat`：
  - 进房或换房间时清空列表、取记录。记录回来后，去掉列表里 id 已在记录中的广播，其余接在记录后面。
  - effect 清理时标记作废，晚到的上一个房间的记录不再写入。
  - 删掉 `hasLoadedHistory` 与单独的重置 effect。
  - 历史消息的转换提成模块级的 `fromHistory`。

**测试**：
- Go：
  - 新增 `TestChatBroadcastCarriesStoredID`：连发两条聊天，广播的 id 与记录里的相同，且各不相同。
  - `TestSongSearchBroadcastMatchesHistory` 增加 id 断言。
- e2e：新增“进房时聊天记录晚到”。记录接口延迟 1.5 秒，返回 id 6、7 两条；在此之前推送 id 7、8 两条广播。断言三条各显示一次，按 6、7、8 的顺序排列。

**复跑**：
- 换回上一版 `manager.go`：两个 Go 测试 FAIL，广播 id 为 0。
- 换回上一版 `RoomChat.tsx`、`RoomContext.tsx`：e2e FAIL，“每条应只显示一次，实际 1,2,0”。live-msg 被记录替换掉了；stored-msg 出现两次，是同一毫秒的两条广播 key 相同，替换列表时留下了旧节点。

**验证**：`COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make check` 本机退出码 0（go-check 全部通过，e2e 120/120）。

## 批次 196：曲库页暂停时不再重渲染每一张卡片（T-PERF-14 的曲库页部分）（2026-12-25）

**问题**：曲库页的卡片直接写在 `tracks.map` 里，曲库页消费整个 `PlayerContext`。暂停、切歌、加载、静音等任何播放器状态变化，都会重渲染每一张卡片。实测暂停一次渲染的组件数：

| 曲库歌曲数 | 改前 | 改后 |
|---|---|---|
| 30 首 | 550 | — |
| 300 首 | 4870（每张卡片约 16 个） | 约 70 |

**改法**：
- 卡片提成 `React.memo` 的 `LibraryTrackCard`，只收 `isCurrent`、`isPlaying`、`isChecked`、`isSelectMode` 四个布尔值与四个回调。暂停时只有当前那张卡片的 `isPlaying` 变了；调音量时一张都不动。
- 新增 `hooks/useStableCallback`：返回身份不变、调用时执行最新传入函数的回调。曲库页的删除、勾选、“加到…”三个处理函数每次渲染都换身份（`fetchTracks`、`refreshPlaylist`、`useSelectAndAdd` 返回的都是普通函数），经它交给卡片。`playOrToggle` 本身就是稳定的 `useCallback`，直接传。
- 专辑页的 `TrackListItem`、收藏页、聊天助手的 `SongCard` 还订阅整个 context，留在 T-PERF-14。

**测试**：新增 e2e“曲库页 300 首歌时暂停”。经 React DevTools 钩子统计（与批次 189 的方法相同），断言暂停一次渲染的组件少于 150 个。

**复跑**：换回上一版 `MusicLibraryView.tsx`，FAIL：“暂停一次渲染了 4870 个组件”。

**验证**：`COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make web-check web-e2e` 本机退出码 0，e2e 121/121。

## 批次 197：批次 192～196 的独立审查与修正（2026-12-25）

独立审查（子代理，只读）没有发现高或中严重度的回归。逐条核对：

| 审查结论 | 核对结果 | 处理 |
|---|---|---|
| 历史消息接口新的在前，前端不反转，进房后顺序是倒的 | 不成立：`GetMessagesWithUser` 查完后有“反转为时间正序”的循环（`repository/room_repository.go`），审查漏看了 | 无 |
| 实时消息不按 id 去重：广播晚于取回的记录到达时显示两次，而且 key 相同 | 成立，窗口很窄：入库后、广播发出前恰好被记录查询读到，记录的 HTTP 响应又先于广播到达 | 修 |
| 新前端配旧后端：记录加载期间收到、又在记录里的消息显示两次（旧前端是被记录替换掉） | 成立，只在前端先于后端上线的这段时间 | 接受：两害取其轻（重复显示好过丢消息），后端上线后消失 |
| AI 助手这一轮被取代或超时时，搜歌随之取消、回复不带卡片；`chat_handler.go` 有一句注释还说搜歌取消不掉 | 行为已在批次 193 记下；注释确实过时 | 改注释 |

**改法**：
- `RoomChat` 收到广播时，列表里已有同 id 的就不再加。
- 旧版后端的广播没有 id：退回值从毫秒时间戳改成递减的负数（`unsavedMessageId`）。按 id 去重之后，同一毫秒的两条旧版广播会被当成一条，负数不会与记录里的 id（正数）相撞，彼此也不重复。
- `chat_handler.go` 的注释改为“存聊天记录这类不看 ctx 的阶段”。

**测试**：e2e“进房时聊天记录晚到”增加一条晚于记录到达的广播（id 8，记录里已有）。断言四条各显示一次、按 6、7、8、9 排列。

**复跑**：换回上一版 `RoomChat.tsx`，FAIL：“实际 1,1,2,1”（晚到的那条显示两次）。

**验证**：`COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make web-check web-e2e` 本机退出码 0，e2e 121/121。`server/chat_handler.go` 只改了注释，`gofmt -l` 无输出。

## 批次 198：收藏页的歌单行不再随播放状态重渲染（T-PERF-14 的收藏页部分）（2026-12-25）

**问题**：收藏页只用 `PlayerContext` 的 `playTrack`、`addTracksToPlaylist`，但仍订阅整个 context。歌单里的行写在 `map` 里，播放器任何状态变化都重渲染每一行。300 首的歌单暂停一次渲染 3682 个组件（每行约 12 个）。

**改法**：
- 行提成 `React.memo` 的 `CollectionSongRow`，只收 `isSelectMode`、`isChecked`、`isLoading` 与三个回调。`handlePlaySong` 本来就是 `useCallback([playTrack])`。
- `useSelectAndAdd` 返回的 `toggleSelected` 改用 `useStableCallback`（它读调用方传入的 `idOf`），`openAddMenu` 改用 `useCallback([])`，两者身份都不变。批次 196 曲库页里为这两个各包的一层 `useStableCallback` 随之删掉，只留删除回调那一层。

**测试**：新增 e2e“收藏页打开 300 首的歌单时暂停”，断言暂停一次渲染的组件少于 150 个（现在约 80 个）。曲库页的同类用例照常通过，`toggleSelected`、`openAddMenu` 的身份变化没有让卡片重渲染。

**复跑**：换回上一版 `Collections.tsx`，FAIL：“暂停一次渲染了 3682 个组件”。

**验证**：`COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make web-check web-e2e` 本机退出码 0，e2e 122/122。

## 批次 199：多选加到房间时显示进度、防止重复提交（T-WEB-94 的前端部分）（2026-12-25）

**问题**：曲库、收藏页多选后“加到…房间”，菜单立刻关闭，`useSelectAndAdd` 逐首串行 `addSongToRoom`，期间没有任何反馈。选择没有退出，批量“添加 N 首”按钮仍可点，再点一次就把这批再加一份（房间歌单不查重）。

**改法**：
- `useSelectAndAdd` 新增 `roomProgress`（`{ done, total }`），逐首加入时更新，结束（含出错）后清空。
- 进行中 `openBatchAddMenu` 不打开菜单。
- 曲库页与收藏页的批量按钮在进行中禁用，显示“加入房间中 done/total”。
- 房间歌单要不要查重、要不要批量接口是产品问题，记为 T-ROOM-D3。

**测试**：新增 e2e“曲库多选加到房间”。加歌接口每次延迟 0.5 秒，全选 3 首加到房间。断言：
- 批量按钮禁用并显示进度；
- 期间再点它不打开菜单；
- 最后提示“已添加 3 首歌曲到房间”，一共只发了 3 个加歌请求。

**复跑**：换回上一版 `useSelectAndAdd.ts`、`MusicLibraryView.tsx`，FAIL：“等待超时：加入期间批量按钮禁用并显示进度”。

**验证**：`COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make web-check web-e2e` 本机退出码 0，e2e 123/123。

## 批次 200：上传改用 XHR，分清“文件还在传”与“已传完、等服务端处理”（T-WEB-98）（2026-12-25）

**问题**：`fetch` 不报告请求体是否传完。文件已传完、响应回来前点取消，服务端照样收下（专辑上传在全部文件处理完后才挂进专辑），前端却提示已取消。批次 183 取消后立刻重取列表，这时还看不到新歌，用户就再传一份。上传期间也没有进度。

**改法**：
- `utils/authInterceptor.ts`：导出 `authorizationFor(url)`（本站且已登录时的 `Authorization` 头）与 `handleUnauthorized(url)`（401 时清登录态、跳登录页，登录与注册接口除外）。`window.fetch` 的包装改用这两个函数，`fetch` 与 XHR 共用同一份规则。
- `utils/http.ts` 新增 `postForm(url, form, { signal, onProgress, onSent })`：用 XHR 发出表单。
  - `upload.progress` 报告已发出的比例，`upload.load` 时调用 `onSent`。
  - 中止时以 `AbortError` 结束。
  - 收到 401 跳走时一直不结束，与 `fetch` 一样。
- `hooks/useAbortableUpload` 改为 `hooks/useFormUpload`，有三个阶段：`idle`、`sending`、`processing`。
  - 只有 `sending` 时，“取消”或表单卸载才会中止上传。
  - 传完后不再中止：这时中止拦不住服务端保存。表单被关掉也让请求跑完，成功提示照常出现。
- 新增 `upload/UploadActions`：两个表单原来各写一份完全相同的“取消”“上传”按钮，合成一份。
  - 上传按钮依次显示“上传中 n%”“服务端处理中…”。
  - `processing` 时“取消”禁用，`title` 说明取消不了。
- 曲库上传与专辑上传的表单改用 `upload.send`。被取消（只可能在传完之前）时提示“已取消上传”，不再重取列表。专辑上传的响应体用 `parseUploadSummary` 解析，读不出来按成功处理。
- e2e 夹具：preview 代理新增 `/api` → 夹具服务器，没被替身应答、也没被拦下的 `/api` 请求真的发出去。原来只代理 `/streams`、`/ws`。

**测试**：
- 改写“文件还没传完时点‘取消’中止上传”：CDP 拦截下 XHR 只触发 `upload.loadstart`，表单一直处在 `sending`。断言提示“已取消上传”、不重取列表，替身之后应答也不提示成功。
- 新增“上传经真实的本地服务”：上传接口不拦截，经 preview 代理到夹具服务器，处理 1.5 秒。对曲库上传与专辑上传分别断言：
  - 文件传完后上传按钮显示“服务端处理中…”，“取消”禁用；
  - 处理完提示“歌曲上传成功”；
  - 夹具收到的请求带 `Bearer e2e-token`。
  - 最后上传接口回 401：跳到 `/1qfm/login`，`authToken` 已清除。

**复跑**：换回上一版两个表单与 `useAbortableUpload`：
- 改写的用例 FAIL：“取消后不应重取 /api/tracks，实际 1 次”。
- 新用例 FAIL：“等待超时：文件传完后显示服务端处理中”。

**验证**：`COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make web-check web-e2e` 本机退出码 0，e2e 124/124。第一次 web-check 被约定检查拦下：`PostFormOptions` 导出了却没人导入，去掉 `export` 后通过。

## 批次 201：曲库重取时保留原列表，不再整页换成加载页（T-WEB-99）（2026-12-25）

**问题**：曲库页删一首或上传成功后都会重取曲目，`fetchTracks` 每次都把 `isLoading` 置真，“Loading music library...” 替换掉整个网格。300 首的曲库在底部删一首，页面高度塌下来，滚动位置被浏览器夹回顶部，所有卡片重新挂载。重取失败时还 `setTracks([])`，列表换成错误页。

**改法**（`web/ui/src/components/views/MusicLibraryView.tsx`）：
- 只有首次加载显示加载页与错误页。之后的重取保留原列表，失败时提示“刷新曲库失败，列表可能不是最新的”，列表留着。
- `fetchSeq` 给每次重取编号，过期的响应（成功或失败）直接丢弃，`isLoading` 只由最新一次请求复位。

**测试**：新增 e2e“曲库在底部删一首：重取期间保留原列表…”。300 首，删除后的重取延迟 500 ms，用 MutationObserver 记录加载页是否出现过。删两次：
- 删 scroll-290，重取成功；
- 删 scroll-280，重取回 500，等到“刷新曲库失败”提示。

每次都断言：加载页没出现过，滚动位置移动不到 600 px，列表里仍有 scroll-299。

**复跑**：换回上一版 `MusicLibraryView.tsx`，新用例 FAIL：“scroll-290：重取期间不应换成加载页”。

**验证**：`COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make web-check web-e2e` 本机退出码 0，e2e 125/125。

**任务池**：批次 200 之后的前后端扫描各报 10 条，写进 TASKS：
- 前端：T-WEB-99（本批）、T-WEB-100–106（TODO）、T-WEB-D3（听歌模式下在别的页面点歌，待产品决定）、T-SEC-D7（WebSocket 查询参数里的 JWT，先核对 nginx 日志格式）。
- 后端：T-SEC-19–23、T-ROOM-18、T-ROOM-19、T-API-07、T-AUD-08、T-DEAD-09、T-TOOL-11。T-SEC-19、T-SEC-23、T-ROOM-18、T-AUD-08 已核对代码，其余是扫描时追代码得出的，动手前再核实。

## 批次 202：JSON 请求体统一设上限（T-SEC-19）（2026-12-25）

**问题**：server 包 17 处各自 `json.NewDecoder(r.Body).Decode`，只有批量加歌套了 `MaxBytesReader`。`json.Decoder` 遇到一个不闭合的超长字符串会一直读到请求体结束才报错：不登录就能向 `/api/auth/login` 发几百 MB，全部读进内存（后端扫描实测 200 MB 的请求体占约 521 MB）。

**改法**：
- 新增 `server/request_json.go`：`decodeJSON(w, r, &v, limit)` 套 `MaxBytesReader` 后解码，失败时记 Warn（带路径）；超过上限回 413“Request body too large”，格式不对回 400“Invalid request body”。默认上限 `maxJSONBody` 为 256 KiB，最长的正常请求是公告正文。
- 17 处改用它，批量加歌传自己的 `maxPlaylistBatchBody`（1 MiB）。房间排序原来把“解码失败”和“缺 songId”合成一个判断，拆开后缺 songId 仍回“需要 fromIndex、toIndex 与 songId”。
- 格式不对时的文案统一成“Invalid request body”：房间接口原来是“无效的请求”，公告接口原来是 JSON `{success:false, message:"请求参数错误"}`。前端从不发格式错误的请求体；公告前端 `api/announcement.ts` 读不到 JSON 时提示“公告接口请求失败：HTTP 4xx”。
- `netease_handler_test.go` 里解析响应的测试辅助 `decodeJSON` 改名 `responseJSON`，避免与新函数同名。

**测试**：
- 新增 `TestLoginStopsReadingAtTheJSONLimit`：登录接口收到 `{"username":"` 后接 32 MiB 的 `x`，应回 413，且最多读 `maxJSONBody + 1` 字节。
- `TestAddBatchToPlaylistReportsEachTrack` 加一条：超过 `maxJSONBody`、不到 1 MiB 的批量请求照常回 200（防止批量加歌误用默认上限）。
- archtest 新增 `TestServerDecodesJSONOnlyThroughDecodeJSON`：server 包里除 `request_json.go` 外不许出现 `json.NewDecoder`。

**复跑**：换回上一版 6 个处理函数文件：
- `TestLoginStopsReadingAtTheJSONLimit` FAIL：“请求体超过 262144 字节应回 413，实际 400”“应读到 262144 字节就停，实际读了 33554445 字节”；
- archtest 报 17 处 `json.NewDecoder in server`。

**验证**：`COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make go-check` 本机退出码 0（含 `go test -race`、deadcode、archtest；Redis 相关用例连本机 Redis 真跑，未跳过）。前端没改，没跑 web 门禁。

## 批次 203：放歌时房间歌单一并续期（T-ROOM-18）（2026-12-25）

**问题**：房间歌单 `room:<id>:playlist` 的 24 小时过期时间只在加歌、删歌、排序时重设。房主上报、切歌只续期播放状态。一个天天在放歌、24 小时没人改歌单的房间会丢掉整个歌单，而房间本身在 MySQL 里永久有效。

**改法**：`cache.RoomCache.SetPlaybackState` 在同一个 pipeline 里多发一条 `EXPIRE room:<id>:playlist 24h`。房主上报（`master_report`）、切歌（`song_change`）、播放控制（`UpdatePlayback`）都经过它，不多一次往返；歌单不存在时 `EXPIRE` 什么也不做。

**测试**：新增 `cache.TestPlaybackStateRenewsRoomPlaylist`，在真实 Redis 上运行：加一首歌，把歌单的过期时间改成 1 小时（相当于 23 小时没人改），写一次播放状态，断言歌单的过期时间回到 24 小时。

**复跑**：换回上一版 `room_cache.go`，FAIL：“写播放状态后歌单的过期时间应重设为 24h0m0s，实际 1h0m0s”。

**验证**：`COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make go-check` 本机退出码 0。

**待确认**：24 小时既没放歌也没改歌单的房间仍会丢歌单，要不要永久保留记为 T-ROOM-D4。

## 批次 204：ffprobe 取与 ffmpeg 同一目录下的那个（T-AUD-08）（2026-12-25）

**问题**：`GetAudioDuration` 用 `strings.Replace(ffmpegPath, "ffmpeg", "ffprobe", 1)` 推导 ffprobe 的路径，替换的是整条路径里的第一处。`FFMPEG_PATH=/opt/ffmpeg/bin/ffmpeg` 得到 `/opt/ffprobe/bin/ffmpeg`，探测失败只记一条 Warn，之后上传的时长都是 0。默认值 `ffmpeg` 不受影响。

**改法**：`core/audio/ffmpeg_processor.go` 新增 `ffprobeBeside`：`filepath.Split` 后只换文件名里的 ffmpeg。`NewFFmpegProcessor` 构造时算好，存进 `ffprobePath`，不再每次调用时推导。

**测试**：新增 `TestDurationProbeSitsBesideTheConfiguredBinary`。在临时目录建 `ffmpeg/bin/`，放两个软链接指向本机真实的 ffmpeg、ffprobe，用 `ffmpeg/bin/ffmpeg` 构造处理器，取一段 3 秒正弦波的时长，应约为 3 秒。

**复跑**：换回上一版 `ffmpeg_processor.go`，FAIL：“应调用 …/ffmpeg/bin/ffprobe 取时长：ffprobe execution failed”。

**验证**：`COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make go-check` 本机退出码 0（本机有 `/opt/homebrew/bin/ffmpeg`、`ffprobe`，用例真跑）。

## 批次 205：`/api/netease/song/detail` 校验 ids（T-SEC-23）（2026-12-25）

**问题**：`songDetail` 不登录、不校验 `ids`，把查询参数原样转给上游（带站点账号的 cookie），绕过了 `songDetails` 用 `parseSongIDs` 设的 100 个上限。

**改法**：`songDetail` 也经 `parseSongIDs` 校验（1～100 个正整数，不合法回 400，不请求上游），再用 `GetSongDetails` 查询、只回第一首。成功、查不到（200 `{success:false,data:null}`）、上游失败（500）三种响应不变。仓库里没有调用这个路由的代码（前端用 `/song/details`），外部调用方可能传多个 ID，所以没有收紧成只收 1 个。

**测试**：`TestSongDetailContract` 加一组：`ids` 为空、`1,abc`、`0`、`x&limit=1`、101 个时回 400，且上游一次也没被请求。

**复跑**：换回上一版 `netease_handler.go`，FAIL：四种不合法的 `ids` 回 200，上游收到了 `/song/detail` 请求。

**验证**：`COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make go-check` 本机退出码 0。

## 批次 206：登录时用户不存在也花一次 bcrypt 的时间（T-SEC-21 耗时部分）（2026-12-25）

**问题**：登录接口找不到用户时直接回 401，跳过 bcrypt。存在的用户输错密码约 50 ms，不存在的约 5 µs，凭耗时就能判断账号在不在。

**改法**：
- `core/auth.VerifyPassword` 在 hash 为空时，比对一次常量 `absentUserHash`（按 `bcrypt.DefaultCost` 生成），再返回 false。没设密码的老账号同样走这条路，结果不变。
- `server/auth_handler.go`：先取用户的哈希（用户不存在时为空串），再统一交给 `VerifyPassword` 判断，不再先判断 `user == nil`。

**测试**：
- 新增 `server.TestLoginTakesAsLongWhetherOrNotTheUserExists`：存在的用户输错密码，与不存在的用户名、不存在的邮箱登录，各取三次里最快的一次；不存在的不得快于存在的四分之一。
- 新增 `core/auth.TestAbsentUserHashCostsTheSame`：`absentUserHash` 的代价等于 `bcrypt.DefaultCost`，hash 为空时任何密码都不相符。

**复跑**：换回上一版两个文件，FAIL：“不存在的 nobody 登录耗时 5.042µs，存在的用户输错密码 50.179708ms”，邮箱那一条同样失败。新代码加 `-race` 连跑三次都通过。

**验证**：`COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make go-check` 本机退出码 0。

**剩下的**：登录限频没做。按账号限速可以在进程内做；按 IP 限速要先确认 nginx 是否传真实 IP。

## 批次 207：房间里单首加歌防重复提交（T-WEB-106）（2026-12-25）

**问题**：房间歌单“添加歌曲”弹窗里的搜索结果、房间聊天里搜歌卡片的“+”，请求期间都不禁用。手快双击，房间歌单就多出一份（服务端不查重，见 T-ROOM-D3），并广播给全房间。批次 199 只修了多选批量。另外，搜索框按回车时不看 `isSearching`，搜索中再按会重发。

**改法**：
- 新增 `hooks/usePendingKeys`：`run(key, task)` 同一个 key 进行中时直接返回 `undefined`、不执行；`isPending(key)` 供按钮禁用。是否进行中按 ref 判断，同一帧里的第二次点击也看得到第一次的记录，state 只用来重新渲染。
- `RoomPlaylist` 的搜索结果与 `RoomChat` 的“+”都经它调用 `addSongToRoom`，请求期间按钮禁用（半透明、等待光标）。返回 `undefined` 时不提示。
- `RoomPlaylist.handleSearch` 搜索中直接返回。

**测试**：新增 e2e“房间里单首加歌：请求期间按钮禁用，同一帧里点两次只加一份”。加歌的 POST 延迟 500 ms：
- 聊天里的搜歌卡片：同一个 `evaluate` 里连点两次“+”，断言请求期间禁用、提示一次“已添加”、加完恢复、只发了 1 个请求；
- 歌单弹窗：搜索后连点两次结果，断言请求期间禁用、只发了 1 个请求。

**复跑**：换回上一版两个组件，FAIL：“等待超时：加歌期间‘+’禁用”。

**验证**：`COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make web-check web-e2e` 本机退出码 0，e2e 126/126。

## 批次 208：房间聊天限速，`/netease` 每条连接同时只跑一个（T-SEC-20）（2026-12-25）

**问题**：
- 房间 WebSocket 的聊天不限速：每条都写一次 MySQL 再广播给全房间，刷屏能把网慢成员 256 条的发送缓冲写满、把他们断开。
- `/netease 关键词` 每条起一个协程，带站点账号的 cookie 请求上游两次，没有并发上限。代理出口被限流后，所有人的播放一起失败。

**改法**：
- 新增 `core/room/chat_limit.go`：`chatBucket` 是每条连接的令牌桶，最多连发 `chatBurst`（10）条，之后每秒补 `chatPerSecond`（2）条。它只在这条连接的读循环里用，不加锁。
- `Client` 加两项：`chat`（令牌桶）和 `searching`（`atomic.Bool`）。
- `HandleMessage` 的聊天分支拆成 `handleChat`，按顺序处理：
  1. 取不到令牌：提示“发得太快了，请稍后再发”并带回原文（前端接在输入框后面，不覆盖），不存、不广播；
  2. 普通聊天照旧存储、广播；
  3. `/netease`：`searching` 已被占用时提示“上一次搜索还没完成，请稍候”并带回原文；否则另起协程搜歌，结束时复位。

**测试**：新增 `core/room/chat_limit_test.go`：
- `TestChatFloodIsThrottled`：连发 13 条，另一位成员只收到 10 条广播，发送者收到 3 条带原文的提示，聊天记录只有 10 条；等 0.5 秒后能再发。
- `TestChatBucketRefills`：令牌按时间补充，最多攒 10 个。
- `TestOnlyOneRoomSearchAtATime`：第一次搜索卡在上游时再搜，收到“上一次搜索还没完成”，上游只被请求一次；搜完后能再搜，上游共收到两次。

**复跑**：换回上一版 `manager.go`：
- `TestChatFloodIsThrottled` FAIL：第 11 条照常广播了（“应收到带着原文 "m10" 的‘发得太快’提示，实际 chat”）；
- `TestOnlyOneRoomSearchAtATime` FAIL：收不到提示。

第一次复跑时这个用例在失败后卡住：上游还有请求在等，`upstream.Close()` 一直等它们结束。已改为在 `upstream.Close()` 之后注册 `defer close(release)`，先放行。

**验证**：`COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make go-check` 本机退出码 0（含 `-race`）。

**剩下的**：多个账号、多条连接一起刷仍能让上游限流。要不要给全站限制同时搜歌的数量，看上游的实际限额再定。

## 批次 209：放歌时的歌单续期改为最多每小时一次（批次 203 的审查）（2026-12-25）

**问题**：批次 201–207 的独立审查发现，批次 203 在每次写播放状态时都 `EXPIRE` 歌单。加歌、删歌、排序经 `playlistStore.update` 在 WATCH 歌单期间读、改、写，`EXPIRE` 会改动这个键，让 WATCH 失效、事务作废重来。房主每 5 秒上报一次，play、pause、seek、切歌时也上报；连撞 3 次，加歌就回“playlist kept changing”。审查者用真实 Redis 复现过。

**改法**：`SetPlaybackState` 的 pipeline 里把 `EXPIRE 歌单` 换成 `TTL 歌单`（读取不算改动）。执行后剩余时间不到 `roomTTL - playlistRenewEvery`（23 小时）才单独发一次 `EXPIRE`：放歌期间最多每小时续期一次，歌单不存在（-2）或没有过期时间（-1）时什么也不做。

**测试**：新增 `cache.TestPlaybackStateDoesNotAbortPlaylistEdits`，在真实 Redis 上运行：WATCH 着歌单，中间调用一次 `SetPlaybackState`，再提交 ZADD，事务应成功。原有的 `TestPlaybackStateRenewsRoomPlaylist`（剩余 1 小时时写播放状态，续回 24 小时）照常通过。

**复跑**：换回上一版 `room_cache.go`，新用例 FAIL：“房主上报不应让 WATCH 着歌单的改动作废，实际 redis: transaction failed”。

**验证**：`COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make go-check` 本机退出码 0。

## 批次 210：公告接口请求体不合法时仍回 JSON（批次 202 的审查）（2026-12-25）

**问题**：批次 202 统一用 `decodeJSON` 解码，它失败时回纯文本。公告接口的错误原来都是 JSON `{success:false, message}`，前端 `api/announcement.ts` 显示其中的 message。请求体格式不对、或管理员粘贴超过 256 KiB 的正文时，前端只能显示“公告接口请求失败：HTTP 400/413”。

**改法**：`server/request_json.go` 拆成两层：
- `readJSON` 负责限长、解码、记 Warn，只返回该回的状态码（413 或 400）；
- `decodeJSON` 在它之上回纯文本错误。

公告的 `decodeAnnouncementRequest` 用 `readJSON`，经 `announcementFail` 回 JSON：400 是原来的“请求参数错误”，413 是新增的“公告内容太长”。archtest 的说明与报错文案同步更新。

**测试**：新增 `server.TestAnnouncementBodyErrorsStayJSON`：管理员发格式错误、超长的请求体，分别应回 400 与 413，响应是 `{success:false, message}`。

**复跑**：换回上一版两个文件，FAIL：两种情况都回了纯文本“Invalid request body”“Request body too large”。

**验证**：`COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make go-check` 本机退出码 0。

**审查的其他结论**：
- 专辑上传 `UploadTracksToAlbumHandler` 直接 `ParseMultipartForm`、不限总大小，已记在 T-SEC-D3（待决定）。
- 房间接口格式错误时的文案从“无效的请求”变成英文，前端不依赖这段文字，保持不变。

## 批次 211：房间聊天重连后补上断线期间的消息（T-WEB-100 的前一半）（2026-12-25）

**问题**：`RoomChat` 只在房间 id 变化时取一次聊天记录。重连时 `connection_state: connected` 只重取成员和歌单，服务端也不重发消息。断线期间别人的发言再也看不到，要离开房间再回来。

**改法**（`web/ui/src/components/room/RoomChat.tsx`）：
- 拆成两个 effect：换房间时清空列表；`isConnected` 变真时（服务端把这条连接注册进房间之后，进房和每次重连都会触发）取最近 50 条记录。连上之后的发言都会广播过来，连上之前的都在记录里，中间没有空档。
- 新增模块内的 `mergeChat(shown, history)`：按 id 去重，同一条以记录里的为准，再按 id 排序（服务端的 id 随写入递增，广播与记录里的相同）。比这 50 条更早的、记录查完之后才广播来的都保留。旧版后端没有 id 的广播（负数 id）排在最后，保持收到的先后。原来进房时 `[...记录, ...不在记录里的广播]` 的合并由它代替。

**测试**：新增 e2e“房间聊天断线重连后补上断线期间别人的发言”。步骤：
1. 进房，记录里有 1 条；
2. 收到 1 条广播；
3. 把记录换成 3 条，突然断开房间连接；
4. 等重连后显示第 3 条，断言每条只显示一次、按先后排列。

原有的“进房时聊天记录晚到”照常通过。第一次写的用例里，一条文本是另一条的子串，计数多了 1；已改用互不包含的文本。

**复跑**：换回上一版 `RoomChat.tsx`，FAIL：“等待超时：重连后补上断线期间的发言”。

**验证**：`COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make web-check web-e2e` 本机退出码 0，e2e 127/127。

**剩下的**：链路半开时发出的消息会悄悄丢失，要在发出后、收到自己的回显之前把原文留作草稿。这需要按内容匹配自己的回显，另做。

## 批次 212：设置页按同一条规则判断“已绑定网易云”；资料页显示用户名、邮箱的校验错误（T-WEB-101、T-WEB-102）（2026-12-25）

**问题**：
- 设置页只看网易云用户名判断是否绑定，资料页与收藏页是用户名或 UID 有一个就算（批次 177）。只填了 UID 的用户在设置页看到“还未绑定网易云账号”。
- 资料页校验时设置了 `errors.username`、`errors.email`，但两套表单（简化视图、完整档案）都不显示，只出现“请检查表单信息并修正错误”。`neteaseUsername` 的错误从不会被设置，渲染它的两段是死代码。

**改法**：
- `utils/userFields.ts` 新增 `isNeteaseBound(user)`：网易云用户名、UID 有一个就算。设置页、资料页、收藏页共用（收藏页的三处判断与请求歌单的 effect 都改用它）。
- `ProfileView`：
  - 新增 `FieldError`（`full` 时用完整档案的样式），两套表单的用户名、邮箱、UID 下面都用它显示错误；
  - 新增 `editField(field, value)`：改值的同时清掉这一栏的错误，两套表单 5 个字段的 `onChange` 都用它；
  - 删掉网易云用户名那两段死的错误渲染，以及按它切换的边框样式。

**测试**：新增两条 e2e：
- “设置页：只绑了网易云 UID 也显示‘已绑定’”：只有 UID 时显示“网易云账号已绑定”，都没有时显示“还未绑定网易云账号”，两种提示不同时出现。
- “个人资料页：用户名、邮箱校验不过时在那一栏下面说明原因”：简化视图与完整档案各跑一遍。清空用户名、邮箱填 `not-an-email`、点保存后两条错误都显示；改了邮箱后只有邮箱的错误消失；没有发出 PUT。

**复跑**：
- 换回上一版 `SettingsView.tsx`，第一条 FAIL：“等待超时：只绑了 UID：显示已绑定”。
- 换回上一版 `ProfileView.tsx`，第二条 FAIL：“等待超时：简化视图：用户名一栏说明为空”。

**验证**：
- `COREPACK_HOME=/tmp/bt1q-corepack GOTOOLCHAIN=local make web-check web-e2e` 本机退出码 2：web-check 通过，e2e 15/129 失败。当时本机 1 分钟负载 18–20，主要是系统进程（siriknowledged、Spotlight 的 mdworker）。
- 负载降到约 11 后逐条重跑那 15 条，14 条通过。剩下的“离开房间后点播放：从进房前的进度播放…”连续 3 次失败（应到 8.5 秒左右，实际 7.3 秒左右）。
- 把这批改的 4 个源文件换回 HEAD（批次 211，当时 127/127 通过）重新构建，这条同样失败。所以它不是这批引入的，是本机当前环境的问题（音频播放推进得慢）。
- 在 mac-air 上跑完整 e2e 做确认，结果补在下一批的记录里。

## 批次 213：收藏页歌单详情先看状态码，“重试”重发失败的那个请求（T-WEB-103）（2026-12-25）

**问题**：
- `Collections.fetchPlaylistDetail` 不看状态码就 `json()`。上游失败时服务端回 500 纯文本，解析抛错后提示“请检查网络连接”。同文件的歌单列表早已修过这个问题。
- 错误页的“重试”固定调用 `fetchUserPlaylists`：打开歌单详情失败后点重试，重取的是歌单列表。

**改法**：
- `error` 状态改为 `{ message, retry }`。`fetchUserPlaylists` 与 `fetchPlaylistDetail` 失败时经各自的 `fail(message)` 记下重发自己的办法，错误页的“重试”调用 `error.retry`。
- 详情先看 `response.ok`，失败时提示“获取歌单详情失败”。
- 删掉详情里打印响应与前 5 首歌的调试日志。

**测试**：新增 e2e“收藏页打开歌单详情失败（服务端回 500 纯文本）”。详情第一次回 500 纯文本，应提示“获取歌单详情失败”而不是网络问题；点“重试”后打开详情。断言详情请求共 2 次，歌单列表没有重取。写用例时发现夹具先取 body 再取 status，计数要在 body 里加。

**复跑**：换回上一版 `Collections.tsx`，FAIL：“服务端回了 500，不应提示成网络问题”。

**验证**：
- 在 mac-air（M4，10 核，1 分钟负载约 2）上运行，退出码都是 0，e2e 130/130：
  ```
  rsync -az --delete --exclude .git --exclude node_modules --exclude dist --exclude '.env*' --exclude .claude ./web/ui/ mac-air:remote-tests/bt1qfm-web/
  ssh mac-air 'zsh -lc "cd ~/remote-tests/bt1qfm-web && corepack yarn install --immutable && node scripts/check-conventions.mjs src && corepack yarn typecheck && corepack yarn build && node scripts/check-tailwind-classes.mjs src dist; node e2e/run.mjs"'
  ```
- 补记批次 212：同一台 mac-air 上用批次 212 的代码跑全量 e2e，127/129。两条失败的单独重跑都通过；本机连续失败的“离开房间后点播放”在 mac-air 上通过。偶发失败记为 T-TOOL-12。

**推送**：用户同意后，本地 master 推到 origin（`7029291..5b48c98`）。
- CI 与 Docker Image CI 在跑。
- Frontend Deploy 失败在“Setup SSH Key”（`ssh-keyscan` 连不上部署机）。安装依赖、构建、打包都成功，上传部署被跳过，线上前端没有变化。这是部署机或 secrets 的问题，不是代码问题。

## 批次 214：CI 改为从 Go 模块代理编译 MinIO（T-TOOL-13）（2026-12-25）

**问题**：推送 master 后，CI 的 go 任务在“Install ffmpeg and MinIO”失败：`curl: (22) The requested URL returned error: 410`。
- 用 `curl -I` 核对：`dl.min.io/server/minio/release/linux-amd64/minio` 与 `.../archive/` 都是 410。`dl.min.io/aistor/...` 是 200，但那是商业版，需要许可证，不用它。
- Docker Hub 的 `minio/minio`、`minio/mc` 取标签返回 UNAUTHORIZED（对照组 `library/redis` 正常列出 1296 个标签），镜像已删除。只剩冻结在 2025.7 的 `bitnamilegacy/minio`。
- 结果：`make go-check` 在 CI 里一次都没跑起来，MySQL 测试从未在 CI 里执行。

**改法**：CI 改为 `CGO_ENABLED=0 GOBIN="$RUNNER_TEMP/bin" go install github.com/minio/minio@v0.0.0-20251015172955-9e49d5e7a648`，打印版本后把目录加进 `$GITHUB_PATH`。
- 这个 pseudo-version 对应 commit `9e49d5e7a648`，与本机 brew 的 `RELEASE.2025-10-15T17-29-55Z` 相同，本地和 CI 用同一份 MinIO。
- 模块的 go.mod 没有 `replace`，要求 `go 1.24.0`，项目的 Go 1.25 可以直接 `go install`。
- 测试仍由 `internal/testminio` 从 PATH 找 `minio` 自己起服务，本地与 CI 走同一条路径。

**验证**：
- 交叉编译 `GOOS=linux GOARCH=amd64`：退出码 0，113 秒（含下载依赖），产物是静态链接的 x86-64 ELF。
- 本机按 CI 的命令装到临时 `RUNNER_TEMP`，放在 PATH 最前，`go test -count=1 -v ./storage/ ./core/audio/ ./cmd/ ./server/` 退出码 0。105 个 PASS，跳过的 5 个都是要 MySQL 的测试，没有残留的 minio 进程。
- Linux runner 上的结果要推送后才能看到。

**顺带核对的另外两个失败**（记为 T-TOOL-D1，需要用户检查服务器）：
- Docker Image CI 的 build-and-push 成功，新镜像已在 Docker Hub 的 `zzhihong/1qfm:latest`；deploy 步骤 `dial tcp …: i/o timeout`。
- Frontend Deploy 在 `ssh-keyscan` 失败。
- 两者都是 GitHub runner 连不上部署机，线上前后端都没变。

**推送后**：用户同意后推到 origin（`5b48c98..e3a51a1`）。CI 全部通过：
- go 任务 4 分 42 秒，“Install ffmpeg and MinIO”成功。`go test -race -count=1 ./...` 的 13 个有测试的包全部 ok，其中 `repository` 包的 MySQL 测试第一次在 CI 里执行。
- web 任务 6 分 3 秒。
- Docker Image CI 与 Frontend Deploy 仍失败在连部署机这一步（T-TOOL-D1）。

## 批次 215：聊天助手的聊天记录不再冲掉先发的消息（T-WEB-104）（2026-12-25）

**问题**：`ChatChannel` 取回聊天记录后直接 `setMessages(data.messages)`。记录回得比用户的第一句晚时，这句和它的回复都被冲掉。另外，换账号时如果新账号的记录取不到，上一个账号的消息会留在界面上。

**改法**：
- 取记录挪到模块级的 `fetchChatHistory()`，取不到时返回空列表。删掉组件里的 `loadChatHistory`。
- 初始化 effect 先清空列表，记录回来后 `setMessages(sent => [...history, ...sent])`，排在取回前已经加进列表的消息之前。cleanup 把 `stale` 置真，过期的响应（StrictMode 下第一次的 effect、换账号前的请求）不用。
- 没有和 `RoomChat` 共用 `mergeChat`：聊天助手的本地消息 id 是 `Date.now()`，与服务端 id 不能比较，按 id 排序会排错。服务端收到 WebSocket 消息时才存这句，记录请求在连上之前就已发出，记录里一般不会已有它。

**测试**：
- `openChat` 加 `responses` 参数，可以覆盖默认的空聊天记录。
- 新增 e2e“聊天助手：聊天记录回得比第一句晚时排在前面…”：记录推迟 4 秒回来，先发一句、收到回复，再等记录回来。断言三者都在，按“聊天记录、第一句、回复”排列。

**复跑**：换回 HEAD 的 `ChatChannel.tsx` 并重新构建，FAIL：“聊天记录回来后第一句和回复不应被冲掉，位置 85,-1,-1”。

**验证**：本机（1 分钟负载约 7.8）`make web-check web-e2e` 退出码 0，e2e 131/131。

## 批次 216：公告管理的发布与编辑合成一个弹窗，错误显示在弹窗里，提交按钮放进表单（T-WEB-105）（2026-12-25）

**问题**：
- 错误横幅渲染在页面上，被弹窗和遮罩盖住：发布或更新失败时弹窗里什么也不出现。
- “发布公告”“更新公告”按钮在 `</form>` 之外，直接绑 `onClick`，所以 `required` 不起作用。标题留空点发布时，弹窗里同样什么也不出现。
- 发布与编辑两个弹窗是复制出来的两份（各约 80 行），`createAnnouncement` 与 `updateAnnouncement` 也几乎一样。只修一份，另一份会继续带着同样的问题。

**改法**：
- 新增模块级的 `AnnouncementDialog`（`editing` 为 null 时是发布新公告），两处共用。
  - `<form>` 包住表单项和底部按钮，提交按钮是 `type="submit"`，浏览器先按 `required` 校验。
  - 错误放在弹窗里（`role="alert"`），在滚动区域之外，始终可见。
- 状态：`showCreateForm`/`showEditForm`/`editingAnnouncement` 合成 `dialog: { editing } | null`，`creating`/`updating` 合成 `saving`。弹窗错误用单独的 `formError`，页面上的 `error` 只放加载与删除失败。
- `save()` 按 `editing` 选择更新或发布接口。失败时弹窗与填好的内容都留着；成功后关掉弹窗、提示成功、重新加载。
- 三处“3 秒后清除成功提示”合成 `flashSuccess`。`emptyForm` 只写一次。类型下拉的 `as any` 改成 `as CreateAnnouncementRequest['type']`。
- 保留原来的行为：关掉编辑弹窗清空表单；关掉发布弹窗时草稿留着。

**测试**：`openAnnouncementManager`、`announcementDialog`、`dialogButton` 三个辅助函数，新增 3 条 e2e：
- 标题留空点“发布公告”：标题输入框触发 `invalid`，不发请求，弹窗留着。
- 发布第一次回 400“请求参数错误”：原因显示在弹窗里，填好的标题留着。再点发布成功：弹窗关掉，提示“公告创建成功”，共 2 次 POST 且带上标题。
- 编辑一条公告、只改标题后更新：PUT 带上新标题和原来的内容、版本号、类型，弹窗关掉并提示更新成功（为这次合并加的保护）。

**复跑**：换回 HEAD 的 `AnnouncementManageView.tsx` 并重新构建，前两条 FAIL：
- “标题输入框应触发 invalid”；
- “等待超时：弹窗里显示失败原因”。

编辑那条 PASS，符合预期。

**验证**：本机（1 分钟负载约 3.4）`make web-check web-e2e` 退出码 0，e2e 134/134。

**发现**：本机第一次跑 `E2E_ONLY=公告管理` 时，收尾删除临时目录报 `ENOTEMPTY`，汇总行没有打印。重跑通过，记为 T-TOOL-14。

## 批次 217：e2e 收尾删除临时目录时重试，收尾失败不再吞掉汇总（T-TOOL-14）（2026-12-25）

**问题**：
- Chrome 主进程退出后，辅助进程还会往 profile 里写一会儿文件。`removeDir` 的 `rmSync` 与之竞争，报 `ENOTEMPTY`。
- 收尾放在 `main` 的 `finally` 里逐个 `await`，一步抛错，后面的收尾都不做，汇总行打印不出来，进程以未捕获的异常退出。批次 216 本机出现过一次。

**改法**：
- `removeDir` 加 `maxRetries: 10`。按 Node 24 文档，`recursive: true` 时，遇到 `ENOTEMPTY`、`EBUSY` 等错误会按 `retryDelay`（默认 100ms）线性退避重试。
- 收尾逐步 `try/catch`：失败的那一步打印“收尾失败（不影响测试结果）”，其余照常执行，汇总与退出码按用例结果给出。

**验证**：
- 最小复现：子进程在目录里持续写文件 400ms，同时 `rmSync`。不带重试 10/10 失败，`maxRetries: 10` 0/10 失败。
- 在 runner 的临时副本里注入一个会抛错的收尾步骤：
  - 新代码打印“收尾失败（不影响测试结果）：注入的收尾失败”和“全部 1 个测试通过”，退出码 0；
  - HEAD 的 runner 直接抛 `Error: 注入的收尾失败`，退出码 1，没有汇总。
- `E2E_ONLY=公告管理` 连跑 3 次，都是 4/4 通过，没有出现收尾失败。

## 批次 218：minio 命令行改用 InitMinio 建好的客户端，删掉第二个客户端构造函数（T-TOOL-11）（2026-12-25）

**问题**：`1qfm_server minio` 先调 `InitMinio`，又用 `storage.NewMinioClient(endpoint, accessKey, secretKey, bucket, useSSL)` 另建一个客户端。
- 第二个客户端没带 `MinioRegion`。
- 两个构造函数各管一份配置，以后加选项（超时、传输设置）要改两处。

**改法**：
- 删掉 `storage.MinioClient` 类型与 `NewMinioClient`。`Objects(bucket, prefix)`、`DeleteDirectory(bucket, dir)` 改成包级函数，用 `InitMinio` 建好的客户端。
- `Objects` 不再先查 `BucketExists`：`InitMinio` 已确保桶存在，桶不存在时 `ListObjects` 自己会报错。
- `cmd/minio.go` 去掉第二次建客户端，`storage/minio_mc_test.go` 跟着改调用。
- `InitMinio` 每次写一个测试对象再删掉，这是它验证读写删权限的约定，保留。

**验证**：
- 存储层两个真实 MinIO 测试（删除目录不碰同号前缀、按前缀递归列出）通过。
- 本机起一个 `MINIO_SITE_REGION=cn-north-1` 的 MinIO，用构建出的二进制、`MINIO_REGION=cn-north-1` 跑：
  - `minio -s`：退出码 0，列出空桶的概况与统计；
  - `minio -d -p nothing`：报“目录 nothing/ 为空或不存在”。
  - 跑完停掉 MinIO、删掉临时目录，没有残留进程。
- 本机 `make go-check` 退出码 0。

这一批是删除与合并，行为不变（区域此前由 minio-go 按桶位置自动探测，所以对 MinIO 看不出差别），没有新增会在旧代码上失败的测试。

## 批次 219：兜底路由不再发出 web/ui 源码目录，只负责 404 与 OPTIONS 预检（T-DEAD-09）（2026-12-25）

**问题**：`Start()` 最后一条路由是 `http.FileServer(http.Dir(cfg.WebAppDir))`，`WebAppDir` 固定为相对路径 `web/ui`。
- 生产镜像里没有这个目录，一律 404。
- 本地在仓库根目录 `go run .` 时，它带目录列表发出 `web/ui` 的源码、`node_modules/` 与可能存在的 `.env*`。服务监听所有网卡，局域网也能访问。
- 它又不能直接删。核对 gorilla/mux v1.8.1 的源码：`Router.Match` 只在匹配到路由、且 `MatchErr == nil` 时套中间件。API 路由大多用 `.Methods(...)` 限定方法，OPTIONS 预检对不上方法，记为 `ErrMethodMismatch` 后继续往下找。落到不限方法的兜底路由时，`Route.Match` 清掉这个错误，CORS 中间件才应答 200。没有兜底路由时，预检回 405、不带 CORS 头。

**改法**：
- CORS 中间件从 `Start()` 里的匿名函数抽成 `cors`，与 `newRouter()` 一起建路由器。
- 兜底路由抽成 `addFallback(router)`，处理函数改为 `http.NotFoundHandler()`，注释写明它为什么必须是最后一条路由。
- 删掉 `config.WebAppDir` 与启动日志里的 `ui_url`（这个地址从来打不开应用：浏览器跑不了 `src/main.tsx`）。

**测试**：新增 `server/router_test.go` 的 `TestFallbackAnswersPreflightAndServesNoFiles`。在临时目录下建 `web/ui/src/main.tsx` 并 `t.Chdir` 过去，用 `newRouter` 加一条限定 GET 的路由，再调 `addFallback`。断言：
- OPTIONS 回 200 且带 `Access-Control-Allow-Origin: *`；
- GET 交给注册的路由；
- `/`、`/src/`、`/src/main.tsx` 都回 404。

**复跑**：把 `addFallback` 换回 `http.FileServer(http.Dir("web/ui"))`，FAIL：`/` 与 `/src/` 回 200 目录列表，`/src/main.tsx` 回 200 源码。

**验证**：本机 `make go-check` 退出码 0。

**发现**：README 写的 `/health`、`/health/db`、`/health/redis` 没有路由，记为 T-API-08。

## 独立审查：批次 208、211–217（2026-12-25）

一个只读子代理逐个读了 8 个提交的改动和上下文，报告 5 个问题。我逐条核对代码后都记进任务池：
- T-TOOL-15：聊天限速测试不稳定。本机 `-count=100` 失败 78 次，已复现。
- T-SEC-24：限速状态挂在连接上，重连就重置。
- T-WEB-107：收藏页详情一直失败时回不到列表。
- T-WEB-108：公告保存途中关掉弹窗，失败原因看不到。
- T-WEB-109：聊天助手的聊天记录可能显示两份。

没发现问题的提交：
- 8b219a8：`isConnected` 在服务端确认注册后才为真，取记录一定在注册之后。
- 5b48c98。
- e3a51a1：在 proxy.golang.org 核对了版本对应的 commit。
- c9ca1ce。

## 批次 220：聊天限速测试不再假定广播先于提示到达（T-TOOL-15）（2026-12-25）

**问题**：`TestChatFloodIsThrottled` 读发送者的消息时，假定 10 条自己的广播都先于 3 条“发得太快”的提示到达。
- 提示经 `SendToUser` → `trySend` 直接写进发送缓冲。
- 广播要先进 Hub 的 `broadcast` channel，再由 `Run` 协程投递。
- 两者之间谁先到没有保证。本机 `go test ./core/room -run 'TestChatFloodIsThrottled$' -count=100` 失败 78 次，报错为“实际 chat m9”这类。CI 单次运行多数能过，所以时好时坏。

这里改的是测试的假设，产品行为没有错：提示早于自己那条广播到达，不影响用户。

**改法**：读发送者的 `chatBurst+3` 条消息，按类型分开。断言广播正好 `chatBurst` 条，提示里的原文依次是 m10、m11、m12（提示之间按发送顺序）。出现其他消息时报错。

**验证**：
- 修正后 `-count=300` 全部通过，`-race -count=50` 全部通过。
- 同文件的 `TestOnlyOneRoomSearchAtATime`、`TestChatBucketRefills` 各 `-count=200`，0 次失败。
- `go test ./core/room -count=1` 通过。

## 批次 221：公告管理保存途中不能关弹窗（T-WEB-108）（2026-12-25）

**问题**：批次 216 之后，保存途中点遮罩或“取消”能关掉弹窗。
- 之后请求失败只写进弹窗的 `formError`，页面上什么也不显示。批次 216 之前写进页面横幅，关掉后还看得到。
- 关掉后又打开别的弹窗时，前一次保存成功时的 `setDialog(null)`、`setForm(emptyForm)` 会关掉新弹窗、清空刚写的内容。这一点旧代码也有。

**改法**：`closeDialog` 在 `saving` 时直接返回（遮罩与“取消”都走它），“取消”按钮在保存期间禁用。两个问题一起消失。

**测试**：新增 e2e“公告管理：保存途中点遮罩或‘取消’关不掉弹窗…”。发布请求推迟 1.5 秒后回 400，保存中先点遮罩，再点“取消”，每步之后断言弹窗还在，最后断言失败原因显示在弹窗里。

**复跑**：换回 HEAD 的 `AnnouncementManageView.tsx`，FAIL：“保存途中点遮罩不应关掉弹窗”。

**验证**：本机 `make web-check web-e2e` 退出码 0，e2e 135/135。

## 批次 222：收藏页打开歌单详情失败时可以返回歌单列表（T-WEB-107）（2026-12-25）

**问题**：批次 213 让错误页的“重试”重发失败的那个请求。打开歌单详情一直失败时（私密或已删除的歌单，上游一直回 500），点“重试”一直失败，页面上没有回到列表的办法。批次 213 之前，“重试”重取歌单列表，顺带回到列表页。

**改法**：错误状态加一个可选的 `back`，只有打开详情失败时才有（`() => setError(null)`，歌单列表已经在内存里）。错误页在“重试”旁边显示“返回歌单列表”。

**测试**：新增 e2e“收藏页打开歌单详情一直失败时，错误页可以‘返回歌单列表’，不重取列表”。详情一直回 500 纯文本，点“返回歌单列表”后回到列表，歌单列表请求次数不变。

**复跑**：换回 HEAD 的 `Collections.tsx`，FAIL：“详情失败的错误页应有‘返回歌单列表’”。

**验证**：本机 `make web-check web-e2e` 退出码 0，e2e 136/136。

## 批次 223：聊天助手的聊天记录回来之前不能发送，回来后直接替换（T-WEB-109）（2026-12-25）

**问题**：批次 215 把聊天记录插到已有消息前面，不去重。本地消息的 id 是 `Date.now()`，和服务端的 id 对不上。服务端处理 `/api/chat/history` 若慢在查询之前，用户已发出第一句且回复已存库时，查出的记录里已经有这两条，页面上各显示两遍。

**改法**：
- 新增 `historyLoaded`。记录回来之前，输入框与发送按钮禁用，placeholder 显示“正在加载聊天记录...”，`handleSendMessage` 也不发。
- 记录回来后直接 `setMessages(history)`：回来之前列表里不会有本地消息，不丢也不重复。
- `fetchChatHistory` 加 `AbortSignal.timeout(5000)`：5 秒没回来按取不到处理，返回空列表、放开输入框，不让一个卡住的请求挡住聊天。
- 过期响应（StrictMode 第一次的 effect、换账号前的请求）仍按 `stale` 丢掉。

**测试**：批次 215 那条 e2e 换成两条：
- 记录推迟 2 秒：连上之后输入框仍禁用；记录回来后输入框可用。发一句并收到回复后，记录、第一句、回复各出现一次，按这个顺序排列。
- 记录推迟 60 秒：先显示“正在加载聊天记录...”，约 5 秒后放开输入框。

现有用例按 placeholder“和小Q聊聊音乐吧...”找输入框，本来就先等它出现，所以会自然等到记录回来。

**复跑**：换回 HEAD（批次 215）的 `ChatChannel.tsx`，两条都 FAIL：
- “聊天记录回来之前输入框应禁用”；
- “等待超时：等聊天记录时输入框禁用”。

**验证**：本机 `make web-check web-e2e` 退出码 0，e2e 137/137。

## 批次 224：聊天限速与“同时只跑一个搜歌”按用户算，重连不重置（T-SEC-24）（2026-12-25）

**问题**：批次 208 的令牌桶 `chat` 与 `searching` 挂在 `Client` 上，每次 WebSocket 升级都 `NewClient` 一个新的。
- 断线重连就拿回 10 条连发额度。
- 发 `/netease a` 后立刻重连再发 `/netease b`：旧连接的搜歌协程只在旧 `Client` 上 `Store(false)`，新连接照样能搜。连着重连，就能同时有任意多个搜歌请求上游。T-SEC-20 要防的“上游把代理出口限流”仍能被触发。

**改法**：
- `chat_limit.go` 新增 `chatLimits`：带锁的 `map[userID]*userChat`，`userChat` 里是令牌桶与 `searching`。提供 `take(userID, now)`、`startSearch(userID)`、`endSearch(userID)` 三个方法。
- `RoomManager` 持有一份 `chat chatLimits`（零值可用），`handleChat` 改用它。`Client` 删掉 `chat`、`searching` 两个字段，`hub.go` 不再引入 `sync/atomic`。
- 同一账号同时在几个房间里时共用一份。条目不删：每个发过聊天的用户一条，几十字节。

**测试**：新增两条：
- `TestChatRateLimitSurvivesReconnect`：用完 10 个令牌后重连，新连接发的一条收到“发得太快”和原文。
- `TestOneSearchPerUserAcrossReconnects`：旧连接的搜歌在等上游时重连，新连接再搜收到“上一次搜索还没完成”，上游只收到 1 次搜索。

原有的 `TestOnlyOneRoomSearchAtATime` 改用 `waitSearchDone(t, m, userID)` 等搜歌结束。

**复跑**：三个源文件换回 HEAD，测试里的 `waitSearchDone` 临时改成等 200 毫秒（旧代码没有 `m.chat`）。两条新用例都 FAIL：
- “实际 chat 重连后的一条”；
- “用户 1 等不到下一条消息”（新连接又起了一次搜歌）。

**验证**：
- `go test -race ./core/room` 通过；限速与搜歌相关的 4 条测试 `-count=30` 全部通过。
- 本机 `make go-check` 退出码 0。

## 批次 225：专辑、曲目、房间名按列宽检查长度（T-API-07 前半）（2026-12-25）

**问题**：这些写进 VARCHAR 列的字段都不查长度：
- 创建专辑的 `artist`、`name`、`coverPath`（255）与 `genre`（100）；
- 上传曲目的 `title`、`artist`、`album`（255）；
- 房间名（`rooms.name` 100）。

严格模式下 Error 1406，接口回 500。另外：
- 专辑简介是 TEXT（65535 字节），请求体上限 256 KiB，也能超出。
- 不带房间名时默认“用户名的房间”，用户名 98 个字符以上就超出列宽。
- 专辑批量上传用文件名当标题，文件名长了同样超出。

**改法**：
- 通用的 `textField`（原 `userField`，现在不只用于 users 表）与 `tooLongField` 挪进新文件 `server/text_fields.go`。新增：
  - 常量 `maxMediaTextLength`、`maxGenreLength`、`maxDescriptionBytes`、`maxRoomNameLength`；
  - `truncateRunes`，按字符截断服务端生成的值。
- `CreateAlbumHandler` 检查 4 个字段，简介另按字节检查；`UploadTrackHandler` 检查 3 个字段。超长都回 400，并说明是哪个字段。
- 专辑批量上传：文件名当标题时截到 255 个字符，不因此让这一首失败。
- `CreateRoomHandler`：房间名超长回 400；默认房间名截断用户名，让总长不超过 100。
- 前端新增 `utils/mediaFields.ts`。专辑表单的歌手、专辑名、风格、简介，上传表单的标题、歌手、专辑都加了 `maxLength`。简介按 21845 个 UTF-16 码元：每个码元最多 3 个 UTF-8 字节，一定放得下。
- `testrepo.Rooms` 补上 `Create` 与 `ExistsByID`（与 MySQL 实现一样不看状态），本机可以走真实的 `RoomManager.CreateRoom`。

**测试**（`server/text_fields_test.go`）：
- `TestCreateAlbumChecksColumnWidths`：各字段正好到列宽时创建成功；逐个超出时回 400 且不交给仓库（简介用 21846 个汉字，即 65538 字节）。
- `TestUploadTrackRejectsTooLongMetadata`：3 个字段逐个超长回 400，不建曲目记录。
- `TestAlbumUploadTruncatesLongFileNameTitle`：275 个汉字的文件名建成的曲目，标题是前 255 个字。
- `TestCreateRoomNameFitsTheColumn`：101 个字的房间名回 400；用户名 100 个字时，默认房间名是 97 个字加“的房间”。

**复跑**：三个处理函数文件换回 HEAD，四条都 FAIL：
- 专辑：genre 超长时“实际 201”；
- 曲目：3 个字段都“实际 201”，“建了 3 条”；
- 专辑上传：“标题应截到 255 个字符”；
- 房间：“实际 200”。

**验证**：本机 `make check` 退出码 0，e2e 137/137。

**没有做的**：创建专辑失败时前端固定提示“创建专辑失败”，不显示服务端原因。服务端的原因是英文，直接显示反而在中文界面里冒出英文；有了 `maxLength`，正常使用碰不到。

## 批次 226：聊天记录晚到时排在已收到的消息前面，不再替换（修批次 223 引起的 CI 失败）（2026-12-25）

**问题**：推送 ac36f4b 后 CI 的 web 任务失败：`FAIL 聊天助手：回复与随后的歌曲卡片合成一条消息…等待超时：歌曲卡片渲染`。批次 223 在聊天记录回来时直接 `setMessages(history)`，前提是“记录回来之前列表里不会有消息”。这个前提不成立：用户发不出消息，但 WebSocket 照样能收到消息。CI 机器慢，记录请求晚于测试推送的回复回来，回复被替换掉，后面的歌曲卡片找不到要合并的那条消息。

**复现**：在本机把那条卡片用例的聊天记录推迟 200 ms、推送回复后等 400 ms，HEAD 上的失败信息与 CI 相同；改动后通过。复现用的改动没有提交。

**改法**：记录回来时 `setMessages(received => [...history, ...received])`，记录排在已收到的消息前面。记录回来之前用户发不出消息，列表里没有他的消息，不会和记录重复，批次 223 要防的重复仍然防住。

**测试**：新增 e2e“聊天助手：聊天记录晚于 WebSocket 收到的回复回来时排在前面，不冲掉这条回复”。聊天记录推迟 2 秒，期间推送一条完整回复；记录回来后，回复还在，记录排在它前面。HEAD 上失败（“聊天记录回来后不应冲掉已收到的回复”）。

**验证**：mac-air 上前端全量检查（conventions、typecheck、build、tailwind 类检查、e2e）退出码 0，e2e 138/138。本机全量 e2e 在负载 7.0 时只有已知的计时用例“歌词页：用滚轮手动滚动后 2 秒内…”（T-TOOL-12）失败一次，单独重跑 3/3 通过。
