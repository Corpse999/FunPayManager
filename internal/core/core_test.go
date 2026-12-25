package core

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"funpay-manager/internal/plugins"
)

const (
	testPwd = "correct horse battery"
	testKey = "abcdef0123456789abcdef01"
)

type recorder struct {
	mu      sync.Mutex
	emitted []emitted
	plugin  []plugins.Event
}

type emitted struct {
	name string
	data any
}

func (r *recorder) emit(name string, data any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.emitted = append(r.emitted, emitted{name, data})
}

func (r *recorder) onPlugin(e plugins.Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.plugin = append(r.plugin, e)
}

func (r *recorder) pluginEvents(typ string) []plugins.Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []plugins.Event
	for _, e := range r.plugin {
		if e.Type == typ {
			out = append(out, e)
		}
	}
	return out
}

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "funpay", "testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// history2004 — история чата 2004: одно входящее сообщение 5200 от Buyer_Three.
const history2004 = `{"chat":{"node":{"id":2004,"name":"users-1001-2004","silent":0},"messages":[{"id":5200,"author":2004,"html":"<div class=\"chat-msg-item\" id=\"message-5200\"><div class=\"chat-message\"><div class=\"chat-msg-head\"><div class=\"media media-user\"><div class=\"media-body\"><div class=\"media-user-name\"><a href=\"https://funpay.com/users/2004/\">Buyer_Three</a></div><div class=\"chat-msg-date\" title=\"10 декабря, 12:41:00\">12:41</div></div></div></div><div class=\"chat-msg-body\"><div class=\"chat-msg-text\">Привет</div></div></div></div>"}]}}`

// fakeSite — минимальный FunPay: главная, runner, история чата. Ответы переключаются на лету.
type fakeSite struct {
	srv       *httptest.Server
	mu        sync.Mutex
	home      string // имя фикстуры главной или "" -> HTTP 500
	runner    string
	balance   string       // если задан, заменяет баланс на главной
	guests    atomic.Int32 // сколько следующих главных отдать страницей гостя
	homeHits  atomic.Int32
	total     atomic.Int32
	lastCooks []string
}

func newSite(t *testing.T) *fakeSite {
	f := &fakeSite{home: "init_ok.html", runner: "runner_chats.json"}
	hist := fixture(t, "chat_history.json")
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.total.Add(1)
		f.mu.Lock()
		home, runner, balance := f.home, f.runner, f.balance
		f.lastCooks = append(f.lastCooks, r.Header.Get("Cookie"))
		f.mu.Unlock()
		switch r.URL.Path {
		case "/":
			f.homeHits.Add(1)
			if home == "" {
				http.Error(w, "boom", 500)
				return
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			if f.guests.Load() > 0 {
				f.guests.Add(-1)
				home = "init_guest.html"
			}
			page := fixture(t, home)
			if balance != "" {
				page = bytes.Replace(page, []byte("1 234 ₽"), []byte(balance), 1)
			}
			_, _ = w.Write(page)
		case "/runner/":
			_, _ = w.Write(fixture(t, runner))
		case "/chat/history":
			if r.URL.Query().Get("node") == "2004" {
				_, _ = w.Write([]byte(history2004))
				return
			}
			_, _ = w.Write(hist)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeSite) set(home, runner string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if home != "-" {
		f.home = home
	}
	if runner != "-" {
		f.runner = runner
	}
}

func (f *fakeSite) setBalance(s string) {
	f.mu.Lock()
	f.balance = s
	f.mu.Unlock()
}

func newCore(t *testing.T, site *fakeSite, seed *fstest.MapFS) (*Core, *recorder) {
	t.Helper()
	return newCoreWith(t, site, seed, func(*Config) {})
}

func newCoreWith(t *testing.T, site *fakeSite, seed *fstest.MapFS, tune func(*Config)) (*Core, *recorder) {
	t.Helper()
	rec := &recorder{}
	cfg := Config{
		Dir: t.TempDir(), Emit: rec.emit, OnPluginEvent: rec.onPlugin,
		PollInterval: 20 * time.Millisecond, BackoffBase: 20 * time.Millisecond, BackoffMax: 80 * time.Millisecond,
	}
	if site != nil {
		cfg.BaseURL = site.srv.URL
	}
	if seed != nil {
		cfg.SeedPlugins = seed
	}
	tune(&cfg)
	c, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Shutdown)
	return c, rec
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("не дождались: %s", what)
}

func state(t *testing.T, c *Core, id string) AccountStatus {
	t.Helper()
	sts, err := c.Statuses()
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range sts {
		if s.AccountID == id {
			return s
		}
	}
	t.Fatal("нет статуса аккаунта")
	return AccountStatus{}
}

func addAcc(t *testing.T, c *Core) string {
	t.Helper()
	a, err := c.AddAccount(AccountInput{Name: "Тест", GoldenKey: testKey, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	return a.ID
}

func TestChangePassword(t *testing.T) {
	c, _ := newCore(t, nil, nil)
	if err := c.CreateVault(testPwd); err != nil {
		t.Fatal(err)
	}
	id := addAcc(t, c)
	if err := c.ChangePassword(testPwd, testPwd); err == nil || !strings.Contains(err.Error(), "совпадает") {
		t.Fatalf("тот же пароль: %v", err)
	}
	if err := c.ChangePassword(testPwd, "short"); err == nil || !strings.Contains(err.Error(), "8 символов") {
		t.Fatalf("короткий пароль: %v", err)
	}
	if err := c.ChangePassword("wrong password!", "newpassword1"); err == nil || !strings.Contains(err.Error(), "Осталось попыток: 4") {
		t.Fatalf("неверный текущий: %v", err)
	}
	const newPwd = "новый-пароль-123"
	if err := c.ChangePassword(testPwd, newPwd); err != nil {
		t.Fatal(err)
	}
	c.Lock()
	if err := c.Unlock(testPwd); err == nil {
		t.Fatal("старый пароль не должен открывать хранилище")
	}
	if err := c.Unlock(newPwd); err != nil {
		t.Fatal(err)
	}
	if list, err := c.ListAccounts(); err != nil || len(list) != 1 || list[0].ID != id {
		t.Fatalf("аккаунт должен пережить смену пароля: %v %v", list, err)
	}

	// счётчик после успешной смены сброшен; 5 неверных попыток подряд блокируют хранилище
	for i := 1; i < maxPasswordFails; i++ {
		if err := c.ChangePassword("wrong password!", "newpassword1"); err == nil || err == ErrPasswordLockout {
			t.Fatalf("попытка %d: %v", i, err)
		}
	}
	if err := c.ChangePassword("wrong password!", "newpassword1"); err != ErrPasswordLockout {
		t.Fatalf("ожидали блокировку: %v", err)
	}
	if c.IsUnlocked() {
		t.Fatal("после превышения попыток хранилище должно быть заблокировано")
	}
	if err := c.Unlock(newPwd); err != nil {
		t.Fatal(err)
	}
	if err := c.ChangePassword("wrong password!", "newpassword1"); err == nil || !strings.Contains(err.Error(), "Осталось попыток: 4") {
		t.Fatalf("после разблокировки счётчик должен начаться заново: %v", err)
	}
}

func TestSessionLifecycle(t *testing.T) {
	c, _ := newCore(t, nil, nil)
	if c.VaultExists() || c.IsUnlocked() {
		t.Fatal("в чистом каталоге хранилища быть не должно")
	}
	if _, err := c.ListAccounts(); err == nil || err != ErrLocked {
		t.Fatalf("до разблокировки ожидали ErrLocked, получили %v", err)
	}
	if err := c.CreateVault("short"); err == nil || !strings.Contains(err.Error(), "8 символов") {
		t.Fatalf("короткий пароль: %v", err)
	}
	if c.VaultExists() {
		t.Fatal("хранилище не должно создаться с коротким паролем")
	}
	if err := c.CreateVault(testPwd); err != nil {
		t.Fatal(err)
	}
	if !c.IsUnlocked() || !c.VaultExists() {
		t.Fatal("после создания сессия должна быть открыта")
	}
	if err := c.CreateVault(testPwd); err != ErrVaultExists {
		t.Fatalf("повторное создание: %v", err)
	}
	id := addAcc(t, c)
	c.Lock()
	if c.IsUnlocked() {
		t.Fatal("после Lock сессия должна быть закрыта")
	}
	if _, err := c.Statuses(); err != ErrLocked {
		t.Fatalf("после Lock: %v", err)
	}
	if err := c.Unlock("wrong password!"); err == nil || !strings.Contains(err.Error(), "Неверный мастер-пароль") {
		t.Fatalf("неверный пароль: %v", err)
	}
	if c.IsUnlocked() {
		t.Fatal("неверный пароль не должен открывать сессию")
	}
	if err := c.Unlock(testPwd); err != nil {
		t.Fatal(err)
	}
	list, err := c.ListAccounts()
	if err != nil || len(list) != 1 || list[0].ID != id {
		t.Fatalf("аккаунт должен пережить блокировку: %v %v", list, err)
	}
}

func TestSeedPluginsAndNoSecretsToFrontend(t *testing.T) {
	seed := fstest.MapFS{
		"README.md":             {Data: []byte("x")},
		"example/manifest.json": {Data: []byte(`{"id":"example","name":"Ex","version":"1","permissions":["events"]}`)},
		"example/main.js":       {Data: []byte(`fpm.on("message", function(){})`)},
	}
	c, _ := newCore(t, nil, &seed)
	if err := c.CreateVault(testPwd); err != nil {
		t.Fatal(err)
	}
	list, err := c.ListPlugins()
	if err != nil || len(list) != 1 || list[0].ID != "example" {
		t.Fatalf("пример не скопирован: %+v %v", list, err)
	}
	if list[0].Enabled {
		t.Fatal("плагин должен быть выключен по умолчанию")
	}
	if _, err := os.Stat(filepath.Join(c.PluginsDir(), "README.md")); err == nil {
		t.Fatal("файлы в корне seed копироваться не должны")
	}
	// секреты не попадают в JSON для фронтенда
	site := newSite(t)
	c.cfg.BaseURL = site.srv.URL
	addAcc(t, c)
	accs, _ := c.ListAccounts()
	sts, _ := c.Statuses()
	b1, _ := json.Marshal(accs)
	b2, _ := json.Marshal(sts)
	if strings.Contains(string(b1)+string(b2), testKey) {
		t.Fatal("golden_key попал в данные для фронтенда")
	}
}

func TestWorkerOnlineAndEvents(t *testing.T) {
	site := newSite(t)
	c, rec := newCore(t, site, nil)
	if err := c.CreateVault(testPwd); err != nil {
		t.Fatal(err)
	}
	id := addAcc(t, c)
	waitFor(t, "online", func() bool { return state(t, c, id).State == StateOnline })
	st := state(t, c, id)
	if st.Username != "TestSeller" || st.Balance == "" {
		t.Fatalf("профиль: %+v", st)
	}
	// первый Poll только фиксирует состояние, потом приходит новое
	time.Sleep(100 * time.Millisecond)
	site.set("-", "runner_poll2.json")
	waitFor(t, "message events", func() bool { return len(rec.pluginEvents("message")) >= 2 })
	// события заказов того же опроса рассылаются после сообщений
	waitFor(t, "order events", func() bool {
		return len(rec.pluginEvents("order")) > 0 && len(rec.pluginEvents("orders_counters")) > 0 && len(rec.pluginEvents("chats_changed")) > 0
	})

	var found bool
	for _, e := range rec.pluginEvents("message") {
		d := e.Data.(map[string]any)
		if e.AccountID != id {
			t.Fatalf("accountId = %q", e.AccountID)
		}
		if d["chatId"].(int64) == 2004 {
			found = true
			if d["text"] != "Привет" || d["author"] != "Buyer_Three" || d["isMine"] != false || d["system"] != false {
				t.Fatalf("data = %+v", d)
			}
		}
	}
	if !found {
		t.Fatal("нет сообщения из чата 2004")
	}
	if len(rec.pluginEvents("order")) == 0 || len(rec.pluginEvents("orders_counters")) == 0 || len(rec.pluginEvents("chats_changed")) == 0 {
		t.Fatalf("не хватает событий плагинам: %+v", rec.plugin)
	}
	if len(rec.pluginEvents("account_status")) == 0 {
		t.Fatal("нет account_status")
	}
	// на фронтенд события тоже ушли
	rec.mu.Lock()
	var fe, fs int
	for _, e := range rec.emitted {
		switch e.name {
		case "fp:event":
			fe++
		case "fp:account_status":
			fs++
		}
	}
	rec.mu.Unlock()
	if fe == 0 || fs == 0 {
		t.Fatalf("fp:event=%d fp:account_status=%d", fe, fs)
	}
}

func TestWorkerUnauthorizedStopsPolling(t *testing.T) {
	site := newSite(t)
	site.set("init_guest.html", "-")
	c, _ := newCore(t, site, nil)
	if err := c.CreateVault(testPwd); err != nil {
		t.Fatal(err)
	}
	id := addAcc(t, c)
	waitFor(t, "unauthorized", func() bool { return state(t, c, id).State == StateUnauthorized })
	hits := site.homeHits.Load()
	time.Sleep(300 * time.Millisecond) // при активном опросе/повторах за это время было бы много запросов
	if site.homeHits.Load() != hits {
		t.Fatalf("опрос не остановлен: %d -> %d", hits, site.homeHits.Load())
	}
	if _, err := c.GetChats(t.Context(), id); err == nil {
		t.Fatal("действия на неавторизованном аккаунте должны отклоняться")
	}
	// правка аккаунта перезапускает воркер
	site.set("init_ok.html", "-")
	if _, err := c.UpdateAccount(AccountInput{ID: id, Name: "Тест", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "online after update", func() bool { return state(t, c, id).State == StateOnline })
	// пустой golden_key = не менять: на сайт уходит прежний ключ
	site.mu.Lock()
	last := site.lastCooks[len(site.lastCooks)-1]
	site.mu.Unlock()
	if !strings.Contains(last, testKey) {
		t.Fatalf("после Update ключ должен сохраниться, cookie=%q", last)
	}
}

func TestWorkerBackoffAndRecovery(t *testing.T) {
	site := newSite(t)
	site.set("", "-") // главная отвечает 500
	c, rec := newCore(t, site, nil)
	if err := c.CreateVault(testPwd); err != nil {
		t.Fatal(err)
	}
	id := addAcc(t, c)
	waitFor(t, "error state", func() bool { return state(t, c, id).State == StateError })
	st := state(t, c, id)
	if st.Error == "" || strings.Contains(st.Error, testKey) {
		t.Fatalf("текст ошибки: %q", st.Error)
	}
	// воркер продолжает повторять попытки с растущей паузой (не останавливается)
	h1 := site.homeHits.Load()
	waitFor(t, "retries", func() bool { return site.homeHits.Load() >= h1+2 })

	site.set("init_ok.html", "-")
	waitFor(t, "recovered", func() bool { return state(t, c, id).State == StateOnline })
	if st := state(t, c, id); st.Error != "" {
		t.Fatalf("ошибка должна очиститься: %q", st.Error)
	}
	logs, err := c.RecentLogs(50)
	if err != nil {
		t.Fatal(err)
	}
	var sawErr bool
	for _, l := range logs {
		if strings.Contains(l.Message, testKey) {
			t.Fatal("секрет в журнале")
		}
		if l.Level == "warn" && l.Source == "account" {
			sawErr = true
		}
	}
	if !sawErr {
		t.Fatal("ошибка соединения должна попасть в журнал")
	}
	_ = rec
}

func TestBackoffFunc(t *testing.T) {
	base, max := 5*time.Second, 2*time.Minute
	want := []time.Duration{5 * time.Second, 10 * time.Second, 20 * time.Second, 40 * time.Second, 80 * time.Second, 2 * time.Minute, 2 * time.Minute}
	for i, w := range want {
		if got := backoff(i+1, base, max); got != w {
			t.Errorf("backoff(%d) = %v, want %v", i+1, got, w)
		}
	}
}

func TestSendMessageValidationAndChats(t *testing.T) {
	site := newSite(t)
	c, _ := newCore(t, site, nil)
	if err := c.CreateVault(testPwd); err != nil {
		t.Fatal(err)
	}
	id := addAcc(t, c)
	waitFor(t, "online", func() bool { return state(t, c, id).State == StateOnline })
	ctx := t.Context()
	if err := c.SendMessage(ctx, id, 0, "x"); err == nil {
		t.Fatal("chatID=0 должен отклоняться")
	}
	if err := c.SendMessage(ctx, id, 1, "   "); err == nil {
		t.Fatal("пустое сообщение должно отклоняться")
	}
	if err := c.SendMessage(ctx, id, 1, strings.Repeat("я", MaxMessageRunes+1)); err == nil || !strings.Contains(err.Error(), "слишком длинное") {
		t.Fatalf("длинное сообщение: %v", err)
	}
	if err := c.SendMessage(ctx, "no-such", 1, "hi"); err == nil {
		t.Fatal("неизвестный аккаунт")
	}
	chats, err := c.GetChats(ctx, id)
	if err != nil || len(chats) == 0 {
		t.Fatalf("чаты: %v %v", chats, err)
	}
	hist, err := c.GetChatHistory(ctx, id, chats[0].ID, 0)
	if err != nil || len(hist) == 0 || hist[0].ChatID != chats[0].ID {
		t.Fatalf("история: %v %v", hist, err)
	}
}

func TestTemplatesCRUD(t *testing.T) {
	c, _ := newCore(t, nil, nil)
	if err := c.CreateVault(testPwd); err != nil {
		t.Fatal(err)
	}
	if _, err := c.AddTemplate("", "text"); err == nil {
		t.Fatal("пустое название")
	}
	tp, err := c.AddTemplate(" Привет ", "Здравствуйте!")
	if err != nil || tp.Title != "Привет" {
		t.Fatalf("%+v %v", tp, err)
	}
	if err := c.UpdateTemplate(tp.ID, "Новое", "Текст"); err != nil {
		t.Fatal(err)
	}
	l, _ := c.ListTemplates()
	if len(l) != 1 || l[0].Title != "Новое" {
		t.Fatalf("%+v", l)
	}
	if err := c.DeleteTemplate(tp.ID); err != nil {
		t.Fatal(err)
	}
	if err := c.DeleteTemplate(tp.ID); err == nil {
		t.Fatal("повторное удаление должно вернуть ошибку")
	}
}

func TestUpdateAccountProxyPasswordNotSentToNewHost(t *testing.T) {
	c, _ := newCore(t, nil, nil)
	if err := c.CreateVault(testPwd); err != nil {
		t.Fatal(err)
	}
	a, err := c.AddAccount(AccountInput{Name: "P", GoldenKey: testKey, Enabled: false,
		ProxyEnabled: true, ProxyType: "http", ProxyHost: "old.example", ProxyPort: 8080,
		ProxyUsername: "user", ProxyPassword: "secret-pass"})
	if err != nil {
		t.Fatal(err)
	}
	in := AccountInput{ID: a.ID, Name: "P", Enabled: false, ProxyEnabled: true, ProxyType: "http",
		ProxyHost: "new.example", ProxyPort: 8080}
	if _, err := c.UpdateAccount(in); err == nil || !strings.Contains(err.Error(), "пароль") {
		t.Fatalf("при смене хоста без пароля ожидалась ошибка про пароль, получили %v", err)
	}
	s, _ := c.need()
	got, _ := s.accs.Get(a.ID)
	if got.Proxy.Host != "old.example" || got.Proxy.Password != "secret-pass" {
		t.Fatalf("аккаунт не должен измениться: %v", got)
	}
	// хост не менялся: пустые поля = не менять
	in.ProxyHost = "old.example"
	if _, err := c.UpdateAccount(in); err != nil {
		t.Fatal(err)
	}
	got, _ = s.accs.Get(a.ID)
	if got.Proxy.Username != "user" || got.Proxy.Password != "secret-pass" {
		t.Fatalf("логин и пароль должны сохраниться: %v", got)
	}
	// новый хост с новым паролем
	in.ProxyHost, in.ProxyPassword = "new.example", "np"
	if _, err := c.UpdateAccount(in); err != nil {
		t.Fatal(err)
	}
	got, _ = s.accs.Get(a.ID)
	if got.Proxy.Host != "new.example" || got.Proxy.Password != "np" || got.Proxy.Username != "user" {
		t.Fatalf("%v", got)
	}
}

func TestParallelUpdateAndLockLeavesNoWorkers(t *testing.T) {
	site := newSite(t)
	c, _ := newCore(t, site, nil)
	if err := c.CreateVault(testPwd); err != nil {
		t.Fatal(err)
	}
	id := addAcc(t, c)
	var wg sync.WaitGroup
	stop := make(chan struct{})
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				_, _ = c.UpdateAccount(AccountInput{ID: id, Name: "Тест", Enabled: true})
			}
		}()
	}
	time.Sleep(150 * time.Millisecond)
	c.Lock()
	close(stop)
	wg.Wait()
	n := site.total.Load()
	time.Sleep(300 * time.Millisecond)
	if got := site.total.Load(); got != n {
		t.Fatalf("после Lock воркеры продолжают опрос: %d -> %d запросов", n, got)
	}
}

func TestSeedOnlyOnceAndUnlockWhileOpen(t *testing.T) {
	seed := fstest.MapFS{
		"example/manifest.json": {Data: []byte(`{"id":"example","name":"Ex","version":"1","permissions":["events"]}`)},
		"example/main.js":       {Data: []byte(`fpm.on("message", function(){})`)},
	}
	c, _ := newCore(t, nil, &seed)
	if err := c.CreateVault(testPwd); err != nil {
		t.Fatal(err)
	}
	if err := c.Unlock(testPwd); err == nil {
		t.Fatal("Unlock при открытой сессии должен вернуть ошибку")
	}
	// включаем через БД, не запуская процесс плагина (изолирует тест от рантайма плагинов)
	sess, _ := c.need()
	if err := sess.st.KVSet("sys:enabled", "example", "1"); err != nil {
		t.Fatal(err)
	}
	c.Lock()
	if err := os.RemoveAll(filepath.Join(c.PluginsDir(), "example")); err != nil {
		t.Fatal(err)
	}
	if err := c.Unlock(testPwd); err != nil {
		t.Fatal(err)
	}
	list, _ := c.ListPlugins()
	if len(list) != 0 {
		t.Fatalf("удалённый пример не должен возвращаться: %+v", list)
	}
}
