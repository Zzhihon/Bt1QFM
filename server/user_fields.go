package server

import (
	"fmt"
	"unicode/utf8"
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

// userField 是请求里要写进 users 表的一个字段
type userField struct {
	name  string // 请求体里的 JSON 键，原样写进提示
	value string
	max   int
}

// tooLongField 返回第一个超出列宽的字段的提示，都不超时返回 ""。
// 原来超长的值直接交给 MySQL：严格模式下报 Error 1406，注册、改资料回 500；非严格模式下截断后保存
func tooLongField(fields ...userField) string {
	for _, f := range fields {
		if utf8.RuneCountInString(f.value) > f.max {
			return fmt.Sprintf("%s is too long (at most %d characters)", f.name, f.max)
		}
	}
	return ""
}
