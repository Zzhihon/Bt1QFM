# 工程治理入口

给人和 Agent 的同一份入口。开始改代码前读完这一页。

## 一条命令

```bash
make check        # = go-check（build + vet + race test + 架构规则）+ web-check（前端构建）
make arch-check   # 只跑包分层规则
```

CI（`.github/workflows/ci.yml`）只调用这些目标。本地能过，CI 就能过。

## 文档地图

| 文件 | 回答什么问题 |
|---|---|
| `docs/governance/TASKS.md` | 还有什么要做、什么在等人确认 |
| `docs/governance/PROGRESS.md` | 每批做了什么、怎么验证的 |
| `docs/governance/FIRST_PRINCIPLES.md` | 从第一性原理看，这个系统哪些环节可以删除、未来功能怎么接 |
| `docs/adr/` | 已确立、且有机器检查的架构决策 |

## 硬规则（都有自动检查）

1. 包依赖方向：见 ADR 0002，`internal/archtest` 执行。
2. 身份认证只有一个入口：路由挂 `requireAuth`，handler 用 `currentUser` 取身份，禁止字符串 context key（ADR 0003）。
3. 房间里谁在线、谁在听歌模式只看 `RoomHub` 里的连接，角色与权限只看数据库的成员记录，不另存在线表或订阅表（ADR 0004，`core/room/presence_test.go`、`core/room/listen_sync_test.go` 执行）。
4. 前端只用同源地址：接口与流用相对路径，WebSocket 地址只由 `utils/socket.ts` 的 `wsUrl` 拼（ADR 0005，`web/ui/scripts/check-conventions.mjs` 规则 7 执行）。

## 约定

- 每批改动独立 commit，commit 信息说明删除了什么旧实现。
- 引入新标准实现时必须迁移全部调用方并删除旧实现；不允许新旧并存。
- 需要产品决策或破坏性迁移的事项写进 `TASKS.md` 的 `DECIDE`，不要擅自实施。
