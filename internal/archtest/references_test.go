package archtest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// externalInterfaceMethods 是模块外接口要求的方法名：实现它们的方法由标准库或框架经接口调用，代码里看不到调用点。
// 新类型要满足别的外部接口时在这里登记。
var externalInterfaceMethods = map[string]bool{
	"ServeHTTP":   true, // http.Handler
	"Scan":        true, // sql.Scanner
	"Value":       true, // driver.Valuer
	"MarshalJSON": true, // json.Marshaler
	"TableName":   true, // gorm 表名约定
}

// TestExportedDeclarationsAreReferenced：导出的方法、接口方法、类型与包级常量、变量必须在生产代码里被引用。
//
// make go-dead（deadcode）只检查函数可达性：不管类型、常量与变量；类型只要流经反射（日志字段、JSON 编码），
// 它的全部导出方法都被视为"经反射可达"；接口方法的实现只要类型转成过这个接口也算可达。
// 这里用类型检查器按对象统计引用（T-TOOL-05）：同名的方法在别处被调用不算，
// 原来按名字统计时 RoomRepository.Update、TrackRepository.BeginTx 这类都因此漏报（T-DEAD-03）。
// 经接口的调用 x.Method() 记在接口方法上，再传给模块里实现了这个接口的类型的同名方法；
// 接口里声明方法本身不算引用。由模块外代码经接口调用的方法登记在 externalInterfaceMethods。
func TestExportedDeclarationsAreReferenced(t *testing.T) {
	pkgs := typeCheckModule(t)

	type decl struct {
		pos  token.Position
		kind string
		obj  types.Object
	}
	var decls []decl
	used := map[types.Object]bool{}
	var named []*types.Named // 模块里的具名非接口类型，用来把接口方法的调用传给实现
	for _, p := range pkgs {
		for _, obj := range p.info.Uses {
			used[obj] = true
		}
		for ident, obj := range p.info.Defs {
			if tn, ok := obj.(*types.TypeName); ok && tn.Parent() == tn.Pkg().Scope() {
				if n, ok := tn.Type().(*types.Named); ok && !types.IsInterface(n) {
					named = append(named, n) // 未导出的类型（如 mysqlTrackRepository）同样可能实现接口
				}
			}
			if obj == nil || !ident.IsExported() {
				continue
			}
			switch obj := obj.(type) {
			case *types.TypeName:
				if obj.Parent() != obj.Pkg().Scope() {
					continue // 函数内的局部类型
				}
				decls = append(decls, decl{p.fset.Position(obj.Pos()), "type", obj})
			case *types.Func:
				recv := obj.Type().(*types.Signature).Recv()
				if recv == nil || externalInterfaceMethods[obj.Name()] {
					continue
				}
				kind := "method"
				if types.IsInterface(recv.Type()) {
					kind = "interface method"
				}
				decls = append(decls, decl{p.fset.Position(obj.Pos()), kind, obj})
			case *types.Const, *types.Var:
				if obj.Parent() != obj.Pkg().Scope() {
					continue // 局部常量与变量、结构体字段、参数
				}
				decls = append(decls, decl{p.fset.Position(obj.Pos()), kindOf(obj), obj})
			}
		}
	}

	// 用到的接口方法传给实现：T 或 *T 实现了这个接口，T 的同名方法就算被引用
	for obj := range used {
		fn, ok := obj.(*types.Func)
		if !ok {
			continue
		}
		recv := fn.Type().(*types.Signature).Recv()
		if recv == nil || !types.IsInterface(recv.Type()) {
			continue
		}
		iface := recv.Type().Underlying().(*types.Interface)
		for _, n := range named {
			if !types.Implements(n, iface) && !types.Implements(types.NewPointer(n), iface) {
				continue
			}
			if impl, _, _ := types.LookupFieldOrMethod(types.NewPointer(n), true, fn.Pkg(), fn.Name()); impl != nil {
				used[impl] = true
			}
		}
	}

	sort.Slice(decls, func(i, j int) bool { return decls[i].pos.String() < decls[j].pos.String() })
	for _, d := range decls {
		if !used[d.obj] {
			t.Errorf("%s: exported %s %s is not referenced by production code; delete it", d.pos, d.kind, d.obj.Name())
		}
	}
}

// TestConfigFieldsAreRead：config.Config 的每个字段都要在生产代码里被读取（x.Field）。
// config.Load 给字段赋值不算读取：AudioBitrate、HLSSegmentTime 等五个字段原来只在 Load 里赋值、没有人读，
// .env.example 还写着 HLS_SEGMENT_TIME=10，实际分片时长是常量 4 秒，部署时设了这些变量也不起作用（T-DEAD-06，批次 98）。
func TestConfigFieldsAreRead(t *testing.T) {
	pkgs := typeCheckModule(t)
	read := map[types.Object]bool{}
	var config *types.Struct
	var fset *token.FileSet
	for _, p := range pkgs {
		for _, sel := range p.info.Selections {
			if sel.Kind() == types.FieldVal {
				read[sel.Obj()] = true
			}
		}
		for _, obj := range p.info.Defs {
			if tn, ok := obj.(*types.TypeName); ok && tn.Pkg().Path() == "Bt1QFM/config" && tn.Name() == "Config" {
				config, fset = tn.Type().Underlying().(*types.Struct), p.fset
			}
		}
	}
	if config == nil {
		t.Fatal("没有找到 config.Config")
	}
	for i := 0; i < config.NumFields(); i++ {
		if field := config.Field(i); !read[field] {
			t.Errorf("%s: config.Config.%s is never read by production code; delete it", fset.Position(field.Pos()), field.Name())
		}
	}
}

type checkedPackage struct {
	fset *token.FileSet
	info *types.Info
}

// typeCheckModule 从源码类型检查模块里的全部生产包（不含测试文件与 internal/test* 测试支撑包）。
// 依赖按 go list -deps 的顺序（依赖在前）逐个检查，模块内的包互相导入时用这里检查出的同一份对象，
// 模块外的依赖读 go list -export 给出的导出数据（来自构建缓存，全模块不到 1 秒）。
func typeCheckModule(t *testing.T) []checkedPackage {
	t.Helper()
	cmd := exec.Command("go", "list", "-export", "-deps", "-json=ImportPath,Export,Dir,GoFiles,Module", modulePath+"/...")
	cmd.Dir = moduleRoot(t)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list: %v", err)
	}
	type listed struct {
		ImportPath, Export, Dir string
		GoFiles                 []string
		Module                  *struct{ Path string }
	}
	var all []listed
	for dec := json.NewDecoder(bytes.NewReader(out)); dec.More(); {
		var p listed
		if err := dec.Decode(&p); err != nil {
			t.Fatal(err)
		}
		all = append(all, p)
	}

	fset := token.NewFileSet()
	exportFiles := map[string]string{}
	for _, p := range all {
		exportFiles[p.ImportPath] = p.Export
	}
	external := importer.ForCompiler(fset, "gc", func(path string) (io.ReadCloser, error) {
		file, ok := exportFiles[path]
		if !ok || file == "" {
			return nil, fmt.Errorf("no export data for %s", path)
		}
		return os.Open(file)
	})
	ours := map[string]*types.Package{}
	imp := importerFunc(func(path string) (*types.Package, error) {
		if p, ok := ours[path]; ok {
			return p, nil
		}
		return external.Import(path)
	})

	var checked []checkedPackage
	for _, p := range all {
		if p.Module == nil || p.Module.Path != modulePath {
			continue
		}
		rel := strings.TrimPrefix(strings.TrimPrefix(p.ImportPath, modulePath), "/")
		if isTestCode(rel + "/") {
			continue
		}
		var files []*ast.File
		for _, name := range p.GoFiles {
			f, err := parser.ParseFile(fset, filepath.Join(p.Dir, name), nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			files = append(files, f)
		}
		info := &types.Info{Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{}, Selections: map[*ast.SelectorExpr]*types.Selection{}}
		pkg, err := (&types.Config{Importer: imp}).Check(p.ImportPath, fset, files, info)
		if err != nil {
			t.Fatalf("类型检查 %s: %v", p.ImportPath, err)
		}
		ours[p.ImportPath] = pkg
		checked = append(checked, checkedPackage{fset, info})
	}
	return checked
}

type importerFunc func(path string) (*types.Package, error)

func (f importerFunc) Import(path string) (*types.Package, error) { return f(path) }

func kindOf(obj types.Object) string {
	if _, ok := obj.(*types.Const); ok {
		return "const"
	}
	return "var"
}
