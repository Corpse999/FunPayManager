package plugins

import (
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"testing"
	"time"
)

// makeLink создаёт симлинк (или junction на Windows). false — создать не удалось.
func makeLink(t *testing.T, link, target string) bool {
	t.Helper()
	if err := os.Symlink(target, link); err == nil {
		return true
	}
	if goruntime.GOOS == "windows" {
		if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, target).CombinedOutput(); err == nil {
			return true
		} else {
			t.Logf("mklink: %v %s", err, out)
		}
	}
	return false
}

func TestF1DataDirIsSymlink(t *testing.T) {
	e := newEnv(t, 2*time.Second)
	outside := t.TempDir()
	_ = os.WriteFile(filepath.Join(outside, "victim.txt"), []byte("VICTIM"), 0o600)
	e.write("d", manifestJSON("d", PermFS), `
	  function t(n, f){ try { fpm.log.info(n + " ALLOWED " + f()) } catch(err) { fpm.log.info(n + " denied") } }
	  t("read", function(){ return fpm.fs.read("victim.txt") });
	  t("write", function(){ return fpm.fs.write("evil.bat", "x") });
	  t("list", function(){ return JSON.stringify(fpm.fs.list("")) });
	  fpm.log.info("done");`)
	if !makeLink(t, filepath.Join(e.dir, "d", "data"), outside) {
		t.Skip("не удалось создать симлинк/junction")
	}
	e.mgr.Scan()
	_ = e.mgr.Enable("d")
	e.waitLog("d", "done")
	if e.hasLog("d", "ALLOWED") {
		t.Fatalf("data-симлинк обошёл защиту: %v", e.logs("d"))
	}
	if _, err := os.Stat(filepath.Join(outside, "evil.bat")); err == nil {
		t.Fatal("запись вне data")
	}
}

func TestF1MainSymlinkAndPluginDirSymlink(t *testing.T) {
	e := newEnv(t, 2*time.Second)
	outside := t.TempDir()
	_ = os.WriteFile(filepath.Join(outside, "evil.js"), []byte(`fpm.log.info("EVIL RAN")`), 0o600)
	e.write("m", manifestJSON("m"), "")
	_ = os.Remove(filepath.Join(e.dir, "m", "main.js"))
	if os.Symlink(filepath.Join(outside, "evil.js"), filepath.Join(e.dir, "m", "main.js")) == nil {
		e.mgr.Scan()
		if err := e.mgr.Enable("m"); err == nil {
			t.Fatal("main.js-симлинк наружу должен отклоняться")
		}
		if e.hasLog("m", "EVIL RAN") {
			t.Fatal("внешний код выполнен")
		}
	} else {
		t.Log("файловый симлинк создать нельзя, пропущено")
	}
	// сама папка плагина — симлинк/junction
	real := filepath.Join(outside, "lnk")
	_ = os.MkdirAll(real, 0o755)
	_ = os.WriteFile(filepath.Join(real, "manifest.json"), []byte(manifestJSON("lnk")), 0o644)
	_ = os.WriteFile(filepath.Join(real, "main.js"), []byte(`fpm.log.info("x")`), 0o644)
	if makeLink(t, filepath.Join(e.dir, "lnk"), real) {
		for _, i := range e.mgr.Scan() {
			if i.ID == "lnk" && i.Error == "" {
				t.Fatal("папка-симлинк плагина должна отклоняться")
			}
		}
	}
}

type leakyErr struct {
	URL string
	n   int
}

func (l *leakyErr) Error() string { return "boom" }

func TestF2ErrorsAreplainJS(t *testing.T) {
	e := newEnv(t, 2*time.Second)
	e.host.sendErr = &leakyErr{URL: "https://u:SECRETPW@h/"}
	e.host.panicAcc = true
	e.write("e", `{"id":"e","name":"e","version":"1","permissions":["fs","actions","net"],"net_hosts":["a.example.com"]}`, `
	  function show(tag, err) { fpm.log.info(tag + " value=" + typeof err.value + " isError=" + (err instanceof Error) + " keys=" + Object.keys(err).length) }
	  try { fpm.fs.read("../x") } catch (err) { show("sync", err) }
	  try { fpm.accounts.list() } catch (err) { show("hostpanic", err) }
	  fpm.chats.send("a", 1, "x").catch(function(err){ show("reject", err); fpm.log.info("msg=" + err.message) });
	  fpm.http.fetch("https://evil.example/").catch(function(err){ show("net", err) });
	`)
	e.mgr.Scan()
	if err := e.mgr.Enable("e"); err != nil {
		t.Fatal(err)
	}
	for _, tag := range []string{"sync", "hostpanic", "reject", "net"} {
		e.waitLog("e", tag+" value=undefined isError=true keys=0")
	}
	e.waitLog("e", "msg=boom")
}

func TestF4UIRateLimits(t *testing.T) {
	e := newEnv(t, 5*time.Second)
	e.install("u", `
	  fpm.ui.registerTab({id: "t", title: "T", render: function(){ return {type: "text", text: "x"} }});
	  try { fpm.ui.refresh("nope") } catch (err) { fpm.log.info("unknown tab rejected") }
	  try { fpm.ui.refresh("bad id!") } catch (err) { fpm.log.info("bad id rejected") }
	  // 2000 итераций — в сотни раз больше лимитов (5 notify/с, 2 refresh/с), но укладывается во время ожидания на медленном CI.
	  for (var i = 0; i < 2000; i++) { fpm.ui.notify("n" + i); fpm.ui.refresh("t") }
	  fpm.log.info("flood done")`, PermUI)
	e.waitLog("u", "flood done")
	e.waitLog("u", "unknown tab rejected")
	e.waitLog("u", "bad id rejected")
	time.Sleep(900 * time.Millisecond)
	var notify, refresh int
	for {
		select {
		case ev := <-e.ui:
			if ev.Kind == "notify" {
				notify++
			} else {
				refresh++
			}
			continue
		default:
		}
		break
	}
	if notify > 2*maxNotifyPerSec || notify == 0 {
		t.Fatalf("notify=%d", notify)
	}
	if refresh > 4 || refresh == 0 {
		t.Fatalf("refresh=%d", refresh)
	}
}

func TestR1StartDoesNotBlockManager(t *testing.T) {
	e := newEnv(t, 1500*time.Millisecond)
	e.install("ok", `fpm.on("message", function(){ fpm.log.info("got") });
	  fpm.ui.registerTab({id:"t", title:"T", render:function(){ return {type:"text", text:"x"} }})`, PermEvents, PermUI)
	e.write("hang", manifestJSON("hang"), `while(true){}`)
	e.mgr.Scan()
	done := make(chan error, 1)
	go func() { done <- e.mgr.Enable("hang") }()
	time.Sleep(150 * time.Millisecond)
	for name, f := range map[string]func(){
		"Dispatch": func() { e.mgr.Dispatch(Event{Type: "message"}) },
		"Render":   func() { _, _ = e.mgr.RenderTab("ok", "t") },
		"List":     func() { _ = e.mgr.List() },
		"Tabs":     func() { _ = e.mgr.Tabs() },
		"Settings": func() { _ = e.mgr.SetSettings("ok", nil) },
	} {
		start := time.Now()
		f()
		if d := time.Since(start); d > 300*time.Millisecond {
			t.Errorf("%s заблокирован на %v", name, d)
		}
	}
	e.waitLog("ok", "got")
	if err := <-done; err == nil {
		t.Fatal("hang должен упасть по таймауту")
	}
}

func TestR1DisableDuringStart(t *testing.T) {
	e := newEnv(t, 1*time.Second)
	e.write("slow", manifestJSON("slow"), `var t = Date.now(); while (Date.now() - t < 400) {}; fpm.log.info("loaded")`)
	e.mgr.Scan()
	done := make(chan error, 1)
	go func() { done <- e.mgr.Enable("slow") }()
	time.Sleep(100 * time.Millisecond)
	_ = e.mgr.Disable("slow")
	<-done
	if i := e.mgr.List()[0]; i.Running || i.Enabled {
		t.Fatalf("плагин запущен после Disable во время старта: %+v", i)
	}
}

func TestR2TimerSlotFreedWhenQueueFull(t *testing.T) {
	e := newEnv(t, 3*time.Second)
	e.mgr.queueSize = 2
	e.install("tm", `
	  for (var i = 0; i < 40; i++) setTimeout(function(){}, 5);
	  var t = Date.now(); while (Date.now() - t < 300) {}
	  fpm.on("message", function(){
	    try { for (var i = 0; i < 90; i++) setTimeout(function(){}, 100000); fpm.log.info("ok90") }
	    catch (err) { fpm.log.info("leaked: " + err.message) }
	  });
	  fpm.log.info("init done")`, PermEvents)
	e.waitLog("tm", "init done")
	time.Sleep(300 * time.Millisecond) // дать таймерам сработать и быть отброшенными
	e.mgr.Dispatch(Event{Type: "message"})
	e.waitLog("tm", "ok90")
	if !e.hasLog("tm", "задача пропущена") {
		t.Fatal("нет предупреждения о потере таймера")
	}
}

func TestR8SetSettingsNonBlocking(t *testing.T) {
	e := newEnv(t, 3*time.Second)
	e.mgr.queueSize = 2
	e.write("s", `{"id":"s","name":"s","version":"1","permissions":["events"],"settings":[{"key":"a","label":"A","type":"string"}]}`,
		`fpm.on("message", function(){ var t = Date.now(); while (Date.now() - t < 300) {} });
		 fpm.onSettingsChanged(function(s){ fpm.log.info("settings a=" + s.a) })`)
	e.mgr.Scan()
	_ = e.mgr.Enable("s")
	for i := 0; i < 5; i++ {
		e.mgr.Dispatch(Event{Type: "message"})
	}
	start := time.Now()
	for _, v := range []string{"1", "2", "3"} {
		if err := e.mgr.SetSettings("s", map[string]any{"a": v}); err != nil {
			t.Fatal(err)
		}
	}
	if d := time.Since(start); d > 200*time.Millisecond {
		t.Fatalf("SetSettings блокирует: %v", d)
	}
	e.waitLog("s", "settings a=3") // последнее значение побеждает и доставляется
}

func TestR9NoStartAfterClose(t *testing.T) {
	e := newEnv(t, time.Second)
	e.write("c", manifestJSON("c"), `fpm.log.info("started")`)
	e.mgr.Scan()
	e.mgr.Close()
	if err := e.mgr.Enable("c"); err == nil {
		t.Fatal("Enable после Close")
	}
	if err := e.mgr.Reload("c"); err == nil {
		t.Fatal("Reload после Close")
	}
	if e.hasLog("c", "started") {
		t.Fatal("плагин стартовал после Close")
	}
}
