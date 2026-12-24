# 第一性原理审视：1QFM 电台

> 目标：在不增加资源、不牺牲音质与稳定性的前提下，把系统"优化 100 倍"。
> 结论先行：100 倍不来自微优化，而来自**删掉重复做的工作**——同一首歌只转码一次、同一个事实只存一份、
> 同一个事件只推一次。本文所有数字都标注了来源（代码位置或实测），没有实测的写明是估算。

## 1. 系统主干

一台电台只做五件事：

```
获取音源 → 转成可流式播放的形态 → 存储 → 分发给听众 → 同步多人状态
```

```mermaid
flowchart LR
  subgraph 音源
    NE[网易云代理 API<br/>NETEASE_API_URL]
    UP[本地上传]
  end
  subgraph 转码
    FF[ffmpeg → 4s AAC 192k 分片]
  end
  subgraph 存储
    T[temp 目录<br/>900s 后删除]
    R[(Redis 分片缓存<br/>1800s TTL)]
    M[(MinIO<br/>持久)]
  end
  subgraph 分发
    S[/streams/... HTTP/]
  end
  subgraph 同步
    WS[房间 WebSocket<br/>RoomHub]
  end
  NE --> FF
  UP --> FF
  FF --> T & R & M
  T & R & M --> S
  S --> 听众浏览器
  WS <--> 听众浏览器
  WS -. master_sync / song_change .-> 听众浏览器
```

## 2. 关键运行参数

| 参数 | 值 | 位置 |
|---|---|---|
| 分片时长 | 4 s | `core/audio/pipeline_processor.go` `hlsSegmentSeconds` |
| 开始播放所需连续分片 | 转码中 2 个 / 完成后 1 个 | `core/audio/progressive_hls.go` |
| 网易云下载音质 | `level=lossless`（FLAC，约 30 MB/首，估算） | `core/netease/song.go:28` |
| 转码输出 | AAC 192 kbps（约 5 MB/首，估算） | `core/audio/ffmpeg_processor.go` |
| temp 目录保留 | 900 s | `core/audio/stream_handler.go` `processStream` |
| Redis 分片 TTL | 1800 s | `core/audio/pipeline_processor.go` |
| 预热触发 | 房主每次上报时判断：当前歌已转码完成，且剩余 30 s 或进度 80% | `core/room/preheat.go` |
| 房主上报 | 每 5 s 一次 + play/pause/seek/切歌事件（批次 36 之前实际随每次 timeupdate 上报，Chrome 实测约 13.7 次/s） | `web/ui/src/contexts/roomListenSync.ts` 的房主上报 effect（批次 56 之前在 `RoomView.tsx`，只在房间页上报） |
| 前端心跳 / 服务端超时 | 20 s / 90 s | `core/room/hub.go` |

**首播延迟（估算）**：下载 FLAC 30 MB（按 10 MB/s 计 ≈ 3 s）+ ffmpeg 产出前 2 个分片（≈ 1 s）+ 播放器拉取（≈ 0.2 s）≈ **4–5 s**。
下载 320k MP3（≈ 10 MB）可降到 ≈ 2 s。

## 3. 逐段审视：哪些工作是必要的

### 3.1 获取音源

- **必要**：拿到一份音频字节流。
- **不必要**：下载无损 FLAC 再压成 192k AAC。无损的唯一价值在于保留音质，而我们紧接着就把它丢掉了。
  下载量约是 320k MP3 的 3 倍、AAC 192k 成品的 6 倍（估算），且 FLAC 解码比 MP3 慢。
  → **T-PERF-D1（待确认）**：要么下载 `exhigh`（320k MP3），要么把输出码率提高到值得无损源的程度（例如 AAC 256k）。
- **不必要**：`GetSongURL` 顺手查询歌曲详情并写 `netease_song` 表（T-NET-02）。"获取播放地址"不应有写库副作用；
  每次播放、每次预热都多一次 HTTP 往返 + 一次写库。

### 3.2 转码

- **必要**：每首歌转码**一次**。
- **已修复的最大浪费（批次 3）**：自 `7801059`（2025-12-14）起，流水线跳过了最终 `playlist.m3u8` 的持久化；
  temp 目录 900 s 后被删，此后每次播放网易云歌曲都会**重新下载 + 重新转码**，本地上传的歌曲则直接 404。
  对一首在一天里被播放 N 次的歌，ffmpeg 工作量从 O(N) 降到 O(1)——这是本文唯一一处"真·百倍"收益，而它是个 bug 修复。
- **不必要**：4 份 ffmpeg HLS 实现（T-AUD-03）、2 份 ffprobe（T-AUD-04）、legacy 串行模式（T-AUD-01）、
  `MP3Processor` 预处理 worker 池（T-AUD-02）。它们是同一件事的历史版本，留一份即可。

### 3.3 存储

每个分片现在写三份：temp、Redis、MinIO。逐一问"删掉它会坏什么"：

| 层 | 删掉会坏什么 | 判断 |
|---|---|---|
| MinIO | 歌曲无法长期保存 | **必要**：唯一真源 |
| temp 目录 | 转码进行中的分片无处可读 | **必要但应短命**：只服务"正在转码"这段时间 |
| Redis 分片缓存 | 热分片多一次 MinIO 读取 | **大概率不必要**：分片响应已带 `Cache-Control: public, max-age=31536000`，浏览器和任何反向代理都会缓存；Redis 里存二进制音频，占内存最多的是最不需要缓存的东西 |

→ 新增待确认项 **T-ARCH-D2**：去掉 Redis 分片缓存，改为 MinIO + HTTP 缓存（必要时加 nginx `proxy_cache`）。
收益：Redis 内存从"所有热门歌曲音频"降到"只存房间状态"，少一条写路径与一类一致性问题。

### 3.4 分发

- **必要**：按 HLS 协议提供播放列表和分片。
- **不必要**：每个流请求都要先问 `MP3Processor.IsProcessing`、再查 temp、Redis、MinIO 三级；
  "这首歌是否已转码完成"应该是一个事实（MinIO 里有播放列表 ⇔ 已完成，批次 3 建立了这个不变式），而不是三次探测。
- **不必要**：Go 进程把 `web/ui` **源码目录**挂在 `/` 上（`WebAppDir`）。前端已经由独立镜像构建部署。

### 3.5 同步多人状态

- **必要**：房主的播放进度 → 其他听众。数据量极小（几十字节/5 s）。
- **不必要**：
  - 每条 `master_report`（每房间每 5 s）都查一次 MySQL 取房间（`handleMasterReport` → `GetRoom`），
    只为拿到几乎不变的 `OwnerID`。房间元数据应在内存中按房间缓存，转让房主时失效。
  - 预热服务每 5 s `SCAN room:*:playback` 全量扫描 Redis。房主上报本身就带进度，预热应由上报事件触发，而不是轮询。
  - 只写不读的 Redis presence（批次 2 已删除）：每次心跳一次 Redis pipeline，没有任何读取方。
  - 前端把 `data` 字段 JSON 编码两次，服务端再解两次。

## 4. 不需要存在的组件（汇总）

| 组件 | 理由 | 状态 |
|---|---|---|
| Redis presence 键 | 无读取方 | 批次 2 已删除 |
| `/ws/stream` | 无调用方，且每个连接拉起一个 ffmpeg | 批次 1 已删除 |
| legacy 串行流处理 | `usePipeline` 恒为 true | T-AUD-01 |
| `MP3Processor` 预处理池 | 无调用方 | T-AUD-02 |
| 多余的 ffmpeg/ffprobe/下载实现 | 同一件事的历史版本 | T-AUD-03/04/06 |
| Redis 分片缓存 | 与 HTTP 缓存重复 | T-ARCH-D2（待确认） |
| `database/sql` 与 GORM 并存、三套迁移 | 两个连接池、两种写法 | T-DB-01（待确认） |
| `.air.toml` 与 `reflex.conf` | 两套热重载 | T-TOOL-03 |
| 前端 7 份 `getBackendUrl`、`window.fetch` 猴子补丁 | 应是一个 API 客户端 | 前端批次 |
| 8 个无类型 `window` CustomEvent | 应是有类型的房间状态 store | 前端批次 |

## 5. "100 倍"从哪里来

按收益排序，只列能落地的：

| # | 动作 | 量级 | 依据 |
|---|---|---|---|
| 1 | 转码结果持久化，重复播放不再重新下载与转码 | 重复播放的 CPU/带宽 **O(N) → O(1)** | 批次 3，已实施 |
| 2 | 下载 320k 而不是 FLAC | 下载量 ≈ ÷3，首播延迟 ≈ −2 s（估算） | T-PERF-D1，待确认 |
| 3 | 去掉 Redis 分片缓存 | Redis 只剩房间状态（每房间 KB 级），不再存音频（每首 MB 级）；内存通常下降两个数量级（估算） | T-ARCH-D2，待确认 |
| 4 | 房间元数据进内存 | 每房间每分钟 12 次 MySQL 查询 → 0 | T-PERF-03 |
| 5 | 预热改为事件驱动 | 每 5 s 全量 SCAN → 0 | T-PERF-04 |
| 6 | 搜索动态封面有界并发 | 搜索延迟 N×RTT → ≈ RTT（limit 最大 50） | T-PERF-01 |
| 7 | 前端代码分割 | 首屏 JS 942 KB → 按路由拆分 | 前端批次 |

## 6. 为后续功能做准备

### 6.1 发散：值得做的电台功能

- **AI DJ 串场**：两首歌之间插一段 10 秒语音（歌曲故事、点歌人留言），已有的音乐聊天 agent 写稿，TTS 生成音频，
  当成一个普通 HLS 片段插入播放列表。
- **24 小时电台频道**：不依赖房主在线的房间——服务端按节目单推进播放状态，房主上报退化为"人工接管"。
- **投票点歌队列**：成员给歌单里的歌投票，排序由票数决定；房主保留置顶权。
- **时间轴弹幕/表情**：反应绑定到歌曲进度（第 73 秒的"高潮"），回放时重现。
- **15 秒片段分享**：HLS 天然按 4 秒切片，截取 4 个分片即可生成可分享的音频卡片，无需再转码。
- **无缝衔接与淡入淡出**：预热已经提前准备下一首的分片，前端双缓冲即可实现 gapless/crossfade。
- **听歌报告**：年度/月度统计、口味画像、"和你最合拍的房友"。
- **起床电台 / 睡眠定时**：定时开播、渐弱停止；配合 Media Session API 做成可安装的 PWA。
- **更多音源**：可接播客 RSS、本地 NAS。`MusicAgent` 已经只依赖一个搜索函数（`NewMusicAgent` 的 `searchSong`），有第二个音源时再在使用方定义接口（批次 95 删掉了只有一个实现的 `core/plugin`）。

### 6.2 这些功能共同需要的地基

| 地基 | 支撑的功能 | 现状 |
|---|---|---|
| **播放事件日志**（谁、何时、在哪个房间、播放了哪首、听了多久） | 报告、推荐、AI DJ 选歌、投票 | 不存在；目前播放状态只有"当前值"，没有历史 |
| **统一的 `Track` / `StreamKey`**（本地、网易云、TTS 片段都是同一种可播放对象） | AI DJ 插播、片段分享、多音源 | 路径拼接散落 8 处以上（T-AUD-05） |
| **服务端驱动的房间时钟**（服务端知道"现在应播到第几秒"） | 24 小时频道、弹幕、无缝衔接 | 进度完全依赖房主浏览器上报 |
| **有类型、带版本的 WebSocket 协议**（Go 与 TS 共用一份定义） | 所有实时功能 | Go 与 TS 各写一份，`data` 双重编码 |
| **进程内领域事件**（`SongChanged`、`MemberJoined`…） | 预热、AI DJ、统计都订阅同一事件 | 各处自行轮询或直接调用 |

建议的落地顺序：播放事件日志 → `StreamKey` → 协议类型化 → 服务端房间时钟。前两项风险低，且能立刻服务现有功能（预热、统计）。
