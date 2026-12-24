package plugins

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

// slowHost доделывает отправку (запись в журнал) уже после отмены запроса.
type slowHost struct {
	fakeHost
	started, finished atomic.Bool
}

func (h *slowHost) SendMessage(ctx context.Context, _ string, _ int64, _ string) error {
	h.started.Store(true)
	<-ctx.Done()
	time.Sleep(300 * time.Millisecond)
	h.finished.Store(true)
	return ctx.Err()
}

// Close возвращается, только когда начатые действия плагина закончены: сразу после него приложение закрывает базу,
// и запись о действии пропала бы.
func TestCloseWaitsForStartedActions(t *testing.T) {
	h := &slowHost{}
	e := newEnv(t, 5*time.Second, func(o *Options) { o.Host = h })
	e.install("sender", `setTimeout(function(){ fpm.chats.send("acc1", 1, "x").catch(function(){}) }, 1)`, "actions")
	for end := time.Now().Add(5 * time.Second); !h.started.Load(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("отправка не началась")
		}
	}
	e.mgr.Close()
	if !h.finished.Load() {
		t.Fatal("Close не дождался начатой отправки")
	}
}
