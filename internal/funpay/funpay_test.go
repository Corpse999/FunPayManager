package funpay

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

func ctxT(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func TestInitOK(t *testing.T) {
	f, c := authedSite(t)
	p, err := c.Init(ctxT(t))
	if err != nil {
		t.Fatal(err)
	}
	want := Profile{UserID: 1001, Username: "TestSeller", Balance: "1 234 ₽", ActiveSales: 3, ActivePurchases: 1}
	if *p != want {
		t.Fatalf("profile = %+v, want %+v", *p, want)
	}
	r := f.requests("/")[0]
	if !strings.Contains(r.Cookie, "golden_key="+testKey) {
		t.Fatalf("golden_key cookie not sent: %q", r.Cookie)
	}
	if ua := r.Header.Get("User-Agent"); !strings.HasPrefix(ua, "Mozilla/5.0") {
		t.Fatalf("default UA expected, got %q", ua)
	}
	if c.csrfToken() != "csrf-tok-AAAA1111" {
		t.Fatalf("csrf not stored")
	}
}

func TestInitCustomUserAgent(t *testing.T) {
	f := newFakeSite(t)
	f.serveFile("/", "init_ok.html", "text/html")
	c, err := New(Config{GoldenKey: testKey, BaseURL: f.srv.URL, UserAgent: "MyUA/1"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Init(ctxT(t)); err != nil {
		t.Fatal(err)
	}
	if got := f.requests("/")[0].Header.Get("User-Agent"); got != "MyUA/1" {
		t.Fatalf("UA = %q", got)
	}
}

func TestInitUnauthorized(t *testing.T) {
	f := newFakeSite(t)
	f.serveFile("/", "init_guest.html", "text/html")
	_, err := f.client(t).Init(ctxT(t))
	if !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("want ErrUnauthorized, got %v", err)
	}

	f2 := newFakeSite(t)
	f2.handle("/", func(w http.ResponseWriter, r *http.Request) { http.Error(w, "no", http.StatusForbidden) })
	if _, err := f2.client(t).Init(ctxT(t)); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("403: want ErrUnauthorized, got %v", err)
	}
}

func TestHTTPErrorsAndRateLimit(t *testing.T) {
	f := newFakeSite(t)
	f.handle("/", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(429) })
	if _, err := f.client(t).Init(ctxT(t)); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("429: got %v", err)
	}

	f = newFakeSite(t)
	f.handle("/", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(403)
		_, _ = w.Write([]byte(`<div class="g-recaptcha"></div>`))
	})
	if _, err := f.client(t).Init(ctxT(t)); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("captcha: got %v", err)
	}

	f = newFakeSite(t)
	f.handle("/", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(502) })
	_, err := f.client(t).Init(ctxT(t))
	var he *HTTPError
	if !errors.As(err, &he) || he.Status != 502 {
		t.Fatalf("want *HTTPError 502, got %v", err)
	}
}

func TestBodyLimit(t *testing.T) {
	f := newFakeSite(t)
	chunk := []byte(strings.Repeat("a", 1<<20))
	f.handle("/", func(w http.ResponseWriter, r *http.Request) {
		for i := 0; i < 11; i++ {
			_, _ = w.Write(chunk)
		}
	})
	if _, err := f.client(t).Init(ctxT(t)); !errors.Is(err, ErrBodyTooLarge) {
		t.Fatalf("got %v", err)
	}
}

func TestChats(t *testing.T) {
	f, c := authedSite(t)
	f.serveFile("/runner/", "runner_chats.json", "application/json")
	chats, err := c.Chats(ctxT(t))
	if err != nil {
		t.Fatal(err)
	}
	if len(chats) != 2 {
		t.Fatalf("got %d chats: %+v", len(chats), chats)
	}
	a, b := chats[0], chats[1]
	if a.ID != 2002 || a.Name != "Buyer_One" || !a.Unread || a.LastMessage != "Здравствуйте, ещё актуально?" ||
		a.Time != "12:34" || a.LastMessageID != 5002 || a.NodeName != "users-1001-2002" {
		t.Fatalf("chat[0] = %+v", a)
	}
	if b.ID != 2003 || b.Unread {
		t.Fatalf("chat[1] = %+v", b)
	}
	r := f.requests("/runner/")[0]
	if r.Method != "POST" || r.Header.Get("X-Requested-With") != "XMLHttpRequest" {
		t.Fatalf("bad runner request: %+v", r)
	}
	if r.Form.Get("csrf_token") != "csrf-tok-AAAA1111" || r.Form.Get("request") != "false" {
		t.Fatalf("form = %v", r.Form)
	}
	var objs []map[string]any
	if err := json.Unmarshal([]byte(r.Form.Get("objects")), &objs); err != nil || len(objs) != 1 ||
		objs[0]["type"] != "chat_bookmarks" || objs[0]["id"] != float64(1001) {
		t.Fatalf("objects = %v (%v)", r.Form.Get("objects"), err)
	}
}

func TestChatHistory(t *testing.T) {
	f, c := authedSite(t)
	f.serveFile("/chat/history", "chat_history.json", "application/json")
	msgs, err := c.ChatHistory(ctxT(t), 2002, 0)
	if err != nil {
		t.Fatal(err)
	}
	q := f.requests("/chat/history")[0].Query
	if q.Get("node") != "2002" || q.Get("last_message") == "" || q.Get("last_message") == "0" {
		t.Fatalf("query = %v", q)
	}
	if len(msgs) != 5 {
		t.Fatalf("got %d messages", len(msgs))
	}
	m := msgs[0]
	if m.ID != 5000 || m.Author != "Buyer_One" || m.Text != "Привет\nЕсть в наличии?" || m.Mine || m.Time != "10 декабря, 12:30:11" || m.ChatID != 2002 {
		t.Fatalf("msg0 = %+v", m)
	}
	if msgs[1].Author != "Buyer_One" || msgs[1].Text != "Жду ответа" {
		t.Fatalf("author carry-over failed: %+v", msgs[1])
	}
	if !msgs[2].Mine || msgs[2].Text != "Да, есть <3" {
		t.Fatalf("msg2 = %+v", msgs[2])
	}
	if !msgs[3].System || msgs[3].Text != "Покупатель оплатил заказ #ABC123." || msgs[3].Author != "FunPay" {
		t.Fatalf("msg3 = %+v", msgs[3])
	}
	if msgs[4].ImageURL != "https://funpay.com/chat/image/1.png" || msgs[4].Text != "" {
		t.Fatalf("msg4 = %+v", msgs[4])
	}

	if _, err := c.ChatHistory(ctxT(t), 2002, 5000); err != nil {
		t.Fatal(err)
	}
	if got := f.requests("/chat/history")[1].Query.Get("last_message"); got != "5000" {
		t.Fatalf("before id not sent: %q", got)
	}
}

func TestSendMessage(t *testing.T) {
	f, c := authedSite(t)
	f.serveFile("/runner/", "runner_send_ok.json", "application/json")
	if err := c.SendMessage(ctxT(t), 2002, "Привет & <ok>\nвторая строка"); err != nil {
		t.Fatal(err)
	}
	r := f.requests("/runner/")[0]
	if r.Form.Get("csrf_token") != "csrf-tok-AAAA1111" {
		t.Fatalf("csrf missing: %v", r.Form)
	}
	var req struct {
		Action string `json:"action"`
		Data   struct {
			Node    int64  `json:"node"`
			Content string `json:"content"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(r.Form.Get("request")), &req); err != nil {
		t.Fatal(err)
	}
	if req.Action != "chat_message" || req.Data.Node != 2002 || req.Data.Content != "Привет & <ok>\nвторая строка" {
		t.Fatalf("request = %+v", req)
	}
	var objs []map[string]any
	_ = json.Unmarshal([]byte(r.Form.Get("objects")), &objs)
	if len(objs) != 1 || objs[0]["type"] != "chat_node" || objs[0]["id"] != float64(2002) {
		t.Fatalf("objects = %v", objs)
	}

	if err := c.SendMessage(ctxT(t), 2002, "   "); err == nil {
		t.Fatal("empty text must be rejected")
	}
}

func TestSendMessageRejectedBySite(t *testing.T) {
	f, c := authedSite(t)
	f.serveFile("/runner/", "runner_send_err.json", "application/json")
	err := c.SendMessage(ctxT(t), 2002, "hi")
	var me *MessageError
	if !errors.As(err, &me) || !strings.Contains(me.Reason, "слишком часто") || me.ChatID != 2002 {
		t.Fatalf("got %v", err)
	}
	f.handle("/runner/", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"objects":[],"response":false}`))
	})
	if err := c.SendMessage(ctxT(t), 2002, "hi"); !errors.As(err, &me) {
		t.Fatalf("response=false must be an error, got %v", err)
	}
}

func TestReauthOnStaleCSRF(t *testing.T) {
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
	if err := c.SendMessage(ctxT(t), 2002, "hi"); err != nil {
		t.Fatal(err)
	}
	if inits != 2 || len(f.requests("/runner/")) != 2 {
		t.Fatalf("inits=%d runner=%d (want 2 and 2)", inits, len(f.requests("/runner/")))
	}

	// Постоянный 403: ровно одна повторная попытка, дальше ошибка.
	f.handle("/runner/", func(w http.ResponseWriter, r *http.Request) { http.Error(w, "no", 403) })
	before := len(f.requests("/runner/"))
	if err := c.SendMessage(ctxT(t), 2002, "hi"); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("got %v", err)
	}
	if got := len(f.requests("/runner/")) - before; got != 2 {
		t.Fatalf("expected exactly 2 runner attempts, got %d", got)
	}
}

func TestMyLots(t *testing.T) {
	f, c := authedSite(t)
	f.serveFile("/users/1001/", "profile_my.html", "text/html")
	lots, err := c.MyLots(ctxT(t))
	if err != nil {
		t.Fatal(err)
	}
	if len(lots) != 3 {
		t.Fatalf("got %d lots: %+v", len(lots), lots)
	}
	a := lots[0]
	if a.ID != 900001 || a.NodeID != 3486 || a.Category != "Аккаунты Test Game" || a.Title != "Тестовый аккаунт, быстрая выдача" ||
		a.Price < 54.98 || a.Price > 55 || a.PriceText != "54.99 ₽" || a.Currency != "₽" || !a.AutoDelivery || !a.Active || a.IsChips {
		t.Fatalf("lot0 = %+v", a)
	}
	b := lots[1]
	if b.ID != 900002 || b.Active || b.Amount != 1500 || b.Price != 120.5 || b.Title != `Второй лот & "кавычки"` {
		t.Fatalf("lot1 = %+v", b)
	}
	ch := lots[2]
	if ch.ID != 900003 || !ch.IsChips || ch.NodeID != 99 || ch.Price != 1200 || ch.Server != "EU" {
		t.Fatalf("chips = %+v", ch)
	}
}

func TestMyLotsGuestPage(t *testing.T) {
	f, c := authedSite(t)
	f.serveFile("/users/1001/", "init_guest.html", "text/html")
	if _, err := c.MyLots(ctxT(t)); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("got %v", err)
	}
}

func TestLotFormParse(t *testing.T) {
	f, c := authedSite(t)
	f.serveFile("/lots/offerEdit", "offer_edit.html", "text/html")
	form, err := c.LotForm(ctxT(t), 900001)
	if err != nil {
		t.Fatal(err)
	}
	if q := f.requests("/lots/offerEdit")[0].Query; q.Get("offer") != "900001" {
		t.Fatalf("query = %v", q)
	}
	if form.LotID != 900001 || form.NodeID != 3486 {
		t.Fatalf("ids = %d %d", form.LotID, form.NodeID)
	}
	get := func(n string) FormField {
		for _, fl := range form.Fields {
			if fl.Name == n {
				return fl
			}
		}
		t.Fatalf("field %q missing", n)
		return FormField{}
	}
	if fl := get("server_id"); fl.Type != FieldSelect || fl.Value != "11" || len(fl.Options) != 3 || fl.Label != "Сервер" || fl.Options[1].Label != "EU" {
		t.Fatalf("server_id = %+v", fl)
	}
	if fl := get("fields[summary][ru]"); fl.Type != FieldText || !fl.Required || fl.Label != "Краткое описание" {
		t.Fatalf("summary = %+v", fl)
	}
	if fl := get("fields[desc][ru]"); fl.Type != FieldTextarea || fl.Value != "Строка 1\nСтрока 2" {
		t.Fatalf("desc = %+v", fl)
	}
	if fl := get("active"); fl.Type != FieldCheckbox || fl.Value != "1" || fl.CheckedValue != "1" {
		t.Fatalf("active = %+v", fl)
	}
	if fl := get("deactivate_after_sale"); fl.Value != "" || fl.CheckedValue != "on" {
		t.Fatalf("deactivate = %+v", fl)
	}
	if fl := get("method"); fl.Type != FieldRadio || fl.Value != "b" || len(fl.Options) != 2 {
		t.Fatalf("method = %+v", fl)
	}
	if fl := get("csrf_token"); fl.Type != FieldHidden {
		t.Fatalf("csrf field = %+v", fl)
	}
	for _, fl := range form.Fields {
		if fl.Name == "hidden_dep" {
			t.Fatal("select in hidden group must be skipped")
		}
	}
	if form.Fields[0].Name != "csrf_token" || form.Fields[1].Name != "offer_id" {
		t.Fatal("field order not preserved")
	}
}

func TestLotFormSetValidation(t *testing.T) {
	_, c := authedSite(t)
	_ = c
	form, err := parseLotForm(fixture(t, "offer_edit.html"))
	if err != nil {
		t.Fatal(err)
	}
	if err := form.Set("nope", "x"); !errors.Is(err, ErrUnknownField) {
		t.Fatalf("got %v", err)
	}
	if err := form.Set("server_id", "999"); !errors.Is(err, ErrInvalidOption) {
		t.Fatalf("got %v", err)
	}
	if err := form.Set("active", "maybe"); err == nil {
		t.Fatal("bad checkbox value accepted")
	}
	if err := form.Set("active", "false"); err != nil {
		t.Fatal(err)
	}
	if v, _ := form.Get("active"); v != "" {
		t.Fatalf("active = %q", v)
	}
}

func TestSaveLotBody(t *testing.T) {
	f, c := authedSite(t)
	f.serveFile("/lots/offerEdit", "offer_edit.html", "text/html")
	f.serveFile("/lots/offerSave", "offer_save_ok.json", "application/json")
	form, err := c.LotForm(ctxT(t), 900001)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range map[string]string{"price": "99.5", "server_id": "10", "fields[desc][ru]": "Новое описание", "active": "off", "deactivate_after_sale": "on", "method": "a"} {
		if err := form.Set(k, v); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.SaveLot(ctxT(t), form); err != nil {
		t.Fatal(err)
	}
	r := f.requests("/lots/offerSave")[0]
	if r.Method != "POST" || r.Header.Get("X-Requested-With") != "XMLHttpRequest" ||
		!strings.HasPrefix(r.Header.Get("Content-Type"), "application/x-www-form-urlencoded") {
		t.Fatalf("bad request %+v", r)
	}
	want := map[string]string{
		"csrf_token": "csrf-tok-AAAA1111", // актуальный токен клиента, а не из формы
		"offer_id":   "900001", "node_id": "3486", "server_id": "10", "fields[summary][ru]": "Тестовый аккаунт",
		"fields[desc][ru]": "Новое описание", "price": "99.5", "amount": "5",
		"deactivate_after_sale": "on", "method": "a", "location": "trade",
	}
	for k, v := range want {
		if got := r.Form.Get(k); got != v {
			t.Errorf("form[%q] = %q, want %q", k, got, v)
		}
	}
	if r.Form.Has("active") {
		t.Error("unchecked checkbox must not be sent")
	}
	if r.Form.Has("hidden_dep") {
		t.Error("skipped field was sent")
	}
}

func TestSaveLotValidationError(t *testing.T) {
	f, c := authedSite(t)
	f.serveFile("/lots/offerEdit", "offer_edit.html", "text/html")
	f.serveFile("/lots/offerSave", "offer_save_error.json", "application/json")
	form, err := c.LotForm(ctxT(t), 900001)
	if err != nil {
		t.Fatal(err)
	}
	err = c.SaveLot(ctxT(t), form)
	var le *LotSaveError
	if !errors.As(err, &le) {
		t.Fatalf("got %v", err)
	}
	if le.FieldErrors["price"] != "Укажите цену" || le.Message == "" || le.LotID != 900001 {
		t.Fatalf("err = %+v", le)
	}
	if !strings.Contains(err.Error(), "price: Укажите цену") {
		t.Fatalf("message = %q", err.Error())
	}
}

func TestNewLotForm(t *testing.T) {
	f, c := authedSite(t)
	f.serveFile("/lots/offerEdit", "offer_edit.html", "text/html")
	if _, err := c.NewLotForm(ctxT(t), 3486); err != nil {
		t.Fatal(err)
	}
	if q := f.requests("/lots/offerEdit")[0].Query; q.Get("node") != "3486" || q.Has("offer") {
		t.Fatalf("query = %v", q)
	}
}

func TestLotFormErrorPage(t *testing.T) {
	_, err := parseLotForm([]byte(`<html><body><div class="user-link-name">x</div><p class="lead">Предложение не найдено</p></body></html>`))
	var pe *ParseError
	if !errors.As(err, &pe) || !strings.Contains(pe.Reason, "Предложение не найдено") {
		t.Fatalf("got %v", err)
	}
	// старый формат: JSON с html
	body, _ := json.Marshal(map[string]string{"html": string(fixture(t, "offer_edit.html"))})
	if form, err := parseLotForm(body); err != nil || form.LotID != 900001 {
		t.Fatalf("json form: %v %+v", err, form)
	}
}

func TestDeleteLot(t *testing.T) {
	f, c := authedSite(t)
	f.serveFile("/lots/offerSave", "offer_save_ok.json", "application/json")
	if err := c.DeleteLot(ctxT(t), 900001); err != nil {
		t.Fatal(err)
	}
	r := f.requests("/lots/offerSave")[0]
	if r.Form.Get("deleted") != "1" || r.Form.Get("offer_id") != "900001" || r.Form.Get("csrf_token") != "csrf-tok-AAAA1111" {
		t.Fatalf("form = %v", r.Form)
	}
}

func TestRaiseLots(t *testing.T) {
	f, c := authedSite(t)
	f.handle("/lots/raise", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"error":0,"msg":"Предложения подняты","wait":14400}`))
	})
	res, err := c.RaiseLots(ctxT(t), 754, []int64{3486, 3500})
	if err != nil || res.Message != "Предложения подняты" || res.Wait != 14400 {
		t.Fatalf("%+v %v", res, err)
	}
	r := f.requests("/lots/raise")[0]
	if r.Form.Get("game_id") != "754" || r.Form.Get("node_id") != "3486" || strings.Join(r.Form["node_ids[]"], ",") != "3486,3500" {
		t.Fatalf("form = %v", r.Form)
	}
	if _, err := c.RaiseLots(ctxT(t), 754, nil); err == nil {
		t.Fatal("поднятие без разделов принято")
	}
}

func TestRaiseLotsRefused(t *testing.T) {
	f, c := authedSite(t)
	for _, tc := range []struct {
		name, body string
		wait       int
		confirm    bool
		msg        string
	}{
		{"срок числом", `{"error":1,"msg":"Подождите 2 часа","wait":7200}`, 7200, false, "Подождите"},
		{"срок только в тексте", `{"error":true,"msg":"Подождите 3 часа."}`, 9000, false, "Подождите"},
		{"отказ без срока", `{"error":true,"msg":"Категория не найдена"}`, 0, false, "Категория"},
		{"подтверждение в браузере", `{"error":false,"url":"https://funpay.com/security/raise"}`, 0, true, ""},
	} {
		f.handle("/lots/raise", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(tc.body)) })
		_, err := c.RaiseLots(ctxT(t), 754, []int64{3486})
		var re *RaiseError
		if !errors.As(err, &re) || re.Wait != tc.wait || re.Confirm != tc.confirm || !strings.Contains(re.Message, tc.msg) {
			t.Errorf("%s: %+v (%v)", tc.name, re, err)
		}
	}
	// ответ, из которого не понять, поднято ли: за успех не выдаём
	for _, body := range []string{`{}`, `[]`, `<html>`} {
		f.handle("/lots/raise", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(body)) })
		var pe *ParseError
		if _, err := c.RaiseLots(ctxT(t), 754, []int64{3486}); !errors.As(err, &pe) {
			t.Errorf("%s: %v", body, err)
		}
	}
}

// Вместо ответа сайт может показать окно с выбором разделов: лоты при этом ещё не подняты.
func TestRaiseLotsModal(t *testing.T) {
	const modal = `{"modal":"<div class=\"raise-box\" data-game=\"754\" data-node=\"3486\">` +
		`<input type=\"checkbox\" value=\"3486\" checked><input type=\"checkbox\" value=\"3500\"><input type=\"checkbox\" value=\"7777\">` +
		`<input type=\"hidden\" value=\"1\"></div>"}`
	f, c := authedSite(t)
	n := 0
	f.handle("/lots/raise", func(w http.ResponseWriter, r *http.Request) {
		if n++; n == 1 {
			_, _ = w.Write([]byte(modal))
			return
		}
		_, _ = w.Write([]byte(`{"error":false,"msg":"Предложения подняты"}`))
	})
	res, err := c.RaiseLots(ctxT(t), 754, []int64{3486, 3500, 3600})
	if err != nil || res.Message != "Предложения подняты" {
		t.Fatalf("%+v %v", res, err)
	}
	reqs := f.requests("/lots/raise")
	if len(reqs) != 2 || strings.Join(reqs[1].Form["node_ids[]"], ",") != "3486,3500" {
		t.Fatalf("запросов %d, второй: %v", len(reqs), reqs[len(reqs)-1].Form)
	}

	// окно снова и окно без наших разделов: повторов больше нет, это не успех
	f.handle("/lots/raise", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(modal)) })
	var re *RaiseError
	if _, err := c.RaiseLots(ctxT(t), 754, []int64{3486}); !errors.As(err, &re) || len(f.requests("/lots/raise")) != 4 {
		t.Fatalf("повторное окно: %v, запросов %d", err, len(f.requests("/lots/raise")))
	}
	if _, err := c.RaiseLots(ctxT(t), 754, []int64{42}); !errors.As(err, &re) || len(f.requests("/lots/raise")) != 5 {
		t.Fatalf("чужие разделы: %v, запросов %d", err, len(f.requests("/lots/raise")))
	}
}

func TestWaitFromText(t *testing.T) {
	for s, want := range map[string]int{
		"Подождите 45 секунд":          45,
		"Подождите секунду":            2,
		"Подождите 10 минут":           540,
		"Подождите минуту":             60,
		"Подождите 1 минуту":           60,
		"Подождите 3 часа.":            9000,
		"Подождите час":                3600,
		"Please wait 2 hours":          5400,
		"Зачекайте 5 хвилин":           240,
		"Подождите 1 час 20 минут":     4800,
		"Подождите 999999999999 часов": maxRaiseWait,
		"Категория не найдена":         0,
		"Лот 12345 скрыт":              0,
		"Подождите 0 часов":            0,
		"":                             0,
	} {
		if got := waitFromText(s); got != want {
			t.Errorf("%q: %d, нужно %d", s, got, want)
		}
	}
}

func TestGameIDForNode(t *testing.T) {
	f, c := authedSite(t)
	f.handle("/lots/3486/", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`<div class="content-with-cd-wide showcase" data-game="754" data-section="lot-3486"></div>`))
	})
	id, err := c.GameIDForNode(ctxT(t), 3486)
	if err != nil || id != 754 {
		t.Fatalf("%d %v", id, err)
	}
}

func TestPoll(t *testing.T) {
	f, c := authedSite(t)
	f.serveFile("/runner/", "runner_chats.json", "application/json")
	ev, err := c.Poll(ctxT(t))
	if err != nil {
		t.Fatal(err)
	}
	// первый опрос: только базовые счётчики, никаких сообщений
	if len(ev) != 1 || ev[0].Type != EventOrdersCounters || *ev[0].Counters != (OrderCounters{ActivePurchases: 1, ActiveSales: 3}) {
		t.Fatalf("first poll = %+v", ev)
	}

	f.serveFile("/runner/", "runner_poll2.json", "application/json")
	ev, err = c.Poll(ctxT(t))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range ev {
		switch e.Type {
		case EventNewMessage:
			got = append(got, string(e.Type)+":"+itoa(e.ChatID)+":"+e.Message.Text)
		case EventChatsChanged:
			got = append(got, string(e.Type)+":"+itoa(e.ChatID))
		case EventNewOrder:
			got = append(got, string(e.Type)+":"+itoa(int64(e.Counters.ActiveSales)))
		default:
			t.Fatalf("unexpected event %+v", e)
		}
		if e.Time.IsZero() {
			t.Fatal("event time not set")
		}
	}
	want := []string{"new_order:4", "chats_changed:2004", "new_message:2004:Привет"}
	_ = want
	has := func(s string) bool {
		for _, g := range got {
			if g == s {
				return true
			}
		}
		return false
	}
	for _, w := range []string{"new_order:4", "chats_changed:2004", "new_message:2004:Привет", "new_message:2003:Можно скидку?"} {
		if !has(w) {
			t.Errorf("missing event %q in %v", w, got)
		}
	}
	if len(got) != 4 {
		t.Errorf("want 4 events, got %v", got)
	}
	for _, e := range ev {
		if e.Type == EventNewMessage && e.ChatID == 2003 && (e.Message.ID != 5101 || e.Message.Author != "Buyer_Two") {
			t.Errorf("message = %+v", e.Message)
		}
	}

	// теги из прошлого ответа возвращаются серверу
	last := f.requests("/runner/")[1]
	var objs []struct {
		Type string `json:"type"`
		Tag  string `json:"tag"`
	}
	_ = json.Unmarshal([]byte(last.Form.Get("objects")), &objs)
	tags := map[string]string{}
	for _, o := range objs {
		tags[o.Type] = o.Tag
	}
	if tags["orders_counters"] != "tagord001" || tags["chat_bookmarks"] != "tagchat01" {
		t.Fatalf("tags = %v", tags)
	}

	// ничего нового
	f.serveFile("/runner/", "runner_poll_idle.json", "application/json")
	ev, err = c.Poll(ctxT(t))
	if err != nil || len(ev) != 0 {
		t.Fatalf("idle poll: %v %+v", err, ev)
	}
}

func itoa(n int64) string { b, _ := json.Marshal(n); return string(b) }

func TestPollCountersDecreaseIsNotNewOrder(t *testing.T) {
	f, c := authedSite(t)
	f.serveFile("/runner/", "runner_poll2.json", "application/json")
	if _, err := c.Poll(ctxT(t)); err != nil {
		t.Fatal(err)
	}
	f.serveFile("/runner/", "runner_chats.json", "application/json")
	ev, err := c.Poll(ctxT(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ev {
		if e.Type == EventNewOrder {
			t.Fatalf("unexpected new_order: %+v", e)
		}
	}
}

func TestConcurrentUse(t *testing.T) {
	f, c := authedSite(t)
	f.serveFile("/runner/", "runner_chats.json", "application/json")
	f.serveFile("/chat/history", "chat_history.json", "application/json")
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			ctx := context.Background()
			switch i % 4 {
			case 0:
				_, _ = c.Poll(ctx)
			case 1:
				_, _ = c.Chats(ctx)
			case 2:
				_, _ = c.ChatHistory(ctx, 2002, 0)
			default:
				_, _ = c.Init(ctx)
			}
		}(i)
	}
	wg.Wait()
}

func TestContextCancel(t *testing.T) {
	f, c := authedSite(t)
	f.handle("/", func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err := c.Init(ctx)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("got %v", err)
	}
}

// Форма с огромным числом полей отклоняется, а подписи полей берутся из индекса так же, как раньше:
// label[for] важнее подписи группы, пустая подпись группы не заменяется placeholder.
func TestLotFormFieldLimitAndLabels(t *testing.T) {
	many := `<form class="form-offer-editor">` + strings.Repeat(`<input name="f">`, maxLotFormFields+1) + `</form>`
	var pe *ParseError
	if _, err := parseLotForm([]byte(many)); !errors.As(err, &pe) || !strings.Contains(pe.Reason, "too many") {
		t.Fatalf("ожидался отказ по числу полей: %v", err)
	}
	form, err := parseLotForm([]byte(`<form class="form-offer-editor">
		<input type="hidden" name="offer_id" value="5">
		<div class="form-group"><label class="control-label">Группа</label>
			<input name="a" id="ia"><input name="b"></div>
		<label for="ia">По for</label>
		<div class="form-group"><label></label><input name="c" placeholder="ph"></div>
		<input name="d" placeholder="Подсказка">
	</form>`))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"a": "По for", "b": "Группа", "c": "", "d": "Подсказка"}
	for _, f := range form.Fields {
		if w, ok := want[f.Name]; ok && f.Label != w {
			t.Fatalf("%s: подпись %q, ожидалась %q", f.Name, f.Label, w)
		}
	}
}

// Огромная подпись не разбирается целиком: текст ограничен maxLabelBytes.
func TestLotFormLabelTextBounded(t *testing.T) {
	big := strings.Repeat("x", 3*maxLabelBytes)
	form, err := parseLotForm([]byte(`<form class="form-offer-editor"><label for="i">` + big + `</label><input id="i" name="a"></form>`))
	if err != nil {
		t.Fatal(err)
	}
	if len(form.Fields) != 1 || len(form.Fields[0].Label) != maxLabelBytes {
		t.Fatalf("подпись не ограничена: %d", len(form.Fields[0].Label))
	}
}
