package logger

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// 在子进程里运行：InitLogger 之前的日志与 Fatal 只能在新进程里观察（Fatal 会退出进程，stderr 在包初始化时绑定）。
const childEnv = "LOGGER_TEST_CHILD"

func TestMain(m *testing.M) {
	if os.Getenv(childEnv) == "before-init" {
		Info("配置加载中", String("source", "env"))
		Fatal("致命错误", String("reason", "boom"))
		os.Exit(0) // Fatal 没有退出时才会走到这里
	}
	os.Exit(m.Run())
}

func TestLoggingBeforeInitIsVisibleAndFatalExits(t *testing.T) {
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	cmd.Env = append(os.Environ(), childEnv+"=before-init")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr

	err := cmd.Run()

	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() == 0 {
		t.Fatalf("InitLogger 之前调用 Fatal 应以非零退出码结束进程，实际 err=%v", err)
	}
	for _, want := range []string{"配置加载中", "source", "致命错误", "boom"} {
		if !strings.Contains(stderr.String(), want) {
			t.Errorf("stderr 缺少 %q：\n%s", want, stderr.String())
		}
	}
}
