package server

import (
	"fmt"
	"strings"
)

// users 表里由用户填写的列的宽度（db/database.go 的建表语句；VARCHAR 按字符计）。
// 前端输入框的 maxLength 与这里一致（web/ui/src/utils/userFields.ts）
const (
	maxUsernameLength        = 100
	maxEmailLength           = 255
	maxPhoneLength           = 20
	maxNeteaseUsernameLength = 255
	maxNeteaseUIDLength      = 64
)

// paddedField 返回第一个首尾带空白的字段的提示，都不带时返回 ""。用于用户名与邮箱：
// 登录按填的原样找人，用户名能注册成 " victim@example.com" 时按邮箱查不到、落到这个用户名上，
// 受害人在登录框里多打一个空格就可能登进攻击者的账号（与 identityTaken 挡住的是同一类）
func paddedField(fields ...textField) string {
	for _, f := range fields {
		if f.value != strings.TrimSpace(f.value) {
			return fmt.Sprintf("%s must not start or end with spaces", f.name)
		}
	}
	return ""
}
