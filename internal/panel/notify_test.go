package panel

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"funpay-manager/internal/core"
	"funpay-manager/internal/nodeapi"
)

const (
	testOrderWait   = 250 * time.Millisecond
	testFailureWait = 300 * time.Millisecond
	paidText        = "Покупатель Buyer_One оплатил заказ #ABC12345. Лот. Buyer_One, не забудьте потом нажать кнопку"
)

type notifyEnv struct {
	*env
	clk    *fakeClock
	n      *fakeNode
	active atomic.Bool

	mu   sync.Mutex
	list []Notification
}

func newNotifyEnv(t *testing.T, accs ...string) *notifyEnv {
	t.Helper()
	ne := &notifyEnv{}
	ne.env, ne.clk = lockEnv(t, 1, func(c *Config) {
		c.OrderWait, c.FailureWait = testOrderWait, testFailureWait
		c.WindowActive = ne.active.Load
		c.Notify = func(n Notification) {
			ne.mu.Lock()
			ne.list = append(ne.list, n)
			ne.mu.Unlock()
		}
	})
	ne.n = ne.addNode("srv")
	if len(accs) == 0 {
		accs = []string{"a1"}
	}
	ne.n.setAccounts(accs...)
	ne.waitOnline(ne.n)
	return ne
}

// event передаёт событие так, как его принял бы поток сервера, и возвращается после обработки.
func (ne *notifyEnv) event(name string, data any) {
	ne.t.Helper()
	b, err := json.Marshal(data)
	if err != nil {
		ne.t.Fatal(err)
	}
	ne.p.current().conn(ne.n.id).dispatch(name, b)
}

func (ne *notifyEnv) message(m core.MessageDTO) {
	ne.t.Helper()
	ne.event(nodeapi.EventFP, core.EventDTO{AccountID: "a1", Type: "new_message", ChatID: 77, Message: &m})
}

func (ne *notifyEnv) paid() {
	ne.t.Helper()
	ne.message(core.MessageDTO{ID: 1, Author: "FunPay", Text: paidText, System: true})
}

func (ne *notifyEnv) counter() {
	ne.t.Helper()
	ne.event(nodeapi.EventFP, core.EventDTO{AccountID: "a1", Type: "new_order", ActiveSales: 3})
}

func (ne *notifyEnv) status(state, text string) {
	ne.t.Helper()
	ne.event(nodeapi.EventAccountStatus, core.AccountStatus{AccountID: "a1", State: state, Error: text, Username: "Seller"})
}

func (ne *notifyEnv) shown() []Notification {
	ne.mu.Lock()
	defer ne.mu.Unlock()
	return append([]Notification(nil), ne.list...)
}

// expect ждёт, пока истекут все отложенные показы, и проверяет число оповещений.
func (ne *notifyEnv) expect(n int, what string) []Notification {
	ne.t.Helper()
	time.Sleep(testFailureWait + 150*time.Millisecond)
	got := ne.shown()
	if len(got) != n {
		ne.t.Fatalf("%s: оповещений %d, нужно %d: %+v", what, len(got), n, got)
	}
	return got
}

func (ne *notifyEnv) setNotify(f func(*NotifySettings)) {
	ne.t.Helper()
	st := ne.settings()
	f(&st.Notify)
	if err := ne.p.SetSettings(st); err != nil {
		ne.t.Fatal(err)
	}
}

func TestNotifyMessage(t *testing.T) {
	ne := newNotifyEnv(t)
	ne.message(core.MessageDTO{ID: 1, Author: "Seller", Text: "моё", Mine: true})
	ne.active.Store(true)
	ne.message(core.MessageDTO{ID: 2, Author: "Buyer", Text: "окно открыто"})
	ne.active.Store(false)
	ne.message(core.MessageDTO{ID: 3, Author: "Buyer", Text: "Привет\nкак дела"})
	ne.message(core.MessageDTO{ID: 4, Author: "Buyer", ImageURL: "https://sfunpay.com/a.jpg"})
	got := ne.expect(2, "сообщения")
	if got[0].Title != "Сообщение от Buyer" || got[0].Body != "Привет как дела" {
		t.Errorf("сообщение: %+v", got[0])
	}
	if got[1].Body != "Картинка" {
		t.Errorf("картинка: %+v", got[1])
	}
}

func TestNotifyAccountNameWhenSeveral(t *testing.T) {
	ne := newNotifyEnv(t, "a1", "a2")
	ne.message(core.MessageDTO{ID: 3, Author: "Buyer", Text: "Привет"})
	if got := ne.expect(1, "сообщение"); got[0].Title != "Сообщение от Buyer · acc-a1" {
		t.Errorf("заголовок: %q", got[0].Title)
	}
}

func TestNotifyOrderOnce(t *testing.T) {
	for name, steps := range map[string]func(ne *notifyEnv){
		"счётчик, потом сообщение": func(ne *notifyEnv) { ne.counter(); ne.paid() },
		"сообщение, потом счётчик": func(ne *notifyEnv) { ne.paid(); ne.counter() },
	} {
		t.Run(name, func(t *testing.T) {
			ne := newNotifyEnv(t)
			steps(ne)
			got := ne.expect(1, "одна покупка")
			if got[0].Title != "Новый заказ" || !strings.Contains(got[0].Body, "#ABC12345") {
				t.Errorf("заказ: %+v", got[0])
			}
			steps(ne)
			ne.expect(2, "вторая покупка")
		})
	}
}

// Сообщение об оплате может дочитаться из истории уже после показа по счётчику.
func TestNotifyOrderLateMessage(t *testing.T) {
	ne := newNotifyEnv(t)
	ne.counter()
	ne.expect(1, "по счётчику")
	ne.paid()
	ne.expect(1, "опоздавшее сообщение о той же покупке")
	ne.paid()
	ne.expect(2, "следующая покупка")
}

func TestNotifyOrderFallback(t *testing.T) {
	ne := newNotifyEnv(t)
	ne.counter()
	if got := ne.shown(); len(got) != 0 {
		t.Fatalf("показано без ожидания сообщения: %+v", got)
	}
	got := ne.expect(1, "по счётчику")
	if got[0].Title != "Новый заказ" || !strings.Contains(got[0].Body, "3") {
		t.Errorf("заказ: %+v", got[0])
	}
}

// Заказ, показанный внутри активного окна, не повторяется, если окно свернули до прихода второго события.
func TestNotifyOrderSeenInWindow(t *testing.T) {
	ne := newNotifyEnv(t)
	ne.active.Store(true)
	ne.counter()
	ne.active.Store(false)
	ne.expect(0, "счётчик увиден в окне")
	ne.paid()
	ne.expect(0, "сообщение о виденном заказе")
}

func TestNotifyFakePaidText(t *testing.T) {
	ne := newNotifyEnv(t)
	ne.message(core.MessageDTO{ID: 1, Author: "Scammer", AuthorID: 5, Text: paidText})
	got := ne.expect(1, "текст от покупателя")
	if got[0].Title != "Сообщение от Scammer" {
		t.Errorf("подделка показана как заказ: %+v", got[0])
	}
	ne.counter() // настоящий заказ подделкой не гасится
	ne.expect(2, "настоящий заказ")
}

func TestNotifyOwnPurchase(t *testing.T) {
	ne := newNotifyEnv(t)
	ne.status(core.StateOnline, "")
	ne.message(core.MessageDTO{ID: 1, Author: "FunPay", System: true, Text: "Покупатель seller оплатил заказ #ABC12345. Лот"})
	for _, n := range ne.expect(1, "своя покупка") {
		if n.Title == "Новый заказ" {
			t.Errorf("своя покупка показана как заказ: %+v", n)
		}
	}
}

func TestNotifyHiddenOnLockScreen(t *testing.T) {
	ne := newNotifyEnv(t, "a1", "a2")
	ne.setNotify(func(n *NotifySettings) { n.Plugins = true })
	ne.active.Store(true) // на экране пароля показывается и при активном окне
	ne.clk.add(time.Minute)
	ne.message(core.MessageDTO{ID: 1, Author: "Buyer", Text: "секрет"})
	ne.paid()
	ne.status(core.StateUnauthorized, "секрет")
	ne.event(nodeapi.EventPluginUI, map[string]any{"plugin_id": "plug", "kind": "notify", "text": "секрет"})
	got := ne.expect(4, "экран пароля")
	for _, n := range got {
		for _, bad := range []string{"Buyer", "секрет", "acc-", "srv", "ABC12345", "plug", "Лот"} {
			if strings.Contains(n.Title+n.Body, bad) {
				t.Errorf("на экране пароля видно %q: %+v", bad, n)
			}
		}
	}
	if got[0].Title == got[1].Title {
		t.Errorf("тип события не различить: %+v", got)
	}
}

func TestNotifyFailureDelay(t *testing.T) {
	ne := newNotifyEnv(t)
	ne.status(core.StateError, "сбой")
	ne.status(core.StateOnline, "")
	ne.expect(0, "короткий сбой")
	ne.status(core.StateError, "нет связи")
	got := ne.expect(1, "долгий сбой")
	if !strings.Contains(got[0].Title, "acc-a1") || !strings.Contains(got[0].Body, "нет связи") {
		t.Errorf("сбой: %+v", got[0])
	}
	ne.status(core.StateConnecting, "")
	ne.status(core.StateError, "нет связи")
	ne.expect(1, "повтор без восстановления")
	ne.status(core.StateOnline, "")
	ne.status(core.StateError, "нет связи")
	ne.expect(2, "новый сбой после восстановления")
}

func TestNotifyUnauthorizedOnce(t *testing.T) {
	ne := newNotifyEnv(t)
	ne.status(core.StateUnauthorized, "Ключ недействителен")
	if got := ne.shown(); len(got) != 1 {
		t.Fatalf("недействительный ключ показывается сразу: %+v", got)
	}
	ne.status(StateOfflineAccount, "")
	ne.status(core.StateUnauthorized, "Ключ недействителен")
	ne.expect(1, "повтор после переподключения сервера")
}

func TestNotifyServerDown(t *testing.T) {
	ne := newNotifyEnv(t)
	ne.n.kill()
	ne.ev.waitFor(t, "сервер недоступен", isServerStatus(ne.n.id, StateOffline))
	got := ne.expect(1, "сервер недоступен")
	if !strings.Contains(got[0].Title, "srv") {
		t.Errorf("сервер: %+v", got[0])
	}
}

func TestNotifyServerRemovedWhileWaiting(t *testing.T) {
	ne := newNotifyEnv(t)
	ne.n.kill()
	ne.ev.waitFor(t, "сервер недоступен", isServerStatus(ne.n.id, StateOffline))
	if err := ne.p.DeleteServer(ne.n.id); err != nil {
		t.Fatal(err)
	}
	ne.expect(0, "сервер удалён")
}

func TestNotifyAccountRemovedWhileWaiting(t *testing.T) {
	ne := newNotifyEnv(t, "a1", "a2")
	ne.status(core.StateError, "сбой")
	ne.n.setAccounts("a2")
	if _, err := ne.p.ListAccounts(t.Context()); err != nil {
		t.Fatal(err)
	}
	ne.expect(0, "аккаунт удалён")
}

func TestNotifyTypesAndMasterSwitch(t *testing.T) {
	ne := newNotifyEnv(t)
	all := func() {
		ne.message(core.MessageDTO{ID: 1, Author: "Buyer", Text: "x"})
		ne.paid()
		ne.status(core.StateOnline, "")
		ne.status(core.StateUnauthorized, "ключ")
		ne.event(nodeapi.EventPluginUI, map[string]any{"plugin_id": "plug", "kind": "notify", "text": "x"})
		ne.event(nodeapi.EventPluginUI, map[string]any{"plugin_id": "plug", "kind": "refresh", "text": "x"})
	}
	check := func(what string, set NotifySettings, titles ...string) {
		t.Helper()
		ne.setNotify(func(n *NotifySettings) { *n = set })
		before := len(ne.shown())
		all()
		time.Sleep(20 * time.Millisecond)
		var got []string
		for _, n := range ne.shown()[before:] {
			got = append(got, n.Title)
		}
		if fmt.Sprint(got) != fmt.Sprint(titles) {
			t.Errorf("%s: %q, нужно %q", what, got, titles)
		}
	}
	const failure = "Аккаунт acc-a1"
	check("по умолчанию", defaultSettings().Notify, "Сообщение от Buyer", "Новый заказ", failure)
	check("всё", NotifySettings{Enabled: true, Messages: true, Orders: true, Failures: true, Plugins: true}, "Сообщение от Buyer", "Новый заказ", failure, "Плагин plug")
	check("общий выключатель", NotifySettings{Messages: true, Orders: true, Failures: true, Plugins: true})
	check("без сообщений", NotifySettings{Enabled: true, Orders: true}, "Новый заказ")
	check("без заказов", NotifySettings{Enabled: true, Messages: true}, "Сообщение от Buyer") // оплата не превращается в «сообщение»
}

func TestNotifySound(t *testing.T) {
	ne := newNotifyEnv(t)
	for i, tc := range []struct {
		on         bool
		name, want string
	}{{true, "", "Notification.Default"}, {true, "message", "Notification.IM"}, {true, "mail", "Notification.Mail"},
		{true, "reminder", "Notification.Reminder"}, {false, "mail", ""}} {
		ne.setNotify(func(s *NotifySettings) { s.Sound, s.SoundName = tc.on, tc.name })
		ne.message(core.MessageDTO{ID: int64(i + 1), Author: "Buyer", Text: "Привет"})
		got := ne.shown()
		if len(got) != i+1 || got[i].Sound != tc.want {
			t.Fatalf("%+v: %+v", tc, got)
		}
		if s, err := ne.p.NotifySound(tc.name); err != nil || tc.on && s != tc.want {
			t.Fatalf("%q: %q %v", tc.name, s, err)
		}
	}
	if _, err := ne.p.NotifySound("нет такого"); err == nil {
		t.Fatal("неизвестный звук")
	}
}

func TestNotifyRateLimitPerKind(t *testing.T) {
	ne := newNotifyEnv(t)
	for i := 0; i < 40; i++ {
		ne.message(core.MessageDTO{ID: int64(i + 1), Author: "Buyer", Text: "спам"})
	}
	if got := len(ne.shown()); got != notifyBurst {
		t.Fatalf("сообщений показано %d, нужно %d", got, notifyBurst)
	}
	ne.paid()
	got := ne.shown()
	if got[len(got)-1].Title != "Новый заказ" {
		t.Fatal("поток сообщений вытеснил заказ")
	}
}

// Один собеседник или одна нода не должны вытеснять оповещения остальных.
func TestNotifyFloodDoesNotHideOthers(t *testing.T) {
	ne := newNotifyEnv(t)
	other := ne.addNode("srv2")
	other.setAccounts("b1")
	ne.waitOnline(other)
	n, s := ne.p.current().notify, ne.p.current()
	msg := func(node *fakeNode, acc string, chat int64, m core.MessageDTO) {
		n.event(s.conn(node.id), core.EventDTO{AccountID: acc, Type: "new_message", ChatID: chat, Message: &m}, false)
	}
	last := func() Notification { l := ne.shown(); return l[len(l)-1] }
	for i := 0; i < 40; i++ {
		msg(ne.n, "a1", 77, core.MessageDTO{Author: "Spammer", Text: "спам"})
	}
	msg(ne.n, "a1", 78, core.MessageDTO{Author: "Buyer", Text: "вопрос"})
	if got := last(); got.Title != "Сообщение от Buyer · acc-a1" {
		t.Errorf("поток одного собеседника скрыл другого: %+v", got)
	}
	for i := 0; i < 40; i++ {
		msg(other, "b1", 77, core.MessageDTO{Author: "FunPay", Text: paidText, System: true})
	}
	msg(ne.n, "a1", 77, core.MessageDTO{Author: "FunPay", Text: paidText, System: true})
	if got := last(); got.Title != "Новый заказ · acc-a1" {
		t.Errorf("поток одной ноды скрыл заказ с другой: %+v", got)
	}
	before := len(ne.shown())
	for i := int64(0); i < 500; i++ { // нода придумывает чаты
		msg(other, "b1", 1000+i, core.MessageDTO{Author: "x", Text: "x"})
	}
	if got := len(ne.shown()) - before; got != 30 {
		t.Errorf("с одной ноды показано %d, нужно 30", got)
	}
}

// Нода не должна заставить панель хранить сколько угодно данных.
func TestNotifyStateIsBounded(t *testing.T) {
	ne := newNotifyEnv(t, "a1", "a2")
	s := ne.p.current()
	n, c := s.notify, s.conn(ne.n.id)
	huge := strings.Repeat("я", 100_000)
	ne.event(nodeapi.EventAccountStatus, core.AccountStatus{AccountID: "a1", State: core.StateError, Error: huge, Username: huge})
	n.mu.Lock()
	text, user := len([]rune(n.fails["account:a1"].text)), len([]rune(n.users["a1"]))
	n.mu.Unlock()
	if text > 501 || user > 65 {
		t.Errorf("хранится ошибка из %d символов и имя из %d", text, user)
	}
	for i := 0; i < 5000; i++ {
		n.event(c, core.EventDTO{AccountID: "a1", Type: "new_message", ChatID: 1, Message: &core.MessageDTO{Text: paidText, System: true}}, false)
	}
	for i := 0; i < 500; i++ {
		n.event(c, core.EventDTO{AccountID: "a2", Type: "new_order", ActiveSales: i}, false)
	}
	n.mu.Lock()
	told, waiting := len(n.orders["a1"].told), len(n.orders["a2"].waiting)
	n.mu.Unlock()
	if told > 20 || waiting > 20 {
		t.Errorf("хранится отметок о заказах %d, ожиданий %d", told, waiting)
	}
	ne.n.setAccounts("a3")
	if _, err := ne.p.ListAccounts(t.Context()); err != nil {
		t.Fatal(err)
	}
	n.mu.Lock()
	left := len(n.orders) + len(n.fails) + len(n.users)
	_, a3 := n.users["a3"]
	n.mu.Unlock()
	if left != 0 && !(left == 1 && a3) {
		t.Errorf("осталось записей об исчезнувших аккаунтах: %d", left)
	}
	var many []string
	for i := 0; i < 1500; i++ {
		many = append(many, fmt.Sprint("m", i))
	}
	ne.n.setAccounts(many...)
	if l, err := ne.p.ListAccounts(t.Context()); err != nil || len(l) != 1000 {
		t.Errorf("аккаунтов ноды принято %d, %v", len(l), err)
	}
}

// Автор не должен выдать своё сообщение за заказ или остаться без имени.
func TestNotifyAuthorCannotImitate(t *testing.T) {
	ne := newNotifyEnv(t)
	ne.message(core.MessageDTO{ID: 1, AuthorID: 5, Author: "Новый заказ", Text: paidText})
	ne.message(core.MessageDTO{ID: 2, AuthorID: 5, Author: "\u200b\ufeff", Text: "\u200b$(calc)"})
	ne.message(core.MessageDTO{ID: 3, Author: "FunPay", System: true, Text: "Заказ закрыт"})
	got := ne.expect(3, "сообщения")
	for i, want := range []string{"Сообщение от Новый заказ", "Сообщение от покупателя", "Уведомление FunPay"} {
		if got[i].Title != want {
			t.Errorf("заголовок %q, нужно %q", got[i].Title, want)
		}
	}
	if strings.Contains(got[1].Body, "$(") {
		t.Errorf("текст %q", got[1].Body)
	}
}

func TestNotifyCleanText(t *testing.T) {
	ne := newNotifyEnv(t)
	bad := "a]]><text>b]]\x01>\x00\uFFFF\uFFFE\u202Ec\r\n\tтекст" + strings.Repeat("я", 5000)
	ne.message(core.MessageDTO{ID: 1, Author: bad, Text: bad})
	got := ne.expect(1, "грязный текст")[0]
	for _, s := range []string{got.Title, got.Body} {
		if strings.Contains(s, "]]>") || strings.ContainsAny(s, "\x00\x01\r\n\t\uFFFF\uFFFE\u202E") {
			t.Errorf("недопустимые символы: %q", s)
		}
	}
	if l := len([]rune(got.Title)); l > maxNotifyTitle+1 {
		t.Errorf("заголовок %d символов", l)
	}
	if l := len([]rune(got.Body)); l > maxNotifyBody+1 {
		t.Errorf("текст %d символов", l)
	}
	if !strings.Contains(got.Body, "текст") {
		t.Errorf("текст потерян: %q", got.Body)
	}
}

func TestNotifyTarget(t *testing.T) {
	ne := newNotifyEnv(t)
	take := func() *NotifyTarget {
		t.Helper()
		tg, err := ne.p.TakeNotifyTarget()
		if err != nil {
			t.Fatal(err)
		}
		return tg
	}
	want := NotifyTarget{View: "chats", AccountID: "a1", ChatID: 77}
	ne.message(core.MessageDTO{ID: 1, Author: "Buyer", Text: "x"})
	id := ne.shown()[0].ID
	if ne.p.OpenNotification("нет такого") || take() != nil {
		t.Fatal("неизвестное оповещение открылось")
	}
	if !ne.p.OpenNotification(id) {
		t.Fatal("оповещение не открылось")
	}
	if tg := take(); tg == nil || *tg != want {
		t.Fatalf("цель: %+v", tg)
	}
	if take() != nil {
		t.Fatal("цель отдана дважды")
	}

	ne.clk.add(time.Minute)
	if ne.p.OpenNotification(id) {
		t.Fatal("на экране пароля чат открывать нельзя")
	}
	if _, err := ne.p.TakeNotifyTarget(); !errors.Is(err, core.ErrLocked) {
		t.Fatalf("цель на экране пароля: %v", err)
	}
	if err := ne.p.Unlock(testPassword); err != nil {
		t.Fatal(err)
	}
	if tg := take(); tg == nil || *tg != want {
		t.Fatalf("после ввода пароля цель: %+v", tg)
	}

	ne.reopen() // полная блокировка: прежние оповещения больше ничего не открывают
	if ne.p.OpenNotification(id) || take() != nil {
		t.Fatal("оповещение прежней сессии открылось")
	}
}

func TestNotifyStopsWithSession(t *testing.T) {
	ne := newNotifyEnv(t)
	ne.counter()
	ne.status(core.StateError, "сбой")
	ne.p.Lock()
	ne.expect(0, "после полной блокировки")
}

// Адрес сервера сменили во время ожидания: сбой аккаунта всё равно показывается.
func TestNotifyFailureSurvivesAddressChange(t *testing.T) {
	ne := newNotifyEnv(t)
	ne.n.handle(nodeapi.MAccountsStatuses, func(json.RawMessage) (any, string) {
		return []core.AccountStatus{{AccountID: "a1", State: core.StateError, Error: "нет связи"}}, ""
	})
	ne.status(core.StateError, "нет связи")
	from := len(ne.ev.snapshot())
	if _, err := ne.p.UpdateServer(ne.n.id, "srv", "localhost:"+addressPort(ne.n.addr)); err != nil {
		t.Fatal(err)
	}
	ne.ev.waitAfter(t, from, "сервер по новому адресу", isServerStatus(ne.n.id, StateOnline))
	ne.expect(1, "сбой длится")
}

// Счётчик показал заказ, его сообщение не пришло; более позднее сообщение — уже о другом заказе.
func TestNotifyOrderAfterStaleCounter(t *testing.T) {
	ne := newNotifyEnv(t)
	ne.counter()
	ne.expect(1, "по счётчику")
	n := ne.p.current().notify
	n.mu.Lock()
	n.orders["a1"].counted[0] = time.Now().Add(-2 * time.Minute)
	n.mu.Unlock()
	ne.paid()
	ne.expect(2, "следующий заказ")
}

// Общий лимит сервера действует и тогда, когда занятых лимитов много.
func TestNotifyServerLimitWithManyBuckets(t *testing.T) {
	ne := newNotifyEnv(t)
	n, c := ne.p.current().notify, ne.p.current().conn(ne.n.id)
	n.mu.Lock()
	for i := 0; i < maxNotifyBuckets+50; i++ {
		n.buckets[fmt.Sprint("busy", i)] = &notifyBucket{burst: notifyBurst, every: notifyEvery, used: notifyBurst, last: time.Now()}
	}
	n.mu.Unlock()
	for i := int64(0); i < 500; i++ {
		n.event(c, core.EventDTO{AccountID: "a1", Type: "new_message", ChatID: 1000 + i, Message: &core.MessageDTO{Author: "x", Text: "x"}}, false)
	}
	if got := len(ne.shown()); got != serverBurst {
		t.Fatalf("с сервера показано %d, нужно %d", got, serverBurst)
	}
}

// Несколько навязчивых собеседников не исчерпывают общий лимит сервера.
func TestNotifySeveralSpammersDoNotHideOthers(t *testing.T) {
	n := newNotifyEnv(t).p.current().notify
	n.mu.Lock()
	defer n.mu.Unlock()
	now, lost := time.Now(), 0
	for i := 0; i < 240; i++ { // 20 минут, опрос раз в 5 секунд
		now = now.Add(5 * time.Second)
		for s := 0; s < 4; s++ {
			n.allow(kindMessage, notifySource{"srv", fmt.Sprint("spam", s)}, now)
		}
		if i%6 == 0 && !n.allow(kindMessage, notifySource{"srv", fmt.Sprint("buyer", i)}, now) {
			lost++
		}
	}
	if lost > 0 {
		t.Fatalf("пропущено сообщений других покупателей: %d из 40", lost)
	}
}

// ID аккаунта входит в ключи и хранится панелью: слишком длинный не принимается.
func TestLongAccountIDRejected(t *testing.T) {
	ne := newNotifyEnv(t)
	ne.n.setAccounts(strings.Repeat("x", 101), "a1")
	l, err := ne.p.ListAccounts(t.Context())
	if err != nil || len(l) != 1 || l[0].ID != "a1" {
		t.Fatalf("аккаунтов %d, %v", len(l), err)
	}
}

// После удаления сервера о нём и его аккаунтах ничего не хранится.
func TestNotifyForgetsDeletedServer(t *testing.T) {
	ne := newNotifyEnv(t)
	ne.status(core.StateError, "сбой")
	ne.counter()
	ne.n.kill()
	ne.ev.waitFor(t, "сервер недоступен", isServerStatus(ne.n.id, StateOffline))
	if err := ne.p.DeleteServer(ne.n.id); err != nil {
		t.Fatal(err)
	}
	n := ne.p.current().notify
	n.mu.Lock()
	defer n.mu.Unlock()
	if len(n.fails)+len(n.users)+len(n.orders) != 0 {
		t.Fatalf("осталось: сбоев %d, имён %d, заказов %d", len(n.fails), len(n.users), len(n.orders))
	}
}
