package core

import (
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"funpay-manager/internal/plugins"
	"funpay-manager/internal/store"
)

func TestMain(m *testing.M) {
	if plugins.MaybeRunHost() { // тестовый бинарник, запущенный как процесс плагина
		return
	}
	os.Exit(m.Run())
}

// senderSite — сайт, который принимает сообщение и отвечает на него только после закрытия release.
func senderSite(t *testing.T, answer string) (url string, got *atomic.Int32, release chan struct{}) {
	got, release = &atomic.Int32{}, make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/":
			_, _ = w.Write(fixture(t, "init_ok.html"))
		case r.URL.Path == "/runner/" && strings.Contains(r.FormValue("request"), "chat_message"):
			got.Add(1)
			select {
			case <-release:
				_, _ = w.Write([]byte(answer))
			case <-r.Context().Done():
			}
		case r.URL.Path == "/runner/":
			_, _ = w.Write([]byte(`{"objects":[]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL, got, release
}

// startSender запускает плагин, который отправляет одно сообщение в чат 2004, как только аккаунт подключится.
func startSender(t *testing.T, url string) *Core {
	t.Helper()
	c, _ := newCore(t, nil, nil)
	c.cfg.BaseURL = url
	if err := c.CreateVault(testPwd); err != nil {
		t.Fatal(err)
	}
	id := addAcc(t, c)
	waitFor(t, "аккаунт в сети", func() bool { return state(t, c, id).State == StateOnline })
	installSender(t, c)
	return c
}

func installSender(t *testing.T, c *Core) {
	t.Helper()
	if _, err := c.InstallPlugin(map[string][]byte{
		"manifest.json": []byte(`{"id":"spam","name":"Spam","version":"1","permissions":["actions"]}`),
		"main.js": []byte(`setTimeout(function(){ fpm.chats.send(fpm.accounts.list()[0].id, 2004, "x")
			.then(function(){ fpm.log.info("ok") }, function(e){ fpm.log.info("fail") }); fpm.log.info("go") }, 1)`),
	}); err != nil {
		t.Fatal(err)
	}
	if err := c.EnablePlugin("spam"); err != nil {
		t.Fatal(err)
	}
}

func actions(l []store.LogEntry) (out []store.LogEntry) {
	for _, e := range l {
		if strings.HasPrefix(e.Source, store.ActionSourcePrefix) {
			out = append(out, e)
		}
	}
	return out
}

func checkUnknown(t *testing.T, l []store.LogEntry) {
	t.Helper()
	a := actions(l)
	if len(a) != 1 || a[0].Source != "action:spam" || a[0].Level != "warn" || a[0].AccountID == "" ||
		!strings.Contains(a[0].Message, "2004") || !strings.Contains(a[0].Message, "неизвестно") {
		t.Fatalf("записи о действиях: %+v", a)
	}
}

// Сайт получил сообщение, а процесс плагина завершился раньше ответа: запись в журнале всё равно есть.
func TestPluginExitDoesNotHideSentMessage(t *testing.T) {
	url, got, _ := senderSite(t, "")
	c := startSender(t, url)
	waitFor(t, "сообщение на сайте", func() bool { return got.Load() == 1 })
	if err := c.DisablePlugin("spam"); err != nil {
		t.Fatal(err)
	}
	var l []store.LogEntry
	waitFor(t, "запись о действии", func() bool {
		l, _ = c.current().st.RecentLogs(0)
		return len(actions(l)) > 0
	})
	checkUnknown(t, l)
}

// То же при остановке ноды: запись успевает попасть в базу до её закрытия.
func TestShutdownDoesNotHideSentMessage(t *testing.T) {
	url, got, _ := senderSite(t, "")
	c := startSender(t, url)
	waitFor(t, "сообщение на сайте", func() bool { return got.Load() == 1 })
	c.Shutdown()
	st, err := store.Open(c.dbPath())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	l, err := st.RecentLogs(0)
	if err != nil {
		t.Fatal(err)
	}
	checkUnknown(t, l)
}

// Обычный успех — одна запись info; отказ сайта записи о действии не создаёт.
func TestPluginActionLogOnAnswer(t *testing.T) {
	for _, tc := range []struct{ name, answer, result string }{
		{"успех", `{"objects":[],"response":{"ok":1}}`, "ok"},
		{"отказ", `{"objects":[],"response":{"error":"нельзя"}}`, "fail"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			url, got, release := senderSite(t, tc.answer)
			close(release)
			c := startSender(t, url)
			waitFor(t, "сообщение на сайте", func() bool { return got.Load() == 1 })
			var l []store.LogEntry
			waitFor(t, "ответ плагину", func() bool {
				l, _ = c.current().st.RecentLogs(0)
				for _, e := range l {
					if e.Source == "plugin:spam" && e.Message == tc.result {
						return true
					}
				}
				return false
			})
			a := actions(l)
			if tc.result == "fail" {
				if len(a) != 0 {
					t.Fatalf("%+v", a)
				}
				return
			}
			if len(a) != 1 || a[0].Level != "info" || !strings.Contains(a[0].Message, "отправил сообщение в чат 2004") {
				t.Fatalf("%+v", a)
			}
		})
	}
}

// Сайт завис на входе, и отправка плагина ждёт своей очереди к аккаунту. Плагин всё равно сразу выключается и
// удаляется: нежелательный плагин нельзя оставлять работать из-за неответившего сайта.
func TestPluginWaitingForLoginStopsAtOnce(t *testing.T) {
	var logins atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		logins.Add(1)
		<-r.Context().Done()
	}))
	t.Cleanup(srv.Close)
	for name, stop := range map[string]func(*Core) error{
		"выключение": func(c *Core) error { return c.DisablePlugin("spam") },
		"удаление":   func(c *Core) error { return c.DeletePlugin("spam") },
	} {
		t.Run(name, func(t *testing.T) {
			logins.Store(0)
			c, _ := newCore(t, nil, nil)
			c.cfg.BaseURL = srv.URL
			if err := c.CreateVault(testPwd); err != nil {
				t.Fatal(err)
			}
			addAcc(t, c)
			waitFor(t, "вход", func() bool { return logins.Load() > 0 })
			installSender(t, c)
			waitFor(t, "отправка", func() bool {
				l, _ := c.current().st.RecentLogs(0)
				for _, e := range l {
					if e.Source == "plugin:spam" && e.Message == "go" {
						return true
					}
				}
				return false
			})
			time.Sleep(200 * time.Millisecond) // отправка уходит из процесса плагина параллельно с записью «go»
			res := make(chan error, 1)
			go func() { res <- stop(c) }()
			select {
			case err := <-res:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("плагин не остановился за 5 с")
			}
		})
	}
}
