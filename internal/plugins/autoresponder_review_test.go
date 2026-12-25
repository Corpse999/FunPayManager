package plugins

import (
	"errors"
	"regexp"
	"strings"
	"testing"
	"time"
)

var (
	reviewRetryRe = regexp.MustCompile(`(?m)^var REVIEW_RETRY = \[.*\];`)
	reviewWaitRe  = regexp.MustCompile(`(?m)^var REVIEW_MAX_WAIT = \d+;`)
	reviewLimitRe = regexp.MustCompile(`(?m)^var REVIEW_LIMITED = \d+;`)
)

// newReviewChat — автоответчик с ответом на 5★ и паузами между попытками retry (список JS в мс).
func newReviewChat(t *testing.T, retry string, setup func(h *fakeHost)) *arChat {
	t.Helper()
	e := newEnv(t, 5*time.Second)
	e.host.mu.Lock()
	e.host.chatList = []map[string]any{{"id": 10, "name": "Вася"}}
	e.host.orderRev = map[string]map[string]any{}
	setup(e.host)
	e.host.mu.Unlock()
	installAutoresponderWith(t, e, map[string]any{"delay_sec": 0.0, "greet_enabled": false, "order_paid_text": "Спасибо за {order}",
		"review_5": "Спасибо, {buyer}!"}, func(js string) string {
		js = reviewWaitRe.ReplaceAllString(js, "var REVIEW_MAX_WAIT = 2000;")
		js = reviewLimitRe.ReplaceAllString(js, "var REVIEW_LIMITED = 200;")
		return reviewRetryRe.ReplaceAllString(js, "var REVIEW_RETRY = ["+retry+"];")
	})
	e.waitLog("autoresponder", "известных чатов отмечено")
	return &arChat{env: e, id: 100}
}

func fiveStars() map[string]any {
	return map[string]any{"exists": true, "stars": 5, "text": "супер", "hasReply": false}
}

func (c *arChat) review(order string) {
	c.msg("FunPay", "Покупатель Вася написал отзыв к заказу #"+order+".", false, true, 0)
}

// wantReviews ждёт ответов под отзывами и проверяет, что лишних нет.
func (c *arChat) wantReviews(orders ...string) {
	c.t.Helper()
	for end := time.Now().Add(6 * time.Second); len(c.host.reviewList()) < len(orders) && time.Now().Before(end); {
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(700 * time.Millisecond)
	got := c.host.reviewList()
	ok := len(got) == len(orders)
	for i := 0; ok && i < len(orders); i++ {
		ok = got[i] == "acc1|"+orders[i]+"|Спасибо, Вася!"
	}
	if !ok {
		c.t.Fatalf("ответы на отзывы %q, ожидались %q; журнал %v", got, orders, c.logs("autoresponder"))
	}
}

// Разовый сбой не должен оставлять отзыв без ответа: уведомление о нём больше не придёт.
func TestAutoresponderReviewRetry(t *testing.T) {
	once := func(n int) error {
		if n == 0 {
			return errors.New("сайт не ответил")
		}
		return nil
	}
	for name, setup := range map[string]func(h *fakeHost){
		"страница заказа не открылась": func(h *fakeHost) {
			h.orderRev["ABCD1234"] = fiveStars()
			h.onReview = once
		},
		"отзыв ещё не появился на странице": func(h *fakeHost) {
			h.onReview = func(n int) error { // вызывается под h.mu
				if n == 1 {
					h.orderRev["ABCD1234"] = fiveStars()
				}
				return nil
			}
		},
		"сайт не принял ответ": func(h *fakeHost) {
			h.orderRev["ABCD1234"] = fiveStars()
			h.onReply = once
		},
		"ответ опубликован, но подтверждение потерялось": func(h *fakeHost) {
			h.orderRev["ABCD1234"] = fiveStars()
			h.onReply = func(n int) error {
				h.reviews = append(h.reviews, "acc1|ABCD1234|Спасибо, Вася!")
				h.orderRev["ABCD1234"]["hasReply"] = true
				return errors.New("результат неизвестен")
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := newReviewChat(t, "300, 300, 300", setup)
			c.review("ABCD1234")
			c.wantReviews("ABCD1234")
		})
	}
}

// Чат покупателя мог ещё не появиться в списке.
func TestAutoresponderReviewChatNotListedYet(t *testing.T) {
	t.Parallel()
	c := newReviewChat(t, "300, 300, 300", func(h *fakeHost) { h.orderRev["ABCD1234"] = fiveStars() })
	c.host.mu.Lock()
	list := c.host.chatList
	c.host.chatList = []map[string]any{{"id": 99, "name": "Другой"}}
	c.host.mu.Unlock()
	c.review("ABCD1234")
	time.Sleep(600 * time.Millisecond)
	c.host.mu.Lock()
	c.host.chatList = list
	c.host.mu.Unlock()
	c.wantReviews("ABCD1234")
}

// Ответ под отзывом в чат не уходит, поэтому лимит автоответов чата на него не действует.
func TestAutoresponderReviewIgnoresChatLimit(t *testing.T) {
	t.Parallel()
	c := newReviewChat(t, "300", func(h *fakeHost) {
		for _, o := range []string{"REVIEW01", "REVIEW02", "REVIEW03"} {
			h.orderRev[o] = fiveStars()
		}
	})
	for _, o := range []string{"PAID0001", "PAID0002", "PAID0003", "PAID0004"} {
		c.paid(o)
	}
	c.wantSent("Спасибо за PAID0001", "Спасибо за PAID0002", "Спасибо за PAID0003", "Спасибо за PAID0004")
	c.review("REVIEW01")
	c.review("REVIEW02")
	c.review("REVIEW03")
	c.wantReviews("REVIEW01", "REVIEW02", "REVIEW03")
}

// Ожидающий отзыв переживает перезапуск плагина или ноды.
func TestAutoresponderReviewSurvivesRestart(t *testing.T) {
	t.Parallel()
	c := newReviewChat(t, "1500, 300", func(h *fakeHost) {
		h.orderRev["ABCD1234"] = fiveStars()
		h.onReview = func(n int) error {
			if n == 0 {
				return errors.New("сайт не ответил")
			}
			return nil
		}
	})
	c.review("ABCD1234")
	c.waitLog("autoresponder", "сайт не ответил")
	if err := c.mgr.Disable("autoresponder"); err != nil {
		t.Fatal(err)
	}
	if err := c.mgr.Enable("autoresponder"); err != nil {
		t.Fatal(err)
	}
	c.wantReviews("ABCD1234")
}

// Попытки конечны, и продавец узнаёт, что отвечать нужно самому.
func TestAutoresponderReviewGivesUp(t *testing.T) {
	t.Parallel()
	c := newReviewChat(t, "100, 100", func(h *fakeHost) {})
	c.review("ABCD1234")
	c.waitLog("autoresponder", "ответьте вручную")
	time.Sleep(500 * time.Millisecond)
	c.host.mu.Lock()
	reads := c.host.reads
	c.host.mu.Unlock()
	if reads != 3 {
		t.Fatalf("страница заказа прочитана %d раз, нужно 3", reads)
	}
	c.wantReviews()
	if n := strings.Count(strings.Join(c.logs("autoresponder"), "\n"), "ответьте вручную"); n != 1 {
		t.Fatalf("сообщений об отказе %d", n)
	}
}

func (c *arChat) status(state string) {
	c.mgr.Dispatch(Event{Type: "account_status", AccountID: "acc1", Data: map[string]any{"state": state, "username": "Me", "error": ""}})
}

func (c *arChat) waitReads(n int) {
	c.t.Helper()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		c.host.mu.Lock()
		reads := c.host.reads
		c.host.mu.Unlock()
		if reads >= n {
			time.Sleep(100 * time.Millisecond) // ответ дошёл до плагина
			return
		}
	}
	c.t.Fatalf("не дождались чтения №%d; журнал %v", n, c.logs("autoresponder"))
}

// Пока аккаунт не подключён, попытки не расходуются.
func TestAutoresponderReviewWaitsForAccount(t *testing.T) {
	t.Parallel()
	c := newReviewChat(t, "100", func(h *fakeHost) {
		h.orderRev["ABCD1234"] = fiveStars()
		h.onReview = func(n int) error {
			if n < 2 {
				return errors.New("Аккаунт не подключён (выключен или ещё не запущен)")
			}
			return nil
		}
	})
	c.review("ABCD1234")
	for n := 1; n <= 2; n++ {
		c.waitReads(n)
		c.status("online")
	}
	c.wantReviews("ABCD1234")
}

// Часы перевели назад: время попытки оказалось далеко в будущем, но ждать его не нужно.
func TestAutoresponderReviewClockMovedBack(t *testing.T) {
	t.Parallel()
	c := newReviewChat(t, "3600000", func(h *fakeHost) {
		h.orderRev["ABCD1234"] = fiveStars()
		h.onReview = func(n int) error {
			if n == 0 {
				return errors.New("сайт не ответил")
			}
			return nil
		}
	})
	c.review("ABCD1234")
	c.wantReviews("ABCD1234")
}

var errBadKey = errors.New("Ключ golden_key недействителен или истёк")

// Ключ недействителен, аккаунт не в сети: попытка не расходуется, ответ уходит после исправления ключа.
func TestAutoresponderReviewWaitsForKey(t *testing.T) {
	t.Parallel()
	c := newReviewChat(t, "", func(h *fakeHost) {
		h.orderRev["ABCD1234"] = fiveStars()
		h.onReview = func(n int) error {
			if n == 0 {
				return errBadKey
			}
			return nil
		}
	})
	c.status("unauthorized")
	c.review("ABCD1234")
	c.waitReads(1)
	c.status("online")
	c.wantReviews("ABCD1234")
}

// Отказ 403 на странице заказа выглядит как недействительный ключ, но аккаунт в сети: это обычная неудача,
// и продавец узнаёт о ней после последней попытки, а не через неделю.
func TestAutoresponderReviewForbiddenWhileOnline(t *testing.T) {
	t.Parallel()
	c := newReviewChat(t, "100", func(h *fakeHost) {
		h.onReview = func(int) error { return errBadKey }
	})
	c.status("online")
	c.review("ABCD1234")
	c.waitLog("autoresponder", "ответьте вручную")
	c.host.mu.Lock()
	reads := c.host.reads
	c.host.mu.Unlock()
	if reads != 2 {
		t.Fatalf("попыток %d, нужно 2", reads)
	}
}

// Отказ ноды из-за частоты запросов до сайта не доходит: попытка не расходуется.
func TestAutoresponderReviewRateLimited(t *testing.T) {
	t.Parallel()
	c := newReviewChat(t, "", func(h *fakeHost) {
		h.orderRev["ABCD1234"] = fiveStars()
		h.onReview = func(n int) error {
			if n < 2 {
				return errors.New("слишком частые запросы, повторите позже")
			}
			return nil
		}
	})
	c.review("ABCD1234")
	c.wantReviews("ABCD1234")
}
