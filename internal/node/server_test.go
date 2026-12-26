package node

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"funpay-manager/internal/accounts"
	"funpay-manager/internal/core"
	"funpay-manager/internal/nodeapi"
	"funpay-manager/internal/plugins"
)

type testNode struct {
	t      *testing.T
	base   string
	client *http.Client
	creds  nodeapi.PanelCredentials
	core   *core.Core
	hub    *Hub
	srv    *http.Server

	updateDir string
}

func newTestNode(t *testing.T) *testNode { return newTestNodeAt(t, "http://127.0.0.1:1") }

// newTestNodeAt — нода, для которой FunPay находится по адресу siteURL.
func newTestNodeAt(t *testing.T, siteURL string) *testNode {
	t.Helper()
	sk, creds, err := nodeapi.NewNode()
	if err != nil {
		t.Fatal(err)
	}
	hub := NewHub()
	c, err := core.New(core.Config{Dir: t.TempDir(), Emit: hub.Emit, BaseURL: siteURL})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.CreateVault(sk.DataPassword()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Shutdown)
	tlsCfg, err := sk.ServerTLS()
	if err != nil {
		t.Fatal(err)
	}
	updateDir := t.TempDir()
	srv := New(c, hub, sk.NodeID, updateDir).HTTPServer("", tlsCfg)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = Serve(srv, ln) }()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = Shutdown(ctx, srv)
	})
	cc, err := creds.ClientTLS()
	if err != nil {
		t.Fatal(err)
	}
	n := &testNode{t: t, base: "https://" + ln.Addr().String(), creds: creds, core: c, hub: hub, srv: srv, updateDir: updateDir}
	n.client = clientWith(cc)
	return n
}

func clientWith(cfg *tls.Config) *http.Client {
	return &http.Client{Transport: &http.Transport{TLSClientConfig: cfg, DisableKeepAlives: true}, Timeout: 20 * time.Second}
}

func (n *testNode) call(method string, params any) (int, nodeapi.CallResponse) {
	n.t.Helper()
	var raw json.RawMessage
	if params != nil {
		b, _ := json.Marshal(params)
		raw = b
	}
	body, _ := json.Marshal(nodeapi.CallRequest{Method: method, Params: raw})
	return n.postRaw(body)
}

func (n *testNode) postRaw(body []byte) (int, nodeapi.CallResponse) {
	n.t.Helper()
	resp, err := n.client.Post(n.base+nodeapi.PathCall, "application/json", bytes.NewReader(body))
	if err != nil {
		n.t.Fatal(err)
	}
	defer resp.Body.Close()
	var cr nodeapi.CallResponse
	b, _ := io.ReadAll(resp.Body)
	_ = json.Unmarshal(b, &cr)
	return resp.StatusCode, cr
}

func (n *testNode) ok(method string, params any, out any) {
	n.t.Helper()
	st, cr := n.call(method, params)
	if st != 200 || cr.Error != "" {
		n.t.Fatalf("%s: status=%d err=%q", method, st, cr.Error)
	}
	if out != nil {
		if err := json.Unmarshal(cr.Result, out); err != nil {
			n.t.Fatalf("%s: результат %s: %v", method, cr.Result, err)
		}
	}
}

func TestInfo(t *testing.T) {
	n := newTestNode(t)
	resp, err := n.client.Get(n.base + nodeapi.PathInfo)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var info nodeapi.Info
	if err := json.NewDecoder(resp.Body).Decode(&info); err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 200 || info.Protocol != nodeapi.ProtocolVersion || info.NodeID != n.creds.NodeID || info.StartedAt == 0 {
		t.Fatalf("%d %+v", resp.StatusCode, info)
	}
	if resp.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("Cache-Control=%q", resp.Header.Get("Cache-Control"))
	}
}

func TestCallMethods(t *testing.T) {
	n := newTestNode(t)
	var list []accounts.Public
	n.ok(nodeapi.MAccountsList, nil, &list)
	if list == nil || len(list) != 0 {
		t.Fatalf("ожидался пустой массив: %v", list)
	}
	var added accounts.Public
	n.ok(nodeapi.MAccountsAdd, core.AccountInput{Name: "main", GoldenKey: "0123456789abcdef0123456789abcdef", Enabled: false}, &added)
	if added.ID == "" || added.Name != "main" {
		t.Fatalf("%+v", added)
	}
	n.ok(nodeapi.MAccountsList, nil, &list)
	if len(list) != 1 || list[0].ID != added.ID {
		t.Fatalf("%+v", list)
	}
	var sts []core.AccountStatus
	n.ok(nodeapi.MAccountsStatuses, nil, &sts)
	if len(sts) != 1 || sts[0].AccountID != added.ID || sts[0].State != core.StateDisabled {
		t.Fatalf("%+v", sts)
	}
	var pl []plugins.PluginInfo
	n.ok(nodeapi.MPluginsList, nil, &pl)
	if pl == nil {
		t.Fatal("plugins.list должен вернуть [] а не null")
	}
	var logs []core.LogDTO
	n.ok(nodeapi.MLogsRecent, nodeapi.LogsParams{Limit: 10}, &logs)
	if len(logs) == 0 {
		t.Fatal("в журнале должна быть запись о добавлении аккаунта")
	}
	n.ok(nodeapi.MAccountsDelete, nodeapi.IDParams{ID: added.ID}, nil)
	n.ok(nodeapi.MAccountsList, nil, &list)
	if len(list) != 0 {
		t.Fatalf("%+v", list)
	}
}

func TestAppErrorIs200WithError(t *testing.T) {
	n := newTestNode(t)
	st, cr := n.call(nodeapi.MChatsSend, nodeapi.ChatSendParams{AccountID: "nope", ChatID: 1, Text: "x"})
	if st != 200 || cr.Error == "" || cr.Result != nil {
		t.Fatalf("status=%d %+v", st, cr)
	}
	st, cr = n.call(nodeapi.MPluginsEnable, nodeapi.IDParams{ID: "absent"})
	if st != 200 || !strings.Contains(cr.Error, "absent") {
		t.Fatalf("status=%d %+v", st, cr)
	}
}

func TestCategoryIDMapsToNodeID(t *testing.T) {
	n := newTestNode(t)
	// category_id <= 0 отвергается в core текстом про категорию: значит, поле дошло до nodeID
	st, cr := n.call(nodeapi.MLotsNewForm, nodeapi.CategoryParams{AccountID: "a", CategoryID: 0})
	if st != 200 || !strings.Contains(cr.Error, "категории") {
		t.Fatalf("status=%d %+v", st, cr)
	}
	st, cr = n.call(nodeapi.MLotsRaise, nodeapi.CategoryParams{AccountID: "a", CategoryID: -5})
	if st != 200 || !strings.Contains(cr.Error, "категории") {
		t.Fatalf("status=%d %+v", st, cr)
	}
	// положительный nodeID доходит до поиска аккаунта
	st, cr = n.call(nodeapi.MLotsNewForm, nodeapi.CategoryParams{AccountID: "a", CategoryID: 7})
	if st != 200 || cr.Error == "" || strings.Contains(cr.Error, "категории") {
		t.Fatalf("status=%d %+v", st, cr)
	}
}

func TestAutoRaiseMethods(t *testing.T) {
	n := newTestNode(t)
	var acc accounts.Public
	n.ok(nodeapi.MAccountsAdd, core.AccountInput{Name: "A", GoldenKey: "0123456789abcdef0123456789abcdef"}, &acc)
	var d core.AutoRaiseDTO
	n.ok(nodeapi.MLotsAutoRaise, nodeapi.AccountParams{AccountID: acc.ID}, &d)
	if !d.Supported || d.Enabled {
		t.Fatalf("по умолчанию: %+v", d)
	}
	n.ok(nodeapi.MLotsSetAutoRaise, nodeapi.AutoRaiseParams{AccountID: acc.ID, Enabled: true}, &d)
	if !d.Enabled {
		t.Fatalf("не включилось: %+v", d)
	}
	d = core.AutoRaiseDTO{}
	n.ok(nodeapi.MLotsAutoRaise, nodeapi.AccountParams{AccountID: acc.ID}, &d)
	if !d.Enabled {
		t.Fatalf("не сохранилось: %+v", d)
	}
}

func TestProtocolErrors(t *testing.T) {
	n := newTestNode(t)
	if st, cr := n.call("no.such.method", nil); st != 400 || cr.Error == "" {
		t.Fatalf("неизвестный метод: %d %+v", st, cr)
	}
	if st, cr := n.postRaw([]byte(`{not json`)); st != 400 || cr.Error == "" {
		t.Fatalf("плохой JSON: %d %+v", st, cr)
	}
	if st, cr := n.postRaw([]byte(`{"method":"accounts.delete","params":{"id":123}}`)); st != 400 || cr.Error == "" {
		t.Fatalf("плохие параметры: %d %+v", st, cr)
	}
}

func TestTooLargeBodyRejected(t *testing.T) {
	n := newTestNode(t)
	big := bytes.Repeat([]byte("a"), nodeapi.MaxRequestBytes+1024)
	body := append([]byte(`{"method":"accounts.list","params":"`), big...)
	body = append(body, `"}`...)
	resp, err := n.client.Post(n.base+nodeapi.PathCall, "application/json", bytes.NewReader(body))
	if err == nil {
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusRequestEntityTooLarge {
			t.Fatalf("status=%d", resp.StatusCode)
		}
	} // иначе сервер оборвал соединение при передаче: тоже отказ
	// сразу после этого нода отвечает на обычные вызовы
	n.ok(nodeapi.MAccountsList, nil, nil)
}

func TestRoutesAndMethods(t *testing.T) {
	n := newTestNode(t)
	cases := []struct {
		method, path string
		want         int
	}{
		{"GET", "/", 404},
		{"GET", "/api/v1", 404},
		{"GET", "/api/v1/info/", 404},
		{"GET", "/api/v1/../info", 404},
		{"GET", "/metrics", 404},
		{"POST", nodeapi.PathInfo, 405},
		{"GET", nodeapi.PathCall, 405},
		{"PUT", nodeapi.PathCall, 405},
		{"POST", nodeapi.PathEvents, 405},
		{"DELETE", nodeapi.PathEvents, 405},
	}
	for _, c := range cases {
		req, _ := http.NewRequest(c.method, n.base+c.path, nil)
		resp, err := n.client.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", c.method, c.path, err)
		}
		resp.Body.Close()
		if resp.StatusCode != c.want {
			t.Errorf("%s %s: %d, ожидалось %d", c.method, c.path, resp.StatusCode, c.want)
		}
	}
}

func TestMutualTLSRequired(t *testing.T) {
	n := newTestNode(t)
	good, _ := n.creds.ClientTLS()

	noCert := good.Clone()
	noCert.Certificates = nil

	_, other, err := nodeapi.NewNode()
	if err != nil {
		t.Fatal(err)
	}
	otherCfg, _ := other.ClientTLS()
	foreign := good.Clone() // доверяет этой ноде, но предъявляет чужой клиентский сертификат
	foreign.Certificates = otherCfg.Certificates

	oldTLS := good.Clone()
	oldTLS.MinVersion, oldTLS.MaxVersion = tls.VersionTLS12, tls.VersionTLS12

	for name, cfg := range map[string]*tls.Config{"без сертификата": noCert, "чужой сертификат": foreign, "TLS 1.2": oldTLS} {
		resp, err := clientWith(cfg).Get(n.base + nodeapi.PathInfo)
		if err == nil {
			resp.Body.Close()
			t.Errorf("%s: запрос прошёл (%d)", name, resp.StatusCode)
		}
	}
	// обычный HTTP по тому же порту тоже не работает
	if resp, err := (&http.Client{Timeout: 5 * time.Second}).Get(strings.Replace(n.base, "https", "http", 1) + nodeapi.PathInfo); err == nil {
		defer resp.Body.Close()
		if resp.StatusCode == 200 {
			t.Error("открытый HTTP принят")
		}
	}
	// клиент с верным сертификатом по-прежнему проходит
	n.ok(nodeapi.MAccountsList, nil, nil)
}

type sseReader struct {
	r *bufio.Reader
}

// next возвращает следующее событие (имя, data); комментарии (ping) пропускает, но возвращает их как "":text.
func (s *sseReader) next() (name, data string, err error) {
	for {
		line, err := s.r.ReadString('\n')
		if err != nil {
			return "", "", err
		}
		line = strings.TrimRight(line, "\r\n")
		switch {
		case strings.HasPrefix(line, ":"):
			continue
		case strings.HasPrefix(line, "event: "):
			name = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: "):
			data = strings.TrimPrefix(line, "data: ")
		case line == "":
			if name != "" {
				return name, data, nil
			}
		}
	}
}

func openEvents(t *testing.T, n *testNode) (*http.Response, *sseReader) {
	t.Helper()
	resp, err := n.client.Get(n.base + nodeapi.PathEvents)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "text/event-stream" || resp.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("status=%d headers=%v", resp.StatusCode, resp.Header)
	}
	return resp, &sseReader{bufio.NewReader(resp.Body)}
}

func waitSubs(t *testing.T, h *Hub, want int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for h.Subscribers() != want && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := h.Subscribers(); got != want {
		t.Fatalf("подписчиков %d, ожидалось %d", got, want)
	}
}

func TestSSEDeliversEvents(t *testing.T) {
	n := newTestNode(t)
	_, rd := openEvents(t, n)
	waitSubs(t, n.hub, 1)
	n.hub.Emit(nodeapi.EventAccountStatus, core.AccountStatus{AccountID: "acc1", State: core.StateOnline})
	n.hub.Emit("unknown:event", 1) // чужие имена не рассылаются
	n.hub.Emit(nodeapi.EventPluginUI, plugins.UIEvent{PluginID: "p", Kind: "notify", Text: "a\nb"})
	name, data, err := rd.next()
	if err != nil || name != nodeapi.EventAccountStatus {
		t.Fatalf("%q %v", name, err)
	}
	var st core.AccountStatus
	if err := json.Unmarshal([]byte(data), &st); err != nil || st.AccountID != "acc1" || st.State != core.StateOnline {
		t.Fatalf("%s %v", data, err)
	}
	name, data, err = rd.next()
	if err != nil || name != nodeapi.EventPluginUI {
		t.Fatalf("%q %v", name, err)
	}
	var ui plugins.UIEvent
	if err := json.Unmarshal([]byte(data), &ui); err != nil || ui.Text != "a\nb" {
		t.Fatalf("перевод строки в данных должен быть экранирован: %s %v", data, err)
	}
}

func TestSSEFromCoreEmit(t *testing.T) {
	n := newTestNode(t)
	_, rd := openEvents(t, n)
	waitSubs(t, n.hub, 1)
	// событие порождает сам core: добавление включённого аккаунта запускает воркер, который сообщает статус
	n.ok(nodeapi.MAccountsAdd, core.AccountInput{Name: "w", GoldenKey: "0123456789abcdef0123456789abcdef", Enabled: true}, nil)
	done := make(chan string, 1)
	go func() {
		name, _, err := rd.next()
		if err != nil {
			name = "err:" + err.Error()
		}
		done <- name
	}()
	select {
	case name := <-done:
		if name != nodeapi.EventAccountStatus && name != nodeapi.EventFP {
			t.Fatalf("событие %q", name)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("событие core не доставлено")
	}
}

func TestSSESlowSubscriberDropped(t *testing.T) {
	h := NewHub()
	s, _ := h.subscribe("")
	for i := 0; i < subBuffer+5; i++ {
		h.Emit(nodeapi.EventFP, i)
	}
	select {
	case <-s.kicked:
	default:
		t.Fatal("переполненный подписчик должен быть отключён")
	}
	if h.Subscribers() != 0 {
		t.Fatal("подписчик остался")
	}
	h.Emit(nodeapi.EventFP, 1) // не блокируется и не паникует без подписчиков
}

func TestSSEClosedOnShutdown(t *testing.T) {
	n := newTestNode(t)
	resp, rd := openEvents(t, n)
	waitSubs(t, n.hub, 1)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	start := time.Now()
	if err := Shutdown(ctx, n.srv); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	if time.Since(start) > 4*time.Second {
		t.Fatal("Shutdown ждал таймаут")
	}
	_, _, err := rd.next()
	if err == nil {
		t.Fatal("поток должен закрыться")
	}
	_ = resp
}

func TestSSESubscriberLimit(t *testing.T) {
	h := NewHub()
	for i := 0; i < maxSubscribers; i++ {
		if s, _ := h.subscribe(""); s == nil {
			t.Fatal("подписчик отвергнут раньше предела")
		}
	}
	if s, _ := h.subscribe(""); s != nil {
		t.Fatal("предел подписчиков не действует")
	}
}

func TestInstallAndDeletePluginOverAPI(t *testing.T) {
	n := newTestNode(t)
	manifest := `{"id":"net-plugin","name":"Net","version":"1.0.0","permissions":[]}`
	var info plugins.PluginInfo
	n.ok(nodeapi.MPluginsInstall, nodeapi.PluginInstallParams{Files: map[string][]byte{
		"manifest.json": []byte(manifest), "main.js": []byte(`fpm.log.info("hi")`),
	}}, &info)
	if info.ID != "net-plugin" || info.Enabled {
		t.Fatalf("%+v", info)
	}
	st, cr := n.call(nodeapi.MPluginsInstall, nodeapi.PluginInstallParams{Files: map[string][]byte{"../evil.js": []byte("x")}})
	if st != 200 || cr.Error == "" {
		t.Fatalf("%d %+v", st, cr)
	}
	var pl []plugins.PluginInfo
	n.ok(nodeapi.MPluginsList, nil, &pl)
	if len(pl) != 1 {
		t.Fatalf("%+v", pl)
	}
	n.ok(nodeapi.MPluginsDelete, nodeapi.IDParams{ID: "net-plugin"}, nil)
	n.ok(nodeapi.MPluginsList, nil, &pl)
	if len(pl) != 0 {
		t.Fatalf("%+v", pl)
	}
}

func TestAccountsImportIdempotent(t *testing.T) {
	n := newTestNode(t)
	in := core.AccountInput{ID: "0b8f3c52-6f0e-4a44-9d0a-1c2d3e4f5a6b", Name: "moved", GoldenKey: "0123456789abcdef0123456789abcdef"}
	var a1, a2 accounts.Public
	n.ok(nodeapi.MAccountsImport, in, &a1)
	n.ok(nodeapi.MAccountsImport, in, &a2)
	if a1.ID != in.ID || a2.ID != in.ID {
		t.Fatalf("%+v %+v", a1, a2)
	}
	var list []accounts.Public
	n.ok(nodeapi.MAccountsList, nil, &list)
	if len(list) != 1 {
		t.Fatalf("дубль аккаунта: %+v", list)
	}
	bad := in
	bad.ID = "not-a-uuid"
	if st, cr := n.call(nodeapi.MAccountsImport, bad); st != 200 || cr.Error == "" {
		t.Fatalf("%d %+v", st, cr)
	}
}

func TestOrderReviewMethod(t *testing.T) {
	n := newTestNode(t)
	var acc accounts.Public
	n.ok(nodeapi.MAccountsAdd, core.AccountInput{Name: "A", GoldenKey: "0123456789abcdef0123456789abcdef"}, &acc)
	// номер заказа дошёл до проверки в core
	st, cr := n.call(nodeapi.MOrdersReview, nodeapi.OrderParams{AccountID: acc.ID, OrderID: "../x"})
	if st != 200 || cr.Error != "Некорректный номер заказа" {
		t.Fatalf("status=%d %+v", st, cr)
	}
	st, cr = n.call(nodeapi.MOrdersReview, nodeapi.OrderParams{AccountID: acc.ID, OrderID: "ABCD1234"})
	if st != 200 || cr.Error == "" || strings.Contains(cr.Error, "номер заказа") {
		t.Fatalf("status=%d %+v", st, cr)
	}
}
