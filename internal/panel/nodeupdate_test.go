package panel

import (
	"context"
	"encoding/json"
	"os/exec"
	"strings"
	"testing"
	"time"

	"funpay-manager/internal/core"
	"funpay-manager/internal/nodeapi"
)

func TestNodeUpdateCalls(t *testing.T) {
	e := newEnv(t)
	n := e.addNode("n1")
	e.waitOnline(n)
	ctx := context.Background()

	// Нода прежней версии не знает метода: это подсказка, а не ошибка.
	n.handle(nodeapi.MNodeUpdateStatus, func(json.RawMessage) (any, string) {
		return nil, nodeapi.UnknownMethodText + ": " + nodeapi.MNodeUpdateStatus
	})
	st, err := e.p.NodeUpdateStatus(ctx, n.id)
	if err != nil || st.Supported || st.Reason == "" || st.Current != "test-1" {
		t.Fatalf("старая нода: %+v %v", st, err)
	}

	n.handle(nodeapi.MNodeUpdateStatus, func(json.RawMessage) (any, string) {
		return nodeapi.UpdateStatus{Supported: true, State: "failed", Error: "\x1b[31m" + strings.Repeat("я", 5000), Version: strings.Repeat("1", 5000)}, ""
	})
	st, err = e.p.NodeUpdateStatus(ctx, n.id)
	if err != nil || !st.Supported || strings.Contains(st.Error, "\x1b") || len([]rune(st.Error)) > maxAppErrRunes+1 || len(st.Version) > 70 {
		t.Fatalf("тексты ноды не ограничены: %v %v", st, err)
	}

	// По состоянию и шагу интерфейс выбирает тексты: незнакомые значения до него не доходят.
	n.handle(nodeapi.MNodeUpdateStatus, func(json.RawMessage) (any, string) {
		return nodeapi.UpdateStatus{Supported: true, State: "__proto__", Step: "__proto__"}, ""
	})
	if st, err = e.p.NodeUpdateStatus(ctx, n.id); err != nil || st.State != nodeapi.UpdateIdle || st.Step != "" {
		t.Fatalf("%+v %v", st, err)
	}

	n.handle(nodeapi.MNodeUpdate, func(json.RawMessage) (any, string) { return nil, "" })
	for _, bad := range []string{"", "latest", "v1.2.3", "1.2.3 x", "x:1.2.3"} {
		if e.p.StartNodeUpdate(ctx, n.id, bad) == nil {
			t.Errorf("версия %q отправлена", bad)
		}
	}
	if err := e.p.StartNodeUpdate(ctx, n.id, "0.3.1-beta"); err != nil {
		t.Fatal(err)
	}
	if c := n.callsOf(nodeapi.MNodeUpdate); len(c) != 1 || string(c[0].Params) != `{"version":"0.3.1-beta"}` {
		t.Fatalf("вызовы %v", c)
	}
	if _, err := e.p.NodeUpdateStatus(ctx, "нет"); err == nil {
		t.Fatal("неизвестный сервер")
	}
	if s, err := e.p.Server(n.id); err != nil || s.Name != "n1" {
		t.Fatalf("%+v %v", s, err)
	}
}

// На экране пароля обновить ноду нельзя.
func TestNodeUpdateLocked(t *testing.T) {
	clk := &fakeClock{now: instant{mono: int64(time.Hour), wall: 1_800_000_000_000_000_000}}
	e := newEnvWith(t, func(c *Config) { c.clock = clk.read; c.IdleCheck = time.Hour })
	n := e.addNode("n1")
	e.waitOnline(n)
	st := defaultSettings()
	st.AutoLockMinutes = 1
	if err := e.p.SetSettings(st); err != nil {
		t.Fatal(err)
	}
	clk.add(2 * time.Minute)
	if err := e.p.StartNodeUpdate(context.Background(), n.id, "0.3.1"); err != core.ErrLocked {
		t.Fatalf("обновление с экрана пароля: %v", err)
	}
	if _, err := e.p.NodeUpdateStatus(context.Background(), n.id); err != core.ErrLocked {
		t.Fatalf("статус с экрана пароля: %v", err)
	}
	if c := n.callsOf(nodeapi.MNodeUpdate); len(c) != 0 {
		t.Fatal("запрос ушёл на ноду")
	}
}

// Помощник попадает на сервер внутри установщика целиком.
func TestInstallCommandHelper(t *testing.T) {
	old := NodeImage
	t.Cleanup(func() { NodeImage = old })
	NodeImage = "ghcr.io/corpse999/funpay-manager-node:1.2.3"
	script := unpackInstall(t, installCommand())
	_, rest, ok := strings.Cut(script, "cat <<'"+helperEOF+"'\n")
	helper, _, ok2 := strings.Cut(rest, "\n"+helperEOF+"\n")
	if !ok || !ok2 || helper != strings.TrimRight(strings.ReplaceAll(nodeUpdateScript, "\r\n", "\n"), "\n") {
		t.Fatal("помощник вставлен не полностью")
	}
	if len(installCommand()) > 60000 {
		t.Fatalf("команда установки слишком длинная для вставки: %d", len(installCommand()))
	}
	if bash, err := exec.LookPath("bash"); err == nil {
		c := exec.Command(bash, "-n")
		c.Stdin = strings.NewReader(helper)
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("bash -n: %v\n%s", err, out)
		}
	}
	if c := composeText(); !strings.Contains(c, "- ./update/in:/update/in:z\n") || !strings.Contains(c, "- ./update/out:/update/out:ro,z\n") {
		t.Fatal("каталоги обновления не смонтированы или статус доступен ноде на запись")
	}
}
