package plugins

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dlclark/regexp2/v2"
	"github.com/dop251/goja"
)

// regexTimeout — предел одного поиска по регулярному выражению. Interrupt останавливает JS, но не уже идущий
// поиск: без предела тяжёлое выражение и подобранный текст сообщения заняли бы поток плагина навсегда.
const regexTimeout = time.Second

func init() { regexp2.DefaultMatchTimeout = regexTimeout }

var errQueueFull = errors.New("очередь плагина переполнена")

// runtime — один плагин: свой goja.Runtime, который трогает только горутина loop().
type runtime struct {
	m    *rtEnv
	man  Manifest
	root string // <dir>/<id>

	vm     *goja.Runtime
	tasks  chan func()
	prio   chan func() // renderTab/tabAction: обслуживаются раньше очереди событий
	stop   chan struct{}
	done   chan struct{}
	ctx    context.Context
	cancel context.CancelFunc

	stopOnce sync.Once

	// ниже — только из горутины loop (после старта)
	errorCtor     goja.Value
	jsonParse     goja.Callable
	jsonStringify goja.Callable
	drain         *goja.Program
	handlers      map[string][]goja.Callable
	settingsCbs   []goja.Callable
	tabs          map[string]*tabDef
	tabOrder      []string
	actionHandler goja.Callable
	timerMu       sync.Mutex
	timers        map[int]*time.Timer
	nextTimer     int
	settings      map[string]any

	// доступно из других горутин
	pending atomic.Int32 // активные асинхронные host-вызовы

	// настройки: «последнее значение побеждает», доставка без блокировки
	setMu        sync.Mutex
	pendingSet   map[string]any
	setScheduled bool

	secrets []string // значения secret-настроек для маскирования в логах
	secMu   sync.RWMutex
}

type tabDef struct {
	id     string
	title  string
	render goja.Callable
}

func newRuntime(m *rtEnv, man Manifest, root string) *runtime {
	ctx, cancel := context.WithCancel(context.Background())
	return &runtime{
		m: m, man: man, root: root,
		tasks: make(chan func(), m.queueSize),
		prio:  make(chan func(), 16),
		stop:  make(chan struct{}), done: make(chan struct{}),
		ctx: ctx, cancel: cancel,
		handlers: map[string][]goja.Callable{},
		tabs:     map[string]*tabDef{},
		timers:   map[int]*time.Timer{},
	}
}

// start создаёт VM, запускает цикл и выполняет main-файл. Блокируется до завершения загрузки.
func (r *runtime) start() error {
	main, err := safeJoin(r.root, r.man.Main)
	if err != nil {
		return fmt.Errorf("main: %w", err)
	}
	st, err := os.Stat(main)
	if err != nil || st.IsDir() {
		return errors.New("main-файл не найден")
	}
	if st.Size() > maxMainSize {
		return errors.New("main-файл слишком большой")
	}
	src, err := os.ReadFile(main)
	if err != nil {
		return fmt.Errorf("main: %w", err)
	}
	prog, err := goja.Compile(r.man.ID+"/"+r.man.Main, string(src), false)
	if err != nil {
		return fmt.Errorf("компиляция: %w", err)
	}
	if r.settings == nil {
		r.settings = map[string]any{}
	}
	r.refreshSecrets()

	if err := r.setupVM(); err != nil {
		r.close()
		return err
	}
	loaded := make(chan error, 1)
	go r.loop()
	if !r.enqueue(func() { loaded <- r.guardedRun(prog) }) {
		r.close()
		return errQueueFull
	}
	select {
	case err := <-loaded:
		if err != nil {
			r.close()
			return err
		}
		return nil
	case <-time.After(r.m.timeout + 5*time.Second):
		r.close()
		return errors.New("таймаут загрузки плагина")
	}
}

func cryptoRandom() float64 {
	var b [8]byte
	_, _ = rand.Read(b[:]) // ошибки не возвращает
	return float64(binary.LittleEndian.Uint64(b[:])>>11) / (1 << 53)
}

// setupVM создаёт VM и объект fpm до запуска цикла (JS ещё не исполняется).
func (r *runtime) setupVM() error {
	vm := goja.New()
	r.vm = vm
	vm.SetMaxCallStackSize(512)
	vm.SetRandSource(cryptoRandom) // из Math.random плагины делают коды и токены
	r.errorCtor = vm.Get("Error")
	jsonObj := vm.Get("JSON").ToObject(vm)
	var ok bool
	if r.jsonParse, ok = goja.AssertFunction(jsonObj.Get("parse")); !ok {
		return errors.New("JSON.parse недоступен")
	}
	if r.jsonStringify, ok = goja.AssertFunction(jsonObj.Get("stringify")); !ok {
		return errors.New("JSON.stringify недоступен")
	}
	r.drain = goja.MustCompile("drain", "0", false)
	// В goja нет require, process, fs, fetch и т.п.: доступно только то, что мы добавим сами.
	r.installGlobals()
	return nil
}

func (r *runtime) guardedRun(prog *goja.Program) error {
	if err := r.guarded(func() error { _, e := r.vm.RunProgram(prog); return e }); err != nil {
		return fmt.Errorf("выполнение: %w", jsErr(err))
	}
	return nil
}

func jsErr(err error) error {
	var ex *goja.Exception
	if errors.As(err, &ex) {
		return errors.New(ex.String())
	}
	var ie *goja.InterruptedError
	if errors.As(err, &ie) {
		return errors.New("прервано: превышено время выполнения")
	}
	return err
}

// loop — единственная горутина, работающая с vm.
func (r *runtime) loop() {
	defer close(r.done)
	for {
		// приоритетные задачи (UI) не ждут хвоста событий
		select {
		case <-r.stop:
			return
		case f := <-r.prio:
			f()
			continue
		default:
		}
		select {
		case <-r.stop:
			return
		case f := <-r.prio:
			f()
		case f := <-r.tasks:
			select {
			case <-r.stop:
				return
			default:
			}
			f()
		}
	}
}

// guarded выполняет f с контролем времени и перехватом паник. Только из горутины loop.
func (r *runtime) guarded(f func() error) (err error) {
	var mu sync.Mutex
	finished := false
	t := time.AfterFunc(r.m.timeout, func() {
		mu.Lock()
		defer mu.Unlock()
		if !finished {
			r.vm.Interrupt("timeout")
		}
	})
	defer func() {
		if rec := recover(); rec != nil {
			err = fmt.Errorf("паника: %v", rec)
		}
		t.Stop()
		mu.Lock()
		finished = true
		mu.Unlock()
		r.vm.ClearInterrupt()
	}()
	err = f()
	if err == nil {
		// Гарантируем исполнение очереди промисов, если resolve вызывался вне JS-кода.
		_, err = r.vm.RunProgram(r.drain)
	}
	return err
}

// enqueue ставит задачу в очередь без блокировки.
func (r *runtime) enqueue(f func()) bool {
	select {
	case <-r.stop:
		return false
	default:
	}
	select {
	case r.tasks <- f:
		return true
	default:
		return false
	}
}

// enqueueWait блокируется, пока в очереди нет места или плагин не остановлен.
func (r *runtime) enqueueWait(f func()) bool {
	select {
	case r.tasks <- f:
		return true
	case <-r.stop:
		return false
	}
}

// run выполняет f в горутине плагина и ждёт результата.
func (r *runtime) run(f func() error) error {
	res := make(chan error, 1)
	task := func() { res <- r.guarded(f) }
	select {
	case <-r.stop:
		return errors.New("плагин остановлен")
	default:
	}
	select {
	case r.prio <- task:
	default:
		return errQueueFull
	}
	select {
	case err := <-res:
		return jsErr(err)
	case <-r.done:
		return errors.New("плагин остановлен")
	case <-time.After(r.m.timeout + 5*time.Second): // строго меньше таймаута родителя для kill-запросов
		return errors.New("таймаут ожидания плагина")
	}
}

// trySubmit — «выстрелил и забыл»: ошибки пишутся в журнал. false, если очередь полна.
func (r *runtime) trySubmit(what string, f func() error) bool {
	ok := r.enqueue(func() {
		if err := r.guarded(f); err != nil {
			r.m.log(r.man.ID, "error", what+": "+jsErr(err).Error())
		}
	})
	if !ok {
		r.m.log(r.man.ID, "warn", what+": "+errQueueFull.Error()+", задача пропущена")
	}
	return ok
}

func (r *runtime) close() {
	r.stopOnce.Do(func() {
		r.cancel()
		close(r.stop)
		if r.vm != nil {
			r.vm.Interrupt("closing")
		}
		r.timerMu.Lock()
		for _, t := range r.timers {
			t.Stop()
		}
		r.timerMu.Unlock()
	})
	select {
	case <-r.done:
	case <-time.After(3 * time.Second):
	}
}

func (r *runtime) setSettings(s map[string]any) {
	cp := map[string]any{}
	for k, v := range s {
		cp[k] = v
	}
	r.setMu.Lock()
	r.pendingSet = cp // последнее значение побеждает
	if r.setScheduled {
		r.setMu.Unlock()
		return
	}
	r.setScheduled = true
	r.setMu.Unlock()
	task := func() {
		r.setMu.Lock()
		v := r.pendingSet
		r.pendingSet = nil
		r.setScheduled = false
		r.setMu.Unlock()
		if v == nil {
			return
		}
		r.settings = v
		r.refreshSecrets()
		r.callSettingsCbs()
	}
	if !r.enqueue(task) {
		go r.enqueueWait(task) // не блокируем вызывающего (GUI)
	}
}

func (r *runtime) refreshSecrets() {
	sec := secretValues(r.man, r.settings)
	r.secMu.Lock()
	// прежние значения остаются маскируемыми: плагин их уже знает
	for _, old := range r.secrets {
		dup := false
		for _, s := range sec {
			if s == old {
				dup = true
				break
			}
		}
		if !dup {
			sec = append(sec, old)
		}
	}
	if len(sec) > maxRememberedSecrets {
		sec = sec[:maxRememberedSecrets]
	}
	r.secrets = sec
	r.secMu.Unlock()
}

func (r *runtime) redact(s string) string {
	r.secMu.RLock()
	defer r.secMu.RUnlock()
	return redactSecrets(s, r.secrets)
}

func (r *runtime) callSettingsCbs() {
	if len(r.settingsCbs) == 0 {
		return
	}
	cbs := append([]goja.Callable(nil), r.settingsCbs...)
	if err := r.guarded(func() error {
		v, err := r.toJS(r.settings)
		if err != nil {
			return err
		}
		for _, cb := range cbs {
			if _, err := cb(goja.Undefined(), v); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		r.m.log(r.man.ID, "error", "onSettingsChanged: "+jsErr(err).Error())
	}
}

// deliver доставляет событие (payload — готовый JSON {type,accountId,data}) обработчикам.
func (r *runtime) deliver(typ, payload string) {
	ok := r.enqueue(func() {
		cbs := append([]goja.Callable(nil), r.handlers[typ]...)
		for _, cb := range cbs {
			err := r.guarded(func() error {
				ev, err := r.toJSString(payload)
				if err != nil {
					return err
				}
				_, err = cb(goja.Undefined(), ev)
				return err
			})
			if err != nil {
				r.m.log(r.man.ID, "error", "обработчик "+typ+": "+jsErr(err).Error())
			}
		}
	})
	if !ok {
		r.m.log(r.man.ID, "warn", "событие "+typ+" пропущено: "+errQueueFull.Error())
	}
}
