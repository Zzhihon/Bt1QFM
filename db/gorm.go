package db

import (
	"fmt"
	"time"

	"Bt1QFM/config"
	"Bt1QFM/logger"
	"Bt1QFM/model"

	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

// GormDB 是 GORM 数据库连接实例
// 与现有的 DB (*sql.DB) 并存，用于新模块的开发
var GormDB *gorm.DB

// ConnectGormDB 建立 GORM 数据库连接
// 此函数独立于 ConnectDB，确保向后兼容
func ConnectGormDB(cfg *config.Config) error {
	dsn := fmt.Sprintf("%s:%s@tcp(%s:%s)/%s?charset=utf8mb4&parseTime=True&loc=Local",
		cfg.DBUser, cfg.DBPassword, cfg.DBHost, cfg.DBPort, cfg.DBName)
	return OpenGormDB(mysql.Open(dsn))
}

// OpenGormDB 让 GormDB 经 dialector 连上数据库：服务按配置拼 DSN（ConnectGormDB），
// internal/testmysql 复用测试库已有的连接（mysql.New(mysql.Config{Conn: …})）
func OpenGormDB(dialector gorm.Dialector) error {
	var err error
	GormDB, err = gorm.Open(dialector, &gorm.Config{
		// Warn：只记录错误与慢查询。Info 会把每条 SQL 连同参数值（密码哈希、邮箱、聊天内容）打进日志
		Logger: gormlogger.Default.LogMode(gormlogger.Warn),
		// 禁用外键约束
		DisableForeignKeyConstraintWhenMigrating: true,
	})
	if err != nil {
		return fmt.Errorf("failed to connect database with GORM: %w", err)
	}

	// 获取底层的 sql.DB 并配置连接池
	sqlDB, err := GormDB.DB()
	if err != nil {
		return fmt.Errorf("failed to get underlying sql.DB: %w", err)
	}

	// 设置连接池参数
	sqlDB.SetMaxIdleConns(10)
	sqlDB.SetMaxOpenConns(100)
	sqlDB.SetConnMaxLifetime(time.Hour)

	logger.Info("已连接数据库（GORM）")
	return nil
}

// CloseGormDB 关闭 GORM 数据库连接
func CloseGormDB() error {
	if GormDB == nil {
		return nil
	}

	sqlDB, err := GormDB.DB()
	if err != nil {
		return err
	}

	return sqlDB.Close()
}

// MigrateRoomTables 按房间模块的模型建表或补列（GORM AutoMigrate）：服务启动与 internal/testmysql 共用这一份模型列表
func MigrateRoomTables() error {
	if GormDB == nil {
		return fmt.Errorf("GORM database not initialized")
	}

	err := GormDB.AutoMigrate(&model.Room{}, &model.RoomMember{}, &model.RoomMessage{})
	if err != nil {
		return fmt.Errorf("failed to auto migrate models: %w", err)
	}

	logger.Info("GORM 模型迁移完成")
	return nil
}
