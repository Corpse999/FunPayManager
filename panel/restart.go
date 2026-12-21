package main

import (
	"os"
	"strconv"
	"strings"
	"time"
)

// waitPidFlag передаётся новой копии после обновления: PID копии, которая её запустила и сейчас завершается.
const waitPidFlag = "--fpm-wait-pid="

// waitPreviousInstance ждёт (не дольше 60 с) завершения процесса из waitPidFlag. Пока он жив, он держит
// блокировку единственного экземпляра, и новая копия просто показала бы его окно и вышла.
func waitPreviousInstance(args []string) {
	for _, a := range args {
		s, ok := strings.CutPrefix(a, waitPidFlag)
		if !ok {
			continue
		}
		pid, err := strconv.Atoi(s)
		if err != nil || pid <= 0 || pid == os.Getpid() {
			return
		}
		p, err := os.FindProcess(pid) // в Windows открывает дескриптор процесса; ошибка — процесса уже нет
		if err != nil {
			return
		}
		done := make(chan struct{})
		go func() {
			_, _ = p.Wait()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(60 * time.Second):
		}
		return
	}
}
