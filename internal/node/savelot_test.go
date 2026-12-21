package node

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"funpay-manager/internal/accounts"
	"funpay-manager/internal/core"
	"funpay-manager/internal/nodeapi"
)

// Исходные значения из запроса доходят до core: устаревшая правка возвращает конфликт и на сайт не уходит.
func TestSaveLotConflictOverAPI(t *testing.T) {
	saved := make(chan struct{}, 10)
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := map[string]string{"/": "init_ok.html", "/runner/": "runner_chats.json", "/lots/offerEdit": "offer_edit.html",
			"/lots/offerSave": "offer_save_ok.json"}[r.URL.Path]
		if name == "" {
			http.NotFound(w, r)
			return
		}
		if r.URL.Path == "/lots/offerSave" {
			saved <- struct{}{}
		}
		b, _ := os.ReadFile(filepath.Join("..", "funpay", "testdata", name))
		_, _ = w.Write(b)
	}))
	defer site.Close()
	n := newTestNodeAt(t, site.URL)
	var acc accounts.Public
	n.ok(nodeapi.MAccountsAdd, core.AccountInput{Name: "a", GoldenKey: "abcdef0123456789abcdef01", Enabled: true}, &acc)
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		var st []core.AccountStatus
		n.ok(nodeapi.MAccountsStatuses, nil, &st)
		if len(st) == 1 && st[0].State == core.StateOnline {
			break
		}
		if time.Now().After(end) {
			t.Fatalf("%+v", st)
		}
	}
	p := nodeapi.LotSaveParams{AccountID: acc.ID, LotID: 900001, Values: map[string]any{"amount": "9"}, Base: map[string]any{"amount": "7"}}
	var res core.SaveLotResult
	n.ok(nodeapi.MLotsSave, p, &res)
	if res.OK || res.FieldErrors["amount"] == "" || len(saved) != 0 {
		t.Fatalf("%+v, отправок %d", res, len(saved))
	}
	p.Base["amount"] = "5" // на сайте 5: правка свежая
	res = core.SaveLotResult{}
	n.ok(nodeapi.MLotsSave, p, &res)
	if !res.OK || len(saved) != 1 {
		t.Fatalf("%+v, отправок %d", res, len(saved))
	}
}
