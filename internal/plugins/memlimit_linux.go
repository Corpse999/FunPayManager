//go:build linux

package plugins

import "syscall"

// hardMemoryLimit ограничивает приватную записываемую память процесса через RLIMIT_DATA
// (учитываются куча, mmap-области рантайма Go и стеки, но не зарезервированное PROT_NONE адресное
// пространство — в отличие от RLIMIT_AS, который ломает рантайм Go). Запас большой: основную проверку делает самопроверка хоста (memlimit.go), это — запасной предел.
// При исчерпании mmap возвращает ENOMEM, рантайм печатает «fatal error: runtime: out of memory»,
// и родитель (proc.stderrLoop) распознаёт это как превышение памяти. Ошибка Setrlimit не фатальна:
// остаётся сторож родителя.
func hardMemoryLimit(limit uint64) {
	lim := limit + 256<<20
	var cur syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_DATA, &cur); err == nil && cur.Cur != ^uint64(0) && cur.Cur < lim {
		return // уже строже
	}
	_ = syscall.Setrlimit(syscall.RLIMIT_DATA, &syscall.Rlimit{Cur: lim, Max: lim})
}
