// Package testmysql 管测试用的 MySQL 数据库（ADR 0001）。只供测试使用。
//
// Use 用 TEST_MYSQL_DSN（CI 的服务容器）指向的 MySQL；没有设置时按 testenv.SkipUnlessCI 处理。
// 本机不自己起 mysqld：与 redis-server 不同，它启动要初始化数据目录，十几秒起步。
package testmysql

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"os"
	"testing"

	"Bt1QFM/db"
	"Bt1QFM/internal/testenv"

	"github.com/go-sql-driver/mysql"
)

// Use 为这个测试新建一个空库，用 db.InitDB 建表（与服务启动时同一份建表语句），
// 测试期间让 db.DB 指向它并返回它；结束后删库、恢复 db.DB 原值。
// TEST_MYSQL_DSN 是不带库名的 DSN，如 root:test@tcp(127.0.0.1:3306)/；账号要能建库、删库。
func Use(t *testing.T) *sql.DB {
	t.Helper()
	dsn := os.Getenv("TEST_MYSQL_DSN")
	if dsn == "" {
		testenv.SkipUnlessCI(t, "需要真实 MySQL：未设置 TEST_MYSQL_DSN")
	}
	cfg, err := mysql.ParseDSN(dsn)
	if err != nil {
		t.Fatalf("TEST_MYSQL_DSN 无法解析: %v", err)
	}
	server, err := sql.Open("mysql", cfg.FormatDSN())
	if err != nil {
		t.Fatalf("连接 MySQL 失败: %v", err)
	}
	t.Cleanup(func() { server.Close() })

	name := "bt1qfm_test_" + randomSuffix(t)
	if _, err := server.Exec("CREATE DATABASE " + name + " CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci"); err != nil {
		t.Fatalf("建测试库失败: %v", err)
	}
	t.Cleanup(func() {
		if _, err := server.Exec("DROP DATABASE " + name); err != nil {
			t.Errorf("删测试库 %s 失败: %v", name, err)
		}
	})

	// 与 db.ConnectDB 一样带 parseTime，时间列才能扫进 time.Time
	cfg.DBName, cfg.ParseTime = name, true
	conn, err := sql.Open("mysql", cfg.FormatDSN())
	if err != nil {
		t.Fatalf("连接测试库失败: %v", err)
	}
	prev := db.DB
	db.DB = conn
	t.Cleanup(func() {
		conn.Close()
		db.DB = prev
	})
	if err := db.InitDB(); err != nil {
		t.Fatalf("建表失败: %v", err)
	}
	return conn
}

// randomSuffix 让并行的测试（同一 CI 里不同包）各用各的库
func randomSuffix(t *testing.T) string {
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		t.Fatalf("生成库名失败: %v", err)
	}
	return hex.EncodeToString(b)
}
