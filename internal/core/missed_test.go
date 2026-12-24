package core

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"funpay-manager/internal/funpay"
)

// Оплата и «привет» пришли между опросами: плагины получают оба сообщения по порядку, а панель — одно событие
// с последним сообщением (на каждое событие она перечитывает историю чата).
func TestMessagesBetweenPollsReachPlugins(t *testing.T) {
	contact := func(tag string, last int) string {
		return `{"objects":[{"type":"chat_bookmarks","tag":"` + tag + `","data":{"html":"<a class=\"contact-item unread\" data-id=\"2003\" data-node-msg=\"` +
			strconv.Itoa(last) + `\"><div class=\"media-user-name\">Buyer</div><div class=\"contact-item-message\">hi</div></a>"}}]}`
	}
	msg := func(id, author int, text string) string {
		return `{"id":` + strconv.Itoa(id) + `,"author":` + strconv.Itoa(author) + `,"html":"<div class=\"chat-msg-text\">` + text + `</div>"}`
	}
	const paid = "Покупатель Buyer оплатил заказ #ABCD1234. Лот."
	var later atomic.Bool
	var polls atomic.Int32
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			_, _ = w.Write(fixture(t, "init_ok.html"))
		case "/runner/":
			if later.Load() {
				_, _ = w.Write([]byte(contact("b", 5102)))
			} else {
				_, _ = w.Write([]byte(contact("a", 5100)))
			}
			polls.Add(1)
		case "/chat/history":
			_, _ = w.Write([]byte(`{"chat":{"node":{"id":2003},"messages":[` +
				strings.Join([]string{msg(5100, 2003, "old"), msg(5101, 0, paid), msg(5102, 2003, "hi")}, ",") + `]}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer site.Close()
	c, rec := newCore(t, nil, nil)
	c.cfg.BaseURL = site.URL
	if err := c.CreateVault(testPwd); err != nil {
		t.Fatal(err)
	}
	addAcc(t, c)
	waitFor(t, "первый опрос", func() bool { return polls.Load() >= 2 })
	later.Store(true)
	waitFor(t, "сообщения", func() bool { return len(rec.pluginEvents("message")) >= 1 })
	seen := polls.Load()
	waitFor(t, "ещё опросы", func() bool { return polls.Load() >= seen+3 })

	evs := rec.pluginEvents("message")
	if len(evs) != 2 {
		t.Fatalf("событий плагинам %d, ожидалось 2: %+v", len(evs), evs)
	}
	first, second := evs[0].Data.(map[string]any), evs[1].Data.(map[string]any)
	if first["text"] != paid || first["system"] != true || second["text"] != "hi" || second["system"] != false {
		t.Fatalf("%+v\n%+v", first, second)
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	var shown []string
	for _, e := range rec.emitted {
		if d, ok := e.data.(EventDTO); ok && d.Type == string(funpay.EventNewMessage) {
			shown = append(shown, d.Message.Text)
		}
	}
	if len(shown) != 1 || shown[0] != "hi" {
		t.Fatalf("события панели: %q", shown)
	}
}
