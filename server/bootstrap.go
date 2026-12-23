package server

import (
	"database/sql"
	"errors"
	"fmt"

	"Bt1QFM/config"
	"Bt1QFM/core/auth"
	"Bt1QFM/logger"
	"Bt1QFM/model"
	"Bt1QFM/repository"
)

// bootstrapAdmin 在配置了 BOOTSTRAP_ADMIN_* 时创建初始账号；用户名已存在则什么都不做。
//
// 取代了原先写死在 db 包里的种子用户（含明文密码与手机号）。
func bootstrapAdmin(cfg *config.Config, users repository.UserRepository) error {
	username, email, password := cfg.BootstrapAdminUsername, cfg.BootstrapAdminEmail, cfg.BootstrapAdminPassword
	if username == "" || email == "" || password == "" {
		return nil
	}

	existing, err := users.GetUserByUsername(username)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("查询初始账号失败: %w", err)
	}
	if existing != nil {
		return nil
	}

	hash, err := auth.HashPassword(password)
	if err != nil {
		return err
	}
	id, err := users.CreateUser(&model.User{Username: username, Email: email, PasswordHash: hash})
	if err != nil {
		return fmt.Errorf("创建初始账号失败: %w", err)
	}
	logger.Info("已创建初始账号", logger.String("username", username), logger.Int64("userId", id))
	return nil
}
