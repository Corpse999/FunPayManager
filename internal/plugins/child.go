package plugins

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/dop251/goja"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// rtEnv — окружение runtime плагина: всё, что нужно JS-API от «внешнего мира».
// В дочернем процессе всё это — вызовы родителю по протоколу.
type rtEnv struct {
	timeout   time.Duration
	queueSize int
	pluginID  string

	callFn   func(method string, params any, timeout time.Duration) (json.RawMessage, error)
	notifyFn func(method string, params any)

	allowIP func(net.IP) bool
	tlsConf *tls.Config

	// redactFn маскирует значения secret-настроек в любом тексте, уходящем родителю
	// (журнал, тексты ошибок); задаётся до запуска кода плагина.
	redactFn func(string) string

	trMu   sync.Mutex
	httpTr *http.Transport
}

func (e *rtEnv) rpc(method string, params any) (json.RawMessage, error) {
	return e.callFn(method, params, 60*time.Second)
}

func (e *rtEnv) notify(method string, params any) { e.notifyFn(method, params) }

func (e *rtEnv) log(_ string, level, msg string) {
	msg = clipText(e.redact(msg)) // текст исключения плагина может быть любой длины
	e.notify("log", map[string]string{"level": level, "msg": msg})
}

func (e *rtEnv) redact(s string) string {
	if e.redactFn == nil {
		return s
	}
	return e.redactFn(s)
}

// MaybeRunHost: если процесс запущен с флагом HostFlag, выполняет цикл хоста плагина и
// завершает процесс (os.Exit). Иначе возвращает false. Вызывать в самом начале main().
func MaybeRunHost() bool {
	if len(os.Args) > 1 && os.Args[1] == HostFlag {
		out := os.Stdout
		os.Stdout = os.Stderr // случайный вывод не должен ломать протокол
		os.Exit(runHost(os.Stdin, out))
	}
	return false
}

type hostChild struct {
	out    lockedWriter
	nextID atomic.Int64
	pmu    sync.Mutex
	pend   map[int64]chan msg
	closed bool
	env    *rtEnv
	rt     *runtime
}

func runHost(in io.Reader, out io.Writer) int {
	h := &hostChild{out: lockedWriter{w: out}, pend: map[int64]chan msg{}}
	err := readLines(in, maxLine, func(line []byte) error {
		m, err := decodeMsg(line)
		if err != nil {
			return err
		}
		return h.handle(m)
	})
	h.failPending()
	if h.rt != nil {
		h.rt.close()
	}
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, errShutdown) {
		fmt.Fprintln(os.Stderr, "plugin host:", err)
		return 3
	}
	return 0
}

var errShutdown = errors.New("shutdown")

func (h *hostChild) failPending() {
	h.pmu.Lock()
	h.closed = true
	for id, ch := range h.pend {
		ch <- msg{Re: id, E: "соединение с приложением закрыто"}
		delete(h.pend, id)
	}
	h.pmu.Unlock()
}

func (h *hostChild) send(m msg) {
	b, err := encodeMsg(m)
	if err != nil {
		if m.Re != 0 {
			b, _ = encodeMsg(msg{Re: m.Re, E: "ответ слишком большой"})
		} else {
			return
		}
	}
	_ = h.out.writeLine(b)
}

func (h *hostChild) call(method string, params any, timeout time.Duration) (json.RawMessage, error) {
	p, err := json.Marshal(params)
	if err != nil {
		return nil, err
	}
	if params == nil {
		p = nil
	}
	id := h.nextID.Add(1)
	ch := make(chan msg, 1)
	h.pmu.Lock()
	if h.closed {
		h.pmu.Unlock()
		return nil, errors.New("соединение с приложением закрыто")
	}
	h.pend[id] = ch
	h.pmu.Unlock()
	b, err := encodeMsg(msg{ID: id, M: method, P: p})
	if err == nil {
		err = h.out.writeLine(b)
	}
	if err != nil {
		h.pmu.Lock()
		delete(h.pend, id)
		h.pmu.Unlock()
		return nil, err
	}
	select {
	case r := <-ch:
		if r.E != "" {
			return nil, errors.New(r.E)
		}
		return r.P, nil
	case <-time.After(timeout):
		h.pmu.Lock()
		delete(h.pend, id)
		h.pmu.Unlock()
		return nil, errors.New("таймаут ответа приложения")
	}
}

func (h *hostChild) notify(method string, params any) {
	p, err := json.Marshal(params)
	if err != nil {
		return
	}
	h.send(msg{M: method, P: p})
}

func (h *hostChild) handle(m msg) error {
	if m.Re != 0 {
		h.pmu.Lock()
		ch := h.pend[m.Re]
		delete(h.pend, m.Re)
		h.pmu.Unlock()
		if ch != nil {
			ch <- m
		}
		return nil
	}
	if m.M != "init" && h.rt == nil {
		return errors.New("сообщение до init")
	}
	switch m.M {
	case "init":
		if h.rt != nil {
			return errors.New("повторный init")
		}
		var im initMsg
		if err := json.Unmarshal(m.P, &im); err != nil {
			return err
		}
		limitOwnMemory(im.MemoryLimit) // до любого кода плагина
		h.env = &rtEnv{
			timeout: time.Duration(im.TimeoutMs) * time.Millisecond, queueSize: im.QueueSize, pluginID: im.Manifest.ID,
			callFn: h.call, notifyFn: h.notify,
		}
		if h.env.timeout <= 0 {
			h.env.timeout = 5 * time.Second
		}
		if h.env.queueSize <= 0 {
			h.env.queueSize = 256
		}
		if im.TestAllowLoopback {
			h.env.allowIP = func(ip net.IP) bool { return ip.IsLoopback() }
		}
		if im.TestRootPEM != "" {
			pool := x509.NewCertPool()
			pool.AppendCertsFromPEM([]byte(im.TestRootPEM))
			h.env.tlsConf = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
		}
		if err := im.Manifest.validate(im.Manifest.ID); err != nil {
			h.send(msg{Re: m.ID, E: err.Error()})
			return errShutdown
		}
		rt := newRuntime(h.env, im.Manifest, im.Root)
		rt.settings = im.Settings
		rt.refreshSecrets()
		h.env.redactFn = rt.redact
		h.rt = rt
		go func() {
			if err := rt.start(); err != nil {
				h.send(msg{Re: m.ID, E: rt.redact(err.Error())})
				time.Sleep(100 * time.Millisecond)
				os.Exit(0)
			}
			h.send(msg{Re: m.ID})
		}()
	case "event":
		var e struct {
			Type    string `json:"type"`
			Payload string `json:"payload"`
		}
		if err := json.Unmarshal(m.P, &e); err != nil {
			return nil
		}
		h.rt.deliver(e.Type, e.Payload)
	case "settings":
		var s map[string]any
		if json.Unmarshal(m.P, &s) == nil {
			h.rt.setSettings(s)
		}
	case "renderTab":
		var a struct {
			TabID string `json:"tabId"`
		}
		_ = json.Unmarshal(m.P, &a)
		go func() {
			js, err := h.rt.renderTab(a.TabID)
			if err != nil {
				h.send(msg{Re: m.ID, E: h.rt.redact(err.Error())})
				return
			}
			h.send(msg{Re: m.ID, P: json.RawMessage(js)})
		}()
	case "tabAction":
		var a struct {
			TabID    string `json:"tabId"`
			ActionID string `json:"actionId"`
			Values   any    `json:"values"`
		}
		_ = json.Unmarshal(m.P, &a)
		go func() {
			if err := h.rt.tabAction(m.P); err != nil {
				h.send(msg{Re: m.ID, E: h.rt.redact(err.Error())})
				return
			}
			h.send(msg{Re: m.ID})
		}()
	case "ping":
		h.send(msg{Re: m.ID})
	case "shutdown":
		return errShutdown
	default:
		return fmt.Errorf("неизвестный метод %q", strings.TrimSpace(m.M))
	}
	return nil
}

// renderTab вызывает render вкладки; возвращает JSON дерева (проверка — на стороне родителя).
func (r *runtime) renderTab(tabID string) (string, error) {
	var out string
	err := r.run(func() error {
		t := r.tabs[tabID]
		if t == nil {
			return fmt.Errorf("вкладка %q не найдена", tabID)
		}
		v, err := t.render(goja.Undefined())
		if err != nil {
			return err
		}
		js, ok, err := r.fromJS(v, maxUITree)
		if err != nil {
			return err
		}
		if !ok {
			return errors.New("render вернул не JSON-значение")
		}
		out = js
		return nil
	})
	return out, err
}

// tabAction вызывает fpm.ui.onAction; payload — JSON {tabId, actionId, values}.
func (r *runtime) tabAction(payload []byte) error {
	var a struct {
		TabID string `json:"tabId"`
	}
	_ = json.Unmarshal(payload, &a)
	return r.run(func() error {
		if r.tabs[a.TabID] == nil {
			return fmt.Errorf("вкладка %q не найдена", a.TabID)
		}
		if r.actionHandler == nil {
			return errors.New("плагин не зарегистрировал fpm.ui.onAction")
		}
		arg, err := r.toJSString(string(payload))
		if err != nil {
			return err
		}
		_, err = r.actionHandler(goja.Undefined(), arg)
		return err
	})
}
