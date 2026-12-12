package funpay

import (
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestProxyURLParsing(t *testing.T) {
	good := []string{
		"", "http://user:pass@127.0.0.1:3128", "https://proxy.example:443", "http://proxy.example",
		"socks5://user:pw@127.0.0.1:1080", "socks5://127.0.0.1", "socks5h://u:p@host:9050",
	}
	for _, p := range good {
		if _, err := New(Config{GoldenKey: testKey, ProxyURL: p}); err != nil {
			t.Errorf("%q: unexpected error %v", MaskProxyURL(p), err)
		}
	}
	bad := []string{
		"ftp://u:SuperPass1@host:21", "http://", "://u:SuperPass1@x", "u:SuperPass1@host:80", "http://u:SuperPass1@host:99999",
		"http://u:SuperPass1@host:abc", "socks4://u:SuperPass1@host:1080", "http://u:SuperPass1@host:80/path?x=1", "http://u:Sup%zzPass1@host:80",
	}
	for _, p := range bad {
		_, err := New(Config{GoldenKey: testKey, ProxyURL: p})
		if err == nil {
			t.Errorf("%q: expected error", MaskProxyURL(p))
			continue
		}
		if strings.Contains(err.Error(), "SuperPass1") || strings.Contains(err.Error(), "Sup%zzPass1") {
			t.Errorf("proxy password leaked in error: %v", err)
		}
	}
}

func TestNewValidation(t *testing.T) {
	cases := map[string]Config{
		"empty key":    {},
		"bad key char": {GoldenKey: "abc;def"},
		"bad base":     {GoldenKey: testKey, BaseURL: "ftp://x"},
		"neg timeout":  {GoldenKey: testKey, Timeout: -1},
	}
	for name, cfg := range cases {
		if _, err := New(cfg); err == nil {
			t.Errorf("%s: expected error", name)
		}
	}
	if _, err := New(Config{GoldenKey: "abc;def"}); err != nil && strings.Contains(err.Error(), "abc;def") {
		t.Error("key leaked into error")
	}
}

func TestMaskProxyURL(t *testing.T) {
	cases := map[string]string{
		"":                                 "",
		"http://user:pass@host:8080":       "http://***@host:8080",
		"socks5://user:pass@10.0.0.1:1080": "socks5://***@10.0.0.1:1080",
		"https://host:443":                 "https://host:443",
		"not a url with pass":              "<invalid proxy url>",
		"http://u:Sup%zzPass1@host:80":     "<invalid proxy url>",
	}
	for in, want := range cases {
		got := MaskProxyURL(in)
		if got != want {
			t.Errorf("MaskProxyURL(%q) = %q, want %q", in, got, want)
		}
		if strings.Contains(got, "pass") && in != "not a url with pass" {
			t.Errorf("password visible: %q", got)
		}
	}
}

func TestSecretsNotInFormattedOutput(t *testing.T) {
	cfg := Config{GoldenKey: testKey, ProxyURL: "socks5://bob:HunterPass42@127.0.0.1:1080", BaseURL: "http://x.test"}
	c, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	c.csrf = secret("csrf-secret-value")
	c.mu.Unlock()

	var outs []string
	for _, v := range []any{cfg, &cfg, c, *c.red.secretsPtr(), secret(testKey)} {
		for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x"} {
			outs = append(outs, fmt.Sprintf(verb, v))
		}
	}
	outs = append(outs, fmt.Sprint(cfg), fmt.Sprintln(c), cfg.String(), c.String())
	for _, o := range outs {
		for _, s := range []string{testKey, "HunterPass42", "bob:", "csrf-secret-value"} {
			if strings.Contains(o, s) {
				t.Fatalf("secret %q leaked in %q", s, o)
			}
		}
	}
}

func TestSecretsNotInErrors(t *testing.T) {
	// сервер закрывает соединение сразу: транспортная ошибка
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hj, _ := w.(http.Hijacker)
		conn, _, _ := hj.Hijack()
		_ = conn.Close()
	}))
	defer srv.Close()
	c, err := New(Config{GoldenKey: testKey, BaseURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Init(ctxT(t))
	if err == nil {
		t.Fatal("expected error")
	}
	if strings.Contains(err.Error(), testKey) || strings.Contains(err.Error(), srv.URL) {
		t.Fatalf("leak in %q", err)
	}

	// недоступный прокси: в ошибке нет учётных данных
	c, err = New(Config{GoldenKey: testKey, BaseURL: "http://funpay.invalid", ProxyURL: "http://bob:HunterPass42@127.0.0.1:1"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Init(ctxT(t))
	if err == nil {
		t.Fatal("expected error")
	}
	for _, s := range []string{testKey, "HunterPass42", "bob"} {
		if strings.Contains(err.Error(), s) {
			t.Fatalf("secret %q in error %q", s, err)
		}
	}

	// redactor вычищает ключ, даже если он попал в текст ошибки
	c.red.add("somekey-in-error")
	if got := c.red.clean("dial failed for somekey-in-error"); strings.Contains(got, "somekey") {
		t.Fatalf("clean = %q", got)
	}
	// ошибки HTTP/разбора не содержат ключа
	for _, e := range []error{&HTTPError{Status: 500, Method: "GET", Path: "/"}, &ParseError{Op: "x", Reason: "y"}, ErrUnauthorized, ErrRateLimited} {
		if strings.Contains(e.Error(), testKey) {
			t.Fatal("leak")
		}
	}
}

func (r *redactor) secretsPtr() *[]secret { return &r.secrets }

func TestHTTPProxyWithAuth(t *testing.T) {
	var mu sync.Mutex
	var gotAuth, gotCookie, gotURL string
	proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotAuth, gotCookie, gotURL = r.Header.Get("Proxy-Authorization"), r.Header.Get("Cookie"), r.URL.String()
		mu.Unlock()
		_, _ = w.Write(fixture(t, "init_ok.html"))
	}))
	defer proxySrv.Close()
	pu := strings.Replace(proxySrv.URL, "http://", "http://bob:HunterPass42@", 1)
	c, err := New(Config{GoldenKey: testKey, BaseURL: "http://funpay.test", ProxyURL: pu})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Init(ctxT(t)); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if want := "Basic " + base64.StdEncoding.EncodeToString([]byte("bob:HunterPass42")); gotAuth != want {
		t.Fatalf("Proxy-Authorization = %q", gotAuth)
	}
	if gotURL != "http://funpay.test/" || !strings.Contains(gotCookie, "golden_key="+testKey) {
		t.Fatalf("url=%q cookie=%q", gotURL, gotCookie)
	}
}

// miniSocks5 - минимальный SOCKS5-сервер с авторизацией user/pass; все CONNECT перенаправляет на target.
func miniSocks5(t *testing.T, user, pass, target string) (addr string, gotTarget func() string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	var mu sync.Mutex
	var requested string
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				buf := make([]byte, 512)
				if _, err := io.ReadFull(c, buf[:2]); err != nil || buf[0] != 5 {
					return
				}
				if _, err := io.ReadFull(c, buf[:buf[1]]); err != nil {
					return
				}
				_, _ = c.Write([]byte{5, 2}) // user/pass
				if _, err := io.ReadFull(c, buf[:2]); err != nil {
					return
				}
				ul := int(buf[1])
				if _, err := io.ReadFull(c, buf[:ul+1]); err != nil {
					return
				}
				u := string(buf[:ul])
				pl := int(buf[ul])
				if _, err := io.ReadFull(c, buf[:pl]); err != nil {
					return
				}
				if u != user || string(buf[:pl]) != pass {
					_, _ = c.Write([]byte{1, 1})
					return
				}
				_, _ = c.Write([]byte{1, 0})
				if _, err := io.ReadFull(c, buf[:4]); err != nil {
					return
				}
				var host string
				switch buf[3] {
				case 3:
					io.ReadFull(c, buf[:1])
					n := int(buf[0])
					io.ReadFull(c, buf[:n])
					host = string(buf[:n])
				case 1:
					io.ReadFull(c, buf[:4])
					host = net.IP(buf[:4]).String()
				default:
					return
				}
				io.ReadFull(c, buf[:2])
				port := binary.BigEndian.Uint16(buf[:2])
				mu.Lock()
				requested = fmt.Sprintf("%s:%d", host, port)
				mu.Unlock()
				up, err := net.Dial("tcp", target)
				if err != nil {
					_, _ = c.Write([]byte{5, 5, 0, 1, 0, 0, 0, 0, 0, 0})
					return
				}
				defer up.Close()
				_, _ = c.Write([]byte{5, 0, 0, 1, 0, 0, 0, 0, 0, 0})
				go io.Copy(up, c)
				io.Copy(c, up)
			}(conn)
		}
	}()
	return ln.Addr().String(), func() string { mu.Lock(); defer mu.Unlock(); return requested }
}

func TestSOCKS5ProxyWithAuth(t *testing.T) {
	f := newFakeSite(t)
	f.serveFile("/", "init_ok.html", "text/html")
	target := strings.TrimPrefix(f.srv.URL, "http://")
	addr, requested := miniSocks5(t, "bob", "HunterPass42", target)

	c, err := New(Config{GoldenKey: testKey, BaseURL: "http://funpay.test:8080", ProxyURL: "socks5://bob:HunterPass42@" + addr})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Init(ctxT(t)); err != nil {
		t.Fatal(err)
	}
	if got := requested(); got != "funpay.test:8080" {
		t.Fatalf("socks CONNECT target = %q (hostname must be resolved by the proxy)", got)
	}

	// неверный пароль: ошибка, без пароля в тексте
	c, err = New(Config{GoldenKey: testKey, BaseURL: "http://funpay.test:8080", ProxyURL: "socks5://bob:WrongPass99@" + addr})
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Init(ctxT(t))
	if err == nil {
		t.Fatal("expected auth failure")
	}
	if strings.Contains(err.Error(), "WrongPass99") || strings.Contains(err.Error(), "HunterPass42") {
		t.Fatalf("password leaked: %v", err)
	}
}

func TestForeignRedirectBlocked(t *testing.T) {
	foreign := newFakeSite(t)
	foreign.serveFile("/", "init_ok.html", "text/html")
	f := newFakeSite(t)
	f.handle("/", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://localhost:"+strings.Split(foreign.srv.URL, ":")[2]+"/", http.StatusFound)
	})
	if _, err := f.client(t).Init(ctxT(t)); err == nil {
		t.Fatal("redirect to another host must be blocked")
	}
	if n := len(foreign.requests("/")); n != 0 {
		t.Fatalf("foreign host got %d requests (cookie could leak)", n)
	}
}
