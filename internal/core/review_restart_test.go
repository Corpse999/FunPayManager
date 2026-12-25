package core

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// Плагины запускаются раньше, чем подключаются аккаунты: последняя попытка ответить на отзыв не должна сгореть на этом.
func TestReviewReplySurvivesNodeRestart(t *testing.T) {
	var replies atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			_, _ = w.Write(fixture(t, "init_ok.html"))
		case "/runner/":
			_, _ = w.Write(fixture(t, "runner_chats.json"))
		case "/orders/ABCD1234/":
			_, _ = w.Write([]byte(`<div class="order-review"><div class="rating rating5"></div></div>`))
		case "/orders/review":
			replies.Add(1)
			_, _ = w.Write([]byte(`{"content":"ok"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	c, _ := newCoreWith(t, nil, nil, func(cfg *Config) { cfg.BaseURL = srv.URL })
	if err := c.CreateVault(testPwd); err != nil {
		t.Fatal(err)
	}
	id := addAcc(t, c)
	files := map[string][]byte{}
	for _, f := range []string{"manifest.json", "main.js"} {
		b, err := os.ReadFile(filepath.Join("..", "..", "plugins", "autoresponder", f))
		if err != nil {
			t.Fatal(err)
		}
		files[f] = b
	}
	if _, err := c.InstallPlugin(files); err != nil {
		t.Fatal(err)
	}
	if err := c.SetPluginSettings("autoresponder", map[string]any{"delay_sec": 0.0, "greet_enabled": false, "review_5": "Спасибо!"}); err != nil {
		t.Fatal(err)
	}
	if err := c.EnablePlugin("autoresponder"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "аккаунт в сети", func() bool { return state(t, c, id).State == StateOnline })
	pending, _ := json.Marshal(map[string]any{id + ":ABCD1234": map[string]any{
		"acc": id, "chat": 2002, "buyer": "Buyer_One", "order": "ABCD1234", "tries": 5, "at": 1}})
	if err := c.current().st.KVSet("autoresponder", "reviews", string(pending)); err != nil {
		t.Fatal(err)
	}
	c.Lock()
	if err := c.Unlock(testPwd); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "ответ на отзыв после перезапуска", func() bool { return replies.Load() == 1 })
	logs, err := c.RecentLogs(100)
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range logs {
		if strings.Contains(l.Message, "ответьте вручную") {
			t.Errorf("лишнее сообщение об отказе: %s", l.Message)
		}
	}
}
