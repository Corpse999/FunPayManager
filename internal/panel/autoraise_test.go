package panel

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"funpay-manager/internal/core"
	"funpay-manager/internal/nodeapi"
)

func TestAutoRaise(t *testing.T) {
	e := newEnv(t)
	n := e.addNode("n1")
	n.setAccounts("a1")
	e.waitOnline(n)
	ctx := context.Background()

	// Нода прежней версии: тумблер недоступен, но вкладка «Лоты» работает.
	old := func(json.RawMessage) (any, string) { return nil, nodeapi.UnknownMethodText }
	n.handle(nodeapi.MLotsAutoRaise, old)
	n.handle(nodeapi.MLotsSetAutoRaise, old)
	if d, err := e.p.AutoRaise(ctx, "a1"); err != nil || d.Supported {
		t.Fatalf("старая нода: %+v %v", d, err)
	}
	if _, err := e.p.SetAutoRaise(ctx, "a1", true); !errors.Is(err, errOldNode) {
		t.Fatalf("старая нода: %v", err)
	}

	n.handle(nodeapi.MLotsAutoRaise, func(json.RawMessage) (any, string) {
		return core.AutoRaiseDTO{Enabled: true, NextAt: 5, Error: "\x1b[31m" + strings.Repeat("я", 5000)}, ""
	})
	d, err := e.p.AutoRaise(ctx, "a1")
	if err != nil || !d.Supported || !d.Enabled || d.NextAt != 5 || strings.Contains(d.Error, "\x1b") || len([]rune(d.Error)) > maxAppErrRunes+1 {
		t.Fatalf("%+v %v", d, err)
	}
	n.handle(nodeapi.MLotsSetAutoRaise, func(json.RawMessage) (any, string) { return core.AutoRaiseDTO{Enabled: true}, "" })
	if d, err := e.p.SetAutoRaise(ctx, "a1", true); err != nil || !d.Enabled || !d.Supported {
		t.Fatalf("%+v %v", d, err)
	}
	calls := n.callsOf(nodeapi.MLotsSetAutoRaise)
	if got := string(calls[len(calls)-1].Params); got != `{"account_id":"a1","enabled":true}` {
		t.Fatalf("параметры %s", got)
	}
	n.handle(nodeapi.MLotsAutoRaise, func(json.RawMessage) (any, string) { return nil, "Аккаунт не найден" })
	if _, err := e.p.AutoRaise(ctx, "a1"); err == nil || err.Error() != "Аккаунт не найден" {
		t.Fatalf("ошибка ноды: %v", err)
	}
}
