# 唯一的本地/CI 检查入口。CI（.github/workflows/ci.yml）只调用这里的目标，
# 保证"本地能过 = CI 能过"。
#
# 集成测试需要真实 Redis：未设置 TEST_REDIS_ADDR 时相关测试会自动启动
# 本机 redis-server（随机端口），找不到 redis-server 则 Skip 并说明原因。

GO_PACKAGES := ./...
WEB_DIR     := web/ui

.PHONY: check go-check go-build go-vet go-test arch-check web-check web-install

check: go-check web-check

go-check: go-build go-vet go-test

go-build:
	go build $(GO_PACKAGES)

go-vet:
	go vet $(GO_PACKAGES)

go-test:
	go test -race -count=1 $(GO_PACKAGES)

# 架构约束（包依赖方向等）以 Go 测试形式存在于 internal/archtest，
# 这里单独暴露一个目标方便快速运行。
arch-check:
	go test -count=1 ./internal/archtest/...

web-install:
	cd $(WEB_DIR) && yarn install --immutable

# TODO(T-WEB-01): 前端 tsc 基线有 90 个错误，清零后在这里加上 `yarn typecheck`。
web-check:
	cd $(WEB_DIR) && yarn build
