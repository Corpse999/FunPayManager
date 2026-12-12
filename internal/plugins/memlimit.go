package plugins

import (
	"fmt"
	"os"
	"runtime/debug"
	"runtime/metrics"
	"time"
)

// memSelfPoll — период самопроверки памяти в процессе-хосте. Намного чаще сторожа родителя (500 мс):
// выделение «быстрее опроса» (s += s, огромные массивы) пресекается до того, как процесс съест хост.
const memSelfPoll = 20 * time.Millisecond

// memOOMMarker попадает в stderr перед выходом; родитель (proc.stderrLoop) по «out of memory»
// определяет причину завершения как превышение лимита памяти.
const memOOMMarker = "plugin: out of memory: превышен лимит памяти процесса плагина"

// limitOwnMemory вызывается в процессе-хосте плагина при init, до выполнения кода плагина:
//  1. мягкий лимит рантайма Go (GC работает агрессивнее у границы);
//  2. самопроверка: горутина каждые memSelfPoll сверяет используемую рантаймом память с лимитом
//     и завершает процесс с понятной причиной;
//  3. жёсткий запасной предел ОС (hardMemoryLimit) с запасом поверх лимита: при его срабатывании
//     рантайм Go падает, причина в этом случае — просто крах процесса.
func limitOwnMemory(limit int64) {
	if limit <= 0 {
		return
	}
	debug.SetMemoryLimit(limit / 10 * 8)
	hardMemoryLimit(uint64(limit))
	go selfWatchMemory(uint64(limit))
}

func selfWatchMemory(limit uint64) {
	samples := []metrics.Sample{{Name: "/memory/classes/total:bytes"}, {Name: "/memory/classes/heap/released:bytes"}}
	t := time.NewTicker(memSelfPoll)
	defer t.Stop()
	for range t.C {
		metrics.Read(samples)
		if samples[0].Value.Kind() != metrics.KindUint64 || samples[1].Value.Kind() != metrics.KindUint64 {
			return
		}
		total, released := samples[0].Value.Uint64(), samples[1].Value.Uint64()
		if total > released && total-released > limit {
			fmt.Fprintln(os.Stderr, memOOMMarker)
			os.Exit(137)
		}
	}
}
