//go:build linux

package plugins

import (
	"os"
	"os/exec"
	"testing"
	"time"
)

func TestLimiterKillsOverLimit(t *testing.T) {
	cmd := exec.Command("sleep", "60")
	applyHostAttrs(cmd)
	if err := cmd.Start(); err != nil {
		t.Skip("sleep недоступен: ", err)
	}
	lim, _ := newLimiter(1) // заведомо меньше RSS любого процесса
	if err := lim.assign(cmd.Process.Pid); err != nil {
		t.Fatal(err)
	}
	defer lim.close()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatal("процесс не убит при превышении лимита")
	}
	if !lim.exceeded() {
		t.Fatal("причина должна быть «превышен лимит»")
	}
}

func TestLimiterLeavesProcessUnderLimit(t *testing.T) {
	cmd := exec.Command("sleep", "60")
	if err := cmd.Start(); err != nil {
		t.Skip("sleep недоступен: ", err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	lim, _ := newLimiter(1 << 30)
	_ = lim.assign(cmd.Process.Pid)
	defer lim.close()
	time.Sleep(2 * memPollInterval)
	if !processAlive(cmd.Process.Pid) || lim.exceeded() {
		t.Fatal("процесс не должен быть убит")
	}
}

func TestVmRSSSelf(t *testing.T) {
	rss, err := vmRSS(os.Getpid())
	if err != nil || rss == 0 {
		t.Fatalf("rss=%d err=%v", rss, err)
	}
}
