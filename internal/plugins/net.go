package plugins

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"syscall"
	"time"

	"github.com/dop251/goja"
)

const (
	maxResponseBody = 5 * 1024 * 1024
	maxRequestBody  = 1024 * 1024
	defFetchTimeout = 15 * time.Second
	maxFetchTimeout = 30 * time.Second
	maxRedirects    = 5
)

var errBlockedAddr = errors.New("соединение с этим адресом запрещено")

var blockedPrefixes = func() []netip.Prefix {
	var out []netip.Prefix
	for _, s := range []string{
		"0.0.0.0/8", "100.64.0.0/10", "192.0.0.0/24", "192.0.2.0/24", "198.18.0.0/15",
		"198.51.100.0/24", "203.0.113.0/24", "240.0.0.0/4", "64:ff9b::/96", "2001:db8::/32", "100::/64",
		"::/96" /* IPv4-compatible */, "2002::/16" /* 6to4 */, "2001::/32", /* Teredo */
	} {
		out = append(out, netip.MustParsePrefix(s))
	}
	return out
}()

// ipBlocked — true для loopback, приватных, link-local, multicast, unspecified и прочих не-публичных адресов.
func ipBlocked(a netip.Addr) bool {
	a = a.Unmap()
	if !a.IsValid() || a.IsLoopback() || a.IsPrivate() || a.IsLinkLocalUnicast() || a.IsLinkLocalMulticast() ||
		a.IsInterfaceLocalMulticast() || a.IsMulticast() || a.IsUnspecified() {
		return true
	}
	for _, p := range blockedPrefixes {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// transport возвращает общий http.Transport с защитой от SSRF на уровне соединения:
// проверяется реальный IP, к которому идёт подключение (после резолва), что закрывает DNS-rebinding.
func (e *rtEnv) transport() *http.Transport {
	e.trMu.Lock()
	defer e.trMu.Unlock()
	if e.httpTr != nil {
		return e.httpTr
	}
	allow := e.allowIP
	d := &net.Dialer{
		Timeout: 10 * time.Second,
		Control: func(network, address string, _ syscall.RawConn) error {
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				return errBlockedAddr
			}
			ip, err := netip.ParseAddr(host)
			if err != nil {
				return errBlockedAddr
			}
			if allow != nil && allow(net.IP(ip.AsSlice())) {
				return nil
			}
			if ipBlocked(ip) {
				return errBlockedAddr
			}
			return nil
		},
	}
	tc := e.tlsConf
	if tc == nil {
		tc = &tls.Config{MinVersion: tls.VersionTLS12}
	}
	e.httpTr = &http.Transport{
		Proxy:                  nil, // системный прокси обошёл бы проверку адреса
		DialContext:            d.DialContext,
		TLSClientConfig:        tc,
		TLSHandshakeTimeout:    10 * time.Second,
		ResponseHeaderTimeout:  20 * time.Second,
		MaxResponseHeaderBytes: 64 * 1024,
		MaxIdleConns:           20,
		IdleConnTimeout:        30 * time.Second,
	}
	return e.httpTr
}

// hostAllowed проверяет host[:port] URL по net_hosts: точное совпадение имени,
// "*.domain" — любые поддомены (но не сам domain); порт без указания в записи — только 443.
func hostAllowed(entries []string, host, port string) bool {
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	if port == "" {
		port = "443"
	}
	for _, e := range entries {
		eh, ep, err := splitHostEntry(e)
		if err != nil {
			continue
		}
		if ep == "" {
			ep = "443"
		}
		if ep != port {
			continue
		}
		if strings.HasPrefix(eh, "*.") {
			if strings.HasSuffix(host, eh[1:]) && len(host) > len(eh)-1 {
				return true
			}
		} else if host == eh {
			return true
		}
	}
	return false
}

func (r *runtime) checkURL(u *url.URL) error {
	if u.Scheme != "https" {
		return errors.New("разрешён только https")
	}
	if u.User != nil {
		return errors.New("учётные данные в URL запрещены")
	}
	if u.Hostname() == "" {
		return errors.New("пустой хост")
	}
	if !hostAllowed(r.man.NetHosts, u.Hostname(), u.Port()) {
		return fmt.Errorf("хост %q не разрешён в net_hosts", u.Host)
	}
	return nil
}

type fetchReq struct {
	url     string
	method  string
	headers map[string]string
	body    string
	timeout time.Duration
}

var forbiddenHeaders = map[string]bool{
	"host": true, "content-length": true, "transfer-encoding": true, "connection": true,
	"upgrade": true, "te": true, "trailer": true, "proxy-authorization": true, "proxy-connection": true,
}

func (r *runtime) parseFetch(call goja.FunctionCall) fetchReq {
	req := fetchReq{url: r.argString(call, 0, "url", 4096), method: "GET", timeout: defFetchTimeout}
	if o, ok := call.Argument(1).(*goja.Object); ok && !goja.IsUndefined(call.Argument(1)) && !goja.IsNull(call.Argument(1)) {
		if v := o.Get("method"); v != nil && !goja.IsUndefined(v) {
			req.method = strings.ToUpper(v.String())
		}
		if v := o.Get("body"); v != nil && !goja.IsUndefined(v) && !goja.IsNull(v) {
			s, ok := v.Export().(string)
			if !ok {
				r.throw("fetch: body должен быть строкой")
			}
			if len(s) > maxRequestBody {
				r.throw("fetch: body слишком большой")
			}
			req.body = s
		}
		if v := o.Get("timeout"); v != nil && !goja.IsUndefined(v) {
			ms := v.ToFloat()
			if !(ms > 0) {
				r.throw("fetch: некорректный timeout")
			}
			req.timeout = time.Duration(ms) * time.Millisecond
			if req.timeout > maxFetchTimeout {
				req.timeout = maxFetchTimeout
			}
		}
		if v := o.Get("headers"); v != nil && !goja.IsUndefined(v) && !goja.IsNull(v) {
			ho, ok := v.(*goja.Object)
			if !ok {
				r.throw("fetch: headers должен быть объектом")
			}
			req.headers = map[string]string{}
			for _, k := range ho.Keys() {
				if len(req.headers) >= 50 {
					r.throw("fetch: слишком много заголовков")
				}
				val := ho.Get(k).String()
				if strings.ContainsAny(k+val, "\r\n\x00") || len(k) > 100 || len(val) > 8192 {
					r.throw("fetch: некорректный заголовок")
				}
				if forbiddenHeaders[strings.ToLower(k)] {
					r.throw("fetch: заголовок %q запрещён", k)
				}
				req.headers[k] = val
			}
		}
	}
	switch req.method {
	case "GET", "POST", "PUT", "PATCH", "DELETE", "HEAD":
	default:
		r.throw("fetch: метод %q не поддерживается", req.method)
	}
	return req
}

func (r *runtime) installNet(fpm *goja.Object) *goja.Object {
	h := r.newObj(fpm, "http")
	_ = h.Set("fetch", r.fn(func(call goja.FunctionCall) goja.Value {
		req := r.parseFetch(call)
		return r.async(func(ctx context.Context) (func() (goja.Value, error), error) {
			return r.doFetch(ctx, req)
		})
	}))
	return h
}

func (r *runtime) doFetch(ctx context.Context, req fetchReq) (func() (goja.Value, error), error) {
	u, err := url.Parse(req.url)
	if err != nil {
		return nil, errors.New("некорректный URL")
	}
	if err := r.checkURL(u); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, req.timeout)
	defer cancel()
	var body io.Reader
	if req.body != "" {
		body = strings.NewReader(req.body)
	}
	hr, err := http.NewRequestWithContext(ctx, req.method, u.String(), body)
	if err != nil {
		return nil, errors.New("некорректный запрос")
	}
	hr.Header.Set("User-Agent", "FunPayManager-Plugin/"+r.man.ID)
	for k, v := range req.headers {
		hr.Header.Set(k, v)
	}
	client := &http.Client{
		Transport: r.m.transport(),
		Timeout:   req.timeout,
		CheckRedirect: func(rq *http.Request, via []*http.Request) error {
			if len(via) >= maxRedirects {
				return errors.New("слишком много редиректов")
			}
			if err := r.checkURL(rq.URL); err != nil {
				return fmt.Errorf("редирект запрещён: %w", err)
			}
			return nil
		},
	}
	resp, err := client.Do(hr)
	if err != nil {
		return nil, fmt.Errorf("fetch: %s", simplifyNetErr(err))
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBody+1))
	if err != nil {
		return nil, fmt.Errorf("fetch: чтение ответа: %s", simplifyNetErr(err))
	}
	if len(data) > maxResponseBody {
		return nil, errors.New("fetch: ответ больше 5 МБ")
	}
	text := strings.ToValidUTF8(string(data), "\uFFFD")
	status := resp.StatusCode
	hdrs := map[string]string{}
	for k, vs := range resp.Header {
		hdrs[strings.ToLower(k)] = strings.Join(vs, ", ")
	}
	return func() (goja.Value, error) {
		vm := r.vm
		o := vm.NewObject()
		_ = o.Set("status", status)
		_ = o.Set("ok", status >= 200 && status < 300)
		hv, err := r.toJS(hdrs)
		if err != nil {
			return nil, err
		}
		_ = o.Set("headers", hv)
		_ = o.Set("text", r.fn(func(goja.FunctionCall) goja.Value { return vm.ToValue(text) }))
		_ = o.Set("json", r.fn(func(goja.FunctionCall) goja.Value {
			v, err := r.toJSString(text)
			if err != nil {
				r.throw("response.json(): некорректный JSON")
			}
			return v
		}))
		return o, nil
	}, nil
}

func simplifyNetErr(err error) string {
	switch {
	case errors.Is(err, errBlockedAddr):
		return errBlockedAddr.Error()
	case errors.Is(err, context.DeadlineExceeded):
		return "таймаут"
	case errors.Is(err, context.Canceled):
		return "отменено"
	}
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err
	}
	s := err.Error()
	if len(s) > 200 {
		s = s[:200]
	}
	return s
}
