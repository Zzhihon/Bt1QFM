# 唯一的本地/CI 检查入口。CI（.github/workflows/ci.yml）只调用这里的目标，
# 保证"本地能过 = CI 能过"。
#
# 集成测试需要真实 Redis：未设置 TEST_REDIS_ADDR 时相关测试会自动启动
# 本机 redis-server（随机端口），找不到 redis-server 则 Skip 并说明原因。

GO_PACKAGES := ./...
WEB_DIR     := web/ui

.PHONY: check go-check go-fmt go-build go-vet go-test go-dead arch-check web-check web-install

check: go-check web-check

go-check: go-fmt go-build go-vet go-test go-dead

go-build:
	go build $(GO_PACKAGES)

# 格式由 gofmt 唯一决定：有未格式化文件即失败，并列出文件名
go-fmt:
	@out=$$(gofmt -l $$(git ls-files '*.go')); if [ -n "$$out" ]; then echo "gofmt needed:"; echo "$$out"; exit 1; fi

# 不可达函数为零：删掉调用方时必须一并删掉被调用方。版本固定，与 go.mod 的 go 1.24 兼容。
DEADCODE := golang.org/x/tools/cmd/deadcode@v0.38.0
go-dead:
	@out=$$(GOTOOLCHAIN=local go run $(DEADCODE) ./...); if [ -n "$$out" ]; then echo "unreachable functions:"; echo "$$out"; exit 1; fi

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

# 类型检查是闸门的一部分：vite build 只转译不检查类型。
# check-console-secrets：console.* 不得输出 token、localStorage、document.cookie（按 AST 判断，字符串里提到不算）。
web-check:
	cd $(WEB_DIR) && node scripts/check-console-secrets.mjs src && yarn typecheck && yarn build
