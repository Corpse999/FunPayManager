package plugins

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf16"
)

const tgToken = "123456789:" + "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"

type tgSent struct {
	Chat     int64  `json:"chat_id"`
	Text     string `json:"text"`
	Entities []struct {
		Type   string `json:"type"`
		Offset int    `json:"offset"`
		Length int    `json:"length"`
	} `json:"entities"`
	Markup struct {
		Keyboard [][]struct {
			Text string `json:"text"`
			URL  string `json:"url"`
		} `json:"inline_keyboard"`
	} `json:"reply_markup"`
	at time.Time
}

// entity возвращает размеченную часть текста: Telegram считает позиции в UTF-16.
func (s tgSent) entity(typ string) string {
	u := utf16.Encode([]rune(s.Text))
	for _, e := range s.Entities {
		if e.Type == typ && e.Offset+e.Length <= len(u) {
			return string(utf16.Decode(u[e.Offset : e.Offset+e.Length]))
		}
	}
	return ""
}

type fakeTelegram struct {
	mu      sync.Mutex
	sent    []tgSent
	tries   []time.Time
	updates []map[string]any
	reply   func(n int) (int, string) // ответ на n-ю отправку; nil - успех
	polls   int
}

func (f *fakeTelegram) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	bot, method, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/bot"), "/")
	if !strings.HasSuffix(bot, tgToken[9:]) {
		w.WriteHeader(401)
		_, _ = w.Write([]byte(`{"ok":false,"error_code":401,"description":"Unauthorized"}`))
		return
	}
	switch method {
	case "getMe":
		_, _ = w.Write([]byte(`{"ok":true,"result":{"id":1,"username":"my_shop_bot"}}`))
	case "getUpdates":
		var p struct{ Offset int }
		_ = json.NewDecoder(r.Body).Decode(&p)
		f.polls++
		out := []map[string]any{}
		for i, u := range f.updates {
			if p.Offset >= 0 && i+1 >= p.Offset {
				u["update_id"] = i + 1
				out = append(out, u)
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "result": out})
	case "sendMessage":
		var s tgSent
		_ = json.NewDecoder(r.Body).Decode(&s)
		s.at = time.Now()
		n := len(f.tries)
		f.tries = append(f.tries, s.at)
		if f.reply != nil {
			if code, body := f.reply(n); code != 200 {
				w.WriteHeader(code)
				_, _ = w.Write([]byte(body))
				return
			}
		}
		f.sent = append(f.sent, s)
		_, _ = w.Write([]byte(`{"ok":true,"result":{}}`))
	}
}

func (f *fakeTelegram) write(chat int64, kind, text string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.updates = append(f.updates, map[string]any{"message": map[string]any{
		"text": text, "chat": map[string]any{"id": chat, "type": kind}, "from": map[string]any{"username": "seller"}}})
}

func (f *fakeTelegram) list() []tgSent {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]tgSent(nil), f.sent...)
}

type tgEnv struct {
	*env
	tg *fakeTelegram
	id int64
}

// newTelegram запускает plugins/telegram-notify с поддельным Telegram и короткими паузами.
func newTelegram(t *testing.T, bound bool, settings map[string]any, patch ...func(js string) string) *tgEnv {
	t.Helper()
	f := &fakeTelegram{}
	_, host, cert := tlsServer(t, f)
	e := &tgEnv{env: newEnv(t, 5*time.Second), tg: f, id: 100}
	e.mgr.testNet = &testNet{AllowLoopback: true, RootPEM: cert}
	src := filepath.Join("..", "..", "plugins", "telegram-notify")
	read := func(name string) string {
		b, err := os.ReadFile(filepath.Join(src, name))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	js := read("main.js")
	for name, ms := range map[string]int{"ORDER_WAIT": 400, "FAIL_WAIT": 400, "GLUE": 200, "SEND_GAP": 100, "RETRY_FIRST": 300, "TICK": 20, "SPARE": 300, "PAIR_PAUSE": 50} {
		re := regexp.MustCompile(`(?m)^const ` + name + ` = [^;]+;`)
		if !re.MatchString(js) {
			t.Fatalf("в плагине нет %s", name)
		}
		js = re.ReplaceAllString(js, fmt.Sprintf("const %s = %d;", name, ms))
	}
	for _, p := range patch {
		js = p(js)
	}
	js = strings.Replace(js, `"https://api.telegram.org"`, `"https://`+host+`"`, 1)
	e.write("telegram-notify", strings.Replace(read("manifest.json"), `"api.telegram.org"`, `"`+host+`"`, 1), js)
	if bound {
		if err := e.st.KVSet("telegram-notify", "bind", `{"bot":"123456789","botName":"my_shop_bot","chat":42,"name":"@seller"}`); err != nil {
			t.Fatal(err)
		}
	}
	if info := e.mgr.Scan(); len(info) != 1 || info[0].Error != "" {
		t.Fatalf("%+v", info)
	}
	e.set(map[string]any{"token": tgToken})
	if settings != nil {
		e.set(settings)
	}
	if err := e.mgr.Enable("telegram-notify"); err != nil {
		t.Fatal(err)
	}
	return e
}

func (e *tgEnv) set(v map[string]any) {
	e.t.Helper()
	if err := e.mgr.SetSettings("telegram-notify", v); err != nil {
		e.t.Fatal(err)
	}
}

func (e *tgEnv) event(typ string, data map[string]any) {
	e.mgr.Dispatch(Event{Type: typ, AccountID: "acc1", AccountName: "Основной", Username: "Me", Data: data})
}

func (e *tgEnv) message(author, text string, mine, system bool) {
	e.id++
	e.event("message", map[string]any{"chatId": 77, "messageId": e.id, "text": text, "author": author, "isMine": mine, "system": system, "authorId": 5})
}

func (e *tgEnv) status(state, errText string) {
	e.event("account_status", map[string]any{"state": state, "username": "Me", "error": errText})
}

func (e *tgEnv) tab() string {
	e.t.Helper()
	raw, err := e.mgr.RenderTab("telegram-notify", "main")
	if err != nil {
		e.t.Fatal(err)
	}
	return string(raw)
}

func (e *tgEnv) action(id string) {
	e.t.Helper()
	if err := e.mgr.TabAction("telegram-notify", "main", id, nil); err != nil {
		e.t.Fatal(err)
	}
}

func (e *tgEnv) setReply(f func(n int) (int, string)) {
	e.tg.mu.Lock()
	e.tg.reply = f
	e.tg.mu.Unlock()
}

func (e *tgEnv) wait(what string, ok func() bool) {
	e.t.Helper()
	for end := time.Now().Add(6 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if ok() {
			return
		}
	}
	e.t.Fatalf("не дождались: %s; отправлено %+v; вкладка %s; журнал %v", what, e.tg.list(), e.tab(), e.logs("telegram-notify"))
}

// want ждёт n сообщений и проверяет, что лишних нет.
func (e *tgEnv) want(n int) []tgSent {
	e.t.Helper()
	e.wait(fmt.Sprintf("%d сообщений", n), func() bool { return len(e.tg.list()) >= n })
	time.Sleep(600 * time.Millisecond)
	got := e.tg.list()
	if len(got) != n {
		e.t.Fatalf("сообщений %d, нужно %d: %+v", len(got), n, got)
	}
	return got
}

const tgPaid = "Покупатель Buyer_One оплатил заказ #ABC12345. Аккаунт, 100 уровень. Buyer_One, не забудьте потом нажать кнопку «Подтвердить выполнение заказа»."

var tgCodeRe = regexp.MustCompile(`"([A-Z2-9]{8})"`)

func TestTelegramPairing(t *testing.T) {
	t.Parallel()
	e := newTelegram(t, false, nil)
	e.message("Buyer", "до привязки", false, false)
	if !strings.Contains(e.tab(), "Привязать чат") {
		t.Fatalf("вкладка: %s", e.tab())
	}
	e.tg.write(13, "private", "старое сообщение")
	e.action("pair")
	e.wait("код", func() bool { return tgCodeRe.MatchString(e.tab()) && strings.Contains(e.tab(), "@my_shop_bot") })
	code := tgCodeRe.FindStringSubmatch(e.tab())[1]
	e.tg.write(13, "private", "/start")
	e.tg.write(13, "private", "ABCDEFGH")
	e.tg.write(-14, "group", code) // код в группе увидели бы посторонние
	time.Sleep(200 * time.Millisecond)
	if _, ok, _ := e.st.KVGet("telegram-notify", "bind"); ok {
		t.Fatal("чат привязан без верного кода")
	}
	e.tg.write(42, "private", " "+strings.ToLower(code)+" ")
	got := e.want(1)
	if got[0].Chat != 42 || !strings.Contains(got[0].Text, "Чат привязан") {
		t.Fatalf("%+v", got[0])
	}
	if tab := e.tab(); !strings.Contains(tab, "@seller") || strings.Contains(tab, code) {
		t.Fatalf("вкладка: %s", tab)
	}
	e.tg.mu.Lock()
	polls := e.tg.polls
	e.tg.mu.Unlock()
	time.Sleep(200 * time.Millisecond)
	e.tg.mu.Lock()
	if e.tg.polls != polls {
		t.Fatal("после привязки плагин продолжает читать сообщения бота")
	}
	e.tg.mu.Unlock()
	// перезапуск плагина сохраняет привязку
	if err := e.mgr.Reload("telegram-notify"); err != nil {
		t.Fatal(err)
	}
	e.message("Buyer", "привет", false, false)
	e.want(2)
	// другой бот: прежняя привязка не действует, пока её не повторят
	e.set(map[string]any{"token": "555" + tgToken[9:]})
	e.message("Buyer", "ещё", false, false)
	if !strings.Contains(e.tab(), "Привязать чат") {
		t.Fatalf("вкладка: %s", e.tab())
	}
	e.want(2)
	e.set(map[string]any{"token": tgToken})
	e.action("unbind")
	e.message("Buyer", "после отвязки", false, false)
	e.want(2)
}

func TestTelegramMessages(t *testing.T) {
	t.Parallel()
	e := newTelegram(t, true, nil)
	e.message("Buyer", "моё", true, false)
	e.message("Buyer", "Привет 😀\u202e", false, false)
	e.message("Buyer", "Сколько стоит?", false, false)
	e.event("message", map[string]any{"chatId": 77, "messageId": e.id, "text": "повтор", "author": "Buyer", "isMine": false, "system": false})
	got := e.want(1)
	if got[0].Chat != 42 || got[0].entity("bold") != "Сообщения от Buyer (2)" || got[0].entity("blockquote") != "Привет 😀\nСколько стоит?" ||
		!strings.Contains(got[0].Text, "Аккаунт: Основной") {
		t.Fatalf("%+v", got[0])
	}
	if b := got[0].Markup.Keyboard; len(b) != 1 || b[0][0].URL != "https://funpay.com/chat/?node=77" {
		t.Fatalf("кнопки %+v", b)
	}
	e.message("Buyer", strings.Repeat("😀", 5000), false, false)
	got = e.want(2)
	if n := len(utf16.Encode([]rune(got[1].Text))); n > 4096 || strings.Contains(got[1].Text, "\uFFFD") || got[1].entity("blockquote") == "" {
		t.Fatalf("длинное сообщение: %d", n)
	}
	e.message("Buyer", "", false, false)
	if got = e.want(3); !strings.Contains(got[2].Text, "Картинка") {
		t.Fatalf("%+v", got[2])
	}
	e.set(map[string]any{"messages": false})
	e.message("Buyer", "выключено", false, false)
	e.want(3)
}

func TestTelegramOrders(t *testing.T) {
	counter := func(e *tgEnv) { e.event("order", map[string]any{"activeSales": 3, "activePurchases": 0}) }
	for name, steps := range map[string]func(e *tgEnv){
		"счётчик, потом сообщение": func(e *tgEnv) { counter(e); e.message("FunPay", tgPaid, false, true) },
		"сообщение, потом счётчик": func(e *tgEnv) { e.message("FunPay", tgPaid, false, true); counter(e) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newTelegram(t, true, nil)
			steps(e)
			got := e.want(1)[0]
			if got.entity("bold") != "Новый заказ #ABC12345" || got.entity("blockquote") != "Аккаунт, 100 уровень." || !strings.Contains(got.Text, "Покупатель: Buyer_One") {
				t.Fatalf("%+v", got)
			}
			if b := got.Markup.Keyboard; len(b) != 2 || b[0][0].URL != "https://funpay.com/orders/ABC12345/" {
				t.Fatalf("кнопки %+v", b)
			}
		})
	}
	t.Run("только счётчик, сообщение опоздало", func(t *testing.T) {
		t.Parallel()
		e := newTelegram(t, true, nil)
		counter(e)
		if got := e.want(1)[0]; got.entity("bold") != "Новый заказ" || !strings.Contains(got.Text, "Активных продаж: 3") {
			t.Fatalf("%+v", got)
		}
		e.message("FunPay", tgPaid, false, true)
		e.want(1)
		e.message("FunPay", strings.ReplaceAll(tgPaid, "ABC12345", "DEF12345"), false, true) // следующий заказ не теряется
		e.want(2)
	})
	t.Run("подделка и своя покупка", func(t *testing.T) {
		t.Parallel()
		e := newTelegram(t, true, nil)
		e.message("Buyer_One", tgPaid, false, false)
		if got := e.want(1)[0]; got.entity("bold") != "Сообщение от Buyer_One" || !strings.HasPrefix(got.entity("blockquote"), "Покупатель Buyer_One оплатил") {
			t.Fatalf("%+v", got)
		}
		e.message("FunPay", strings.ReplaceAll(tgPaid, "Buyer_One", "Me"), false, true)
		if got := e.want(2)[1]; got.entity("bold") != "Уведомление FunPay" {
			t.Fatalf("%+v", got)
		}
	})
	t.Run("выключены или скрыт текст", func(t *testing.T) {
		t.Parallel()
		e := newTelegram(t, true, map[string]any{"orders": false})
		counter(e)
		e.message("FunPay", tgPaid, false, true) // оплата не превращается в «сообщение»
		e.want(0)
		e.set(map[string]any{"orders": true, "hide_text": true})
		e.message("FunPay", tgPaid, false, true)
		e.message("Buyer", "секрет", false, false)
		for _, s := range e.want(2) {
			if strings.Contains(s.Text, "секрет") || strings.Contains(s.Text, "уровень") || s.entity("blockquote") != "" {
				t.Fatalf("%+v", s)
			}
		}
	})
}

func TestTelegramFailures(t *testing.T) {
	t.Parallel()
	e := newTelegram(t, true, nil)
	e.status("error", "нет сети")
	e.status("online", "")
	e.want(0) // короткий сбой
	e.status("error", "нет сети")
	e.status("error", "нет сети")
	if got := e.want(1)[0]; got.entity("bold") != "Сбой подключения" || !strings.Contains(got.Text, "нет сети") || !strings.Contains(got.Text, "Основной") {
		t.Fatalf("%+v", got)
	}
	e.status("online", "")
	if got := e.want(2)[1]; got.entity("bold") != "Связь восстановлена" {
		t.Fatalf("%+v", got)
	}
	e.status("unauthorized", "Ключ недействителен")
	e.want(3)
	e.status("disabled", "") // выключили сами
	e.status("online", "")
	e.want(3)
}

func TestTelegramPluginNotify(t *testing.T) {
	t.Parallel()
	e := newTelegram(t, true, nil)
	e.install("autoresponder", `fpm.on("order", function(){ fpm.ui.notify("Покупатель зовёт продавца") });`, PermEvents, PermUI)
	e.event("order", map[string]any{"activeSales": 1})
	got := e.want(2) // и сам заказ
	if got[0].entity("bold") != "Плагин autoresponder" || got[0].entity("blockquote") != "Покупатель зовёт продавца" {
		t.Fatalf("%+v", got[0])
	}
}

func TestTelegramDelivery(t *testing.T) {
	t.Run("ограничение и сбой сервера", func(t *testing.T) {
		t.Parallel()
		e := newTelegram(t, true, nil)
		e.tg.mu.Lock()
		e.tg.reply = func(n int) (int, string) {
			switch n {
			case 0:
				return 429, `{"ok":false,"error_code":429,"description":"Too Many Requests","parameters":{"retry_after":1}}`
			case 1, 2:
				return 502, `<html>`
			}
			return 200, ""
		}
		e.tg.mu.Unlock()
		e.status("unauthorized", "первое")
		e.message("Buyer", "второе", false, false)
		got := e.want(2)
		if !strings.Contains(got[0].Text, "первое") || !strings.Contains(got[1].Text, "второе") {
			t.Fatalf("порядок: %+v", got)
		}
		e.tg.mu.Lock()
		defer e.tg.mu.Unlock()
		gap := func(i int) time.Duration { return e.tg.tries[i+1].Sub(e.tg.tries[i]) }
		if len(e.tg.tries) != 5 || gap(0) < 2*time.Second || gap(1) < 300*time.Millisecond || gap(2) < 600*time.Millisecond {
			t.Fatalf("попытки %v", e.tg.tries)
		}
	})
	t.Run("бот заблокирован", func(t *testing.T) {
		t.Parallel()
		e := newTelegram(t, true, nil)
		blocked := func(int) (int, string) {
			return 403, `{"ok":false,"error_code":403,"description":"Forbidden: bot was blocked by the user"}`
		}
		e.tg.mu.Lock()
		e.tg.reply = blocked
		e.tg.mu.Unlock()
		e.status("unauthorized", "ключ")
		e.wait("остановка", func() bool { return strings.Contains(e.tab(), "Бот заблокирован") })
		time.Sleep(500 * time.Millisecond)
		e.tg.mu.Lock()
		if len(e.tg.tries) != 1 {
			t.Fatalf("попыток %d", len(e.tg.tries))
		}
		e.tg.reply = nil
		e.tg.mu.Unlock()
		e.action("test") // разблокировали
		if got := e.want(2); !strings.Contains(got[0].Text, "ключ") || !strings.Contains(got[1].Text, "Проверка") {
			t.Fatalf("%+v", got)
		}
	})
	t.Run("отказ принять сообщение", func(t *testing.T) {
		t.Parallel()
		e := newTelegram(t, true, nil)
		e.tg.mu.Lock()
		e.tg.reply = func(n int) (int, string) {
			if n == 0 {
				return 400, `{"ok":false,"error_code":400,"description":"Bad Request: message is too long"}`
			}
			return 200, ""
		}
		e.tg.mu.Unlock()
		e.status("unauthorized", "первое")
		e.message("Buyer", "второе", false, false)
		if got := e.want(1); !strings.Contains(got[0].Text, "второе") { // одно плохое сообщение не держит остальные
			t.Fatalf("%+v", got)
		}
	})
	t.Run("неверный токен", func(t *testing.T) {
		t.Parallel()
		e := newTelegram(t, true, map[string]any{"token": "123456789:" + strings.Repeat("B", 35)})
		e.status("unauthorized", "ключ")
		e.wait("остановка", func() bool { return strings.Contains(e.tab(), "не принял токен") })
		e.set(map[string]any{"token": tgToken})
		e.want(1)
	})
}

// Нода отбрасывает срабатывание таймера, если очередь плагина полна: отправка не должна встать навсегда.
func TestTelegramLostTimer(t *testing.T) {
	t.Parallel()
	lose := func(n int) func(js string) string {
		return func(js string) string {
			return fmt.Sprintf(`"use strict"; { const real = setTimeout; let left = %d; setTimeout = (f, ms) => (left-- > 0 ? 0 : real(f, ms)); }`, n) + "\n" + js
		}
	}
	t.Run("основной", func(t *testing.T) {
		t.Parallel()
		e := newTelegram(t, true, nil, lose(1))
		e.status("unauthorized", "ключ")
		e.want(1)
	})
	t.Run("оба", func(t *testing.T) {
		t.Parallel()
		e := newTelegram(t, true, nil, lose(2))
		e.status("unauthorized", "ключ")
		time.Sleep(time.Second)
		e.message("Buyer", "привет", false, false) // следующее событие запускает отправку заново
		e.want(2)
	})
	t.Run("оба, дальше пишет тот же чат", func(t *testing.T) {
		t.Parallel()
		e := newTelegram(t, true, nil, lose(2))
		e.message("Buyer", "первое", false, false)
		time.Sleep(time.Second)
		e.message("Buyer", "второе", false, false)
		if got := e.want(1); got[0].entity("bold") != "Сообщения от Buyer (2)" {
			t.Fatalf("%+v", got)
		}
	})
}

// Длинная склейка: важнее последние сообщения, а не первые.
func TestTelegramGlueKeepsLatest(t *testing.T) {
	t.Parallel()
	e := newTelegram(t, true, nil)
	for i := 1; i <= 6; i++ {
		e.message("Buyer", fmt.Sprintf("№%d %s", i, strings.Repeat("я", 900)), false, false)
	}
	got := e.want(1)[0]
	if q := got.entity("blockquote"); got.entity("bold") != "Сообщения от Buyer (6)" || !strings.Contains(q, "№6") || strings.Contains(q, "№1") || !strings.HasPrefix(q, "…") {
		t.Fatalf("%.80q", got.Text)
	}
}

// Во время сбоя привязали другой чат: он узнаёт о сбое, а не только о восстановлении.
func TestTelegramRebindDuringFailure(t *testing.T) {
	t.Parallel()
	e := newTelegram(t, true, nil)
	e.setReply(func(int) (int, string) {
		return 400, `{"ok":false,"error_code":400,"description":"Bad Request: chat not found"}`
	})
	e.status("unauthorized", "ключ")
	e.wait("остановка", func() bool { return strings.Contains(e.tab(), "не нашёл чат") })
	e.setReply(nil)
	e.action("pair")
	e.wait("код", func() bool { return tgCodeRe.MatchString(e.tab()) })
	e.tg.write(43, "private", tgCodeRe.FindStringSubmatch(e.tab())[1])
	if got := e.want(2); got[1].Chat != 43 || !strings.Contains(got[1].Text, "Сбой подключения") {
		t.Fatalf("%+v", got)
	}
}

func tgDown(int) (int, string) { return 502, "<html>" }

// Сообщение, склеенное с давним, не должно пропасть вместе с ним.
func TestTelegramFreshGluedToOld(t *testing.T) {
	t.Parallel()
	e := newTelegram(t, true, nil, func(js string) string {
		js = strings.Replace(js, "const STALE = 3600 * 1000;", "const STALE = 1500;", 1)
		return strings.Replace(js, "const RETRY_MAX = 5 * 60 * 1000;", "const RETRY_MAX = 300;", 1)
	})
	e.setReply(tgDown)
	e.message("Buyer", "давнее", false, false)
	time.Sleep(time.Second)
	e.message("Buyer", "свежее", false, false)
	time.Sleep(700 * time.Millisecond)
	e.setReply(nil)
	if got := e.want(1); !strings.Contains(got[0].Text, "свежее") {
		t.Fatalf("%+v", got)
	}
}

func TestTelegramClockMovedBack(t *testing.T) {
	t.Parallel()
	e := newTelegram(t, true, nil, func(js string) string {
		return js + `
		let shift = 0; const realNow = Date.now; Date.now = () => realNow() + shift;
		fpm.on("chats_changed", (ev) => { shift = ev.data.chatId; });`
	})
	e.setReply(tgDown)
	e.status("unauthorized", "ключ")
	e.message("Buyer", "привет", false, false)
	time.Sleep(300 * time.Millisecond)
	e.event("chats_changed", map[string]any{"chatId": -2 * 60 * 1000})
	e.setReply(nil)
	e.want(2)
}

// Заказы и сбои уходят раньше накопившихся сообщений.
func TestTelegramOrdersFirst(t *testing.T) {
	t.Parallel()
	e := newTelegram(t, true, nil)
	e.setReply(tgDown)
	for i := 1; i <= 5; i++ {
		e.event("message", map[string]any{"chatId": i, "messageId": 1000 + i, "text": "привет", "author": fmt.Sprint("b", i), "isMine": false, "system": false})
	}
	time.Sleep(300 * time.Millisecond)
	e.message("FunPay", tgPaid, false, true)
	e.setReply(nil)
	if got := e.want(6); !strings.Contains(got[0].Text, "Новый заказ") {
		t.Fatalf("первым ушло %q", got[0].Text)
	}
}

// 403 от постороннего сервера - не отказ Telegram.
func TestTelegramForeignRefusal(t *testing.T) {
	t.Parallel()
	e := newTelegram(t, true, nil)
	e.setReply(func(n int) (int, string) {
		if n == 0 {
			return 403, "<html>Forbidden</html>"
		}
		return 200, ""
	})
	e.status("unauthorized", "ключ")
	e.want(1)
}

// Сбой начался до привязки чата: о нём сообщается сразу после неё, а не только о восстановлении.
func TestTelegramFailureBeforePairing(t *testing.T) {
	t.Parallel()
	e := newTelegram(t, false, nil)
	e.status("unauthorized", "Ключ недействителен")
	e.action("pair")
	e.wait("код", func() bool { return tgCodeRe.MatchString(e.tab()) })
	e.tg.write(42, "private", tgCodeRe.FindStringSubmatch(e.tab())[1])
	if got := e.want(2); !strings.Contains(got[1].Text, "Сбой подключения") {
		t.Fatalf("%+v", got)
	}
	e.status("online", "")
	if got := e.want(3); !strings.Contains(got[2].Text, "Связь восстановлена") {
		t.Fatalf("%+v", got)
	}
}

func TestTelegramHidesPluginText(t *testing.T) {
	t.Parallel()
	e := newTelegram(t, true, map[string]any{"hide_text": true})
	e.install("other", `fpm.on("chats_changed", function(){ fpm.ui.notify("текст покупателя") });`, PermEvents, PermUI)
	e.event("chats_changed", map[string]any{"chatId": 1})
	if got := e.want(1)[0]; strings.Contains(got.Text, "покупателя") || !strings.Contains(got.Text, "Плагин other") {
		t.Fatalf("%+v", got)
	}
}

// Токен - часть адреса запроса: он не должен попасть ни в журнал, ни на вкладку.
func TestTelegramTokenHidden(t *testing.T) {
	t.Parallel()
	e := newTelegram(t, true, nil)
	e.mgr.testNet = nil
	if err := e.mgr.Reload("telegram-notify"); err != nil { // теперь соединение запрещено
		t.Fatal(err)
	}
	e.status("unauthorized", "ключ")
	e.waitLog("telegram-notify", "Telegram недоступен")
	if all := e.tab() + strings.Join(e.logs("telegram-notify"), "\n"); strings.Contains(all, tgToken[10:]) || strings.Contains(all, tgToken) {
		t.Fatalf("токен виден: %s", all)
	}
	views, err := e.mgr.Settings("telegram-notify")
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range views {
		if v.Group == "" || v.Key == "token" && v.Value != nil {
			t.Fatalf("%+v", v)
		}
	}
}

func TestTelegramReviewStars(t *testing.T) {
	t.Parallel()
	const text = "Покупатель yarmiss написал отзыв к заказу #QKVHWUVD."
	e := newTelegram(t, true, nil)
	send := func(author string, system bool, stars any) {
		e.id++
		e.event("message", map[string]any{"chatId": 77, "messageId": e.id, "text": text, "author": author, "isMine": false, "system": system, "authorId": 0, "stars": stars})
	}
	send("FunPay", true, 4)
	if got := e.want(1)[0]; got.entity("bold") != "Уведомление FunPay" || got.entity("blockquote") != text+"\n★★★★☆ (4 из 5)" {
		t.Fatalf("%+v", got)
	}
	send("FunPay", true, 0) // оценку узнать не удалось
	if got := e.want(2)[1]; got.entity("blockquote") != text {
		t.Fatalf("%+v", got)
	}
	send("Buyer", false, 5) // текст набрал покупатель
	if got := e.want(3)[2]; got.entity("blockquote") != text {
		t.Fatalf("%+v", got)
	}
}
