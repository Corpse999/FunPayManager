package node

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"funpay-manager/internal/nodeapi"
)

func newUpdates(t *testing.T, helper bool) (*updates, *time.Time) {
	t.Helper()
	now := time.Unix(1_800_000_000, 0)
	u := &updates{dir: t.TempDir(), now: func() time.Time { return now }}
	for _, d := range []string{"in", "out"} {
		if err := os.Mkdir(filepath.Join(u.dir, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if helper {
		putFile(t, u, "out/helper", "1\n")
	}
	return u, &now
}

func putFile(t *testing.T, u *updates, name, text string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(u.dir, name), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func helperSays(t *testing.T, u *updates, state, errText string, requested, updated int64) {
	t.Helper()
	putFile(t, u, "out/status.json", fmt.Sprintf(
		`{"state":%q,"step":"start","version":"0.3.1","from":"0.3.0","error":%q,"requested_at":%d,"updated_at":%d}`, state, errText, requested, updated))
}

func wantState(t *testing.T, u *updates, state string) nodeapi.UpdateStatus {
	t.Helper()
	st := u.status()
	if st.State != state {
		t.Fatalf("состояние %+v, нужно %s", st, state)
	}
	return st
}

func TestUpdateWithoutHelper(t *testing.T) {
	u, _ := newUpdates(t, false)
	if st := u.status(); st.Supported || st.Reason == "" {
		t.Fatalf("без помощника: %+v", st)
	}
	if err := u.request("0.3.1"); err == nil {
		t.Fatal("запрос без помощника принят")
	}
	if _, err := os.Stat(u.requestPath()); err == nil {
		t.Fatal("запрос записан: он сработал бы после установки помощника")
	}
}

func TestUpdateRequest(t *testing.T) {
	u, now := newUpdates(t, true)
	wantState(t, u, nodeapi.UpdateIdle)
	for _, bad := range []string{"", "latest", "v0.3.1", "0.3", "0.3.1 1", "0.3.1\n", "../0.3.1", "evil/x:0.3.1", "0.3.1-" + strings.Repeat("a", 64), nodeapi.Version} {
		if err := u.request(bad); err == nil {
			t.Errorf("версия %q принята", bad)
		}
	}
	if err := u.request("0.3.1-beta"); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(u.requestPath()); string(b) != "0.3.1-beta 1800000000\n" {
		t.Fatalf("запрос %q", b)
	}
	if st := wantState(t, u, nodeapi.UpdateWaiting); st.Version != "0.3.1-beta" {
		t.Fatalf("%+v", st)
	}
	if err := u.request("0.3.2"); err != errUpdateBusy {
		t.Fatalf("второй запрос: %v", err)
	}
	// Статус прошлого обновления не выдаётся за ответ на новый запрос.
	helperSays(t, u, "done", "", now.Unix()-1000, now.Unix()-900)
	wantState(t, u, nodeapi.UpdateWaiting)
	helperSays(t, u, "running", "", now.Unix(), now.Unix())
	wantState(t, u, nodeapi.UpdateRunning)
	if err := u.request("0.3.2"); err != errUpdateBusy {
		t.Fatalf("запрос во время обновления: %v", err)
	}
	helperSays(t, u, "failed", "Не удалось скачать", now.Unix(), now.Unix())
	if st := wantState(t, u, nodeapi.UpdateFailed); st.Error != "Не удалось скачать" || st.UpdatedAt != now.UnixMilli() {
		t.Fatalf("%+v", st)
	}
	if err := os.Remove(u.requestPath()); err != nil {
		t.Fatal(err)
	}
	*now = now.Add(time.Second)
	if err := u.request("0.3.2"); err != nil {
		t.Fatalf("после неудачи можно пробовать снова: %v", err)
	}
}

// Помощник не работает: запрос не должен сработать сам через неделю.
func TestUpdateHelperSilent(t *testing.T) {
	u, now := newUpdates(t, true)
	if err := u.request("0.3.1"); err != nil {
		t.Fatal(err)
	}
	*now = now.Add(updatePickup)
	if st := wantState(t, u, nodeapi.UpdateFailed); st.Error == "" || st.Version != "0.3.1" {
		t.Fatalf("%+v", st)
	}
	if _, err := os.Stat(u.requestPath()); err == nil {
		t.Fatal("запрос не убран")
	}
	wantState(t, u, nodeapi.UpdateFailed)
	if err := u.request("0.3.1"); err != nil {
		t.Fatal(err)
	}
	wantState(t, u, nodeapi.UpdateWaiting)
}

// Помощник забрал запрос, но статус появился поздно: обновление идёт, второй запрос принимать нельзя.
func TestUpdateHelperLate(t *testing.T) {
	u, now := newUpdates(t, true)
	take := func() {
		if err := os.Remove(u.requestPath()); err != nil {
			t.Fatal(err)
		}
	}
	if err := u.request("0.3.1"); err != nil {
		t.Fatal(err)
	}
	sent := now.Unix()
	take()
	*now = now.Add(updatePickup + time.Second)
	wantState(t, u, nodeapi.UpdateWaiting)
	*now = now.Add(updateTaken)
	wantState(t, u, nodeapi.UpdateFailed)
	helperSays(t, u, "running", "", sent, now.Unix())
	wantState(t, u, nodeapi.UpdateRunning)
	if err := u.request("0.3.2"); err != errUpdateBusy {
		t.Fatalf("второй запрос: %v", err)
	}
}

// Остаток от прежней (возможно, взломанной) ноды не должен увести запись в другой файл или сломать кнопку.
func TestUpdateLeftoverTmp(t *testing.T) {
	for _, kind := range []string{"ссылка", "каталог"} {
		t.Run(kind, func(t *testing.T) {
			u, _ := newUpdates(t, true)
			victim := filepath.Join(t.TempDir(), "vault.dat")
			if err := os.WriteFile(victim, []byte("vault"), 0o600); err != nil {
				t.Fatal(err)
			}
			tmp := u.requestPath() + ".tmp"
			if kind == "ссылка" {
				if err := os.Symlink(victim, tmp); err != nil {
					t.Skipf("ссылки недоступны: %v", err)
				}
			} else if err := os.MkdirAll(filepath.Join(tmp, "x"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := u.request("0.3.1"); err != nil {
				t.Fatal(err)
			}
			if b, _ := os.ReadFile(victim); string(b) != "vault" {
				t.Fatalf("затёрт чужой файл: %q", b)
			}
			if fi, err := os.Lstat(u.requestPath()); err != nil || !fi.Mode().IsRegular() {
				t.Fatalf("запрос: %v %v", fi, err)
			}
		})
	}
}

func TestUpdateBadStatusFile(t *testing.T) {
	u, now := newUpdates(t, true)
	for _, s := range []string{"", "{", "[]", `{"state":"x"}`, `{"state":"done","error":"` + strings.Repeat("я", maxUpdateFile) + `"}`} {
		putFile(t, u, "out/status.json", s)
		wantState(t, u, nodeapi.UpdateIdle)
	}
	helperSays(t, u, "running", "", 1, now.Add(-2*updateStale).Unix())
	if st := wantState(t, u, nodeapi.UpdateFailed); st.Error == "" {
		t.Fatal("нет причины")
	}
}

func TestUpdateOverAPI(t *testing.T) {
	n := newTestNode(t)
	var st nodeapi.UpdateStatus
	n.ok(nodeapi.MNodeUpdateStatus, nil, &st)
	if st.Supported || st.Current != nodeapi.Version {
		t.Fatalf("%+v", st)
	}
	if code, cr := n.call(nodeapi.MNodeUpdate, nodeapi.UpdateParams{Version: "0.3.1"}); code != 200 || cr.Error != errUpdateHelper.Error() {
		t.Fatalf("%d %q", code, cr.Error)
	}
	if code, cr := n.call("node.unknown", nil); code != 400 || !strings.HasPrefix(cr.Error, nodeapi.UnknownMethodText) {
		t.Fatalf("%d %q", code, cr.Error)
	}
}
