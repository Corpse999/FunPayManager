package plugins

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/dop251/goja"
)

const (
	maxLogMsg       = 2000
	maxLogPerSec    = 50
	maxStorageKey   = 200
	maxStorageValue = 256 * 1024
	maxStorageKeys  = 1000
	maxTimers       = 100
	maxPending      = 16
	maxSendText     = 2000 // как core.MaxMessageRunes: длиннее FunPay не принимает
	maxReviewText   = 999  // ответ на отзыв: сайт принимает до 1000 символов
	maxJSONSize     = 1 << 20
)

// EventTypes — допустимые типы событий для fpm.on / Dispatch.
var EventTypes = map[string]bool{"message": true, "chats_changed": true, "order": true, "orders_counters": true, "account_status": true,
	"plugin_notify": true}

func (r *runtime) throw(format string, a ...any) {
	panic(r.jsError(fmt.Sprintf(format, a...)))
}

// jsError создаёт обычный JS Error только с текстом (с маскированием секретов).
// NewGoError не используем: он отдаёт в JS Go-значение ошибки (e.value) с доступом через reflection.
func (r *runtime) jsError(msg string) *goja.Object {
	if len(msg) > 1000 {
		msg = strings.ToValidUTF8(msg[:1000], "") + "…"
	}
	o, err := r.vm.New(r.errorCtor, r.vm.ToValue(r.redact(msg)))
	if err != nil {
		panic(err)
	}
	return o
}

func (r *runtime) toJS(v any) (goja.Value, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return r.jsonParse(goja.Undefined(), r.vm.ToValue(string(b)))
}

func (r *runtime) toJSString(s string) (goja.Value, error) {
	return r.jsonParse(goja.Undefined(), r.vm.ToValue(s))
}

// fromJS сериализует JS-значение в JSON. ok=false для undefined/функций.
func (r *runtime) fromJS(v goja.Value, limit int) (string, bool, error) {
	if v == nil || goja.IsUndefined(v) {
		return "", false, nil
	}
	res, err := r.jsonStringify(goja.Undefined(), v)
	if err != nil {
		return "", false, jsErr(err)
	}
	if res == nil || goja.IsUndefined(res) {
		return "", false, nil
	}
	s := res.String()
	if len(s) > limit {
		return "", false, fmt.Errorf("значение слишком большое (> %d байт)", limit)
	}
	return s, true, nil
}

// fn оборачивает Go-функцию: Go-паники превращаются в JS-исключение, а не роняют цикл.
func (r *runtime) fn(f func(call goja.FunctionCall) goja.Value) goja.Value {
	return r.vm.ToValue(func(call goja.FunctionCall) (ret goja.Value) {
		defer func() {
			if rec := recover(); rec != nil {
				switch rec.(type) {
				case goja.Value, *goja.Exception, *goja.InterruptedError, *goja.StackOverflowError:
					panic(rec)
				}
				r.m.log(r.man.ID, "error", fmt.Sprintf("внутренняя ошибка API: %v", rec))
				panic(r.jsError("внутренняя ошибка API"))
			}
		}()
		return f(call)
	})
}

func (r *runtime) argString(call goja.FunctionCall, i int, name string, max int) string {
	v := call.Argument(i)
	if goja.IsUndefined(v) || goja.IsNull(v) {
		r.throw("%s: обязательный аргумент", name)
	}
	s, ok := v.Export().(string)
	if !ok {
		r.throw("%s: ожидалась строка", name)
	}
	if len(s) > max {
		r.throw("%s: слишком длинное значение", name)
	}
	return s
}

func (r *runtime) argFunc(call goja.FunctionCall, i int, name string) goja.Callable {
	f, ok := goja.AssertFunction(call.Argument(i))
	if !ok {
		r.throw("%s: ожидалась функция", name)
	}
	return f
}

func (r *runtime) newObj(parent *goja.Object, name string) *goja.Object {
	o := r.vm.NewObject()
	_ = parent.Set(name, o)
	return o
}

func (r *runtime) freeze(objs ...*goja.Object) {
	f, ok := goja.AssertFunction(r.vm.Get("Object").ToObject(r.vm).Get("freeze"))
	if !ok {
		return
	}
	for _, o := range objs {
		_, _ = f(goja.Undefined(), o)
	}
}

func (r *runtime) installGlobals() {
	vm := r.vm
	m := r.man
	r.limitStrings()
	fpm := vm.NewObject()
	var frozen []*goja.Object
	frozen = append(frozen, fpm)

	pl := r.newObj(fpm, "plugin")
	_ = pl.Set("id", m.ID)
	_ = pl.Set("version", m.Version)
	frozen = append(frozen, pl)

	// --- log ---
	lg := r.newObj(fpm, "log")
	for _, lvl := range []string{"info", "warn", "error"} {
		lvl := lvl
		_ = lg.Set(lvl, r.fn(func(call goja.FunctionCall) goja.Value {
			r.pluginLog(lvl, call.Arguments)
			return goja.Undefined()
		}))
	}
	frozen = append(frozen, lg)

	// --- settings ---
	st := r.newObj(fpm, "settings")
	_ = st.Set("get", r.fn(func(call goja.FunctionCall) goja.Value {
		key := r.argString(call, 0, "key", 100)
		v, ok := r.settings[key]
		if !ok {
			return goja.Undefined()
		}
		jv, err := r.toJS(v)
		if err != nil {
			r.throw("settings: %v", err)
		}
		return jv
	}))
	_ = st.Set("all", r.fn(func(call goja.FunctionCall) goja.Value {
		jv, err := r.toJS(r.settings)
		if err != nil {
			r.throw("settings: %v", err)
		}
		return jv
	}))
	frozen = append(frozen, st)
	_ = fpm.Set("onSettingsChanged", r.fn(func(call goja.FunctionCall) goja.Value {
		if len(r.settingsCbs) >= 20 {
			r.throw("слишком много обработчиков")
		}
		r.settingsCbs = append(r.settingsCbs, r.argFunc(call, 0, "handler"))
		return goja.Undefined()
	}))

	if m.Has(PermEvents) {
		_ = fpm.Set("on", r.fn(func(call goja.FunctionCall) goja.Value {
			typ := r.argString(call, 0, "type", 64)
			if !EventTypes[typ] {
				r.throw("неизвестный тип события %q", typ)
			}
			cb := r.argFunc(call, 1, "handler")
			if len(r.handlers[typ]) >= 20 {
				r.throw("слишком много обработчиков")
			}
			r.handlers[typ] = append(r.handlers[typ], cb)
			r.m.notify("subscribe", map[string]string{"type": typ})
			return goja.Undefined()
		}))
	}
	if m.Has(PermActions) {
		frozen = append(frozen, r.installActions(fpm)...)
	}
	if m.Has(PermStorage) {
		frozen = append(frozen, r.installStorage(fpm))
	}
	if m.Has(PermUI) {
		frozen = append(frozen, r.installUI(fpm))
	}
	if m.Has(PermNet) {
		frozen = append(frozen, r.installNet(fpm))
	}
	if m.Has(PermFS) {
		frozen = append(frozen, r.installFS(fpm))
	}
	r.freeze(frozen...)
	_ = vm.GlobalObject().DefineDataProperty("fpm", fpm, goja.FLAG_FALSE, goja.FLAG_FALSE, goja.FLAG_TRUE)

	// --- таймеры ---
	_ = vm.Set("setTimeout", r.fn(func(call goja.FunctionCall) goja.Value {
		cb := r.argFunc(call, 0, "callback")
		delay := call.Argument(1).ToFloat()
		if math.IsNaN(delay) || delay < 0 {
			delay = 0
		}
		if delay > 24*3600*1000 {
			delay = 24 * 3600 * 1000
		}
		var args []goja.Value
		if len(call.Arguments) > 2 {
			args = append(args, call.Arguments[2:]...)
		}
		r.timerMu.Lock()
		if len(r.timers) >= maxTimers {
			r.timerMu.Unlock()
			r.throw("слишком много таймеров")
		}
		r.nextTimer++
		id := r.nextTimer
		r.timers[id] = time.AfterFunc(time.Duration(delay)*time.Millisecond, func() {
			if !r.trySubmit("setTimeout", func() error {
				r.timerMu.Lock()
				_, ok := r.timers[id]
				delete(r.timers, id)
				r.timerMu.Unlock()
				if !ok {
					return nil
				}
				_, err := cb(goja.Undefined(), args...)
				return err
			}) {
				// очередь полна: callback потерян, освобождаем слот таймера
				r.timerMu.Lock()
				delete(r.timers, id)
				r.timerMu.Unlock()
			}
		})
		r.timerMu.Unlock()
		return vm.ToValue(id)
	}))
	_ = vm.Set("clearTimeout", r.fn(func(call goja.FunctionCall) goja.Value {
		id := int(call.Argument(0).ToInteger())
		r.timerMu.Lock()
		if t, ok := r.timers[id]; ok {
			t.Stop()
			delete(r.timers, id)
		}
		r.timerMu.Unlock()
		return goja.Undefined()
	}))
}

func (r *runtime) pluginLog(level string, args []goja.Value) {
	parts := make([]string, 0, len(args))
	for _, a := range args {
		if s, ok := a.Export().(string); ok {
			parts = append(parts, s)
			continue
		}
		if js, ok, err := r.fromJS(a, maxLogMsg*2); err == nil && ok {
			parts = append(parts, js)
		} else {
			parts = append(parts, a.String())
		}
	}
	msg := r.redact(strings.Join(parts, " "))
	if len(msg) > maxLogMsg {
		msg = strings.ToValidUTF8(msg[:maxLogMsg], "") + "…"
	}
	r.m.log(r.man.ID, level, msg)
}

// async оформляет работу в горутине как Promise. build вызывается уже в горутине плагина.
func (r *runtime) async(work func(ctx context.Context) (func() (goja.Value, error), error)) goja.Value {
	if r.pending.Load() >= maxPending {
		r.throw("слишком много одновременных запросов")
	}
	r.pending.Add(1)
	p, resolve, reject := r.vm.NewPromise()
	go func() {
		defer r.pending.Add(-1)
		var build func() (goja.Value, error)
		var err error
		func() {
			defer func() {
				if rec := recover(); rec != nil {
					r.m.log(r.man.ID, "error", fmt.Sprintf("паника в асинхронном вызове: %v", rec))
					err = errors.New("внутренняя ошибка")
				}
			}()
			build, err = work(r.ctx)
		}()
		r.enqueueWait(func() {
			if gerr := r.guarded(func() error {
				if err != nil {
					return reject(r.jsError(err.Error()))
				}
				v, e := build()
				if e != nil {
					return reject(r.jsError(e.Error()))
				}
				return resolve(v)
			}); gerr != nil {
				r.m.log(r.man.ID, "error", "promise: "+jsErr(gerr).Error())
			}
		})
	}()
	return r.vm.ToValue(p)
}

// jsonResult строит функцию, превращающую Go-значение в чистый JS-объект (через JSON).
func (r *runtime) jsonResult(v any) (func() (goja.Value, error), error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("результат не сериализуется: %w", err)
	}
	if len(b) > 8*maxJSONSize {
		return nil, errors.New("результат слишком большой")
	}
	s := string(b)
	return func() (goja.Value, error) { return r.toJSString(s) }, nil
}

func (r *runtime) argAccountID(call goja.FunctionCall) string {
	return r.argString(call, 0, "accountId", 100)
}

// rpcJSON вызывает метод родителя и возвращает ответ как JS-значение (через JSON).
func (r *runtime) rpcJSON(method string, params any) (goja.Value, error) {
	raw, err := r.m.rpc(method, params)
	if err != nil {
		return nil, err
	}
	if len(raw) == 0 {
		return goja.Undefined(), nil
	}
	return r.toJSString(string(raw))
}

func (r *runtime) installActions(fpm *goja.Object) []*goja.Object {
	acc := r.newObj(fpm, "accounts")
	_ = acc.Set("list", r.fn(func(call goja.FunctionCall) goja.Value {
		v, err := r.rpcJSON("accounts.list", nil)
		if err != nil {
			r.throw("%s", err.Error())
		}
		return v
	}))
	asyncJSON := func(method string, params any) goja.Value {
		return r.async(func(ctx context.Context) (func() (goja.Value, error), error) {
			raw, err := r.m.rpc(method, params)
			if err != nil {
				return nil, err
			}
			s := string(raw)
			return func() (goja.Value, error) { return r.toJSString(s) }, nil
		})
	}
	chats := r.newObj(fpm, "chats")
	_ = chats.Set("send", r.fn(func(call goja.FunctionCall) goja.Value {
		accID := r.argAccountID(call)
		cv := call.Argument(1)
		f := cv.ToFloat()
		if goja.IsUndefined(cv) || goja.IsNull(cv) || f != math.Trunc(f) || f <= 0 || f > 1<<53 {
			r.throw("chatId: ожидалось положительное целое число")
		}
		chatID := int64(f)
		text := r.argString(call, 2, "text", 4*maxSendText)
		if strings.TrimSpace(text) == "" || utf8.RuneCountInString(text) > maxSendText {
			r.throw("text: пустой или длиннее %d символов", maxSendText)
		}
		return r.async(func(ctx context.Context) (func() (goja.Value, error), error) {
			if _, err := r.m.rpc("chats.send", map[string]any{"accountId": accID, "chatId": chatID, "text": text}); err != nil {
				return nil, err
			}
			return func() (goja.Value, error) { return goja.Undefined(), nil }, nil
		})
	}))
	_ = chats.Set("list", r.fn(func(call goja.FunctionCall) goja.Value {
		return asyncJSON("chats.list", map[string]any{"accountId": r.argAccountID(call)})
	}))
	orders := r.newObj(fpm, "orders")
	_ = orders.Set("review", r.fn(func(call goja.FunctionCall) goja.Value {
		accID := r.argAccountID(call)
		orderID := strings.TrimPrefix(r.argString(call, 1, "orderId", 64), "#")
		if !validOrderID(orderID) {
			r.throw("orderId: ожидался номер заказа FunPay")
		}
		return asyncJSON("orders.review", map[string]any{"accountId": accID, "orderId": orderID})
	}))
	_ = orders.Set("replyReview", r.fn(func(call goja.FunctionCall) goja.Value {
		accID := r.argAccountID(call)
		orderID := strings.TrimPrefix(r.argString(call, 1, "orderId", 64), "#")
		if !validOrderID(orderID) {
			r.throw("orderId: ожидался номер заказа FunPay")
		}
		text := r.argString(call, 2, "text", 4*maxReviewText)
		if strings.TrimSpace(text) == "" || utf8.RuneCountInString(text) > maxReviewText {
			r.throw("text: пустой или длиннее %d символов", maxReviewText)
		}
		return r.async(func(ctx context.Context) (func() (goja.Value, error), error) {
			if _, err := r.m.rpc("orders.replyReview", map[string]any{"accountId": accID, "orderId": orderID, "text": text}); err != nil {
				return nil, err
			}
			return func() (goja.Value, error) { return goja.Undefined(), nil }, nil
		})
	}))
	lots := r.newObj(fpm, "lots")
	_ = lots.Set("list", r.fn(func(call goja.FunctionCall) goja.Value {
		return asyncJSON("lots.list", map[string]any{"accountId": r.argAccountID(call)})
	}))
	return []*goja.Object{acc, chats, orders, lots}
}

func (r *runtime) installStorage(fpm *goja.Object) *goja.Object {
	so := r.newObj(fpm, "storage")
	key := func(call goja.FunctionCall) string {
		k := r.argString(call, 0, "key", maxStorageKey)
		if k == "" {
			r.throw("key: пустой ключ")
		}
		return k
	}
	_ = so.Set("get", r.fn(func(call goja.FunctionCall) goja.Value {
		k := key(call)
		raw, err := r.m.rpc("kv.get", map[string]string{"key": k})
		if err != nil {
			r.throw("storage: ошибка чтения")
		}
		var res struct {
			Found bool   `json:"found"`
			Value string `json:"value"`
		}
		if json.Unmarshal(raw, &res) != nil || !res.Found {
			return goja.Undefined()
		}
		jv, err := r.toJSString(res.Value)
		if err != nil {
			return goja.Undefined()
		}
		return jv
	}))
	_ = so.Set("set", r.fn(func(call goja.FunctionCall) goja.Value {
		k := key(call)
		js, ok, err := r.fromJS(call.Argument(1), maxStorageValue)
		if err != nil {
			r.throw("storage.set: %v", err)
		}
		if !ok {
			r.throw("storage.set: значение не сериализуется в JSON")
		}
		if _, err := r.m.rpc("kv.set", map[string]string{"key": k, "value": js}); err != nil {
			r.throw("storage.set: %s", err.Error())
		}
		return goja.Undefined()
	}))
	_ = so.Set("delete", r.fn(func(call goja.FunctionCall) goja.Value {
		if _, err := r.m.rpc("kv.delete", map[string]string{"key": key(call)}); err != nil {
			r.throw("storage.delete: ошибка записи")
		}
		return goja.Undefined()
	}))
	_ = so.Set("keys", r.fn(func(call goja.FunctionCall) goja.Value {
		v, err := r.rpcJSON("kv.keys", nil)
		if err != nil {
			r.throw("storage.keys: ошибка чтения")
		}
		return v
	}))
	return so
}

const maxStringBytes = 32 * 1024 * 1024

// limitStrings ограничивает String.prototype.repeat/padStart/padEnd: одной операцией
// нельзя выделить сотни мегабайт. Остальное ограничивают лимиты процесса-хоста (limitOwnMemory) и сторож родителя (limiter).
func (r *runtime) limitStrings() {
	vm := r.vm
	proto := vm.Get("String").ToObject(vm).Get("prototype").ToObject(vm)
	for _, name := range []string{"repeat", "padStart", "padEnd"} {
		name := name
		orig, ok := goja.AssertFunction(proto.Get(name))
		if !ok {
			continue
		}
		_ = proto.Set(name, vm.ToValue(func(call goja.FunctionCall) goja.Value {
			s := call.This.String()
			n := call.Argument(0).ToFloat()
			var size float64
			if name == "repeat" {
				size = float64(len(s)) * n
			} else {
				size = n * 2
			}
			if size > maxStringBytes {
				panic(vm.NewTypeError("слишком длинная строка"))
			}
			v, err := orig(call.This, call.Arguments...)
			if err != nil {
				panic(err)
			}
			return v
		}))
	}
}
