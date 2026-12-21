package store

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

func open(t *testing.T) (*Store, string) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "db.sqlite")
	s, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s, p
}

func TestMigrationsAndWAL(t *testing.T) {
	s, p := open(t)
	if v, _ := s.UserVersion(); v != len(migrations) {
		t.Fatalf("version %d", v)
	}
	var mode string
	if err := s.db.QueryRow("PRAGMA journal_mode").Scan(&mode); err != nil || mode != "wal" {
		t.Fatalf("mode=%q err=%v", mode, err)
	}
	s.Close()
	s2, err := Open(p) // повторное открытие не ломает миграции
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
}

func TestKV(t *testing.T) {
	s, _ := open(t)
	if _, ok, _ := s.KVGet("p", "k"); ok {
		t.Fatal("не должно быть")
	}
	_ = s.KVSet("p", "k", "v1")
	_ = s.KVSet("p", "k", "v2")
	_ = s.KVSet("q", "k", "other")
	v, ok, _ := s.KVGet("p", "k")
	if !ok || v != "v2" {
		t.Fatal(v)
	}
	keys, _ := s.KVKeys("p")
	if len(keys) != 1 {
		t.Fatal(keys)
	}
	_ = s.KVDelete("p", "k")
	if _, ok, _ := s.KVGet("p", "k"); ok {
		t.Fatal("удалён")
	}
	if v, _, _ := s.KVGet("q", "k"); v != "other" {
		t.Fatal("изоляция плагинов")
	}
	// SQL-инъекция в значениях безвредна
	_ = s.KVSet("p'; DROP TABLE plugin_kv;--", "k", "v")
	if _, ok, _ := s.KVGet("q", "k"); !ok {
		t.Fatal("таблица пострадала")
	}
}

func TestKVSetLimited(t *testing.T) {
	s, _ := open(t)
	for i := 0; i < 3; i++ {
		if err := s.KVSetLimited("p", fmt.Sprint(i), "v", 3); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.KVSetLimited("p", "new", "v", 3); err == nil {
		t.Fatal("ожидался отказ")
	}
	if err := s.KVSetLimited("p", "1", "upd", 3); err != nil {
		t.Fatal(err)
	}
}

func TestTemplates(t *testing.T) {
	s, _ := open(t)
	tp, err := s.AddTemplate("hi", "Привет")
	if err != nil || tp.ID == 0 {
		t.Fatal(err)
	}
	if err := s.UpdateTemplate(tp.ID, "hi2", "x"); err != nil {
		t.Fatal(err)
	}
	l, _ := s.ListTemplates()
	if len(l) != 1 || l[0].Title != "hi2" {
		t.Fatal(l)
	}
	if err := s.DeleteTemplate(tp.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteTemplate(tp.ID); err != ErrNotFound {
		t.Fatal(err)
	}
}

func TestLogRotation(t *testing.T) {
	s, _ := open(t)
	for i := 0; i < EventLogLimit+50; i++ {
		if err := s.AppendLog("a", "info", "src", fmt.Sprint("m", i)); err != nil {
			t.Fatal(err)
		}
	}
	n, _ := s.LogCount()
	if n != EventLogLimit {
		t.Fatalf("count=%d", n)
	}
	l, _ := s.RecentLogs(1)
	if l[0].Message != fmt.Sprint("m", EventLogLimit+49) {
		t.Fatal(l[0])
	}
}

func TestPluginLogsCannotEvictAppLogs(t *testing.T) {
	s, _ := open(t)
	for i := 0; i < 100; i++ {
		_ = s.AppendLog("", "info", "app", fmt.Sprint("app", i))
	}
	for i := 0; i < PluginLogLimit+500; i++ {
		_ = s.AppendLog("", "info", PluginSourcePrefix+"spam", "x")
	}
	n, _ := s.LogCount()
	if n != 100+PluginLogLimit {
		t.Fatalf("count=%d", n)
	}
	var apps int
	ls, _ := s.RecentLogs(0)
	for _, l := range ls {
		if l.Source == "app" {
			apps++
		}
	}
	if apps != 100 {
		t.Fatalf("записи приложения вытеснены: %d", apps)
	}
}

func TestClearLogs(t *testing.T) {
	s, _ := open(t)
	for i := 0; i < 3; i++ {
		_ = s.AppendLog("", "info", "app", fmt.Sprint("m", i))
	}
	if err := s.ClearLogs(); err != nil {
		t.Fatal(err)
	}
	if n, _ := s.LogCount(); n != 0 {
		t.Fatalf("count=%d", n)
	}
	if err := s.AppendLog("", "info", "app", "после очистки"); err != nil {
		t.Fatal(err)
	}
	if n, _ := s.LogCount(); n != 1 {
		t.Fatalf("count=%d", n)
	}
}

// KVPurge удаляет все ключи плагина и перечисленные служебные пары одной транзакцией:
// при сбое любого удаления не удаляется ничего.
func TestKVPurge(t *testing.T) {
	s, _ := open(t)
	seed := func() {
		for _, kv := range [][3]string{
			{"p", "a", "1"}, {"p", "b", "2"}, {"sys:settings", "p", "{}"}, {"sys:enabled", "p", "1"},
			{"q", "a", "keep"}, {"sys:settings", "q", "keep"},
		} {
			if err := s.KVSet(kv[0], kv[1], kv[2]); err != nil {
				t.Fatal(err)
			}
		}
	}
	has := func(pid, key string) bool {
		_, ok, err := s.KVGet(pid, key)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	seed()
	if err := s.KVPurge("p", [2]string{"sys:settings", "p"}, [2]string{"sys:enabled", "p"}); err != nil {
		t.Fatal(err)
	}
	if has("p", "a") || has("p", "b") || has("sys:settings", "p") || has("sys:enabled", "p") {
		t.Fatal("данные плагина p не удалены")
	}
	if !has("q", "a") || !has("sys:settings", "q") {
		t.Fatal("удалены данные другого плагина")
	}

	// сбой на удалении служебной пары: удаление ключей плагина должно откатиться
	seed()
	if _, err := s.db.Exec(`CREATE TRIGGER fail_purge BEFORE DELETE ON plugin_kv
		WHEN OLD.plugin_id='sys:enabled' BEGIN SELECT RAISE(ABORT, 'test'); END`); err != nil {
		t.Fatal(err)
	}
	if err := s.KVPurge("p", [2]string{"sys:settings", "p"}, [2]string{"sys:enabled", "p"}); err == nil {
		t.Fatal("ожидалась ошибка")
	}
	if !has("p", "a") || !has("p", "b") || !has("sys:settings", "p") || !has("sys:enabled", "p") {
		t.Fatal("частичное удаление: транзакция не откатилась")
	}
}

// Шум плагина не вытесняет ни записи о его действиях, ни сообщения других плагинов и не скрывает их в выдаче.
func TestPluginNoiseKeepsActionsAndOthers(t *testing.T) {
	s, _ := open(t)
	_ = s.AppendLog("a", "info", ActionSourcePrefix+"spam", "отправил сообщение")
	_ = s.AppendLog("", "info", PluginSourcePrefix+"other", "важное")
	for i := 0; i < PluginLogLimit+100; i++ {
		_ = s.AppendLog("", "info", PluginSourcePrefix+"spam", "x")
	}
	find := func(ls []LogEntry, source string) bool {
		for _, l := range ls {
			if l.Source == source {
				return true
			}
		}
		return false
	}
	all, err := s.RecentLogs(0)
	if err != nil || len(all) != PluginLogLimit+1 {
		t.Fatalf("%d %v", len(all), err)
	}
	if !find(all, ActionSourcePrefix+"spam") || !find(all, PluginSourcePrefix+"other") {
		t.Fatal("записи вытеснены шумом")
	}
	few, err := s.RecentLogs(100)
	if err != nil || len(few) != 100 || !find(few, ActionSourcePrefix+"spam") || !find(few, PluginSourcePrefix+"other") {
		t.Fatalf("запись не видна среди последних записей: %d %v", len(few), err)
	}
	for i := 1; i < len(few); i++ {
		if few[i].ID >= few[i-1].ID {
			t.Fatal("нарушен порядок: новые первыми")
		}
	}
}

// Множество действий одного плагина не скрывает записи приложения; огромные старые записи отдаются обрезанными.
func TestRecentLogsSharesAndClips(t *testing.T) {
	s, _ := open(t)
	_ = s.AppendLog("", "error", "core", strings.Repeat("я", 100000))
	for i := 0; i < 300; i++ {
		_ = s.AppendLog("", "info", ActionSourcePrefix+"spam", "x")
	}
	ls, err := s.RecentLogs(90)
	if err != nil || len(ls) != 90 {
		t.Fatalf("%d %v", len(ls), err)
	}
	if l := ls[len(ls)-1]; l.Source != "core" || len([]rune(l.Message)) != maxShownMessage {
		t.Fatalf("%s: %d символов", l.Source, len([]rune(l.Message)))
	}
}

// Записи приложения не вытесняют действия и сообщения плагинов, даже когда журнал полон.
func TestAppLogsKeepPluginRecords(t *testing.T) {
	s, _ := open(t)
	_ = s.AppendLog("", "info", ActionSourcePrefix+"good", "x")
	_ = s.AppendLog("", "info", PluginSourcePrefix+"other", "x")
	for i := 0; i < EventLogLimit+20; i++ {
		_ = s.AppendLog("", "info", "core", "x")
	}
	if n, _ := s.LogCount(); n != EventLogLimit+2 {
		t.Fatalf("записей %d", n)
	}
}
