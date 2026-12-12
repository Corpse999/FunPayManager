package plugins

import (
	"encoding/pem"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// ---------- fs ----------

func TestFSPathTraversal(t *testing.T) {
	e := newEnv(t, time.Second)
	secret := filepath.Join(e.dir, "secret.txt")
	_ = os.WriteFile(secret, []byte("TOPSECRET"), 0o600)
	abs := strings.ReplaceAll(secret, `\`, `\\`)
	e.install("f", `
	  function tryit(name, fn) { try { var r = fn(); fpm.log.info(name + " ALLOWED " + r) } catch (err) { fpm.log.info(name + " denied") } }
	  fpm.fs.write("a.txt", "hello");
	  fpm.fs.write("sub/dir/b.txt", "nested");
	  fpm.log.info("read " + fpm.fs.read("a.txt") + " " + fpm.fs.read("sub/dir/b.txt"));
	  fpm.log.info("exists " + fpm.fs.exists("a.txt") + " " + fpm.fs.exists("zzz"));
	  fpm.log.info("list " + JSON.stringify(fpm.fs.list("").map(function(x){return x.name})));
	  tryit("t1", function(){ return fpm.fs.read("../manifest.json") });
	  tryit("t2", function(){ return fpm.fs.read("../../secret.txt") });
	  tryit("t3", function(){ return fpm.fs.read("sub/../../manifest.json") });
	  tryit("t4", function(){ return fpm.fs.read("..\\manifest.json") });
	  tryit("t5", function(){ return fpm.fs.read("`+abs+`") });
	  tryit("t6", function(){ return fpm.fs.read("/etc/passwd") });
	  tryit("t7", function(){ return fpm.fs.read("C:\\Windows\\win.ini") });
	  tryit("t8", function(){ return fpm.fs.write("../evil.txt", "x") });
	  tryit("t9", function(){ return fpm.fs.list("..") });
	  tryit("t10", function(){ return fpm.fs.remove("../manifest.json") });
	  tryit("t11", function(){ return fpm.fs.exists("../manifest.json") });
	  tryit("t12", function(){ return fpm.fs.write("a.txt:stream", "x") });
	  tryit("t13", function(){ return fpm.fs.write("big.bin", "x".repeat(6*1024*1024)) });
	  tryit("t14", function(){ return fpm.fs.remove(".") });
	  fpm.fs.remove("a.txt");
	  fpm.log.info("removed " + fpm.fs.exists("a.txt"));
	  fpm.log.info("done");
	`, PermFS)
	e.waitLog("f", "done")
	for _, s := range []string{"read hello nested", "exists true false", `list ["a.txt","sub"]`, "removed false"} {
		if !e.hasLog("f", s) {
			t.Errorf("нет %q: %v", s, e.logs("f"))
		}
	}
	for i := 1; i <= 14; i++ {
		name := "t" + itoa(int64(i))
		if e.hasLog("f", name+" ALLOWED") || !e.hasLog("f", name+" denied") {
			t.Errorf("%s должен быть запрещён: %v", name, e.logs("f"))
		}
	}
	if _, err := os.Stat(filepath.Join(e.dir, "evil.txt")); err == nil {
		t.Fatal("файл записан вне data/")
	}
	if _, err := os.Stat(filepath.Join(e.dir, "f", "evil.txt")); err == nil {
		t.Fatal("файл записан вне data/")
	}
	if b, _ := os.ReadFile(filepath.Join(e.dir, "f", "data", "sub", "dir", "b.txt")); string(b) != "nested" {
		t.Fatal("файл не в data/")
	}
}

func TestFSSymlinkEscape(t *testing.T) {
	e := newEnv(t, time.Second)
	e.write("s", manifestJSON("s", PermFS), `fpm.log.info("loaded")`)
	outside := t.TempDir()
	_ = os.WriteFile(filepath.Join(outside, "x.txt"), []byte("OUTSIDE"), 0o600)
	data := filepath.Join(e.dir, "s", "data")
	_ = os.MkdirAll(data, 0o755)
	link := filepath.Join(data, "lnk")
	if err := os.Symlink(outside, link); err != nil {
		// Windows без привилегий: пробуем junction.
		if goruntime.GOOS != "windows" {
			t.Skip("симлинк не создать: ", err)
		}
		if out, jerr := exec.Command("cmd", "/c", "mklink", "/J", link, outside).CombinedOutput(); jerr != nil {
			t.Skipf("ни симлинк, ни junction не создать: %v %s", err, out)
		}
	}
	// файл-симлинк на внешний файл (если получится)
	_ = os.Symlink(filepath.Join(outside, "x.txt"), filepath.Join(data, "flink.txt"))
	e.mgr.Scan()
	_ = e.mgr.Enable("s")
	e.waitLog("s", "loaded")
	e.write("s", manifestJSON("s", PermFS, PermEvents), `fpm.on("message", function(){
		  var res = [];
		  ["lnk/x.txt", "lnk", "flink.txt"].forEach(function(p){ try { fpm.fs.read(p); res.push(p + " ALLOWED") } catch(err) { res.push(p + " denied") } });
		  try { fpm.fs.write("lnk/new.txt", "x"); res.push("write ALLOWED") } catch(err) { res.push("write denied") }
		  fpm.log.info(res.join(";"));
	})`)
	// права изменились (добавлено events): без повторного утверждения плагин не стартует
	if err := e.mgr.Reload("s"); err == nil {
		t.Fatal("ожидалось требование повторного утверждения прав")
	}
	if err := e.mgr.Enable("s"); err != nil {
		t.Fatal(err)
	}
	e.mgr.Dispatch(Event{Type: "message"})
	e.waitLog("s", "denied")
	if e.hasLog("s", "ALLOWED") {
		t.Fatalf("выход через симлинк: %v", e.logs("s"))
	}
	if _, err := os.Stat(filepath.Join(outside, "new.txt")); err == nil {
		t.Fatal("запись вне data/ через симлинк")
	}
}

func TestSafeJoinUnit(t *testing.T) {
	root := t.TempDir()
	for _, bad := range []string{"..", "../x", "a/../../x", "/abs", `\abs`, "C:/x", "a:b", "con", "a/nul.txt", "x.", "x\x00y", "CONIN$", "conout$", "com¹", "LPT².txt", "com1", "lpt9"} {
		if _, err := safeJoin(root, bad); err == nil {
			t.Errorf("%q должен отклоняться", bad)
		}
	}
	for _, ok := range []string{"", ".", "a", "a/b/c.txt", "./a//b"} {
		p, err := safeJoin(root, ok)
		if err != nil || !within(root, p) {
			t.Errorf("%q: %v %v", ok, p, err)
		}
	}
}

// ---------- net ----------

func TestHostAllowed(t *testing.T) {
	list := []string{"api.example.com", "*.cdn.example.org", "local.test:8443"}
	cases := []struct {
		host, port string
		want       bool
	}{
		{"api.example.com", "", true}, {"API.example.com", "443", true}, {"api.example.com.", "", true},
		{"api.example.com", "8080", false}, {"evil.api.example.com", "", false}, {"example.com", "", false},
		{"api.example.com.evil.com", "", false}, {"x.cdn.example.org", "", true}, {"a.b.cdn.example.org", "", true},
		{"cdn.example.org", "", false}, {"xcdn.example.org", "", false}, {"local.test", "8443", true}, {"local.test", "", false},
	}
	for _, c := range cases {
		if got := hostAllowed(list, c.host, c.port); got != c.want {
			t.Errorf("%s:%s = %v", c.host, c.port, got)
		}
	}
}

func TestIPBlocked(t *testing.T) {
	for _, s := range []string{"127.0.0.1", "10.1.2.3", "192.168.0.1", "172.16.5.5", "169.254.169.254", "0.0.0.0", "::1", "fe80::1", "fc00::1", "::ffff:127.0.0.1", "100.64.0.1", "224.0.0.1", "::7f00:1", "::192.168.0.1", "2002:c0a8:0101::1", "2002:7f00:1::1", "2001:0:4136:e378:8000:63bf:3fff:fdd2"} {
		a, _ := parseAddr(s)
		if !ipBlocked(a) {
			t.Errorf("%s должен быть заблокирован", s)
		}
	}
	for _, s := range []string{"8.8.8.8", "1.1.1.1", "2606:4700:4700::1111"} {
		a, _ := parseAddr(s)
		if ipBlocked(a) {
			t.Errorf("%s не должен блокироваться", s)
		}
	}
}

func tlsServer(t *testing.T, h http.Handler) (*httptest.Server, string, string) {
	t.Helper()
	srv := httptest.NewTLSServer(h)
	t.Cleanup(srv.Close)
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	_, port, _ := net.SplitHostPort(srv.Listener.Addr().String())
	return srv, "127.0.0.1:" + port, string(pemBytes)
}

func netPlugin(e *env, id string, hosts string, js string) {
	e.write(id, `{"id":"`+id+`","name":"n","version":"1","permissions":["net","events"],"net_hosts":[`+hosts+`]}`, js)
	e.mgr.Scan()
	if err := e.mgr.Enable(id); err != nil {
		e.t.Fatal(err)
	}
}

func TestNetBlockedWithoutRequest(t *testing.T) {
	var hits atomic.Int32
	_, hostport, _ := tlsServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1) }))
	e := newEnv(t, 2*time.Second)
	netPlugin(e, "n", `"api.example.com", "`+hostport+`"`, `
	  function chk(name, p) { p.then(function(){ fpm.log.info(name + " OK") }, function(err){ fpm.log.info(name + " rejected: " + err.message) }) }
	  chk("notlisted", fpm.http.fetch("https://evil.example.net/x"));
	  chk("http", fpm.http.fetch("http://api.example.com/x"));
	  chk("userinfo", fpm.http.fetch("https://user:pw@api.example.com/x"));
	  chk("subdomain", fpm.http.fetch("https://sub.api.example.com/x"));
	  chk("badport", fpm.http.fetch("https://api.example.com:8443/x"));
	  chk("loopback", fpm.http.fetch("https://`+hostport+`/secret"));
	  chk("private", fpm.http.fetch("https://127.0.0.1:1/x"));
	  try { fpm.http.fetch("https://api.example.com/", {headers: {Host: "evil"}}) } catch (err) { fpm.log.info("hdr denied") }
	  try { fpm.http.fetch("https://api.example.com/", {method: "TRACE"}) } catch (err) { fpm.log.info("method denied") }
	`)
	for _, s := range []string{"notlisted rejected", "http rejected", "userinfo rejected", "subdomain rejected", "badport rejected",
		"loopback rejected: fetch: соединение с этим адресом запрещено", "hdr denied", "method denied"} {
		e.waitLog("n", s)
	}
	if e.hasLog("n", " OK") {
		t.Fatalf("запрос прошёл: %v", e.logs("n"))
	}
	time.Sleep(100 * time.Millisecond)
	if hits.Load() != 0 {
		t.Fatalf("запрос дошёл до сервера (%d)", hits.Load())
	}
}

func TestNetAllowedAndRedirects(t *testing.T) {
	var other atomic.Int32
	otherSrv, otherHP, _ := tlsServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { other.Add(1) }))
	_ = otherSrv
	_, hostport, tc := tlsServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/json":
			w.Header().Set("X-Test", "v")
			_, _ = w.Write([]byte(`{"a":[1,2]}`))
		case "/echo":
			b := make([]byte, 100)
			n, _ := r.Body.Read(b)
			_, _ = w.Write([]byte(r.Method + ":" + r.Header.Get("X-Custom") + ":" + string(b[:n])))
		case "/redir-ok":
			http.Redirect(w, r, "/json", http.StatusFound)
		case "/redir-evil":
			http.Redirect(w, r, "https://"+otherHP+"/steal", http.StatusFound)
		case "/big":
			_, _ = w.Write(make([]byte, 6*1024*1024))
		}
	}))
	e := newEnv(t, 3*time.Second)
	e.mgr.testNet = &testNet{AllowLoopback: true, RootPEM: tc} // только тест: loopback и сертификат httptest
	netPlugin(e, "n", `"`+hostport+`"`, `
	  var base = "https://`+hostport+`";
	  fpm.http.fetch(base + "/json").then(function(r){ fpm.log.info("json " + r.status + " " + r.ok + " " + JSON.stringify(r.json()) + " " + r.headers["x-test"]) });
	  fpm.http.fetch(base + "/echo", {method: "POST", headers: {"X-Custom": "c"}, body: "payload"}).then(function(r){ return r.text() }).then(function(t){ fpm.log.info("echo " + t) });
	  fpm.http.fetch(base + "/redir-ok").then(function(r){ fpm.log.info("redir-ok " + r.status + " " + r.text()) });
	  fpm.http.fetch(base + "/redir-evil").then(function(){ fpm.log.info("redir-evil OK") }, function(err){ fpm.log.info("redir-evil rejected " + err.message) });
	  fpm.http.fetch(base + "/big").then(function(){ fpm.log.info("big OK") }, function(err){ fpm.log.info("big rejected " + err.message) });
	`)
	e.waitLog("n", `json 200 true {"a":[1,2]} v`)
	e.waitLog("n", "echo POST:c:payload")
	e.waitLog("n", `redir-ok 200 {"a":[1,2]}`)
	e.waitLog("n", "redir-evil rejected")
	e.waitLog("n", "big rejected")
	if other.Load() != 0 {
		t.Fatal("редирект на неразрешённый хост дошёл до сервера")
	}
	if e.hasLog("n", "redir-evil OK") || e.hasLog("n", "big OK") {
		t.Fatal(e.logs("n"))
	}
}

// ---------- ui ----------

func TestUIRenderAndAction(t *testing.T) {
	e := newEnv(t, time.Second)
	e.install("u", `
	  var clicks = 0;
	  fpm.ui.registerTab({ id: "main", title: "Моя вкладка", render: function(){
	    return { type: "column", children: [
	      { type: "heading", text: "H", level: 2 }, { type: "text", text: "<b>not html</b> " + clicks, evil: "dropped" },
	      { type: "table", columns: ["a","b"], rows: [[1,"x"],[null,true]] },
	      { type: "row", children: [ { type: "button", id: "go", label: "Go" }, { type: "input", id: "name", label: "Name", value: "v" } ] },
	      { type: "textarea", id: "ta", label: "T" }, { type: "checkbox", id: "cb", label: "C", value: true },
	      { type: "select", id: "sel", label: "S", value: "a", options: ["a", {value:"b", label:"B"}] } ] };
	  }});
	  fpm.ui.registerTab({ id: "bad", title: "Bad", render: function(){ return { type: "script", text: "alert(1)" } } });
	  fpm.ui.registerTab({ id: "throws", title: "Throws", render: function(){ throw new Error("render fail") } });
	  fpm.ui.onAction(function(a){ clicks++; fpm.log.info("action " + a.tabId + " " + a.actionId + " " + JSON.stringify(a.values)); fpm.ui.refresh(a.tabId); fpm.ui.notify("clicked"); });
	`, PermUI)
	tabs := e.mgr.Tabs()
	if len(tabs) != 3 || tabs[0].ID != "bad" || tabs[1].Title != "Моя вкладка" || tabs[1].PluginID != "u" {
		t.Fatalf("%+v", tabs)
	}
	raw, err := e.mgr.RenderTab("u", "main")
	if err != nil {
		t.Fatal(err)
	}
	s := string(raw)
	if strings.Contains(s, "evil") || !strings.Contains(s, `"text":"\u003cb\u003enot html`) && !strings.Contains(s, "<b>not html</b>") {
		t.Fatalf("%s", s)
	}
	if !strings.Contains(s, `"rows":[["1","x"],["","true"]]`) {
		t.Fatalf("таблица: %s", s)
	}
	if _, err := e.mgr.RenderTab("u", "bad"); err == nil {
		t.Fatal("неизвестный тип компонента должен быть отклонён")
	}
	if _, err := e.mgr.RenderTab("u", "throws"); err == nil || !strings.Contains(err.Error(), "render fail") {
		t.Fatal(err)
	}
	if _, err := e.mgr.RenderTab("u", "nope"); err == nil {
		t.Fatal("нет вкладки")
	}
	if _, err := e.mgr.RenderTab("zzz", "main"); err == nil {
		t.Fatal("нет плагина")
	}
	if err := e.mgr.TabAction("u", "main", "go", map[string]any{"name": "x"}); err != nil {
		t.Fatal(err)
	}
	e.waitLog("u", `action main go {"name":"x"}`)
	var kinds []string
	for i := 0; i < 2; i++ {
		select {
		case ev := <-e.ui:
			kinds = append(kinds, ev.Kind+":"+ev.TabID+ev.Text)
		case <-time.After(2 * time.Second):
			t.Fatal("нет UI-событий")
		}
	}
	if strings.Join(kinds, ",") != "refresh:main,notify:clicked" {
		t.Fatal(kinds)
	}
	if err := e.mgr.TabAction("u", "main", "bad id!", nil); err == nil {
		t.Fatal("некорректный actionId")
	}
	raw, _ = e.mgr.RenderTab("u", "main")
	if !strings.Contains(string(raw), " 1") {
		t.Fatalf("состояние не обновилось: %s", raw)
	}
}

func TestUITreeLimits(t *testing.T) {
	deep := strings.Repeat(`{"type":"column","children":[`, 20) + `{"type":"text","text":"x"}` + strings.Repeat(`]}`, 20)
	if _, err := sanitizeUI([]byte(deep)); err == nil {
		t.Fatal("глубина")
	}
	many := `{"type":"column","children":[` + strings.Repeat(`{"type":"text","text":"x"},`, 2500) + `{"type":"text","text":"x"}]}`
	if _, err := sanitizeUI([]byte(many)); err == nil {
		t.Fatal("количество узлов")
	}
	for _, bad := range []string{
		`{"type":"button","label":"x"}`, `{"type":"button","id":"a b","label":"x"}`, `{"type":"text"}`,
		`{"type":"table","columns":[],"rows":[]}`, `[]`, `"x"`, `{"type":"text","text":{"a":1}}`,
		`{"type":"text","text":"` + strings.Repeat("a", maxUIText+1) + `"}`,
	} {
		if _, err := sanitizeUI([]byte(bad)); err == nil {
			t.Errorf("должно быть отклонено: %.60s", bad)
		}
	}
}

func TestUIRequiresPermission(t *testing.T) {
	e := newEnv(t, time.Second)
	e.install("nou", `fpm.log.info("ui=" + typeof fpm.ui)`)
	e.waitLog("nou", "ui=undefined")
	if _, err := e.mgr.RenderTab("nou", "x"); err == nil {
		t.Fatal("нет вкладки")
	}
	if len(e.mgr.Tabs()) != 0 {
		t.Fatal("вкладок быть не должно")
	}
}

// ---------- plugin template ----------

// Шаблон из plugins/template должен загружаться и работать как написано в документации.
func TestPluginTemplate(t *testing.T) {
	e := newEnv(t, 2*time.Second)
	src := filepath.Join("..", "..", "plugins", "template")
	dst := filepath.Join(e.dir, "template")
	_ = os.MkdirAll(dst, 0o755)
	for _, f := range []string{"manifest.json", "main.js", "jsconfig.json"} {
		b, err := os.ReadFile(filepath.Join(src, f))
		if err != nil {
			t.Fatal(err)
		}
		_ = os.WriteFile(filepath.Join(dst, f), b, 0o644)
	}
	info := e.mgr.Scan()
	if len(info) != 1 || info[0].Error != "" {
		t.Fatalf("%+v", info)
	}
	if err := e.mgr.Enable("template"); err != nil {
		t.Fatal(err)
	}
	send := func(text string, chat int, mine, system bool) {
		e.mgr.Dispatch(Event{Type: "message", AccountID: "acc1", Data: map[string]any{"chatId": chat, "text": text, "author": "Вася", "isMine": mine, "system": system}})
	}
	msg := func(text string, chat int) { send(text, chat, false, false) }
	// По умолчанию ответы выключены.
	msg("!ping", 10)
	time.Sleep(300 * time.Millisecond)
	if n := len(e.host.sentList()); n != 0 {
		t.Fatalf("ответы выключены, отправлено %d", n)
	}
	if err := e.mgr.SetSettings("template", map[string]any{"enabled": true, "reply": "pong, {buyer}", "cooldown_sec": 60.0}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	send("!ping", 20, true, false) // своё сообщение
	send("!ping", 21, false, true) // системное уведомление
	msg("  !PING ", 10)
	msg("!ping", 10) // кулдаун в этом чате
	msg("hello", 11)
	deadline := time.Now().Add(5 * time.Second)
	for len(e.host.sentList()) == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(200 * time.Millisecond)
	if sent := e.host.sentList(); len(sent) != 1 || sent[0] != "acc1|10|pong, Вася" {
		t.Fatalf("%v", sent)
	}
	var raw string
	for time.Now().Before(deadline) {
		b, err := e.mgr.RenderTab("template", "main")
		if err != nil {
			t.Fatal(err)
		}
		raw = string(b)
		if strings.Contains(raw, `["Ответов отправлено","1"]`) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !strings.Contains(raw, `["Ответов отправлено","1"]`) {
		t.Fatalf("%s", raw)
	}
	if err := e.mgr.TabAction("template", "main", "reset", nil); err != nil {
		t.Fatal(err)
	}
	b, _ := e.mgr.RenderTab("template", "main")
	if !strings.Contains(string(b), `["Ответов отправлено","0"]`) {
		t.Fatalf("%s", b)
	}
}
