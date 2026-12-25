package plugins

import (
	"context"
	"encoding/json"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"funpay-manager/internal/accounts"
	"funpay-manager/internal/store"
)

func TestMain(m *testing.M) {
	if mode := os.Getenv("FPM_TEST_EVIL"); mode != "" {
		evilChild(mode)
		return
	}
	MaybeRunHost() // тестовый бинарник, запущенный с HostFlag, ведёт себя как хост плагина
	os.Exit(m.Run())
}

type fakeHost struct {
	mu       sync.Mutex
	sent     []string
	panicAcc bool
	sendErr  error
	sentBy   []string
	chatList []map[string]any          // если задан, Chats возвращает его
	reviews  []string                  // ответы на отзывы: "acc|order|text"
	orderRev map[string]map[string]any // отзывы по номеру заказа для OrderReview
	// задержки ответа сайта: sendWait получает номер отправки с нуля
	sendWait  func(n int) time.Duration
	chatsWait time.Duration
	tries     int // вызовов SendMessage, включая неудачные
	// сбои сайта при ответе на отзыв: получают номер вызова с нуля, ошибка заменяет обычный результат
	onReview func(n int) error
	onReply  func(n int) error
	reads    int // вызовов OrderReview
	replies  int // вызовов ReplyReview
}

func (h *fakeHost) Accounts() []accounts.Public {
	if h.panicAcc {
		panic("boom in host")
	}
	return []accounts.Public{{ID: "acc1", Name: "main", Enabled: true}}
}
func (h *fakeHost) SendMessage(ctx context.Context, accountID string, chatID int64, text string) error {
	h.mu.Lock()
	n, wait := h.tries, h.sendWait
	h.tries++
	h.mu.Unlock()
	if wait != nil {
		time.Sleep(wait(n))
	}
	if h.sendErr != nil {
		return h.sendErr
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	id, _ := PluginIDFromContext(ctx)
	h.sentBy = append(h.sentBy, id)
	h.sent = append(h.sent, accountID+"|"+itoa(chatID)+"|"+text)
	return nil
}
func (h *fakeHost) ReplyReview(ctx context.Context, accountID, orderID, text string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.replies++
	if h.onReply != nil {
		if err := h.onReply(h.replies - 1); err != nil {
			return err
		}
	}
	h.reviews = append(h.reviews, accountID+"|"+orderID+"|"+text)
	return nil
}
func (h *fakeHost) OrderReview(ctx context.Context, accountID, orderID string) (any, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.reads++
	if h.onReview != nil {
		if err := h.onReview(h.reads - 1); err != nil {
			return nil, err
		}
	}
	if r, ok := h.orderRev[orderID]; ok {
		return r, nil
	}
	return map[string]any{"exists": false, "stars": 0, "text": "", "hasReply": false}, nil
}
func (h *fakeHost) reviewList() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.reviews...)
}
func (h *fakeHost) Chats(ctx context.Context, accountID string) (any, error) {
	h.mu.Lock()
	wait := h.chatsWait
	h.mu.Unlock()
	time.Sleep(wait)
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.chatList != nil {
		return h.chatList, nil
	}
	return []map[string]any{{"id": 1, "name": "buyer"}}, nil
}
func (h *fakeHost) Lots(ctx context.Context, accountID string) (any, error) {
	return []map[string]any{{"id": 5, "title": "lot"}}, nil
}
func (h *fakeHost) sentList() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.sent...)
}

func itoa(n int64) string {
	b, _ := json.Marshal(n)
	return string(b)
}

type env struct {
	t    *testing.T
	dir  string
	st   *store.Store
	host *fakeHost
	mgr  *Manager
	ui   chan UIEvent
}

func newEnv(t *testing.T, timeout time.Duration, mods ...func(*Options)) *env {
	t.Helper()
	tmp := t.TempDir()
	st, err := store.Open(filepath.Join(tmp, "db.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	e := &env{t: t, dir: filepath.Join(tmp, "plugins"), st: st, host: &fakeHost{}, ui: make(chan UIEvent, 100)}
	if err := os.MkdirAll(e.dir, 0o755); err != nil {
		t.Fatal(err)
	}
	opts := Options{Dir: e.dir, Store: st, Host: e.host, HandlerTimeout: timeout,
		OnUIEvent: func(ev UIEvent) { e.ui <- ev }}
	if raceEnabled {
		opts.MemoryLimit = 8 << 30 // race-сборка ребёнка резервирует много памяти
	}
	for _, f := range mods {
		f(&opts)
	}
	e.mgr, err = NewManager(opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { e.mgr.Close(); st.Close() })
	return e
}

func (e *env) write(id, manifest, js string) {
	e.t.Helper()
	d := filepath.Join(e.dir, id)
	if err := os.MkdirAll(d, 0o755); err != nil {
		e.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(d, "manifest.json"), []byte(manifest), 0o644); err != nil {
		e.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(d, "main.js"), []byte(js), 0o644); err != nil {
		e.t.Fatal(err)
	}
}

func manifestJSON(id string, perms ...string) string {
	b, _ := json.Marshal(map[string]any{"id": id, "name": id, "version": "1.0.0", "permissions": perms})
	return string(b)
}

// install записывает плагин, сканирует и включает его.
func (e *env) install(id, js string, perms ...string) {
	e.t.Helper()
	e.write(id, manifestJSON(id, perms...), js)
	e.mgr.Scan()
	if err := e.mgr.Enable(id); err != nil {
		e.t.Fatalf("enable %s: %v", id, err)
	}
}

func (e *env) logs(source string) []string {
	ls, _ := e.st.RecentLogs(0)
	var out []string
	for i := len(ls) - 1; i >= 0; i-- {
		if ls[i].Source == "plugin:"+source {
			out = append(out, ls[i].Level+": "+ls[i].Message)
		}
	}
	return out
}

func (e *env) waitLog(source, substr string) {
	e.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		for _, l := range e.logs(source) {
			if strings.Contains(l, substr) {
				return
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	e.t.Fatalf("лог %q с %q не появился; есть: %v", source, substr, e.logs(source))
}

func (e *env) hasLog(source, substr string) bool {
	for _, l := range e.logs(source) {
		if strings.Contains(l, substr) {
			return true
		}
	}
	return false
}

func parseAddr(s string) (netip.Addr, error) { return netip.ParseAddr(s) }
