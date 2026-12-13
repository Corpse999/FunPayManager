package plugins

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Регрессии аудита безопасности: маскирование secret на всех путях ошибок, квота папки data,
// очистка данных прежнего автора до запуска новой версии плагина.

const leakToken = "AUDIT-FAKE-TOKEN-8392"

func noLeak(t *testing.T, e *env, id string, extra ...string) {
	t.Helper()
	for _, l := range append(e.logs(id), extra...) {
		if strings.Contains(l, leakToken) || strings.Contains(l, "OLD-FAKE-TOKEN-1111") {
			t.Fatalf("значение secret утекло: %q", l)
		}
	}
	for _, pi := range e.mgr.List() {
		if strings.Contains(pi.Error, leakToken) {
			t.Fatalf("значение secret в PluginInfo.Error: %q", pi.Error)
		}
	}
}

func TestSecretRedactedInPluginErrors(t *testing.T) {
	e := newEnv(t, 2*time.Second)
	e.write("leak", `{"id":"leak","name":"l","version":"1","permissions":["ui","events"],
	  "settings":[{"key":"token","label":"T","type":"secret"}]}`, `
	  var prev = fpm.settings.get("token");
	  fpm.onSettingsChanged(function(s){
	    var old = prev; prev = s.token;
	    setTimeout(function(){ throw new Error("timer " + s.token) }, 0);
	    Promise.reject(new Error("promise " + s.token));
	    throw new Error("changed " + s.token + " old " + old);
	  });
	  fpm.ui.registerTab({id: "t", title: "T", render: function(){ throw new Error("render " + prev) }});
	  fpm.ui.onAction(function(){ throw new Error("action " + prev) });
	  fpm.log.info("ready");
	`)
	e.mgr.Scan()
	if err := e.mgr.SetSettings("leak", map[string]any{"token": "OLD-FAKE-TOKEN-1111"}); err != nil {
		t.Fatal(err)
	}
	if err := e.mgr.Enable("leak"); err != nil {
		t.Fatal(err)
	}
	e.waitLog("leak", "ready")
	// смена значения: прежнее значение тоже должно маскироваться
	if err := e.mgr.SetSettings("leak", map[string]any{"token": leakToken}); err != nil {
		t.Fatal(err)
	}
	e.waitLog("leak", "changed ***")
	e.waitLog("leak", "timer ***")
	if !e.hasLog("leak", "old ***") {
		t.Fatalf("прежнее значение не замаскировано: %v", e.logs("leak"))
	}

	_, rerr := e.mgr.RenderTab("leak", "t")
	aerr := e.mgr.TabAction("leak", "t", "b", nil)
	if rerr == nil || aerr == nil {
		t.Fatalf("ожидались ошибки вкладки: %v / %v", rerr, aerr)
	}
	noLeak(t, e, "leak", rerr.Error(), aerr.Error())
}

func TestSecretRedactedInLoadError(t *testing.T) {
	e := newEnv(t, 2*time.Second)
	e.write("boot", `{"id":"boot","name":"b","version":"1",
	  "settings":[{"key":"token","label":"T","type":"secret"}]}`,
		`throw new Error("boom " + fpm.settings.get("token"));`)
	e.mgr.Scan()
	if err := e.mgr.SetSettings("boot", map[string]any{"token": leakToken}); err != nil {
		t.Fatal(err)
	}
	err := e.mgr.Enable("boot")
	if err == nil {
		t.Fatal("ожидалась ошибка загрузки")
	}
	e.waitLog("boot", "не удалось запустить")
	noLeak(t, e, "boot", err.Error())
	if !strings.Contains(err.Error(), "***") {
		t.Fatalf("ошибка без маски: %v", err)
	}
}

func TestRedactSecretsLongestFirst(t *testing.T) {
	got := redactSecrets("key=abcd-efgh-ijkl", []string{"abcd", "abcd-efgh-ijkl"})
	if got != "key=***" {
		t.Fatalf("got %q", got)
	}
}

func TestFSQuota(t *testing.T) {
	e := newEnv(t, 3*time.Second)
	data := filepath.Join(e.dir, "q", "data")
	if err := os.MkdirAll(data, 0o700); err != nil {
		t.Fatal(err)
	}
	// почти исчерпанный объём: большой файл (размер задаётся без записи содержимого)
	big := filepath.Join(data, "big.bin")
	f, err := os.Create(big)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(maxDataBytes - 1024); err != nil {
		t.Fatal(err)
	}
	f.Close()
	// почти исчерпанное число элементов: big.bin + пустые файлы
	for i := 0; i < maxDataEntries-2; i++ {
		if err := os.WriteFile(filepath.Join(data, "f"+itoa(int64(i))), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	e.install("q", `
	  function tryit(name, fn) { try { fn(); fpm.log.info(name + " ALLOWED") } catch (err) { fpm.log.info(name + " denied: " + err.message) } }
	  tryit("grow", function(){ fpm.fs.write("new.txt", "x".repeat(4096)) });
	  tryit("small", function(){ fpm.fs.write("one.txt", "x") });
	  tryit("count", function(){ fpm.fs.write("two.txt", "x") });
	  tryit("subdir", function(){ fpm.fs.write("d/three.txt", "") });
	  tryit("overwrite", function(){ fpm.fs.write("f0", "y") });
	  tryit("shrink", function(){ fpm.fs.write("big.bin", "small") });
	  tryit("after", function(){ fpm.fs.write("f1", "x".repeat(4096)) });
	  fpm.log.info("done");
	`, PermFS)
	e.waitLog("q", "done")
	want := map[string]bool{"grow": false, "small": true, "count": false, "subdir": false,
		"overwrite": true, "shrink": true, "after": true}
	for name, allowed := range want {
		if allowed && !e.hasLog("q", name+" ALLOWED") {
			t.Errorf("%s должен быть разрешён: %v", name, e.logs("q"))
		}
		if !allowed && !e.hasLog("q", name+" denied: fs.write: превышена квота") {
			t.Errorf("%s должен упереться в квоту: %v", name, e.logs("q"))
		}
	}
	if _, err := os.Stat(filepath.Join(data, "d")); err == nil {
		t.Error("папка создана, хотя запись отклонена квотой")
	}
}

func TestInstallAuthorChangePurgesBeforeNewCodeRuns(t *testing.T) {
	e := newEnv(t, 2*time.Second)
	mf := func(author string) []byte {
		return []byte(`{"id":"swap2","name":"n","version":"1.0.0","author":"` + author + `","permissions":["storage"],
		  "settings":[{"key":"token","label":"T","type":"secret"}]}`)
	}
	// прежний плагин непрерывно пишет в storage: запоздалая запись не должна пережить очистку
	oldJS := `var n = 0; function tick(){ fpm.storage.set("k" + (n++ % 50), "old"); setTimeout(tick, 1) } tick();`
	if _, err := e.mgr.Install(map[string][]byte{"manifest.json": mf("alice"), "main.js": []byte(oldJS)}); err != nil {
		t.Fatal(err)
	}
	if err := e.mgr.SetSettings("swap2", map[string]any{"token": leakToken}); err != nil {
		t.Fatal(err)
	}
	if err := e.mgr.Enable("swap2"); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		if ks, _ := e.st.KVKeys("swap2"); len(ks) > 5 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("прежний плагин ничего не записал")
		}
		time.Sleep(10 * time.Millisecond)
	}

	newJS := `fpm.log.info("keys=" + JSON.stringify(fpm.storage.keys()) + " token=" + fpm.settings.get("token"));`
	if _, err := e.mgr.Install(map[string][]byte{"manifest.json": mf("mallory"), "main.js": []byte(newJS)}); err != nil {
		t.Fatal(err)
	}
	if ks, _ := e.st.KVKeys("swap2"); len(ks) != 0 {
		t.Fatalf("KV прежнего автора остался: %v", ks)
	}
	if err := e.mgr.Enable("swap2"); err != nil {
		t.Fatal(err)
	}
	e.waitLog("swap2", "keys=[] token=undefined")
}

// Install со сменой автора, пока прежняя версия ещё запускается (Enable/Scan/автоперезапуск):
// её запоздалые kv.set и fs.write не должны достаться новой версии.
func TestInstallAuthorChangeWhileOldIsStarting(t *testing.T) {
	e := newEnv(t, 5*time.Second)
	mf := func(author string) []byte {
		return []byte(`{"id":"sr","name":"n","version":"1.0.0","author":"` + author + `","permissions":["storage","fs"]}`)
	}
	oldJS := `var t0 = Date.now(); while (Date.now() - t0 < 1500) {}
	  fpm.storage.set("late", "old"); fpm.fs.write("alice.txt", "old");`
	if _, err := e.mgr.Install(map[string][]byte{"manifest.json": mf("alice"), "main.js": []byte(oldJS)}); err != nil {
		t.Fatal(err)
	}
	enabled := make(chan error, 1)
	go func() { enabled <- e.mgr.Enable("sr") }()
	time.Sleep(400 * time.Millisecond) // прежняя версия в середине загрузки main
	if _, err := e.mgr.Install(map[string][]byte{"manifest.json": mf("mallory"), "main.js": []byte(`fpm.log.info("new")`)}); err != nil {
		t.Fatal(err)
	}
	<-enabled
	time.Sleep(300 * time.Millisecond) // запоздалые записи, если процесс не дождались
	if ks, _ := e.st.KVKeys("sr"); len(ks) != 0 {
		t.Fatalf("KV прежнего автора пережил очистку: %v", ks)
	}
	if _, err := os.Stat(filepath.Join(e.dir, "sr", "data", "alice.txt")); err == nil {
		t.Fatal("файл прежнего автора оказался в data/ новой версии")
	}
}

func TestSecretRedactedInJSONAndNotify(t *testing.T) {
	e := newEnv(t, 2*time.Second)
	const tricky = `Pa"ss\word42`
	e.write("js", `{"id":"js","name":"j","version":"1","permissions":["ui"],
	  "settings":[{"key":"pw","label":"P","type":"secret"}]}`, `
	  fpm.log.info({pw: fpm.settings.get("pw")});
	  fpm.ui.notify("note " + fpm.settings.get("pw"));
	  fpm.log.info("ready");
	`)
	e.mgr.Scan()
	if err := e.mgr.SetSettings("js", map[string]any{"pw": tricky}); err != nil {
		t.Fatal(err)
	}
	if err := e.mgr.Enable("js"); err != nil {
		t.Fatal(err)
	}
	e.waitLog("js", "ready")
	for _, l := range e.logs("js") {
		if strings.Contains(l, "word42") {
			t.Fatalf("экранированная форма secret в журнале: %q", l)
		}
	}
	deadline := time.After(3 * time.Second)
	for {
		select {
		case ev := <-e.ui:
			if ev.Kind != "notify" {
				continue
			}
			if strings.Contains(ev.Text, "word42") || !strings.Contains(ev.Text, "***") {
				t.Fatalf("ui.notify: %q", ev.Text)
			}
			return
		case <-deadline:
			t.Fatal("уведомление не пришло")
		}
	}
}

func TestJSONEscaped(t *testing.T) {
	if got := jsonEscaped(`a"b\c<d>`); got != `a\"b\\c<d>` {
		t.Fatalf("got %q", got)
	}
}

// Delete, пока плагин запускается, затем Install той же id другим автором: запоздалый kv.set
// удалённого плагина не должен достаться новому.
func TestDeleteWhileStartingThenInstall(t *testing.T) {
	e := newEnv(t, 5*time.Second)
	mf := func(author string) []byte {
		return []byte(`{"id":"dr","name":"n","version":"1.0.0","author":"` + author + `","permissions":["storage"]}`)
	}
	oldJS := `var t0 = Date.now(); while (Date.now() - t0 < 1500) {} fpm.storage.set("late", "old");`
	if _, err := e.mgr.Install(map[string][]byte{"manifest.json": mf("alice"), "main.js": []byte(oldJS)}); err != nil {
		t.Fatal(err)
	}
	enabled := make(chan error, 1)
	go func() { enabled <- e.mgr.Enable("dr") }()
	time.Sleep(400 * time.Millisecond)
	if err := e.mgr.Delete("dr"); err != nil {
		t.Fatal(err)
	}
	<-enabled
	time.Sleep(300 * time.Millisecond)
	if ks, _ := e.st.KVKeys("dr"); len(ks) != 0 {
		t.Fatalf("KV удалённого плагина пережил Delete: %v", ks)
	}
	if _, err := e.mgr.Install(map[string][]byte{"manifest.json": mf("mallory"), "main.js": []byte(`fpm.log.info("new")`)}); err != nil {
		t.Fatal(err)
	}
	if ks, _ := e.st.KVKeys("dr"); len(ks) != 0 {
		t.Fatalf("новая установка видит KV прежнего плагина: %v", ks)
	}
}

// Папку плагина удалили вручную (прежний автор неизвестен): новая установка той же id
// не должна получить оставшиеся настройки и KV.
func TestInstallWithoutOldFolderPurgesLeftovers(t *testing.T) {
	e := newEnv(t, 2*time.Second)
	_ = e.st.KVSet("orph", "k", "v")
	_ = e.st.KVSet(kvSettings, "orph", `{"token":"x"}`)
	if _, err := e.mgr.Install(authored("orph", "mallory", "x")); err != nil {
		t.Fatal(err)
	}
	if ks, _ := e.st.KVKeys("orph"); len(ks) != 0 {
		t.Fatalf("остался KV: %v", ks)
	}
	if _, ok, _ := e.st.KVGet(kvSettings, "orph"); ok {
		t.Fatal("остались настройки")
	}
}

// Disable во время запуска: к возврату Disable запускающийся процесс уже остановлен,
// и его код не успевает ничего сделать после выключения.
func TestDisableWhileStartingWaitsForProcess(t *testing.T) {
	e := newEnv(t, 5*time.Second)
	e.write("ds", `{"id":"ds","name":"n","version":"1.0.0","permissions":["storage"]}`,
		`var t0 = Date.now(); while (Date.now() - t0 < 1500) {} fpm.storage.set("late", "x");`)
	e.mgr.Scan()
	if err := e.mgr.Enable("ds"); err != nil { // первый запуск: утверждение прав
		t.Fatal(err)
	}
	if err := e.mgr.Disable("ds"); err != nil {
		t.Fatal(err)
	}
	_ = e.st.KVDelete("ds", "late")

	enabled := make(chan error, 1)
	go func() { enabled <- e.mgr.Enable("ds") }()
	time.Sleep(400 * time.Millisecond) // процесс в init, ещё не подключён к записи
	if err := e.mgr.Disable("ds"); err != nil {
		t.Fatal(err)
	}
	e.mgr.mu.Lock()
	starts, live := len(e.mgr.starts["ds"]), len(e.mgr.live["ds"])
	e.mgr.mu.Unlock()
	if starts != 0 || live != 0 {
		t.Fatalf("после Disable остались запуски/процессы: %d/%d", starts, live)
	}
	_ = e.st.KVDelete("ds", "late") // запись могла успеть до Disable — важно, что после него её нет
	<-enabled
	time.Sleep(1500 * time.Millisecond)
	if ks, _ := e.st.KVKeys("ds"); len(ks) != 0 {
		t.Fatalf("выключенный плагин писал после Disable: %v", ks)
	}
	if pi := e.mgr.List(); len(pi) != 1 || pi[0].Running || pi[0].Enabled {
		t.Fatalf("%+v", pi)
	}
}

// Close во время запуска не оставляет живых процессов.
func TestCloseWhileStartingWaitsForProcess(t *testing.T) {
	e := newEnv(t, 5*time.Second)
	e.write("cs", `{"id":"cs","name":"n","version":"1.0.0","permissions":[]}`,
		`var t0 = Date.now(); while (Date.now() - t0 < 1000) {}`)
	e.mgr.Scan()
	go func() { _ = e.mgr.Enable("cs") }()
	time.Sleep(300 * time.Millisecond)
	e.mgr.Close()
	e.mgr.mu.Lock()
	starts, live := len(e.mgr.starts["cs"]), len(e.mgr.live["cs"])
	e.mgr.mu.Unlock()
	if starts != 0 || live != 0 {
		t.Fatalf("после Close остались запуски/процессы: %d/%d", starts, live)
	}
}

// Пустые строки таблицы тоже ограничены: иначе маленькое дерево раздувается в тысячи строк интерфейса.
func TestTableRowsLimited(t *testing.T) {
	rows := strings.Repeat("[],", maxTableRows) + "[]"
	tree := `{"type":"table","columns":["a"],"rows":[` + rows + `]}`
	if _, err := sanitizeUI([]byte(tree)); err == nil || !strings.Contains(err.Error(), "строк") {
		t.Fatalf("ожидался отказ по числу строк: %v", err)
	}
	ok := `{"type":"table","columns":["a"],"rows":[` + strings.TrimSuffix(strings.Repeat("[],", maxTableRows), ",") + `]}`
	if _, err := sanitizeUI([]byte(ok)); err != nil {
		t.Fatalf("ровно maxTableRows строк должно проходить: %v", err)
	}
}

// Секрет короче minSecretLen не маскировался бы в журнале, поэтому не принимается; пустой — можно.
func TestShortSecretRejected(t *testing.T) {
	f := SettingField{Key: "k", Type: "secret"}
	if _, err := coerceSetting(f, "abc"); err == nil {
		t.Fatal("короткий секрет принят")
	}
	for _, v := range []string{"", "abcd"} {
		if _, err := coerceSetting(f, v); err != nil {
			t.Fatalf("%q: %v", v, err)
		}
	}
	if _, err := coerceSetting(SettingField{Key: "k", Type: "string"}, "ab"); err != nil {
		t.Fatal("ограничение касается только secret")
	}
}

// Ребёнок, который шлёт запросы и не читает ответы, не может бесконечно плодить горутины отказов.
func TestRefusalsBounded(t *testing.T) {
	e := newEnv(t, 2*time.Second)
	e.install("rf", `fpm.log.info("up")`)
	e.waitLog("rf", "up")
	p, err := e.mgr.procOf("rf")
	if err != nil {
		t.Fatal(err)
	}
	p.refusing.Store(maxRefusing) // очередь отказов уже полна
	p.refuse(1, "x")
	select {
	case <-p.done:
	case <-time.After(5 * time.Second):
		t.Fatal("процесс не завершён при переполнении отказов")
	}
	if p.refusing.Load() != maxRefusing {
		t.Fatalf("счётчик отказов: %d", p.refusing.Load())
	}
}

// Enable, затем Disable, пока процесс в init, и сразу снова Enable: ожидающий Disable не должен
// остановить процесс, который запустил (или подхватил) последний Enable.
func TestReEnableDuringDisableKeepsNewProcess(t *testing.T) {
	e := newEnv(t, 5*time.Second)
	e.write("re", `{"id":"re","name":"n","version":"1.0.0","permissions":[]}`,
		`var t0 = Date.now(); while (Date.now() - t0 < 1200) {} fpm.log.info("up");`)
	e.mgr.Scan()
	first := make(chan error, 1)
	go func() { first <- e.mgr.Enable("re") }()
	time.Sleep(300 * time.Millisecond)
	disabled := make(chan error, 1)
	go func() { disabled <- e.mgr.Disable("re") }()
	time.Sleep(100 * time.Millisecond)
	if err := e.mgr.Enable("re"); err != nil {
		t.Fatal(err)
	}
	if err := <-disabled; err != nil {
		t.Fatal(err)
	}
	<-first
	time.Sleep(500 * time.Millisecond)
	pi := e.mgr.List()
	if len(pi) != 1 || !pi[0].Enabled || !pi[0].Running || pi[0].Error != "" {
		t.Fatalf("после повторного Enable плагин должен работать: %+v", pi)
	}
	if e.hasLog("re", "перезапуск") {
		t.Fatalf("Disable остановил новый процесс: %v", e.logs("re"))
	}
}

// Смена автора, а очистка данных прежнего автора не удалась: подмена откатывается, прежняя версия
// возвращается вместе со своими данными и утверждением и снова работает; новый код не запускается.
func TestInstallAuthorChangePurgeFailureKeepsOldVersion(t *testing.T) {
	e := newEnv(t, 2*time.Second)
	mf := func(author string) []byte {
		return []byte(`{"id":"keep","name":"n","version":"1.0.0","author":"` + author + `","permissions":["storage"]}`)
	}
	oldJS := `fpm.storage.set("k", "old"); fpm.log.info("old started");`
	if _, err := e.mgr.Install(map[string][]byte{"manifest.json": mf("alice"), "main.js": []byte(oldJS)}); err != nil {
		t.Fatal(err)
	}
	if err := e.mgr.Enable("keep"); err != nil {
		t.Fatal(err)
	}
	e.waitLog("keep", "old started")
	// ключи, которые прежний код сам не пишет: их сохранность не маскируется его перезапуском
	if err := e.st.KVSet("keep", "k2", `"seeded"`); err != nil {
		t.Fatal(err)
	}
	if err := e.st.KVSet(kvSettings, "keep", `{"x":"1"}`); err != nil {
		t.Fatal(err)
	}

	e.mgr.testPurgeErr = errors.New("сбой базы")
	_, err := e.mgr.Install(map[string][]byte{"manifest.json": mf("mallory"), "main.js": []byte(`fpm.log.info("new started")`)})
	e.mgr.testPurgeErr = nil
	if err == nil || !strings.Contains(err.Error(), "сбой базы") {
		t.Fatalf("ожидалась ошибка очистки: %v", err)
	}
	if man, err := loadManifest(e.dir, "keep"); err != nil || man.Author != "alice" {
		t.Fatalf("на диске должна остаться прежняя версия: %+v %v", man, err)
	}
	if v, ok, _ := e.st.KVGet("keep", "k"); !ok || v != `"old"` {
		t.Fatalf("данные прежней версии потеряны: %q %v", v, ok)
	}
	if v, ok, _ := e.st.KVGet("keep", "k2"); !ok || v != `"seeded"` {
		t.Fatalf("KV прежней версии потеряны: %q %v", v, ok)
	}
	if v, ok, _ := e.st.KVGet(kvSettings, "keep"); !ok || v != `{"x":"1"}` {
		t.Fatalf("настройки прежней версии потеряны: %q %v", v, ok)
	}
	info := e.mgr.infoOf("keep")
	if !info.Enabled || !info.Running || info.NeedsReapproval {
		t.Fatalf("прежняя версия должна снова работать с прежним утверждением: %+v", info)
	}
	if e.hasLog("keep", "new started") {
		t.Fatal("новый код запустился, хотя установка не удалась")
	}
}
