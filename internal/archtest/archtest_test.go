// Package archtest 把架构约束写成可执行的测试。
//
// 规则来源：docs/adr/0002-package-layering.md。
// 修改规则前先更新 ADR；新增违规不允许"顺手加进 knownViolations"，
// knownViolations 只能缩小（棘轮）。
package archtest

import (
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

	"db":         1,
	"cache":      1,
	"storage":    1,
	"core/utils": 1,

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
}

// knownViolations 是治理开始时就存在、尚未消除的违规。只能删除，不能新增。
var knownViolations = map[string]bool{
	"db->core/auth":            true, // 种子用户密码哈希，T-SEC-03
	"core/netease->core/audio": true, // NeteaseHandler 持有 MP3Processor，T-AUD-02
}

func TestPackageLayering(t *testing.T) {
	root := moduleRoot(t)
	imports := collectImports(t, root)

	seen := map[string]bool{}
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
			if knownViolations[edge] {
				seen[edge] = true
				continue
			}
			problems = append(problems, "forbidden import "+edge+" (layer "+strconv.Itoa(fromLayer)+" -> "+strconv.Itoa(toLayer)+")")
		}
	}

	for edge, active := range knownViolations {
		if active && !seen[edge] {
			problems = append(problems, "known violation "+edge+" no longer exists: delete it from knownViolations (ratchet)")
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
