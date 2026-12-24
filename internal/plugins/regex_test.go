package plugins

import (
	"strings"
	"testing"
	"time"
)

// Тяжёлое регулярное выражение не должно навсегда занимать поток плагина: прерывание JS-движка поиск не останавливает.
func TestSlowRegexDoesNotHangPlugin(t *testing.T) {
	e := newEnv(t, 5*time.Second)
	e.install("re", `
		fpm.on("message", function (ev) {
			if (ev.data.text === "ping") { fpm.log.info("pong"); return; }
			var r;
			try { r = String(/^(?!x)(\d+)+$/.test(ev.data.text)); } catch (e) { r = "исключение " + e; }
			fpm.log.info("итог: " + r);
		});`, "events")
	send := func(text string) {
		e.mgr.Dispatch(Event{Type: "message", AccountID: "acc1", Data: map[string]any{"text": text}})
	}
	send("12345")
	e.waitLog("re", "итог: true")
	send(strings.Repeat("1", 45) + "!")
	send("ping")
	e.waitLog("re", "pong")
	t.Log(e.logs("re"))
}
