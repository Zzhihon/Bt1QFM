package repository

import (
	"database/sql"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/go-sql-driver/mysql"

	"Bt1QFM/internal/testmysql"
)

// 这些表的建表语句不在仓库里，生产库是手工建的（T-DB-04）。用到它们的语句在新库上
// 应当报 Error 1146；补上建表语句以后这里会失败，提醒把表从名单里删掉
var tablesWithoutDDL = []string{"announcements", "user_announcement_reads", "chat_sessions", "chat_messages"}

// sqlStatement 是仓库源码里的一条 SQL：值由字符串常量（可以拼接包级常量）求出
type sqlStatement struct {
	pos string
	sql string
}

var (
	looksLikeSQL  = regexp.MustCompile(`(?is)^\s*(SELECT\s|INSERT\s+INTO\s|UPDATE\s+\w+\s+SET\s|DELETE\s+FROM\s|REPLACE\s+INTO\s)`)
	tableRefRegex = regexp.MustCompile(`(?i)\b(?:FROM|JOIN|INTO|UPDATE)\s+(\w+)`)
	insertColumns = regexp.MustCompile(`(?is)^\s*(?:INSERT|REPLACE)\s+INTO\s+(\w+)\s*\(([^)]*)\)`)
)

// repositoryQueries 从本包的非测试源码里找出所有 SQL 语句。只认常量表达式：
// 字符串字面量、包级字符串常量与它们的 + 拼接。SQL 片段与非常量拼在一起时记为错误，
// 因为那样的语句检查不到
func repositoryQueries(t *testing.T) []sqlStatement {
	t.Helper()
	fset := token.NewFileSet()
	var files []*ast.File
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, e.Name(), nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, f)
	}

	consts := map[string]ast.Expr{}
	for _, f := range files {
		for _, decl := range f.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || gen.Tok != token.CONST {
				continue
			}
			for _, spec := range gen.Specs {
				vs := spec.(*ast.ValueSpec)
				for i, name := range vs.Names {
					if i < len(vs.Values) {
						consts[name.Name] = vs.Values[i]
					}
				}
			}
		}
	}

	var eval func(ast.Expr) (string, bool)
	eval = func(e ast.Expr) (string, bool) {
		switch e := e.(type) {
		case *ast.BasicLit:
			if e.Kind != token.STRING {
				return "", false
			}
			s, err := strconv.Unquote(e.Value)
			return s, err == nil
		case *ast.Ident:
			if v, ok := consts[e.Name]; ok {
				return eval(v)
			}
		case *ast.ParenExpr:
			return eval(e.X)
		case *ast.BinaryExpr:
			if e.Op != token.ADD {
				return "", false
			}
			x, okX := eval(e.X)
			y, okY := eval(e.Y)
			return x + y, okX && okY
		}
		return "", false
	}

	var found []sqlStatement
	for _, f := range files {
		ast.Inspect(f, func(n ast.Node) bool {
			e, ok := n.(ast.Expr)
			if !ok {
				return true
			}
			if s, ok := eval(e); ok {
				if looksLikeSQL.MatchString(s) {
					found = append(found, sqlStatement{pos: fset.Position(e.Pos()).String(), sql: s})
				}
				return false
			}
			if bin, ok := e.(*ast.BinaryExpr); ok && bin.Op == token.ADD {
				for _, side := range []ast.Expr{bin.X, bin.Y} {
					if s, ok := eval(side); ok && looksLikeSQL.MatchString(s) {
						t.Errorf("%s：SQL 与非常量拼接，检查不到这条语句；改成常量，或在这里说明怎样检查它", fset.Position(bin.Pos()))
					}
				}
			}
			return true
		})
	}
	return found
}

// 仓库的 SQL 都是常量表达式，抽取得到；数量下限防止抽取逻辑失效后测试空转
func TestRepositoryQueriesAreConstant(t *testing.T) {
	got := len(repositoryQueries(t))
	if got < 40 {
		t.Fatalf("只找到 %d 条 SQL，抽取逻辑可能失效", got)
	}
	t.Logf("找到 %d 条 SQL", got)
}

// 仓库里的每条 SQL 都能用在按 db.InitDB 新建的库上，新库上的这类错误以前要等到请求时才暴露：
//   - 每条语句都能 PREPARE。MySQL 在 PREPARE 时就解析表名与列名，表或列不存在报 Error 1146 / 1054
//     （users 缺 netease_username 与 netease_uid，批次 112）；
//   - 每条 INSERT 都写到了表里 NOT NULL、没有默认值的列。漏掉的列 PREPARE 不报错，执行时才报 Error 1364
//     （tracks.file_path，批次 105）
func TestRepositoryQueriesPrepareOnFreshSchema(t *testing.T) {
	queries := repositoryQueries(t)
	conn := testmysql.Use(t)
	for _, q := range queries {
		var pending []string
		for _, m := range tableRefRegex.FindAllStringSubmatch(q.sql, -1) {
			if slices.Contains(tablesWithoutDDL, m[1]) {
				pending = append(pending, m[1])
			}
		}
		stmt, err := conn.Prepare(q.sql)
		if err == nil {
			stmt.Close()
		}
		var myErr *mysql.MySQLError
		switch {
		case len(pending) > 0 && err == nil:
			t.Errorf("%s：%v 已能在新库上使用，把它们从 tablesWithoutDDL 删掉", q.pos, pending)
		case len(pending) > 0 && !(errors.As(err, &myErr) && myErr.Number == 1146):
			t.Errorf("%s：用到没有建表语句的 %v，应报 Error 1146，实际 %v\n%s", q.pos, pending, err, q.sql)
		case len(pending) == 0 && err != nil:
			t.Errorf("%s：新库上 PREPARE 失败：%v\n%s", q.pos, err, q.sql)
		}
		if missing := requiredColumnsMissing(t, conn, q.sql); len(missing) > 0 {
			t.Errorf("%s：INSERT 没写 NOT NULL 且没有默认值的列 %v，新库上执行报 Error 1364\n%s", q.pos, missing, q.sql)
		}
	}
}

// requiredColumnsMissing 返回 INSERT 的列清单里漏掉的必填列：NOT NULL、没有默认值、不是自增或生成列
func requiredColumnsMissing(t *testing.T, conn *sql.DB, query string) []string {
	t.Helper()
	m := insertColumns.FindStringSubmatch(query)
	if m == nil {
		return nil
	}
	written := map[string]bool{}
	for _, col := range strings.Split(m[2], ",") {
		written[strings.Trim(strings.TrimSpace(col), "`")] = true
	}
	rows, err := conn.Query(`SELECT COLUMN_NAME FROM information_schema.COLUMNS
		WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = ? AND IS_NULLABLE = 'NO' AND COLUMN_DEFAULT IS NULL
		AND EXTRA NOT LIKE '%auto_increment%' AND EXTRA NOT LIKE '%GENERATED%'`, m[1])
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var missing []string
	for rows.Next() {
		var col string
		if err := rows.Scan(&col); err != nil {
			t.Fatal(err)
		}
		if !written[col] {
			missing = append(missing, col)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return missing
}
