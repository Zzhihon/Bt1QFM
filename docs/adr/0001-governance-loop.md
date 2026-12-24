# ADR 0001：架构治理的工作方式

- 状态：已采纳（2026-12-23）

## 背景

治理开始时：Go 代码 0 个测试；`go build ./...` 因 `core/netease/example` 编译失败；
前端 `tsc --noEmit` 有 90 个错误但构建脚本跳过了类型检查；`yarn.lock` 是 Yarn 1 格式而
`packageManager` 声明 Yarn 4，部署流水线每次都用 `YARN_ENABLE_IMMUTABLE_INSTALLS=false`
重新解析依赖；同时存在 `package-lock.json`。没有任何 PR 级别的质量闸门。

## 决策

1. **唯一检查入口**：`Makefile` 的 `make check`（= `go-check` + `web-check`）。
   `.github/workflows/ci.yml` 只调用 Makefile 目标，不写独立逻辑。
2. **唯一包管理器**：前端只用 Yarn 4，提交 Berry 格式 `yarn.lock`，CI 使用 `--immutable`；删除 `package-lock.json`。
3. **每批改动闭环**：扫描 → 方案对比 → 行为基线/测试 → 完整迁移 → 删除旧实现 → 复审 → 验证 → 防回归约束 → 记录。
   记录写在 `docs/governance/PROGRESS.md`，待办与待确认事项写在 `docs/governance/TASKS.md`。
4. **真实依赖测试**：需要 Redis 的测试优先使用 `TEST_REDIS_ADDR`，否则自动启动本机 `redis-server`，
   都没有则 `Skip` 并写明原因，不用假 mock 冒充通过。CI 中（设置了 `CI`）缺少依赖则失败而不是跳过（`internal/testenv.SkipUnlessCI`，批次 65），
   ffmpeg、minio 等其他外部依赖同样如此。需要 MySQL 的测试用 `internal/testmysql`（批次 105）：读 `TEST_MYSQL_DSN`，
   每个测试新建一个库、用 `db.InitDB` 建表，结束后删库；本机不自动起 mysqld（初始化数据目录太慢），没有 DSN 就按上面的规则跳过或失败。
5. **需要产品决策或破坏性迁移的事项**只记录到 `TASKS.md` 的"待确认"区，不擅自实施。

## 后果

- 任何 Agent 接手时只需要读 `docs/governance/README.md` 就知道入口、规则和当前进度。
- `frontend-deploy.yml` 仍使用非 immutable 安装；在确认部署机无额外约束后改为 `--immutable`（T-TOOL-02）。
