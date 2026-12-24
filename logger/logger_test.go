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
	switch level, ok := strings.CutPrefix(os.Getenv(childEnv), "level="); {
	case os.Getenv(childEnv) == "before-init":
		Info("配置加载中", String("source", "env"))
		Fatal("致命错误", String("reason", "boom"))
		os.Exit(0) // Fatal 没有退出时才会走到这里
	case ok:
		InitLogger(Config{Level: level})
		Debug("调试细节")
		Info("常规消息")
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// runWithLevel 在子进程里按 level 初始化日志，写一条 Debug 与一条 Info，返回标准输出
func runWithLevel(t *testing.T, level string) string {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	cmd.Env = append(os.Environ(), childEnv+"=level="+level)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("子进程失败：%v", err)
	}
	return string(out)
}

// 日志级别由配置决定（LOG_LEVEL）：info 不记 Debug，debug 都记；认不出的写法按 info 处理并警告。
// 原来 server.Start 写死为 debug，未知写法也退回 debug
func TestLogLevelComesFromConfig(t *testing.T) {
	for _, c := range []struct {
		level     string
		wantDebug bool
		wantWarn  bool
	}{
		{"info", false, false},
		{"debug", true, false},
		{"verbose", false, true},
	} {
		out := runWithLevel(t, c.level)
		if !strings.Contains(out, "常规消息") {
			t.Errorf("%s：缺少 Info 日志：\n%s", c.level, out)
		}
		if strings.Contains(out, "调试细节") != c.wantDebug {
			t.Errorf("%s：Debug 日志出现 = %v，want %v：\n%s", c.level, !c.wantDebug, c.wantDebug, out)
		}
		if strings.Contains(out, "日志级别认不出") != c.wantWarn {
			t.Errorf("%s：未知级别的警告出现 = %v，want %v：\n%s", c.level, !c.wantWarn, c.wantWarn, out)
		}
	}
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
