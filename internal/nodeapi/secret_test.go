package nodeapi

import (
	"crypto/tls"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func newServer(t *testing.T, sk SecretKey) *httptest.Server {
	t.Helper()
	cfg, err := sk.ServerTLS()
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "ok")
	}))
	srv.TLS = cfg
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv
}

func get(t *testing.T, url string, pc PanelCredentials) error {
	t.Helper()
	cfg, err := pc.ClientTLS()
	if err != nil {
		t.Fatal(err)
	}
	cl := &http.Client{Transport: &http.Transport{TLSClientConfig: cfg}}
	resp, err := cl.Get(url)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if string(b) != "ok" {
		t.Fatalf("тело ответа %q", b)
	}
	return nil
}

func TestSecretRoundTrip(t *testing.T) {
	sk, pc, err := NewNode()
	if err != nil {
		t.Fatal(err)
	}
	enc, err := sk.Encode()
	if err != nil {
		t.Fatal(err)
	}
	if strings.ContainsAny(enc, " \n=+/") {
		t.Fatalf("SECRET_KEY должен быть одной строкой base64url: %q", enc[:20])
	}
	got, err := DecodeSecretKey("  \"" + enc + "\"\n")
	if err != nil {
		t.Fatal(err)
	}
	if got != sk {
		t.Fatal("ключ после разбора отличается")
	}
	if pc.NodeID != sk.NodeID || strings.Contains(enc, "PRIVATE") {
		t.Fatal("неожиданные данные")
	}
	if strings.Contains(sk.String(), "PRIVATE") || strings.Contains(pc.String(), "PRIVATE") {
		t.Fatal("String() выводит ключ")
	}
	for _, bad := range []string{"", "abc", enc[:len(enc)/2]} {
		if _, err := DecodeSecretKey(bad); err == nil {
			t.Fatalf("принят битый ключ %q", bad)
		}
	}
}

func TestMutualTLS(t *testing.T) {
	sk, pc, err := NewNode()
	if err != nil {
		t.Fatal(err)
	}
	sk2, pc2, err := NewNode()
	if err != nil {
		t.Fatal(err)
	}
	srv := newServer(t, sk)
	// Адрес — 127.0.0.1, а не ServerName: проверка идёт по пину, а не по хосту.
	if err := get(t, srv.URL, pc); err != nil {
		t.Fatalf("своя панель не подключилась: %v", err)
	}
	// Панель другой ноды: сервер не знает её сертификат, а она не знает сертификат сервера.
	if err := get(t, srv.URL, pc2); err == nil {
		t.Fatal("чужая панель подключилась")
	}
	// Чужая нода (подмена сервера): правильный клиент не должен ей доверять.
	srv2 := newServer(t, sk2)
	if err := get(t, srv2.URL, pc); err == nil {
		t.Fatal("панель доверилась чужой ноде")
	}
	// Без клиентского сертификата.
	host := strings.TrimPrefix(srv.URL, "https://")
	conn, err := tls.Dial("tcp", host, &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS13})
	if err == nil {
		_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
		_, err = conn.Read(make([]byte, 1))
		conn.Close()
	}
	if err == nil {
		t.Fatal("сервер принял соединение без клиентского сертификата")
	}
	// TLS 1.2 не принимается.
	cfg, _ := pc.ClientTLS()
	cfg.MinVersion, cfg.MaxVersion = tls.VersionTLS12, tls.VersionTLS12
	if c, err := tls.Dial("tcp", host, cfg); err == nil {
		c.Close()
		t.Fatal("сервер принял TLS 1.2")
	}
}
