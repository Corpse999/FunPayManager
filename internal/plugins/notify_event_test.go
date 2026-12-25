package plugins

import (
	"testing"
	"time"
)

// Уведомление плагина получают остальные плагины, но не он сам: иначе он отвечал бы на собственные уведомления.
func TestPluginNotifyEvent(t *testing.T) {
	e := newEnv(t, 2*time.Second)
	const listen = `fpm.on("plugin_notify", function(ev){ fpm.log.info("got " + JSON.stringify([ev.accountId, ev.data])) });`
	e.install("listener", listen, PermEvents)
	e.write("sender", `{"id":"sender","name":"s","version":"1","permissions":["events","ui"],"settings":[{"key":"token","label":"t","type":"secret"}]}`,
		listen+`fpm.on("order", function(){ fpm.ui.notify("зовёт продавца " + fpm.settings.get("token")) });`)
	e.mgr.Scan()
	if err := e.mgr.SetSettings("sender", map[string]any{"token": "секрет-123"}); err != nil {
		t.Fatal(err)
	}
	if err := e.mgr.Enable("sender"); err != nil {
		t.Fatal(err)
	}
	e.mgr.Dispatch(Event{Type: "order", AccountID: "acc1"})
	e.waitLog("listener", `got ["",{"pluginId":"sender","text":"зовёт продавца ***"}]`)
	time.Sleep(100 * time.Millisecond)
	if e.hasLog("sender", "got") {
		t.Fatalf("плагин получил своё уведомление: %v", e.logs("sender"))
	}
}

func TestEventAccountNames(t *testing.T) {
	e := newEnv(t, 2*time.Second)
	e.install("p", `fpm.on("message", function(ev){ fpm.log.info("от " + ev.accountId + "|" + ev.accountName + "|" + ev.username) });`, PermEvents)
	e.mgr.Dispatch(Event{Type: "message", AccountID: "acc1", AccountName: "Основной", Username: "Seller", Data: map[string]any{}})
	e.waitLog("p", "от acc1|Основной|Seller")
}

// Значение с пробелами по краям плагин обычно обрезает: маскируются оба вида.
func TestTrimmedSecretHidden(t *testing.T) {
	e := newEnv(t, 2*time.Second)
	e.write("p", `{"id":"p","name":"p","version":"1","permissions":["events"],"settings":[{"key":"token","label":"t","type":"secret"}]}`,
		`fpm.on("order", function(){ fpm.log.info("ключ=" + fpm.settings.get("token").trim() + ".") });`)
	e.mgr.Scan()
	if err := e.mgr.SetSettings("p", map[string]any{"token": " секрет-123 "}); err != nil {
		t.Fatal(err)
	}
	if err := e.mgr.Enable("p"); err != nil {
		t.Fatal(err)
	}
	e.mgr.Dispatch(Event{Type: "order", AccountID: "acc1"})
	e.waitLog("p", "ключ=***.")
	// длинную запись процесс плагина обрезает сам: часть секрета на границе уйти не должна
	e.write("long", `{"id":"long","name":"p","version":"1","permissions":["events"],"settings":[{"key":"token","label":"t","type":"secret"}]}`,
		`fpm.on("order", function(){ fpm.log.info("начало" + "x".repeat(1980) + fpm.settings.get("token").trim()) });`)
	e.mgr.Scan()
	if err := e.mgr.SetSettings("long", map[string]any{"token": " секрет-123 "}); err != nil {
		t.Fatal(err)
	}
	if err := e.mgr.Enable("long"); err != nil {
		t.Fatal(err)
	}
	e.mgr.Dispatch(Event{Type: "order", AccountID: "acc1"})
	e.waitLog("long", "начало")
	if e.hasLog("long", "xсе") {
		t.Fatal("часть секрета попала в журнал")
	}
}
