// Package archtest 把架构约束写成可执行的测试。
//
// 规则来源：docs/adr/0002-package-layering.md。
// 修改规则前先更新 ADR。治理开始时的分层违规已全部消除，现在零容忍：不设豁免名单。
package archtest

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
	"unicode"
)

const modulePath = "Bt1QFM"

// layer 越小越底层。一个包只能依赖层级 <= 自己的包（同层依赖需显式允许）。
var layers = map[string]int{
	"config": 0,
	"logger": 0,
	"model":  0,

	"db":      1,
	"cache":   1,
	"storage": 1,

	"repository": 2,

	"core/auth":    3,
	"core/audio":   3,
	"core/netease": 3,
	"core/agent":   3,
	"core/room":    3,

	"server": 4,

	"cmd": 5,
	"":    6, // module root (main)
}

// sameLayerAllowed 列出被批准的同层依赖（from -> to）。
var sameLayerAllowed = map[string]bool{
	"core/room->core/netease": true, // 房间内 /netease 命令搜索
	"config->logger":          true, // 加载配置时提示 .env 缺失或解析失败（logger 在 InitLogger 之前写 stderr）
}

func TestPackageLayering(t *testing.T) {
	root := moduleRoot(t)
	imports := collectImports(t, root)

	var problems []string

	for pkg, deps := range imports {
		fromLayer, ok := layers[pkg]
		if !ok {
			problems = append(problems, "package "+display(pkg)+" has no layer; add it to layers in archtest_test.go and ADR 0002")
			continue
		}
		for dep := range deps {
			toLayer, ok := layers[dep]
			if !ok {
				problems = append(problems, "package "+display(dep)+" (imported by "+display(pkg)+") has no layer")
				continue
			}
			edge := display(pkg) + "->" + display(dep)
			violation := toLayer > fromLayer || (toLayer == fromLayer && !sameLayerAllowed[edge])
			if !violation {
				continue
			}
			problems = append(problems, "forbidden import "+edge+" (layer "+strconv.Itoa(fromLayer)+" -> "+strconv.Itoa(toLayer)+")")
		}
	}

	for pkg := range layers {
		if _, exists := imports[pkg]; !exists {
			problems = append(problems, "layers lists "+display(pkg)+" but no such package exists; remove it from layers and ADR 0002")
		}
	}

	sort.Strings(problems)
	for _, p := range problems {
		t.Error(p)
	}
}

func display(pkg string) string {
	if pkg == "" {
		return "main"
	}
	return pkg
}

func moduleRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("go.mod not found")
		}
		dir = parent
	}
}

// collectImports 返回 包相对路径 -> 它依赖的模块内包集合（不含测试文件）。
func collectImports(t *testing.T, root string) map[string]map[string]bool {
	t.Helper()
	result := map[string]map[string]bool{}
	fset := token.NewFileSet()

	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			name := d.Name()
			if path != root && (strings.HasPrefix(name, ".") || name == "web" || name == "node_modules" || name == "internal") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}

		file, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, filepath.Dir(path))
		if err != nil {
			return err
		}
		pkg := filepath.ToSlash(rel)
		if pkg == "." {
			pkg = ""
		}
		if result[pkg] == nil {
			result[pkg] = map[string]bool{}
		}
		for _, spec := range file.Imports {
			importPath, _ := strconv.Unquote(spec.Path.Value)
			if importPath == modulePath {
				result[pkg][""] = true
				continue
			}
			if dep, ok := strings.CutPrefix(importPath, modulePath+"/"); ok {
				result[pkg][dep] = true
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return result
}

// isTestCode：测试文件与 internal/test* 下的测试支撑包不算生产代码，
// 与 Makefile 的 go-dead 同一口径。生产代码导入这些包时 TestPackageLayering 报 "has no layer"，豁免不会漏进生产代码。
func isTestCode(rel string) bool {
	return strings.HasSuffix(rel, "_test.go") || strings.HasPrefix(rel, "internal/test")
}

// inspectGoFiles 解析模块内除 web/、node_modules/、隐藏目录以外的全部 .go 文件。
func inspectGoFiles(t *testing.T, visit func(rel string, fset *token.FileSet, file *ast.File)) {
	t.Helper()
	root := moduleRoot(t)
	fset := token.NewFileSet()
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != root && (strings.HasPrefix(d.Name(), ".") || d.Name() == "web" || d.Name() == "node_modules") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		visit(filepath.ToSlash(rel), fset, file)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// TestNoStringContextKeys 禁止 ctx.Value("xxx") / context.WithValue(ctx, "xxx", v)。
// 身份只能通过 auth.WithIdentity / auth.IdentityFrom 传递（ADR 0003）。
func TestNoStringContextKeys(t *testing.T) {
	inspectGoFiles(t, func(_ string, fset *token.FileSet, file *ast.File) {
		ast.Inspect(file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			keyArg := -1
			switch {
			case sel.Sel.Name == "Value" && len(call.Args) == 1:
				keyArg = 0
			case sel.Sel.Name == "WithValue" && len(call.Args) == 3:
				keyArg = 1
			}
			if keyArg < 0 {
				return true
			}
			if lit, ok := call.Args[keyArg].(*ast.BasicLit); ok && lit.Kind == token.STRING {
				t.Errorf("%s: string context key %s; use a private key type (see core/auth/identity.go)", fset.Position(call.Pos()), lit.Value)
			}
			return true
		})
	})
}

// assumedPackageName 按 goimports 的约定由导入路径推断包名：去掉主版本后缀与 "go-" 前缀，截到第一个非标识符字符。
// "github.com/go-redis/redis/v8" → redis，"github.com/minio/minio-go/v7" → minio。
func assumedPackageName(importPath string) string {
	base := path.Base(importPath)
	if version, ok := strings.CutPrefix(base, "v"); ok && path.Dir(importPath) != "." {
		if _, err := strconv.Atoi(version); err == nil {
			base = path.Base(path.Dir(importPath))
		}
	}
	base = strings.TrimPrefix(base, "go-")
	if i := strings.IndexFunc(base, func(r rune) bool {
		return r != '_' && !unicode.IsLetter(r) && !unicode.IsDigit(r)
	}); i >= 0 {
		base = base[:i]
	}
	return base
}

// packageRefs 对 file 里每处对包级标识符的引用调用 visit(导入路径, 标识符, 位置)。
// 按导入路径而不是源码里的包名识别：别名导入（ne "Bt1QFM/core/netease"）照样识别，
// 本包内不带包名的引用记为本包的路径。取函数值（mk := netease.NewClient）与调用一样算引用。
// 不处理局部变量遮蔽导入名（需要类型信息），这类写法在本仓库不存在。
func packageRefs(rel string, file *ast.File, visit func(importPath, name string, pos token.Pos)) {
	imports := map[string]string{} // 文件内使用的包名 -> 导入路径
	for _, spec := range file.Imports {
		importPath, _ := strconv.Unquote(spec.Path.Value)
		name := assumedPackageName(importPath)
		if spec.Name != nil {
			name = spec.Name.Name
		}
		imports[name] = importPath
	}
	self := modulePath
	if dir := path.Dir(rel); dir != "." {
		self += "/" + dir
	}

	skip := map[*ast.Ident]bool{} // 声明处与选择器右侧的标识符不是本包引用
	for _, d := range file.Decls {
		if fn, ok := d.(*ast.FuncDecl); ok {
			skip[fn.Name] = true
		}
	}
	ast.Inspect(file, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.SelectorExpr:
			skip[n.Sel] = true
			if x, ok := n.X.(*ast.Ident); ok {
				if importPath, ok := imports[x.Name]; ok {
					skip[x] = true
					visit(importPath, n.Sel.Name, n.Pos())
				}
			}
		case *ast.Ident:
			if !skip[n] {
				visit(self, n.Name, n.Pos())
			}
		}
		return true
	})
}

// entryPointOnly 列出只能在进程入口（server/server.go、cmd/）调用一次、再注入给各模块的构造函数。
var entryPointOnly = map[string]string{
	// 运行中调用会重读 .env、打印日志，并让同一进程里出现多份可能不一致的配置
	modulePath + "/config.Load": "inject *config.Config instead",
	// 每个模块各建一个客户端时，各自从环境变量取地址与 cookie，连接池也各占一份
	modulePath + "/core/netease.NewClient": "inject the *netease.Client built in server/server.go instead",
}

// TestEntryPointOnlyConstructors：entryPointOnly 里的函数只在进程入口引用。
func TestEntryPointOnlyConstructors(t *testing.T) {
	isEntryPoint := func(rel string) bool {
		return rel == "server/server.go" || strings.HasPrefix(rel, "cmd/")
	}
	inspectGoFiles(t, func(rel string, fset *token.FileSet, file *ast.File) {
		if isEntryPoint(rel) || isTestCode(rel) {
			return
		}
		packageRefs(rel, file, func(importPath, name string, pos token.Pos) {
			if hint, ok := entryPointOnly[importPath+"."+name]; ok {
				t.Errorf("%s: %s.%s outside entry points; %s", fset.Position(pos), path.Base(importPath), name, hint)
			}
		})
	})
}

// serverSideHTTP 是只在 HTTP 服务端出现的 net/http 标识符
var serverSideHTTP = map[string]bool{"ResponseWriter": true, "Handler": true, "HandlerFunc": true, "ServeMux": true}

// TestCoreDoesNotServeHTTP：HTTP 的路由与响应只写在 server 层（ADR 0002）；
// core 的模块提供领域能力，由 server 的 handler 调用。core 可以作为客户端发 HTTP 请求。
func TestCoreDoesNotServeHTTP(t *testing.T) {
	inspectGoFiles(t, func(rel string, fset *token.FileSet, file *ast.File) {
		if !strings.HasPrefix(rel, "core/") || isTestCode(rel) {
			return
		}
		packageRefs(rel, file, func(importPath, name string, pos token.Pos) {
			if importPath == "net/http" && serverSideHTTP[name] {
				t.Errorf("%s: http.%s in core; move the handler to server/", fset.Position(pos), name)
			}
		})
	})
}

// contextlessHTTP 是发出请求却不带 ctx 的 net/http 函数
var contextlessHTTP = map[string]bool{"NewRequest": true, "Get": true, "Head": true, "Post": true, "PostForm": true}

// TestOutboundHTTPCarriesContext：生产代码发出的 HTTP 请求都带 ctx（http.NewRequestWithContext），
// 调用方结束（浏览器断开、转码超时）时请求随之取消。原来网易云客户端用 http.NewRequest，
// 匿名的用户歌单接口在浏览器断开后照样把最多 30 页请求完（T-SEC-18，批次 193）。
// 只查包级函数；http.Client 的 Get、Post 等方法要类型信息才认得出，目前生产代码里没有用到。
func TestOutboundHTTPCarriesContext(t *testing.T) {
	inspectGoFiles(t, func(rel string, fset *token.FileSet, file *ast.File) {
		if isTestCode(rel) {
			return
		}
		packageRefs(rel, file, func(importPath, name string, pos token.Pos) {
			if importPath == "net/http" && contextlessHTTP[name] {
				t.Errorf("%s: http.%s sends a request without a context; use http.NewRequestWithContext", fset.Position(pos), name)
			}
		})
	})
}

// TestServerWritesJSONOnlyThroughWriteJSON：server 包的 JSON 响应只经 writeJSON（server/respond.go）写出。
// 原来约 35 处各自 json.NewEncoder(w).Encode：有的不设 Content-Type（浏览器按 text/plain 处理），
// 有的忽略编码错误，有的重复设置 CORS 中间件已设的头（T-API-02，批次 96）。
func TestServerWritesJSONOnlyThroughWriteJSON(t *testing.T) {
	inspectGoFiles(t, func(rel string, fset *token.FileSet, file *ast.File) {
		if !strings.HasPrefix(rel, "server/") || rel == "server/respond.go" || isTestCode(rel) {
			return
		}
		packageRefs(rel, file, func(importPath, name string, pos token.Pos) {
			if importPath == "encoding/json" && name == "NewEncoder" {
				t.Errorf("%s: json.NewEncoder in server; write JSON responses with writeJSON", fset.Position(pos))
			}
		})
	})
}

// TestServerDecodesJSONOnlyThroughDecodeJSON：server 包的 JSON 请求体只经 server/request_json.go 的 readJSON / decodeJSON 解码。
// 原来 17 处各自 json.NewDecoder(r.Body).Decode，只有批量加歌套了 MaxBytesReader：
// 一个不闭合的超长字符串整段读进内存才报错，不登录就能让进程 OOM（T-SEC-19，批次 202）
func TestServerDecodesJSONOnlyThroughDecodeJSON(t *testing.T) {
	inspectGoFiles(t, func(rel string, fset *token.FileSet, file *ast.File) {
		if !strings.HasPrefix(rel, "server/") || rel == "server/request_json.go" || isTestCode(rel) {
			return
		}
		packageRefs(rel, file, func(importPath, name string, pos token.Pos) {
			if importPath == "encoding/json" && name == "NewDecoder" {
				t.Errorf("%s: json.NewDecoder in server; decode request bodies with decodeJSON or readJSON", fset.Position(pos))
			}
		})
	})
}

// TestServerRoutesDeclareMethods：HTTP 方法只在路由上限定（.Methods(...)），处理函数不再自己判断。
// 批次 109 之前有 9 个处理函数各自比较 r.Method 并回 405，而它们的路由早已限定了方法：方法不对的请求
// 根本到不了处理函数（落到兜底的静态文件服务），那些分支走不到，却让人以为方法是在处理函数里把关的。
// 每个 HandleFunc/Handle 都要接 .Methods（/ws/ 除外：WebSocket 握手由 websocket.Upgrader 检查）；
// 处理函数里不许出现 r.Method != …（同一路径按方法分派的 switch 不受影响）。
func TestServerRoutesDeclareMethods(t *testing.T) {
	inspectGoFiles(t, func(rel string, fset *token.FileSet, file *ast.File) {
		if !strings.HasPrefix(rel, "server/") || isTestCode(rel) {
			return
		}
		ast.Inspect(file, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.BinaryExpr:
				if sel, ok := n.X.(*ast.SelectorExpr); ok && n.Op == token.NEQ && sel.Sel.Name == "Method" {
					t.Errorf("%s: handler checks the HTTP method itself; declare it on the route with .Methods(...)", fset.Position(n.Pos()))
				}
			case *ast.ExprStmt:
				// router.HandleFunc(path, h) 单独成句，说明后面没有接 .Methods(...)
				call, ok := n.X.(*ast.CallExpr)
				if !ok || len(call.Args) == 0 {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok || (sel.Sel.Name != "HandleFunc" && sel.Sel.Name != "Handle") {
					return true
				}
				if path, ok := call.Args[0].(*ast.BasicLit); ok && strings.HasPrefix(strings.Trim(path.Value, "`\""), "/ws/") {
					return true
				}
				t.Errorf("%s: route without .Methods(...); every HTTP route declares its methods", fset.Position(n.Pos()))
			}
			return true
		})
	})
}

// TestSQLOrderEndsWithID：排序的最后一个键是 id，并列的几行顺序固定；自增主键的表上它也与写入顺序一致
// （公告的 id 是 UUID，只保证顺序固定，不保证后写的在前）。只按时间、优先级、位置排，
// 并列的几行谁先谁后由执行计划决定：批次 151 之前房间消息只按 created_at 翻页，真实 MySQL 上同一时刻的
// 三条逐页读到 third、second、third，first 一次也读不到；批量上传的一张专辑同一秒写入，曲库每次刷新顺序可能不同。
// 认 SQL 字符串里的 ORDER BY 子句与 GORM 的 Order("...") 参数；排序列靠拼接补上、或者 Order 的参数不是字面量时
// 看不出最后一个键，同样判失败，而不是放过。不认子查询与窗口函数里的 ORDER BY，也看不出 xxx.id 是不是唯一的
func TestSQLOrderEndsWithID(t *testing.T) {
	inspectGoFiles(t, func(rel string, fset *token.FileSet, file *ast.File) {
		if isTestCode(rel) {
			return
		}
		for _, problem := range sqlOrderProblems(fset, file) {
			t.Error(problem)
		}
	})
}

// 规则本身：看得出最后一个键的放过，看不出的（拼接、非字面量）与不以 id 收尾的都报出来
func TestSQLOrderRuleCatchesHiddenKeys(t *testing.T) {
	const src = "package p\n" +
		"func f(db *gorm.DB, col string) {\n" +
		"\t_ = \"SELECT * FROM t ORDER BY created_at DESC, id DESC LIMIT 10\"\n" + // 3 放过
		"\t_ = \"SELECT * FROM t ORDER BY created_at DESC LIMIT 10\"\n" + // 4 不以 id 收尾
		"\t_ = \"SELECT * FROM t ORDER BY \" + col\n" + // 5 拼接
		"\tdb.Order(col)\n" + // 6 非字面量
		"\tdb.Order(\"joined_at DESC, room_members.id DESC\")\n" + // 7 放过
		"\t_ = \"SELECT * FROM t ORDER BY a, `id` FOR UPDATE\"\n" + // 8 放过
		"\t_ = \"SELECT * FROM t ORDER BY a, id;\"\n" + // 9 放过
		"}\n"
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "p.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	var lines []int
	for _, problem := range sqlOrderProblems(fset, file) {
		line, _ := strconv.Atoi(strings.Split(problem, ":")[1])
		lines = append(lines, line)
	}
	if fmt.Sprint(lines) != "[4 5 6]" {
		t.Fatalf("应只报第 4、5、6 行，实际 %v：%q", lines, sqlOrderProblems(fset, file))
	}
}

var (
	sqlOrderBy     = regexp.MustCompile(`(?is)\bORDER\s+BY\s+(.+?)\s*(?:\bLIMIT\b|\bOFFSET\b|\bFOR\s+UPDATE\b|;|$)`)
	sqlOrderByTail = regexp.MustCompile(`(?is)\bORDER\s+BY\s*$`)
	sqlIDKey       = regexp.MustCompile("(?i)^(\\w+\\.)?`?id`?(\\s+(ASC|DESC))?$")
)

// sqlOrderProblems 列出 file 里排序不以 id 收尾、或者看不出最后一个键的地方，每条以 “文件:行:列: ” 开头
func sqlOrderProblems(fset *token.FileSet, file *ast.File) []string {
	var problems []string
	report := func(pos token.Pos, format string, args ...any) {
		problems = append(problems, fmt.Sprintf("%s: %s", fset.Position(pos), fmt.Sprintf(format, args...)))
	}
	checkKeys := func(pos token.Pos, keys string) {
		parts := strings.Split(keys, ",")
		if last := strings.TrimSpace(parts[len(parts)-1]); !sqlIDKey.MatchString(last) {
			report(pos, "ORDER BY %q ends with %q; add id as the last key so rows that tie keep a fixed order", keys, last)
		}
	}
	ast.Inspect(file, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.BasicLit:
			value, ok := stringLiteral(n)
			if !ok {
				return true
			}
			if sqlOrderByTail.MatchString(value) {
				report(n.Pos(), "ORDER BY is completed by concatenation; write the whole clause in one literal so its last key can be checked")
			}
			for _, m := range sqlOrderBy.FindAllStringSubmatch(value, -1) {
				checkKeys(n.Pos(), m[1])
			}
		case *ast.CallExpr:
			sel, ok := n.Fun.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "Order" || len(n.Args) != 1 {
				return true
			}
			value, ok := stringLiteral(n.Args[0])
			if !ok {
				report(n.Args[0].Pos(), "Order takes a non-literal argument; pass the whole clause as one string literal so its last key can be checked")
				return true
			}
			checkKeys(n.Args[0].Pos(), value)
		}
		return true
	})
	return problems
}

// stringLiteral 是字符串字面量 e 的值；e 不是字符串字面量时返回 false
func stringLiteral(e ast.Expr) (string, bool) {
	lit, ok := e.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return "", false
	}
	value, err := strconv.Unquote(lit.Value)
	return value, err == nil
}

// TestRepositoriesDoNotLog：仓库层不打日志，只返回带上下文的错误（fmt.Errorf … %w），由调用方记一次。
// 批次 110 之前专辑仓库每个方法进出都打日志（82 行），出错时仓库记一条、处理函数再记一条；
// 其余仓库本来就不打。成功的写操作也不在这里记：需要时由处理函数按业务含义记。
func TestRepositoriesDoNotLog(t *testing.T) {
	inspectGoFiles(t, func(rel string, fset *token.FileSet, file *ast.File) {
		if !strings.HasPrefix(rel, "repository/") || isTestCode(rel) {
			return
		}
		for _, imp := range file.Imports {
			if imp.Path.Value == `"Bt1QFM/logger"` {
				t.Errorf("%s: repository imports logger; return a wrapped error and let the caller log it once", fset.Position(imp.Pos()))
			}
		}
	})
}

// TestRepositoryListsAreNeverNil：仓库函数返回的切片不能是 `var x []T` 声明的。没有行时它是 nil，
// 处理函数写成 JSON 就是 null 而不是 []：批次 117 之前没有专辑的用户 GET /api/albums 得到 null，
// 专辑页报 “Invalid response format”。用 make([]T, 0)。
func TestRepositoryListsAreNeverNil(t *testing.T) {
	inspectGoFiles(t, func(rel string, fset *token.FileSet, file *ast.File) {
		if !strings.HasPrefix(rel, "repository/") || isTestCode(rel) {
			return
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			nilSlices := map[string]token.Pos{}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.ValueSpec:
					if _, isSlice := n.Type.(*ast.ArrayType); isSlice && n.Type.(*ast.ArrayType).Len == nil && len(n.Values) == 0 {
						for _, name := range n.Names {
							nilSlices[name.Name] = name.Pos()
						}
					}
				case *ast.ReturnStmt:
					for _, result := range n.Results {
						if id, ok := result.(*ast.Ident); ok {
							if pos, found := nilSlices[id.Name]; found {
								t.Errorf("%s: %s returns %s declared as a nil slice at %s; use make([]T, 0) so JSON gets [] instead of null",
									fset.Position(n.Pos()), fn.Name.Name, id.Name, fset.Position(pos))
							}
						}
					}
				}
				return true
			})
		}
	})
}

// TestServerDoesNotEchoErrors：server 包不把错误原文写进响应（http.Error、writeJSON、WebSocket 的 sendError）。
// 错误原文可能带着数据库地址、网易云代理与 AI 接口的内网地址（批次 118、119）：内部错误记日志、回固定文案，
// 给用户看的错误用各自的类型（如 room.Error），参数校验的说明是字符串（如 parseSongIDs 的 problem）。
// 认两种写法：调用 .Error()，以及参数里出现名为 err 或以 Err 结尾的变量（如 fmt.Sprintf("...: %v", err)，批次 129 修掉 12 处）。
// 后者按命名判断：错误变量按 Go 的习惯命名，规则才有效
func TestServerDoesNotEchoErrors(t *testing.T) {
	inspectGoFiles(t, func(rel string, fset *token.FileSet, file *ast.File) {
		if !strings.HasPrefix(rel, "server/") || isTestCode(rel) {
			return
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok || !writesResponse(call.Fun) {
					return true
				}
				for _, arg := range call.Args {
					ast.Inspect(arg, func(n ast.Node) bool {
						switch n := n.(type) {
						case *ast.CallExpr:
							if sel, ok := n.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Error" && len(n.Args) == 0 {
								t.Errorf("%s: %s writes an error's text to the client; log it and send a fixed message", fset.Position(n.Pos()), fn.Name.Name)
							}
						case *ast.SelectorExpr:
							return false // 只看 X，不把 http.Error、room.ErrRoomClosed 的 Sel 当成变量（X 在别处另有调用时由 CallExpr 分支检查）
						case *ast.Ident:
							if n.Name == "err" || strings.HasSuffix(n.Name, "Err") {
								t.Errorf("%s: %s passes error %s into the response; log it and send a fixed message", fset.Position(n.Pos()), fn.Name.Name, n.Name)
							}
						}
						return true
					})
				}
				return true
			})
		}
	})
}

// writesResponse 判断调用的是不是往客户端写内容的函数：http.Error、writeJSON、xxx.sendError
func writesResponse(fun ast.Expr) bool {
	switch f := fun.(type) {
	case *ast.Ident:
		return f.Name == "writeJSON"
	case *ast.SelectorExpr:
		if pkg, ok := f.X.(*ast.Ident); ok && pkg.Name == "http" {
			return f.Sel.Name == "Error"
		}
		return f.Sel.Name == "sendError"
	}
	return false
}

// TestNoStandardLog：日志只走 Bt1QFM/logger；CLI 子命令的错误经 cobra 的 RunE 返回，由 Execute 统一打印。
// 标准库 log 的输出没有级别与字段、绕开日志配置，log.Fatal 还会跳过 defer 直接退出进程。
func TestNoStandardLog(t *testing.T) {
	inspectGoFiles(t, func(rel string, fset *token.FileSet, file *ast.File) {
		if isTestCode(rel) {
			return
		}
		for _, imp := range file.Imports {
			if imp.Path.Value == `"log"` {
				t.Errorf("%s: imports standard library log; use Bt1QFM/logger, or return the error from a cobra RunE", fset.Position(imp.Pos()))
			}
		}
	})
}

// TestStreamPathsBuiltOnlyByStreamKey：流的 URL 与对象存储路径 "/streams/[netease/]<id>/<file>" 是对外约定
// （前端、数据库里的 hls 路径、MinIO 对象键都依赖它），只能由 model.StreamKey 构造与解析。
// 本地临时目录、Redis 键也由它派生（T-REL-14）：单独的 "streams" 路径段同样不许出现，
// 否则 filepath.Join(…, "streams", id) 这类只用裸 ID 的拼法就绕过了检查，本地曲目 N 与网易云歌曲 N 又会混在一起。
func TestStreamPathsBuiltOnlyByStreamKey(t *testing.T) {
	inspectGoFiles(t, func(rel string, fset *token.FileSet, file *ast.File) {
		if rel == "model/stream.go" || isTestCode(rel) {
			return
		}
		ast.Inspect(file, func(n ast.Node) bool {
			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			value, err := strconv.Unquote(lit.Value) // 反引号与双引号写法一视同仁
			if err == nil && (strings.Contains(value, "streams/") || strings.Trim(value, "/") == "streams") {
				t.Errorf("%s: stream path literal %s; build it with model.StreamKey", fset.Position(lit.Pos()), lit.Value)
			}
			return true
		})
	})
}

// TestRedisClientsCreatedInOnePlace：Redis 客户端只在 cache/redis.go（生产）与 internal/testredis（测试）里创建。
// 测试要么用 testredis.Use 连真实 Redis，要么用 testredis.Unreachable 让缓存操作都失败（ADR 0001）；
// 测试里自己拼一个客户端，就会再出现"未设置 TEST_REDIS_ADDR 时悄悄退回不可达地址"这类各写各的约定。
func TestRedisClientsCreatedInOnePlace(t *testing.T) {
	// 升级到 v9（模块改名为 github.com/redis/go-redis）后规则照样生效
	isRedisClientPackage := func(importPath string) bool {
		return strings.HasPrefix(importPath, "github.com/go-redis/redis") || strings.HasPrefix(importPath, "github.com/redis/go-redis")
	}
	inspectGoFiles(t, func(rel string, fset *token.FileSet, file *ast.File) {
		if rel == "cache/redis.go" || strings.HasPrefix(rel, "internal/testredis/") {
			return
		}
		packageRefs(rel, file, func(importPath, name string, pos token.Pos) {
			if isRedisClientPackage(importPath) && (name == "NewRing" || strings.HasPrefix(name, "New") && strings.HasSuffix(name, "Client")) {
				t.Errorf("%s: redis.%s; use cache.RedisClient, or testredis.Use / testredis.Unreachable in tests", fset.Position(pos), name)
			}
		})
	})
}

// TestTestHelpersNotCopiedAcrossPackages：不同包的测试文件里不许出现同名的辅助函数。
// 同名通常是复制来的，复制之后会各自改动（批次 65 收拢的 requireFFmpeg 两份已经不一样了）；
// 多个包共用的测试辅助放进 internal/test* 下的测试支撑包，那里不算生产代码，make go-dead 也不检查。
func TestTestHelpersNotCopiedAcrossPackages(t *testing.T) {
	defined := map[string]map[string]token.Position{} // 函数名 -> 包目录 -> 第一次定义的位置
	inspectGoFiles(t, func(rel string, fset *token.FileSet, file *ast.File) {
		if !strings.HasSuffix(rel, "_test.go") {
			return
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv != nil || ast.IsExported(fn.Name.Name) || fn.Name.Name == "init" {
				continue
			}
			dirs := defined[fn.Name.Name]
			if dirs == nil {
				dirs = map[string]token.Position{}
				defined[fn.Name.Name] = dirs
			}
			if _, ok := dirs[path.Dir(rel)]; !ok {
				dirs[path.Dir(rel)] = fset.Position(fn.Pos())
			}
		}
	})
	names := make([]string, 0, len(defined))
	for name := range defined {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if len(defined[name]) < 2 {
			continue
		}
		var places []string
		for _, pos := range defined[name] {
			places = append(places, pos.String())
		}
		sort.Strings(places)
		t.Errorf("test helper %s is defined in several packages: %s; move it into an internal/test* package", name, strings.Join(places, ", "))
	}
}

// TestSongCardsBuiltOnlyBySearch：歌曲卡片（model.SongCard）只由 core/netease 的 SearchSongCards 生成。
// 房间的 /netease 搜歌与 AI 推荐曾各写一份"搜歌、转卡片、逐首查封面"（T-NET-04，批次 66），两份的封面规则与请求次数都不一样。
// 新的音乐来源要生成卡片时，把它加进 songCardBuilders 并在这里写明理由。
func TestSongCardsBuiltOnlyBySearch(t *testing.T) {
	songCardBuilders := map[string]bool{"core/netease/song.go": true}
	inspectGoFiles(t, func(rel string, fset *token.FileSet, file *ast.File) {
		if songCardBuilders[rel] || isTestCode(rel) {
			return
		}
		ast.Inspect(file, func(n ast.Node) bool {
			lit, ok := n.(*ast.CompositeLit)
			if !ok || lit.Type == nil || len(lit.Elts) == 0 {
				return true // 空的 []model.SongCard{} 不算生成卡片；省略类型的内层元素由外层字面量报告
			}
			// 类型里任何位置出现 SongCard / SongCardList 都算：model.SongCard{…}、[]model.SongCard{{…}}、
			// model.SongCardList{{…}}、map[string]model.SongCard{…}
			builds := false
			ast.Inspect(lit.Type, func(n ast.Node) bool {
				if id, ok := n.(*ast.Ident); ok && (id.Name == "SongCard" || id.Name == "SongCardList") {
					builds = true
				}
				return !builds
			})
			if builds {
				t.Errorf("%s: model.SongCard literal; get song cards from netease.Client.SearchSongCards", fset.Position(lit.Pos()))
			}
			return true
		})
	})
}
