// Package archtest 把架构约束写成可执行的测试。
//
// 规则来源：docs/adr/0002-package-layering.md。
// 修改规则前先更新 ADR。治理开始时的分层违规已全部消除，现在零容忍：不设豁免名单。
package archtest

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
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
	"core/plugin":  3,
	"core/agent":   3,
	"core/room":    3,

	"server": 4,

	"cmd": 5,
	"":    6, // module root (main)
}

// sameLayerAllowed 列出被批准的同层依赖（from -> to）。
var sameLayerAllowed = map[string]bool{
	"core/plugin->core/netease": true, // 插件是网易云客户端的适配层
	"core/agent->core/plugin":   true, // Agent 通过插件接口搜索音乐
	"core/room->core/netease":   true, // 房间内 /netease 命令搜索
	"config->logger":            true, // 加载配置时提示 .env 缺失或解析失败（logger 在 InitLogger 之前写 stderr）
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

// TestNoStringContextKeys 禁止 ctx.Value("xxx") / context.WithValue(ctx, "xxx", v)。
// 身份只能通过 auth.WithIdentity / auth.IdentityFrom 传递（ADR 0003）。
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

// TestConfigLoadedOnlyAtEntryPoints：配置在进程入口加载一次再注入。
// 运行中调用 config.Load() 会重读 .env、打印日志，并让同一进程里出现多份可能不一致的配置。
func TestConfigLoadedOnlyAtEntryPoints(t *testing.T) {
	isEntryPoint := func(rel string) bool {
		return rel == "server/server.go" || strings.HasPrefix(rel, "cmd/")
	}
	inspectGoFiles(t, func(rel string, fset *token.FileSet, file *ast.File) {
		if isEntryPoint(rel) || strings.HasSuffix(rel, "_test.go") {
			return
		}
		ast.Inspect(file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "Load" {
				return true
			}
			if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "config" {
				t.Errorf("%s: config.Load() outside entry points; inject *config.Config instead", fset.Position(call.Pos()))
			}
			return true
		})
	})
}

// TestNoStandardLog：日志只走 Bt1QFM/logger；CLI 子命令的错误经 cobra 的 RunE 返回，由 Execute 统一打印。
// 标准库 log 的输出没有级别与字段、绕开日志配置，log.Fatal 还会跳过 defer 直接退出进程。
func TestNoStandardLog(t *testing.T) {
	inspectGoFiles(t, func(rel string, fset *token.FileSet, file *ast.File) {
		if strings.HasSuffix(rel, "_test.go") {
			return
		}
		for _, imp := range file.Imports {
			if imp.Path.Value == `"log"` {
				t.Errorf("%s: imports standard library log; use Bt1QFM/logger, or return the error from a cobra RunE", fset.Position(imp.Pos()))
			}
		}
	})
}

// externalInterfaceMethods 是模块外接口要求的方法名：实现它们的方法由标准库或框架经接口调用，代码里看不到调用点。
// 新类型要满足别的外部接口时在这里登记。
var externalInterfaceMethods = map[string]bool{
	"ServeHTTP": true, // http.Handler
	"Scan":      true, // sql.Scanner
	"Value":     true, // driver.Valuer
	"TableName": true, // gorm 表名约定
}

// TestExportedMethodsAndTypesAreReferenced：导出方法与导出类型必须在生产代码里被引用。
//
// make go-dead（deadcode）只检查函数可达性：不管类型；而类型只要流经反射（日志字段、JSON 编码），
// 它的全部导出方法都被视为"经反射可达"而不报告。这里按名字做保守检查：
// 生产代码里出现任何同名标识符（声明处除外）就算被引用，所以只会漏报、不会误报。
// 接口里的方法声明也不算引用：模块内接口的方法同样要有调用点（经接口的调用 x.Method() 本身就是引用）；
// 由模块外代码经接口调用的方法（http.Handler 等）登记在 externalInterfaceMethods。
func TestExportedMethodsAndTypesAreReferenced(t *testing.T) {
	type decl struct{ pos, kind, name string }
	var decls []decl
	declIdents := map[*ast.Ident]bool{}
	used := map[string]bool{}
	inspectGoFiles(t, func(rel string, fset *token.FileSet, file *ast.File) {
		if strings.HasSuffix(rel, "_test.go") {
			return
		}
		for _, d := range file.Decls {
			switch d := d.(type) {
			case *ast.FuncDecl:
				declIdents[d.Name] = true
				if d.Recv != nil && d.Name.IsExported() && !externalInterfaceMethods[d.Name.Name] {
					decls = append(decls, decl{fset.Position(d.Pos()).String(), "method", d.Name.Name})
				}
			case *ast.GenDecl:
				for _, spec := range d.Specs {
					if ts, ok := spec.(*ast.TypeSpec); ok {
						declIdents[ts.Name] = true
						if ts.Name.IsExported() {
							decls = append(decls, decl{fset.Position(ts.Pos()).String(), "type", ts.Name.Name})
						}
					}
				}
			}
		}
		ast.Inspect(file, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.InterfaceType:
				// 接口里声明方法不算使用：接口方法也要有调用点，否则实现与声明一起删掉
				for _, m := range n.Methods.List {
					for _, name := range m.Names {
						declIdents[name] = true
					}
				}
			case *ast.Ident:
				if !declIdents[n] {
					used[n.Name] = true
				}
			}
			return true
		})
	})
	for _, d := range decls {
		if !used[d.name] {
			t.Errorf("%s: exported %s %s is not referenced by production code; delete it", d.pos, d.kind, d.name)
		}
	}
}

// TestStreamPathsBuiltOnlyByStreamKey：流的 URL 与对象存储路径 "/streams/[netease/]<id>/<file>" 是对外约定
// （前端、数据库里的 hls 路径、MinIO 对象键都依赖它），只能由 model.StreamKey 构造与解析。
func TestStreamPathsBuiltOnlyByStreamKey(t *testing.T) {
	inspectGoFiles(t, func(rel string, fset *token.FileSet, file *ast.File) {
		if rel == "model/stream.go" || strings.HasSuffix(rel, "_test.go") {
			return
		}
		ast.Inspect(file, func(n ast.Node) bool {
			lit, ok := n.(*ast.BasicLit)
			if ok && lit.Kind == token.STRING && strings.Contains(lit.Value, "streams/") {
				t.Errorf("%s: stream path literal %s; build it with model.StreamKey", fset.Position(lit.Pos()), lit.Value)
			}
			return true
		})
	})
}
