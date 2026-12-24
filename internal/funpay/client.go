package funpay

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/proxy"
)

const (
	defaultBaseURL   = "https://funpay.com"
	defaultTimeout   = 30 * time.Second
	defaultUserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/124.0.0.0 Safari/537.36"
	maxBodySize      = 10 << 20 // 10 МБ
	maxRedirects     = 5
)

// Config - настройки клиента одного аккаунта.
type Config struct {
	GoldenKey string        // cookie сессии funpay.com; обязателен
	UserAgent string        // пусто - UA обычного браузера
	ProxyURL  string        // "", http://user:pass@host:port, https://..., socks5://user:pass@host:port
	BaseURL   string        // пусто - https://funpay.com (в тестах - адрес httptest)
	Timeout   time.Duration // 0 - 30 секунд
	// Logf - необязательный отладочный лог (например, пропущенные битые элементы разметки).
	// В сообщения секреты не попадают.
	Logf func(format string, args ...any)
}

// String не раскрывает секреты.
func (c Config) String() string {
	return fmt.Sprintf("funpay.Config{GoldenKey:[redacted] UserAgent:%q ProxyURL:%q BaseURL:%q Timeout:%s}",
		c.UserAgent, MaskProxyURL(c.ProxyURL), c.BaseURL, c.Timeout)
}

// GoString не раскрывает секреты (%#v).
func (c Config) GoString() string { return c.String() }

// Format перехватывает все глаголы fmt (%v, %+v, %#v, %s, %d ...), чтобы секреты не попали в вывод.
func (c Config) Format(f fmt.State, verb rune) { _, _ = f.Write([]byte(c.String())) }

func (c *Client) debugf(format string, args ...any) {
	if c.logf != nil {
		c.logf(format, args...)
	}
}

// Client - клиент одного аккаунта FunPay. Безопасен для использования из нескольких горутин.
type Client struct {
	hc   *http.Client
	base *url.URL
	ua   string
	red  redactor
	logf func(format string, args ...any)

	mu          sync.Mutex // защищает поля ниже
	csrf        secret
	userID      int64
	username    string
	initialized bool
	initGen     uint64 // число успешных Init; нужно, чтобы параллельные 401 вызвали один Init

	// initSem сериализует Init, чтобы параллельные 401 не вызвали шторм. Не Mutex: ожидание должно прерываться отменой
	// запроса, иначе зависший вход не давал бы остановить плагин, чей запрос стоит в очереди (lockInit).
	initSem chan struct{}

	pollMu sync.Mutex // сериализует Poll и хранит его состояние
	poll   pollState
}

// String не раскрывает секреты.
func (c *Client) String() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return fmt.Sprintf("funpay.Client{userID:%d initialized:%t}", c.userID, c.initialized)
}

// GoString не раскрывает секреты (%#v).
func (c *Client) GoString() string { return c.String() }

// Format перехватывает все глаголы fmt.
func (c *Client) Format(f fmt.State, verb rune) { _, _ = f.Write([]byte(c.String())) }

// New создаёт клиент. Сетевых запросов не делает.
func New(cfg Config) (*Client, error) {
	key := cfg.GoldenKey
	if err := validateCookieValue(key); err != nil {
		return nil, err
	}

	rawBase := cfg.BaseURL
	if rawBase == "" {
		rawBase = defaultBaseURL
	}
	base, err := url.Parse(rawBase)
	if err != nil || (base.Scheme != "http" && base.Scheme != "https") || base.Host == "" {
		return nil, errors.New("funpay: invalid BaseURL")
	}
	base.Path = strings.TrimRight(base.Path, "/")
	base.RawQuery, base.Fragment, base.User = "", "", nil

	timeout := cfg.Timeout
	if timeout < 0 {
		return nil, errors.New("funpay: negative Timeout")
	}
	if timeout == 0 {
		timeout = defaultTimeout
	}

	tr, err := newTransport(cfg.ProxyURL, timeout)
	if err != nil {
		return nil, err
	}

	jar, err := cookiejar.New(nil)
	if err != nil {
		return nil, fmt.Errorf("funpay: cookie jar: %w", err)
	}
	jar.SetCookies(base, []*http.Cookie{{Name: "golden_key", Value: key, Path: "/", Secure: base.Scheme == "https"}})

	c := &Client{base: base, ua: cfg.UserAgent, logf: cfg.Logf, initSem: make(chan struct{}, 1)}
	if c.ua == "" {
		c.ua = defaultUserAgent
	}
	c.red.add(key)
	if pu, perr := url.Parse(cfg.ProxyURL); perr == nil && pu.User != nil {
		c.red.add(pu.User.Username())
		if pw, ok := pu.User.Password(); ok {
			c.red.add(pw)
		}
	}
	c.hc = &http.Client{
		Transport: tr,
		Jar:       jar,
		Timeout:   timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= maxRedirects {
				return errors.New("too many redirects")
			}
			// схема должна совпасть со схемой BaseURL (https не понижается до http), хост - тот же
			if !strings.EqualFold(req.URL.Host, base.Host) || req.URL.Scheme != base.Scheme {
				return errors.New("redirect to a foreign host or scheme blocked")
			}
			return nil
		},
	}
	return c, nil
}

func validateCookieValue(v string) error {
	if v == "" {
		return errors.New("funpay: GoldenKey is empty")
	}
	for i := 0; i < len(v); i++ {
		ch := v[i]
		if ch <= 0x20 || ch >= 0x7f || ch == ';' || ch == ',' || ch == '"' || ch == '\\' {
			return errors.New("funpay: GoldenKey contains characters not allowed in a cookie")
		}
	}
	return nil
}

// parseProxy проверяет адрес прокси. В тексте ошибок исходной строки нет.
func parseProxy(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, errors.New("funpay: invalid ProxyURL: cannot parse")
	}
	switch u.Scheme {
	case "http", "https", "socks5", "socks5h":
	default:
		return nil, fmt.Errorf("funpay: invalid ProxyURL: unsupported scheme %q (use http, https or socks5)", u.Scheme)
	}
	if u.Hostname() == "" {
		return nil, errors.New("funpay: invalid ProxyURL: host is empty")
	}
	if p := u.Port(); p != "" {
		n, err := strconv.Atoi(p)
		if err != nil || n < 1 || n > 65535 {
			return nil, errors.New("funpay: invalid ProxyURL: bad port")
		}
	}
	if (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("funpay: invalid ProxyURL: unexpected path or query")
	}
	return u, nil
}

func newTransport(proxyURL string, timeout time.Duration) (*http.Transport, error) {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.Proxy = nil // пустой ProxyURL - строго напрямую, переменные окружения HTTP_PROXY не используем
	tr.ResponseHeaderTimeout = timeout
	tr.MaxIdleConnsPerHost = 4
	tr.ForceAttemptHTTP2 = true

	if proxyURL == "" {
		return tr, nil
	}
	u, err := parseProxy(proxyURL)
	if err != nil {
		return nil, err
	}
	switch u.Scheme {
	case "http", "https":
		tr.Proxy = http.ProxyURL(u)
	default: // socks5, socks5h: имя хоста всегда резолвит прокси
		var auth *proxy.Auth
		if u.User != nil {
			pw, _ := u.User.Password()
			auth = &proxy.Auth{User: u.User.Username(), Password: pw}
		}
		addr := u.Host
		if u.Port() == "" {
			addr = net.JoinHostPort(u.Hostname(), "1080")
		}
		d, err := proxy.SOCKS5("tcp", addr, auth, &net.Dialer{Timeout: timeout, KeepAlive: 30 * time.Second})
		if err != nil {
			return nil, errors.New("funpay: invalid ProxyURL: cannot create SOCKS5 dialer")
		}
		cd, ok := d.(proxy.ContextDialer)
		if !ok {
			return nil, errors.New("funpay: invalid ProxyURL: cannot create SOCKS5 dialer")
		}
		// http.Transport подключается с контекстом без срока и без отмены, а Timeout у net.Dialer не покрывает обмен с
		// прокси по SOCKS5. Без своего срока соединение с молчащим прокси осталось бы открытым навсегда.
		tr.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
			ctx, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()
			return cd.DialContext(ctx, network, address)
		}
	}
	return tr, nil
}
