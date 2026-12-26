package panel

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

// После обрыва панель называет ноде последнее полученное событие, чтобы та дослала пропущенные.
func TestStreamResumesFromLastEvent(t *testing.T) {
	e := newEnv(t)
	n := e.addNode("srv")
	n.setAccounts("a1")
	e.waitOnline(n)
	ids := func(want int) []string {
		t.Helper()
		for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
			n.mu.Lock()
			got := append([]string(nil), n.lastIDs...)
			n.mu.Unlock()
			if len(got) >= want {
				return got
			}
		}
		t.Fatal("поток не открыт заново")
		return nil
	}
	if got := ids(1); got[0] != "" {
		t.Fatalf("первое подключение: %q", got)
	}
	for i, c := range []struct{ frames, want string }{
		{"id: abc-1\n\n", "abc-1"}, // позиция без события
		{"id: abc-2\nevent: plugin:ui\ndata: {\"plugin_id\":\"p\",\"kind\":\"notify\",\"text\":\"x\"}\n\n", "abc-2"},
		{"event: plugin:ui\ndata: {}\n\n", "abc-2"},                                              // событие без номера
		{"id: плохой\n\nid: a b\n\nid: " + strings.Repeat("x", 65) + "\n\nid: abc-3\n", "abc-2"}, // негодные номера и незаконченный кадр
	} {
		n.events <- []byte(c.frames)
		for len(n.events) > 0 {
			time.Sleep(5 * time.Millisecond)
		}
		time.Sleep(100 * time.Millisecond)
		n.srv.CloseClientConnections()
		if got := ids(i + 2); got[i+1] != c.want {
			t.Fatalf("шаг %d: Last-Event-ID %q, нужно %q", i, got[i+1], c.want)
		}
	}
}

// У сервера сменили адрес, пока он был недоступен: номер последнего события не теряется.
func TestStreamResumesAfterAddressChange(t *testing.T) {
	e := newEnv(t)
	n := e.addNode("srv")
	n.setAccounts("a1")
	e.waitOnline(n)
	n.events <- []byte("id: abc-7\n\n")
	c := e.p.current().conn(n.id)
	for end := time.Now().Add(5 * time.Second); c.lastEventID() != "abc-7" && time.Now().Before(end); {
		time.Sleep(5 * time.Millisecond)
	}
	from := len(e.ev.snapshot())
	if _, err := e.p.UpdateServer(n.id, "srv", "localhost:"+addressPort(n.addr)); err != nil {
		t.Fatal(err)
	}
	e.ev.waitAfter(t, from, "сервер по новому адресу", isServerStatus(n.id, StateOnline))
	n.mu.Lock()
	defer n.mu.Unlock()
	if got := n.lastIDs[len(n.lastIDs)-1]; got != "abc-7" {
		t.Fatalf("Last-Event-ID %q", got)
	}
}

// События, о которых надо оповестить, не отбрасываются сверх лимита: чтение потока ждёт.
func TestStreamKeepsNumberedEvents(t *testing.T) {
	e := newEnv(t)
	n := e.addNode("srv")
	n.setAccounts("a1")
	e.waitOnline(n)
	const total = 150
	var b strings.Builder
	for i := 1; i <= total; i++ {
		fmt.Fprintf(&b, "id: abc-%d\nevent: fp:event\ndata: {\"account_id\":\"a1\",\"type\":\"new_message\",\"chat_id\":%d}\n\n", i, i)
	}
	n.events <- []byte(b.String())
	got := func() int { return e.ev.count(func(x emitted) bool { return x.name == "fp:event" }) }
	for end := time.Now().Add(10 * time.Second); got() < total && time.Now().Before(end); {
		time.Sleep(10 * time.Millisecond)
	}
	if got() != total {
		t.Fatalf("принято %d из %d", got(), total)
	}
}

// Связь оборвалась, пока событие ждало места в лимите: его номер не считается полученным.
func TestStreamInterruptedWhileWaiting(t *testing.T) {
	e := newEnv(t)
	n := e.addNode("srv")
	n.setAccounts("a1")
	e.waitOnline(n)
	c := e.p.current().conn(n.id)
	c.rlMu.Lock()
	c.rlTokens, c.rlLast = -1000, time.Now()
	c.rlMu.Unlock()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	frame := "id: abc-1\nevent: fp:event\ndata: {\"account_id\":\"a1\",\"type\":\"new_message\"}\n\n"
	if err := c.readEvents(ctx, strings.NewReader(frame), func() {}); err == nil {
		t.Fatal("чтение не прервано")
	}
	if got := c.lastEventID(); got != "" {
		t.Fatalf("потерянное событие считается полученным: %q", got)
	}
}

// Адрес сменили, пока прежнее подключение ещё показывает событие: нода не должна прислать его второй раз.
func TestStreamAddressChangeDuringEvent(t *testing.T) {
	busy, release := make(chan struct{}, 1), make(chan struct{})
	e := newEnvWith(t, func(c *Config) {
		c.Notify = func(Notification) {
			busy <- struct{}{}
			<-release
		}
	})
	n := e.addNode("srv")
	n.setAccounts("a1")
	e.waitOnline(n)
	n.events <- []byte("id: abc-7\nevent: fp:event\ndata: {\"account_id\":\"a1\",\"type\":\"new_message\",\"chat_id\":1,\"message\":{\"text\":\"x\"}}\n\n")
	select {
	case <-busy:
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("оповещения нет")
	}
	from, changed := len(e.ev.snapshot()), make(chan error, 1)
	go func() {
		_, err := e.p.UpdateServer(n.id, "srv", "localhost:"+addressPort(n.addr))
		changed <- err
	}()
	time.Sleep(300 * time.Millisecond) // новому подключению хватило бы времени открыть поток
	close(release)
	if err := <-changed; err != nil {
		t.Fatal(err)
	}
	e.ev.waitAfter(t, from, "сервер по новому адресу", isServerStatus(n.id, StateOnline))
	n.mu.Lock()
	defer n.mu.Unlock()
	if got := n.lastIDs[len(n.lastIDs)-1]; got != "abc-7" {
		t.Fatalf("Last-Event-ID %q", got)
	}
}
