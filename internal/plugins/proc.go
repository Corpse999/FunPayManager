package plugins

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

// proc — дочерний процесс одного плагина (родительская сторона IPC).
// Ребёнку не доверяем: каждый его запрос проверяется по manifest, прочитанному родителем.
type proc struct {
	m      *Manager
	man    Manifest
	folder string

	cmd      *exec.Cmd
	lim      *limiter
	pid      int
	out      chan []byte  // исходящие строки (ограниченная очередь)
	outBytes atomic.Int64 // суммарный размер строк в out и в незавершённой записи
	done     chan struct{}
	// rpcDone закрывается, когда rpcWorker вышел и закончились запросы к Host: после этого запросы ребёнка
	// (в т.ч. kv.set и отправка сообщений с записью в журнал) больше не выполняются, даже начатые до завершения процесса.
	rpcDone chan struct{}

	ctx    context.Context
	cancel context.CancelFunc

	stopping atomic.Bool
	killOnce sync.Once
	killWhy  atomic.Value // string: почему убили мы

	pmu     sync.Mutex
	pending map[int64]chan msg
	nextID  int64

	tmu  sync.RWMutex
	tabs []TabInfo
	subs map[string]bool

	exitReason atomic.Value // string

	stderrMu    sync.Mutex
	stderrLines int
	stderrTail  string

	hostInflight atomic.Int32
	hostWG       sync.WaitGroup // выполняющиеся handleHost; Add только в readLoop, то есть до закрытия done
	refusing     atomic.Int32   // отказы, ожидающие места в очереди ответов
	rpcQ         chan func()    // последовательная обработка не-Host запросов ребёнка
	rpcBytes     atomic.Int64   // суммарный размер параметров запросов в rpcQ
	setMu        sync.Mutex
	setLatest    []byte
	setBusy      bool
	setWake      chan struct{}
	sawOOM       atomic.Bool

	// ограничения частоты (только в родителе)
	rlMu sync.Mutex
	// in - при получении вызова, чтобы лишние не занимали rpcQ; out - при выполнении: накопленное в очереди не должно уйти разом
	logIn, logOut, notifyIn, notifyOut secWindow
	refreshLast                        map[string]time.Time
	refreshWait                        map[string]bool
	// refreshQueued — вкладки, refresh которых уже ждёт в rpcQ
	refreshQueued map[string]bool
}

const (
	maxLogPerSecond = 50
	maxHostInflight = 16
	// maxRefusing — сколько отказов может одновременно ждать места в очереди ответов. Честный
	// плагин сюда не упирается: превышение значит, что ребёнок шлёт запросы, не читая ответы.
	maxRefusing = 64
	// maxSmallRequest — предел параметров любого запроса, кроме kv.set (значение до 256 КБ, в JSON длиннее).
	maxSmallRequest = 64 << 10
	// maxRefreshRequest — предел параметров ui.refresh: они разбираются ещё до очереди, а id вкладки короткий.
	maxRefreshRequest = 1 << 10
	// maxRPCBytes — предел суммарного размера запросов, ожидающих в rpcQ: очередь ограничена и по числу,
	// и по памяти, иначе плагин без прав исчерпал бы память ноды.
	maxRPCBytes = 8 << 20
	// maxOutBytes — предел суммарного размера строк, которые процесс плагина ещё не прочитал.
	maxOutBytes = 16 << 20
	// maxPingStalls — сколько ping подряд может не поместиться в очередь, прежде чем процесс считается зависшим.
	maxPingStalls    = 3
	maxStderrLines   = 100
	maxStderrLineLen = 500
)

func minimalEnv() []string {
	// непустой срез: nil означал бы «унаследовать всё окружение родителя» (секреты ноды и т. п.)
	env := []string{}
	for _, k := range []string{"SystemRoot", "TEMP", "TMP"} {
		if v := os.Getenv(k); v != "" {
			env = append(env, k+"="+v)
		}
	}
	if sr := os.Getenv("SystemRoot"); sr != "" {
		env = append(env, "PATH="+filepath.Join(sr, "System32")+";"+sr)
	}
	return env
}

func defaultHostCommand(pluginID string) *exec.Cmd {
	exe, err := os.Executable()
	if err != nil {
		exe = os.Args[0]
	}
	cmd := exec.Command(exe, HostFlag)
	cmd.Env = minimalEnv()
	cmd.Dir = os.TempDir()
	return cmd
}

// startProc запускает процесс, назначает ограничения и выполняет init. Блокируется до готовности плагина.
func startProc(m *Manager, man Manifest, folder string) (*proc, error) {
	root, err := filepath.Abs(filepath.Join(m.dir, folder))
	if err != nil {
		return nil, err
	}
	var cmd *exec.Cmd
	if m.hostCommand != nil {
		cmd = m.hostCommand(man.ID)
	} else {
		cmd = defaultHostCommand(man.ID)
	}
	applyHostAttrs(cmd)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return nil, err
	}
	lim, err := newLimiter(uint64(m.memoryLimit))
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		lim.close()
		return nil, fmt.Errorf("запуск процесса плагина: %w", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	p := &proc{
		m: m, man: man, folder: folder, cmd: cmd, lim: lim, pid: cmd.Process.Pid,
		out: make(chan []byte, m.queueSize+16), done: make(chan struct{}), rpcDone: make(chan struct{}),
		ctx: ctx, cancel: cancel,
		pending: map[int64]chan msg{}, subs: map[string]bool{},
		rpcQ: make(chan func(), 256), setWake: make(chan struct{}, 1),
		refreshLast: map[string]time.Time{}, refreshWait: map[string]bool{}, refreshQueued: map[string]bool{},
	}
	// Сначала Job, затем init: до init ребёнок ничего не делает.
	if err := lim.assign(p.pid); err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		lim.close()
		cancel()
		return nil, err
	}

	var readers sync.WaitGroup
	readers.Add(2)
	go func() { defer readers.Done(); p.readLoop(stdout) }()
	go func() { defer readers.Done(); p.stderrLoop(stderr) }()
	go p.writeLoop(stdin)
	go p.rpcWorker()
	m.trackProc(folder, p)
	go p.settingsLoop()
	go func() {
		// Wait сразу после завершения процесса закрывает каналы и освобождает читателей, даже
		// если дескриптор записи удерживает «зависший» умирающий процесс. Хвост вывода может потеряться.
		werr := cmd.Wait()
		readers.Wait()
		p.finish(werr)
	}()

	settings, _ := m.effectiveSettings(man)
	m.rememberSecrets(man, settings) // до init: ошибка загрузки уже может содержать значение secret
	init := initMsg{Manifest: man, Root: root, Settings: settings,
		TimeoutMs: m.timeout.Milliseconds(), QueueSize: m.queueSize, MemoryLimit: m.memoryLimit}
	if m.testNet != nil {
		init.TestAllowLoopback, init.TestRootPEM = m.testNet.AllowLoopback, m.testNet.RootPEM
	}
	if _, err := p.request("init", init, m.timeout+10*time.Second); err != nil {
		p.stopHard("ошибка запуска")
		p.waitQuiet(5 * time.Second) // запросы, начатые до смерти процесса, должны завершиться
		return nil, err
	}
	// всё, что ребёнок отправил до ответа на init (регистрация вкладок, подписки), должно быть обработано
	barrier := make(chan struct{})
	select {
	case p.rpcQ <- func() { close(barrier) }:
		select {
		case <-barrier:
		case <-p.done:
		case <-time.After(5 * time.Second):
		}
	default:
	}
	go p.pingLoop()
	return p, nil
}

func (p *proc) finish(waitErr error) {
	reason := ""
	if why, _ := p.killWhy.Load().(string); why != "" {
		reason = why
	} else if p.stopping.Load() {
		reason = "остановлен"
	} else {
		code := -1
		if p.cmd.ProcessState != nil {
			code = p.cmd.ProcessState.ExitCode()
		}
		if isOOMExit(code) || p.sawOOM.Load() || p.lim.exceeded() {
			reason = "превышен лимит памяти"
		} else {
			reason = fmt.Sprintf("код %d", code)
		}
	}
	p.exitReason.Store(reason)
	p.cancel()
	p.lim.close()
	// разбудить ожидающих
	p.pmu.Lock()
	for id, ch := range p.pending {
		ch <- msg{Re: id, E: "процесс плагина завершился"}
		delete(p.pending, id)
	}
	p.pmu.Unlock()
	close(p.done)
}

func (p *proc) reason() string {
	r, _ := p.exitReason.Load().(string)
	return r
}

func (p *proc) alive() bool {
	select {
	case <-p.done:
		return false
	default:
		return true
	}
}

// waitQuiet ждёт, пока процесс завершится и родитель закончит обработку его запросов.
// false — не дождались за timeout.
func (p *proc) waitQuiet(timeout time.Duration) bool {
	t := time.NewTimer(timeout)
	defer t.Stop()
	for _, ch := range []chan struct{}{p.done, p.rpcDone} {
		select {
		case <-ch:
			continue // уже закрытый канал важнее истёкшего таймера
		default:
		}
		select {
		case <-ch:
		case <-t.C:
			return false
		}
	}
	return true
}

// kill немедленно завершает процесс; причина попадёт в сообщение об ошибке.
func (p *proc) kill(why string) {
	p.killOnce.Do(func() {
		if why != "" {
			p.killWhy.Store(why)
		}
		_ = p.cmd.Process.Kill()
	})
}

func (p *proc) stopHard(why string) {
	p.stopping.Store(true)
	p.kill(why)
	<-p.done
}

// stop — штатная остановка: shutdown, ожидание до 2 с, затем kill.
func (p *proc) stop() {
	p.stopping.Store(true)
	if b, err := encodeMsg(msg{M: "shutdown"}); err == nil {
		p.enqueue(b)
	}
	select {
	case <-p.done:
		return
	case <-time.After(2 * time.Second):
	}
	p.kill("")
	select {
	case <-p.done:
	case <-time.After(2 * time.Second):
	}
}

func (p *proc) writeLoop(w io.WriteCloser) {
	defer w.Close()
	for {
		select {
		case b := <-p.out:
			_, err := w.Write(b)
			p.outBytes.Add(-int64(len(b)))
			if err != nil {
				return
			}
		case <-p.done:
			return
		}
	}
}

func (p *proc) stderrLoop(r io.Reader) {
	_ = readLines(r, maxStderrLineLen*4, func(line []byte) error {
		s := string(line)
		if isOOMLine(s) {
			p.sawOOM.Store(true)
		}
		if strings.HasPrefix(s, "fatal error:") || strings.HasPrefix(s, "panic:") {
			// Go-процесс аварийно завершается; под лимитом job он может зависнуть при выходе — добиваем.
			why := "аварийное завершение процесса плагина"
			if p.sawOOM.Load() {
				why = "превышен лимит памяти"
			}
			go p.kill(why)
		}
		s = p.m.redactFor(p.man.ID, s) // до обрезки: иначе secret на границе уйдёт частично
		if utf8.RuneCountInString(s) > maxStderrLineLen {
			s = string([]rune(s)[:maxStderrLineLen])
		}
		p.stderrMu.Lock()
		p.stderrLines++
		n := p.stderrLines
		p.stderrTail = s
		p.stderrMu.Unlock()
		if n <= maxStderrLines {
			p.m.logPlugin(p.man.ID, "warn", "stderr: "+s)
		}
		return nil
	})
	// длинные строки stderr readLines прерывает; дочитываем остаток, чтобы процесс не завис на записи
	_, _ = io.Copy(io.Discard, r)
}

// isOOMLine распознаёт в stderr процесса-хоста признаки нехватки памяти: маркер самопроверки,
// «fatal error: runtime: out of memory», отказ ОС в памяти под поток или стек (ENOMEM, errno=12 —
// так срабатывает RLIMIT_DATA, когда рантайм Go не может создать поток), отказ libc в создании потока
// в сборке с cgo и VirtualAlloc на Windows.
func isOOMLine(s string) bool {
	return strings.Contains(s, "out of memory") || strings.Contains(s, "VirtualAlloc") ||
		strings.Contains(s, "errno=12") || strings.Contains(s, "cannot allocate memory") ||
		strings.Contains(s, "pthread_create failed")
}

func (p *proc) readLoop(r io.Reader) {
	err := readLines(r, maxLine, func(line []byte) error {
		m, err := decodeMsg(line)
		if err != nil {
			return err
		}
		return p.route(m)
	})
	// os.ErrClosed: процесс уже завершился и cmd.Wait закрыл канал раньше, чем мы дочитали, — это не нарушение
	// протокола; причину завершения определит finish.
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, os.ErrClosed) && p.alive() && !p.stopping.Load() {
		// битый JSON или слишком длинная строка — ребёнок не доверен
		p.m.logPlugin(p.man.ID, "error", "нарушение протокола, процесс плагина остановлен: "+err.Error())
		p.kill("нарушение протокола IPC")
	}
	_, _ = io.Copy(io.Discard, r)
}

// ---- запросы родитель -> ребёнок ----

func (p *proc) enqueue(b []byte) bool {
	select {
	case <-p.done:
		return false
	default:
	}
	if !p.reserveOut(b) {
		return false
	}
	select {
	case p.out <- b:
		return true
	default:
		p.outBytes.Add(-int64(len(b)))
		return false
	}
}

// reserveOut учитывает строку в бюджете исходящей очереди; false — бюджет исчерпан.
func (p *proc) reserveOut(b []byte) bool {
	if n := int64(len(b)); p.outBytes.Add(n) > maxOutBytes {
		p.outBytes.Add(-n)
		return false
	}
	return true
}

func (p *proc) enqueueWait(b []byte, d time.Duration) bool {
	deadline := time.NewTimer(d)
	defer deadline.Stop()
	for !p.reserveOut(b) {
		select {
		case <-time.After(10 * time.Millisecond):
		case <-p.done:
			return false
		case <-deadline.C:
			return false
		}
	}
	select {
	case p.out <- b:
		return true
	case <-p.done:
	case <-deadline.C:
	}
	p.outBytes.Add(-int64(len(b)))
	return false
}

// request отправляет запрос и ждёт ответа.
func (p *proc) request(method string, params any, timeout time.Duration) (json.RawMessage, error) {
	var pj json.RawMessage
	if params != nil {
		b, err := json.Marshal(params)
		if err != nil {
			return nil, err
		}
		pj = b
	}
	p.pmu.Lock()
	p.nextID++
	id := p.nextID
	ch := make(chan msg, 1)
	p.pending[id] = ch
	p.pmu.Unlock()
	drop := func() { p.pmu.Lock(); delete(p.pending, id); p.pmu.Unlock() }
	b, err := encodeMsg(msg{ID: id, M: method, P: pj})
	if err != nil {
		drop()
		return nil, err
	}
	if !p.alive() {
		drop()
		return nil, errProcDead
	}
	if !p.enqueueWait(b, 2*time.Second) {
		drop()
		if !p.alive() {
			return nil, errProcDead
		}
		return nil, errQueueFull
	}
	tm := time.NewTimer(timeout)
	defer tm.Stop()
	select {
	case r := <-ch:
		if r.E != "" {
			// текст ошибки пишет недоверенный ребёнок и уходит в GUI и журнал
			return nil, errors.New(clipText(p.m.redactFor(p.man.ID, r.E)))
		}
		return r.P, nil
	case <-p.done:
		drop()
		return nil, errProcDead
	case <-tm.C:
		drop()
		return nil, errReqTimeout
	}
}

var (
	errProcDead   = errors.New("процесс плагина завершился")
	errReqTimeout = errors.New("плагин не ответил вовремя")
)

// requestKill — как request, но при таймауте считает процесс зависшим и убивает его.
func (p *proc) requestKill(method string, params any) (json.RawMessage, error) {
	// таймаут родителя строго больше таймаута ребёнка (timeout+5s)
	res, err := p.request(method, params, p.m.timeout+10*time.Second)
	if errors.Is(err, errReqTimeout) {
		p.m.logPlugin(p.man.ID, "error", "процесс плагина завис ("+method+"), перезапуск")
		p.kill("процесс не отвечает")
	}
	return res, err
}

func (p *proc) pingLoop() {
	t := time.NewTicker(p.m.pingInterval)
	defer t.Stop()
	stalls := 0
	for {
		select {
		case <-p.done:
			return
		case <-t.C:
			_, err := p.requestKill("ping", nil)
			if err != nil && !p.alive() {
				return
			}
			// очередь к процессу стоит: он не читает сообщения, и ping до него не доходит
			if !errors.Is(err, errQueueFull) {
				stalls = 0
			} else if stalls++; stalls >= maxPingStalls {
				p.m.logPlugin(p.man.ID, "error", "процесс плагина не читает сообщения, перезапуск")
				p.kill("процесс не отвечает")
			}
		}
	}
}

func (p *proc) sendEvent(typ, payload string) {
	p.tmu.RLock()
	sub := p.subs[typ]
	p.tmu.RUnlock()
	if !sub {
		return
	}
	pj, _ := json.Marshal(map[string]string{"type": typ, "payload": payload})
	b, err := encodeMsg(msg{M: "event", P: pj})
	if err != nil {
		return
	}
	if !p.enqueue(b) {
		p.m.logPlugin(p.man.ID, "warn", "событие "+typ+" пропущено: "+errQueueFull.Error())
	}
}

// sendSettings доставляет настройки по порядку: сразу в очередь, а если она полна (или уже идёт
// отложенная доставка) — в слот «последние настройки», откуда их берёт единственная горутина (latest wins).
func (p *proc) sendSettings(s map[string]any) {
	pj, _ := json.Marshal(s)
	b, err := encodeMsg(msg{M: "settings", P: pj})
	if err != nil {
		return
	}
	p.setMu.Lock()
	if !p.setBusy && p.setLatest == nil && p.enqueue(b) {
		p.setMu.Unlock()
		return
	}
	p.setLatest = b
	p.setMu.Unlock()
	select {
	case p.setWake <- struct{}{}:
	default:
	}
}

func (p *proc) settingsLoop() {
	for {
		select {
		case <-p.done:
			return
		case <-p.setWake:
		}
		p.setMu.Lock()
		b := p.setLatest
		p.setLatest = nil
		p.setBusy = b != nil
		p.setMu.Unlock()
		if b == nil {
			continue
		}
		p.enqueueWait(b, 30*time.Second)
		p.setMu.Lock()
		p.setBusy = false
		p.setMu.Unlock()
		// могло прийти новое значение, пока доставляли
		select {
		case p.setWake <- struct{}{}:
		default:
		}
	}
}

// rpcWorker обрабатывает запросы ребёнка по порядку, не задерживая readLoop (ответы на ping).
func (p *proc) rpcWorker() {
	defer close(p.rpcDone)
	for {
		select {
		case <-p.done:
			// Запросы к сайту уже отменены (p.ctx), остаётся запись в журнал. Host обязан прерывать по отмене любое
			// ожидание, иначе остановка плагина затянется.
			p.hostWG.Wait()
			return
		case f := <-p.rpcQ:
			f()
		}
	}
}

// ---- запросы ребёнок -> родитель ----

func (p *proc) respond(id int64, payload any, errText string) {
	if id == 0 {
		return
	}
	m := msg{Re: id, E: errText}
	if errText == "" && payload != nil {
		b, err := json.Marshal(payload)
		if err != nil {
			m.E = "ошибка сериализации"
		} else {
			m.P = b
		}
	}
	b, err := encodeMsg(m)
	if err != nil {
		b, _ = encodeMsg(msg{Re: id, E: "ответ слишком большой"})
	}
	p.enqueueWait(b, 5*time.Second)
}

var methodPerm = map[string]string{
	"accounts.list": PermActions, "chats.send": PermActions, "chats.list": PermActions, "orders.replyReview": PermActions, "orders.review": PermActions, "lots.list": PermActions,
	"kv.get": PermStorage, "kv.set": PermStorage, "kv.delete": PermStorage, "kv.keys": PermStorage,
	"subscribe":      PermEvents,
	"ui.registerTab": PermUI, "ui.notify": PermUI, "ui.refresh": PermUI,
}

// route — только чтение и маршрутизация: ответы доставляются сразу, запросы уходят в обработчики.
func (p *proc) route(m msg) error {
	if m.Re != 0 {
		p.pmu.Lock()
		ch := p.pending[m.Re]
		delete(p.pending, m.Re)
		p.pmu.Unlock()
		if ch != nil {
			ch <- m
		}
		return nil
	}
	if _, ok := methodPerm[m.M]; !ok && m.M != "log" {
		return fmt.Errorf("неизвестный метод %q", m.M)
	}
	m.E = "" // у запроса текста ошибки нет: не держим его в очереди в обход лимитов размера
	if m.M == "log" && !p.allow(&p.logIn, maxLogPerSecond) {
		p.refuse(m.ID, "слишком много записей журнала")
		return nil
	}
	if m.M != "kv.set" && len(m.P) > maxSmallRequest {
		if m.M == "log" {
			p.enqueueRPC(0, func() {
				p.doLog("warn", "слишком длинная запись журнала отброшена")
			})
		}
		p.refuse(m.ID, "слишком большой запрос")
		return nil
	}
	switch m.M {
	case "chats.send", "chats.list", "lots.list", "orders.replyReview", "orders.review":
		if perm := methodPerm[m.M]; !p.man.Has(perm) {
			p.refuse(m.ID, "нет права "+perm)
			return nil
		}
		if p.hostInflight.Add(1) > maxHostInflight {
			p.hostInflight.Add(-1)
			p.refuse(m.ID, "слишком много одновременных запросов")
			return nil
		}
		p.hostWG.Add(1)
		go func() {
			defer p.hostWG.Done()
			defer p.hostInflight.Add(-1)
			p.handleHost(m)
		}()
		return nil
	// Лишние notify и refresh, как и записи журнала, отбрасываются до очереди: иначе они вытеснили бы из неё подписки и вкладки.
	case "ui.notify", "ui.refresh":
		if perm := methodPerm[m.M]; !p.man.Has(perm) {
			p.refuse(m.ID, "нет права "+perm)
			return nil
		}
		if m.M == "ui.notify" {
			if !p.allow(&p.notifyIn, maxNotifyPerSec) {
				p.refuse(m.ID, "слишком много уведомлений")
				return nil
			}
			break
		}
		id := ""
		if len(m.P) <= maxRefreshRequest {
			id = jsonStr(m.P, "tabId")
		}
		if !p.queueRefresh(id) {
			p.refuse(m.ID, "обновление вкладки уже ожидает или id некорректен")
			return nil
		}
		if !p.enqueueRPC(int64(len(m.P)), func() { p.unqueueRefresh(id); p.handle(m) }) {
			p.unqueueRefresh(id)
			p.refuse(m.ID, "приложение перегружено")
		}
		return nil
	}
	if !p.enqueueRPC(int64(len(m.P)), func() { p.handle(m) }) {
		p.refuse(m.ID, "приложение перегружено") // уведомления (ID == 0) при перегрузке отбрасываются
	}
	return nil
}

// enqueueRPC ставит обработку запроса в очередь; false — очередь полна по числу или по объёму (size байт).
func (p *proc) enqueueRPC(size int64, f func()) bool {
	if p.rpcBytes.Add(size) > maxRPCBytes {
		p.rpcBytes.Add(-size)
		return false
	}
	select {
	case p.rpcQ <- func() { defer p.rpcBytes.Add(-size); f() }:
		return true
	default:
		p.rpcBytes.Add(-size)
		return false
	}
}

// refuse отвечает отказом, не блокируя readLoop. Число ожидающих отказов ограничено: при
// переполнении процесс завершается, иначе ребёнок мог бы плодить горутины родителя без предела.
func (p *proc) refuse(id int64, text string) {
	if id == 0 {
		return
	}
	if p.refusing.Add(1) > maxRefusing {
		p.refusing.Add(-1)
		p.kill("нарушение протокола: слишком много запросов без чтения ответов")
		return
	}
	go func() {
		defer p.refusing.Add(-1)
		p.respond(id, nil, text)
	}()
}

func (p *proc) handle(m msg) (retErr error) {
	if m.Re != 0 {
		p.pmu.Lock()
		ch := p.pending[m.Re]
		delete(p.pending, m.Re)
		p.pmu.Unlock()
		if ch != nil {
			ch <- m
		}
		return nil
	}
	defer func() {
		if rec := recover(); rec != nil {
			p.m.logPlugin(p.man.ID, "error", fmt.Sprintf("внутренняя ошибка обработки запроса %q: %v", m.M, rec))
			p.respond(m.ID, nil, "внутренняя ошибка API")
		}
	}()
	if perm, ok := methodPerm[m.M]; ok && !p.man.Has(perm) {
		p.respond(m.ID, nil, "нет права "+perm)
		return nil
	}
	switch m.M {
	case "log":
		var a struct{ Level, Msg string }
		a.Level, a.Msg = jsonStr(m.P, "level"), jsonStr(m.P, "msg")
		p.doLog(a.Level, a.Msg)
	case "subscribe":
		typ := jsonStr(m.P, "type")
		if EventTypes[typ] {
			p.tmu.Lock()
			p.subs[typ] = true
			p.tmu.Unlock()
		}
	case "ui.registerTab":
		p.registerTab(jsonStr(m.P, "id"), jsonStr(m.P, "title"))
	case "ui.notify":
		p.doNotify(jsonStr(m.P, "text"))
	case "ui.refresh":
		p.doRefresh(jsonStr(m.P, "tabId"))
	case "kv.get", "kv.set", "kv.delete", "kv.keys":
		p.handleKV(m)
	case "accounts.list":
		list := []any{}
		if h := p.m.host; h != nil {
			for _, a := range h.Accounts() {
				list = append(list, a)
			}
		}
		p.respond(m.ID, list, "")
	}
	return nil
}

func jsonStr(raw json.RawMessage, key string) string {
	var mm map[string]json.RawMessage
	if json.Unmarshal(raw, &mm) != nil {
		return ""
	}
	var s string
	_ = json.Unmarshal(mm[key], &s)
	return s
}

func (p *proc) handleHost(m msg) {
	defer func() {
		if rec := recover(); rec != nil {
			p.m.logPlugin(p.man.ID, "error", fmt.Sprintf("паника Host: %v", rec))
			p.respond(m.ID, nil, "внутренняя ошибка API")
		}
	}()
	h := p.m.host
	if h == nil {
		p.respond(m.ID, nil, "хост недоступен")
		return
	}
	var a struct {
		AccountID string `json:"accountId"`
		ChatID    int64  `json:"chatId"`
		Text      string `json:"text"`
		OrderID   string `json:"orderId"`
	}
	if err := json.Unmarshal(m.P, &a); err != nil || a.AccountID == "" || len(a.AccountID) > 100 {
		p.respond(m.ID, nil, "некорректные аргументы")
		return
	}
	write := m.M == "chats.send" || m.M == "orders.replyReview"
	if ok, warn := p.m.hostLim.allow(p.man.ID, a.AccountID, write, time.Now()); !ok {
		if warn {
			p.m.logPlugin(p.man.ID, "warn", "превышена частота запросов к аккаунтам, лишние отклоняются ("+m.M+")")
		}
		p.respond(m.ID, nil, "слишком частые запросы, повторите позже")
		return
	}
	ctx, cancel := context.WithTimeout(context.WithValue(p.ctx, ctxKey{}, p.man.ID), 45*time.Second) // меньше таймаута ребёнка (60 с): дублей при повторе нет
	defer cancel()
	switch m.M {
	case "chats.send":
		if a.ChatID <= 0 || strings.TrimSpace(a.Text) == "" || utf8.RuneCountInString(a.Text) > maxSendText {
			p.respond(m.ID, nil, "некорректные аргументы")
			return
		}
		if err := h.SendMessage(ctx, a.AccountID, a.ChatID, a.Text); err != nil {
			p.respond(m.ID, nil, err.Error())
			return
		}
		p.respond(m.ID, nil, "")
	case "orders.replyReview":
		if !validOrderID(a.OrderID) || strings.TrimSpace(a.Text) == "" || utf8.RuneCountInString(a.Text) > maxReviewText {
			p.respond(m.ID, nil, "некорректные аргументы")
			return
		}
		if err := h.ReplyReview(ctx, a.AccountID, a.OrderID, a.Text); err != nil {
			p.respond(m.ID, nil, err.Error())
			return
		}
		p.respond(m.ID, nil, "")
	case "orders.review":
		if !validOrderID(a.OrderID) {
			p.respond(m.ID, nil, "некорректные аргументы")
			return
		}
		res, err := h.OrderReview(ctx, a.AccountID, a.OrderID)
		if err != nil {
			p.respond(m.ID, nil, err.Error())
			return
		}
		p.respond(m.ID, res, "")
	case "chats.list":
		res, err := h.Chats(ctx, a.AccountID)
		p.respondResult(m.ID, res, err)
	case "lots.list":
		res, err := h.Lots(ctx, a.AccountID)
		p.respondResult(m.ID, res, err)
	}
}

func (p *proc) respondResult(id int64, res any, err error) {
	if err != nil {
		p.respond(id, nil, err.Error())
		return
	}
	if res == nil {
		res = []any{}
	}
	p.respond(id, res, "")
}

func (p *proc) handleKV(m msg) {
	st := p.m.store
	id := p.man.ID
	key := jsonStr(m.P, "key")
	if m.M != "kv.keys" && (key == "" || len(key) > maxStorageKey) {
		p.respond(m.ID, nil, "некорректный ключ")
		return
	}
	switch m.M {
	case "kv.get":
		v, ok, err := st.KVGet(id, key)
		if err != nil {
			p.respond(m.ID, nil, "ошибка чтения")
			return
		}
		p.respond(m.ID, map[string]any{"found": ok, "value": v}, "")
	case "kv.set":
		var kv struct {
			Value *string `json:"value"`
		}
		if json.Unmarshal(m.P, &kv) != nil || kv.Value == nil {
			p.respond(m.ID, nil, "значение должно быть строкой")
			return
		}
		v := *kv.Value
		if len(v) > maxStorageValue {
			p.respond(m.ID, nil, fmt.Sprintf("значение слишком большое (> %d байт)", maxStorageValue))
			return
		}
		if err := st.KVSetLimited(id, key, v, maxStorageKeys); err != nil {
			if strings.Contains(err.Error(), "лимит") {
				p.respond(m.ID, nil, fmt.Sprintf("превышен лимит ключей (%d)", maxStorageKeys))
			} else {
				p.respond(m.ID, nil, "ошибка записи")
			}
			return
		}
		p.respond(m.ID, nil, "")
	case "kv.delete":
		if err := st.KVDelete(id, key); err != nil {
			p.respond(m.ID, nil, "ошибка записи")
			return
		}
		p.respond(m.ID, nil, "")
	case "kv.keys":
		ks, err := st.KVKeys(id)
		if err != nil {
			p.respond(m.ID, nil, "ошибка чтения")
			return
		}
		if ks == nil {
			ks = []string{}
		}
		p.respond(m.ID, ks, "")
	}
}

func (p *proc) doLog(level, msg string) {
	switch level {
	case "info", "warn", "error":
	default:
		level = "info"
	}
	if !p.allow(&p.logOut, maxLogPerSecond) {
		return
	}
	p.m.logPlugin(p.man.ID, level, msg)
}

func (p *proc) registerTab(id, title string) {
	if !uiIDRe.MatchString(id) || title == "" || utf8.RuneCountInString(title) > 100 {
		return
	}
	p.tmu.Lock()
	defer p.tmu.Unlock()
	for i := range p.tabs {
		if p.tabs[i].ID == id {
			p.tabs[i].Title = title
			return
		}
	}
	if len(p.tabs) >= maxTabs {
		return
	}
	p.tabs = append(p.tabs, TabInfo{PluginID: p.man.ID, ID: id, Title: title})
	sortTabs(p.tabs)
}

func (p *proc) hasTab(id string) bool {
	p.tmu.RLock()
	defer p.tmu.RUnlock()
	for _, t := range p.tabs {
		if t.ID == id {
			return true
		}
	}
	return false
}

func (p *proc) tabList() []TabInfo {
	p.tmu.RLock()
	defer p.tmu.RUnlock()
	return append([]TabInfo(nil), p.tabs...)
}

func sortTabs(t []TabInfo) {
	for i := 1; i < len(t); i++ {
		for j := i; j > 0 && t[j].ID < t[j-1].ID; j-- {
			t[j], t[j-1] = t[j-1], t[j]
		}
	}
}

func (p *proc) doNotify(text string) {
	if !p.allow(&p.notifyOut, maxNotifyPerSec) {
		return
	}
	text = p.m.redactFor(p.man.ID, text)
	if utf8.RuneCountInString(text) > 500 {
		text = string([]rune(text)[:500])
	}
	p.m.emitUI(UIEvent{PluginID: p.man.ID, Kind: "notify", Text: text})
	p.m.dispatch(Event{Type: "plugin_notify", Data: map[string]string{"pluginId": p.man.ID, "text": text}}, p.man.ID)
}

// secWindow считает вызовы в пределах календарной секунды.
type secWindow struct {
	sec int64
	n   int
}

// allow учитывает вызов в w; false — за эту секунду их уже было limit.
func (p *proc) allow(w *secWindow, limit int) bool {
	now := time.Now().Unix()
	p.rlMu.Lock()
	defer p.rlMu.Unlock()
	if w.sec != now {
		w.sec, w.n = now, 0
	}
	w.n++
	return w.n <= limit
}

// queueRefresh отмечает, что refresh вкладки ждёт в очереди; false — такой уже ждёт (он выполнится позже этого
// вызова и покажет то же самое) или id некорректен.
func (p *proc) queueRefresh(id string) bool {
	if !uiIDRe.MatchString(id) {
		return false
	}
	p.rlMu.Lock()
	defer p.rlMu.Unlock()
	if p.refreshQueued[id] {
		return false
	}
	p.refreshQueued[id] = true
	return true
}

func (p *proc) unqueueRefresh(id string) {
	p.rlMu.Lock()
	delete(p.refreshQueued, id)
	p.rlMu.Unlock()
}

// doRefresh схлопывает refresh: не чаще 2 раз в секунду на вкладку.
func (p *proc) doRefresh(id string) {
	if !uiIDRe.MatchString(id) || !p.hasTab(id) {
		return
	}
	const gap = 500 * time.Millisecond
	p.rlMu.Lock()
	since := time.Since(p.refreshLast[id])
	if since >= gap {
		p.refreshLast[id] = time.Now()
		p.rlMu.Unlock()
		p.m.emitUI(UIEvent{PluginID: p.man.ID, Kind: "refresh", TabID: id})
		return
	}
	if p.refreshWait[id] {
		p.rlMu.Unlock()
		return
	}
	p.refreshWait[id] = true
	p.rlMu.Unlock()
	time.AfterFunc(gap-since, func() {
		p.rlMu.Lock()
		p.refreshWait[id] = false
		p.refreshLast[id] = time.Now()
		p.rlMu.Unlock()
		if p.alive() {
			p.m.emitUI(UIEvent{PluginID: p.man.ID, Kind: "refresh", TabID: id})
		}
	})
}
