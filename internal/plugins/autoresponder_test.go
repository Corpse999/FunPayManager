package plugins

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// installAutoresponder копирует plugins/autoresponder во временный каталог плагинов и включает его.
func installAutoresponder(t *testing.T, e *env, settings map[string]any) {
	t.Helper()
	installAutoresponderWith(t, e, settings, func(js string) string { return js })
}

// installAutoresponderWith — installAutoresponder с изменённым main.js (например, с короткими паузами).
func installAutoresponderWith(t *testing.T, e *env, settings map[string]any, patch func(js string) string) {
	t.Helper()
	src := filepath.Join("..", "..", "plugins", "autoresponder")
	dst := filepath.Join(e.dir, "autoresponder")
	if err := os.MkdirAll(dst, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"manifest.json", "main.js"} {
		b, err := os.ReadFile(filepath.Join(src, f))
		if err != nil {
			t.Fatal(err)
		}
		if f == "main.js" {
			b = []byte(patch(string(b)))
		}
		if err := os.WriteFile(filepath.Join(dst, f), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	info := e.mgr.Scan()
	if len(info) != 1 || info[0].Error != "" {
		t.Fatalf("%+v", info)
	}
	if err := e.mgr.SetSettings("autoresponder", settings); err != nil {
		t.Fatal(err)
	}
	if err := e.mgr.Enable("autoresponder"); err != nil {
		t.Fatal(err)
	}
}

func TestAutoresponderPlugin(t *testing.T) {
	e := newEnv(t, 2*time.Second)
	installAutoresponder(t, e, map[string]any{
		"delay_sec":            0.0,
		"greet_text":           "Привет, {buyer}!",
		"rules":                "# комментарий\nцен, сколько стоит => Цена в лоте.\nгарант => Сделка через FunPay.\nкогда => Выдам за 15 минут.\nбез стрелки\n/^\\d{1,9}$/, /^X$/ => Это число.",
		"order_paid_text":      "Спасибо за {order}: {lot}",
		"order_confirmed_text": "Подтверждено {order}, {buyer}",
		"review_5":             "",
		"review_4":             "",
	})
	// при старте чат 1 (из fakeHost.Chats) отмечается как старый
	e.waitLog("autoresponder", "известных чатов отмечено: 1")
	e.waitLog("autoresponder", "без «=>»")
	// у всех настроек есть вкладка (group), и она доходит до GUI
	views, err := e.mgr.Settings("autoresponder")
	if err != nil || len(views) == 0 {
		t.Fatalf("settings: %v", err)
	}
	for _, v := range views {
		if v.Group == "" {
			t.Fatalf("настройка %s без group", v.Key)
		}
	}
	// дальше список чатов нужен для проверки собеседника в уведомлениях о заказах
	e.host.mu.Lock()
	e.host.chatList = []map[string]any{{"id": 1, "name": "Петя"}, {"id": 10, "name": "Вася"}, {"id": 40, "name": "Продавец2"}}
	e.host.mu.Unlock()

	msgID := int64(100)
	dispatch := func(chat int, author, text string, mine, system bool, authorID int) {
		msgID++
		e.mgr.Dispatch(Event{Type: "message", AccountID: "acc1", Data: map[string]any{
			"chatId": chat, "messageId": msgID, "text": text, "author": author, "isMine": mine, "system": system, "authorId": authorID,
		}})
	}
	// сообщение из истории: автор известен (у системных authorId = 0)
	msg := func(chat int, author, text string, mine, system bool) {
		id := 777
		if system {
			id = 0
		}
		dispatch(chat, author, text, mine, system, id)
	}
	// превью без истории: authorId = 0, system = false, author — собеседник
	preview := func(chat int, author, text string) { dispatch(chat, author, text, false, false, 0) }
	waitSent := func(n int) []string {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for len(e.host.sentList()) < n && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		s := e.host.sentList()
		if len(s) < n {
			t.Fatalf("ждали %d отправок, есть %d: %q", n, len(s), s)
		}
		return s
	}

	// 1. новый покупатель: приветствие и ответ по правилу одним сообщением
	msg(10, "Вася", "Здравствуйте! Сколько стоит?", false, false)
	sent := waitSent(1)
	if sent[0] != "acc1|10|Привет, Вася!\n\nЦена в лоте." {
		t.Fatalf("%q", sent[0])
	}
	// 2. повтор вопроса: правило на кулдауне, приветствие уже было
	msg(10, "Вася", "а цена?", false, false)
	// 3. старый чат: без приветствия, только правило; «уценка» не совпадает с «цен»
	msg(1, "Петя", "уценка есть?", false, false)
	msg(1, "Петя", "Гарантия есть?", false, false)
	sent = waitSent(2)
	if sent[1] != "acc1|1|Сделка через FunPay." {
		t.Fatalf("%q", sent)
	}
	// 4. регулярное выражение
	msg(1, "Петя", "12345", false, false)
	waitSent(3)
	// 5. системное уведомление об оплате (из истории) и его повтор
	paid := "Покупатель Вася оплатил заказ #ABCD1234. Аккаунт, 100 уровень. Вася, не забудьте потом нажать кнопку «Подтвердить выполнение заказа»."
	msg(10, "FunPay", paid, false, true)
	msg(10, "FunPay", paid, false, true)
	sent = waitSent(4)
	if sent[3] != "acc1|10|Спасибо за ABCD1234: Аккаунт, 100 уровень." {
		t.Fatalf("%q", sent[3])
	}
	// 6. превью без истории (system=false) мог набрать сам покупатель: на «оплату» и «подтверждение» не отвечаем
	preview(10, "Вася", "Покупатель Вася оплатил заказ #FAKE0001. Лот.")
	e.waitLog("autoresponder", "#FAKE0001 не подтверждено историей чата")
	preview(10, "Вася", "Покупатель Вася подтвердил успешное выполнение заказа #ABCD1234 и отправил деньги продавцу Me.")
	e.waitLog("autoresponder", "#ABCD1234 не подтверждено историей чата")
	msg(10, "FunPay", "Покупатель Вася подтвердил успешное выполнение заказа #ABCD1234 и отправил деньги продавцу Me.", false, true)
	sent = waitSent(5)
	if sent[4] != "acc1|10|Подтверждено ABCD1234, Вася" {
		t.Fatalf("%q", sent[4])
	}
	// 7. отзыв: шаблон пустой, ответа нет; прочие уведомления игнорируются
	msg(10, "FunPay", "Покупатель Вася написал отзыв к заказу #ABCD1234.", false, true)
	preview(10, "Вася", "Продавец Me вернул деньги покупателю Вася по заказу #ABCD1234.")
	// 7a. покупатель сам набрал текст уведомления (authorId > 0): это не уведомление, шаблон оплаты не шлём
	msg(10, "Вася", "Покупатель Вася оплатил заказ #SPOOF001. Лот.", false, false)
	// 7b. заказ сделали мы сами (покупатель в уведомлении не собеседник): не благодарим
	msg(40, "FunPay", "Покупатель Me оплатил заказ #BUYME001. Лот.", false, true)
	// 8. эхо нашего ответа не считается ручным сообщением
	msg(10, "Me", "Подтверждено ABCD1234, Вася", true, false)
	msg(10, "Вася", "когда выдадите?", false, false)
	sent = waitSent(6)
	if sent[5] != "acc1|10|Выдам за 15 минут." {
		t.Fatalf("%q", sent[5])
	}
	// 9. продавец написал сам: автоответчик молчит в этом чате, но команда вызова работает
	msg(20, "Me", "Сейчас посмотрю", true, false)
	msg(20, "Коля", "сколько стоит?", false, false)
	msg(20, "Коля", "!продавец срочно", false, false)
	sent = waitSent(7)
	if sent[6] != "acc1|20|Продавец получил уведомление и скоро ответит." {
		t.Fatalf("%q", sent[6])
	}
	// 10. повтор того же messageId не обрабатывается
	e.mgr.Dispatch(Event{Type: "message", AccountID: "acc1", Data: map[string]any{
		"chatId": 30, "messageId": 555, "text": "сколько стоит", "author": "Оля", "isMine": false}})
	e.mgr.Dispatch(Event{Type: "message", AccountID: "acc1", Data: map[string]any{
		"chatId": 30, "messageId": 555, "text": "сколько стоит", "author": "Оля", "isMine": false}})
	waitSent(8)

	time.Sleep(300 * time.Millisecond)
	if s := e.host.sentList(); len(s) != 8 {
		t.Fatalf("лишние отправки: %q", s)
	}

	// вкладка: статистика и проверка ответа
	if err := e.mgr.TabAction("autoresponder", "main", "test", map[string]any{"test_text": "привет, когда и сколько стоит?"}); err != nil {
		t.Fatal(err)
	}
	var raw string
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		b, err := e.mgr.RenderTab("autoresponder", "main")
		if err != nil {
			t.Fatal(err)
		}
		raw = string(b)
		if strings.Contains(raw, "Выдам за 15 минут.") {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	for _, want := range []string{"Привет, Покупатель!", "Цена в лоте.", "Выдам за 15 минут.", `["После оплаты","1"]`, `["Ответы по правилам","5"]`} {
		if !strings.Contains(raw, want) {
			t.Fatalf("нет %q во вкладке: %s", want, raw)
		}
	}
	for _, l := range e.logs("autoresponder") {
		if strings.HasPrefix(l, "error") {
			t.Fatalf("ошибка в журнале плагина: %s", l)
		}
	}
}

func TestAutoresponderAwayAndLimits(t *testing.T) {
	e := newEnv(t, 2*time.Second)
	installAutoresponder(t, e, map[string]any{
		"delay_sec":         0.0,
		"greet_enabled":     false,
		"away_mode":         "always",
		"away_text":         "Меня нет.",
		"rules":             "цен => Цена в лоте.",
		"chat_limit":        2.0,
		"rule_cooldown_min": 0.0,
		"ignore_users":      "Бот",
		"accounts":          "main",
	})
	e.waitLog("autoresponder", "известных чатов отмечено")
	send := func(chat int, author, text string, acc string) {
		e.mgr.Dispatch(Event{Type: "message", AccountID: acc, Data: map[string]any{
			"chatId": chat, "text": text, "author": author, "isMine": false}})
	}
	send(5, "Бот", "цена?", "acc1")  // игнор-лист
	send(5, "Аня", "цена?", "other") // аккаунт не из списка
	send(5, "Аня", "цена?", "acc1")  // «нет на месте» + правило
	send(5, "Аня", "цена?", "acc1")  // только правило (away на кулдауне)
	send(5, "Аня", "цена?", "acc1")  // лимит 2 автоответа на чат
	deadline := time.Now().Add(5 * time.Second)
	for len(e.host.sentList()) < 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(300 * time.Millisecond)
	s := e.host.sentList()
	if len(s) != 2 || s[0] != "acc1|5|Меня нет.\n\nЦена в лоте." || s[1] != "acc1|5|Цена в лоте." {
		t.Fatalf("%q", s)
	}
}

// Отзыв покупателя: ответ публикуется под отзывом (orders.replyReview), а не в чат; повтор уведомления не отвечает дважды.
func TestAutoresponderReviewReply(t *testing.T) {
	e := newEnv(t, 2*time.Second)
	e.host.mu.Lock()
	e.host.chatList = []map[string]any{{"id": 10, "name": "Вася"}, {"id": 11, "name": "Петя"}, {"id": 12, "name": "Оля"}, {"id": 13, "name": "Коля"}}
	e.host.orderRev = map[string]map[string]any{
		"ABCD1234": {"exists": true, "stars": 5, "text": "супер", "hasReply": false},
		"LOW00001": {"exists": true, "stars": 2, "text": "долго", "hasReply": false},
		"DONE0001": {"exists": true, "stars": 5, "text": "ок", "hasReply": true},
		"FOUR0001": {"exists": true, "stars": 4, "text": "норм", "hasReply": false, "lot": "Аккаунт 100 lvl"},
	}
	e.host.mu.Unlock()
	installAutoresponder(t, e, map[string]any{
		"delay_sec":  0.0,
		"greet_text": "",
		"review_5":   "{buyer}, спасибо за {stars}★ к #{order}!",
		"review_4":   "Спасибо, {buyer}, учту! {lot}",
		"review_2":   "",
	})
	e.waitLog("autoresponder", "известных чатов отмечено")
	// превью без истории (system=false, authorId=0): покупатель мог набрать текст сам — под отзывом не отвечаем
	e.mgr.Dispatch(Event{Type: "message", AccountID: "acc1", Data: map[string]any{
		"chatId": 10, "messageId": 200, "text": "Покупатель Вася написал отзыв к заказу #OTHER999.", "author": "Вася",
		"isMine": false, "system": false, "authorId": 0}})
	e.waitLog("autoresponder", "не подтверждено историей чата")
	for _, id := range []int{201, 202} {
		e.mgr.Dispatch(Event{Type: "message", AccountID: "acc1", Data: map[string]any{
			"chatId": 10, "messageId": id, "text": "Покупатель Вася написал отзыв к заказу #ABCD1234.", "author": "FunPay",
			"isMine": false, "system": true, "authorId": 0}})
	}
	deadline := time.Now().Add(5 * time.Second)
	for len(e.host.reviewList()) < 1 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(300 * time.Millisecond)
	r := e.host.reviewList()
	if len(r) != 1 || r[0] != "acc1|ABCD1234|Вася, спасибо за 5★ к #ABCD1234!" {
		t.Fatalf("ответы на отзыв: %q", r)
	}
	if s := e.host.sentList(); len(s) != 0 {
		t.Fatalf("ответ на отзыв не должен уходить в чат: %q", s)
	}
	// у каждой оценки свой шаблон: 4★ — свой текст
	e.mgr.Dispatch(Event{Type: "message", AccountID: "acc1", Data: map[string]any{
		"chatId": 13, "messageId": 300, "text": "Покупатель Коля написал отзыв к заказу #FOUR0001.", "author": "FunPay",
		"isMine": false, "system": true, "authorId": 0}})
	deadline = time.Now().Add(5 * time.Second)
	for len(e.host.reviewList()) < 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if r := e.host.reviewList(); len(r) != 2 || r[1] != "acc1|FOUR0001|Спасибо, Коля, учту! Аккаунт 100 lvl" {
		t.Fatalf("ответ на 4★: %q", r)
	}
	// для 2★ шаблон пустой и уже написанный ответ продавца: не отвечаем
	e.mgr.Dispatch(Event{Type: "message", AccountID: "acc1", Data: map[string]any{
		"chatId": 11, "messageId": 301, "text": "Покупатель Петя написал отзыв к заказу #LOW00001.", "author": "FunPay",
		"isMine": false, "system": true, "authorId": 0}})
	e.waitLog("autoresponder", "для этой оценки ответ не задан")
	e.mgr.Dispatch(Event{Type: "message", AccountID: "acc1", Data: map[string]any{
		"chatId": 12, "messageId": 302, "text": "Покупатель Оля написал отзыв к заказу #DONE0001.", "author": "FunPay",
		"isMine": false, "system": true, "authorId": 0}})
	e.waitLog("autoresponder", "уже есть ответ продавца")
	time.Sleep(200 * time.Millisecond)
	if r := e.host.reviewList(); len(r) != 2 {
		t.Fatalf("лишние ответы на отзывы: %q", r)
	}
	// вкладка «Проверка» показывает ответ для каждой оценки
	if err := e.mgr.TabAction("autoresponder", "main", "test", map[string]any{"test_text": "Покупатель Вася написал отзыв к заказу #ABCD1234."}); err != nil {
		t.Fatal(err)
	}
	var raw string
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		b, err := e.mgr.RenderTab("autoresponder", "main")
		if err != nil {
			t.Fatal(err)
		}
		if raw = string(b); strings.Contains(raw, "5★ к #ABCD1234") {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	for _, want := range []string{"Вася, спасибо за 5★ к #ABCD1234!", "Спасибо, Вася, учту! Название товара", "Ответы на отзывы, 2★", "(не отвечать)"} {
		if !strings.Contains(raw, want) {
			t.Fatalf("нет %q во вкладке: %s", want, raw)
		}
	}
	for _, l := range e.logs("autoresponder") {
		if strings.HasPrefix(l, "error") {
			t.Fatalf("ошибка в журнале плагина: %s", l)
		}
	}
}

// Повторный вызов продавца из того же чата не шлёт новых уведомлений; другой чат — отдельно.
func TestAutoresponderCallCooldown(t *testing.T) {
	e := newEnv(t, 2*time.Second)
	installAutoresponder(t, e, map[string]any{"delay_sec": 0.0, "greet_enabled": false})
	e.waitLog("autoresponder", "известных чатов отмечено")
	call := func(chat, id int) {
		e.mgr.Dispatch(Event{Type: "message", AccountID: "acc1", Data: map[string]any{
			"chatId": chat, "messageId": id, "text": "!продавец", "author": "Коля", "isMine": false, "authorId": 7}})
	}
	for i := 0; i < 10; i++ {
		call(20, 100+i)
	}
	call(21, 200)
	e.waitLog("autoresponder", "вызвал продавца в чате 21")
	n := 0
	for _, l := range e.logs("autoresponder") {
		if strings.Contains(l, "вызвал продавца в чате 20") {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("уведомлений из чата 20: %d", n)
	}
}

// FunPay принимает до 2000 символов: длинный ответ обрезается, а не теряется целиком.
func TestAutoresponderLongReplyIsCut(t *testing.T) {
	e := newEnv(t, 2*time.Second)
	e.host.mu.Lock()
	e.host.chatList = []map[string]any{{"id": 10, "name": "Вася"}}
	e.host.mu.Unlock()
	long := strings.Repeat("я", 1999) + "😀😀" + strings.Repeat("ю", 1000)
	installAutoresponder(t, e, map[string]any{
		"delay_sec": 0.0, "greet_enabled": false, "rules": "цен => " + long, "order_paid_text": long,
	})
	e.waitLog("autoresponder", "известных чатов отмечено")
	want := "acc1|10|" + strings.Repeat("я", 1999) + "😀"
	for i, d := range []map[string]any{
		{"chatId": 10, "messageId": 1, "text": "цена?", "author": "Вася", "isMine": false, "system": false, "authorId": 7},
		{"chatId": 10, "messageId": 2, "text": "Покупатель Вася оплатил заказ #ABCD1234. Лот.", "author": "FunPay", "isMine": false, "system": true, "authorId": 0},
	} {
		e.mgr.Dispatch(Event{Type: "message", AccountID: "acc1", Data: d})
		deadline := time.Now().Add(5 * time.Second)
		for len(e.host.sentList()) <= i && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		if s := e.host.sentList(); len(s) != i+1 || s[i] != want {
			t.Fatalf("сообщение %d: отправок %d, журнал %v", i+1, len(s), e.logs("autoresponder"))
		}
	}
}

// Пока ответ ждал своей задержки, продавец написал сам: автоответ на обычное сообщение уже не нужен, а
// благодарность за оплату уходит в любом случае.
func TestAutoresponderSkipsReplyAfterManualMessage(t *testing.T) {
	e := newEnv(t, 2*time.Second)
	e.host.mu.Lock()
	e.host.chatList = []map[string]any{{"id": 10, "name": "Вася"}, {"id": 11, "name": "Петя"}}
	e.host.mu.Unlock()
	installAutoresponder(t, e, map[string]any{
		"delay_sec": 1.0, "greet_enabled": false, "rules": "цен => Цена в лоте.", "order_paid_text": "Спасибо за {order}",
	})
	e.waitLog("autoresponder", "известных чатов отмечено")
	send := func(chat, id int, author, text string, mine, system bool, authorID int) {
		e.mgr.Dispatch(Event{Type: "message", AccountID: "acc1", Data: map[string]any{
			"chatId": chat, "messageId": id, "text": text, "author": author, "isMine": mine, "system": system, "authorId": authorID}})
	}
	send(10, 1, "FunPay", "Покупатель Вася оплатил заказ #ABCD1234. Лот.", false, true, 0)
	send(10, 2, "Вася", "какая цена?", false, false, 7)
	send(10, 3, "Me", "Сто рублей", true, false, 1)
	send(11, 4, "Петя", "какая цена?", false, false, 8)
	time.Sleep(2500 * time.Millisecond) // задержка ответа: 1 с ±50%
	got := map[string]bool{}
	for _, s := range e.host.sentList() {
		got[s] = true
	}
	if len(got) != 2 || !got["acc1|10|Спасибо за ABCD1234"] || !got["acc1|11|Цена в лоте."] {
		t.Fatalf("%q", e.host.sentList())
	}
}

// Слишком медленное выражение в одном правиле не лишает покупателя ответа по остальным.
func TestAutoresponderSlowRegexSkipsOnlyItsRule(t *testing.T) {
	e := newEnv(t, 5*time.Second)
	installAutoresponder(t, e, map[string]any{
		"delay_sec": 0.0, "greet_enabled": false, "rules": "/^(?!x)(\\d+)+$/ => Это число.\n111 => Единицы.",
	})
	e.waitLog("autoresponder", "известных чатов отмечено")
	e.mgr.Dispatch(Event{Type: "message", AccountID: "acc1", Data: map[string]any{
		"chatId": 10, "messageId": 1, "text": strings.Repeat("1", 45) + "!", "author": "Вася", "isMine": false, "authorId": 7}})
	e.waitLog("autoresponder", "слишком медленное")
	deadline := time.Now().Add(5 * time.Second)
	for len(e.host.sentList()) < 1 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if s := e.host.sentList(); len(s) != 1 || s[0] != "acc1|10|Единицы." {
		t.Fatalf("%q, журнал %v", s, e.logs("autoresponder"))
	}
}

// В нерабочее время покупатель получает только сообщение об отсутствии, в рабочее - приветствие.
func TestAutoresponderNoGreetingWhileAway(t *testing.T) {
	now := time.Now()
	hours := func(from, to time.Duration) string {
		return now.Add(from).Format("15:04") + "-" + now.Add(to).Format("15:04")
	}
	for name, c := range map[string]struct {
		set  map[string]any
		want string
	}{
		"нерабочее время":          {map[string]any{"away_mode": "schedule", "work_hours": hours(2*time.Hour, 4*time.Hour)}, "Меня нет."},
		"рабочее время":            {map[string]any{"away_mode": "schedule", "work_hours": hours(-2*time.Hour, 2*time.Hour)}, "Привет, Аня!"},
		"всегда нет на месте":      {map[string]any{"away_mode": "always"}, "Меня нет."},
		"режим выключен":           {map[string]any{"away_mode": "off"}, "Привет, Аня!"},
		"текст об отсутствии пуст": {map[string]any{"away_mode": "always", "away_text": ""}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t, 5*time.Second)
			set := map[string]any{"delay_sec": 0.0, "greet_text": "Привет, {buyer}!", "away_text": "Меня нет.", "rules": ""}
			for k, v := range c.set {
				set[k] = v
			}
			installAutoresponder(t, e, set)
			e.waitLog("autoresponder", "известных чатов отмечено")
			for id := 1; id <= 2; id++ { // после второго сообщения приветствие тоже не приходит
				e.mgr.Dispatch(Event{Type: "message", AccountID: "acc1", Data: map[string]any{
					"chatId": 5, "messageId": id, "text": "вопрос", "author": "Аня", "isMine": false, "authorId": 7}})
			}
			time.Sleep(1500 * time.Millisecond)
			want := []string{}
			if c.want != "" {
				want = append(want, "acc1|5|"+c.want)
			}
			if got := e.host.sentList(); strings.Join(got, "\n") != strings.Join(want, "\n") {
				t.Fatalf("отправлено %q, нужно %q", got, want)
			}
		})
	}
}

// Рабочие часы считаются в выбранном поясе, для Европы - с переходом на летнее время.
func TestAutoresponderTimezone(t *testing.T) {
	at := func(s string) int64 {
		v, err := time.Parse(time.RFC3339, s)
		if err != nil {
			t.Fatal(err)
		}
		return v.UnixMilli()
	}
	server := func(s string) string { return time.UnixMilli(at(s)).Format("02.01 15:04") }
	for zone, cases := range map[string]map[string]string{
		"+3":     {"2026-01-15T06:00:00Z": "15.01 09:00", "2026-07-15T22:30:00Z": "16.07 01:30"},
		"+12":    {"2026-12-31T12:00:00Z": "01.01 00:00"},
		"+0eu":   {"2026-01-15T06:00:00Z": "15.01 06:00", "2026-07-15T06:00:00Z": "15.07 07:00"},
		"+1eu":   {"2026-03-29T00:59:00Z": "29.03 01:59", "2026-03-29T01:00:00Z": "29.03 03:00", "2026-10-25T00:59:00Z": "25.10 02:59", "2026-10-25T01:00:00Z": "25.10 02:00"},
		"+2eu":   {"2027-03-28T01:00:00Z": "28.03 04:00", "2027-10-31T01:00:00Z": "31.10 03:00"},
		"server": {"2026-01-15T06:00:00Z": server("2026-01-15T06:00:00Z"), "2026-07-15T06:00:00Z": server("2026-07-15T06:00:00Z")},
	} {
		t.Run(zone, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t, 5*time.Second)
			var js strings.Builder
			for s := range cases {
				fmt.Fprintf(&js, "\nfpm.log.info(%q + fmtTime(%d));", s+" = ", at(s))
			}
			installAutoresponderWith(t, e, map[string]any{"timezone": zone}, func(src string) string { return src + js.String() })
			for s, want := range cases {
				e.waitLog("autoresponder", s+" = "+want)
			}
		})
	}
	// граница рабочего дня: 9:00-23:00 по Москве - это 6:00-20:00 UTC
	e := newEnv(t, 5*time.Second)
	js := "\nfpm.log.info(\"нет на месте: \" + [" // за минуту до начала, начало, за минуту до конца, конец
	for _, s := range []string{"2026-01-15T05:59:00Z", "2026-01-15T06:00:00Z", "2026-01-15T19:59:00Z", "2026-01-15T20:00:00Z"} {
		js += fmt.Sprintf("isAway(%d),", at(s))
	}
	installAutoresponderWith(t, e, map[string]any{"timezone": "+3", "away_mode": "schedule", "work_hours": "09:00-23:00"},
		func(src string) string { return src + js + "].join());" })
	e.waitLog("autoresponder", "нет на месте: true,false,false,true")
	clock := func() string {
		return "09:00-23:00, по часам плагина сейчас " + time.Now().UTC().Add(3*time.Hour).Format("15:04")
	}
	before := clock()
	raw, err := e.mgr.RenderTab("autoresponder", "main")
	if err != nil || !strings.Contains(string(raw), before) && !strings.Contains(string(raw), clock()) { // минута могла смениться
		t.Fatalf("%s %v", raw, err)
	}
}
