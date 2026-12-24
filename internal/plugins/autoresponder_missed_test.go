package plugins

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

// arChat — автоответчик и один чат с покупателем Вася; id сообщений растут, как на сайте.
type arChat struct {
	*env
	id int
}

func newARChat(t *testing.T, settings map[string]any) *arChat {
	t.Helper()
	return newARChatWith(t, settings, func(*env) {})
}

func newARChatWith(t *testing.T, settings map[string]any, setup func(*env)) *arChat {
	t.Helper()
	e := newEnv(t, 5*time.Second)
	setup(e)
	e.host.mu.Lock()
	e.host.chatList = []map[string]any{{"id": 10, "name": "Вася"}}
	e.host.mu.Unlock()
	s := map[string]any{"greet_enabled": false, "order_paid_text": "Спасибо за {order}"}
	for k, v := range settings {
		s[k] = v
	}
	installAutoresponder(t, e, s)
	e.waitLog("autoresponder", "известных чатов отмечено")
	return &arChat{env: e, id: 100}
}

func (c *arChat) msg(author, text string, mine, system bool, authorID int) {
	c.id++
	c.mgr.Dispatch(Event{Type: "message", AccountID: "acc1", Data: map[string]any{"chatId": 10, "messageId": c.id,
		"text": text, "author": author, "isMine": mine, "system": system, "authorId": authorID}})
}
func (c *arChat) buyer(text string)  { c.msg("Вася", text, false, false, 7) }
func (c *arChat) seller(text string) { c.msg("Me", text, true, false, 1) }
func (c *arChat) paid(order string) {
	c.msg("FunPay", "Покупатель Вася оплатил заказ #"+order+". Лот.", false, true, 0)
}

// wantSent ждёт want и проверяет, что ничего лишнего не ушло.
func (c *arChat) wantSent(want ...string) {
	c.t.Helper()
	for end := time.Now().Add(5 * time.Second); len(c.host.sentList()) < len(want) && time.Now().Before(end); {
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(time.Second)
	got := c.host.sentList()
	ok := len(got) == len(want)
	for i := 0; ok && i < len(want); i++ {
		ok = got[i] == "acc1|10|"+want[i]
	}
	if !ok {
		c.t.Fatalf("отправлено %q, ожидалось %q; журнал %v", got, want, c.logs("autoresponder"))
	}
}

// Продавец ответил между опросами: вопрос и его ответ приходят подряд, автоответа нет при любых настройках.
func TestAutoresponderQuestionAlreadyAnswered(t *testing.T) {
	for name, s := range map[string]map[string]any{
		"без задержки": {"delay_sec": 0.0},
		"без паузы":    {"delay_sec": 1.0, "manual_pause_min": 0.0},
		"без обоих":    {"delay_sec": 0.0, "manual_pause_min": 0.0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s["rules"] = "цен => Цена в лоте."
			c := newARChat(t, s)
			c.buyer("какая цена?")
			c.buyer("!продавец")
			c.seller("Сто рублей")
			c.wantSent()
		})
	}
}

// Сообщение продавца могло прийти раньше вопроса, на который оно отвечает (история дочитывалась позже).
func TestAutoresponderLateQuestionAlreadyAnswered(t *testing.T) {
	t.Parallel()
	c := newARChat(t, map[string]any{"delay_sec": 0.0, "manual_pause_min": 0.0, "rules": "цен => Цена в лоте."})
	c.id = 200
	c.seller("Сто рублей")
	c.id = 150
	c.buyer("какая цена?")
	c.id = 300
	c.buyer("а цена со скидкой?")
	c.wantSent("Цена в лоте.")
}

// Отменённые ответы не занимают лимит чата, и благодарность за оплату уходит.
func TestAutoresponderCancelledRepliesFreeLimit(t *testing.T) {
	t.Parallel()
	c := newARChat(t, map[string]any{"delay_sec": 0.0, "rules": "один => 1\nдва => 2\nтри => 3\nчетыре => 4"})
	for _, q := range []string{"один", "два", "три", "четыре"} {
		c.buyer(q)
	}
	c.seller("Сейчас отвечу")
	c.paid("ABCD1234")
	c.wantSent("Спасибо за ABCD1234")
}

// Последнее место в лимите достаётся оплате, а не вопросу из того же опроса.
func TestAutoresponderPaymentBeatsQuestionInLimit(t *testing.T) {
	t.Parallel()
	for name, paidFirst := range map[string]bool{"оплата раньше": true, "вопрос раньше": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := newARChat(t, map[string]any{"delay_sec": 0.0, "chat_limit": 2.0, "rules": "один => 1\nдва => 2"})
			c.buyer("один")
			c.wantSent("1")
			if paidFirst {
				c.paid("ABCD1234")
				c.buyer("два")
			} else {
				c.buyer("два")
				c.paid("ABCD1234")
			}
			c.wantSent("1", "Спасибо за ABCD1234")
			c.paid("ABCD9999")
			c.waitLog("autoresponder", "#ABCD9999")
			c.wantSent("1", "Спасибо за ABCD1234")
		})
	}
}

// Ответ «нет на месте» отменён, значит, покупатель его не видел и должен получить в следующий раз.
func TestAutoresponderCancelledAwayIsSentLater(t *testing.T) {
	t.Parallel()
	c := newARChat(t, map[string]any{"delay_sec": 0.0, "manual_pause_min": 0.0, "away_mode": "always", "away_text": "Меня нет.",
		"rules": "цен => Цена в лоте."})
	c.buyer("привет")
	c.buyer("какая цена?")
	c.seller("Сто рублей")
	c.wantSent()
	c.buyer("вы тут?")
	c.wantSent("Меня нет.")
}

// Два сообщения подряд: ответы уходят в том же порядке, хотя задержка случайная.
func TestAutoresponderKeepsReplyOrder(t *testing.T) {
	t.Parallel()
	c := newARChat(t, map[string]any{"delay_sec": 1.0, "rules": "один => 1\nдва => 2\nтри => 3\nчетыре => 4"})
	for _, q := range []string{"один", "два", "три", "четыре"} {
		c.buyer(q)
	}
	c.wantSent("1", "2", "3", "4")
}

// Медленное выражение после первого превышения отключается на время, а не занимает секунду на каждом сообщении.
func TestAutoresponderSlowRegexIsPaused(t *testing.T) {
	t.Parallel()
	c := newARChat(t, map[string]any{"delay_sec": 0.0, "rules": "/^(?!x)(\\d+)+$/ => Это число.\nцен => Цена в лоте."})
	start := time.Now()
	for i := 0; i < 8; i++ {
		c.buyer(strings.Repeat("1", 45) + "!")
	}
	c.buyer("какая цена?")
	c.wantSent("Цена в лоте.")
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("ответ занял %v", d)
	}
	n := 0
	for _, l := range c.logs("autoresponder") {
		if strings.Contains(l, "слишком медленное") {
			n++
		}
	}
	if n != 1 {
		t.Errorf("предупреждений %d, ожидалось 1", n)
	}
}

// Вопрос, ваш ответ и новый вопрос приходят одним опросом: на новый вопрос автоответчик отвечает.
func TestAutoresponderNextQuestionAfterManualAnswer(t *testing.T) {
	t.Parallel()
	c := newARChat(t, map[string]any{"delay_sec": 0.0, "manual_pause_min": 0.0, "chat_limit": 1.0, "rules": "цен => Цена в лоте."})
	c.buyer("какая цена?")
	c.seller("Сто рублей")
	c.buyer("а цена со скидкой?")
	c.wantSent("Цена в лоте.")
}

// Сайт отвечает на отправку с разной скоростью: следующий ответ чата ждёт, пока уйдёт предыдущий.
func TestAutoresponderReplyOrderWithSlowSite(t *testing.T) {
	t.Parallel()
	c := newARChat(t, map[string]any{"delay_sec": 0.0, "rules": "один => 1\nдва => 2\nтри => 3\nчетыре => 4"})
	c.host.mu.Lock()
	c.host.sendWait = func(n int) time.Duration { return time.Duration(max(0, 400-150*n)) * time.Millisecond }
	c.host.mu.Unlock()
	for _, q := range []string{"один", "два", "три", "четыре"} {
		c.buyer(q)
	}
	c.wantSent("1", "2", "3", "4")
}

// Сайт отклоняет отправку: попытки считаются в лимите чата, иначе один чат израсходовал бы лимит всего аккаунта.
func TestAutoresponderFailedSendsCountInLimit(t *testing.T) {
	t.Parallel()
	c := newARChat(t, map[string]any{"delay_sec": 0.0})
	c.host.sendErr = errors.New("сайт отклонил сообщение")
	for i := 0; i < 15; i++ {
		c.buyer("!продавец")
		time.Sleep(150 * time.Millisecond)
	}
	time.Sleep(time.Second)
	c.host.mu.Lock()
	defer c.host.mu.Unlock()
	if c.host.tries != 4 {
		t.Fatalf("попыток %d, ожидалось 4 (chat_limit)", c.host.tries)
	}
}

// Запросов сразу больше, чем разрешено плагину: место в лимите чата не теряется, и на вопрос приходит ответ.
func TestAutoresponderBusyRequestsFreeLimit(t *testing.T) {
	t.Parallel()
	const chats = maxPending + 2
	c := newARChat(t, map[string]any{"delay_sec": 0.0, "chat_limit": 1.0, "rules": "цен => Цена в лоте."})
	var list []map[string]any
	for i := 0; i < chats; i++ {
		list = append(list, map[string]any{"id": 100 + i, "name": "Вася"})
	}
	c.host.mu.Lock()
	c.host.chatList, c.host.chatsWait = list, 500*time.Millisecond
	c.host.mu.Unlock()
	each := func(id int, text string, system bool, author int) {
		for i := 0; i < chats; i++ {
			c.mgr.Dispatch(Event{Type: "message", AccountID: "acc1", Data: map[string]any{"chatId": 100 + i, "messageId": id + i,
				"text": strings.ReplaceAll(text, "NN", fmt.Sprint(10+i)), "author": "Вася", "isMine": false, "system": system, "authorId": author}})
		}
	}
	wait := func(n int) {
		t.Helper()
		for end := time.Now().Add(5 * time.Second); len(c.host.sentList()) < n && time.Now().Before(end); {
			time.Sleep(10 * time.Millisecond)
		}
		if got := len(c.host.sentList()); got != n {
			t.Fatalf("отправок %d, ожидалось %d; журнал %v", got, n, c.logs("autoresponder"))
		}
	}
	each(1000, "Покупатель Вася оплатил заказ #ABCDNN. Лот.", true, 0)
	wait(maxPending)
	each(2000, "какая цена?", false, 7)
	wait(chats)
}

// Срабатывание таймера потеряно (очередь плагина полна): ответы не сдвигаются, на новый вопрос приходит его ответ.
func TestAutoresponderLostTimerDoesNotShiftReplies(t *testing.T) {
	t.Parallel()
	c := newARChatWith(t, map[string]any{"delay_sec": 0.0, "rules": "/^(?!x)(\\d+)+$/ => Это число.\nодин => 1\nдва => 2\nтри => 3"},
		func(e *env) { e.mgr.queueSize = 2 })
	c.buyer("один")
	c.waitLog("autoresponder", "автоответчик загружен")
	time.Sleep(100 * time.Millisecond)
	c.buyer(strings.Repeat("1", 45) + "!") // занимает поток плагина на секунду
	time.Sleep(100 * time.Millisecond)
	for i := 0; i < 6; i++ {
		c.buyer("хм")
	}
	c.waitLog("autoresponder", "setTimeout: очередь плагина переполнена")
	time.Sleep(time.Second)
	c.buyer("два")
	c.wantSent("1", "2")
	c.buyer("три")
	c.wantSent("1", "2", "3")
}

// Медленных выражений много: они не съедают всё время обработчика, и обычное правило срабатывает на то же сообщение.
func TestAutoresponderManySlowRegexes(t *testing.T) {
	t.Parallel()
	rules := ""
	for _, ch := range "abcdef" {
		rules += "/^(?!" + string(ch) + ")(\\d+)+$/ => Это число.\n"
	}
	c := newARChat(t, map[string]any{"delay_sec": 0.0, "rules": rules + "111 => Единицы."})
	c.buyer(strings.Repeat("1", 45) + "!")
	c.wantSent("Единицы.")
}

// Выражение, которое каждый раз чуть быстрее предела, тоже отключается: иначе поток сообщений занял бы плагин.
func TestAutoresponderAlmostSlowRegexIsPaused(t *testing.T) {
	t.Parallel()
	c := newARChat(t, map[string]any{"delay_sec": 0.0, "rules": "/^(?!x)(\\d+)+$/ => Это число.\nцен => Цена в лоте."})
	for i := 0; i < 20; i++ {
		c.buyer(strings.Repeat("1", 22) + "!")
	}
	c.buyer("какая цена?")
	c.wantSent("Цена в лоте.")
	if !c.hasLog("autoresponder", "слишком медленное") {
		t.Fatalf("выражение не отключено; журнал %v", c.logs("autoresponder"))
	}
}

// Покупатель оплатил и сразу спросил. Проверка оплаты ждёт список чатов, но благодарность всё равно уходит первой.
// Если благодарить не нужно, ответ на вопрос не застревает за ней в очереди.
func TestAutoresponderThanksBeforeNextAnswer(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		chat map[string]any
		want []string
	}{
		"собеседник":    {map[string]any{"id": 10, "name": "Вася"}, []string{"Спасибо за ABCD1234", "Скоро"}},
		"не собеседник": {map[string]any{"id": 10, "name": "Петя"}, []string{"Скоро"}},
		"чата нет":      {map[string]any{"id": 11, "name": "Вася"}, []string{"Скоро"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := newARChat(t, map[string]any{"delay_sec": 0.0, "rules": "когда => Скоро"})
			c.host.mu.Lock()
			c.host.chatList, c.host.chatsWait = []map[string]any{tc.chat}, 900*time.Millisecond
			c.host.mu.Unlock()
			c.paid("ABCD1234")
			c.buyer("когда выдадите?")
			c.wantSent(tc.want...)
		})
	}
}
