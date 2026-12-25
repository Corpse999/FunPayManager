package plugins

import (
	"fmt"
	"os"
	"os/exec"
	goruntime "runtime"
	"strings"
	"testing"
	"time"
)

// Плагин без прав шлёт огромные тексты исключений: память родителя не растёт, запись в журнале обрезана.
func TestHugeExceptionsDoNotExhaustParent(t *testing.T) {
	e := newEnv(t, 5*time.Second)
	var m goruntime.MemStats
	goruntime.GC()
	goruntime.ReadMemStats(&m)
	base := m.HeapAlloc
	e.install("p", `function f(){ setTimeout(f,0); throw new Error("x".repeat(4000000)); } setTimeout(f,0);`)
	for end := time.Now().Add(4 * time.Second); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		goruntime.ReadMemStats(&m)
		if m.HeapAlloc > base+(100<<20) {
			t.Fatalf("куча родителя выросла на %d МБ", (m.HeapAlloc-base)>>20)
		}
	}
	e.waitLog("p", "xxx")
	for _, l := range e.logs("p") {
		if len(l) > maxLogMsg+50 {
			t.Fatalf("запись журнала %d байт", len(l))
		}
	}
}

// Процессу плагина не доверяем: лимиты действуют в родителе, даже если ребёнок сам ничего не обрезает.
func TestRPCQueueBoundedByBytes(t *testing.T) {
	e := newEnv(t, time.Second)
	p := &proc{m: e.mgr, man: Manifest{ID: "p"}, rpcQ: make(chan func(), 256),
		out: make(chan []byte, 512), done: make(chan struct{})}
	big := []byte(`{"level":"info","msg":"` + strings.Repeat("x", 1<<20) + `"}`)
	for i := 0; i < 50; i++ {
		_ = p.route(msg{M: "log", P: big})
	}
	if n := p.rpcBytes.Load(); n != 0 {
		t.Fatalf("большие записи журнала попали в очередь: %d байт", n)
	}
	for len(p.rpcQ) > 0 {
		<-p.rpcQ
	}
	kv := []byte(`{"key":"k","value":"` + strings.Repeat("x", 1<<20) + `"}`)
	for i := 0; i < 50; i++ {
		_ = p.route(msg{M: "kv.set", P: kv, E: strings.Repeat("e", 1<<20)})
	}
	if n := p.rpcBytes.Load(); n == 0 || n > maxRPCBytes {
		t.Fatalf("в очереди %d байт", n)
	}
	for len(p.rpcQ) > 0 {
		(<-p.rpcQ)()
	}
	if n := p.rpcBytes.Load(); n != 0 {
		t.Fatalf("после обработки числится %d байт", n)
	}
}

func TestHostLimiter(t *testing.T) {
	l, now := newHostLimiter(), time.Now()
	count := func(plugin, acc string, write bool, n int, at time.Time) (ok int) {
		for i := 0; i < n; i++ {
			if y, _ := l.allow(plugin, acc, write, at); y {
				ok++
			}
		}
		return ok
	}
	if n := count("p", "a", true, 100, now); n != 20 {
		t.Fatalf("отправок подряд: %d", n)
	}
	if n := count("p", "a", false, 100, now); n != 30 {
		t.Fatalf("чтений подряд: %d", n)
	}
	if n := count("other", "a", true, 100, now); n != 20 {
		t.Fatalf("другой плагин: %d", n)
	}
	if n := count("p", "a", true, 100, now.Add(10*time.Second)); n != 5 {
		t.Fatalf("за 10 с восстановилось: %d", n)
	}
	// отказы по одному аккаунту не блокируют другой
	if a, b := count("two", "a", true, 1000, now), count("two", "b", true, 100, now); a != 20 || b != 20 {
		t.Fatalf("аккаунты мешают друг другу: %d %d", a, b)
	}
	// выдуманные accountID упираются в общий лимит плагина и не плодят корзины
	ok := 0
	for i := 0; i < 5000; i++ {
		ok += count("evil", fmt.Sprint("acc", i), true, 1, now)
	}
	if ok != 120 || len(l.buckets) > 200 {
		t.Fatalf("прошло %d, корзин %d", ok, len(l.buckets))
	}
}

func TestSendFloodIsLimited(t *testing.T) {
	e := newEnv(t, 5*time.Second)
	e.install("p", `
		function go(){ fpm.chats.send("acc1", 1, "spam").then(go, function(err){ fpm.log.info("отказ: " + err); }); }
		go();`, "actions")
	e.waitLog("p", "отказ: ")
	e.waitLog("p", "превышена частота")
	if n := len(e.host.sentList()); n < 20 || n > 25 {
		t.Fatalf("отправлено %d", n)
	}
	// перезапуск плагина лимит не сбрасывает
	if err := e.mgr.Reload("p"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(500 * time.Millisecond)
	if n := len(e.host.sentList()); n > 26 {
		t.Fatalf("после перезапуска отправлено %d", n)
	}
}

// Повторный ключ "p" не должен оставлять в памяти большой буфер при маленькой длине.
func TestDecodeMsgDropsHiddenBuffer(t *testing.T) {
	m, err := decodeMsg([]byte(`{"m":"log","p":"` + strings.Repeat("x", 1<<20) + `","p":{"msg":"x"}}`))
	if err != nil || string(m.P) != `{"msg":"x"}` || cap(m.P) > 1024 {
		t.Fatalf("len=%d cap=%d %v", len(m.P), cap(m.P), err)
	}
}

// Процесс не читает ответы: очередь к нему ограничена по объёму, после чтения бюджет возвращается.
func TestOutQueueBoundedByBytes(t *testing.T) {
	p := &proc{out: make(chan []byte, 272), done: make(chan struct{})}
	line := make([]byte, 1<<20)
	sent := 0
	for p.enqueue(line) {
		sent++
	}
	if sent != maxOutBytes>>20 {
		t.Fatalf("в очередь попало %d МБ", sent)
	}
	if p.enqueueWait(line, 30*time.Millisecond) || p.outBytes.Load() != maxOutBytes {
		t.Fatalf("бюджет нарушен: %d", p.outBytes.Load())
	}
	go p.writeLoop(nopWriteCloser{})
	defer close(p.done)
	if !p.enqueueWait(line, 5*time.Second) {
		t.Fatal("место не освободилось")
	}
	for end := time.Now().Add(5 * time.Second); p.outBytes.Load() != 0; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("после записи числится %d байт", p.outBytes.Load())
		}
	}
}

type nopWriteCloser struct{}

func (nopWriteCloser) Write(b []byte) (int, error) { return len(b), nil }
func (nopWriteCloser) Close() error                { return nil }

// Процесс, который шлёт запросы и не читает ответы, завершается, даже если ping не помещается в очередь.
func TestDeafChildIsKilled(t *testing.T) {
	e := newEnv(t, time.Second, func(o *Options) {
		o.PingInterval = 100 * time.Millisecond
		o.HostCommand = func(string) *exec.Cmd {
			cmd := exec.Command(os.Args[0], "-evil")
			cmd.Env = append(os.Environ(), "FPM_TEST_EVIL=deaf")
			return cmd
		}
	})
	e.write("ev", manifestJSON("ev", "actions"), "")
	e.mgr.Scan()
	if err := e.mgr.Enable("ev"); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(25 * time.Second); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		if i := e.mgr.List()[0]; !i.Running && strings.Contains(i.Error, "завершился") {
			return
		}
	}
	t.Fatalf("процесс жив: %+v", e.mgr.List())
}

// Процесс молчит и не читает сообщения: очередь к нему полна, ping не помещается, процесс завершается.
func TestMuteChildIsKilledByPing(t *testing.T) {
	e := newEnv(t, time.Second, func(o *Options) {
		o.PingInterval = 2 * time.Second // очередь заполняется раньше первого ping
		o.HostCommand = func(string) *exec.Cmd {
			cmd := exec.Command(os.Args[0], "-evil")
			cmd.Env = append(os.Environ(), "FPM_TEST_EVIL=mute")
			return cmd
		}
	})
	e.write("ev", manifestJSON("ev"), "")
	e.mgr.Scan()
	if err := e.mgr.Enable("ev"); err != nil {
		t.Fatal(err)
	}
	p, err := e.mgr.procOf("ev")
	if err != nil {
		t.Fatal(err)
	}
	line := []byte(strings.Repeat("x", 4095) + "\n")
	for fails := 0; fails < 20; {
		if p.enqueue(line) {
			fails = 0
			continue
		}
		fails++
		time.Sleep(5 * time.Millisecond)
	}
	select {
	case <-p.done:
	case <-time.After(20 * time.Second):
		t.Fatal("процесс жив")
	}
	e.waitLog("ev", "не читает сообщения")
}

// Огромный текст ошибки запуска не раздувает журнал и список плагинов.
func TestHugeLoadErrorIsClipped(t *testing.T) {
	e := newEnv(t, 5*time.Second)
	e.write("p", manifestJSON("p"), `throw new Error("y".repeat(3000000))`)
	e.mgr.Scan()
	if err := e.mgr.Enable("p"); err == nil {
		t.Fatal("ожидалась ошибка запуска")
	}
	if n := len(e.mgr.List()[0].Error); n == 0 || n > maxLogMsg+10 {
		t.Fatalf("Error: %d байт", n)
	}
	e.waitLog("p", "не удалось запустить")
	for _, l := range e.logs("p") {
		if len(l) > maxLogMsg+50 {
			t.Fatalf("запись журнала %d байт", len(l))
		}
	}
}

// uiProc — родительская сторона плагина без процесса: rpcQ разбирает сам тест, как если бы родитель был занят.
type uiProc struct {
	*proc
	e *env
}

func newUIProc(t *testing.T, perms ...string) uiProc {
	e := newEnv(t, time.Second)
	p := &proc{m: e.mgr, man: Manifest{ID: "p", Permissions: perms}, rpcQ: make(chan func(), 256),
		out: make(chan []byte, 16), done: make(chan struct{}), subs: map[string]bool{},
		refreshLast: map[string]time.Time{}, refreshWait: map[string]bool{}, refreshQueued: map[string]bool{}}
	t.Cleanup(func() { close(p.done) })
	return uiProc{p, e}
}

func (p uiProc) call(id int64, method, params string) {
	p.e.t.Helper()
	if err := p.route(msg{ID: id, M: method, P: []byte(params)}); err != nil {
		p.e.t.Fatal(err)
	}
}

// answer ждёт ответ плагину.
func (p uiProc) answer() string {
	p.e.t.Helper()
	select {
	case b := <-p.out:
		return string(b)
	case <-time.After(5 * time.Second):
		p.e.t.Fatal("ответа нет")
		return ""
	}
}

// work выполняет всё, что накопилось в очереди, и считает события панели.
func (p uiProc) work() (notify, refresh int) {
	for len(p.rpcQ) > 0 {
		(<-p.rpcQ)()
		for len(p.e.ui) > 0 {
			if ev := <-p.e.ui; ev.Kind == "notify" {
				notify++
			} else {
				refresh++
			}
		}
	}
	return
}

// Лишние notify, refresh и записи журнала не занимают очередь: иначе они вытесняют из неё подписки и вкладки плагина.
func TestFloodKeepsOtherCalls(t *testing.T) {
	p := newUIProc(t, PermUI, PermEvents)
	p.call(0, "ui.registerTab", `{"id":"t","title":"T"}`)
	for i := 0; i < 1000; i++ {
		p.call(0, "ui.notify", `{"text":"n"}`)
		p.call(0, "ui.refresh", `{"tabId":"t"}`)
		p.call(0, "ui.refresh", `{"tabId":"плохой id"}`)
	}
	p.call(0, "log", `{"level":"info","msg":"flood done"}`)
	for i := 0; i < 1000; i++ {
		p.call(0, "log", `{"level":"info","msg":"x"}`)
	}
	p.call(0, "subscribe", `{"type":"order"}`)
	n, r := p.work()
	if !p.subs["order"] || !p.e.hasLog("p", "flood done") {
		t.Fatalf("вызовы после потока потеряны: подписка %v, записей %d", p.subs["order"], len(p.e.logs("p")))
	}
	if n < 1 || n > 2*maxNotifyPerSec || r != 1 {
		t.Fatalf("notify=%d refresh=%d", n, r)
	}
}

// Пока родитель занят, очередь копит вызовы много секунд. Разом они не уходят: предел действует и при выполнении.
func TestQueuedCallsKeepRateLimit(t *testing.T) {
	p := newUIProc(t, PermUI)
	for sec := 0; sec < 4; sec++ {
		p.logIn, p.notifyIn = secWindow{}, secWindow{} // наступила следующая секунда
		for i := 0; i < maxLogPerSecond; i++ {
			p.call(0, "log", `{"level":"info","msg":"x"}`)
		}
		for i := 0; i < maxNotifyPerSec; i++ {
			p.call(0, "ui.notify", `{"text":"n"}`)
		}
	}
	if len(p.rpcQ) != 4*(maxLogPerSecond+maxNotifyPerSec) {
		t.Fatalf("в очереди %d", len(p.rpcQ))
	}
	n, _ := p.work()
	if logs := len(p.e.logs("p")); n < 1 || n > 2*maxNotifyPerSec || logs < 1 || logs > 2*maxLogPerSecond {
		t.Fatalf("notify=%d записей=%d", n, logs)
	}
}

// Последний refresh не теряется: отметка «уже ждёт» снимается до обработки и после отказа очереди.
func TestRefreshIsNotLost(t *testing.T) {
	p := newUIProc(t, PermUI)
	p.call(0, "ui.registerTab", `{"id":"t","title":"T"}`)
	p.work()
	refresh := func() { p.call(0, "ui.refresh", `{"tabId":"t"}`) }

	for len(p.rpcQ) < cap(p.rpcQ) {
		p.rpcQ <- func() {}
	}
	refresh() // места нет
	if _, r := p.work(); r != 0 {
		t.Fatalf("refresh при полной очереди: %d", r)
	}
	during := -1
	p.m.onUI = func(UIEvent) { // панель уже перечитывает вкладку, а плагин снова изменил данные
		refresh()
		during = len(p.rpcQ)
	}
	refresh()
	if len(p.rpcQ) != 1 {
		t.Fatalf("refresh после отказа очереди: в очереди %d", len(p.rpcQ))
	}
	(<-p.rpcQ)()
	if during != 1 {
		t.Fatalf("refresh во время обработки: в очереди %d", during)
	}
}

// Параметры refresh разбираются ещё до очереди, поэтому длинные отклоняются без разбора.
func TestRefreshLongParams(t *testing.T) {
	p := newUIProc(t, PermUI)
	p.call(1, "ui.refresh", `{"tabId":"t","x":"`+strings.Repeat("x", maxRefreshRequest)+`"}`)
	if len(p.rpcQ) != 0 {
		t.Fatal("длинный refresh попал в очередь")
	}
	if s := p.answer(); !strings.Contains(s, "некорректен") {
		t.Fatalf("ответ %s", s)
	}
	p.call(0, "ui.refresh", `{"tabId":"`+strings.Repeat("t", 64)+`"}`)
	if len(p.rpcQ) != 1 {
		t.Fatal("refresh с самым длинным id отклонён")
	}
}

// Без права ui отказ говорит о праве, а не о частоте.
func TestUIFloodWithoutPermission(t *testing.T) {
	p := newUIProc(t)
	for i := int64(1); i <= 2*maxNotifyPerSec; i++ {
		p.call(i, "ui.notify", `{"text":"n"}`)
		p.work()
		if s := p.answer(); !strings.Contains(s, "нет права ui") {
			t.Fatalf("ответ %d: %s", i, s)
		}
	}
}
