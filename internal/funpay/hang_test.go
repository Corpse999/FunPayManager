package funpay

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/net/http2"
)

// Прокси принимает соединение и молчит. Запрос завершается по таймауту, и соединение с прокси закрывается вместе
// с ним: иначе каждый следующий запрос оставлял бы ещё одно.
func TestSOCKS5HungProxyDoesNotKeepConnections(t *testing.T) {
	for name, greet := range map[string][]byte{"молчит сразу": nil, "молчит после приветствия": {5, 0}} {
		t.Run(name, func(t *testing.T) {
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer ln.Close()
			var accepted, open atomic.Int32
			go func() {
				for {
					conn, err := ln.Accept()
					if err != nil {
						return
					}
					accepted.Add(1)
					open.Add(1)
					go func() {
						defer open.Add(-1)
						defer conn.Close()
						_, _ = conn.Write(greet)
						_, _ = io.Copy(io.Discard, conn) // до закрытия с той стороны
					}()
				}
			}()
			c, err := New(Config{GoldenKey: testKey, BaseURL: "http://funpay.test", ProxyURL: "socks5://" + ln.Addr().String(),
				Timeout: 200 * time.Millisecond})
			if err != nil {
				t.Fatal(err)
			}
			for range 3 {
				if _, err := c.Init(ctxT(t)); err == nil {
					t.Fatal("ожидалась ошибка")
				}
			}
			if accepted.Load() == 0 {
				t.Fatal("до прокси запросы не дошли")
			}
			for end := time.Now().Add(3 * time.Second); open.Load() > 0; time.Sleep(10 * time.Millisecond) {
				if time.Now().After(end) {
					t.Fatalf("открыто соединений с прокси: %d из %d", open.Load(), accepted.Load())
				}
			}
		})
	}
}

// MaybeDone отличает «сайт мог выполнить запрос» от «запрос не ушёл» и «сайт отказал».
func TestMaybeDone(t *testing.T) {
	reply := func(status int, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
			_, _ = w.Write([]byte(body))
		}
	}
	drop := func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }
	// POST принят и перенаправлен, а отказом отвечает уже следующая страница
	redirect := func(status int, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost {
				http.Redirect(w, r, r.URL.Path, http.StatusFound)
				return
			}
			w.WriteHeader(status)
			_, _ = w.Write([]byte(body))
		}
	}
	for _, tc := range []struct {
		name string
		h    http.HandlerFunc
		want bool
	}{
		{"обрыв без ответа", drop, true},
		{"ошибка сервера", reply(502, "bad gateway"), true},
		{"ответ не JSON", reply(200, "<html>"), true},
		{"слишком большой ответ", reply(200, strings.Repeat(" ", maxBodySize+1)), true},
		{"ответ без подтверждения", reply(200, `{"objects":[]}`), true},
		{"пустой ответ", reply(200, "null"), true},
		{"перенаправление, затем 404", redirect(404, ""), true},
		{"перенаправление, затем 429", redirect(429, ""), true},
		{"перенаправление, затем 403", redirect(403, ""), true},
		{"перенаправление, затем отказ", redirect(200, `{"response":{"error":"нельзя"},"error":1,"msg":"нельзя"}`), true},
		{"отказ сайта", reply(200, `{"response":{"error":"нельзя"},"error":1,"msg":"нельзя"}`), false},
		{"лимит запросов", reply(429, ""), false},
		{"нет доступа", reply(403, ""), false},
		{"неверный запрос", reply(400, ""), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, c := authedSite(t)
			f.handle("/runner/", tc.h)
			f.handle("/orders/review", tc.h)
			if err := c.SendMessage(ctxT(t), 2002, "hi"); err == nil || MaybeDone(err) != tc.want {
				t.Errorf("SendMessage: %v, MaybeDone=%v", err, MaybeDone(err))
			}
			if err := c.ReplyReview(ctxT(t), "ABCD1234", "hi"); err == nil || MaybeDone(err) != tc.want {
				t.Errorf("ReplyReview: %v, MaybeDone=%v", err, MaybeDone(err))
			}
		})
	}

	t.Run("отмена во время запроса", func(t *testing.T) {
		f, c := authedSite(t)
		ctx, cancel := context.WithCancel(ctxT(t))
		f.handle("/runner/", func(_ http.ResponseWriter, r *http.Request) {
			cancel()
			<-r.Context().Done()
		})
		err := c.SendMessage(ctx, 2002, "hi")
		if !MaybeDone(err) || !errors.Is(err, context.Canceled) {
			t.Fatalf("%v, MaybeDone=%v", err, MaybeDone(err))
		}
	})
	t.Run("сайт недоступен", func(t *testing.T) {
		f, c := authedSite(t)
		if _, err := c.Init(ctxT(t)); err != nil {
			t.Fatal(err)
		}
		f.srv.Close()
		c.hc.CloseIdleConnections() // иначе запрос мог бы получить уже закрытое соединение
		if err := c.SendMessage(ctxT(t), 2002, "hi"); err == nil || MaybeDone(err) {
			t.Fatalf("%v, MaybeDone=%v", err, MaybeDone(err))
		}
	})
	t.Run("повтор после входа отклонён, а первый запрос мог выполниться", func(t *testing.T) {
		f, c := authedSite(t)
		var posts atomic.Int32
		f.handle("/runner/", func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method != http.MethodPost:
				w.WriteHeader(403)
			case posts.Add(1) == 1:
				http.Redirect(w, r, r.URL.Path, http.StatusFound)
			default:
				w.WriteHeader(400)
			}
		})
		if err := c.SendMessage(ctxT(t), 2002, "hi"); err == nil || !MaybeDone(err) || posts.Load() != 2 {
			t.Fatalf("%v, MaybeDone=%v, запросов %d", err, MaybeDone(err), posts.Load())
		}
	})
	t.Run("старое соединение закрыто, новое не открылось", func(t *testing.T) {
		_, c := authedSite(t)
		var down atomic.Bool
		c.hc.Transport.(*http.Transport).DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
			if down.Load() {
				return nil, errors.New("connection refused")
			}
			conn, err := (&net.Dialer{}).DialContext(ctx, network, addr)
			return &brokenConn{Conn: conn, down: &down}, err
		}
		if _, err := c.Init(ctxT(t)); err != nil {
			t.Fatal(err)
		}
		down.Store(true)
		if err := c.SendMessage(ctxT(t), 2002, "hi"); err == nil || MaybeDone(err) {
			t.Fatalf("%v, MaybeDone=%v", err, MaybeDone(err))
		}
	})
	t.Run("не прошёл вход", func(t *testing.T) {
		f := newFakeSite(t)
		f.handle("/", drop)
		if err := f.client(t).SendMessage(ctxT(t), 2002, "hi"); err == nil || MaybeDone(err) {
			t.Fatalf("%v, MaybeDone=%v", err, MaybeDone(err))
		}
	})
	if MaybeDone(nil) {
		t.Fatal("nil")
	}
}

// brokenConn - соединение, в которое после down ничего нельзя записать.
type brokenConn struct {
	net.Conn
	down *atomic.Bool
}

func (c *brokenConn) Write(b []byte) (int, error) {
	if c.down.Load() {
		return 0, errors.New("connection reset")
	}
	return c.Conn.Write(b)
}

// Вход завис. Другой запрос того же аккаунта ждёт очереди на вход и завершается сразу после своей отмены.
func TestWaitingForInitIsCancelable(t *testing.T) {
	for name, call := range map[string]func(*Client, context.Context) error{
		"первый вход":    func(c *Client, ctx context.Context) error { _, err := c.Init(ctx); return err },
		"повторный вход": func(c *Client, ctx context.Context) error { return c.SendMessage(ctx, 2002, "hi") },
	} {
		t.Run(name, func(t *testing.T) {
			f, c := authedSite(t)
			f.handle("/runner/", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(403) })
			if _, err := c.Init(ctxT(t)); err != nil {
				t.Fatal(err)
			}
			hung := make(chan struct{}, 1)
			f.handle("/", func(_ http.ResponseWriter, r *http.Request) {
				hung <- struct{}{}
				<-r.Context().Done()
			})
			first, stop := context.WithCancel(ctxT(t))
			finished := make(chan struct{})
			go func() { defer close(finished); _, _ = c.Init(first) }()
			defer func() { stop(); <-finished }()
			<-hung

			ctx, cancel := context.WithTimeout(ctxT(t), 100*time.Millisecond)
			defer cancel()
			res := make(chan error, 1)
			go func() { res <- call(c, ctx) }()
			select {
			case err := <-res:
				if !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("%v", err)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("ожидание входа не прервалось")
			}
		})
	}
}

// http2Client - клиент, уже прошедший вход, который ходит на srv по HTTP/2. После down новые подключения не открываются.
func http2Client(t *testing.T, srv *httptest.Server, down *atomic.Bool) *Client {
	t.Helper()
	c, err := New(Config{GoldenKey: testKey, BaseURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	tr := c.hc.Transport.(*http.Transport)
	tr.TLSClientConfig = &tls.Config{RootCAs: srv.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs}
	tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if down.Load() {
			return nil, errors.New("connection refused")
		}
		return (&net.Dialer{}).DialContext(ctx, network, addr)
	}
	t.Cleanup(tr.CloseIdleConnections)
	c.csrf, c.userID, c.initialized = "tok", 1001, true
	return c
}

// Запрос отменён до отправки, а соединение HTTP/2 уже открыто: сайт ничего не получил.
func TestMaybeDoneHTTP2CanceledBeforeSend(t *testing.T) {
	var posts, http2Gets atomic.Int32
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			posts.Add(1)
		} else if r.ProtoMajor == 2 {
			http2Gets.Add(1)
		}
		_, _ = w.Write(fixture(t, "init_ok.html"))
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()
	c := http2Client(t, srv, new(atomic.Bool))
	if _, err := c.Init(ctxT(t)); err != nil || http2Gets.Load() != 1 {
		t.Fatalf("%v, запросов по HTTP/2: %d", err, http2Gets.Load())
	}
	ctx, cancel := context.WithCancel(ctxT(t))
	cancel()
	for range 20 {
		if err := c.SendMessage(ctx, 2002, "hi"); !errors.Is(err, context.Canceled) || MaybeDone(err) {
			t.Fatalf("%v, MaybeDone=%v", err, MaybeDone(err))
		}
	}
	if posts.Load() != 0 {
		t.Fatalf("до сайта дошло запросов: %d", posts.Load())
	}
}

// Сайт прочитал POST целиком и сбросил поток с PROTOCOL_ERROR. Transport сам повторяет такой запрос, но открыть новое
// соединение не удаётся. Первый запрос сайт получил, поэтому итог неизвестен.
func TestMaybeDoneHTTP2ResetAfterPost(t *testing.T) {
	var down atomic.Bool
	var posts atomic.Int32
	srv := httptest.NewUnstartedServer(nil)
	srv.TLS = &tls.Config{NextProtos: []string{"h2"}}
	srv.Config.TLSNextProto = map[string]func(*http.Server, *tls.Conn, http.Handler){
		"h2": func(_ *http.Server, conn *tls.Conn, _ http.Handler) {
			defer conn.Close()
			if _, err := io.ReadFull(conn, make([]byte, len(http2.ClientPreface))); err != nil {
				return
			}
			fr := http2.NewFramer(conn, conn)
			_ = fr.WriteSettings()
			for {
				f, err := fr.ReadFrame()
				if err != nil {
					return
				}
				if d, ok := f.(*http2.DataFrame); ok && d.StreamEnded() {
					posts.Add(1)
					down.Store(true)
					_ = fr.WriteRSTStream(d.StreamID, http2.ErrCodeProtocol)
				}
			}
		},
	}
	srv.StartTLS()
	defer srv.Close()
	err := http2Client(t, srv, &down).SendMessage(ctxT(t), 2002, "hi")
	if posts.Load() != 1 {
		t.Fatalf("сайт получил запросов: %d (%v)", posts.Load(), err)
	}
	if !MaybeDone(err) {
		t.Fatalf("%v, MaybeDone=false", err)
	}
}
