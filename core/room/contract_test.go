package room

import (
	"fmt"
	"os"
	"regexp"
	"testing"
)

// 前端按关闭码判断“房间已解散、不再重连”，两边的值必须一致：前端的常量写在 RoomContext 里
func TestFrontendKnowsRoomClosedCloseCode(t *testing.T) {
	src, err := os.ReadFile("../../web/ui/src/contexts/RoomContext.tsx")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`const ROOM_CLOSED_CLOSE_CODE = (\d+);`).FindSubmatch(src)
	if m == nil {
		t.Fatal("RoomContext.tsx 里找不到 ROOM_CLOSED_CLOSE_CODE")
	}
	if got, want := string(m[1]), fmt.Sprint(CloseRoomClosed); got != want {
		t.Fatalf("前端的 ROOM_CLOSED_CLOSE_CODE 是 %s，后端的 CloseRoomClosed 是 %s", got, want)
	}
}
