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
