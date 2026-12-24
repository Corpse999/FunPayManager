package funpay

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"strings"
	"sync/atomic"
)

// do выполняет запрос и возвращает тело ответа (не больше maxBodySize).
// path - путь относительно BaseURL, может содержать query. form != nil - POST с application/x-www-form-urlencoded.
// ajax добавляет заголовки XHR, как это делает браузерный JS сайта.
func (c *Client) do(ctx context.Context, path string, form url.Values, ajax bool) ([]byte, error) {
	data, _, err := c.doRedirect(ctx, path, form, ajax)
	return data, err
}

// doRedirect - do, который сообщает ещё и о перенаправлении: redirected - сайт принял POST и перенаправил его, а тело
// ответа относится уже к следующей странице. Отказ в таком теле не доказывает, что действие не выполнено.
func (c *Client) doRedirect(ctx context.Context, path string, form url.Values, ajax bool) (data []byte, redirected bool, err error) {
	method := http.MethodGet
	var body io.Reader
	if form != nil {
		method = http.MethodPost
		body = strings.NewReader(form.Encode())
	}
	// sent - соединение получено, запрос мог уйти. Отмечается до записи в сокет: если отметить после, отмена в этот
	// момент выглядела бы как «запрос не ушёл». Новое подключение без единого байта ответа означает, что Transport
	// повторяет POST, который сайт не получил; после ответа (перенаправление) отметка остаётся. По HTTP/2 она остаётся
	// всегда: там Transport повторяет и запрос, который сайт прочитал целиком, но сбросил.
	var sent, keep atomic.Bool
	if form != nil {
		ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
			GetConn: func(string) {
				if !keep.Load() {
					sent.Store(false)
				}
			},
			GotConn: func(i httptrace.GotConnInfo) {
				if tc, ok := i.Conn.(*tls.Conn); ok && tc.ConnectionState().NegotiatedProtocol == "h2" {
					keep.Store(true)
				}
				sent.Store(true)
			},
			GotFirstResponseByte: func() { keep.Store(true) },
		})
	}
	unconfirmed := func(err error) error {
		if sent.Load() {
			return &unconfirmedError{err}
		}
		return err
	}
	full := c.base.String() + path
	req, err := http.NewRequestWithContext(ctx, method, full, body)
	if err != nil {
		return nil, false, errors.New("funpay: cannot build request")
	}
	logPath := path
	if i := strings.IndexByte(logPath, '?'); i >= 0 {
		logPath = logPath[:i]
	}

	req.Header.Set("User-Agent", c.ua)
	req.Header.Set("Accept-Language", "ru-RU,ru;q=0.9,en;q=0.8")
	if ajax {
		req.Header.Set("Accept", "*/*")
		req.Header.Set("X-Requested-With", "XMLHttpRequest")
	} else {
		req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")
	}
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded; charset=UTF-8")
	}

	if err := ctx.Err(); err != nil { // по HTTP/2 Transport получает соединение раньше, чем замечает отмену
		return nil, false, c.sanitizeErr(method, logPath, err)
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, false, unconfirmed(c.sanitizeErr(method, logPath, err))
	}
	defer resp.Body.Close()
	redirected = resp.Request.Method != method

	data, err = io.ReadAll(io.LimitReader(resp.Body, maxBodySize+1))
	if err != nil {
		return nil, redirected, unconfirmed(c.sanitizeErr(method, logPath, err))
	}
	if len(data) > maxBodySize {
		return nil, redirected, unconfirmed(ErrBodyTooLarge)
	}

	refused := func(err error) error { return err }
	if redirected {
		refused = unconfirmed
	}
	switch {
	case resp.StatusCode == http.StatusTooManyRequests:
		return nil, redirected, refused(ErrRateLimited)
	case resp.StatusCode == http.StatusUnauthorized, resp.StatusCode == http.StatusForbidden:
		if looksLikeCaptcha(data) {
			return nil, redirected, refused(ErrRateLimited)
		}
		return nil, redirected, refused(ErrUnauthorized)
	case resp.StatusCode < 200 || resp.StatusCode > 299:
		err := &HTTPError{Status: resp.StatusCode, Method: method, Path: logPath}
		if resp.StatusCode >= 400 && resp.StatusCode <= 499 {
			return nil, redirected, refused(err)
		}
		return nil, redirected, unconfirmed(err)
	}
	return data, redirected, nil
}

func looksLikeCaptcha(body []byte) bool {
	b := bytes.ToLower(body)
	return bytes.Contains(b, []byte("g-recaptcha")) || bytes.Contains(b, []byte("hcaptcha")) ||
		bytes.Contains(b, []byte("cf-challenge")) || bytes.Contains(b, []byte("captcha"))
}

// sanitizeErr превращает ошибку транспорта в безопасную: без URL запроса и без секретов.
func (c *Client) sanitizeErr(method, path string, err error) error {
	te := &transportError{
		canceled: errors.Is(err, context.Canceled),
		deadline: errors.Is(err, context.DeadlineExceeded),
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		te.timeout = true
	}
	// *url.Error содержит полный URL запроса; берём только внутреннюю причину.
	var ue *url.Error
	inner := err
	if errors.As(err, &ue) && ue.Err != nil {
		inner = ue.Err
	}
	te.msg = "funpay: " + method + " " + path + ": " + c.red.clean(inner.Error())
	return te
}

// withReauth выполняет fn; при ErrUnauthorized один раз обновляет сессию (Init: свежий csrf_token)
// и повторяет fn. Если Init тоже не прошёл, возвращается его ошибка.
func (c *Client) withReauth(ctx context.Context, fn func() error) error {
	c.mu.Lock()
	gen := c.initGen
	c.mu.Unlock()
	first := fn()
	if !errors.Is(first, ErrUnauthorized) {
		return first
	}
	err := c.reinit(ctx, gen)
	if err == nil {
		err = fn()
	}
	if err != nil && MaybeDone(first) && !MaybeDone(err) {
		return &unconfirmedError{err} // отказ относится к повтору, а первый запрос сайт мог выполнить
	}
	return err
}

// reinit обновляет сессию, если с поколения gen этого не сделал кто-то другой (параллельные 401 вызывают один Init).
func (c *Client) reinit(ctx context.Context, gen uint64) error {
	if err := c.lockInit(ctx); err != nil {
		return err
	}
	defer c.unlockInit()
	c.mu.Lock()
	fresh := c.initGen != gen
	c.mu.Unlock()
	if fresh {
		return nil
	}
	_, err := c.initLocked(ctx)
	return err
}

// ensureInit гарантирует, что csrf_token и userID известны.
func (c *Client) ensureInit(ctx context.Context) error {
	c.mu.Lock()
	ok := c.initialized
	c.mu.Unlock()
	if ok {
		return nil
	}
	_, err := c.Init(ctx)
	return err
}

func (c *Client) csrfToken() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.csrf.reveal()
}

func (c *Client) me() (int64, string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.userID, c.username
}
