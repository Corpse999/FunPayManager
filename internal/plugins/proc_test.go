package plugins

import (
	"bufio"
	"encoding/json"
	"os"
	"os/exec"
	goruntime "runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// evilChild — поддельный «процесс плагина» для проверки реакции родителя на нарушения протокола.
func evilChild(mode string) {
	br := bufio.NewReaderSize(os.Stdin, 1<<20)
	line, _ := br.ReadBytes('\n')
	var init msg
	_ = json.Unmarshal(line, &init)
	out := os.Stdout
	switch mode {
	case "garbage":
		out.WriteString("this is not json\n")
	case "longline":
		chunk := []byte(strings.Repeat("x", 1<<20))
		for i := 0; i < 6; i++ {
			out.Write(chunk)
		}
		out.WriteString("\n")
	case "unknown":
		b, _ := encodeMsg(msg{Re: init.ID})
		out.Write(b)
		b, _ = encodeMsg(msg{M: "os.exec", P: json.RawMessage(`{}`)})
		out.Write(b)
	case "deaf":
		b, _ := encodeMsg(msg{Re: init.ID})
		out.Write(b)
		b, _ = encodeMsg(msg{ID: 1, M: "accounts.list"})
		for {
			if _, err := out.Write(b); err != nil {
				return
			}
		}
	case "mute": // запустился и больше ничего не читает и не пишет
		b, _ := encodeMsg(msg{Re: init.ID})
		out.Write(b)
	case "norights":
		b, _ := encodeMsg(msg{Re: init.ID})
		out.Write(b)
		for i, m := range []string{"kv.set", "chats.send", "accounts.list", "ui.notify"} {
			b, _ = encodeMsg(msg{ID: int64(i + 1), M: m, P: json.RawMessage(`{"key":"k","value":"v","accountId":"a","chatId":1,"text":"x"}`)})
			out.Write(b)
			resp, _ := br.ReadBytes('\n')
			var r msg
			_ = json.Unmarshal(resp, &r)
			os.Stderr.WriteString("RESP " + m + " -> " + r.E + "\n")
		}
	}
	time.Sleep(30 * time.Second)
}

func evilEnv(t *testing.T, mode string) *env {
	return newEnv(t, 2*time.Second, func(o *Options) {
		o.HostCommand = func(string) *exec.Cmd {
			cmd := exec.Command(os.Args[0], "-evil")
			cmd.Env = append(os.Environ(), "FPM_TEST_EVIL="+mode)
			return cmd
		}
	})
}

func TestProtocolViolationsKillChild(t *testing.T) {
	for _, mode := range []string{"garbage", "longline", "unknown"} {
		t.Run(mode, func(t *testing.T) {
			e := evilEnv(t, mode)
			e.write("ev", manifestJSON("ev"), "")
			e.mgr.Scan()
			err := e.mgr.Enable("ev")
			if mode == "unknown" {
				// init отвечен, нарушение приходит позже: плагин сначала «запущен», затем убит
				if err != nil {
					t.Fatal(err)
				}
				e.waitLog("ev", "нарушение протокола")
			} else if err == nil {
				t.Fatal("ожидалась ошибка старта")
			} else {
				e.waitLog("ev", "нарушение протокола")
			}
			if mode != "unknown" {
				return
			}
			deadline := time.Now().Add(5 * time.Second)
			for time.Now().Before(deadline) {
				if i := e.mgr.List()[0]; !i.Running && strings.Contains(i.Error, "процесс плагина завершился") {
					return
				}
				time.Sleep(20 * time.Millisecond)
			}
			t.Fatalf("%+v", e.mgr.List())
		})
	}
}

func TestParentRejectsRPCWithoutPermission(t *testing.T) {
	e := evilEnv(t, "norights")
	e.write("ev", manifestJSON("ev"), "")
	e.mgr.Scan()
	if err := e.mgr.Enable("ev"); err != nil {
		t.Fatal(err)
	}
	for _, m := range []string{"kv.set -> нет права storage", "chats.send -> нет права actions", "accounts.list -> нет права actions", "ui.notify -> нет права ui"} {
		e.waitLog("ev", "RESP "+m)
	}
	if _, ok, _ := e.st.KVGet("ev", "k"); ok {
		t.Fatal("запись в storage без права")
	}
	if len(e.host.sentList()) != 0 {
		t.Fatal("сообщение отправлено без права")
	}
	select {
	case ev := <-e.ui:
		t.Fatalf("UI-событие без права: %+v", ev)
	default:
	}
}

func TestMemoryLimitKillsOnlyThatPlugin(t *testing.T) {
	if goruntime.GOOS != "windows" && goruntime.GOOS != "linux" {
		t.Skip("лимит памяти реализован только для Windows (Job Object) и Linux (rlimit + сторож)")
	}
	if raceEnabled {
		t.Skip("под -race лимит памяти ребёнка увеличен: тест не применим")
	}
	e := newEnv(t, 30*time.Second, func(o *Options) { o.RestartBackoff = 400 * time.Millisecond })
	e.install("hog", `fpm.on("message", function(){ var a = []; for (var i = 0; i < 200; i++) { a.push(new Array(4e6).fill(1)) } fpm.log.info("hog survived") })`, PermEvents)
	e.install("ok", `fpm.on("message", function(){ fpm.log.info("ok got it") })`, PermEvents)
	e.mgr.Dispatch(Event{Type: "message"})
	e.waitLog("ok", "ok got it")
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		for _, i := range e.mgr.List() {
			if i.ID == "hog" && !i.Running && strings.Contains(i.Error, "процесс плагина завершился") {
				if !i.Enabled {
					t.Fatal("плагин не должен выключаться")
				}
				if e.hasLog("hog", "hog survived") {
					t.Fatal("лимит не сработал")
				}
				// второй плагин работает, приложение живо
				e.mgr.Dispatch(Event{Type: "message"})
				time.Sleep(200 * time.Millisecond)
				return
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("hog не убит: %+v", e.mgr.List())
}

func TestJobObjectLimits(t *testing.T) {
	if goruntime.GOOS != "windows" {
		t.Skip("Job Object только для Windows")
	}
	limit := int64(123 << 20)
	if raceEnabled {
		limit = 8 << 30
	}
	e := newEnv(t, time.Second, func(o *Options) { o.MemoryLimit = limit })
	e.install("j", `fpm.log.info("up")`)
	p, err := e.mgr.procOf("j")
	if err != nil {
		t.Fatal(err)
	}
	active, mem, kill, err := p.lim.info()
	if err != nil {
		t.Fatal(err)
	}
	if active != 1 || mem != uint64(limit) || !kill {
		t.Fatalf("active=%d mem=%d kill=%v", active, mem, kill)
	}
}

func waitProc(t *testing.T, e *env, id string, notPID int) *proc {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if p, err := e.mgr.procOf(id); err == nil && p.pid != notPID {
			return p
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("процесс не перезапустился")
	return nil
}

func TestRestartAfterKillThenGiveUp(t *testing.T) {
	e := newEnv(t, 2*time.Second, func(o *Options) { o.RestartBackoff = 10 * time.Millisecond })
	e.install("r", `fpm.log.info("started")`)
	p := waitProc(t, e, "r", 0)
	for i := 1; i <= maxRestarts; i++ {
		old := p.pid
		_ = p.cmd.Process.Kill()
		p = waitProc(t, e, "r", old) // перезапущен
	}
	// ещё одно падение — автоперезапуск исчерпан
	_ = p.cmd.Process.Kill()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		i := e.mgr.List()[0]
		if !i.Running && strings.Contains(i.Error, "автоперезапуск остановлен") {
			if !i.Enabled {
				t.Fatal("включённость не должна сбрасываться")
			}
			time.Sleep(200 * time.Millisecond)
			if e.mgr.List()[0].Running {
				t.Fatal("плагин перезапущен после исчерпания попыток")
			}
			// Scan тоже не должен его поднимать; ручной Reload — поднимает
			e.mgr.Scan()
			if e.mgr.List()[0].Running {
				t.Fatal("Scan перезапустил остановленный плагин")
			}
			if err := e.mgr.Reload("r"); err != nil {
				t.Fatal(err)
			}
			if !e.mgr.List()[0].Running {
				t.Fatal("Reload должен запускать плагин")
			}
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("%+v", e.mgr.List())
}

func TestCloseLeavesNoChildProcesses(t *testing.T) {
	e := newEnv(t, time.Second)
	var pids []int
	for _, id := range []string{"a", "b", "c"} {
		e.install(id, `fpm.log.info("up")`)
		p, err := e.mgr.procOf(id)
		if err != nil {
			t.Fatal(err)
		}
		pids = append(pids, p.pid)
		if !processAlive(p.pid) {
			t.Fatalf("процесс %d должен работать", p.pid)
		}
	}
	e.mgr.Close()
	for _, pid := range pids {
		deadline := time.Now().Add(5 * time.Second)
		for processAlive(pid) && time.Now().Before(deadline) {
			time.Sleep(20 * time.Millisecond)
		}
		if processAlive(pid) {
			t.Fatalf("процесс %d остался после Close", pid)
		}
	}
}

func TestDisableStopsProcess(t *testing.T) {
	e := newEnv(t, time.Second)
	e.install("d", `fpm.log.info("up")`)
	p, _ := e.mgr.procOf("d")
	_ = e.mgr.Disable("d")
	select {
	case <-p.done:
	case <-time.After(5 * time.Second):
		t.Fatal("процесс не остановлен")
	}
	if processAlive(p.pid) {
		t.Fatal("процесс жив")
	}
	time.Sleep(100 * time.Millisecond)
	if e.mgr.List()[0].Running {
		t.Fatal("после Disable плагин не должен перезапускаться")
	}
}

func TestReapprovalOnPermissionChange(t *testing.T) {
	e := newEnv(t, time.Second)
	e.install("up", `fpm.log.info("v1")`, PermStorage)
	e.mgr.Close()
	// плагин «обновили» и добавили право net
	e.write("up", `{"id":"up","name":"up","version":"2","permissions":["storage","net"],"net_hosts":["a.example.com"]}`, `fpm.log.info("v2 with net")`)
	m2, _ := NewManager(Options{Dir: e.dir, Store: e.st, HandlerTimeout: time.Second})
	defer m2.Close()
	i := m2.Scan()[0]
	if i.Running || i.Enabled || !i.NeedsReapproval || !strings.Contains(i.Error, "права изменились") {
		t.Fatalf("%+v", i)
	}
	if e.hasLog("up", "v2 with net") {
		t.Fatal("плагин с новыми правами стартовал без согласия")
	}
	// порядок прав и net_hosts в manifest не влияет на отпечаток, смена автора — влияет
	if err := m2.Enable("up"); err != nil {
		t.Fatal(err)
	}
	i = m2.List()[0]
	if !i.Running || !i.Enabled || i.NeedsReapproval || i.Error != "" {
		t.Fatalf("%+v", i)
	}
	m2.Close()
	m3, _ := NewManager(Options{Dir: e.dir, Store: e.st, HandlerTimeout: time.Second})
	defer m3.Close()
	if i := m3.Scan()[0]; !i.Running || i.NeedsReapproval {
		t.Fatalf("после утверждения плагин должен стартовать: %+v", i)
	}
	// legacy-значение "1" (без отпечатка) требует повторного утверждения
	m3.Close()
	_ = e.st.KVSet(kvEnabled, "up", "1")
	m4, _ := NewManager(Options{Dir: e.dir, Store: e.st, HandlerTimeout: time.Second})
	defer m4.Close()
	if i := m4.Scan()[0]; i.Running || !i.NeedsReapproval {
		t.Fatalf("%+v", i)
	}
	// смена списка хостов тоже меняет отпечаток
	a := Manifest{ID: "x", Permissions: []string{"net", "events"}, NetHosts: []string{"b.com", "a.com"}}
	b := Manifest{ID: "x", Permissions: []string{"events", "net"}, NetHosts: []string{"a.com", "b.com"}}
	if fingerprint(a) != fingerprint(b) {
		t.Fatal("порядок не должен влиять")
	}
	b.NetHosts = append(b.NetHosts, "c.com")
	if fingerprint(a) == fingerprint(b) {
		t.Fatal("net_hosts должен влиять")
	}
}

func TestConcurrentLifecycleStress(t *testing.T) {
	e := newEnv(t, time.Second, func(o *Options) { o.RestartBackoff = 5 * time.Millisecond })
	e.write("s", manifestJSON("s", PermEvents), `fpm.on("message", function(){ fpm.log.info("m") })`)
	e.mgr.Scan()
	_ = e.mgr.Enable("s")
	stop := time.Now().Add(2 * time.Second)
	var wg sync.WaitGroup
	for g := 0; g < 5; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for time.Now().Before(stop) {
				switch g {
				case 0:
					_ = e.mgr.Enable("s")
				case 1:
					_ = e.mgr.Disable("s")
				case 2:
					_ = e.mgr.Reload("s")
				case 3:
					e.mgr.Scan()
				case 4:
					e.mgr.Dispatch(Event{Type: "message"})
					_ = e.mgr.List()
					_ = e.mgr.Tabs()
				}
				time.Sleep(time.Millisecond)
			}
		}(g)
	}
	wg.Wait()
	_ = e.mgr.Enable("s")
	i := e.mgr.List()[0]
	if !i.Enabled {
		t.Fatalf("%+v", i)
	}
}

func TestHostCallCarriesPluginID(t *testing.T) {
	e := newEnv(t, 2*time.Second)
	e.install("who", `fpm.chats.send("a", 1, "hi")`, PermActions)
	deadline := time.Now().Add(5 * time.Second)
	for len(e.host.sentList()) == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	e.host.mu.Lock()
	defer e.host.mu.Unlock()
	if len(e.host.sentBy) != 1 || e.host.sentBy[0] != "who" {
		t.Fatalf("%v", e.host.sentBy)
	}
}

func crashCount(e *env, id string) int {
	e.mgr.mu.Lock()
	defer e.mgr.mu.Unlock()
	return len(e.mgr.plugins[id].crashes)
}

func TestRenderTabPriorityAndBusyDoNotKillProcess(t *testing.T) {
	e := newEnv(t, 6*time.Second)
	e.mgr.guiTimeout = 700 * time.Millisecond
	e.install("busy", `
	  fpm.ui.registerTab({id: "t", title: "T", render: function(){ return {type: "text", text: "rendered"} }});
	  fpm.ui.onAction(function(){});
	  fpm.on("message", function(ev){ var t = Date.now(); while (Date.now() - t < ev.data.ms) {} });`, PermUI, PermEvents)
	p0, _ := e.mgr.procOf("busy")
	// забитая очередь событий: рендер обслуживается вне её, дожидаясь лишь текущего обработчика
	for i := 0; i < 10; i++ {
		e.mgr.Dispatch(Event{Type: "message", Data: map[string]any{"ms": 300}})
	}
	time.Sleep(100 * time.Millisecond)
	start := time.Now()
	raw, err := e.mgr.RenderTab("busy", "t")
	if err != nil || !strings.Contains(string(raw), "rendered") {
		t.Fatalf("%s %v", raw, err)
	}
	if d := time.Since(start); d > 600*time.Millisecond {
		t.Fatalf("рендер ждал хвост очереди событий: %v", d)
	}
	// плагин занят долгим обработчиком: ошибка «занят», процесс не убит
	time.Sleep(3500 * time.Millisecond) // дать доработать очереди
	e.mgr.Dispatch(Event{Type: "message", Data: map[string]any{"ms": 2500}})
	time.Sleep(100 * time.Millisecond)
	if _, err := e.mgr.RenderTab("busy", "t"); err == nil || !strings.Contains(err.Error(), "занят") {
		t.Fatalf("ожидалась ошибка «занят», получено %v", err)
	}
	// действие ждёт окончания текущего обработчика и выполняется ровно один раз,
	// без ложного «занят» (иначе пользователь повторил бы его)
	if err := e.mgr.TabAction("busy", "t", "go", nil); err != nil {
		t.Fatalf("tabAction: %v", err)
	}
	p1, err := e.mgr.procOf("busy")
	if err != nil || p1.pid != p0.pid || !p1.alive() {
		t.Fatalf("процесс убит или перезапущен: %v", err)
	}
	if n := crashCount(e, "busy"); n != 0 {
		t.Fatalf("падений: %d", n)
	}
}

func TestRequestToDeadProcessFailsFast(t *testing.T) {
	e := newEnv(t, 5*time.Second)
	e.install("dead", `fpm.ui.registerTab({id: "t", title: "T", render: function(){ return {type: "text", text: "x"} }})`, PermUI)
	p, _ := e.mgr.procOf("dead")
	_ = p.cmd.Process.Kill()
	<-p.done
	start := time.Now()
	if _, err := p.request("ping", nil, 5*time.Second); err == nil {
		t.Fatal("ожидалась ошибка")
	}
	if time.Since(start) > time.Second {
		t.Fatal("запрос к мёртвому процессу ждал таймаут")
	}
}

func TestSettingsLatestWinsInOrder(t *testing.T) {
	e := newEnv(t, 3*time.Second)
	e.write("s", `{"id":"s","name":"s","version":"1","settings":[{"key":"a","label":"A","type":"number"}]}`,
		`var last = -1; fpm.onSettingsChanged(function(s){ if (s.a < last) fpm.log.info("OUT OF ORDER"); last = s.a; fpm.log.info("a=" + s.a) })`)
	e.mgr.Scan()
	_ = e.mgr.Enable("s")
	for i := 1; i <= 50; i++ {
		_ = e.mgr.SetSettings("s", map[string]any{"a": float64(i)})
	}
	e.waitLog("s", "a=50")
	if e.hasLog("s", "OUT OF ORDER") {
		t.Fatal("настройки пришли не по порядку")
	}
}

// Быстрое выделение (быстрее периода опроса сторожа) должно пресекаться самим хостом плагина
// и распознаваться как превышение памяти.
func TestFastAllocationHitsHardLimit(t *testing.T) {
	if goruntime.GOOS != "linux" {
		t.Skip("rlimit хоста плагина — только Linux")
	}
	if raceEnabled {
		t.Skip("под -race лимит памяти ребёнка увеличен: тест не применим")
	}
	e := newEnv(t, 30*time.Second, func(o *Options) { o.RestartBackoff = 400 * time.Millisecond })
	e.install("fast", `fpm.on("message", function(){ var a = []; for (var i = 0; i < 400; i++) { a.push(new Array(4e6).fill(i)) } fpm.log.info("fast survived") })`, PermEvents)
	e.mgr.Dispatch(Event{Type: "message"})
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		for _, i := range e.mgr.List() {
			if i.ID == "fast" && strings.Contains(i.Error, "превышен лимит памяти") {
				if e.hasLog("fast", "fast survived") {
					t.Fatal("лимит не сработал")
				}
				return
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("причина «превышен лимит памяти» не получена: %+v; журнал: %v", e.mgr.List(), e.logs("fast"))
}

func TestIsOOMLine(t *testing.T) {
	for _, s := range []string{
		memOOMMarker,
		"fatal error: runtime: out of memory",
		"runtime: failed to create new OS thread (have 7 already; errno=12)",
		"runtime: mmap: cannot allocate memory",
		"runtime/cgo: pthread_create failed: Resource temporarily unavailable",
		"VirtualAlloc of 1048576 bytes failed with errno=1455",
	} {
		if !isOOMLine(s) {
			t.Errorf("не распознано как нехватка памяти: %q", s)
		}
	}
	for _, s := range []string{"fatal error: concurrent map writes", "panic: boom", "warn: something"} {
		if isOOMLine(s) {
			t.Errorf("ложное срабатывание: %q", s)
		}
	}
}
