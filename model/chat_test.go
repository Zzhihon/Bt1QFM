package model

import (
	"os"
	"regexp"
	"strconv"
	"testing"
)

// 前端输入框的字符上限与服务端按它定的 WebSocket 读上限是一个约定，两边要一致：
// 前端放宽了而服务端没跟上，长消息会让连接以 1009 断开、消息悄悄丢掉
func TestChatMessageMaxLengthMatchesFrontend(t *testing.T) {
	src, err := os.ReadFile("../web/ui/src/utils/socket.ts")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`export const MAX_CHAT_MESSAGE_LENGTH = (\d+);`).FindSubmatch(src)
	if m == nil {
		t.Fatal("web/ui/src/utils/socket.ts 里找不到 MAX_CHAT_MESSAGE_LENGTH")
	}
	if frontend, _ := strconv.Atoi(string(m[1])); frontend != ChatMessageMaxLength {
		t.Fatalf("前端 MAX_CHAT_MESSAGE_LENGTH = %d，服务端 ChatMessageMaxLength = %d", frontend, ChatMessageMaxLength)
	}
}
