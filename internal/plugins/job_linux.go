//go:build linux

package plugins

import (
	"bytes"
	"os"
	"os/exec"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// memPollInterval — период проверки потребления памяти процесса плагина.
const memPollInterval = 500 * time.Millisecond

// limiter на Linux — сторожевая горутина: раз в memPollInterval читает VmRSS из /proc/<pid>/status
// и убивает процесс (SIGKILL) при превышении лимита. Это не жёсткий лимит ядра (cgroup), поэтому
// между проверками процесс может кратковременно превысить лимит; жёсткую границу даёт
// ограничение памяти контейнера.
type limiter struct {
	limit    uint64
	stop     chan struct{}
	stopOnce sync.Once
	over     atomic.Bool
}

// applyHostAttrs: процесс плагина умирает вместе с родителем (нодой), даже если та убита SIGKILL.
// Pdeathsig срабатывает при завершении потока-родителя; Go не завершает рабочие потоки,
// пока горутина не вызвала LockOSThread и не вышла, поэтому на практике это совпадает с завершением процесса.
func applyHostAttrs(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
}

func newLimiter(memLimit uint64) (*limiter, error) {
	return &limiter{limit: memLimit, stop: make(chan struct{})}, nil
}

// assign запускает наблюдение за процессом pid.
func (l *limiter) assign(pid int) error {
	if l.limit == 0 {
		return nil
	}
	start, _ := procStartTime(pid)
	go l.watch(pid, start)
	return nil
}

func (l *limiter) watch(pid int, start string) {
	t := time.NewTicker(memPollInterval)
	defer t.Stop()
	for {
		select {
		case <-l.stop:
			return
		case <-t.C:
		}
		// pid мог быть освобождён и выдан другому процессу: сверяем время старта
		if cur, err := procStartTime(pid); err != nil || cur != start {
			return
		}
		rss, err := vmRSS(pid)
		if err != nil {
			return // процесс завершился
		}
		if rss > l.limit {
			l.over.Store(true)
			_ = syscall.Kill(pid, syscall.SIGKILL)
			return
		}
	}
}

// exceeded: процесс убит сторожем за превышение лимита памяти.
func (l *limiter) exceeded() bool { return l != nil && l.over.Load() }

func (l *limiter) close() {
	if l != nil {
		l.stopOnce.Do(func() { close(l.stop) })
	}
}

// vmRSS возвращает резидентную память процесса в байтах из /proc/<pid>/status.
func vmRSS(pid int) (uint64, error) {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/status")
	if err != nil {
		return 0, err
	}
	for _, line := range bytes.Split(b, []byte{'\n'}) {
		if !bytes.HasPrefix(line, []byte("VmRSS:")) {
			continue
		}
		f := bytes.Fields(line[len("VmRSS:"):])
		if len(f) == 0 {
			break
		}
		kb, err := strconv.ParseUint(string(f[0]), 10, 64)
		if err != nil {
			return 0, err
		}
		return kb * 1024, nil
	}
	return 0, nil // у зомби/ядерных потоков VmRSS нет
}

// procStartTime — поле starttime из /proc/<pid>/stat (идентифицирует процесс при повторном использовании pid).
func procStartTime(pid int) (string, error) {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return "", err
	}
	i := bytes.LastIndexByte(b, ')')
	if i < 0 {
		return "", syscall.EINVAL
	}
	f := bytes.Fields(b[i+1:])
	if len(f) < 20 { // поля после comm начинаются с 3-го; starttime — 22-е
		return "", syscall.EINVAL
	}
	return string(f[19]), nil
}

// isOOMExit: на Linux нехватку памяти определяет сторож (limiter.exceeded) и текст stderr рантайма Go.
func isOOMExit(code int) bool { return false }

func processAlive(pid int) bool {
	p, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	return p.Signal(syscall.Signal(0)) == nil
}

// info нужен тестам, общим с Windows (там возвращает параметры Job Object); на Linux лимитов ядра нет.
func (l *limiter) info() (activeLimit uint32, memLimit uint64, killOnClose bool, err error) {
	return 0, l.limit, false, nil
}
