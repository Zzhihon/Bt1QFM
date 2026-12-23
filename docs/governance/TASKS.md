# 治理任务池

状态：`TODO` 待做 · `DONE` 已完成（见 PROGRESS.md 对应批次） · `DECIDE` 需要产品/负责人确认，未实施

优先级：P0 安全或数据正确性 · P1 稳定性/性能 · P2 结构熵 · P3 体验与工具

## 安全（SEC）

| ID | P | 状态 | 问题 | 证据 | 方案 |
|---|---|---|---|---|---|
| T-SEC-01 | P0 | DONE | 房间 WebSocket 不校验 token，`userId`/`username` 直接取自 query，任何人可冒充任何用户（含房主）控制房间 | `server/room_handler.go` `WebSocketHandler` 的 `// TODO: 验证 token` | 用 `auth.ParseToken` 校验，身份取自 claims；query 中 `userId` 与 claims 不一致直接 403 |
| T-SEC-02 | P0 | DONE | JWT 签名密钥硬编码为 `your-secret-key`，仓库公开 → 任何人可伪造任意用户 token | `core/auth/auth.go:13` | 读取 `JWT_SECRET`；未设置时沿用旧值并打印 Error 日志（不让现有登录全部失效），见 T-SEC-D1 |
| T-SEC-03 | P0 | DONE | 种子用户的用户名、邮箱、手机号、明文密码硬编码在公开仓库 | `db/database.go` `migrateInitialUserAndTracks` | 改为仅在设置 `BOOTSTRAP_ADMIN_*` 环境变量时执行；删除硬编码凭据；同时消除 `db -> core/auth` 违规 |
| T-SEC-04 | P0 | DONE | `/ws/stream/{track_id}` 无鉴权，前端无调用方；任何人可按 ID 拉取任意用户的私有曲目，且每个连接拉起一个 ffmpeg 进程 | `server/ws_stream.go`，`grep ws/stream web/ui/src` 无结果 | 删除端点与实现 |
| T-SEC-05 | P1 | DONE | `VerifyPassword` 在 Debug 日志打印密码哈希前 10 位与长度 | `core/auth/auth.go` | 删除这些日志 |
| T-SEC-D1 | P0 | DECIDE | 设置真正的 `JWT_SECRET` 会让所有已签发 token 失效（用户需重新登录一次） | — | 需要负责人在生产环境配置 `JWT_SECRET` 并接受一次性重新登录；种子用户密码已在 git 历史中，需要轮换 |
| T-SEC-06 | P1 | DONE | `InitMinio` 把 AccessKey/SecretKey 前 4 个字符写进日志；端点或区域短于 4 个字符时 `[:4]` 切片在启动时 panic | `storage/minio.go` | 批次 5：只记录端点与存储桶 |
| T-SEC-07 | P1 | DONE | `ProfileView`/`SettingsView` 每次打开都把 `Object.entries(localStorage)`（完整 JWT）、`document.cookie`、用户资料写进浏览器控制台；`MusicLibraryView` 打印 token 前缀 | `web/ui/src/components/views/` | 批次 11：删除全部调试输出，token 改取 `useAuth().authToken`；`make web-check` 增加 AST 检查 |
| T-SEC-09 | P2 | DONE | `ParseStreamPath` 接受多余的段、`..`、`.env` 等任意名字，而流 ID 与文件名被拼进本地临时目录与对象存储路径：handler 单独挂载时 `/streams/../secret.txt` 会读出 `<StaticDir>/temp/secret.txt`。生产路由 `mux.NewRouter()` 默认清理路径（`..`、`%2e%2e`、`..%2f` 均被 301 到 `/secret.txt`），当前不可利用；安全性依赖路由配置，流接口也没有任何 HTTP 层测试 | `model/stream.go`、`server/stream_handler.go` | 批次 27：段数必须精确，ID 与文件名只能是不以 `.` 开头的简单名字；`server/stream_handler_test.go` 用真实 ffmpeg 固定状态码、Content-Type、缓存头与按需处理的契约 |

## 稳定性 / 正确性（REL）

| ID | P | 状态 | 问题 | 证据 | 方案 |
|---|---|---|---|---|---|
| T-REL-01 | P0 | DONE | RoomHub 自死锁：`Run` 循环里的 `broadcastToRoom`（发送缓冲满时）与 `performHealthCheck`（心跳超时时）向无缓冲的 `h.unregister` 发送，而唯一的接收者就是 `Run` 自己 → 所有房间永久卡死 | `core/room/hub.go` | 批次 2：Run 内部直接调用幂等的 `removeClient`；`core/room/hub_test.go` 回归（已做变异验证） |
| T-REL-02 | P1 | DONE | 数据竞争：`broadcastToRoom` 无锁读 `client.Mode`；`sendConnectionState` 无锁读 `LastHeartbeat`；`registerClient` 持有 hub 全局锁做 Redis I/O | `core/room/hub.go` | 批次 2：`send`/`mode`/心跳改为私有字段 + 加锁方法，`trySend` 杜绝向已关闭通道发送；只写不读的 Redis presence 整体删除 |
| T-REL-03 | P1 | DONE | 渐进式 HLS 播放列表可能出现空洞：8 个 worker 并行登记分片，`GenerateM3U8` 输出所有已登记索引而非连续前缀，播放器会跳过缺失分片 | `core/audio/progressive_hls.go` `GenerateM3U8` | 批次 3：只认连续前缀；同时修复分片丢失、半截分片上传、最终播放列表从未持久化 |
| T-REL-04 | P1 | DONE | 三个独立的 `MP3Processor` 实例 = 三张互不相通的"处理锁"表，外加 4 个空转 worker 协程 | `server/server.go`、`server/track_handlers.go:56`、`core/netease/netease_handler.go:35` | 批次 1 删一个、批次 6 删一个；剩下的更名为 `audio.ProcessingLocks`，进程内唯一实例 |
| T-REL-05 | P1 | DONE | 运行时多处调用 `config.Load()`，每次都重新读 `.env` 并打印日志；`netease.Client` 在请求中修改共享 `HTTPClient.Timeout`（数据竞争） | `core/netease/collections.go`、`server/track_handlers.go`、`storage/minio*.go`、`core/netease/song.go:39` | 批次 5：配置只在 `server/server.go`、`cmd/` 加载并注入（archtest 约束）；超时在构造时确定 |
| T-REL-06 | P2 | DONE | 同一首歌的 temp 目录固定为 `temp/streams/<id>`，`processStream` 在 900 s 后无条件删除它：期间重新处理会被旧的清理协程删掉新目录；`ProgressiveHLSState` 完成后从不移除；ffmpeg 不感知 ctx，取消后仍要等它跑完 | `core/audio/stream_handler.go` `processStream`、`core/audio/ffmpeg_processor.go` | 批次 9：ffmpeg/ffprobe `exec.CommandContext` 与 10 分钟处理上限；批次 12：每轮开始清空本轮独占的 temp 目录，保留期清理在同一首歌处理中时跳过，处理结束移除 `ProgressiveHLSState` |
| T-REL-07 | P2 | DONE | "正在处理"仍有两张表：`ProcessingLocks`（预热、重新处理、流请求判断渐进式）与 `StreamProcessor.processing`（内部去重，条目从不删除）；网易云"下载 + 转码"编排在 `server/stream_handler.go` 与 `PreheatService` 各写一份 | `server/stream_handler.go` `reprocessNeteaseSong`、`core/audio/preheat_service.go` `doPreheat` | 批次 9：`StreamProcessor.StartLocal` / `StartNetease` 是唯一入口，一张 `processingLocks` 覆盖下载 + 转码全程；`CleanupExpired` 及其抢 `stop` 信号的协程删除 |
| T-REL-08 | P3 | TODO | 上传曲目的 `tracks.status` 在 `StartLocal` 返回后立即写成 `completed`，此时转码才刚在后台开始；转码失败也保持 `completed`。目前前端与后端都不读这一列（批次 42 发现） | `server/track_handlers.go`、`server/album_handler.go` 的上传 goroutine：`startTrackStream` 返回 nil 即写 `completed` | `StartLocal` 增加完成回调，由调用方按结果写 `completed` / `failed`；有读取方之前不必做 |

## 性能（PERF）

| ID | P | 状态 | 问题 | 方案 |
|---|---|---|---|---|
| T-PERF-01 | P1 | DONE | `/api/netease/search` 对每条结果串行请求一次动态封面：延迟 = N × RTT（limit 最大 50） | 有界并发获取，结果顺序不变（批次 8，上限 8 并发） |
| T-PERF-05 | P2 | DONE | 搜索走上游 `/search`，结果缺专辑封面；`RoomPlaylist` 因此对 20 条结果各发一次 `/song/detail`（前端 N+1） | 批次 39：改为一次 `/api/netease/song/details` 批量请求（`utils/songMeta`）。后端是否改用直接带 `al.picUrl` 的 `/cloudsearch`、省掉这次请求，需对真实网易云代理验证字段后再定 |
| T-PERF-02 | P1 | DONE | `GetSongURL` 每次额外请求歌曲详情并写库（隐式副作用），播放/预热都会触发 | 拆出显式的"记录歌曲元数据"步骤，见 T-NET-02——批次 14：`GetSongURL` 只做一次上游查询；元数据入库拆为 `RecordSong`，由组装根在后台调用 |
| T-PERF-03 | P3 | TODO | 每条 `master_report`（每房间每 5 s）与每次切歌都查一次 MySQL 取房间，只为拿到几乎不变的 `OwnerID` | 房间元数据按房间缓存在内存，转让房主/解散时失效（降级：前端每房间每 5 s 上报一次，按主键查询在当前规模下可忽略；房间数上量后再做） |
| T-PERF-04 | P2 | DONE | 预热服务每 5 s `SCAN room:*:playback` 与 `SCAN user:playback:*` 全量轮询；用户播放状态从来没有写入方，那一路永远扫不到；房间那一路按 `CurrentIndex` 找当前歌曲，而房主上报写入的恒为 0，总是预热歌单第二首 | 批次 29：删除 `PreheatService` 与用户播放状态读取函数；`core/room/preheat.go` 在 `master_report` 时按前端同一规则预热真正的下一首 |
| T-PERF-06 | P2 | DONE | 歌词页本已通过 `usePlayer()` 拿到播放器状态，却仍每 100 ms 读取并解析一次 localStorage 的 `playerState`，另有 2 s 轮询与 `storage` 监听；PlayerContext 为喂它每 100 ms 读、解析、序列化、写回一次（整张歌单），而每次 timeupdate 的防抖保存本来就带着进度 | 批次 35：歌词页的进度、正在播放的歌曲与播放状态只取自 PlayerContext；两处 100 ms 定时器、2 s 轮询与 `storage` 监听删除；e2e 统计播放期间 `playerState` 的读写次数 |
| T-PERF-07 | P2 | DONE | 进度随每次 timeupdate 保存：每次序列化整个播放器状态（含整张歌单）并同步写 localStorage | 批次 37：进度不再是 React state，保存改为：其余状态变化后 50 ms 防抖保存一次；播放时每秒一次（定时器，不会被 timeupdate 推迟）；`durationchange`、`seeked` 时立即保存（暂停时的跳转）。快照格式不变。e2e：稳定播放 2 s 写入 ≤ 3 次，暂停后点歌词跳转立即保存 |
| T-PERF-08 | P2 | DONE | 每次 timeupdate 都 `setPlayerState`（`Player.tsx` 另有每 100 ms 一次的 `setPlayerState`），PlayerProvider 的 value 随之变化，所有 `usePlayer()` 的组件随进度重渲染 | 批次 37：进度移到 `contexts/playerProgress.ts`（`useSyncExternalStore`），只有 `ProgressBar`、`PlaybackTime` 与歌词页订阅；`Player.tsx` 的 100 ms 同步删除。e2e 用 DevTools 钩子计数：曲库页 30 首歌播放时由每秒 14 次提交、3628 次组件渲染降到每次进度变化只渲染 4 个组件 |
| T-PERF-D1 | P1 | DECIDE | 网易云播放链路：下载 `level=lossless`（FLAC，~30MB）→ ffmpeg 转 AAC 192k → 每个分片写 temp + Redis + MinIO 三份。见 `FIRST_PRINCIPLES.md` | 需要确认音质目标后再决定 |

## 结构熵（ARCH）

| ID | P | 状态 | 问题 | 方案 |
|---|---|---|---|---|
| T-AUD-01 | P2 | DONE | `StreamProcessor` 的 legacy 模式（`processStreamLegacy`/`storeSegmentsToRedis`/`uploadToMinIO`/`SetPipelineMode`）从未启用 | 删除 |
| T-AUD-02 | P2 | DONE | `MP3Processor` 预处理 worker 池（`PreprocessSong`/`OptimizeMP3`/`worker`）无调用方 | 批次 6：整个 `mp3_processor.go` 删除，锁表职责由 `processing_locks.go` 承担 |
| T-AUD-03 | P2 | DONE | ffmpeg HLS 转码有 4 份参数不同的实现：`FFmpegProcessor.ProcessToHLS`、`MP3Processor.ProcessToHLS`、`PipelineProcessor.ProcessToHLSWithProgress`、`ws_stream.go` | 批次 6、9：只剩 `FFmpegProcessor.ProcessToHLS` 一份（`MP3Processor`、`ProcessToHLSWithProgress`、`ws_stream.go` 均已删除） |
| T-AUD-04 | P2 | DONE | `ffprobe` 时长探测 2 份；`worker` 与 `workerWithHLS` 两份几乎相同 | 批次 3 合并 worker；批次 6 删除 `MP3Processor` 后 ffprobe 只剩 `GetAudioDuration` 一份 |
| T-AUD-05 | P2 | DONE | 流存储路径 `streams/netease/<id>` vs `streams/<id>` 的拼接散落在 8 处以上；Content-Type 判断 3 份 | 批次 15：Go 端由 `model.StreamKey` 唯一构造与解析（`BaseURL`/`PlaylistURL`/`ObjectKey`/`ParseStreamPath`），13 处拼接收敛，archtest 禁止其他地方出现 `streams/` 字面量；前端见 T-WEB-02 |
| T-AUD-06 | P2 | DONE | HTTP 下载函数 4 份（`utils.DownloadFile`、`netease.downloadFile`、`StreamHandler.downloadFile`、`PreheatService.downloadFile`），超时与状态码检查各不相同 | 批次 6、9：只剩 `StreamProcessor.downloadToTemp`（带 ctx、超时、状态码检查，失败不留临时文件） |
| T-AUD-07 | P3 | DONE | 上传曲目与专辑曲目时，`tracks.hls_playlist_path` 写的是按文件名拼的 `/static/streams/<文件名>/playlist.m3u8`，而流按曲目 ID 存放（`model.LocalStream(trackID)`），曲库与专辑接口因此返回一个打不开的 `hlsPlaylistPath`；前端自批次 41 起不再读它（`server/track_handlers.go` `processAudioFileAsync`、`server/album_handler.go`） | 批次 42：曲库上传与专辑上传共用 `startTrackStream`，记录 `model.LocalStream(trackID).PlaylistURL()`；临时文件改由 `StartLocal` 的处理任务在结束时删除（原先上传后 300 s 删除，而转码最长 10 分钟）。已有的行见 T-DB-02 |
| T-NET-01 | P2 | DONE | `core/netease` 混合了 API 客户端与 HTTP handler；`collections.go` 绕过客户端直接 `http.Get`；进程里有 5 个各自从环境变量取地址的客户端，cookie 每次请求读环境变量 | 批次 34：handler 移到 `server/netease_handler.go`；所有上游请求经 `Client.getJSON`，以 `access` 显式区分带账号与匿名（收藏类查询匿名，防止借站点账号看到私密歌单）；`server.go` 按配置建唯一客户端并注入；archtest `TestEntryPointOnlyConstructors`、`TestCoreDoesNotServeHTTP` |
| T-NET-02 | P2 | DONE | `GetSongURL` 隐式写 `netease_song` 表 | 显式化——批次 14：`GetSongURL` 只做一次上游查询；元数据入库拆为 `RecordSong`，由组装根在后台调用 |
| T-DEAD-01 | P2 | DONE | deadcode 报告 58 个不可达函数 | 批次 2–7 分批删除至 0；`make go-dead` 纳入闸门，新增不可达函数即失败 |
| T-DEAD-02 | P2 | DONE | deadcode 的盲区：流经反射（日志字段、JSON）的类型，其导出方法全被视为可达；deadcode 也不检查类型。类型检查扫描发现 6 个零引用导出方法、11 个零引用导出类型 | 批次 10 全部删除；archtest `TestExportedMethodsAndTypesAreReferenced` 纳入 `make go-check`；批次 13：接口里的声明不再算引用，又删除 8 个"有声明有实现、无调用"的接口方法 |
| T-NET-03 | P2 | DONE | `GetLyric` 用 `http.Get`（默认客户端无超时）：上游卡住时请求协程永久挂起 | 批次 10：改用共享的 30 s 超时客户端 |
| T-AUTH-01 | P2 | DONE | context key 用裸字符串 `"userID"`，`GetUserIDFromContext` 与各 handler 直接 `ctx.Value("userID")` 并存 | 私有 key 类型 + 唯一访问函数 |
| T-ARCH-D2 | P2 | DECIDE | 每个分片写 temp、Redis、MinIO 三份；Redis 缓存与分片的 `Cache-Control: max-age=31536000` 重复，且最占内存 | 去掉 Redis 分片缓存，改为 MinIO + HTTP 缓存；需确认部署是否有反向代理缓存。见 `FIRST_PRINCIPLES.md` §3.3 |
| T-DB-01 | P2 | DECIDE | MySQL 同时使用 `database/sql` 手写 SQL 与 GORM 两套访问方式、两个连接池；迁移有启动时 `CREATE TABLE`、GORM AutoMigrate、`db/migrations/*.sql`（未被执行）三套 | 需要确认生产库当前 schema 后再统一 |
| T-DB-02 | P3 | DECIDE | 批次 42 之前上传的本地曲目，`tracks.hls_playlist_path` 仍是按文件名拼的 `/static/streams/<文件名>/playlist.m3u8`，曲库与专辑接口原样返回 | 前端与后端都已不读这一列，播放地址按曲目 ID 派生。建议不迁移；若有外部调用方依赖 `hlsPlaylistPath`，可执行 `UPDATE tracks SET hls_playlist_path = CONCAT('/streams/', id, '/playlist.m3u8')`。改数据需负责人确认 |
| T-DEP-01 | P3 | DONE | `go.mod` 声明了未使用的 `github.com/redis/go-redis/v9` | `go mod tidy`；项目统一使用 `go-redis/redis/v8` |

## 工具链（TOOL）

| ID | P | 状态 | 问题 | 方案 |
|---|---|---|---|---|
| T-TOOL-01 | P1 | DONE | 无 CI 质量闸门；`go build ./...` 失败；无测试 | 批次 0 |
| T-TOOL-02 | P3 | DONE | `frontend-deploy.yml` 仍用非 immutable 安装（`YARN_ENABLE_IMMUTABLE_INSTALLS: false`） | 改为 `make web-install` / `make web-check`，与 CI 同一入口 |
| T-TOOL-03 | P3 | DONE | `.air.toml`（Windows 专用路径）与 `reflex.conf` 两套热重载配置 | 删除 `.air.toml`（`go.exe`、`tmp\\` 路径，自 2025-05 未改动），保留跨平台的 `reflex.conf` |
| T-WEB-01 | P1 | DONE | 前端 `tsc --noEmit` 基线 90 个错误，构建不做类型检查 | 批次 4 清零，`make web-check` 先 typecheck 再 build |
| T-WEB-02 | P2 | DONE | 前端 9 个文件约 24 处手拼 `/streams/[netease/]<id>/playlist.m3u8`，`netease_`/`local_` 前缀的剥离也各写一份 | `web/ui/src` | 批次 16：`src/utils/stream.ts` 的 `streamPlaylistUrl` / `parseRoomSongId`，24 处迁移；`check-conventions.mjs` 禁止其他文件的字面量出现 `streams/` |
| T-WEB-03 | P2 | DONE | `getBackendUrl` 在 6 个文件里逐字复制（且都用 `(window as any)` 绕过已有的 `Window.__ENV__` 类型）；`vite.config.ts` 定义的 `__BACKEND_URL__` 无人引用 | `web/ui/src` | 批次 17：收敛为 `src/utils/backend.ts`，删除无用 define |
| T-WEB-04 | P3 | DONE | 5 个运行时依赖零导入：`file-type`、`id3-parser`、`jsmediatags`、`lottie-react`、`music-metadata-browser`；另有从未使用的 `window.jsmediatags` 全局声明与 `jsmediatags.d.ts` | `web/ui/package.json` | 批次 18：`yarn remove`，删除无用声明 |
| T-WEB-05 | P2 | DONE | 全部视图打进一个 936.59 kB（gzip 274.58 kB）的主包，每次发版整包缓存失效；`hls.js` 与业务代码同块 | `web/ui/src/App.tsx`、`vite.config.ts` | 批次 19：登录/注册/曲库/播放器/导航以外的 9 个路由视图 `React.lazy` 按需加载，`hls.js` 独立成 `hls-vendor` 块；主包 153.49 kB（gzip 44.43 kB） |
| T-WEB-06 | P2 | DONE | 登录页也同步加载 `hls-vendor`（522.84 kB，gzip 161.39 kB），只因 `PlayerContext` 顶层静态导入 `hls.js`；两处 HLS 初始化（恢复进度与 `playTrack`）配置不一致，恢复路径没有致命错误恢复 | `web/ui/src/contexts/PlayerContext.tsx` | 批次 21：`src/utils/hls.ts` 的 `HlsAttachment` 是唯一入口，首次需要 HLS 时动态导入；恢复进度改用 `startPosition`；代次计数让被取代的挂载作废；`check-conventions.mjs` 只允许 `import type` hls.js |
| T-WEB-07 | P1 | DONE | 刷新页面后点播放没有反应：`PlayerContext` 与 `Player` 各渲染一个 `<audio ref={audioRef}>` 共用同一个 ref，恢复进度时 hls 挂在前者，`Player` 晚一拍挂载后 ref 被换成后者（空元素），`play()` 永远挂起；登录/登出时 ref 还会被 React 置空 | `web/ui/src/contexts/PlayerContext.tsx`、`components/player/Player.tsx` | 批次 20：Provider 用 `useState(() => new Audio())` 持有唯一的脱离 DOM 的播放元素，删除两处 `<audio>`；`check-conventions.mjs` 禁止渲染 `<audio>`/`<video>` |
| T-WEB-08 | P2 | DONE | 前端没有任何行为测试：批次 19–21 的浏览器验证都是临时 CDP 脚本，播放这条核心链路的回归只能靠人工 | `web/ui` | 批次 22：`web/ui/e2e`（真实 Chrome 走 CDP over pipe + ffmpeg 生成的 HLS 夹具 + vite 自带的 build/preview，不新增 npm 依赖）；`make web-e2e` 纳入 `make check` 与 CI |
| T-WEB-09 | P1 | DONE | 批次 20/21 独立审查发现：`playTrack` 的 HEAD 探测不受代次保护，连点下一首（或房间模式下两路 `ended` 同时触发）会界面显示 B、实际播 A；播放元素脱离 DOM 后登出不再自动暂停；`seekWhenLoaded` 的残留监听会让下一首跳到旧进度；等待 `canplay` 的监听与定时器从不清理；`check-conventions` 漏检 `new Audio()`/`createElement('audio')`/hls.js 子路径与转导出，并误报 `import { type X }` | `web/ui/src/contexts/PlayerContext.tsx`、`utils/` | 批次 23 |
| T-SEC-08 | P2 | DONE | `authInterceptor` 给**所有** `fetch` 加 `Authorization: Bearer <JWT>`，包括第三方源；`headers` 为 `Headers` 实例时展开得到空对象、原请求头被丢弃；401 时跳转 `/login` 忽略了 `/1qfm` 前缀 | `web/ui/src/utils/authInterceptor.ts` | 批次 24：只对同源与 `getBackendUrl()` 源附加令牌，`new Headers()` 合并且调用方的 `Authorization` 优先，跳转用 `import.meta.env.BASE_URL`；e2e 两个用例 |
| T-WEB-10 | P3 | TODO | 恢复路径下载 hls.js 失败（如发版后旧标签页请求已删除的块）只打一条 `console.warn`，元素没有音源；此时点播放，`play` 事件把 `isPlaying` 置为 true 却没有声音 | `web/ui/src/contexts/PlayerContext.tsx` | `togglePlayPause` 发现元素无音源时改走 `playTrack(currentTrack)` 并恢复进度 |
| T-WEB-11 | P1 | DONE | 房主在听歌模式下一首歌结束时两路同时切歌（`PlayerContext.handleEnded→handleRoomNext` 与 `RoomView` 自己的 `ended` 监听），`RoomView` 那一路对 `local_` 歌曲找不到当前位置会跳回第一首、也不派发同步事件；`PlayerContext` 的 `ended` 监听不依赖 `playlistSource`，播放途中切进房间模式后歌曲结束按个人模式处理 | `web/ui/src/components/room/RoomView.tsx`、`contexts/PlayerContext.tsx` | 批次 26：删除 `RoomView` 的副本；`playlistSource` 进依赖；`getCurrentRoomIndex` 用 `parseRoomSongId`；e2e 一个用例 |
| T-WEB-12 | P2 | DONE | `PlayerContext` 的房间模式有三条写入通道和两个标志：RoomView 调 `enterRoomMode`/`exitRoomMode`，又在 effect 里调 `setRoomPlaylistForAutoPlay`，RoomContext 还派发 `room-playlist-update`，三路都改 `playlistSource`，只有前一条改 `isInRoomMode`。`activateRoomPlaylist`/`deactivateRoomPlaylist`/`updateRoomPlaylist` 零调用方，另有 4 个只写不读的 ref。重新加入一个我仍在听歌模式的房间（如刷新后从“我的房间”进入）再点离开，`isInRoomMode` 为 false 不调 `exitRoomMode`，离开后上一首/下一首仍按旧房间歌单走；在其他页面离开房间同样留在房间模式；RoomView 的同步 effect 依赖随 `playlistSource` 变化的回调，乐观切换后立刻被旧模式撤回再被确认改回 | `web/ui/src/contexts/PlayerContext.tsx`、`components/room/RoomView.tsx`、`contexts/RoomContext.tsx` | 批次 28：保存的个人播放状态非空即在听歌模式（一个 ref）；入口只剩 `enterRoomMode`/`exitRoomMode` 与按服务端确认模式边沿触发的事件（监听器只注册一次）；不在房间时 RoomContext 也派发；房间上一首/下一首合并；`addToast` 身份稳定；e2e 一个用例 |
| T-WEB-13 | P2 | DONE | 播放器条的上一首/下一首在 `playerState.playlist.length < 2` 时禁用，而从房间页进入听歌模式会清空播放器列表：房主与有切歌权限的成员在听歌模式下点不了播放器条的上一首/下一首（只能等自动下一首或在房间页点歌） | `web/ui/src/components/player/Player.tsx`、`contexts/PlayerContext.tsx` | 批次 33：PlayerContext 导出 `canSkip`，个人模式为列表至少两首，听歌模式为房主或有切歌权限且房间歌单非空；播放器列表仍不显示房间歌单（房间页已有）；e2e 两个用例加断言 |
| T-WEB-14 | P3 | DONE | 收到 `room_disband` 时 RoomContext 只派发 `room-disbanded`，不清空 `currentRoom`；不在房间页时没有人退出听歌模式，房间状态也一直留着 | `web/ui/src/contexts/RoomContext.tsx` `handleWSMessage` | 批次 43：RoomContext 收到 `room_disband` 即 `resetRoom()`（断开、清空房间状态）并提示，自己解散时不提示；听歌模式随"不在房间"的 `room-playlist-update` 退出。删除 `room-disbanded` 事件与 RoomView 的处理。房间被清空后 RoomView 显示加入/创建界面，与离开房间相同 |
| T-WEB-15 | P2 | DONE | `RoomContext.switchMode` 请求失败时吞掉错误不回滚，RoomView 已乐观切换播放器模式并照样弹“已切换”：chat→listen 失败后停在房间模式（房主的自动下一首继续广播切歌），listen→chat 失败后 `myMember.mode` 仍是 listen，`master_sync` 继续把房间歌曲播进个人播放器 | `web/ui/src/contexts/RoomContext.tsx`、`components/room/RoomView.tsx` `handleSwitchMode` | 批次 32：`switchMode` 返回是否成功；RoomView 三处“先切播放器再通知服务端”收敛为 `changeMode`，失败时撤销切换并提示，成功提示只在成功后弹出 |
| T-WEB-16 | P3 | DONE | 登出时 RoomContext 不清理房间状态，PlayerContext 保存的个人播放快照也保留：同一标签页换账号登录后离开房间，会把上一个用户的个人歌单恢复给新用户 | `web/ui/src/contexts/RoomContext.tsx`、`PlayerContext.tsx` | 批次 43：RoomContext 在登出（含 401 被动登出）时 `resetRoom()`，连接不再以上一个账号的身份留在房间；PlayerContext 随之退出听歌模式，恢复进房前的个人状态，快照就此消耗，不会留给下一个账号。登出后个人状态仍留在 localStorage，见 T-WEB-27 |
| T-ROOM-02 | P3 | TODO | 房间歌单删歌后 position 不压缩，添加时以 `ZCard` 作分数（`cache/room_cache.go`），删后再加会出现同分；Redis 同分按成员 JSON 字典序排，前端按追加顺序排。例：[A0,B1,C2] 删 B 加 D（分数 2）且 D 的 songId 字典序小于 C，后端为 [A,D,C]、前端为 [A,C,D]，预热的下一首与前端切到的不同 | `cache/room_cache.go`、`web/ui/src/contexts/RoomContext.tsx` | 添加时取最大分数 +1，或删歌后重排；前端以服务端顺序为准 |
| T-ROOM-03 | P1 | DONE | 房主在听歌模式下按设计每 5 s 兜底上报一次 `master_report`，另在播放、暂停、拖动、切歌时上报；但 `buildSyncData` 依赖 `playerState.currentTime`，每次 timeupdate 都换新函数，上报 effect 随之重建，而重建时会立即上报一次，5 s 定时器也每次被清掉。e2e 实测 6 s 内 82 条（约 13.7 条/s，放大约 68 倍），每条在后端查房间、读写 Redis、向全房间广播 `master_sync` | `web/ui/src/components/room/RoomView.tsx` | 批次 36：上报内容在上报时刻读取（进度与播放状态读音频元素，歌曲读最近一次渲染的状态），`buildSyncData` 不再随进度变化；e2e 新增假房间后端（接口替身 + 只收不发的 WebSocket），断言 6 s 内 1～2 条且 5 s 兜底确实触发 |
| T-ROOM-01 | P3 | DONE | RoomContext 导出的 `play`/`pause`/`seek`/`nextSong`/`prevSong`（发送 WS `play`/`pause`/`seek`/`next`/`prev`）没有任何组件调用；`playbackState` 只被 WS `sync`/`playback` 消息与加入房间时的 `GET /api/rooms/{id}/playback` 写入，没有读取方，每条消息却让整个 RoomProvider 子树重渲染 | `web/ui/src/contexts/RoomContext.tsx` | 批次 31：前端删除这 5 个函数、`playbackState`、加入房间时那次请求与 `RoomPlaybackState` 类型；后端的 WS 消息处理与 HTTP 端点属于对外协议，保留（当前前端已不再触发 `RoomManager.UpdatePlayback` 这条路径） |
| T-WEB-17 | P2 | DONE | 能否播放由 4 个组件各自再判断一遍：`Collections` 播放前 HEAD 最多 21 次（间隔 50 ms）、`BotView` GET 最多 31 次，`SongCard`/`TrackListItem` 在 `playTrack` 之后再 GET 一次且结果只打日志；后端对网易云播放列表请求本就会按需处理并等待最多 30 s，404 即真实失败，每次重试都会再触发一次上游处理。`playTrack` 失败时重新抛错，但所有调用方都不 await，成了未处理的 Promise 拒绝，用户看不到任何提示 | `web/ui/src/components/`、`contexts/PlayerContext.tsx` | 批次 30：`playTrack` 返回 `Promise<boolean>`、不抛错，失败时自己提示；四处探测删除；`Collections` 三份 NeteaseSong→Track 转换合一；e2e 一个用例 |
| T-WEB-18 | P3 | DONE | `RoomPlaylist` 为缺封面的房间歌曲把多个 ID 拼成 `ids=1,2,3` 批量请求 `/api/netease/song/detail`，后端历来只返回第一首（`data` 是对象）：只有第一首拿到封面，其余 ID 已记入 `fetchedIdsRef`，之后不再请求 | `web/ui/src/components/room/RoomPlaylist.tsx` | 批次 39：新增返回数组的 `/api/netease/song/details`，`RoomPlaylist` 经 `utils/songMeta` 批量查询，只查网易云歌曲（原先把 `local_1` 之类也当 ID 发出） |
| T-WEB-19 | P3 | TODO | 收藏页按昵称查 UID 读 `data.data[nickname]`，而 `/api/netease/get/userids` 把代理的响应体原样放在 `data` 里；代理返回的若是 `{code, nicknames: {昵称: uid}}`，按昵称查找就一直失败（批次 34 审查指出，改动前就存在） | `web/ui/src/components/Collections.tsx` | 先对真实代理确认 `/get/userids` 的响应结构（Context7 文档里没有给出），再改前端读取的路径 |
| T-WEB-20 | P2 | DONE | 播放地址由两条路径各自推导：`playTrack` 依次取 `hlsPlaylistPath`、`url`、按 `neteaseId`/`id` 拼的相对地址（同源），完全不看各组件填的 `hlsPlaylistUrl`；刷新后的恢复路径只看 `hlsPlaylistUrl`，相对地址前拼 `backendUrl`。`Track` 因此有 `hlsPlaylistUrl` 与 `hlsPlaylistPath` 两个字段（后端返回后者，前端各处填前者） | `web/ui/src/contexts/PlayerContext.tsx`、`types/index.ts` | 批次 41：`utils/stream` 的 `trackStream(track)` 由来源与 ID 决定一首歌的流，播放、刷新后恢复、房主上报、加入歌单的请求体与去重都由它派生；`Track` 删除 `hlsPlaylistUrl`、`hlsPlaylistPath`、`url`、`filePath` 四个字段（零个字段，不是一个）。房间消息的来源只在 `hlsUrl` 里，听众按 `roomSongToTrack` 解析。恢复失败的处理仍是 T-WEB-10 |
| T-WEB-21 | P3 | DONE | 打开歌词页时同一首歌的歌词请求多次：`fetchLyricData` 由两个 effect 各调用一次，加载状态（`loadedSongId`、`isLyricLoaded`）变化又让依赖它的 effect 重跑；批次 38 实测打开并跟随换歌一次，歌曲 2 请求 3 次、歌曲 4 请求 4 次（另有同样多的 CORS 预检） | `web/ui/src/components/views/LyricView.tsx` | 批次 38：只按 URL 里的 ID 加载一次的 effect，ID 变化或离开页面后迟到的响应作废；删除加载状态机与重置 effect。`song/detail` 的重复请求来自播放列表补全详情，见 T-WEB-24 |
| T-WEB-22 | P2 | DONE | 移动端与桌面端进度条共用一个 ref，指向后渲染的桌面端进度条；移动端它是 `display: none`，宽度为 0，点按与拖动算出 NaN，被 `isNaN` 判断吞掉，移动端进度条不能跳转 | `web/ui/src/components/player/Player.tsx` | 批次 37：进度条抽成 `ProgressBar`，每个实例量自己的宽度；e2e 在 390 px 宽度下点按移动端进度条，对旧代码失败、新代码通过 |
| T-WEB-23 | P2 | DONE | 歌词页只要正在播放的歌与页面上的歌不同，歌词加载完就跳到正在播放的歌：Bot 回复里的“查看歌词”在播放别的歌时看不到所选歌曲的歌词；标题、歌手也总取正在播放的歌 | `web/ui/src/components/views/LyricView.tsx` | 批次 38：只在页面显示的正是刚才在播的歌、播放器换歌时跟着换（边沿触发）；元数据只在页面上的就是播放器里的歌时取自播放器。e2e 对旧代码失败（打开歌曲 5 后跳到歌曲 2） |
| T-WEB-24 | P2 | DONE | 网易云歌曲详情（封面、歌手、专辑）的补全各写一遍：`PlayerContext` 三处（拉取歌单时逐首串行请求、添加歌曲、添加后一段读旧闭包从未生效的 `setTimeout`），`Player.tsx` 的三个 effect、30 s 定时器与模块级缓存，`RoomPlaylist` 两处，`BotView` 一处；添加网易云歌曲时封面写死为同一张图 | `web/ui/src/contexts/PlayerContext.tsx`、`components/player/Player.tsx`、`components/room/RoomPlaylist.tsx`、`components/views/BotView.tsx` | 批次 39：后端新增 `GET /api/netease/song/details`（至多 100 首，`data` 为数组）；前端 `utils/songMeta` 按 ID 去重缓存、批量请求，各处改为调用它；播放器的补全只剩 `PlayerContext` 的一个 effect。拉取 30 首网易云歌单的详情请求由 30 次串行降到 1 次。旧接口 `/song/detail` 已没有前端调用方，保留给发布时仍打开着的旧页面 |
| T-WEB-25 | P3 | DONE | 歌词页的手动滚动检测从未生效：滚动监听 effect 首次运行时页面还在加载，歌词容器的 ref 是 `null`；歌词加载完后它的依赖（`handleUserScroll`）没变，监听器一直没挂上，自动滚动会把用户的手动滚动拉回去（批次 38 审查发现） | `web/ui/src/components/views/LyricView.tsx` | 批次 40：歌词容器上的 `onWheel`、`onTouchMove` 暂停自动滚动 2 秒；删除 scroll 监听 effect、按时间区分自动滚动的 `lastAutoScrollTime` 与第二个定时器。拖动滚动条、键盘滚动仍不暂停（旧代码设计上会，但从未生效） |
| T-WEB-26 | P3 | TODO | `BotView` 自己实现了一遍“加入播放列表”：直接 `POST /api/playlist`（带 5 次重试），不经 `PlayerContext.addToPlaylist`，请求体与去重规则都不同（按 `track.id` 判断是否已在歌单） | `web/ui/src/components/views/BotView.tsx` | 改为调用 `addToPlaylist`；先确认 Bot 场景是否需要重试，以及“再点一次即移除”的交互是否保留 |
| T-WEB-27 | P3 | DECIDE | 登出后播放器状态（当前歌曲、歌单、进度）仍留在 localStorage 的 `playerState`：同一标签页登录的下一个账号会看到上一个账号的当前歌曲（歌单随登录后的拉取替换为自己的；按代码推断，没有 e2e） | `web/ui/src/contexts/PlayerContext.tsx` | 登出时清空播放器状态；代价是同一账号重新登录后不能从原进度继续。需要确认产品上以哪种为准 |
| T-LOG-01 | P2 | DONE | 日志两套并存：约 60 处标准库 `log`（`server/playlist_handler.go` 28 处，`storage`/`db`/`config`/`cmd`）与 `Bt1QFM/logger`；`InitLogger` 之前 `logger.*` 静默丢弃，`logger.Fatal` 不退出；GORM 以 Info 级别把每条 SQL 连同参数值打进日志；CLI 列举 MinIO 对象出错时吞掉错误继续 | `logger`、`server`、`storage`、`db`、`config`、`cmd` | 批次 25：logger 从包初始化起即可用；标准库 `log` 清零并由 archtest `TestNoStandardLog` 禁止；CLI 改为 `RunE` 返回错误 |
