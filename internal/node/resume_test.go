package node

import (
	"bufio"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"funpay-manager/internal/core"
	"funpay-manager/internal/nodeapi"
	"funpay-manager/internal/plugins"
)

func emitMessage(h *Hub, text string) {
	h.Emit(nodeapi.EventFP, core.EventDTO{AccountID: "a", Type: "new_message", ChatID: 1, Message: &core.MessageDTO{Text: text}})
}

// past - тексты досланных кадров и позиция, на которой окажется подписчик.
func past(t *testing.T, h *Hub, last string) (texts []string, pos string) {
	t.Helper()
	s, frames := h.subscribe(last)
	if s == nil {
		t.Fatal("подписка отвергнута")
	}
	h.unsubscribe(s)
	for _, f := range frames {
		for _, l := range strings.Split(string(f), "\n") {
			if v, ok := strings.CutPrefix(l, "id: "); ok {
				pos = v
			}
			if _, v, ok := strings.Cut(l, `"text":"`); ok {
				texts = append(texts, v[:strings.IndexByte(v, '"')])
			}
		}
	}
	return texts, pos
}

func TestHubResume(t *testing.T) {
	h := NewHub()
	emitMessage(h, "до подключения")
	texts, start := past(t, h, "")
	if len(texts) != 0 || start == "" {
		t.Fatalf("новому подписчику дослано %q, позиция %q", texts, start)
	}
	// подписчиков нет: события хранятся
	emitMessage(h, "1")
	h.Emit(nodeapi.EventFP, core.EventDTO{AccountID: "a", Type: "chats_changed"}) // это панель перечитает сама
	h.Emit(nodeapi.EventAccountStatus, core.AccountStatus{AccountID: "a"})
	h.Emit(nodeapi.EventPluginUI, plugins.UIEvent{PluginID: "p", Kind: "refresh", Text: "нет"})
	h.Emit(nodeapi.EventPluginUI, plugins.UIEvent{PluginID: "p", Kind: "notify", Text: "2"})
	h.Emit(nodeapi.EventFP, core.EventDTO{AccountID: "a", Type: "new_message", Message: &core.MessageDTO{Text: "своё", Mine: true}})
	texts, end := past(t, h, start)
	if fmt.Sprint(texts) != "[1 2]" || end == start {
		t.Fatalf("дослано %q, позиция %q", texts, end)
	}
	if texts, pos := past(t, h, end); len(texts) != 0 || pos != end {
		t.Fatalf("повторно дослано %q, позиция %q", texts, pos)
	}
	// ноду перезапустили: всё, что есть у новой, панель ещё не видела
	next := NewHub()
	emitMessage(next, "после перезапуска")
	if texts, pos := past(t, next, end); fmt.Sprint(texts) != "[после перезапуска]" || pos == end {
		t.Fatalf("%q %q", texts, pos)
	}
}

// Болтливый плагин не вытесняет из истории сообщения и заказы.
func TestHubPluginsKeepMessages(t *testing.T) {
	h := NewHub()
	_, start := past(t, h, "")
	emitMessage(h, "сообщение")
	for i := 0; i < 1000; i++ {
		h.Emit(nodeapi.EventPluginUI, plugins.UIEvent{PluginID: "p", Kind: "notify", Text: fmt.Sprint(i)})
	}
	if texts, _ := past(t, h, start); len(texts) != historyPlugins+1 || texts[0] != "сообщение" || texts[historyPlugins] != "999" {
		t.Fatalf("%q", texts)
	}
}

func TestHubHistoryIsBounded(t *testing.T) {
	h := NewHub()
	_, start := past(t, h, "")
	for i := 0; i < 1000; i++ {
		emitMessage(h, fmt.Sprint(i))
	}
	if texts, _ := past(t, h, start); len(texts) != historyFrames || texts[len(texts)-1] != "999" {
		t.Fatalf("по числу: %d", len(texts))
	}
	huge := strings.Repeat("<", 100_000) // в JSON каждый знак занимает 6 байт
	for i := 0; i < historyFrames; i++ {
		h.Emit(nodeapi.EventFP, core.EventDTO{AccountID: "a", Type: "new_message", ChatID: 1,
			Message: &core.MessageDTO{Text: huge, Author: huge, ImageURL: huge, Time: huge}})
	}
	size := 0
	for _, f := range h.past {
		size += len(f.frame)
	}
	if len(h.past) != historyFrames || size > 1<<20 {
		t.Fatalf("по объёму: %d байт, %d кадров", size, len(h.past))
	}
	for i := range h.past {
		h.past[i].at = time.Now().Add(-historyAge - time.Second)
	}
	if texts, _ := past(t, h, start); len(texts) != 0 {
		t.Fatalf("по возрасту: %d", len(texts))
	}
	emitMessage(h, "свежее")
	if len(h.past) != 1 {
		t.Fatalf("устаревшие кадры остались в памяти: %d", len(h.past))
	}
}

// Поток от одного собеседника или плагина не вытесняет из истории остальных.
func TestHubFloodKeepsOthers(t *testing.T) {
	h := NewHub()
	_, start := past(t, h, "")
	message := func(chat int64, m core.MessageDTO) {
		h.Emit(nodeapi.EventFP, core.EventDTO{AccountID: "a", Type: "new_message", ChatID: chat, Message: &m})
	}
	h.Emit(nodeapi.EventFP, core.EventDTO{AccountID: "a", Type: "new_order", ActiveSales: 7})
	message(2, core.MessageDTO{Text: "оплата", System: true})
	message(3, core.MessageDTO{Text: "вопрос"})
	h.Emit(nodeapi.EventPluginUI, plugins.UIEvent{PluginID: "тихий", Kind: "notify", Text: "плагин"})
	for i := 0; i < 500; i++ {
		message(666, core.MessageDTO{Text: "спам"})
		h.Emit(nodeapi.EventPluginUI, plugins.UIEvent{PluginID: "болтливый", Kind: "notify", Text: "шум"})
	}
	texts, _ := past(t, h, start)
	if len(texts) != historyFrames-1 || fmt.Sprint(texts[:3]) != "[оплата вопрос плагин]" { // у счётчика заказов текста нет
		t.Fatalf("поток: %d %q", len(texts), texts)
	}
	// каждое сообщение из нового чата: заказы уходят последними
	for i := int64(0); i < 500; i++ {
		message(1000+i, core.MessageDTO{Text: "спам"})
	}
	orders := 0
	for _, f := range h.past {
		if strings.Contains(string(f.frame), "оплата") || strings.Contains(string(f.frame), "new_order") {
			orders++
		}
	}
	if orders != 2 || len(h.past) != historyFrames {
		t.Fatalf("много чатов: заказов %d, кадров %d", orders, len(h.past))
	}
}

// Служебные сообщения одного чата не вытесняют из истории чужие заказы.
func TestHubSystemFloodKeepsOrders(t *testing.T) {
	h := NewHub()
	_, start := past(t, h, "")
	system := func(chat int64, text string) {
		h.Emit(nodeapi.EventFP, core.EventDTO{AccountID: "a", Type: "new_message", ChatID: chat, Message: &core.MessageDTO{Text: text, System: true}})
	}
	h.Emit(nodeapi.EventFP, core.EventDTO{AccountID: "a", Type: "new_order", ActiveSales: 7})
	system(2, "оплата")
	for i := 0; i < 200; i++ {
		system(666, "отзыв изменён")
	}
	texts, _ := past(t, h, start)
	if len(h.past) != historyOrders || !strings.Contains(string(h.past[0].frame), "new_order") || texts[0] != "оплата" {
		t.Fatalf("кадров %d: %q", len(h.past), texts)
	}
}

// closingWriter останавливает хаб, как только клиенту ушло первое досланное событие.
type closingWriter struct {
	*httptest.ResponseRecorder
	hub  *Hub
	sent int
}

func (w *closingWriter) Write(b []byte) (int, error) {
	if strings.HasPrefix(string(b), "id: ") {
		w.sent++
		w.hub.Close()
	}
	return w.ResponseRecorder.Write(b)
}

// Отключённому подписчику историю не досылают: медленный клиент держал бы поток и после отключения.
func TestHubStopsResendingToKicked(t *testing.T) {
	h := NewHub()
	_, start := past(t, h, "")
	for i := 0; i < 10; i++ {
		emitMessage(h, "x")
	}
	w := &closingWriter{ResponseRecorder: httptest.NewRecorder(), hub: h}
	r := httptest.NewRequest(http.MethodGet, nodeapi.PathEvents, nil)
	r.Header.Set("Last-Event-ID", start)
	(&Server{hub: h}).handleEvents(w, r)
	if w.sent != 1 {
		t.Fatalf("после отключения отправлено событий: %d", w.sent-1)
	}
}

// Обрыв связи по-настоящему: событие без подписчика доходит после переподключения ровно один раз.
func TestSSEResumesOverHTTP(t *testing.T) {
	n := newTestNode(t)
	open := func(last string) (*http.Response, *bufio.Reader) {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, n.base+nodeapi.PathEvents, nil)
		if err != nil {
			t.Fatal(err)
		}
		if last != "" {
			req.Header.Set("Last-Event-ID", last)
		}
		resp, err := n.client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { resp.Body.Close() })
		return resp, bufio.NewReader(resp.Body)
	}
	id := func(r *bufio.Reader) string {
		t.Helper()
		for {
			l, err := r.ReadString('\n')
			if err != nil {
				t.Fatal(err)
			}
			if v, ok := strings.CutPrefix(strings.TrimSpace(l), "id: "); ok {
				return v
			}
		}
	}
	resp, r := open("")
	waitSubs(t, n.hub, 1)
	start := id(r)
	resp.Body.Close()
	waitSubs(t, n.hub, 0)
	emitMessage(n.hub, "за время обрыва")
	_, r = open(start)
	waitSubs(t, n.hub, 1)
	emitMessage(n.hub, "после")
	rd := &sseReader{r}
	for _, want := range []string{"за время обрыва", "после"} {
		if name, data, err := rd.next(); err != nil || name != nodeapi.EventFP || !strings.Contains(data, want) {
			t.Fatalf("нужно %q: %q %s %v", want, name, data, err)
		}
	}
}
