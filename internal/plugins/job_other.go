//go:build !windows && !linux

package plugins

import (
	"os"
	"os/exec"
	"syscall"
)

func (l *limiter) exceeded() bool { return false }

// На остальных ОС лимитов ресурсов нет (заглушка, чтобы код собирался).
type limiter struct{}

func applyHostAttrs(cmd *exec.Cmd)        {}
func newLimiter(uint64) (*limiter, error) { return &limiter{}, nil }
func (l *limiter) assign(pid int) error   { return nil }
func (l *limiter) close()                 {}
func isOOMExit(code int) bool             { return false }
func processAlive(pid int) bool {
	p, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	return p.Signal(syscall.Signal(0)) == nil
}

// info нужен тестам, общим с Windows; здесь лимитов нет.
func (l *limiter) info() (activeLimit uint32, memLimit uint64, killOnClose bool, err error) {
	return 0, 0, false, nil
}
