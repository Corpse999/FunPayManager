package plugins

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func pluginFiles(id, js string, perms ...string) map[string][]byte {
	return map[string][]byte{"manifest.json": []byte(manifestJSON(id, perms...)), "main.js": []byte(js)}
}

func TestInstallNewThenEnable(t *testing.T) {
	e := newEnv(t, time.Second)
	info, err := e.mgr.Install(pluginFiles("inst", `fpm.log.info("hello")`))
	if err != nil {
		t.Fatal(err)
	}
	if info.ID != "inst" || info.Enabled || info.Running {
		t.Fatalf("новый плагин должен быть выключен: %+v", info)
	}
	fi, err := os.Stat(filepath.Join(e.dir, "inst", "main.js"))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm()&0o077 != 0 && filepath.Separator == '/' {
		t.Fatalf("права файла %v", fi.Mode())
	}
	if err := e.mgr.Enable("inst"); err != nil {
		t.Fatal(err)
	}
	e.waitLog("inst", "hello")
	if _, err := os.Stat(e.mgr.stagingRoot()); !os.IsNotExist(err) {
		t.Fatalf("каталог подготовки не убран: %v", err)
	}
}

// Автор в manifest ничем не подтверждён, поэтому обновление (даже с теми же автором и правами)
// не запускается с прежним утверждением: новую версию пользователь включает сам.
func TestInstallReplaceRequiresReapproval(t *testing.T) {
	e := newEnv(t, time.Second)
	e.install("rep", `fpm.log.info("v1")`)
	e.waitLog("rep", "v1")
	old, _ := e.mgr.procOf("rep")
	info, err := e.mgr.Install(pluginFiles("rep", `fpm.log.info("v2")`))
	if err != nil {
		t.Fatal(err)
	}
	if info.Enabled || info.Running || !info.NeedsReapproval || info.Error != updateText {
		t.Fatalf("обновление не должно запускаться без подтверждения: %+v", info)
	}
	select {
	case <-old.done:
	default:
		t.Fatal("старый процесс не остановлен")
	}
	// после перезапуска менеджера (пересканирования) требование подтверждения сохраняется
	if pi := e.mgr.ReloadAll(); len(pi) != 1 || pi[0].Enabled || pi[0].Running || !pi[0].NeedsReapproval {
		t.Fatalf("после пересканирования: %+v", pi)
	}
	if err := e.mgr.Enable("rep"); err != nil {
		t.Fatal(err)
	}
	e.waitLog("rep", "v2")
}

func TestInstallReplaceChangedPermsNeedsReapproval(t *testing.T) {
	e := newEnv(t, time.Second)
	e.install("perm", `fpm.log.info("v1")`)
	info, err := e.mgr.Install(pluginFiles("perm", `fpm.log.info("v2")`, PermStorage))
	if err != nil {
		t.Fatal(err)
	}
	if info.Enabled || info.Running || !info.NeedsReapproval {
		t.Fatalf("ожидалось повторное утверждение: %+v", info)
	}
}

func TestInstallRejectsBadInput(t *testing.T) {
	e := newEnv(t, time.Second)
	e.install("keep", `fpm.log.info("keep")`)
	big := pluginFiles("big", "x")
	big["data.bin"] = make([]byte, MaxInstallBytes+1)
	many := pluginFiles("many", "x")
	for i := 0; i < MaxInstallFiles; i++ {
		many["f"+strings.Repeat("a", i%5)+string(rune('a'+i%26))+itoa(int64(i))] = []byte("x")
	}
	deep := pluginFiles("deep", "x")
	deep[strings.Repeat("d/", maxInstallDepth)+"f.js"] = []byte("x")
	cases := map[string]map[string][]byte{
		"пусто":             {},
		"нет манифеста":     {"main.js": []byte("x")},
		"нет main":          {"manifest.json": []byte(manifestJSON("nomain"))},
		"плохой id":         {"manifest.json": []byte(`{"id":"../evil","name":"n","version":"1"}`), "main.js": []byte("x")},
		"id заглавными":     {"manifest.json": []byte(`{"id":"Evil","name":"n","version":"1"}`), "main.js": []byte("x")},
		"не json":           {"manifest.json": []byte(`{`), "main.js": []byte("x")},
		"слишком большой":   big,
		"слишком много":     many,
		"слишком глубоко":   deep,
		"main вне набора":   {"manifest.json": []byte(`{"id":"m1","name":"n","version":"1","main":"x/y.js"}`), "main.js": []byte("x")},
		"неизвестное право": pluginFiles("badperm", "x", "root"),
	}
	for _, p := range []string{"../x.js", "/abs.js", `a\b.js`, "a:b.js", "", "a//b.js", "./a.js", "a/./b.js", "a/../b.js", "CON", "con.txt", "a/", "name.", "пробел ", "a b.js", "..", "...", "a/b/", "x\x00y"} {
		f := pluginFiles("pth", "x")
		f[p] = []byte("x")
		cases["путь "+p] = f
	}
	for name, files := range cases {
		if _, err := e.mgr.Install(files); err == nil {
			t.Errorf("%s: ожидалась ошибка", name)
		}
	}
	for _, id := range []string{"nomain", "evil", "Evil", "big", "many", "deep", "m1", "badperm", "pth"} {
		if _, err := os.Lstat(filepath.Join(e.dir, id)); err == nil {
			t.Errorf("папка %s не должна появиться", id)
		}
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(e.dir), "evil")); err == nil {
		t.Error("запись вне каталога плагинов")
	}
	if pi := e.mgr.List(); len(pi) != 1 || !pi[0].Running {
		t.Fatalf("существующий плагин не должен пострадать: %+v", pi)
	}
}

func TestInstallValidNestedFiles(t *testing.T) {
	e := newEnv(t, time.Second)
	f := pluginFiles("nest", `fpm.log.info("n")`)
	f["lib/util_1.js"] = []byte("//")
	f["lib/sub/data-2.json"] = []byte("{}")
	if _, err := e.mgr.Install(f); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(e.dir, "nest", "lib", "sub", "data-2.json")); err != nil {
		t.Fatal(err)
	}
}

func TestDeleteStopsAndRemoves(t *testing.T) {
	e := newEnv(t, time.Second)
	e.install("del", `fpm.log.info("up")`)
	p, _ := e.mgr.procOf("del")
	if err := e.mgr.Delete("del"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-p.done:
	default:
		t.Fatal("процесс не остановлен")
	}
	if _, err := os.Lstat(filepath.Join(e.dir, "del")); err == nil {
		t.Fatal("папка осталась")
	}
	if _, ok, _ := e.st.KVGet(kvEnabled, "del"); ok {
		t.Fatal("флаг включения остался")
	}
	if len(e.mgr.List()) != 0 {
		t.Fatalf("запись осталась: %+v", e.mgr.List())
	}
	if len(e.mgr.Scan()) != 0 {
		t.Fatal("Scan вернул удалённый плагин")
	}
	// повторная установка после удаления не считается утверждённой
	info, err := e.mgr.Install(pluginFiles("del", "x"))
	if err != nil || info.Enabled {
		t.Fatalf("%+v %v", info, err)
	}
}

func TestDeleteErrors(t *testing.T) {
	e := newEnv(t, time.Second)
	for _, id := range []string{"nope", "../x", "", "A"} {
		if err := e.mgr.Delete(id); err == nil {
			t.Errorf("Delete(%q): ожидалась ошибка", id)
		}
	}
}

func TestDeleteSymlinkDoesNotTouchTarget(t *testing.T) {
	e := newEnv(t, time.Second)
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	keep := filepath.Join(outside, "keep.txt")
	if err := os.WriteFile(keep, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(e.dir, "lnk")); err != nil {
		t.Skip("симлинки недоступны: ", err)
	}
	e.mgr.Scan()
	if err := e.mgr.Delete("lnk"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(keep); err != nil {
		t.Fatalf("цель симлинка затронута: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(e.dir, "lnk")); err == nil {
		t.Fatal("ссылка осталась")
	}
}

func TestInstallConcurrentWithScanAndReload(t *testing.T) {
	e := newEnv(t, time.Second)
	e.install("race", `fpm.log.info("v0")`)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 20; i++ {
			e.mgr.Scan()
			_ = e.mgr.Reload("race")
		}
	}()
	for i := 0; i < 5; i++ {
		if _, err := e.mgr.Install(pluginFiles("race", `fpm.log.info("v`+itoa(int64(i+1))+`")`)); err != nil {
			t.Fatal(err)
		}
	}
	<-done
	e.mgr.Scan()
	if err := e.mgr.Enable("race"); err != nil { // обновление требует подтверждения
		t.Fatal(err)
	}
	pi := e.mgr.List()
	if len(pi) != 1 || !pi[0].Running {
		t.Fatalf("%+v", pi)
	}
}

func authored(id, author, js string) map[string][]byte {
	mf := `{"id":"` + id + `","name":"n","version":"1.0.0","author":"` + author + `","permissions":[]}`
	return map[string][]byte{"manifest.json": []byte(mf), "main.js": []byte(js)}
}

func TestInstallKeepsDataOnUpdate(t *testing.T) {
	e := newEnv(t, time.Second)
	if _, err := e.mgr.Install(authored("keepd", "me", "x")); err != nil {
		t.Fatal(err)
	}
	dp := filepath.Join(e.dir, "keepd", "data", "orders.csv")
	if err := os.MkdirAll(filepath.Dir(dp), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dp, []byte("1,2,3"), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = e.st.KVSet("keepd", "k", "v")
	_ = e.st.KVSet(kvSettings, "keepd", "{}")
	if _, err := e.mgr.Install(authored("keepd", "me", "y")); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(dp); err != nil || string(b) != "1,2,3" {
		t.Fatalf("data/ потеряна при обновлении: %q %v", b, err)
	}
	if b, _ := os.ReadFile(filepath.Join(e.dir, "keepd", "main.js")); string(b) != "y" {
		t.Fatal("код не обновлён")
	}
	if _, ok, _ := e.st.KVGet("keepd", "k"); !ok {
		t.Fatal("KV должен сохраниться при обновлении тем же автором")
	}
	if _, ok, _ := e.st.KVGet(kvSettings, "keepd"); !ok {
		t.Fatal("настройки должны сохраниться")
	}
}

func TestInstallAuthorChangeWipesData(t *testing.T) {
	e := newEnv(t, time.Second)
	if _, err := e.mgr.Install(authored("swap", "alice", "x")); err != nil {
		t.Fatal(err)
	}
	dp := filepath.Join(e.dir, "swap", "data", "secret.txt")
	_ = os.MkdirAll(filepath.Dir(dp), 0o700)
	_ = os.WriteFile(dp, []byte("s"), 0o600)
	_ = e.st.KVSet("swap", "k", "v")
	_ = e.st.KVSet(kvSettings, "swap", "{}")
	if _, err := e.mgr.Install(authored("swap", "mallory", "y")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dp); err == nil {
		t.Fatal("data/ прежнего автора перенесена")
	}
	if _, err := os.Stat(filepath.Join(e.dir, "swap", "data")); err == nil {
		t.Fatal("data/ не должна существовать")
	}
	if ks, _ := e.st.KVKeys("swap"); len(ks) != 0 {
		t.Fatalf("KV не очищен: %v", ks)
	}
	if _, ok, _ := e.st.KVGet(kvSettings, "swap"); ok {
		t.Fatal("настройки не очищены")
	}
}

func TestInstallRejectsDataDir(t *testing.T) {
	e := newEnv(t, time.Second)
	for _, p := range []string{"data/x.txt", "data/sub/y", "data"} {
		f := authored("dd", "a", "x")
		f[p] = []byte("evil")
		if _, err := e.mgr.Install(f); err == nil {
			t.Errorf("%s: ожидался отказ", p)
		}
	}
	f := authored("dd", "a", "x")
	f["database/x.txt"] = []byte("ok") // другая папка с похожим именем допустима
	if _, err := e.mgr.Install(f); err != nil {
		t.Fatal(err)
	}
}

func TestDeleteWipesSettingsAndKV(t *testing.T) {
	e := newEnv(t, time.Second)
	if _, err := e.mgr.Install(authored("wipe", "a", "x")); err != nil {
		t.Fatal(err)
	}
	_ = e.st.KVSet("wipe", "k", "v")
	_ = e.st.KVSet(kvSettings, "wipe", "{}")
	if err := e.mgr.Delete("wipe"); err != nil {
		t.Fatal(err)
	}
	if ks, _ := e.st.KVKeys("wipe"); len(ks) != 0 {
		t.Fatalf("KV остался: %v", ks)
	}
	if _, ok, _ := e.st.KVGet(kvSettings, "wipe"); ok {
		t.Fatal("настройки остались")
	}
}
