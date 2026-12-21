package panel

import (
	"encoding/json"
	"strings"
	"testing"

	"funpay-manager/internal/core"
	"funpay-manager/internal/nodeapi"
)

func TestTrimLogsKeepsActionsAndApp(t *testing.T) {
	var l []LogEntry
	for i := 0; i < 50; i++ {
		l = append(l, LogEntry{ID: int64(100 - i), Source: "plugin:spam"})
	}
	l = append(l, LogEntry{ID: 9, Source: "action:spam"}, LogEntry{ID: 8, Source: "action:spam"},
		LogEntry{ID: 7, Source: "action:spam"}, LogEntry{ID: 6, Source: "action:spam"}, LogEntry{ID: 1, Source: "core"})
	out := trimLogs(l, 9)
	if len(out) != 9 || out[0].ID != 100 || out[4].ID != 9 || out[7].ID != 6 || out[8].Source != "core" {
		t.Fatalf("%+v", out)
	}
	if n := len(trimLogs(l, 100)); n != len(l) {
		t.Fatalf("короткий список изменён: %d", n)
	}
}

// Если журнал сервера получить не удалось, это видно, а записи других серверов остаются.
func TestRecentLogsShowsServerFailure(t *testing.T) {
	e := newEnv(t)
	n1, n2 := e.addNode("A"), e.addNode("B")
	e.waitOnline(n1)
	e.waitOnline(n2)
	n1.handle(nodeapi.MLogsRecent, func(json.RawMessage) (any, string) { return nil, "сбой" })
	n2.handle(nodeapi.MLogsRecent, func(json.RawMessage) (any, string) {
		return []core.LogDTO{{ID: 5, TS: 200, Message: "ok"}}, ""
	})
	l, err := e.p.RecentLogs(bg, 10)
	if err != nil || len(l) != 2 || l[0].ServerName != "A" || !strings.Contains(l[0].Message, "сбой") || l[1].Message != "ok" {
		t.Fatalf("%+v %v", l, err)
	}
}

// Исходные значения полей доходят до ноды: без них проверка конфликта молча отключилась бы.
func TestSaveLotPassesBase(t *testing.T) {
	e := newEnv(t)
	n := e.addNode("A")
	n.setAccounts("a1")
	e.waitOnline(n)
	var got nodeapi.LotSaveParams
	n.handle(nodeapi.MLotsSave, func(p json.RawMessage) (any, string) {
		_ = json.Unmarshal(p, &got)
		return core.SaveLotResult{OK: true}, ""
	})
	if _, err := e.p.SaveLot(bg, "a1", 5, 0, map[string]any{"price": "2"}, map[string]any{"price": "1"}); err != nil {
		t.Fatal(err)
	}
	if got.LotID != 5 || got.Values["price"] != "2" || got.Base["price"] != "1" {
		t.Fatalf("%+v", got)
	}
}
