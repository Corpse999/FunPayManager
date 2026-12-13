package panel

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"funpay-manager/internal/accounts"
	"funpay-manager/internal/core"
	"funpay-manager/internal/nodeapi"
	"funpay-manager/internal/plugins"
)

var bg = context.Background()

func TestNormalizeAddress(t *testing.T) {
	ok := map[string]string{
		"example.com":       "example.com:7443",
		"example.com:8000":  "example.com:8000",
		" 10.0.0.5 ":        "10.0.0.5:7443",
		"[::1]":             "[::1]:7443",
		"[2001:db8::1]:443": "[2001:db8::1]:443",
		"my_node-1.local":   "my_node-1.local:7443",
	}
	for in, want := range ok {
		got, err := normalizeAddress(in)
		if err != nil || got != want {
			t.Errorf("%q: got %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"", "https://a.com", "a.com/x", "a.com:0", "a.com:70000", "a.com:x", "::1", "[::1", "a b.com",
		"user@a.com", "-a.com", "a..com", "a.com:", "[1.2.3.4]", "a.com?x=1"} {
		if got, err := normalizeAddress(in); err == nil {
			t.Errorf("%q должен быть отклонён, получено %q", in, got)
		}
	}
}

func TestServerNameLimits(t *testing.T) {
	e := newEnv(t)
	for _, name := range []string{"", "   ", strings.Repeat("я", 65), "a\x00b"} {
		if _, err := e.p.AddServer(name, "example.com"); err == nil {
			t.Errorf("имя %q должно быть отклонено", name)
		}
	}
	if _, err := e.p.AddServer(strings.Repeat("я", 64), "example.com"); err != nil {
		t.Fatal(err)
	}
}

func TestServerPersistsAndHidesKeys(t *testing.T) {
	e := newEnv(t)
	sec, err := e.p.AddServer("Москва", "192.0.2.1:9000")
	if err != nil {
		t.Fatal(err)
	}
	if sec.Server.Address != "192.0.2.1:9000" || sec.Server.Name != "Москва" {
		t.Fatalf("server: %+v", sec.Server)
	}
	wantEnv := "NODE_PORT=9000\nSECRET_KEY=" + sec.SecretKey + "\n"
	if sec.Env != wantEnv {
		t.Errorf("env = %q", sec.Env)
	}
	for _, s := range []string{"fpm-node", "funpay-manager-node:latest", "unless-stopped", "env_file: .env",
		`"${NODE_PORT}:${NODE_PORT}"`, "fpm-data:/data"} {
		if !strings.Contains(sec.Compose, s) {
			t.Errorf("compose без %q", s)
		}
	}
	if _, err := nodeapi.DecodeSecretKey(sec.SecretKey); err != nil {
		t.Fatal(err)
	}

	e.p.Lock()
	if _, err := e.p.ListServers(); err == nil {
		t.Fatal("после Lock список серверов должен быть недоступен")
	}
	if err := e.p.Unlock(testPassword); err != nil {
		t.Fatal(err)
	}
	l, err := e.p.ListServers()
	if err != nil || len(l) != 1 || l[0].ID != sec.Server.ID || l[0].Name != "Москва" {
		t.Fatalf("после Unlock: %+v %v", l, err)
	}
	again, err := e.p.ServerSecret(sec.Server.ID)
	if err != nil || again.SecretKey != sec.SecretKey || again.Env != sec.Env {
		t.Fatalf("повторный секрет отличается: %v", err)
	}

	// Ключи не выводятся при случайном логировании.
	s := e.p.current()
	rec := s.records[0]
	sk, _ := nodeapi.DecodeSecretKey(sec.SecretKey)
	for _, out := range []string{fmt.Sprintf("%v|%+v|%#v", rec, rec, rec), fmt.Sprintf("%v|%#v", again, again),
		fmt.Sprintf("%v", rec.Creds)} {
		for _, secret := range []string{rec.SecretKey, rec.Creds.ClientKey, sk.NodeKey, sk.DataKey} {
			if strings.Contains(out, secret) {
				t.Fatalf("секрет попал в вывод: %q", out)
			}
		}
	}

	if _, err := e.p.UpdateServer(sec.Server.ID, "Берлин", "example.org:7000"); err != nil {
		t.Fatal(err)
	}
	if info, _ := e.p.ServerSecret(sec.Server.ID); info.Server.Name != "Берлин" || info.Server.Address != "example.org:7000" ||
		!strings.HasPrefix(info.Env, "NODE_PORT=7000\n") || info.SecretKey != sec.SecretKey {
		t.Fatalf("UpdateServer: %+v", info.Server)
	}
	if err := e.p.DeleteServer(sec.Server.ID); err != nil {
		t.Fatal(err)
	}
	if l, _ := e.p.ListServers(); len(l) != 0 {
		t.Fatal("сервер не удалён")
	}
	if err := e.p.DeleteServer(sec.Server.ID); err == nil {
		t.Fatal("повторное удаление должно вернуть ошибку")
	}
}

func TestRoutingAndAggregation(t *testing.T) {
	e := newEnv(t)
	n1 := e.addNode("Первый")
	n2 := e.addNode("Второй")
	n1.setAccounts("a1")
	n2.setAccounts("a2", "a3")
	e.waitOnline(n1)
	e.waitOnline(n2)

	list, err := e.p.ListAccounts(bg)
	if err != nil || len(list) != 3 {
		t.Fatalf("ListAccounts: %+v %v", list, err)
	}
	byID := map[string]Account{}
	for _, a := range list {
		byID[a.ID] = a
	}
	if byID["a1"].ServerID != n1.id || byID["a1"].ServerName != "Первый" || byID["a3"].ServerID != n2.id {
		t.Fatalf("серверы аккаунтов: %+v", byID)
	}
	sts, err := e.p.AccountStatuses(bg)
	if err != nil || len(sts) != 3 {
		t.Fatalf("AccountStatuses: %+v %v", sts, err)
	}

	n2.handle(nodeapi.MChatsList, func(p json.RawMessage) (any, string) {
		return []core.ChatDTO{{ID: 7, Name: "buyer"}}, ""
	})
	chats, err := e.p.GetChats(bg, "a3")
	if err != nil || len(chats) != 1 || chats[0].ID != 7 {
		t.Fatalf("GetChats: %+v %v", chats, err)
	}
	if len(n1.callsOf(nodeapi.MChatsList)) != 0 || len(n2.callsOf(nodeapi.MChatsList)) != 1 {
		t.Fatal("вызов ушёл не на тот сервер")
	}
	var got nodeapi.AccountParams
	_ = json.Unmarshal(n2.callsOf(nodeapi.MChatsList)[0].Params, &got)
	if got.AccountID != "a3" {
		t.Fatalf("params: %+v", got)
	}

	// Категория FunPay уходит как category_id.
	n1.handle(nodeapi.MLotsRaise, func(p json.RawMessage) (any, string) { return core.RaiseResult{OK: true, Wait: 3}, "" })
	r, err := e.p.RaiseLots(bg, "a1", 42)
	if err != nil || !r.OK || r.Wait != 3 {
		t.Fatalf("RaiseLots: %+v %v", r, err)
	}
	var cp nodeapi.CategoryParams
	_ = json.Unmarshal(n1.callsOf(nodeapi.MLotsRaise)[0].Params, &cp)
	if cp.CategoryID != 42 || cp.AccountID != "a1" {
		t.Fatalf("category params: %+v", cp)
	}

	// Аккаунт, появившийся на ноде после подключения: список перечитывается.
	n1.setAccounts("a1", "a4")
	n1.handle(nodeapi.MChatsRead, func(json.RawMessage) (any, string) { return nil, "" })
	if err := e.p.MarkChatRead(bg, "a4", 1); err != nil {
		t.Fatalf("новый аккаунт не найден: %v", err)
	}
	if len(n1.callsOf(nodeapi.MChatsRead)) != 1 {
		t.Fatal("вызов не дошёл")
	}

	if _, err := e.p.GetChats(bg, "nope"); err == nil || err.Error() != "Аккаунт не найден" {
		t.Fatalf("ожидалась ошибка «Аккаунт не найден», получено %v", err)
	}

	// Ошибка приложения — как есть.
	n2.handle(nodeapi.MChatsSend, func(json.RawMessage) (any, string) {
		return nil, "Сообщение не доставлено: слишком длинное"
	})
	if err := e.p.SendMessage(bg, "a2", 1, "x"); err == nil || err.Error() != "Сообщение не доставлено: слишком длинное" {
		t.Fatalf("app error: %v", err)
	}
}

func TestAddAccountRequiresServerAndHidesSecrets(t *testing.T) {
	e := newEnv(t)
	n := e.addNode("Нода")
	e.waitOnline(n)
	if _, err := e.p.AddAccount(bg, AccountInput{Name: "x", ServerID: "missing"}); err == nil {
		t.Fatal("ожидалась ошибка неизвестного сервера")
	}
	n.handle(nodeapi.MAccountsAdd, func(p json.RawMessage) (any, string) {
		return nil, "Некорректный ключ SECRETGOLDEN"
	})
	_, err := e.p.AddAccount(bg, AccountInput{Name: "x", GoldenKey: "SECRETGOLDEN", ServerID: n.id})
	if err == nil || strings.Contains(err.Error(), "SECRETGOLDEN") {
		t.Fatalf("секрет в ошибке: %v", err)
	}
	n.handle(nodeapi.MAccountsAdd, func(p json.RawMessage) (any, string) {
		var in core.AccountInput
		_ = json.Unmarshal(p, &in)
		n.setAccounts("new1")
		return accounts.Public{ID: "new1", Name: in.Name, Enabled: in.Enabled}, ""
	})
	acc, err := e.p.AddAccount(bg, AccountInput{ID: "ignored", Name: "Магазин", GoldenKey: "k", Enabled: true, ServerID: n.id})
	if err != nil || acc.ID != "new1" || acc.ServerID != n.id || acc.ServerName != "Нода" {
		t.Fatalf("AddAccount: %+v %v", acc, err)
	}
	var sent core.AccountInput
	_ = json.Unmarshal(n.callsOf(nodeapi.MAccountsAdd)[len(n.callsOf(nodeapi.MAccountsAdd))-1].Params, &sent)
	if sent.ID != "" || sent.GoldenKey != "k" {
		t.Fatalf("отправлено: %+v", sent)
	}
	n.handle(nodeapi.MAccountsUpdate, func(p json.RawMessage) (any, string) {
		return accounts.Public{ID: "new1", Name: "Новое имя"}, ""
	})
	upd, err := e.p.UpdateAccount(bg, AccountInput{ID: "new1", Name: "Новое имя", ServerID: n.id})
	if err != nil || upd.Name != "Новое имя" || upd.ServerID != n.id {
		t.Fatalf("UpdateAccount: %+v %v", upd, err)
	}
}

func TestOfflineAndReconnect(t *testing.T) {
	e := newEnv(t)
	n := e.addNode("Рабочий")
	n.setAccounts("a1", "a2")
	e.waitOnline(n)

	n.kill()
	e.ev.waitFor(t, "server offline", isServerStatus(n.id, StateOffline))
	for _, id := range []string{"a1", "a2"} {
		ev := e.ev.waitFor(t, "account offline "+id, func(x emitted) bool {
			st, ok := x.data.(core.AccountStatus)
			return x.name == "fp:account_status" && ok && st.AccountID == id && st.State == "offline"
		})
		if ev.data.(core.AccountStatus).Error != "Сервер «Рабочий» недоступен" {
			t.Errorf("текст ошибки: %q", ev.data.(core.AccountStatus).Error)
		}
	}
	// Повторные неудачные попытки не плодят события offline.
	time.Sleep(300 * time.Millisecond)
	isA1Offline := func(x emitted) bool {
		st, ok := x.data.(core.AccountStatus)
		return ok && st.AccountID == "a1" && st.State == "offline"
	}
	if c := e.ev.count(isA1Offline); c != 1 {
		t.Errorf("статусов offline для аккаунта: %d, ожидался 1", c)
	}
	info := mustServer(t, e.p, n.id)
	if info.State != StateOffline || info.Error == "" || info.LastSeen == 0 {
		t.Fatalf("info: %+v", info)
	}
	// Для офлайн-сервера: аккаунты из кэша, статусы offline, вызовы — понятная ошибка.
	accs, _ := e.p.ListAccounts(bg)
	if len(accs) != 2 {
		t.Fatalf("кэш аккаунтов: %+v", accs)
	}
	sts, _ := e.p.AccountStatuses(bg)
	if len(sts) != 2 || sts[0].State != "offline" {
		t.Fatalf("статусы: %+v", sts)
	}
	if _, err := e.p.GetChats(bg, "a1"); err == nil || !strings.Contains(err.Error(), "Сервер «Рабочий» недоступен") {
		t.Fatalf("ошибка вызова: %v", err)
	}

	before := len(e.ev.snapshot())
	n.revive()
	e.ev.waitAfter(t, before, "server back online", func(x emitted) bool {
		si, ok := x.data.(ServerInfo)
		return x.name == "server:status" && ok && si.State == StateOnline && si.Accounts == 2
	})
	e.ev.waitAfter(t, before, "status after reconnect", func(x emitted) bool {
		st, ok := x.data.(core.AccountStatus)
		return x.name == "fp:account_status" && ok && st.State == core.StateOnline && st.AccountID == "a1"
	})
}

func mustServer(t *testing.T, p *Panel, id string) ServerInfo {
	t.Helper()
	l, err := p.ListServers()
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range l {
		if s.ID == id {
			return s
		}
	}
	t.Fatal("сервер не найден")
	return ServerInfo{}
}

func TestEventForwarding(t *testing.T) {
	e := newEnv(t)
	n := e.addNode("Нода")
	n.setAccounts("a1")
	e.waitOnline(n)

	n.send(nodeapi.EventPluginUI, `{"plugin_id":"auto","kind":"notify","tab_id":"main","text":"привет"}`)
	ev := e.ev.waitFor(t, "plugin:ui", func(x emitted) bool { return x.name == "plugin:ui" })
	pu := ev.data.(PluginUIEvent)
	if pu.ServerID != n.id || pu.PluginID != "auto" || pu.Kind != "notify" || pu.TabID != "main" || pu.Text != "привет" {
		t.Fatalf("plugin:ui: %+v", pu)
	}
	js, _ := json.Marshal(pu)
	if !strings.Contains(string(js), `"server_id"`) {
		t.Fatalf("json: %s", js)
	}

	n.send(nodeapi.EventFP, `{"account_id":"a1","type":"new_message","chat_id":5,"message":{"id":9,"text":"hi"}}`)
	fe := e.ev.waitFor(t, "fp:event", func(x emitted) bool { return x.name == "fp:event" })
	if d := fe.data.(core.EventDTO); d.AccountID != "a1" || d.ChatID != 5 || d.Message == nil || d.Message.Text != "hi" {
		t.Fatalf("fp:event: %+v", d)
	}
	n.send(nodeapi.EventAccountStatus, `{"account_id":"a1","state":"error","error":"boom"}`)
	e.ev.waitFor(t, "fp:account_status", func(x emitted) bool {
		st, ok := x.data.(core.AccountStatus)
		return ok && x.name == "fp:account_status" && st.State == "error" && st.Error == "boom"
	})

	// Мусор: не объект, неизвестный аккаунт (в списке ноды его нет), неизвестное событие.
	n.send(nodeapi.EventFP, `[1,2,3]`)
	n.send(nodeapi.EventFP, `"str"`)
	n.send(nodeapi.EventFP, `{"account_id":"stranger","type":"new_order"}`)
	n.send("other", `{"x":1}`)
	n.send(nodeapi.EventPluginUI, `not json`)
	// Маркер: после него все предыдущие события уже обработаны.
	n.send(nodeapi.EventPluginUI, `{"plugin_id":"marker","kind":"refresh"}`)
	e.ev.waitFor(t, "marker", func(x emitted) bool {
		pu, ok := x.data.(PluginUIEvent)
		return ok && pu.PluginID == "marker"
	})
	if c := e.ev.count(func(x emitted) bool { return x.name == "fp:event" }); c != 1 {
		t.Fatalf("fp:event проброшено %d, ожидалось 1", c)
	}

	// Новый аккаунт на ноде: первое событие отбрасывается, список перечитывается асинхронно,
	// следующие события пробрасываются.
	n.setAccounts("a1", "a9")
	n.send(nodeapi.EventFP, `{"account_id":"a9","type":"new_order"}`)
	e.ev.waitFor(t, "status of new account after refresh", func(x emitted) bool {
		st, ok := x.data.(core.AccountStatus)
		return ok && st.AccountID == "a9"
	})
	n.send(nodeapi.EventFP, `{"account_id":"a9","type":"new_order"}`)
	e.ev.waitFor(t, "event of new account", func(x emitted) bool {
		d, ok := x.data.(core.EventDTO)
		return ok && d.AccountID == "a9"
	})
}

func TestEventRateLimitAndTruncation(t *testing.T) {
	e := newEnv(t)
	n := e.addNode("Нода")
	n.setAccounts("a1")
	e.waitOnline(n)
	for i := 0; i < 400; i++ {
		n.send(nodeapi.EventFP, `{"account_id":"a1","type":"chats_changed"}`)
	}
	time.Sleep(400 * time.Millisecond)
	got := e.ev.count(func(x emitted) bool { return x.name == "fp:event" })
	if got < 50 || got > 160 {
		t.Fatalf("проброшено %d событий из 400, ожидалось порядка burst (100)", got)
	}
	// Длинные поля plugin:ui обрезаются.
	time.Sleep(300 * time.Millisecond)
	n.send(nodeapi.EventPluginUI, `{"plugin_id":"p","kind":"notify","text":"`+strings.Repeat("ж", 50000)+`"}`)
	ev := e.ev.waitFor(t, "long plugin:ui", func(x emitted) bool { return x.name == "plugin:ui" })
	if l := len([]rune(ev.data.(PluginUIEvent).Text)); l > 2001 {
		t.Fatalf("text не обрезан: %d", l)
	}
}

func TestLockRacesWithServerOps(t *testing.T) {
	for i := 0; i < 20; i++ {
		e := newEnv(t)
		sec, err := e.p.AddServer("S", "127.0.0.1:1")
		if err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		wg.Add(3)
		go func() { defer wg.Done(); _, _ = e.p.UpdateServer(sec.Server.ID, "S2", "127.0.0.1:1") }()
		go func() { defer wg.Done(); _, _ = e.p.UpdateServer(sec.Server.ID, "S3", "127.0.0.1:2") }()
		go func() { defer wg.Done(); _ = e.p.DeleteServer(sec.Server.ID) }()
		e.p.Lock()
		wg.Wait()
		// После Lock+всех операций активных коннекторов нет, события не идут.
		n := len(e.ev.snapshot())
		time.Sleep(60 * time.Millisecond)
		if len(e.ev.snapshot()) != n {
			t.Fatal("события после Lock")
		}
		if _, err := e.p.UpdateServer(sec.Server.ID, "x", "127.0.0.1:1"); err == nil {
			t.Fatal("UpdateServer после Lock должен вернуть ошибку")
		}
		if err := e.p.DeleteServer(sec.Server.ID); err == nil {
			t.Fatal("DeleteServer после Lock должен вернуть ошибку")
		}
	}
}

func TestDeletedServerLeavesNoRoutes(t *testing.T) {
	e := newEnv(t)
	n := e.addNode("Нода")
	n.setAccounts("a1")
	e.waitOnline(n)
	if _, err := e.p.GetChats(bg, "a1"); err == nil || err.Error() == "Аккаунт не найден" {
		// у фейка нет обработчика chats.list — ошибка приложения, но не «не найден»
		t.Fatalf("ожидалась ошибка ноды: %v", err)
	}
	if err := e.p.DeleteServer(n.id); err != nil {
		t.Fatal(err)
	}
	s := e.p.current()
	s.rmu.Lock()
	defer s.rmu.Unlock()
	if len(s.routes) != 0 {
		t.Fatalf("остались маршруты: %v", s.routes)
	}
}

func TestOfflineAccountsVisibleAfterUnlock(t *testing.T) {
	e := newEnv(t)
	n := e.addNode("Нода")
	n.setAccounts("a1", "a2")
	e.waitOnline(n)
	// Ждём, пока список сохранится в записи сервера.
	deadline := time.Now().Add(3 * time.Second)
	for {
		s := e.p.current()
		s.smu.Lock()
		got := len(s.records[0].Accounts)
		s.smu.Unlock()
		if got == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("список аккаунтов не сохранён")
		}
		time.Sleep(10 * time.Millisecond)
	}
	n.kill()
	e.p.Lock()
	if err := e.p.Unlock(testPassword); err != nil {
		t.Fatal(err)
	}
	accs, err := e.p.ListAccounts(bg)
	if err != nil || len(accs) != 2 {
		t.Fatalf("аккаунты офлайн-сервера: %+v %v", accs, err)
	}
	e.ev.waitFor(t, "offline status after unlock", func(x emitted) bool {
		st, ok := x.data.(core.AccountStatus)
		return ok && st.AccountID == "a2" && st.State == "offline"
	})
	if _, err := e.p.GetChats(bg, "a1"); err == nil || err.Error() == "Аккаунт не найден" {
		t.Fatalf("ожидалось «недоступен»: %v", err)
	}
}

func TestOversizedSSELineDropsConnectionOnly(t *testing.T) {
	e := newEnv(t)
	n := e.addNode("Нода")
	e.waitOnline(n)
	n.events <- []byte("data: " + strings.Repeat("x", maxSSELine+10) + "\n\n")
	e.ev.waitFor(t, "offline after oversized line", isServerStatus(n.id, StateOffline))
	// Панель жива и переподключается.
	from := len(e.ev.snapshot())
	e.ev.waitAfter(t, from, "online again", isServerStatus(n.id, StateOnline))
}

func TestHugeCallResponseRejected(t *testing.T) {
	e := newEnv(t)
	n := e.addNode("Нода")
	n.setAccounts("a1")
	e.waitOnline(n)
	n.handle(nodeapi.MChatsImage, func(json.RawMessage) (any, string) { return strings.Repeat("a", maxResponseSize+1024), "" })
	_, err := e.p.GetChatImage(bg, "a1", "http://x")
	if err == nil || !strings.Contains(err.Error(), "слишком большой") {
		t.Fatalf("ожидалась ошибка размера, получено %v", err)
	}
	n.handle(nodeapi.MChatsImage, func(json.RawMessage) (any, string) { return "data:ok", "" })
	if s, err := e.p.GetChatImage(bg, "a1", "http://x"); err != nil || s != "data:ok" {
		t.Fatalf("после большого ответа панель должна работать: %q %v", s, err)
	}
}

func TestInfoValidation(t *testing.T) {
	e := newEnv(t)
	n := e.addNode("Нода")
	n.mu.Lock()
	n.infoID = "00000000-0000-4000-8000-000000000000"
	n.mu.Unlock()
	e.ev.waitFor(t, "offline", isServerStatus(n.id, StateOffline))
	if s := mustServer(t, e.p, n.id); !strings.Contains(s.Error, "другой нодой") {
		t.Fatalf("error: %q", s.Error)
	}
	n.mu.Lock()
	n.infoID, n.protocol = "", 99
	n.mu.Unlock()
	time.Sleep(300 * time.Millisecond)
	if s := mustServer(t, e.p, n.id); !strings.Contains(s.Error, "протокола") {
		t.Fatalf("error: %q", s.Error)
	}
}

func TestPluginsTabsLogsAndErrors(t *testing.T) {
	e := newEnv(t)
	n1 := e.addNode("A")
	n2 := e.addNode("B")
	e.waitOnline(n1)
	e.waitOnline(n2)
	n1.handle(nodeapi.MPluginsTabs, func(json.RawMessage) (any, string) {
		return []plugins.TabInfo{{PluginID: "p", ID: "t", Title: "Вкладка"}}, ""
	})
	n2.handle(nodeapi.MPluginsTabs, func(json.RawMessage) (any, string) { return []plugins.TabInfo{}, "" })
	tabs, err := e.p.PluginTabs(bg)
	if err != nil || len(tabs) != 1 || tabs[0].ServerID != n1.id || tabs[0].Title != "Вкладка" {
		t.Fatalf("tabs: %+v %v", tabs, err)
	}
	n1.handle(nodeapi.MLogsRecent, func(json.RawMessage) (any, string) {
		return []core.LogDTO{{ID: 2, TS: 300, Message: "n1-new"}, {ID: 1, TS: 100, Message: "n1-old"}}, ""
	})
	n2.handle(nodeapi.MLogsRecent, func(json.RawMessage) (any, string) {
		return []core.LogDTO{{ID: 5, TS: 200, Message: "n2-mid"}}, ""
	})
	logs, err := e.p.RecentLogs(bg, 2)
	if err != nil || len(logs) != 2 || logs[0].Message != "n1-new" || logs[1].Message != "n2-mid" || logs[1].ServerName != "B" {
		t.Fatalf("logs: %+v %v", logs, err)
	}
	if _, err := e.p.ListPlugins(bg, "missing"); err == nil {
		t.Fatal("ожидалась ошибка неизвестного сервера")
	}
	n1.handle(nodeapi.MPluginsSetSettings, func(p json.RawMessage) (any, string) {
		var sp nodeapi.PluginSettingsParams
		_ = json.Unmarshal(p, &sp)
		if sp.ID != "p" || sp.Values["k"] != "v" {
			return nil, "bad params"
		}
		return nil, ""
	})
	if err := e.p.SetPluginSettings(bg, n1.id, "p", map[string]any{"k": "v"}); err != nil {
		t.Fatal(err)
	}
}

func TestMigrateAccounts(t *testing.T) {
	e := newEnv(t)
	n := e.addNode("Нода")
	e.waitOnline(n)
	s := e.p.current()
	okAcc, err := s.accs.Add(accounts.Account{Name: "Хороший", GoldenKey: "goldenkeyok1234567890", UserAgent: "ua", Enabled: true,
		Proxy: accounts.Proxy{Enabled: true, Type: "http", Host: "proxy.example.com", Port: 3128, Username: "puser", Password: "ppass-secret"}})
	if err != nil {
		t.Fatal(err)
	}
	badAcc, err := s.accs.Add(accounts.Account{Name: "Плохой", GoldenKey: "goldenkeybad1234567890", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	legacy, err := e.p.LegacyAccounts()
	if err != nil || len(legacy) != 2 {
		t.Fatalf("legacy: %+v %v", legacy, err)
	}
	n.handle(nodeapi.MAccountsImport, func(p json.RawMessage) (any, string) {
		var in core.AccountInput
		_ = json.Unmarshal(p, &in)
		if in.GoldenKey == "goldenkeybad1234567890" {
			return nil, "Ключ goldenkeybad1234567890 недействителен"
		}
		return accounts.Public{ID: "remote-1", Name: in.Name, Enabled: in.Enabled}, ""
	})
	res, err := e.p.MigrateAccounts(bg, n.id, []string{okAcc.ID, badAcc.ID, okAcc.ID, "ghost"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Moved != 1 || len(res.Errors) != 2 {
		t.Fatalf("result: %+v", res)
	}
	for _, m := range res.Errors {
		for _, secret := range []string{"goldenkeybad", "goldenkeyok", "ppass-secret", "puser"} {
			if strings.Contains(m, secret) {
				t.Fatalf("секрет в тексте ошибки: %q", m)
			}
		}
	}
	// Секреты ушли на ноду.
	calls := n.callsOf(nodeapi.MAccountsImport)
	var sent core.AccountInput
	_ = json.Unmarshal(calls[0].Params, &sent)
	if sent.GoldenKey != "goldenkeyok1234567890" || sent.ProxyUsername != "puser" || sent.ProxyPassword != "ppass-secret" ||
		sent.ProxyHost != "proxy.example.com" || sent.ProxyPort != 3128 || !sent.Enabled || sent.UserAgent != "ua" || sent.Name != "Хороший" || sent.ID != okAcc.ID {
		t.Fatalf("на ноду ушло: %+v", sent)
	}
	// Локально остался только неперенесённый.
	left, _ := e.p.LegacyAccounts()
	if len(left) != 1 || left[0].ID != badAcc.ID {
		t.Fatalf("локально осталось: %+v", left)
	}
	if _, err := e.p.MigrateAccounts(bg, "missing", []string{badAcc.ID}); err == nil {
		t.Fatal("ожидалась ошибка неизвестного сервера")
	}
}

func TestMigrateIsIdempotentAfterLostReply(t *testing.T) {
	e := newEnv(t)
	n := e.addNode("Нода")
	e.waitOnline(n)
	s := e.p.current()
	acc, err := s.accs.Add(accounts.Account{Name: "Один", GoldenKey: "goldenkeyone1234567890", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	var remote = map[string]accounts.Public{}
	var rmu sync.Mutex
	n.handle(nodeapi.MAccountsImport, func(p json.RawMessage) (any, string) {
		var in core.AccountInput
		_ = json.Unmarshal(p, &in)
		rmu.Lock()
		defer rmu.Unlock()
		if pub, ok := remote[in.ID]; ok {
			return pub, ""
		}
		pub := accounts.Public{ID: in.ID, Name: in.Name, Enabled: in.Enabled}
		remote[in.ID] = pub
		return pub, ""
	})
	n.mu.Lock()
	n.loseOnce = nodeapi.MAccountsImport
	n.mu.Unlock()
	res, err := e.p.MigrateAccounts(bg, n.id, []string{acc.ID})
	if err != nil || res.Moved != 0 || len(res.Errors) != 1 {
		t.Fatalf("первый перенос: %+v %v", res, err)
	}
	if left, _ := e.p.LegacyAccounts(); len(left) != 1 {
		t.Fatal("при потерянном ответе аккаунт должен остаться локально")
	}
	res, err = e.p.MigrateAccounts(bg, n.id, []string{acc.ID})
	if err != nil || res.Moved != 1 || len(res.Errors) != 0 {
		t.Fatalf("повтор: %+v %v", res, err)
	}
	rmu.Lock()
	defer rmu.Unlock()
	if len(remote) != 1 {
		t.Fatalf("на ноде %d аккаунтов, ожидался 1", len(remote))
	}
	if left, _ := e.p.LegacyAccounts(); len(left) != 0 {
		t.Fatal("после успеха локальный аккаунт должен быть удалён")
	}
}

func importHandler(remote map[string]accounts.Public, mu *sync.Mutex) handler {
	return func(p json.RawMessage) (any, string) {
		var in core.AccountInput
		_ = json.Unmarshal(p, &in)
		mu.Lock()
		defer mu.Unlock()
		if pub, ok := remote[in.ID]; ok {
			return pub, ""
		}
		pub := accounts.Public{ID: in.ID, Name: in.Name, Enabled: in.Enabled}
		remote[in.ID] = pub
		return pub, ""
	}
}

func TestMigrateOtherServerRefusedWhilePending(t *testing.T) {
	e := newEnv(t)
	a := e.addNode("Альфа")
	b := e.addNode("Бета")
	e.waitOnline(a)
	e.waitOnline(b)
	acc, err := e.p.current().accs.Add(accounts.Account{Name: "Акк", GoldenKey: "goldenkeyone1234567890", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	ra, rb := map[string]accounts.Public{}, map[string]accounts.Public{}
	a.handle(nodeapi.MAccountsImport, importHandler(ra, &mu))
	b.handle(nodeapi.MAccountsImport, importHandler(rb, &mu))
	a.mu.Lock()
	a.loseOnce = nodeapi.MAccountsImport
	a.mu.Unlock()
	if res, _ := e.p.MigrateAccounts(bg, a.id, []string{acc.ID}); res.Moved != 0 || len(res.Errors) != 1 {
		t.Fatalf("первый перенос: %+v", res)
	}
	a.kill()
	res, err := e.p.MigrateAccounts(bg, b.id, []string{acc.ID})
	want := "Перенос «Акк» уже начат на сервер «Альфа»: дождитесь, пока он будет в сети, и повторите перенос на него"
	if err != nil || res.Moved != 0 || len(res.Errors) != 1 || res.Errors[0] != want {
		t.Fatalf("перенос на другой сервер: %+v %v", res, err)
	}
	if len(b.callsOf(nodeapi.MAccountsImport)) != 0 {
		t.Fatal("на второй сервер ничего не должно уходить")
	}
	a.revive()
	e.ev.waitAfter(t, 0, "alpha online", isServerStatus(a.id, StateOnline))
	var res2 MigrateResult
	for i := 0; i < 100; i++ { // сервер мог ещё не переподключиться
		res2, _ = e.p.MigrateAccounts(bg, a.id, []string{acc.ID})
		if res2.Moved == 1 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	if res2.Moved != 1 || len(ra) != 1 || len(rb) != 0 {
		t.Fatalf("повтор на тот же сервер: %+v a=%d b=%d", res2, len(ra), len(rb))
	}
	if left, _ := e.p.LegacyAccounts(); len(left) != 0 {
		t.Fatal("локальная копия должна быть удалена")
	}
	if pend, _ := e.p.current().pendingMigrations(); len(pend) != 0 {
		t.Fatalf("отметка не снята: %v", pend)
	}
}

func TestMigrateWithDeletedPendingServer(t *testing.T) {
	e := newEnv(t)
	a := e.addNode("Альфа")
	b := e.addNode("Бета")
	b.setAccounts("acc-x")
	e.waitOnline(a)
	e.waitOnline(b)
	s := e.p.current()
	acc, _ := s.accs.Add(accounts.Account{Name: "Акк", GoldenKey: "goldenkeyone1234567890"})
	b.setAccounts(acc.ID) // аккаунт уже есть на онлайн-сервере
	s.mmu.Lock()
	_ = s.setPending(acc.ID, a.id)
	s.mmu.Unlock()
	if err := e.p.DeleteServer(a.id); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	b.handle(nodeapi.MAccountsImport, importHandler(map[string]accounts.Public{}, &mu))
	res, err := e.p.MigrateAccounts(bg, b.id, []string{acc.ID})
	if err != nil || res.Moved != 1 || len(res.Errors) != 0 {
		t.Fatalf("result: %+v %v", res, err)
	}
	// локальная копия удаляется только после import на выбранный сервер (он идемпотентен по ID),
	// а не по ответу ноды, что аккаунт у неё уже есть
	if len(b.callsOf(nodeapi.MAccountsImport)) != 1 {
		t.Fatal("ожидался ровно один import на выбранный сервер")
	}
	if left, _ := e.p.LegacyAccounts(); len(left) != 0 {
		t.Fatal("локальная копия должна быть удалена")
	}
}

// Отметка переноса указывает на удалённый сервер, а аккаунт с тем же ID заявляет другая нода (не та,
// на которую переносят): локальная копия по такому ответу не удаляется, и вторая копия не создаётся.
func TestMigrateDeletedPendingServerFoundElsewhere(t *testing.T) {
	e := newEnv(t)
	a := e.addNode("Альфа")
	b := e.addNode("Бета")
	c := e.addNode("Гамма")
	e.waitOnline(a)
	e.waitOnline(b)
	e.waitOnline(c)
	s := e.p.current()
	acc, _ := s.accs.Add(accounts.Account{Name: "Акк", GoldenKey: "goldenkeyone1234567890"})
	c.setAccounts(acc.ID)
	s.mmu.Lock()
	_ = s.setPending(acc.ID, a.id)
	s.mmu.Unlock()
	if err := e.p.DeleteServer(a.id); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	b.handle(nodeapi.MAccountsImport, importHandler(map[string]accounts.Public{}, &mu))
	res, err := e.p.MigrateAccounts(bg, b.id, []string{acc.ID})
	if err != nil || res.Moved != 0 || len(res.Errors) != 1 || !strings.Contains(res.Errors[0], "Гамма") {
		t.Fatalf("result: %+v %v", res, err)
	}
	if len(b.callsOf(nodeapi.MAccountsImport)) != 0 {
		t.Fatal("import не должен вызываться: аккаунт заявлен другим сервером")
	}
	if left, _ := e.p.LegacyAccounts(); len(left) != 1 {
		t.Fatal("локальная копия не должна удаляться по ответу другой ноды")
	}
}

func TestStatusesNotLostOnBurst(t *testing.T) {
	e := newEnv(t)
	n := e.addNode("Нода")
	n.setAccounts("a1")
	e.waitOnline(n)
	from := len(e.ev.snapshot())
	for i := 0; i < 400; i++ {
		n.send(nodeapi.EventAccountStatus, `{"account_id":"a1","state":"error","error":"x"}`)
	}
	// После всплеска приходит актуальный статус из accounts.statuses (Username "u-a1").
	e.ev.waitAfter(t, from, "resync status", func(x emitted) bool {
		st, ok := x.data.(core.AccountStatus)
		return ok && x.name == "fp:account_status" && st.Username == "u-a1"
	})
}

func TestStaleConnectorDoesNotWipeRoutes(t *testing.T) {
	e := newEnv(t)
	n := e.addNode("Нода")
	n.setAccounts("a1")
	e.waitOnline(n)
	s := e.p.current()
	old := s.conn(n.id)
	for i := 0; i < 300; i++ { // дождаться сохранения списка в записи сервера
		s.smu.Lock()
		ok := len(s.records[0].Accounts) == 1
		s.smu.Unlock()
		if ok {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := e.p.UpdateServer(n.id, "Нода", "localhost:"+addressPort(n.addr)); err != nil {
		t.Fatal(err)
	}
	if s.conn(n.id) == old {
		t.Fatal("коннектор должен быть заменён")
	}
	old.setAccounts(nil) // поздний вызов старого коннектора
	if s.routeOf("a1") == nil {
		t.Fatal("старый коннектор стёр маршруты нового")
	}
}

func TestInstallPluginDirHiddenFilesAndNames(t *testing.T) {
	d := t.TempDir()
	writeFile(t, filepath.Join(d, "manifest.json"), "{}")
	writeFile(t, filepath.Join(d, ".env"), "SECRET=1")
	writeFile(t, filepath.Join(d, "sub", ".hidden"), "x")
	files, err := readPluginDir(d)
	if err != nil || len(files) != 1 {
		t.Fatalf("скрытые файлы должны пропускаться: %v %v", keys(files), err)
	}
	d2 := t.TempDir()
	writeFile(t, filepath.Join(d2, "manifest.json"), "{}")
	writeFile(t, filepath.Join(d2, "мой файл.js"), "x")
	if _, err := readPluginDir(d2); err == nil || !strings.Contains(err.Error(), "мой файл.js") {
		t.Fatalf("ожидалась ошибка с именем файла: %v", err)
	}
	d3 := t.TempDir()
	writeFile(t, filepath.Join(d3, "manifest.json"), "{}")
	writeFile(t, filepath.Join(d3, "a", "b", "c", "d", "e", "f", "g", "h", "i.js"), "x") // 9 уровней
	if _, err := readPluginDir(d3); err == nil || !strings.Contains(err.Error(), "вложенность") {
		t.Fatalf("глубина: %v", err)
	}
	d4 := t.TempDir()
	writeFile(t, filepath.Join(d4, "manifest.json"), "{}")
	writeFile(t, filepath.Join(d4, strings.Repeat("a", 100), strings.Repeat("b", 100), "c.js"), "x") // > 200 байт
	if _, err := readPluginDir(d4); err == nil || !strings.Contains(err.Error(), "200") {
		t.Fatalf("длина пути: %v", err)
	}
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestInstallPluginDir(t *testing.T) {
	e := newEnv(t)
	n := e.addNode("Нода")
	e.waitOnline(n)
	var gotFiles map[string][]byte
	n.handle(nodeapi.MPluginsInstall, func(p json.RawMessage) (any, string) {
		var ip nodeapi.PluginInstallParams
		_ = json.Unmarshal(p, &ip)
		gotFiles = ip.Files
		return plugins.PluginInfo{ID: "demo", Name: "Demo"}, ""
	})
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "manifest.json"), `{"id":"demo"}`)
	writeFile(t, filepath.Join(dir, "main.js"), "1")
	writeFile(t, filepath.Join(dir, "lib", "util.js"), "2")
	writeFile(t, filepath.Join(dir, ".git", "config"), "secret")
	writeFile(t, filepath.Join(dir, "lib", ".cache", "x"), "skip")
	info, err := e.p.InstallPluginDir(bg, n.id, dir)
	if err != nil || info.ID != "demo" {
		t.Fatalf("install: %+v %v", info, err)
	}
	if len(gotFiles) != 3 || string(gotFiles["lib/util.js"]) != "2" || gotFiles["manifest.json"] == nil {
		t.Fatalf("файлы: %v", keys(gotFiles))
	}

	// Нет manifest.json.
	d2 := t.TempDir()
	writeFile(t, filepath.Join(d2, "main.js"), "1")
	if _, err := e.p.InstallPluginDir(bg, n.id, d2); err == nil || !strings.Contains(err.Error(), "manifest.json") {
		t.Fatalf("manifest: %v", err)
	}
	// Файл вместо папки / несуществующая папка.
	if _, err := e.p.InstallPluginDir(bg, n.id, filepath.Join(dir, "main.js")); err == nil {
		t.Fatal("файл вместо папки")
	}
	if _, err := e.p.InstallPluginDir(bg, n.id, filepath.Join(dir, "nope")); err == nil {
		t.Fatal("нет папки")
	}
	// Неизвестный сервер.
	if _, err := e.p.InstallPluginDir(bg, "missing", dir); err == nil {
		t.Fatal("неизвестный сервер")
	}
}

func keys(m map[string][]byte) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

func TestInstallPluginDirLimits(t *testing.T) {
	d := t.TempDir()
	writeFile(t, filepath.Join(d, "manifest.json"), "{}")
	for i := 0; i < nodeapi.MaxPluginFiles; i++ { // вместе с manifest.json — на один больше предела
		writeFile(t, filepath.Join(d, fmt.Sprintf("f%03d.txt", i)), "x")
	}
	if _, err := readPluginDir(d); err == nil || !strings.Contains(err.Error(), "файлов") {
		t.Fatalf("лимит числа файлов: %v", err)
	}

	d2 := t.TempDir()
	writeFile(t, filepath.Join(d2, "manifest.json"), "{}")
	big := make([]byte, nodeapi.MaxPluginBytes)
	if err := os.WriteFile(filepath.Join(d2, "big.bin"), big, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readPluginDir(d2); err == nil || !strings.Contains(err.Error(), "МБ") {
		t.Fatalf("лимит размера: %v", err)
	}

	// Ровно на пределе — допустимо.
	d3 := t.TempDir()
	writeFile(t, filepath.Join(d3, "manifest.json"), "{}")
	if err := os.WriteFile(filepath.Join(d3, "big.bin"), big[:nodeapi.MaxPluginBytes-2], 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readPluginDir(d3); err != nil {
		t.Fatalf("на пределе: %v", err)
	}
}

func TestInstallPluginDirSymlink(t *testing.T) {
	d := t.TempDir()
	writeFile(t, filepath.Join(d, "manifest.json"), "{}")
	outside := t.TempDir()
	writeFile(t, filepath.Join(outside, "secret.txt"), "top secret")
	if err := os.Symlink(filepath.Join(outside, "secret.txt"), filepath.Join(d, "link.txt")); err != nil {
		t.Skipf("не удалось создать симлинк (нет прав?): %v", err)
	}
	if _, err := readPluginDir(d); err == nil || !strings.Contains(err.Error(), "символическая ссылка") {
		t.Fatalf("симлинк должен быть ошибкой: %v", err)
	}
	// Симлинк на каталог.
	d2 := t.TempDir()
	writeFile(t, filepath.Join(d2, "manifest.json"), "{}")
	if err := os.Symlink(outside, filepath.Join(d2, "dir")); err != nil {
		t.Skipf("симлинк на каталог: %v", err)
	}
	if _, err := readPluginDir(d2); err == nil {
		t.Fatal("симлинк на каталог должен быть ошибкой")
	}
	// Сама папка — симлинк.
	link := filepath.Join(t.TempDir(), "root")
	if err := os.Symlink(d, link); err != nil {
		t.Skipf("симлинк корня: %v", err)
	}
	if _, err := readPluginDir(link); err == nil {
		t.Fatal("корень-симлинк должен быть ошибкой")
	}
}

func TestTemplatesAndPassword(t *testing.T) {
	e := newEnv(t)
	if _, err := e.p.AddTemplate("", "x"); err == nil {
		t.Fatal("пустое название")
	}
	if _, err := e.p.AddTemplate("t", strings.Repeat("я", 2001)); err == nil {
		t.Fatal("длинный текст")
	}
	tpl, err := e.p.AddTemplate(" Привет ", " Текст ")
	if err != nil || tpl.Title != "Привет" || tpl.Text != "Текст" {
		t.Fatalf("add: %+v %v", tpl, err)
	}
	if err := e.p.UpdateTemplate(tpl.ID, "Новое", "Другой"); err != nil {
		t.Fatal(err)
	}
	l, _ := e.p.ListTemplates()
	if len(l) != 1 || l[0].Title != "Новое" {
		t.Fatalf("list: %+v", l)
	}
	if err := e.p.DeleteTemplate(tpl.ID); err != nil {
		t.Fatal(err)
	}

	// Блокировка после 5 неверных попыток смены пароля.
	for i := 1; i < maxPasswordFails; i++ {
		err := e.p.ChangePassword("wrong password", "another password")
		if err == nil || !strings.Contains(err.Error(), "Осталось попыток") {
			t.Fatalf("попытка %d: %v", i, err)
		}
	}
	if err := e.p.ChangePassword("wrong password", "another password"); err != core.ErrPasswordLockout {
		t.Fatalf("ожидалась блокировка: %v", err)
	}
	if e.p.IsUnlocked() {
		t.Fatal("после блокировки сессия должна быть закрыта")
	}
	if err := e.p.Unlock("wrong password"); err == nil {
		t.Fatal("неверный пароль")
	}
	if err := e.p.Unlock(testPassword); err != nil {
		t.Fatal(err)
	}
	if err := e.p.ChangePassword(testPassword, "brand new password"); err != nil {
		t.Fatal(err)
	}
	e.p.Lock()
	if err := e.p.Unlock("brand new password"); err != nil {
		t.Fatal(err)
	}
}

func TestComposeNodeImage(t *testing.T) {
	old := NodeImage
	t.Cleanup(func() { NodeImage = old })

	if imageFromRegistry(NodeImage) {
		t.Fatalf("образ по умолчанию %q должен быть локальным", NodeImage)
	}
	NodeImage = "ghcr.io/corpse999/funpay-manager-node:1.2.3"
	c := composeText()
	if !strings.Contains(c, "    image: ghcr.io/corpse999/funpay-manager-node:1.2.3\n") || strings.Contains(c, "{{IMAGE}}") {
		t.Fatalf("compose:\n%s", c)
	}
	sec := secretFor(ServerInfo{Address: "192.0.2.1:7443"}, serverRecord{Address: "192.0.2.1:7443"})
	if sec.Image != NodeImage || !sec.ImageFromRegistry {
		t.Fatalf("secret: image=%q registry=%v", sec.Image, sec.ImageFromRegistry)
	}
}

func TestClearLogs(t *testing.T) {
	e := newEnv(t)
	n1 := e.addNode("A")
	n2 := e.addNode("B")
	e.waitOnline(n1)
	e.waitOnline(n2)
	var cleared atomic.Int32
	n1.handle(nodeapi.MLogsClear, func(json.RawMessage) (any, string) { cleared.Add(1); return nil, "" })

	if err := e.p.ClearLogs(bg, n1.id); err != nil || cleared.Load() != 1 {
		t.Fatalf("один сервер: cleared=%d err=%v", cleared.Load(), err)
	}
	// B — старая нода без метода: A очищается, ошибка называет B и просит обновить ноду.
	err := e.p.ClearLogs(bg, "")
	if cleared.Load() != 2 {
		t.Fatalf("A не очищен: %d", cleared.Load())
	}
	if err == nil || !strings.Contains(err.Error(), "«B» не поддерживает очистку журнала") || strings.Contains(err.Error(), "«A»") {
		t.Fatalf("ошибка: %v", err)
	}
	n2.handle(nodeapi.MLogsClear, func(json.RawMessage) (any, string) { return nil, "диск заполнен" })
	if err := e.p.ClearLogs(bg, n2.id); err == nil || err.Error() != "Сервер «B»: диск заполнен" {
		t.Fatalf("ошибка ноды: %v", err)
	}
}

// Один и тот же ID аккаунта заявили два сервера: панель не выбирает ни один (порядок подключения
// ничего не доказывает), блокирует действия и не принимает события этого аккаунта ни от кого.
func TestAccountIDCollisionBlocksRoutingAndEvents(t *testing.T) {
	e := newEnv(t)
	n1 := e.addNode("Первый")
	n2 := e.addNode("Второй")
	n1.setAccounts("dup", "own1")
	n2.setAccounts("dup")
	e.waitOnline(n1)
	e.waitOnline(n2)
	_, _ = e.p.ListAccounts(bg) // оба списка прочитаны

	if _, err := e.p.GetChats(bg, "dup"); err == nil || !strings.Contains(err.Error(), "несколькими серверами") {
		t.Fatalf("ожидалась блокировка коллизии: %v", err)
	}
	if len(n1.callsOf(nodeapi.MChatsList))+len(n2.callsOf(nodeapi.MChatsList)) != 0 {
		t.Fatal("вызов по спорному аккаунту ушёл на сервер")
	}
	if _, err := e.p.UpdateAccount(bg, AccountInput{ID: "dup", Name: "x", GoldenKey: "SECRET", ServerID: n1.id}); err == nil {
		t.Fatal("обновление спорного аккаунта должно блокироваться")
	}
	if len(n1.callsOf(nodeapi.MAccountsUpdate))+len(n2.callsOf(nodeapi.MAccountsUpdate)) != 0 {
		t.Fatal("введённые данные ушли на сервер")
	}

	from := len(e.ev.snapshot())
	n2.send(nodeapi.EventFP, `{"account_id":"dup","type":"new_order"}`)
	n1.send(nodeapi.EventFP, `{"account_id":"dup","type":"new_order"}`)
	n2.send(nodeapi.EventFP, `{"account_id":"own1","type":"new_order"}`) // чужой аккаунт: n2 его не заявлял
	n1.send(nodeapi.EventFP, `{"account_id":"own1","type":"marker"}`)
	e.ev.waitAfter(t, from, "marker", func(x emitted) bool {
		d, ok := x.data.(core.EventDTO)
		return ok && d.Type == "marker"
	})
	if got := e.ev.count(func(x emitted) bool {
		d, ok := x.data.(core.EventDTO)
		return ok && x.name == "fp:event" && d.Type == "new_order"
	}); got != 0 {
		t.Fatalf("приняты события спорного или чужого аккаунта: %d", got)
	}

	// дубликат удалён со второго сервера — аккаунт снова работает через первый
	n2.setAccounts()
	n1.handle(nodeapi.MChatsList, func(p json.RawMessage) (any, string) { return []core.ChatDTO{}, "" })
	if _, err := e.p.ListAccounts(bg); err != nil {
		t.Fatal(err)
	}
	if _, err := e.p.GetChats(bg, "dup"); err != nil {
		t.Fatalf("после устранения коллизии: %v", err)
	}
}

// Введённые для аккаунта данные не уходят на другой сервер, чем тот, для которого открыта форма.
func TestUpdateAccountServerMismatchRejected(t *testing.T) {
	e := newEnv(t)
	n1 := e.addNode("Первый")
	n2 := e.addNode("Второй")
	n1.setAccounts("a1")
	e.waitOnline(n1)
	e.waitOnline(n2)
	_, _ = e.p.ListAccounts(bg)
	if _, err := e.p.UpdateAccount(bg, AccountInput{ID: "a1", Name: "x", GoldenKey: "SECRET", ServerID: n2.id}); err == nil {
		t.Fatal("ожидался отказ при несовпадении сервера")
	}
	if _, err := e.p.UpdateAccount(bg, AccountInput{ID: "a1", Name: "x", GoldenKey: "SECRET"}); err == nil {
		t.Fatal("ожидался отказ без сервера")
	}
	if len(n1.callsOf(nodeapi.MAccountsUpdate)) != 0 {
		t.Fatal("данные отправлены")
	}
}
