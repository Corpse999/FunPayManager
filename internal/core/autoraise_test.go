package core

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"funpay-manager/internal/funpay"
)

// raiseSite — fakeSite со страницей продавца, страницами разделов и поднятием лотов.
type raiseSite struct {
	*fakeSite
	url string

	rmu    sync.Mutex
	lots   string            // разметка лотов профиля
	games  map[string]string // раздел → игра
	answer func(game string) (int, string)
	raises []string       // "игра:раздел,раздел" в порядке запросов
	broken map[string]int // раздел -> код ошибки его страницы; "" - страница профиля
	lists  int
}

func section(kind string, node int, name string, active bool) string {
	class := "tc-item"
	if !active {
		class += " warning"
	}
	return fmt.Sprintf(`<div class="offer"><div class="offer-list-title-container"><h3><a href="https://funpay.com/%s/%d/">%s</a></h3></div>
		<div><a href="https://funpay.com/lots/offer?id=%d" class="%s"><div class="tc-desc-text">Лот</div></a></div></div>`, kind, node, name, 900000+node, class)
}

func newRaiseSite(t *testing.T) *raiseSite {
	t.Helper()
	f := &raiseSite{fakeSite: newSite(t), games: map[string]string{"10": "1", "11": "1", "12": "1", "20": "2", "99": "1"}}
	f.lots = section("lots", 10, "Аккаунты А", true) + section("lots", 11, "Предметы А", true) + section("lots", 12, "Услуги А", false) +
		section("lots", 20, "Аккаунты Б", true) + section("chips", 99, "Золото А", true)
	f.answer = func(string) (int, string) {
		return 200, `{"error":false,"msg":"Предложения подняты","wait":14400}`
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.rmu.Lock()
		defer f.rmu.Unlock()
		switch p := r.URL.Path; {
		case p == "/users/1001/":
			f.lists++
			if code := f.broken[""]; code != 0 {
				w.WriteHeader(code)
				return
			}
			_, _ = w.Write([]byte(`<div class="user-link-name">TestSeller</div>` + f.lots))
		case p == "/lots/raise":
			_ = r.ParseForm()
			game := r.Form.Get("game_id")
			f.raises = append(f.raises, game+":"+strings.Join(r.Form["node_ids[]"], ","))
			code, body := f.answer(game)
			w.WriteHeader(code)
			_, _ = w.Write([]byte(body))
		case strings.HasPrefix(p, "/lots/"):
			node := strings.Trim(strings.TrimPrefix(p, "/lots/"), "/")
			if code := f.broken[node]; code != 0 {
				w.WriteHeader(code)
				return
			}
			game, ok := f.games[node]
			if !ok {
				http.NotFound(w, r)
				return
			}
			_, _ = w.Write([]byte(`<div data-game="` + game + `"></div>`))
		default:
			f.srv.Config.Handler.ServeHTTP(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	f.url = srv.URL
	return f
}

func (f *raiseSite) raised() []string {
	f.rmu.Lock()
	defer f.rmu.Unlock()
	return append([]string(nil), f.raises...)
}

func (f *raiseSite) reply(answer func(game string) (int, string)) {
	f.rmu.Lock()
	defer f.rmu.Unlock()
	f.answer = answer
}

func newRaiseCore(t *testing.T, f *raiseSite) (*Core, string) {
	t.Helper()
	c, _ := newCoreWith(t, f.fakeSite, nil, func(cfg *Config) {
		cfg.BaseURL, cfg.RaisePause, cfg.RaiseCheck = f.url, time.Millisecond, 10*time.Millisecond
	})
	if err := c.CreateVault(testPwd); err != nil {
		t.Fatal(err)
	}
	id := addAcc(t, c)
	waitFor(t, "подключение", func() bool { return state(t, c, id).State == StateOnline })
	return c, id
}

func autoRaise(t *testing.T, c *Core, id string) AutoRaiseDTO {
	t.Helper()
	d, err := c.AutoRaise(id)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func setAutoRaise(t *testing.T, c *Core, id string, on bool) {
	t.Helper()
	if d, err := c.SetAutoRaise(id, on); err != nil || d.Enabled != on {
		t.Fatalf("%+v %v", d, err)
	}
}

// tune меняет сохранённое состояние, как будто прошло время.
func tuneRaise(t *testing.T, c *Core, id string, f func(st *raiseState)) {
	t.Helper()
	s, err := c.need()
	if err != nil {
		t.Fatal(err)
	}
	if err := s.updateRaise(id, f); err != nil {
		t.Fatal(err)
	}
}

func wantRaises(t *testing.T, f *raiseSite, want ...string) {
	t.Helper()
	waitFor(t, fmt.Sprintf("поднятия %v, есть %v", want, f.raised()), func() bool { return len(f.raised()) >= len(want) })
	time.Sleep(100 * time.Millisecond) // лишних запросов быть не должно
	if got := f.raised(); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("поднятия %v, нужно %v", got, want)
	}
}

func TestAutoRaise(t *testing.T) {
	f := newRaiseSite(t)
	c, id := newRaiseCore(t, f)
	time.Sleep(100 * time.Millisecond)
	if d := autoRaise(t, c, id); d.Enabled || !d.Supported || len(f.raised()) != 0 {
		t.Fatalf("без разрешения: %+v, запросы %v", d, f.raised())
	}
	setAutoRaise(t, c, id, true)
	// один запрос на игру со всеми разделами, где есть активные лоты; валюта не поднимается
	wantRaises(t, f, "1:10,11", "2:20")
	d := autoRaise(t, c, id)
	now := time.Now().UnixMilli()
	if d.Games != 2 || d.Error != "" || d.RaisedAt == 0 || d.CheckedAt == 0 || d.NextAt < now+14300*1000 || d.NextAt > now+14600*1000 {
		t.Fatalf("%+v", d)
	}
	// перезапуск ноды не повторяет поднятие
	c.Lock()
	if err := c.Unlock(testPwd); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "подключение", func() bool { return state(t, c, id).State == StateOnline })
	wantRaises(t, f, "1:10,11", "2:20")
	// подошёл срок одной игры
	tuneRaise(t, c, id, func(st *raiseState) { g := st.Games[2]; g.Next = 1; st.Games[2] = g })
	wantRaises(t, f, "1:10,11", "2:20", "2:20")
	// выключено: срок подошёл, но запросов нет; срок при этом не забыт
	setAutoRaise(t, c, id, false)
	tuneRaise(t, c, id, func(st *raiseState) { g := st.Games[2]; g.Next = 1; st.Games[2] = g })
	wantRaises(t, f, "1:10,11", "2:20", "2:20")
	setAutoRaise(t, c, id, true)
	wantRaises(t, f, "1:10,11", "2:20", "2:20", "2:20")
}

func TestAutoRaiseEarlyIsNotError(t *testing.T) {
	f := newRaiseSite(t)
	f.reply(func(string) (int, string) { return 200, `{"error":true,"msg":"Подождите 3 часа."}` })
	c, id := newRaiseCore(t, f)
	setAutoRaise(t, c, id, true)
	wantRaises(t, f, "1:10,11", "2:20")
	now := time.Now().UnixMilli()
	if d := autoRaise(t, c, id); d.Error != "" || d.RaisedAt != 0 || d.NextAt < now+8900*1000 || d.NextAt > now+9200*1000 {
		t.Fatalf("%+v", d)
	}
}

// Отказ по одной игре не мешает остальным, ограничение запросов останавливает всё.
func TestAutoRaiseFailures(t *testing.T) {
	f := newRaiseSite(t)
	f.reply(func(game string) (int, string) {
		if game == "1" {
			return 200, `{"error":true,"msg":"Категория не найдена"}`
		}
		return 200, `{"error":false,"msg":"Предложения подняты"}`
	})
	c, id := newRaiseCore(t, f)
	setAutoRaise(t, c, id, true)
	wantRaises(t, f, "1:10,11", "2:20")
	if d := autoRaise(t, c, id); !strings.Contains(d.Error, "Аккаунты А") || !strings.Contains(d.Error, "Категория не найдена") || d.RaisedAt == 0 {
		t.Fatalf("%+v", d)
	}

	f.reply(func(string) (int, string) { return http.StatusTooManyRequests, "" })
	due := func(st *raiseState) {
		st.Pause = 0
		for g, v := range st.Games {
			v.Next = 1
			st.Games[g] = v
		}
	}
	for i, min := range []int64{5, 10, 20} {
		n := len(f.raised())
		tuneRaise(t, c, id, due)
		waitFor(t, "запрос", func() bool { return len(f.raised()) > n })
		time.Sleep(100 * time.Millisecond)
		if got := len(f.raised()); got != n+1 {
			t.Fatalf("после ограничения запросов ещё %d", got-n-1)
		}
		now := time.Now().UnixMilli()
		if d := autoRaise(t, c, id); d.NextAt < now+min*60000-5000 || d.NextAt > now+min*60000 || !strings.Contains(d.Error, "ограничил") {
			t.Fatalf("сбой %d: %+v, через %d с", i+1, d, (d.NextAt-now)/1000)
		}
	}
	// сайт ответил: пауза и текст ошибки сняты
	f.reply(func(string) (int, string) {
		return 200, `{"error":false,"msg":"Предложения подняты","wait":3600}`
	})
	tuneRaise(t, c, id, due)
	waitFor(t, "снятие ошибки", func() bool { return autoRaise(t, c, id).Error == "" })
}

// Игра, на которой сайт раз за разом ограничивает запросы или отвечает ошибкой, не должна заслонять остальные.
func TestAutoRaiseBadGameDoesNotBlockOthers(t *testing.T) {
	f := newRaiseSite(t)
	bad := http.StatusTooManyRequests
	f.reply(func(game string) (int, string) {
		if game == "1" {
			return bad, ""
		}
		return 200, `{"error":false,"msg":"Предложения подняты","wait":14400}`
	})
	c, id := newRaiseCore(t, f)
	setAutoRaise(t, c, id, true)
	wantRaises(t, f, "1:10,11")
	tuneRaise(t, c, id, func(st *raiseState) { st.Pause = 0 }) // пауза прошла: первой идёт другая игра
	wantRaises(t, f, "1:10,11", "2:20")

	f.rmu.Lock()
	bad = http.StatusInternalServerError
	f.rmu.Unlock()
	tuneRaise(t, c, id, func(st *raiseState) {
		st.Pause = 0
		for g, v := range st.Games {
			v.Next = 1
			st.Games[g] = v
		}
	})
	wantRaises(t, f, "1:10,11", "2:20", "1:10,11", "2:20")
	if d := autoRaise(t, c, id); !strings.Contains(d.Error, "HTTP 500") || !strings.Contains(d.Error, "Аккаунты А") {
		t.Fatalf("%+v", d)
	}
}

// Новый раздел, страница которого не открывается, не мешает поднимать известные игры.
func TestAutoRaiseBrokenSection(t *testing.T) {
	for _, code := range []int{http.StatusBadGateway, http.StatusForbidden} {
		t.Run(fmt.Sprint(code), func(t *testing.T) { testBrokenSection(t, code) })
	}
}

func testBrokenSection(t *testing.T, code int) {
	f := newRaiseSite(t)
	c, id := newRaiseCore(t, f)
	setAutoRaise(t, c, id, true)
	wantRaises(t, f, "1:10,11", "2:20")
	f.rmu.Lock()
	f.lots += section("lots", 30, "Новый раздел", true)
	f.broken = map[string]int{"30": code}
	f.rmu.Unlock()
	tuneRaise(t, c, id, func(st *raiseState) {
		st.CheckedAt = 1
		for g, v := range st.Games {
			v.Next = 1
			st.Games[g] = v
		}
	})
	wantRaises(t, f, "1:10,11", "2:20", "1:10,11", "2:20")
}

// Список лотов долго не читается, пауза выросла больше срока перечитывания: известные игры всё равно поднимаются.
func TestAutoRaiseListDownForLong(t *testing.T) {
	f := newRaiseSite(t)
	c, id := newRaiseCore(t, f)
	setAutoRaise(t, c, id, true)
	wantRaises(t, f, "1:10,11", "2:20")
	f.rmu.Lock()
	f.broken = map[string]int{"": http.StatusBadGateway}
	f.rmu.Unlock()
	tuneRaise(t, c, id, func(st *raiseState) {
		st.CheckedAt, st.Fails = 1, 3 // следующая пауза - 40 минут
		for g, v := range st.Games {
			v.Next = 1
			st.Games[g] = v
		}
	})
	waitFor(t, "сбой чтения", func() bool { return strings.Contains(autoRaise(t, c, id).Error, "502") })
	wantRaises(t, f, "1:10,11", "2:20")
	tuneRaise(t, c, id, func(st *raiseState) { // прошёл 41 минута
		ms := (41 * time.Minute).Milliseconds()
		st.Pause, st.CheckedAt = st.Pause-ms, st.CheckedAt-ms
	})
	wantRaises(t, f, "1:10,11", "2:20", "1:10,11", "2:20")
}

// Ни одну страницу раздела открыть не удалось: это сбой, а не отсутствие лотов.
func TestAutoRaiseNoSectionReadable(t *testing.T) {
	f := newRaiseSite(t)
	f.broken = map[string]int{"10": 502, "11": 502, "20": 502}
	c, id := newRaiseCore(t, f)
	setAutoRaise(t, c, id, true)
	waitFor(t, "чтение списка", func() bool { return autoRaise(t, c, id).CheckedAt != 0 })
	now := time.Now().UnixMilli()
	if d := autoRaise(t, c, id); d.Error == "" || d.Games != 0 || d.NextAt < now+29*60000 || d.NextAt > now+30*60000 {
		t.Fatalf("%+v", d)
	}
}

func TestAutoRaiseSwitchedOffDuringPass(t *testing.T) {
	f := newRaiseSite(t)
	c, id := newRaiseCore(t, f)
	f.reply(func(string) (int, string) {
		if _, err := c.SetAutoRaise(id, false); err != nil {
			t.Error(err)
		}
		return 200, `{"error":false,"msg":"Предложения подняты","wait":14400}`
	})
	setAutoRaise(t, c, id, true)
	wantRaises(t, f, "1:10,11")
	if d := autoRaise(t, c, id); d.Enabled || d.RaisedAt == 0 {
		t.Fatalf("%+v", d)
	}
}

// Часы сервера перевели назад: срок, записанный «в будущем», недействителен.
func TestAutoRaiseClockMovedBack(t *testing.T) {
	f := newRaiseSite(t)
	c, id := newRaiseCore(t, f)
	setAutoRaise(t, c, id, true)
	wantRaises(t, f, "1:10,11", "2:20")
	at := func(d time.Duration) int64 { return time.Now().Add(d).UnixMilli() }
	tuneRaise(t, c, id, func(st *raiseState) {
		g := st.Games[2]
		g.From, g.Next = at(10*time.Hour), at(14*time.Hour)
		st.Games[2] = g
	})
	wantRaises(t, f, "1:10,11", "2:20", "2:20")
}

func TestAutoRaiseUnknownSection(t *testing.T) {
	f := newRaiseSite(t)
	delete(f.games, "10")
	c, id := newRaiseCore(t, f)
	setAutoRaise(t, c, id, true)
	wantRaises(t, f, "1:11", "2:20")
	// раздел стал доступен к следующему чтению списка
	f.rmu.Lock()
	f.games["10"] = "1"
	f.rmu.Unlock()
	tuneRaise(t, c, id, func(st *raiseState) { st.CheckedAt = 1; g := st.Games[1]; g.Next = 1; st.Games[1] = g })
	wantRaises(t, f, "1:11", "2:20", "1:10,11")
}

// Новый ключ от другого пользователя: чужие сроки и разделы не действуют.
func TestAutoRaiseOtherUser(t *testing.T) {
	f := newRaiseSite(t)
	c, id := newRaiseCore(t, f)
	setAutoRaise(t, c, id, true)
	wantRaises(t, f, "1:10,11", "2:20")
	tuneRaise(t, c, id, func(st *raiseState) { st.User = 5 })
	wantRaises(t, f, "1:10,11", "2:20", "1:10,11", "2:20")
}

func TestAutoRaiseAccountLifecycle(t *testing.T) {
	f := newRaiseSite(t)
	c, id := newRaiseCore(t, f)
	if _, err := c.AutoRaise("нет такого"); err == nil {
		t.Fatal("чужой аккаунт")
	}
	if _, err := c.SetAutoRaise("нет такого", true); err == nil {
		t.Fatal("включено для несуществующего аккаунта")
	}
	setAutoRaise(t, c, id, true)
	wantRaises(t, f, "1:10,11", "2:20")
	if err := c.DeleteAccount(id); err != nil {
		t.Fatal(err)
	}
	s, _ := c.need()
	if keys, _ := s.st.KVKeys(raiseKV); len(keys) != 0 || s.loadRaise(id).Enabled {
		t.Fatalf("осталось после удаления аккаунта: %v", keys)
	}
}

// Пока ключ недействителен, запросов на поднятие нет.
func TestAutoRaiseOffline(t *testing.T) {
	f := newRaiseSite(t)
	f.set("init_guest.html", "-")
	c, _ := newCoreWith(t, f.fakeSite, nil, func(cfg *Config) {
		cfg.BaseURL, cfg.RaisePause, cfg.RaiseCheck = f.url, time.Millisecond, 10*time.Millisecond
	})
	if err := c.CreateVault(testPwd); err != nil {
		t.Fatal(err)
	}
	id := addAcc(t, c)
	setAutoRaise(t, c, id, true)
	waitFor(t, "отказ ключа", func() bool { return state(t, c, id).State == StateUnauthorized })
	wantRaises(t, f)
	f.rmu.Lock()
	defer f.rmu.Unlock()
	if f.lists != 0 {
		t.Fatalf("список лотов прочитан %d раз", f.lists)
	}
}

func TestRaisePlan(t *testing.T) {
	refuse := func(e funpay.RaiseError) error { return &e }
	for _, tc := range []struct {
		name     string
		res      funpay.Raised
		err      error
		from, to time.Duration
		raised   bool
		halt     bool
		note     bool
	}{
		{"поднято, срок известен", funpay.Raised{Wait: 14400}, nil, 4 * time.Hour, 4*time.Hour + 91*time.Second, true, false, false},
		{"поднято без срока", funpay.Raised{}, nil, 5 * time.Minute, 10 * time.Minute, true, false, false},
		{"рано", funpay.Raised{}, refuse(funpay.RaiseError{Message: "Подождите", Wait: 60}), time.Minute, 151 * time.Second, false, false, false},
		{"отказ без срока", funpay.Raised{}, refuse(funpay.RaiseError{}), 30 * time.Minute, 32 * time.Minute, false, false, true},
		{"подтверждение", funpay.Raised{}, refuse(funpay.RaiseError{Message: "x", Confirm: true}), 2 * time.Hour, 2*time.Hour + 91*time.Second, false, false, true},
		{"непонятный ответ", funpay.Raised{}, &funpay.ParseError{Op: "raise"}, 30 * time.Minute, 32 * time.Minute, false, false, true},
		{"HTTP 404", funpay.Raised{}, &funpay.HTTPError{Status: 404}, 30 * time.Minute, 32 * time.Minute, false, false, true},
		{"HTTP 502", funpay.Raised{}, &funpay.HTTPError{Status: 502}, 30 * time.Minute, 32 * time.Minute, false, false, true},
		{"ограничение", funpay.Raised{}, funpay.ErrRateLimited, 0, 0, false, true, false},
		{"сеть", funpay.Raised{}, errors.New("нет связи"), 0, 0, false, true, false},
	} {
		for range 50 { // задержка случайная
			o := raisePlan(tc.res, tc.err)
			if o.after < tc.from || o.after > tc.to || o.raised != tc.raised || o.halt != tc.halt || (o.note != "") != tc.note {
				t.Errorf("%s: %+v", tc.name, o)
				break
			}
		}
	}
}
