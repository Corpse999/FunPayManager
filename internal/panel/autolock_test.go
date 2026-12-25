package panel

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"funpay-manager/internal/core"
	"funpay-manager/internal/nodeapi"
)

// fakeClock — часы, которые идут только по команде теста.
type fakeClock struct {
	mu  sync.Mutex
	now instant
}

func (c *fakeClock) read() instant {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) add(d time.Duration) { c.shift(d, d) }

// shift сдвигает монотонный таймер и часы по отдельности: сон, перевод часов.
func (c *fakeClock) shift(mono, wall time.Duration) {
	c.mu.Lock()
	c.now.mono += int64(mono)
	c.now.wall += int64(wall)
	c.mu.Unlock()
}

// lockEnv — панель с автоблокировкой через minutes минут и управляемыми часами.
// Фоновая проверка срока выключена (раз в час): срок проверяют сами вызовы.
func lockEnv(t *testing.T, minutes int, tune func(*Config)) (*env, *fakeClock) {
	t.Helper()
	clk := &fakeClock{now: instant{mono: int64(time.Hour), wall: 1_800_000_000_000_000_000}}
	e := newEnvWith(t, func(c *Config) {
		c.clock, c.IdleCheck = clk.read, time.Hour
		if tune != nil {
			tune(c)
		}
	})
	st := e.settings()
	st.AutoLockMinutes = minutes
	if err := e.p.SetSettings(st); err != nil {
		t.Fatal(err)
	}
	return e, clk
}

func isLock(full bool) func(emitted) bool {
	return func(e emitted) bool {
		ev, ok := e.data.(LockEvent)
		return e.name == "session:locked" && ok && ev.Full == full
	}
}

func (n *fakeNode) streamCount() int {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.streams
}

func TestIdleSinceCountsSleep(t *testing.T) {
	last := instant{mono: 1000, wall: 5000}
	for name, c := range map[string]struct {
		now  instant
		want time.Duration
	}{
		"обычный ход":                     {instant{1100, 5100}, 100},
		"сон: монотонный таймер стоял":    {instant{1010, 9000}, 4000},
		"часы перевели назад":             {instant{1300, 100}, 300},
		"часы перевели вперёд":            {instant{1001, 6000}, 1000},
		"оба значения назад не бывает <0": {instant{1000, 5000}, 0},
	} {
		if got := idleSince(last, c.now); got != c.want {
			t.Errorf("%s: %d, нужно %d", name, got, c.want)
		}
	}
}

func TestIdleLocksAndKeepsConnection(t *testing.T) {
	e, clk := lockEnv(t, 5, func(c *Config) { c.IdleCheck = 5 * time.Millisecond })
	n := e.addNode("srv")
	n.setAccounts("a1")
	e.waitOnline(n)

	clk.add(5*time.Minute - time.Second)
	time.Sleep(50 * time.Millisecond)
	if !e.p.IsUnlocked() {
		t.Fatal("заблокировано раньше срока")
	}
	clk.add(time.Second)
	e.ev.waitFor(t, "экран пароля", isLock(false)) // без единого вызова: сработала фоновая проверка
	if e.p.IsUnlocked() {
		t.Fatal("IsUnlocked на экране пароля должен быть false")
	}
	if e.p.Activity() {
		t.Fatal("действие не должно снимать экран пароля")
	}
	time.Sleep(50 * time.Millisecond)
	if c := e.ev.count(isLock(false)); c != 1 {
		t.Fatalf("событий блокировки %d, нужно 1", c)
	}
	if err := e.p.Unlock(testPassword); err != nil {
		t.Fatal(err)
	}
	if !e.p.IsUnlocked() {
		t.Fatal("после верного пароля панель должна открыться")
	}
	srv, err := e.p.ListServers()
	if err != nil || len(srv) != 1 || srv[0].State != StateOnline {
		t.Fatalf("серверы после ввода пароля: %+v, %v", srv, err)
	}
	if c := n.streamCount(); c != 1 {
		t.Fatalf("поток событий открывался %d раз, нужно 1", c)
	}
}

// Каждый метод панели, возвращающий ошибку, на экране пароля должен отказать. Новый метод без проверки
// уронит этот тест.
func TestScreenLockBlocksEveryCall(t *testing.T) {
	e, clk := lockEnv(t, 1, nil)
	n := e.addNode("srv")
	n.setAccounts("a1")
	e.waitOnline(n)
	clk.add(time.Minute)
	before := len(n.callsOf(nodeapi.MAccountsList))

	allowed := map[string]bool{"CreateVault": true, "Unlock": true}
	errType := reflect.TypeOf((*error)(nil)).Elem()
	ctxType := reflect.TypeOf((*context.Context)(nil)).Elem()
	v := reflect.ValueOf(e.p)
	checked := 0
	for i := 0; i < v.NumMethod(); i++ {
		name, mt := v.Type().Method(i).Name, v.Method(i).Type()
		if allowed[name] || mt.NumOut() == 0 || mt.Out(mt.NumOut()-1) != errType {
			continue
		}
		args := make([]reflect.Value, mt.NumIn())
		for j := range args {
			if mt.In(j) == ctxType {
				args[j] = reflect.ValueOf(context.Background())
			} else {
				args[j] = reflect.Zero(mt.In(j))
			}
		}
		out := v.Method(i).Call(args)
		err, _ := out[len(out)-1].Interface().(error)
		if !errors.Is(err, core.ErrLocked) {
			t.Errorf("%s на экране пароля вернул %v", name, err)
		}
		checked++
	}
	if checked < 35 {
		t.Fatalf("проверено только %d методов", checked)
	}
	if err := e.p.CreateVault(testPassword); !errors.Is(err, core.ErrVaultExists) {
		t.Fatalf("CreateVault: %v", err)
	}
	if after := len(n.callsOf(nodeapi.MAccountsList)); after != before {
		t.Fatalf("на ноду ушли вызовы: было %d, стало %d", before, after)
	}
}

func TestScreenLockHidesEvents(t *testing.T) {
	e, clk := lockEnv(t, 1, nil)
	n := e.addNode("srv")
	n.setAccounts("a1")
	e.waitOnline(n)
	clk.add(time.Minute)
	// срок уже вышел, но ни одного вызова ещё не было: первым приходит событие
	n.send(nodeapi.EventFP, `{"account_id":"a1","type":"new_message","chat_id":7,"message":{"id":1,"author":"Buyer","text":"секрет"}}`)
	n.send(nodeapi.EventPluginUI, `{"plugin_id":"pl","kind":"notify","text":"секрет"}`)
	e.ev.waitFor(t, "экран пароля", isLock(false))
	time.Sleep(100 * time.Millisecond)
	for _, ev := range e.ev.snapshot() {
		if ev.name == "fp:event" || ev.name == "plugin:ui" {
			t.Fatalf("событие %s ушло в окно на экране пароля", ev.name)
		}
	}
	if err := e.p.Unlock(testPassword); err != nil {
		t.Fatal(err)
	}
	n.send(nodeapi.EventFP, `{"account_id":"a1","type":"chats_changed","chat_id":7}`)
	e.ev.waitFor(t, "событие после ввода пароля", func(x emitted) bool { return x.name == "fp:event" })
}

func TestCallAfterSleepIsRejected(t *testing.T) {
	e, clk := lockEnv(t, 15, nil)
	clk.shift(time.Second, 8*time.Hour) // ноутбук спал, монотонный таймер стоял
	if _, err := e.p.ListTemplates(); !errors.Is(err, core.ErrLocked) {
		t.Fatalf("первый вызов после сна: %v", err)
	}
	if e.ev.count(isLock(false)) != 1 {
		t.Fatal("нет события блокировки")
	}
}

func TestActivityAfterDeadlineLocks(t *testing.T) {
	e, clk := lockEnv(t, 5, nil)
	for i := 0; i < 5; i++ { // действия продлевают сеанс
		clk.add(4 * time.Minute)
		if !e.p.Activity() {
			t.Fatal("действие до срока должно продлевать сеанс")
		}
	}
	clk.add(5 * time.Minute)
	if e.p.Activity() {
		t.Fatal("действие после срока продлило сеанс")
	}
	if e.p.IsUnlocked() || e.p.Activity() {
		t.Fatal("панель должна остаться закрытой")
	}
}

func TestScreenUnlockWrongPasswordLockout(t *testing.T) {
	e, clk := lockEnv(t, 1, nil)
	clk.add(time.Minute)
	for i := 1; i < maxPasswordFails; i++ {
		err := e.p.Unlock("wrong password")
		if err == nil || !strings.Contains(err.Error(), "Неверный мастер-пароль") {
			t.Fatalf("попытка %d: %v", i, err)
		}
		if e.p.current() == nil {
			t.Fatalf("сессия закрыта после %d ошибок", i)
		}
	}
	if err := e.p.Unlock("wrong password"); !errors.Is(err, core.ErrPasswordLockout) {
		t.Fatalf("последняя попытка: %v", err)
	}
	if e.p.current() != nil {
		t.Fatal("сессия должна быть закрыта полностью")
	}
	if e.ev.count(isLock(true)) != 1 {
		t.Fatal("нет события полной блокировки")
	}
	if err := e.p.Unlock(testPassword); err != nil {
		t.Fatalf("полный вход после блокировки: %v", err)
	}
}

func TestScreenLockSharesPasswordCounter(t *testing.T) {
	e, clk := lockEnv(t, 1, nil)
	for i := 0; i < maxPasswordFails-1; i++ {
		if err := e.p.ChangePassword("wrong password", "another password"); err == nil {
			t.Fatal("неверный пароль принят")
		}
	}
	clk.add(time.Minute)
	if err := e.p.Unlock("wrong password"); !errors.Is(err, core.ErrPasswordLockout) {
		t.Fatalf("счётчик не общий: %v", err)
	}
	if err := e.p.Unlock(testPassword); err != nil {
		t.Fatal(err)
	}
	// верный пароль обнуляет счётчик
	for i := 0; i < maxPasswordFails-1; i++ {
		clk.add(time.Minute)
		_ = e.p.Unlock("wrong password")
		if err := e.p.Unlock(testPassword); err != nil {
			t.Fatalf("круг %d: %v", i, err)
		}
	}
}

func TestServerEventsAreNotActivity(t *testing.T) {
	e, clk := lockEnv(t, 5, nil)
	n := e.addNode("srv")
	n.setAccounts("a1")
	e.waitOnline(n)
	clk.add(4 * time.Minute)
	n.send(nodeapi.EventFP, `{"account_id":"a1","type":"chats_changed","chat_id":7}`)
	e.ev.waitFor(t, "событие", func(x emitted) bool { return x.name == "fp:event" })
	if _, err := e.p.ListAccounts(context.Background()); err != nil {
		t.Fatal(err)
	}
	clk.add(time.Minute)
	if e.p.IsUnlocked() {
		t.Fatal("события и вызовы продлили сеанс")
	}
}

func TestNeverDoesNotLock(t *testing.T) {
	e, clk := lockEnv(t, 0, nil)
	clk.add(100 * 24 * time.Hour)
	if !e.p.IsUnlocked() || !e.p.Activity() {
		t.Fatal("автоблокировка выключена, но сработала")
	}
	// включение не засчитывает прошлое бездействие
	st := e.settings()
	st.AutoLockMinutes = 1
	if err := e.p.SetSettings(st); err != nil {
		t.Fatal(err)
	}
	if !e.p.IsUnlocked() {
		t.Fatal("панель закрылась сразу после включения автоблокировки")
	}
}

// Блокировка из-за неверного пароля при его смене приходит событием с причиной: по нему окно отличает её от бездействия.
func TestChangePasswordLockoutEvent(t *testing.T) {
	e, _ := lockEnv(t, 0, nil)
	for i := 0; i < maxPasswordFails; i++ {
		_ = e.p.ChangePassword("wrong password", "another password")
	}
	ev := e.ev.waitFor(t, "полная блокировка", isLock(true)).data.(LockEvent)
	if b, _ := json.Marshal(ev); !strings.Contains(string(b), "Слишком много неверных попыток") {
		t.Fatalf("нет причины: %s", b)
	}
}
