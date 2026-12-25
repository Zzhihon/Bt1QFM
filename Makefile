# 唯一的本地/CI 检查入口。CI（.github/workflows/ci.yml）只调用这里的目标，
# 保证"本地能过 = CI 能过"。
#
# 集成测试需要真实 Redis：未设置 TEST_REDIS_ADDR 时相关测试会自动启动
# 本机 redis-server（随机端口），找不到 redis-server 则 Skip 并说明原因。

GO_PACKAGES := ./...
WEB_DIR     := web/ui

.PHONY: check go-check go-fmt go-build go-vet go-test go-dead arch-check web-check web-install web-e2e

check: go-check web-check web-e2e

go-check: go-fmt go-build go-vet go-test go-dead

go-build:
	go build $(GO_PACKAGES)

# 格式由 gofmt 唯一决定：有未格式化文件即失败，并列出文件名。
# 工具本身失败（解析不了的文件、下载不到工具）也要失败：原来只看输出是否为空，工具没跑起来时输出为空，照样算通过
go-fmt:
	@out=$$(gofmt -l $$(git ls-files '*.go')) || exit 1; if [ -n "$$out" ]; then echo "gofmt needed:"; echo "$$out"; exit 1; fi

# 不可达函数为零：删掉调用方时必须一并删掉被调用方。版本固定，与 go.mod 的 go 1.24 兼容。
# 只统计从 main 可达的代码；internal/test* 是只给测试导入的支撑包，不计入。
DEADCODE := golang.org/x/tools/cmd/deadcode@v0.38.0
go-dead:
	@all=$$(GOTOOLCHAIN=local go run $(DEADCODE) ./...) || exit 1; out=$$(printf '%s\n' "$$all" | grep -v '^internal/test'); if [ -n "$$out" ]; then echo "unreachable functions:"; echo "$$out"; exit 1; fi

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
# check-conventions：规则见 web/ui/scripts/check-conventions.mjs 开头（凭据不进控制台、流 URL、播放元素、hls.js、导出与 context 字段要有使用方）。
web-check:
	cd $(WEB_DIR) && node scripts/check-conventions.mjs src && yarn typecheck && yarn build && node scripts/check-tailwind-classes.mjs src dist

# 浏览器端到端测试（web/ui/e2e）：真实 Chrome + ffmpeg 生成的 HLS 夹具，自带两份生产构建，后端接口全部拦截。
# 需要本机有 Google Chrome（或用 CHROME_BIN 指定可执行文件）与 ffmpeg。
web-e2e:
	cd $(WEB_DIR) && node e2e/run.mjs
