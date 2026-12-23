# ADR 0002：Go 包分层与依赖方向

- 状态：已采纳（2026-12-23）
- 执行：`internal/archtest/archtest_test.go`（`make arch-check`，CI 的 `go-check` 包含它）

## 背景

治理开始时的包依赖（`go list` 实测）存在三类问题：

1. `db` 依赖 `core/auth`：基础设施层为了给种子用户做密码哈希，反向依赖了领域层。
2. `core/netease` 依赖 `core/audio`：网易云 HTTP 处理器私自创建了一个 `MP3Processor`（第二把"处理锁"），
   而这个实例只被已注释掉的预处理代码使用。
3. 没有任何机制阻止新的反向依赖。

## 决策

按"离用户越远越底层"分 7 层，只允许高层依赖低层；同层依赖必须在 `sameLayerAllowed` 显式批准：

| 层 | 包 | 职责 |
|---|---|---|
| 0 | `config` `logger` `model` | 配置、日志、纯数据结构，不依赖任何内部包 |
| 1 | `db` `cache` `storage` | 外部系统连接（MySQL / Redis / MinIO） |
| 2 | `repository` | 数据访问 |
| 3 | `core/*` | 领域服务：音频、房间、网易云、Agent、认证 |
| 4 | `server` | HTTP / WebSocket 传输层 |
| 5 | `cmd` | CLI 入口 |
| 6 | 模块根（`main`） | 进程入口 |

批准的同层依赖：

- `core/plugin -> core/netease`：插件是网易云客户端的适配层。
- `core/agent -> core/plugin`：Agent 通过插件接口搜索音乐。
- `core/room -> core/netease`：房间内 `/netease` 命令搜索。
- `config -> logger`：加载配置时提示 `.env` 缺失或解析失败。`logger` 不依赖任何内部包，且从包初始化起即可用（`InitLogger` 之前写 stderr），这条依赖不会成环。

## 层内职责（批次 34 起）

- HTTP 请求的解析与响应只写在 `server`：`core/*` 不出现 `http.ResponseWriter`（`TestCoreDoesNotServeHTTP`）。
  `core` 的模块提供领域能力，例如 `core/netease` 只是网易云代理的客户端，`/api/netease/*` 的 handler 在 `server/netease_handler.go`。
- 进程级单例只在入口（`server/server.go`、`cmd/`）构造、再注入：`config.Load` 与 `netease.NewClient`
  登记在 `entryPointOnly`（`TestEntryPointOnlyConstructors`）。

## 棘轮规则（已完成使命）

治理开始时用 `knownViolations` 记录已存在的违规（`db -> core/auth`、`core/netease -> core/audio`），
名单只能缩小。批次 1 与批次 6 分别消除了这两条，名单清空后整个豁免机制随之删除：现在任何违规都直接失败。

## 后果

- 新包必须先在 `layers` 里登记层级，否则测试失败，这迫使新增模块时先想清楚它属于哪一层。
- 改动分层规则需要同时改本 ADR 与测试。
