package funpay

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
)

// do выполняет запрос и возвращает тело ответа (не больше maxBodySize).
// path - путь относительно BaseURL, может содержать query. form != nil - POST с application/x-www-form-urlencoded.
// ajax добавляет заголовки XHR, как это делает браузерный JS сайта.
func (c *Client) do(ctx context.Context, path string, form url.Values, ajax bool) ([]byte, error) {
	method := http.MethodGet
	var body io.Reader
	if form != nil {
		method = http.MethodPost
		body = strings.NewReader(form.Encode())
	}
	full := c.base.String() + path
	req, err := http.NewRequestWithContext(ctx, method, full, body)
	if err != nil {
		return nil, errors.New("funpay: cannot build request")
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

	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, c.sanitizeErr(method, logPath, err)
	}
	defer resp.Body.Close()

	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBodySize+1))
	if err != nil {
		return nil, c.sanitizeErr(method, logPath, err)
	}
	if len(data) > maxBodySize {
		return nil, ErrBodyTooLarge
	}

	switch {
	case resp.StatusCode == http.StatusTooManyRequests:
		return nil, ErrRateLimited
	case resp.StatusCode == http.StatusUnauthorized, resp.StatusCode == http.StatusForbidden:
		if looksLikeCaptcha(data) {
			return nil, ErrRateLimited
		}
		return nil, ErrUnauthorized
	case resp.StatusCode < 200 || resp.StatusCode > 299:
		return nil, &HTTPError{Status: resp.StatusCode, Method: method, Path: logPath}
	}
	return data, nil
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
	err := fn()
	if !errors.Is(err, ErrUnauthorized) {
		return err
	}
	// Параллельные 401: после захвата initMu проверяем, не обновил ли сессию кто-то другой
	// с момента начала нашего запроса. Если да - повторяем без лишнего Init.
	c.initMu.Lock()
	c.mu.Lock()
	fresh := c.initGen != gen
	c.mu.Unlock()
	if !fresh {
		if _, ierr := c.initLocked(ctx); ierr != nil {
			c.initMu.Unlock()
			return ierr
		}
	}
	c.initMu.Unlock()
	return fn()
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
