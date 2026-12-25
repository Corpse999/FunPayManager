package core

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"testing/fstest"
)

func seedFS(ids ...string) fstest.MapFS {
	m := fstest.MapFS{}
	for _, id := range ids {
		m[id+"/manifest.json"] = &fstest.MapFile{Data: []byte(`{"id":"` + id + `","name":"новый","version":"2","permissions":["events"]}`)}
		m[id+"/main.js"] = &fstest.MapFile{Data: []byte(`fpm.on("message", function(){})`)}
	}
	return m
}

func pluginIDs(t *testing.T, c *Core) []string {
	t.Helper()
	list, err := c.ListPlugins()
	if err != nil {
		t.Fatal(err)
	}
	ids := []string{}
	for _, p := range list {
		if p.Enabled || p.Error != "" {
			t.Fatalf("плагин включён или с ошибкой: %+v", p)
		}
		ids = append(ids, p.ID)
	}
	slices.Sort(ids)
	return ids
}

func reopen(t *testing.T, c *Core) {
	t.Helper()
	c.Lock()
	if err := c.Unlock(testPwd); err != nil {
		t.Fatal(err)
	}
}

// Нода обновлена поверх данных прежней версии: новый встроенный плагин появляется, а удалённый автоответчик не возвращается.
func TestSeedNewPluginOnOldNode(t *testing.T) {
	c, _ := newCore(t, nil, nil)
	if err := c.CreateVault(testPwd); err != nil {
		t.Fatal(err)
	}
	s, _ := c.need()
	if err := s.st.KVSet("sys:core", "seeded", "1"); err != nil { // так помечала прежняя версия
		t.Fatal(err)
	}
	// данные плагина с тем же id, папку которого когда-то удалили вручную: новому коду они не достаются
	for _, kv := range [][2]string{{"telegram-notify", "chat"}, {"sys:settings", "telegram-notify"}, {"sys:enabled", "telegram-notify"}} {
		if err := s.st.KVSet(kv[0], kv[1], `{"token":"старый"}`); err != nil {
			t.Fatal(err)
		}
	}
	c.cfg.SeedPlugins = seedFS("autoresponder", "telegram-notify")
	reopen(t, c)
	if got := pluginIDs(t, c); !slices.Equal(got, []string{"telegram-notify"}) {
		t.Fatalf("плагины %v", got)
	}
	s, _ = c.need()
	for _, kv := range [][2]string{{"telegram-notify", "chat"}, {"sys:settings", "telegram-notify"}, {"sys:enabled", "telegram-notify"}} {
		if _, ok, _ := s.st.KVGet(kv[0], kv[1]); ok {
			t.Errorf("остались прежние данные %v", kv)
		}
	}
	// удалённый пользователем не возвращается
	if err := c.DeletePlugin("telegram-notify"); err != nil {
		t.Fatal(err)
	}
	reopen(t, c)
	if got := pluginIDs(t, c); len(got) != 0 {
		t.Fatalf("удалённый плагин вернулся: %v", got)
	}
	if left, _ := filepath.Glob(filepath.Join(c.cfg.Dir, ".plugin-seed*")); len(left) != 0 {
		t.Fatalf("остались временные папки: %v", left)
	}
}

// Плагин пользователя с тем же id не меняется.
func TestSeedKeepsUserPlugin(t *testing.T) {
	c, _ := newCore(t, nil, nil)
	if err := c.CreateVault(testPwd); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(c.PluginsDir(), "telegram-notify")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	own := []byte(`{"id":"telegram-notify","name":"мой","version":"1","permissions":[]}`)
	for name, b := range map[string][]byte{"manifest.json": own, "main.js": []byte("")} {
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	s, _ := c.need()
	if err := s.st.KVSet("telegram-notify", "k", "1"); err != nil {
		t.Fatal(err)
	}
	c.cfg.SeedPlugins = seedFS("telegram-notify", "autoresponder")
	reopen(t, c)
	if got := pluginIDs(t, c); !slices.Equal(got, []string{"autoresponder", "telegram-notify"}) {
		t.Fatalf("плагины %v", got)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "manifest.json")); string(b) != string(own) {
		t.Fatalf("плагин пользователя заменён: %s", b)
	}
	s, _ = c.need()
	if _, ok, _ := s.st.KVGet("telegram-notify", "k"); !ok {
		t.Fatal("данные плагина пользователя удалены")
	}
}

// Плагины узнают имена аккаунта и о том, что его выключили или удалили.
func TestPluginEventNames(t *testing.T) {
	site := newSite(t)
	c, rec := newCore(t, site, nil)
	if err := c.CreateVault(testPwd); err != nil {
		t.Fatal(err)
	}
	id := addAcc(t, c)
	last := func(state string) bool {
		evs := rec.pluginEvents("account_status")
		if len(evs) == 0 {
			return false
		}
		ev := evs[len(evs)-1]
		return ev.AccountID == id && ev.AccountName == "Тест" && ev.Data.(map[string]any)["state"] == state
	}
	waitFor(t, "online", func() bool { return last(StateOnline) })
	if evs := rec.pluginEvents("account_status"); evs[len(evs)-1].Username != "TestSeller" {
		t.Fatalf("%+v", evs[len(evs)-1])
	}
	if _, err := c.UpdateAccount(AccountInput{ID: id, Name: "Тест"}); err != nil {
		t.Fatal(err)
	}
	if !last(StateDisabled) {
		t.Fatalf("выключение: %+v", rec.pluginEvents("account_status"))
	}
	if _, err := c.UpdateAccount(AccountInput{ID: id, Name: "Тест", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "online", func() bool { return last(StateOnline) })
	if err := c.DeleteAccount(id); err != nil {
		t.Fatal(err)
	}
	if !last(StateDisabled) {
		t.Fatalf("удаление: %+v", rec.pluginEvents("account_status"))
	}
}
