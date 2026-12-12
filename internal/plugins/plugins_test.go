package plugins

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestManifestValidation(t *testing.T) {
	cases := []struct {
		name, folder, json string
		ok                 bool
	}{
		{"valid", "my-plug", `{"id":"my-plug","name":"N","version":"1","permissions":["events","storage"]}`, true},
		{"valid net", "p", `{"id":"p","name":"N","version":"1","permissions":["net"],"net_hosts":["api.example.com","*.example.org"]}`, true},
		{"id mismatch", "other", `{"id":"p","name":"N","version":"1"}`, false},
		{"bad id", "P_Q", `{"id":"P_Q","name":"N","version":"1"}`, false},
		{"no name", "p", `{"id":"p","version":"1"}`, false},
		{"no version", "p", `{"id":"p","name":"N"}`, false},
		{"unknown perm", "p", `{"id":"p","name":"N","version":"1","permissions":["root"]}`, false},
		{"net without hosts", "p", `{"id":"p","name":"N","version":"1","permissions":["net"]}`, false},
		{"bad host", "p", `{"id":"p","name":"N","version":"1","permissions":["net"],"net_hosts":["https://a.com/x"]}`, false},
		{"main traversal", "p", `{"id":"p","name":"N","version":"1","main":"../x.js"}`, false},
		{"main absolute", "p", `{"id":"p","name":"N","version":"1","main":"/etc/x.js"}`, false},
		{"main windows abs", "p", `{"id":"p","name":"N","version":"1","main":"C:/x.js"}`, false},
		{"main not js", "p", `{"id":"p","name":"N","version":"1","main":"a.exe"}`, false},
		{"bad setting type", "p", `{"id":"p","name":"N","version":"1","settings":[{"key":"a","label":"A","type":"weird"}]}`, false},
		{"select no options", "p", `{"id":"p","name":"N","version":"1","settings":[{"key":"a","label":"A","type":"select"}]}`, false},
		{"bad default", "p", `{"id":"p","name":"N","version":"1","settings":[{"key":"a","label":"A","type":"number","default":"x"}]}`, false},
		{"setting group", "p", `{"id":"p","name":"N","version":"1","settings":[{"key":"a","label":"A","type":"bool","group":"  Сорок символов ровно — это нормально!!!!  "}]}`, true},
		{"setting group too long", "p", `{"id":"p","name":"N","version":"1","settings":[{"key":"a","label":"A","type":"bool","group":"Эта группа на сорок один символ, перебор!"}]}`, false},
		{"broken json", "p", `{`, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			_ = os.MkdirAll(filepath.Join(dir, c.folder), 0o755)
			_ = os.WriteFile(filepath.Join(dir, c.folder, "manifest.json"), []byte(c.json), 0o644)
			m, err := loadManifest(dir, c.folder)
			if (err == nil) != c.ok {
				t.Fatalf("ok=%v err=%v", c.ok, err)
			}
			if c.ok && m.Main != "main.js" {
				t.Fatalf("main по умолчанию: %q", m.Main)
			}
		})
	}
}

func TestScanReportsErrors(t *testing.T) {
	e := newEnv(t, time.Second)
	e.write("good", manifestJSON("good"), `fpm.log.info("hi")`)
	_ = os.MkdirAll(filepath.Join(e.dir, "broken"), 0o755)
	_ = os.WriteFile(filepath.Join(e.dir, "broken", "manifest.json"), []byte("{"), 0o644)
	infos := e.mgr.Scan()
	if len(infos) != 2 {
		t.Fatalf("%+v", infos)
	}
	for _, i := range infos {
		if i.ID == "broken" && i.Error == "" {
			t.Fatal("ожидалась ошибка manifest")
		}
		if i.ID == "good" && (i.Error != "" || i.Enabled) {
			t.Fatalf("%+v", i)
		}
	}
	if err := e.mgr.Enable("broken"); err == nil {
		t.Fatal("нельзя включить плагин с битым manifest")
	}
}

func TestEnableDisablePersistsAndReload(t *testing.T) {
	e := newEnv(t, time.Second)
	e.write("p1", manifestJSON("p1"), `fpm.log.info("v1")`)
	e.mgr.Scan()
	_ = e.mgr.Enable("p1")
	e.waitLog("p1", "v1")
	if !e.mgr.List()[0].Running {
		t.Fatal("должен работать")
	}
	// Перезапуск менеджера: включённость сохранена в store.
	e.mgr.Close()
	m2, _ := NewManager(Options{Dir: e.dir, Store: e.st, HandlerTimeout: time.Second})
	defer m2.Close()
	if info := m2.Scan(); !info[0].Enabled || !info[0].Running {
		t.Fatalf("%+v", info)
	}
	// Reload подхватывает новый код.
	_ = os.WriteFile(filepath.Join(e.dir, "p1", "main.js"), []byte(`fpm.log.info("v2")`), 0o644)
	if err := m2.Reload("p1"); err != nil {
		t.Fatal(err)
	}
	e.waitLog("p1", "v2")
	_ = m2.Disable("p1")
	if info := m2.List(); info[0].Enabled || info[0].Running {
		t.Fatalf("%+v", info)
	}
	if len(m2.ReloadAll()) != 1 {
		t.Fatal("ReloadAll")
	}
}

func TestPermissionsGateAPI(t *testing.T) {
	js := `fpm.log.info(JSON.stringify({
	  on: typeof fpm.on, accounts: typeof fpm.accounts, chats: typeof fpm.chats, lots: typeof fpm.lots,
	  storage: typeof fpm.storage, ui: typeof fpm.ui, http: typeof fpm.http, fs: typeof fpm.fs,
	  log: typeof fpm.log, settings: typeof fpm.settings, plugin: fpm.plugin.id,
	  req: typeof require, proc: typeof process, fetch: typeof fetch, go: typeof Go
	}))`
	e := newEnv(t, time.Second)
	e.write("none", manifestJSON("none"), js)
	e.write("all", `{"id":"all","name":"a","version":"1","permissions":["events","actions","ui","storage","net","fs"],"net_hosts":["a.example.com"]}`, js)
	e.mgr.Scan()
	_ = e.mgr.Enable("none")
	_ = e.mgr.Enable("all")
	parse := func(id string) map[string]string {
		var out map[string]string
		for _, l := range e.logs(id) {
			if i := strings.Index(l, "{"); i >= 0 {
				_ = json.Unmarshal([]byte(l[i:]), &out)
			}
		}
		return out
	}
	none, all := parse("none"), parse("all")
	for _, k := range []string{"on", "accounts", "chats", "lots", "storage", "ui", "http", "fs"} {
		if none[k] != "undefined" {
			t.Errorf("без прав fpm.%s = %s", k, none[k])
		}
		if all[k] != "object" && all[k] != "function" {
			t.Errorf("с правами fpm.%s = %s", k, all[k])
		}
	}
	if none["log"] != "object" || none["settings"] != "object" || none["plugin"] != "none" {
		t.Errorf("базовое API: %v", none)
	}
	for _, k := range []string{"req", "proc", "fetch", "go"} {
		if none[k] != "undefined" {
			t.Errorf("глобальный %s доступен", k)
		}
	}
}

func TestIsolationBetweenPlugins(t *testing.T) {
	e := newEnv(t, time.Second)
	e.install("a", `var secretVar = 42; fpm.storage.set("k","A"); fpm.log.info("a-ok")`, PermStorage)
	e.install("b", `fpm.log.info("b sees=" + typeof secretVar + " k=" + fpm.storage.get("k"))`, PermStorage)
	e.waitLog("b", "b sees=undefined k=undefined")
	// storage в БД разделено по plugin_id
	if v, ok, _ := e.st.KVGet("a", "k"); !ok || v != `"A"` {
		t.Fatal(v)
	}
	if _, ok, _ := e.st.KVGet("b", "k"); ok {
		t.Fatal("утечка между плагинами")
	}
	// fpm нельзя подменить
	e.install("c", `try { fpm = 1 } catch(e) {}; fpm.log.info("c fpm=" + typeof fpm); try { fpm.log.info = null } catch(e){}; fpm.log.info("c still logs")`)
	e.waitLog("c", "c still logs")
}

func TestHandlerErrorsDoNotAffectOthers(t *testing.T) {
	e := newEnv(t, time.Second)
	e.install("bad", `fpm.on("message", function(){ throw new Error("kaput") }); fpm.on("message", function(){ fpm.log.info("second handler ran") })`, PermEvents)
	e.install("good", `fpm.on("message", function(ev){ fpm.log.info("got " + ev.data.text + " acc=" + ev.accountId) })`, PermEvents)
	e.mgr.Dispatch(Event{Type: "message", AccountID: "acc1", Data: map[string]any{"text": "hi"}})
	e.waitLog("good", "got hi acc=acc1")
	e.waitLog("bad", "kaput")
	e.waitLog("bad", "second handler ran")
	// после ошибки плагин продолжает получать события
	e.mgr.Dispatch(Event{Type: "message", AccountID: "acc1", Data: map[string]any{"text": "again"}})
	e.waitLog("good", "got again")
}

func TestInfiniteLoopTimeout(t *testing.T) {
	e := newEnv(t, 200*time.Millisecond)
	e.install("loop", `var n=0; fpm.on("message", function(ev){ if (ev.data.hang) { while(true){} } n++; fpm.log.info("alive " + n) })`, PermEvents)
	e.install("other", `fpm.on("message", function(){ fpm.log.info("other ok") })`, PermEvents)
	e.mgr.Dispatch(Event{Type: "message", Data: map[string]any{"hang": true}})
	e.waitLog("loop", "превышено время")
	e.waitLog("other", "other ok")
	e.mgr.Dispatch(Event{Type: "message", Data: map[string]any{"hang": false}})
	e.waitLog("loop", "alive 1") // плагин жив после прерывания
}

func TestInfiniteLoopAtLoad(t *testing.T) {
	e := newEnv(t, 200*time.Millisecond)
	e.write("spin", manifestJSON("spin"), `while(true){}`)
	e.mgr.Scan()
	err := e.mgr.Enable("spin")
	if err == nil || !strings.Contains(err.Error(), "время") {
		t.Fatalf("err=%v", err)
	}
	if info := e.mgr.List()[0]; info.Running || info.Error == "" {
		t.Fatalf("%+v", info)
	}
}

func TestSyntaxErrorAtLoad(t *testing.T) {
	e := newEnv(t, time.Second)
	e.write("syn", manifestJSON("syn"), `function (`)
	e.mgr.Scan()
	if err := e.mgr.Enable("syn"); err == nil {
		t.Fatal("ожидалась ошибка")
	}
}

func TestHostPanicBecomesJSException(t *testing.T) {
	e := newEnv(t, time.Second)
	e.host.panicAcc = true
	e.install("p", `fpm.on("message", function(){ try { fpm.accounts.list() } catch (err) { fpm.log.info("caught: " + err.message) } })`, PermEvents, PermActions)
	e.mgr.Dispatch(Event{Type: "message"})
	e.waitLog("p", "caught: внутренняя ошибка API")
}

func TestSetTimeoutAndPromises(t *testing.T) {
	e := newEnv(t, time.Second)
	e.install("t", `
	  var id = setTimeout(function(){ fpm.log.info("cleared fired") }, 10);
	  clearTimeout(id);
	  setTimeout(function(a, b){ fpm.log.info("timeout " + a + b) }, 20, "x", "y");
	  fpm.chats.send("acc1", 7, "hello").then(function(){ fpm.log.info("send resolved") });
	  fpm.chats.send("acc1", 7, "hello").then(null, function(){});
	  fpm.chats.list("acc1").then(function(r){ fpm.log.info("chats " + r[0].name) });
	  fpm.lots.list("acc1").then(function(r){ fpm.log.info("lots " + r[0].title) });
	  (async function(){ var a = fpm.accounts.list(); await null; fpm.log.info("async " + a[0].id) })();
	  try { fpm.chats.send("acc1", "nan", "x") } catch(err) { fpm.log.info("badarg") }
	`, PermActions)
	e.waitLog("t", "timeout xy")
	e.waitLog("t", "send resolved")
	e.waitLog("t", "chats buyer")
	e.waitLog("t", "lots lot")
	e.waitLog("t", "async acc1")
	e.waitLog("t", "badarg")
	if e.hasLog("t", "cleared fired") {
		t.Fatal("clearTimeout не сработал")
	}
	if s := e.host.sentList(); len(s) != 2 || s[0] != "acc1|7|hello" {
		t.Fatalf("%v", s)
	}
}

func TestPromiseRejectionFromHost(t *testing.T) {
	e := newEnv(t, time.Second)
	e.host.sendErr = os.ErrPermission
	e.install("r", `fpm.chats.send("a", 1, "x").catch(function(err){ fpm.log.info("rejected: " + err.message) })`, PermActions)
	e.waitLog("r", "rejected:")
}

func TestStorageLimits(t *testing.T) {
	e := newEnv(t, 30*time.Second)
	e.install("s", `
	  fpm.storage.set("a", {n: 1, arr: [1,2]});
	  fpm.log.info("get " + JSON.stringify(fpm.storage.get("a")));
	  fpm.log.info("keys " + JSON.stringify(fpm.storage.keys()));
	  fpm.storage.delete("a");
	  fpm.log.info("after delete " + typeof fpm.storage.get("a"));
	  try { fpm.storage.set("big", "x".repeat(300*1024)) } catch (err) { fpm.log.info("big rejected") }
	  try { fpm.storage.set("", 1) } catch (err) { fpm.log.info("empty key rejected") }
	  try { fpm.storage.set("f", function(){}) } catch (err) { fpm.log.info("fn rejected") }
	  var n = 0; try { for (var i = 0; i < 1100; i++) { fpm.storage.set("k"+i, i); n++ } } catch (err) { fpm.log.info("limit at " + n) }
	`, PermStorage)
	for _, s := range []string{`get {"n":1,"arr":[1,2]}`, `keys ["a"]`, "after delete undefined", "big rejected", "empty key rejected", "fn rejected", "limit at 1000"} {
		e.waitLog("s", s)
	}
}

func TestSettingsAndSecrets(t *testing.T) {
	e := newEnv(t, time.Second)
	e.write("cfg", `{"id":"cfg","name":"c","version":"1","settings":[
	  {"key":"name","label":"N","type":"string","default":"def"},
	  {"key":"mode","label":"M","type":"select","options":["a","b"],"default":"a"},
	  {"key":"token","label":"T","type":"secret"}]}`,
		`fpm.log.info("name=" + fpm.settings.get("name"));
		 fpm.onSettingsChanged(function(s){ fpm.log.info("changed name=" + s.name + " token=" + s.token) });`)
	e.mgr.Scan()
	if err := e.mgr.Enable("cfg"); err != nil {
		t.Fatal(err)
	}
	e.waitLog("cfg", "name=def")
	if err := e.mgr.SetSettings("cfg", map[string]any{"name": "new", "token": "sup3r-secret"}); err != nil {
		t.Fatal(err)
	}
	e.waitLog("cfg", "changed name=new token=***")
	// секрет в логах плагина маскируется
	for _, l := range e.logs("cfg") {
		if strings.Contains(l, "sup3r-secret") {
			t.Fatalf("секрет в логе: %s", l)
		}
	}
	if err := e.mgr.SetSettings("cfg", map[string]any{"mode": "zzz"}); err == nil {
		t.Fatal("значение не из options")
	}
	if err := e.mgr.SetSettings("cfg", map[string]any{"nope": "x"}); err == nil {
		t.Fatal("неизвестный ключ")
	}
	// пустой secret не затирает
	_ = e.mgr.SetSettings("cfg", map[string]any{"token": ""})
	vs, _ := e.mgr.Settings("cfg")
	for _, v := range vs {
		if v.Key == "token" && (v.Value != nil || !v.HasValue) {
			t.Fatalf("secret наружу: %+v", v)
		}
		if v.Key == "name" && v.Value != "new" {
			t.Fatalf("%+v", v)
		}
	}
	e.mgr.mu.Lock()
	man := e.mgr.plugins["cfg"].man
	e.mgr.mu.Unlock()
	eff, _ := e.mgr.effectiveSettings(man)
	if eff["token"] != "sup3r-secret" {
		t.Fatal("secret затёрт")
	}
}

func TestQueueLimit(t *testing.T) {
	e := newEnv(t, 300*time.Millisecond)
	e.mgr.queueSize = 4
	e.install("q", `fpm.on("message", function(){ var t = Date.now(); while (Date.now() - t < 100) {} })`, PermEvents)
	for i := 0; i < 50; i++ {
		e.mgr.Dispatch(Event{Type: "message"}) // не блокируется
	}
	e.waitLog("q", "переполнена")
}
