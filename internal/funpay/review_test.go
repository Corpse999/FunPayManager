package funpay

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"testing"
)

func TestReplyReview(t *testing.T) {
	f, c := authedSite(t)
	f.handle("/orders/review", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"content":"<div class=\"review-item\">ok</div>"}`))
	})
	if err := c.ReplyReview(context.Background(), "ABCD1234", "Спасибо за отзыв!"); err != nil {
		t.Fatal(err)
	}
	reqs := f.requests("/orders/review")
	if len(reqs) != 1 {
		t.Fatalf("requests: %d", len(reqs))
	}
	r := reqs[0]
	me, _ := c.me()
	if r.Method != http.MethodPost || r.Form.Get("orderId") != "ABCD1234" || r.Form.Get("text") != "Спасибо за отзыв!" ||
		r.Form.Get("csrf_token") != c.csrfToken() || r.Form.Get("authorId") == "" || r.Form.Get("authorId") != itoa64(me) ||
		r.Header.Get("X-Requested-With") != "XMLHttpRequest" {
		t.Fatalf("bad request: %+v", r.Form)
	}
}

func itoa64(n int64) string { return strconv.FormatInt(n, 10) }

func TestReplyReviewRejected(t *testing.T) {
	f, c := authedSite(t)
	f.handle("/orders/review", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"error":1,"msg":"Отзыв не найден"}`))
	})
	err := c.ReplyReview(context.Background(), "ABCD1234", "текст")
	var re *ReviewError
	if !errors.As(err, &re) || re.Reason != "Отзыв не найден" || re.OrderID != "ABCD1234" {
		t.Fatalf("%v", err)
	}
	// ответ без подтверждения успеха — ошибка разбора, а не успех
	f.handle("/orders/review", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(`{}`)) })
	var pe *ParseError
	if err := c.ReplyReview(context.Background(), "ABCD1234", "текст"); !errors.As(err, &pe) {
		t.Fatalf("%v", err)
	}
}

func TestReplyReviewValidation(t *testing.T) {
	f, c := authedSite(t)
	for _, id := range []string{"", "#ABCD1234", "AB", "ABCD1234/../x", "ABCD 1234"} {
		if err := c.ReplyReview(context.Background(), id, "текст"); err == nil {
			t.Fatalf("order %q accepted", id)
		}
	}
	if err := c.ReplyReview(context.Background(), "ABCD1234", "  "); err == nil {
		t.Fatal("empty text accepted")
	}
	if n := len(f.requests("/orders/review")); n != 0 {
		t.Fatalf("invalid input reached the site: %d", n)
	}
}

const orderPageReview = `<html><body><div class="param-item"><h5>Игра</h5><div>Dota 2</div></div>
<div class="param-item"><h5>Краткое описание</h5><div>Аккаунт,
  100 уровень</div></div><div class="order-review"><div class="review-container"><div class="review-item">
<div class="review-item-row"><div class="review-item-rating"><div class="rating"><div class="rating%d"><i></i></div></div></div>
<div class="review-item-text">Всё отлично,  спасибо</div></div>%s</div></div></div></body></html>`

func TestParseOrderReview(t *testing.T) {
	r, err := parseOrderReview(fmt.Sprintf(orderPageReview, 4, ""))
	if err != nil || !r.Exists || r.Stars != 4 || r.Text != "Всё отлично,  спасибо" || r.HasReply || r.Lot != "Аккаунт, 100 уровень" {
		t.Fatalf("%+v %v", r, err)
	}
	r, err = parseOrderReview(fmt.Sprintf(orderPageReview, 2, `<div class="review-item-answer review-compiled-reply"><div>Нам жаль</div></div>`))
	if err != nil || r.Stars != 2 || !r.HasReply {
		t.Fatalf("%+v %v", r, err)
	}
	// класс оценки на самом .rating; блок только с классом review-item-answer (форма ответа) ответом не считается
	r, err = parseOrderReview(`<div class="order-review"><div class="rating rating3"></div><div class="review-item-answer"><button>Ответить</button></div></div>`)
	if err != nil || r.Stars != 3 || r.HasReply || r.Lot != "" {
		t.Fatalf("%+v %v", r, err)
	}
	// блок отзыва есть, оценки нет: отзыва ещё нет
	r, err = parseOrderReview(`<div class="order-review"><div class="review-container"></div></div>`)
	if err != nil || r.Exists {
		t.Fatalf("%+v %v", r, err)
	}
	// блока отзыва нет вовсе: это ошибка, а не «отзыва нет»
	var pe *ParseError
	if _, err := parseOrderReview(`<html><body>Заказ</body></html>`); !errors.As(err, &pe) {
		t.Fatalf("%v", err)
	}
}

func TestOrderReviewRequest(t *testing.T) {
	f, c := authedSite(t)
	f.handle("/orders/ABCD1234/", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(fmt.Sprintf(orderPageReview, 5, "")))
	})
	r, err := c.OrderReview(context.Background(), "ABCD1234")
	if err != nil || r.Stars != 5 {
		t.Fatalf("%+v %v", r, err)
	}
	if _, err := c.OrderReview(context.Background(), "../x/abc"); err == nil {
		t.Fatal("invalid order id accepted")
	}
}

func TestReviewOrder(t *testing.T) {
	for text, want := range map[string]string{
		"Покупатель yarmiss написал отзыв к заказу #QKVHWUVD.":                       "QKVHWUVD",
		"Покупатель yarmiss изменил отзыв к заказу #QKVHWUVD.":                       "QKVHWUVD",
		"The buyer yarmiss has given feedback to the order #QKVHWUVD.":               "QKVHWUVD",
		"The buyer yarmiss has edited their feedback to the order #QKVHWUVD.":        "QKVHWUVD",
		"Покупатель yarmiss удалил отзыв к заказу #QKVHWUVD.":                        "",
		"Продавец shop ответил на отзыв к заказу #QKVHWUVD.":                         "",
		"Покупатель yarmiss оплатил заказ #QKVHWUVD. Лот: написал отзыв к заказу #X": "",
		"Покупатель yarmiss написал отзыв к заказу #QKVHWUVDQKVHWUVD.":               "",
		"Покупатель Shop написал отзыв к заказу #QKVHWUVD.":                          "", // покупали мы
	} {
		if got := reviewOrder(text, "shop"); got != want {
			t.Errorf("%q: %q, нужно %q", text, got, want)
		}
	}
}
