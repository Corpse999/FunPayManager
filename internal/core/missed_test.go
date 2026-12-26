package core

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"funpay-manager/internal/funpay"
)

// Оплата, «привет» и ответ продавца пришли между опросами: плагины получают всё по порядку, панель — последнее сообщение
// и чужие перед ним с отметкой Missed: о них нужно оповестить, а перечитывать из-за них чат - нет.
func TestMessagesBetweenPollsReachPlugins(t *testing.T) {
	const sellerID = 1001 // из init_ok.html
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
				_, _ = w.Write([]byte(contact("b", 5104)))
			} else {
				_, _ = w.Write([]byte(contact("a", 5100)))
			}
			polls.Add(1)
		case "/chat/history":
			_, _ = w.Write([]byte(`{"chat":{"node":{"id":2003},"messages":[` +
				strings.Join([]string{msg(5100, 2003, "old"), msg(5101, 0, paid), msg(5102, 2003, "hi"), msg(5103, sellerID, "первый ответ"), msg(5104, sellerID, "ответ")}, ",") + `]}}`))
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
	waitFor(t, "сообщения", func() bool { return len(rec.pluginEvents("message")) >= 4 })
	seen := polls.Load()
	waitFor(t, "ещё опросы", func() bool { return polls.Load() >= seen+3 })

	evs := rec.pluginEvents("message")
	if len(evs) != 4 {
		t.Fatalf("событий плагинам %d, ожидалось 4: %+v", len(evs), evs)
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
			shown = append(shown, fmt.Sprint(d.Message.Text, d.Missed, d.Message.Mine))
		}
	}
	if want := []string{paid + "true false", "hitrue false", "ответfalse true"}; !slices.Equal(shown, want) {
		t.Fatalf("события панели: %q", shown)
	}
}
