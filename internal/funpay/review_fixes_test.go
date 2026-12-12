package funpay

import (
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
)

func TestSaveLotCheckedValueMultiRadio(t *testing.T) {
	f, c := authedSite(t)
	f.serveFile("/lots/offerEdit", "offer_edit.html", "text/html")
	f.serveFile("/lots/offerSave", "offer_save_ok.json", "application/json")
	form, err := c.LotForm(ctxT(t), 900001)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.SaveLot(ctxT(t), form); err != nil {
		t.Fatal(err)
	}
	r := f.requests("/lots/offerSave")[0]
	if got := r.Form["active"]; len(got) != 1 || got[0] != "1" {
		t.Errorf("checked checkbox must send its value attribute, got %v", got)
	}
	if r.Form.Has("deactivate_after_sale") {
		t.Error("unchecked checkbox sent")
	}
	if got := r.Form["tags[]"]; len(got) != 2 || got[0] != "t1" || got[1] != "t2" {
		t.Errorf("multiple select = %v", got)
	}
	if r.Form.Has("empty_radio") {
		t.Error("radio group without selection must not be sent")
	}

	// Set("active", "on") нормализуется в CheckedValue; SetMulti меняет набор; проверка вариантов
	if err := form.Set("deactivate_after_sale", "true"); err != nil {
		t.Fatal(err)
	}
	if err := form.Set("active", "off"); err != nil {
		t.Fatal(err)
	}
	if err := form.Set("active", "on"); err != nil {
		t.Fatal(err)
	}
	if v, _ := form.Get("active"); v != "1" {
		t.Fatalf("active = %q", v)
	}
	if err := form.SetMulti("tags[]", "t3"); err != nil {
		t.Fatal(err)
	}
	if err := form.SetMulti("tags[]", "zzz"); !errors.Is(err, ErrInvalidOption) {
		t.Fatalf("got %v", err)
	}
	if err := form.SetMulti("price", "1"); err == nil {
		t.Fatal("SetMulti on non-multiple must fail")
	}
	if err := form.Set("empty_radio", "y"); err != nil {
		t.Fatal(err)
	}
	if err := c.SaveLot(ctxT(t), form); err != nil {
		t.Fatal(err)
	}
	r = f.requests("/lots/offerSave")[1]
	if r.Form.Get("active") != "1" || r.Form.Get("deactivate_after_sale") != "on" || r.Form.Get("empty_radio") != "y" ||
		len(r.Form["tags[]"]) != 1 || r.Form["tags[]"][0] != "t3" {
		t.Errorf("form = %v", r.Form)
	}
}

// pollSite - сайт, у которого runner и history подменяются из теста.
type histMsg struct {
	id, author int64
	text       string
}

func historyFor(node int64, msgs ...histMsg) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var parts []string
		for _, m := range msgs {
			parts = append(parts, `{"id":`+itoa(m.id)+`,"author":`+itoa(m.author)+
				`,"html":"<div class=\"chat-msg-item\"><div class=\"chat-msg-body\"><div class=\"chat-msg-text\">`+m.text+`</div></div></div>"}`)
		}
		_, _ = w.Write([]byte(`{"chat":{"node":{"id":` + itoa(node) + `},"messages":[` + strings.Join(parts, ",") + `]}}`))
	}
}

func TestPollOwnMessageIsMine(t *testing.T) {
	f, c := authedSite(t)
	f.serveFile("/runner/", "runner_chats.json", "application/json")
	if _, err := c.Poll(ctxT(t)); err != nil {
		t.Fatal(err)
	}
	// в чате 2003 последнее сообщение изменилось, но НЕ unread (отправлено с другого устройства самим продавцом)
	item := func(id int, cls, msg string, node int) string {
		return `<a class=\"contact-item` + cls + `\" data-id=\"` + itoa(int64(id)) + `\" data-node-msg=\"` + itoa(int64(node)) +
			`\"><div class=\"media-user-name\">Buyer</div><div class=\"contact-item-time\">13:00</div><div class=\"contact-item-message\">` + msg + `</div></a>`
	}
	f.handle("/runner/", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"objects":[{"type":"chat_bookmarks","tag":"t9","data":{"html":"` +
			item(2002, " unread", "Здравствуйте, ещё актуально?", 5002) + item(2003, "", "Это я сам", 5300) + `"}}]}`))
	})
	f.handle("/chat/history", historyFor(2003, histMsg{5300, 1001, "Это я сам, полный текст"}))
	ev, err := c.Poll(ctxT(t))
	if err != nil {
		t.Fatal(err)
	}
	var m *Message
	for _, e := range ev {
		if e.Type == EventNewMessage && e.ChatID == 2003 {
			m = e.Message
		}
	}
	if m == nil {
		t.Fatalf("no new_message for 2003: %+v", ev)
	}
	if !m.Mine || !m.MineKnown || m.AuthorID != 1001 || m.Text != "Это я сам, полный текст" || m.Author != "TestSeller" {
		t.Fatalf("message = %+v", m)
	}
}

func TestPollHistoryFailureAndLimit(t *testing.T) {
	f, c := authedSite(t)
	f.handle("/runner/", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"objects":[{"type":"chat_bookmarks","tag":"t1","data":{"html":""}}]}`))
	})
	if _, err := c.Poll(ctxT(t)); err != nil {
		t.Fatal(err)
	}
	var sb strings.Builder
	for i := 1; i <= 7; i++ { // 7 чатов, все не unread, history недоступна
		sb.WriteString(`<a class="contact-item" data-id="` + itoa(int64(i)) + `" data-node-msg="10"><div class="media-user-name">B</div><div class="contact-item-message">hi</div></a>`)
	}
	jsonHTML, _ := jsonString(sb.String())
	f.handle("/runner/", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"objects":[{"type":"chat_bookmarks","tag":"t2","data":{"html":` + jsonHTML + `}}]}`))
	})
	var mu sync.Mutex
	hist := 0
	f.handle("/chat/history", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hist++
		mu.Unlock()
		http.Error(w, "boom", 500)
	})
	ev, err := c.Poll(ctxT(t))
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range ev {
		if e.Type == EventNewMessage {
			n++
			if e.Message.MineKnown {
				t.Errorf("author of non-unread preview must be unknown: %+v", e.Message)
			}
		}
	}
	if n != 7 {
		t.Fatalf("new_message events = %d, want 7", n)
	}
	if hist != maxHistoryLookups {
		t.Fatalf("history lookups = %d, want %d", hist, maxHistoryLookups)
	}
}

func TestPollStateKeptOnParseError(t *testing.T) {
	f, c := authedSite(t)
	f.serveFile("/runner/", "runner_chats.json", "application/json")
	if _, err := c.Poll(ctxT(t)); err != nil {
		t.Fatal(err)
	}
	// чаты разобраны, а счётчики битые: весь ответ отвергается, состояние не меняется
	f.handle("/runner/", func(w http.ResponseWriter, r *http.Request) {
		data := fixture(t, "runner_poll2.json")
		out := strings.Replace(string(data), `"buyer": 1`, `"buyer": "x"`, 1)
		_, _ = w.Write([]byte(out))
	})
	if _, err := c.Poll(ctxT(t)); err == nil {
		t.Fatal("expected parse error")
	}
	f.serveFile("/runner/", "runner_poll2.json", "application/json")
	ev, err := c.Poll(ctxT(t))
	if err != nil {
		t.Fatal(err)
	}
	var msgs, orders int
	for _, e := range ev {
		switch e.Type {
		case EventNewMessage:
			msgs++
		case EventNewOrder:
			orders++
		}
	}
	if msgs != 2 || orders != 1 {
		t.Fatalf("events lost after failed poll: msgs=%d orders=%d (%+v)", msgs, orders, ev)
	}
	reqs := f.requests("/runner/")
	var objs []struct{ Type, Tag string }
	_ = jsonUnmarshal(reqs[len(reqs)-1].Form.Get("objects"), &objs)
	for _, o := range objs {
		if o.Type == "chat_bookmarks" && o.Tag != "tagchat01" || o.Type == "orders_counters" && o.Tag != "tagord001" {
			t.Fatalf("tags advanced despite error: %+v", objs)
		}
	}
}

func TestBrokenContactItemSkipped(t *testing.T) {
	var logged int
	html := `<a class="contact-item" data-id="oops"><div class="contact-item-message">x</div></a>` +
		`<a class="contact-item" data-id="7"><div class="media-user-name">N</div><div class="contact-item-message">ok</div></a>`
	chats, err := parseContactItems(html, func(string, ...any) { logged++ })
	if err != nil || len(chats) != 1 || chats[0].ID != 7 || logged != 1 {
		t.Fatalf("%v %+v logged=%d", err, chats, logged)
	}
}

func TestParallel401TriggersSingleInit(t *testing.T) {
	f := newFakeSite(t)
	var mu sync.Mutex
	inits := 0
	f.handle("/", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		inits++
		n := inits
		mu.Unlock()
		page := string(fixture(t, "init_ok.html"))
		if n >= 2 {
			page = strings.ReplaceAll(page, "csrf-tok-AAAA1111", "csrf-tok-NEW")
		}
		_, _ = w.Write([]byte(page))
	})
	f.handle("/runner/", func(w http.ResponseWriter, r *http.Request) {
		if r.PostForm.Get("csrf_token") != "csrf-tok-NEW" {
			http.Error(w, "stale", http.StatusForbidden)
			return
		}
		_, _ = w.Write(fixture(t, "runner_send_ok.json"))
	})
	c := f.client(t)
	if _, err := c.Init(ctxT(t)); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 10)
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- c.SendMessage(ctxT(t), 2002, "hi")
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if inits != 2 {
		t.Fatalf("Init calls = %d, want 2 (initial + one refresh)", inits)
	}
}

func TestImageURLOnlyHTTPS(t *testing.T) {
	for href, want := range map[string]string{
		"https://funpay.com/i.png": "https://funpay.com/i.png",
		"http://funpay.com/i.png":  "",
		"javascript:alert(1)":      "",
		"data:text/html,x":         "",
		"/relative.png":            "",
	} {
		m, err := parseMessageHTML(`<a class="chat-img-link" href="` + href + `"><img alt="a"></a>`)
		if err != nil || m.ImageURL != want {
			t.Errorf("%q -> %q (%v), want %q", href, m.ImageURL, err, want)
		}
	}
}

func TestCookieSecureAndSchemeRedirect(t *testing.T) {
	c, err := New(Config{GoldenKey: testKey, BaseURL: "https://funpay.test"})
	if err != nil {
		t.Fatal(err)
	}
	httpsURL, _ := url.Parse("https://funpay.test/")
	httpURL, _ := url.Parse("http://funpay.test/")
	if len(c.hc.Jar.Cookies(httpsURL)) != 1 {
		t.Fatal("cookie must be sent over https")
	}
	if len(c.hc.Jar.Cookies(httpURL)) != 0 {
		t.Fatal("golden_key must be Secure for https BaseURL (never sent over http)")
	}

	// редирект с понижением/сменой схемы блокируется
	f := newFakeSite(t)
	f.handle("/", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://"+r.Host+"/", http.StatusFound)
	})
	_, err = f.client(t).Init(ctxT(t))
	if err == nil || !strings.Contains(err.Error(), "blocked") {
		t.Fatalf("scheme-changing redirect must be blocked, got %v", err)
	}
}

// bookmarks - ответ runner со списком из одного чата.
func bookmarks(tag string, chatID int64, unread bool, nodeMsg int64, text string) http.HandlerFunc {
	cls, node := "", ""
	if unread {
		cls = " unread"
	}
	if nodeMsg != 0 {
		node = ` data-node-msg="` + itoa(nodeMsg) + `"`
	}
	h, _ := jsonString(`<a class="contact-item` + cls + `" data-id="` + itoa(chatID) + `"` + node +
		`><div class="media-user-name">Buyer</div><div class="contact-item-message">` + text + `</div></a>`)
	return func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"objects":[{"type":"chat_bookmarks","tag":"` + tag + `","data":{"html":` + h + `}}]}`))
	}
}

func newMessages(ev []Event) []*Message {
	var out []*Message
	for _, e := range ev {
		if e.Type == EventNewMessage {
			out = append(out, e.Message)
		}
	}
	return out
}

func TestPollUsesHistoryMessageWithPreviewID(t *testing.T) {
	f, c := authedSite(t)
	f.handle("/runner/", bookmarks("a", 2003, false, 5100, "old"))
	if _, err := c.Poll(ctxT(t)); err != nil {
		t.Fatal(err)
	}
	// в списке 5101, но к моменту запроса истории уже есть 5102
	hist := historyFor(2003, histMsg{5100, 2003, "old"}, histMsg{5101, 1001, "mine 5101"}, histMsg{5102, 2003, "newer 5102"})
	f.handle("/chat/history", hist)
	f.handle("/runner/", bookmarks("b", 2003, false, 5101, "mine 5101"))
	ev, err := c.Poll(ctxT(t))
	if err != nil {
		t.Fatal(err)
	}
	ms := newMessages(ev)
	if len(ms) != 1 || ms[0].ID != 5101 || ms[0].Text != "mine 5101" || !ms[0].Mine || !ms[0].MineKnown {
		t.Fatalf("poll 2 messages = %+v", ms)
	}
	// следующий опрос: список показывает 5102 - он выдаётся ровно один раз
	f.handle("/runner/", bookmarks("c", 2003, true, 5102, "newer 5102"))
	ev, _ = c.Poll(ctxT(t))
	ms = newMessages(ev)
	if len(ms) != 1 || ms[0].ID != 5102 || ms[0].Mine || !ms[0].MineKnown {
		t.Fatalf("poll 3 messages = %+v", ms)
	}
	f.handle("/runner/", bookmarks("d", 2003, true, 5102, "newer 5102"))
	ev, _ = c.Poll(ctxT(t))
	if len(newMessages(ev)) != 0 {
		t.Fatalf("5102 delivered twice: %+v", ev)
	}
}

func TestPollFallbackWhenHistoryLacksID(t *testing.T) {
	cases := map[string]http.HandlerFunc{
		"id missing":    historyFor(2003, histMsg{5000, 1001, "x"}),
		"foreign chat":  historyFor(9999, histMsg{5101, 1001, "x"}),
		"history error": func(w http.ResponseWriter, r *http.Request) { http.Error(w, "e", 500) },
	}
	for name, hist := range cases {
		for _, unread := range []bool{false, true} {
			f, c := authedSite(t)
			f.handle("/runner/", bookmarks("a", 2003, false, 5100, "old"))
			if _, err := c.Poll(ctxT(t)); err != nil {
				t.Fatal(err)
			}
			f.handle("/chat/history", hist)
			f.handle("/runner/", bookmarks("b", 2003, unread, 5101, "preview"))
			ev, err := c.Poll(ctxT(t))
			if err != nil {
				t.Fatal(err)
			}
			ms := newMessages(ev)
			if len(ms) != 1 || ms[0].ID != 5101 || ms[0].Text != "preview" || ms[0].Mine || ms[0].MineKnown != unread {
				t.Errorf("%s unread=%v: %+v", name, unread, ms)
			}
		}
	}
}

func TestPollPreviewWithoutIDHasUnknownAuthor(t *testing.T) {
	f, c := authedSite(t)
	f.handle("/runner/", bookmarks("a", 2003, false, 0, "old"))
	if _, err := c.Poll(ctxT(t)); err != nil {
		t.Fatal(err)
	}
	f.handle("/runner/", bookmarks("b", 2003, true, 0, "new text"))
	ev, _ := c.Poll(ctxT(t))
	ms := newMessages(ev)
	if len(ms) != 1 || ms[0].MineKnown {
		t.Fatalf("%+v", ms)
	}
	if n := len(f.requests("/chat/history")); n != 0 {
		t.Fatalf("history must not be requested without a preview id, got %d", n)
	}
}

func TestChatHistoryRejectsForeignChat(t *testing.T) {
	f, c := authedSite(t)
	f.handle("/chat/history", historyFor(9999, histMsg{1, 2, "x"}))
	var pe *ParseError
	if _, err := c.ChatHistory(ctxT(t), 2002, 0); !errors.As(err, &pe) {
		t.Fatalf("got %v", err)
	}
}

func TestCheckboxEmptyValueAttribute(t *testing.T) {
	f, c := authedSite(t)
	page := `<html><body><div class="user-link-name">x</div><form class="form-offer-editor">
<input type="hidden" name="offer_id" value="5">
<input type="checkbox" name="empty_on" value="" checked>
<input type="checkbox" name="empty_off" value="">
<input type="checkbox" name="noattr" checked></form></body></html>`
	f.handle("/lots/offerEdit", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(page)) })
	f.serveFile("/lots/offerSave", "offer_save_ok.json", "application/json")
	form, err := c.LotForm(ctxT(t), 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.SaveLot(ctxT(t), form); err != nil {
		t.Fatal(err)
	}
	r := f.requests("/lots/offerSave")[0]
	if v, ok := r.Form["empty_on"]; !ok || len(v) != 1 || v[0] != "" {
		t.Errorf("empty_on = %v (must be sent as empty string)", v)
	}
	if r.Form.Has("empty_off") {
		t.Error("unchecked empty_off sent")
	}
	if r.Form.Get("noattr") != "on" {
		t.Errorf("noattr = %q", r.Form.Get("noattr"))
	}
	// включение/выключение через Set
	if err := form.Set("empty_off", "on"); err != nil {
		t.Fatal(err)
	}
	if err := form.Set("empty_on", "off"); err != nil {
		t.Fatal(err)
	}
	if err := c.SaveLot(ctxT(t), form); err != nil {
		t.Fatal(err)
	}
	r = f.requests("/lots/offerSave")[1]
	if v, ok := r.Form["empty_off"]; !ok || v[0] != "" || r.Form.Has("empty_on") {
		t.Errorf("form = %v", r.Form)
	}
}
