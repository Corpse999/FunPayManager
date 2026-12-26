package core

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"funpay-manager/internal/funpay"
	"funpay-manager/internal/plugins"
)

// Оценку из отзыва получают и панель, и плагины. Если страница заказа не открылась, сообщение приходит без неё.
func TestReviewStarsInEvents(t *testing.T) {
	msg := func(id, author int, text string) string {
		return `{"id":` + strconv.Itoa(id) + `,"author":` + strconv.Itoa(author) + `,"html":"<div class=\"chat-msg-text\">` + text + `</div>"}`
	}
	texts := []string{
		"Покупатель Buyer написал отзыв к заказу #GOOD0001.",
		"Покупатель Buyer изменил отзыв к заказу #GOOD0001.",
		"Покупатель Buyer написал отзыв к заказу #FAIL0001.",
	}
	const fake = "Покупатель Buyer написал отзыв к заказу #FAKE0001." // набрал сам покупатель
	var later atomic.Bool
	var polls, pages, fakes atomic.Int32
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			_, _ = w.Write(fixture(t, "init_ok.html"))
		case "/runner/":
			tag, last := "a", 5100
			if later.Load() {
				tag, last = "b", 5104
			}
			polls.Add(1)
			_, _ = fmt.Fprintf(w, `{"objects":[{"type":"chat_bookmarks","tag":"%s","data":{"html":"<a class=\"contact-item unread\" data-id=\"2003\" data-node-msg=\"%d\"><div class=\"media-user-name\">Buyer</div><div class=\"contact-item-message\">hi</div></a>"}}]}`, tag, last)
		case "/chat/history":
			_, _ = w.Write([]byte(`{"chat":{"node":{"id":2003},"messages":[` + strings.Join([]string{msg(5100, 2003, "old"),
				msg(5101, 0, texts[0]), msg(5102, 0, texts[1]), msg(5103, 0, texts[2]), msg(5104, 2003, fake)}, ",") + `]}}`))
		case "/orders/GOOD0001/":
			pages.Add(1)
			_, _ = w.Write([]byte(`<div class="order-review"><div class="rating rating4"></div><div class="review-item-text">Норм</div></div>`))
		case "/orders/FAKE0001/":
			fakes.Add(1)
			http.NotFound(w, r)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(site.Close)
	c, rec := newCoreWith(t, nil, nil, func(cfg *Config) { cfg.BaseURL = site.URL })
	if err := c.CreateVault(testPwd); err != nil {
		t.Fatal(err)
	}
	id := addAcc(t, c)
	waitFor(t, "первый опрос", func() bool { return polls.Load() >= 2 })
	later.Store(true)
	waitFor(t, "сообщения", func() bool { return len(rec.pluginEvents("message")) >= 4 })

	want := map[string]int{texts[0]: 4, texts[1]: 4, texts[2]: 0, fake: 0}
	for _, e := range rec.pluginEvents("message") {
		d := e.Data.(map[string]any)
		if d["stars"] != want[d["text"].(string)] {
			t.Errorf("плагинам: %v, оценка %v", d["text"], d["stars"])
		}
	}
	orders := map[string]string{texts[0]: "GOOD0001", texts[1]: "GOOD0001", texts[2]: "FAIL0001", fake: ""}
	rec.mu.Lock()
	shown := 0
	for _, e := range rec.emitted {
		if d, ok := e.data.(EventDTO); ok && d.Type == string(funpay.EventNewMessage) {
			shown++
			if m := d.Message; m.Stars != want[m.Text] || m.ReviewOrder != orders[m.Text] {
				t.Errorf("панели: %+v", m)
			}
		}
	}
	rec.mu.Unlock()
	if shown != 4 {
		t.Errorf("событий панели %d, нужно 4", shown)
	}
	if pages.Load() != 1 || fakes.Load() != 0 {
		t.Errorf("страница отзыва прочитана %d раз, страница из текста покупателя - %d", pages.Load(), fakes.Load())
	}

	// по кнопке в чате отзыв читается целиком; в истории отмечены только настоящие уведомления
	r, err := c.OrderReview(t.Context(), id, "GOOD0001")
	if err != nil || !r.Exists || r.Stars != 4 || r.Text != "Норм" {
		t.Errorf("отзыв: %+v %v", r, err)
	}
	if _, err := c.OrderReview(t.Context(), id, "../x"); err == nil {
		t.Error("принят некорректный номер заказа")
	}
	hist, err := c.GetChatHistory(t.Context(), id, 2003, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range hist {
		if m.ReviewOrder != orders[m.Text] {
			t.Errorf("история: %+v", m)
		}
	}
}

// reviewSite — сайт с одним чатом. После next() в нём появляются сообщения msgs: {автор, текст}, 0 — FunPay, 1001 — продавец.
type reviewSite struct {
	*httptest.Server
	mu    sync.Mutex
	msgs  [][2]string
	pages []string
	homes int
}

func newReviewSite(t *testing.T, page http.HandlerFunc) *reviewSite {
	t.Helper()
	f := &reviewSite{msgs: [][2]string{{"2003", "old"}}}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		msgs := f.msgs
		switch {
		case r.URL.Path == "/":
			f.homes++
		case strings.HasPrefix(r.URL.Path, "/orders/"):
			f.pages = append(f.pages, r.URL.Path)
		}
		f.mu.Unlock()
		switch {
		case r.URL.Path == "/":
			_, _ = w.Write(fixture(t, "init_ok.html"))
		case r.URL.Path == "/runner/":
			_, _ = fmt.Fprintf(w, `{"objects":[{"type":"chat_bookmarks","tag":"t%d","data":{"html":"<a class=\"contact-item unread\" data-id=\"2003\" data-node-msg=\"%d\"><div class=\"media-user-name\">Buyer</div><div class=\"contact-item-message\">hi</div></a>"}}]}`, len(msgs), 5100+len(msgs))
		case r.URL.Path == "/chat/history":
			var out []string
			for i, m := range msgs {
				out = append(out, fmt.Sprintf(`{"id":%d,"author":%s,"html":"<div class=\"chat-msg-text\">%s</div>"}`, 5101+i, m[0], m[1]))
			}
			_, _ = w.Write([]byte(`{"chat":{"node":{"id":2003},"messages":[` + strings.Join(out, ",") + `]}}`))
		default:
			page(w, r)
		}
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *reviewSite) add(msgs ...[2]string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.msgs = append(append([][2]string{}, f.msgs...), msgs...)
}

func (f *reviewSite) counts() (pages, homes int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.pages), f.homes
}

func reviewNotice(order string) [2]string {
	return [2]string{"0", "Покупатель Buyer написал отзыв к заказу #" + order + "."}
}

// Пока читается страница заказа, сообщения не должны расходиться: иначе автоответчик ответит на вопрос, на который
// продавец уже ответил сам.
func TestReviewReadDoesNotSplitMessages(t *testing.T) {
	site := newReviewSite(t, func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(700 * time.Millisecond)
		_, _ = w.Write([]byte(`<div class="order-review"><div class="rating rating5"></div></div>`))
	})
	var mu sync.Mutex
	var at []time.Time
	var stars []any
	c, _ := newCoreWith(t, nil, nil, func(cfg *Config) {
		cfg.BaseURL = site.URL
		cfg.OnPluginEvent = func(e plugins.Event) {
			if d, ok := e.Data.(map[string]any); ok && e.Type == "message" {
				mu.Lock()
				at, stars = append(at, time.Now()), append(stars, d["stars"])
				mu.Unlock()
			}
		}
	})
	if err := c.CreateVault(testPwd); err != nil {
		t.Fatal(err)
	}
	id := addAcc(t, c)
	waitFor(t, "аккаунт в сети", func() bool { return state(t, c, id).State == StateOnline })
	time.Sleep(200 * time.Millisecond) // первый опрос запомнил старое сообщение
	site.add([2]string{"2003", "вопрос"}, reviewNotice("GOOD0001"), [2]string{"1001", "ответ продавца"})
	waitFor(t, "сообщения", func() bool { mu.Lock(); defer mu.Unlock(); return len(at) >= 3 })
	mu.Lock()
	defer mu.Unlock()
	if gap := at[2].Sub(at[0]); gap > 300*time.Millisecond {
		t.Errorf("между вопросом и ответом продавца %v", gap)
	}
	if fmt.Sprint(stars) != "[0 5 0]" {
		t.Errorf("оценки %v", stars)
	}
}

// После отказа FunPay или трёх других ошибок подряд страницы заказов больше не запрашиваются, а сообщения приходят без оценки.
func TestReviewReadStopsWhenRefused(t *testing.T) {
	for code, max := range map[int]int{429: 1, 403: 2, 500: 6} { // 403: ещё одна попытка после обновления сессии; 500: по две на отзыв
		t.Run(strconv.Itoa(code), func(t *testing.T) {
			site := newReviewSite(t, func(w http.ResponseWriter, r *http.Request) { http.Error(w, "нет", code) })
			c, rec := newCoreWith(t, nil, nil, func(cfg *Config) { cfg.BaseURL = site.URL })
			if err := c.CreateVault(testPwd); err != nil {
				t.Fatal(err)
			}
			id := addAcc(t, c)
			waitFor(t, "аккаунт в сети", func() bool { return state(t, c, id).State == StateOnline })
			time.Sleep(200 * time.Millisecond)
			_, before := site.counts()
			site.add(reviewNotice("AAAA0001"), reviewNotice("AAAA0002"), reviewNotice("AAAA0003"))
			waitFor(t, "сообщения", func() bool { return len(rec.pluginEvents("message")) >= 3 })
			site.add(reviewNotice("AAAA0004")) // следующий опрос
			waitFor(t, "четвёртое сообщение", func() bool { return len(rec.pluginEvents("message")) >= 4 })
			if pages, homes := site.counts(); pages != max || homes-before > 1 {
				t.Errorf("страниц %d (нужно %d), входов %d", pages, max, homes-before)
			}
			for _, e := range rec.pluginEvents("message") {
				if s := e.Data.(map[string]any)["stars"]; s != 0 {
					t.Errorf("оценка %v", s)
				}
			}
		})
	}
}

// Страница заказа может показать отзыв не сразу.
func TestReviewReadIsRepeated(t *testing.T) {
	var n atomic.Int32
	site := newReviewSite(t, func(w http.ResponseWriter, r *http.Request) {
		if n.Add(1) == 1 {
			_, _ = w.Write([]byte(`<div class="order-review"></div>`))
			return
		}
		_, _ = w.Write([]byte(`<div class="order-review"><div class="rating rating3"></div></div>`))
	})
	c, rec := newCoreWith(t, nil, nil, func(cfg *Config) { cfg.BaseURL = site.URL })
	if err := c.CreateVault(testPwd); err != nil {
		t.Fatal(err)
	}
	id := addAcc(t, c)
	waitFor(t, "аккаунт в сети", func() bool { return state(t, c, id).State == StateOnline })
	time.Sleep(200 * time.Millisecond)
	site.add(reviewNotice("GOOD0001"))
	waitFor(t, "сообщение", func() bool { return len(rec.pluginEvents("message")) >= 1 })
	if s := rec.pluginEvents("message")[0].Data.(map[string]any)["stars"]; s != 3 {
		t.Errorf("оценка %v", s)
	}
}
