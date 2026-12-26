package panel

import (
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"funpay-manager/internal/accounts"
	"funpay-manager/internal/core"
	"funpay-manager/internal/nodeapi"
)

const testPassword = "correct horse battery"

type emitted struct {
	name string
	data any
}

type collector struct {
	mu   sync.Mutex
	list []emitted
}

func (c *collector) emit(name string, data any) {
	c.mu.Lock()
	c.list = append(c.list, emitted{name, data})
	c.mu.Unlock()
}

func (c *collector) snapshot() []emitted {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]emitted(nil), c.list...)
}

// waitFor ждёт события, подходящего под pred.
func (c *collector) waitFor(t *testing.T, what string, pred func(emitted) bool) emitted {
	t.Helper()
	return c.waitAfter(t, 0, what, pred)
}

// waitAfter — как waitFor, но учитывает только события начиная с индекса from.
func (c *collector) waitAfter(t *testing.T, from int, what string, pred func(emitted) bool) emitted {
	t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		for _, e := range c.snapshot()[from:] {
			if pred(e) {
				return e
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("не дождались события: %s", what)
	return emitted{}
}

func (c *collector) count(pred func(emitted) bool) int {
	n := 0
	for _, e := range c.snapshot() {
		if pred(e) {
			n++
		}
	}
	return n
}

type env struct {
	t   *testing.T
	p   *Panel
	dir string
	ev  *collector
}

func newEnv(t *testing.T) *env { return newEnvWith(t, nil) }

// newEnvWith — newEnv с изменёнными параметрами панели.
func newEnvWith(t *testing.T, tune func(*Config)) *env {
	t.Helper()
	minRefreshGap = 0
	statusResyncDelay = 50 * time.Millisecond
	t.Cleanup(func() { minRefreshGap = 3 * time.Second; statusResyncDelay = time.Second })
	dir := t.TempDir()
	ev := &collector{}
	cfg := Config{Dir: dir, Emit: ev.emit, ReconnectMin: 20 * time.Millisecond,
		ReconnectMax: 80 * time.Millisecond, CallTimeout: 5 * time.Second}
	if tune != nil {
		tune(&cfg)
	}
	p, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.CreateVault(testPassword); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Shutdown)
	return &env{t: t, p: p, dir: dir, ev: ev}
}

type handler func(params json.RawMessage) (any, string)

type fakeNode struct {
	t    *testing.T
	id   string
	sk   nodeapi.SecretKey
	srv  *httptest.Server
	addr string

	mu       sync.Mutex
	handlers map[string]handler
	calls    []nodeapi.CallRequest
	accs     []accounts.Public
	down     bool
	loseOnce string // метод, ответ на который теряется один раз (после выполнения)
	infoID   string
	protocol int
	streams  int      // сколько раз панель открывала поток событий
	lastIDs  []string // Last-Event-ID каждого открытия

	events chan []byte
	stop   chan struct{}
}

// addNode добавляет сервер в панель и поднимает фейковую ноду с mTLS на заранее занятом порту.
func (e *env) addNode(name string) *fakeNode {
	e.t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		e.t.Fatal(err)
	}
	addr := ln.Addr().String()
	sec, err := e.p.AddServer(name, addr)
	if err != nil {
		e.t.Fatal(err)
	}
	sk, err := nodeapi.DecodeSecretKey(sec.SecretKey)
	if err != nil {
		e.t.Fatal(err)
	}
	n := &fakeNode{t: e.t, id: sk.NodeID, sk: sk, addr: addr, handlers: map[string]handler{},
		protocol: nodeapi.ProtocolVersion, events: make(chan []byte, 64), stop: make(chan struct{})}
	n.handlers[nodeapi.MAccountsList] = func(json.RawMessage) (any, string) { return n.getAccounts(), "" }
	n.handlers[nodeapi.MAccountsStatuses] = func(json.RawMessage) (any, string) {
		out := []core.AccountStatus{}
		for _, a := range n.getAccounts() {
			out = append(out, core.AccountStatus{AccountID: a.ID, State: core.StateOnline, Username: "u-" + a.ID})
		}
		return out, ""
	}
	mux := http.NewServeMux()
	mux.HandleFunc(nodeapi.PathInfo, n.serveInfo)
	mux.HandleFunc(nodeapi.PathCall, n.serveCall)
	mux.HandleFunc(nodeapi.PathEvents, n.serveEvents)
	srv := httptest.NewUnstartedServer(mux)
	srv.Listener.Close()
	srv.Listener = ln
	tc, err := sk.ServerTLS()
	if err != nil {
		e.t.Fatal(err)
	}
	srv.TLS = tc
	srv.StartTLS()
	n.srv = srv
	e.t.Cleanup(func() {
		close(n.stop)
		srv.CloseClientConnections()
		srv.Close()
	})
	return n
}

func (n *fakeNode) isDown() bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.down
}

func (n *fakeNode) serveInfo(w http.ResponseWriter, r *http.Request) {
	if n.isDown() {
		http.Error(w, "down", http.StatusServiceUnavailable)
		return
	}
	n.mu.Lock()
	id, proto := n.id, n.protocol
	if n.infoID != "" {
		id = n.infoID
	}
	n.mu.Unlock()
	_ = json.NewEncoder(w).Encode(nodeapi.Info{Protocol: proto, Version: "test-1", NodeID: id, StartedAt: 1})
}

func (n *fakeNode) serveCall(w http.ResponseWriter, r *http.Request) {
	if n.isDown() {
		http.Error(w, "down", http.StatusServiceUnavailable)
		return
	}
	body, _ := io.ReadAll(io.LimitReader(r.Body, nodeapi.MaxRequestBytes))
	var req nodeapi.CallRequest
	_ = json.Unmarshal(body, &req)
	n.mu.Lock()
	n.calls = append(n.calls, req)
	h := n.handlers[req.Method]
	n.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if h == nil {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(nodeapi.CallResponse{Error: "неизвестный метод"})
		return
	}
	res, appErr := h(req.Params)
	n.mu.Lock()
	lose := n.loseOnce == req.Method
	if lose {
		n.loseOnce = ""
	}
	n.mu.Unlock()
	if lose {
		if hj, ok := w.(http.Hijacker); ok {
			if conn, _, err := hj.Hijack(); err == nil {
				_ = conn.Close()
			}
		}
		return
	}
	if appErr != "" {
		_ = json.NewEncoder(w).Encode(nodeapi.CallResponse{Error: appErr})
		return
	}
	b, _ := json.Marshal(res)
	_ = json.NewEncoder(w).Encode(nodeapi.CallResponse{Result: b})
}

func (n *fakeNode) serveEvents(w http.ResponseWriter, r *http.Request) {
	if n.isDown() {
		http.Error(w, "down", http.StatusServiceUnavailable)
		return
	}
	n.mu.Lock()
	n.streams++
	n.lastIDs = append(n.lastIDs, r.Header.Get("Last-Event-ID"))
	n.mu.Unlock()
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	fl := w.(http.Flusher)
	fl.Flush()
	for {
		select {
		case b := <-n.events:
			if _, err := w.Write(b); err != nil {
				return
			}
			fl.Flush()
		case <-r.Context().Done():
			return
		case <-n.stop:
			return
		}
	}
}

func (n *fakeNode) handle(method string, h handler) {
	n.mu.Lock()
	n.handlers[method] = h
	n.mu.Unlock()
}

func (n *fakeNode) setAccounts(ids ...string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.accs = nil
	for _, id := range ids {
		n.accs = append(n.accs, accounts.Public{ID: id, Name: "acc-" + id, Enabled: true})
	}
}

func (n *fakeNode) getAccounts() []accounts.Public {
	n.mu.Lock()
	defer n.mu.Unlock()
	return append([]accounts.Public{}, n.accs...)
}

func (n *fakeNode) send(name, data string) {
	n.events <- []byte("event: " + name + "\ndata: " + data + "\n\n")
}

func (n *fakeNode) callsOf(method string) []nodeapi.CallRequest {
	n.mu.Lock()
	defer n.mu.Unlock()
	var out []nodeapi.CallRequest
	for _, c := range n.calls {
		if c.Method == method {
			out = append(out, c)
		}
	}
	return out
}

// kill обрывает соединения и отвечает 503, пока не вызван revive.
func (n *fakeNode) kill() {
	n.mu.Lock()
	n.down = true
	n.mu.Unlock()
	n.srv.CloseClientConnections()
}

func (n *fakeNode) revive() {
	n.mu.Lock()
	n.down = false
	n.mu.Unlock()
}

func isServerStatus(id, state string) func(emitted) bool {
	return func(e emitted) bool {
		si, ok := e.data.(ServerInfo)
		return e.name == "server:status" && ok && si.ID == id && si.State == state
	}
}

// waitOnline ждёт состояния online сервера.
func (e *env) waitOnline(n *fakeNode) {
	e.t.Helper()
	e.ev.waitFor(e.t, "server online", isServerStatus(n.id, StateOnline))
}
