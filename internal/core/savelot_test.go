package core

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"funpay-manager/internal/funpay"
)

// Пока форма открыта в панели, лот на сайте меняется: чужие изменения не откатываются.
func TestSaveLotDoesNotRevertSiteChanges(t *testing.T) {
	var mu sync.Mutex
	var posted []url.Values
	home := fixture(t, "init_ok.html")
	// с момента открытия формы amount на сайте уменьшился с 5 до 3
	form := strings.Replace(string(fixture(t, "offer_edit.html")), `name="amount" class="form-control" value="5"`, `name="amount" class="form-control" value="3"`, 1)
	// и на сайте уже выбран вариант radio, который при открытии был пуст
	form = strings.Replace(form, `name="empty_radio" value="x"`, `name="empty_radio" value="x" checked`, 1)
	if !strings.Contains(form, `value="3"`) || !strings.Contains(form, `value="x" checked`) {
		t.Fatal("фикстура формы изменилась")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			_, _ = w.Write(home)
		case "/runner/":
			_, _ = w.Write(fixture(t, "runner_chats.json"))
		case "/chat/history":
			_, _ = w.Write([]byte(history2004))
		case "/lots/offerEdit":
			_, _ = w.Write([]byte(form))
		case "/lots/offerSave":
			_ = r.ParseForm()
			mu.Lock()
			posted = append(posted, r.PostForm)
			mu.Unlock()
			_, _ = w.Write(fixture(t, "offer_save_ok.json"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c, _ := newCore(t, &fakeSite{srv: srv}, nil)
	if err := c.CreateVault(testPwd); err != nil {
		t.Fatal(err)
	}
	id := addAcc(t, c)
	waitFor(t, "online", func() bool { return state(t, c, id).State == StateOnline })
	type m = map[string]any
	save := func(values, base m) *SaveLotResult {
		t.Helper()
		r, err := c.SaveLot(t.Context(), id, 900001, 0, values, base)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	last := func(n int) url.Values {
		t.Helper()
		mu.Lock()
		defer mu.Unlock()
		if len(posted) != n {
			t.Fatalf("сохранений %d, ожидалось %d", len(posted), n)
		}
		if n == 0 {
			return nil
		}
		return posted[n-1]
	}
	// меняется только цена: количество уходит свежее
	if r := save(m{"price": "60"}, m{"price": "54.99"}); !r.OK {
		t.Fatalf("%+v", r)
	}
	if v := last(1); v.Get("price") != "60" || v.Get("amount") != "3" {
		t.Fatalf("price=%q amount=%q", v.Get("price"), v.Get("amount"))
	}
	// правка поля, которое изменилось и на сайте: конфликт, ничего не отправлено
	if r := save(m{"amount": "6", "price": "61"}, m{"amount": "5", "price": "54.99"}); r.OK || r.FieldErrors["amount"] == "" || r.FieldErrors["price"] != "" || r.Message == "" {
		t.Fatalf("%+v", r)
	}
	last(1)
	// нет исходного значения изменяемого поля — тоже конфликт
	if r := save(m{"amount": "6"}, m{"price": "54.99"}); r.OK {
		t.Fatalf("%+v", r)
	}
	last(1)
	// вариант radio появился, поле исчезло или стало скрытым — конфликт
	for name, was := range (m{"empty_radio": "", "gone": "1", "offer_id": "900001"}) {
		if r := save(m{name: "y"}, m{name: was}); r.OK || r.FieldErrors[name] == "" {
			t.Fatalf("%s: %+v", name, r)
		}
	}
	last(1)
	// checkbox и множественный выбор сверяются так же
	if r := save(m{"active": false, "tags[]": []any{"t3"}}, m{"active": true, "tags[]": []any{"t1", "t2"}}); !r.OK {
		t.Fatalf("%+v", r)
	}
	if v := last(2); v.Get("active") == "1" || strings.Join(v["tags[]"], ",") != "t3" {
		t.Fatalf("active=%q tags=%q", v["active"], v["tags[]"])
	}
	// старая панель исходных значений не присылает
	if r := save(m{"amount": "6"}, nil); !r.OK {
		t.Fatalf("%+v", r)
	}
	if v := last(3); v.Get("amount") != "6" {
		t.Fatalf("amount=%q", v.Get("amount"))
	}
}

// Превью с текстом уведомления о заказе сверяется с историей: там видно, что его написал покупатель.
func TestOrderPreviewIsCheckedAgainstHistory(t *testing.T) {
	site := newSite(t)
	cl, err := funpay.New(funpay.Config{GoldenKey: testKey, BaseURL: site.srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	preview := func(text string) funpay.Event {
		return funpay.Event{Type: funpay.EventNewMessage, ChatID: 2004,
			Message: &funpay.Message{ID: 5200, Text: text, Author: "Buyer_Three", MineKnown: true}}
	}
	w := &worker{}
	if m := w.fullMessage(t.Context(), cl, preview("Покупатель Buyer_Three оплатил заказ #FAKE0001.")); m.AuthorID != 2004 || m.System {
		t.Fatalf("авторство не проверено: %+v", m)
	}
	for i := 0; i < 10; i++ { // сверок за опрос не больше maxOrderChecks
		w.fullMessage(t.Context(), cl, preview("заказ #FAKE0001"))
	}
	if w.orderChecks != maxOrderChecks {
		t.Fatalf("сверок %d", w.orderChecks)
	}
	before := site.total.Load()
	if m := w.fullMessage(t.Context(), cl, preview("заказ #FAKE0001")); m.System || site.total.Load() != before {
		t.Fatalf("лимит сверок не действует: %+v", m)
	}
	if m := w.fullMessage(t.Context(), cl, preview("Привет, я #1")); m.AuthorID != 0 || site.total.Load() != before {
		t.Fatalf("лишний запрос истории: %+v", m)
	}
}
