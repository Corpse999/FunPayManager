package funpay

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"net/http"
	"net/url"
	"strings"
)

const (
	maxImageSize   = 8 << 20    // 8 МБ
	maxImagePixels = 40_000_000 // защита WebView от картинок-бомб (маленький файл, огромные размеры)
)

// ErrImageNotAllowed - адрес картинки не https или не на хосте FunPay.
var ErrImageNotAllowed = errors.New("funpay: image URL not allowed")

// ErrBadImage - ответ не картинка JPEG/PNG/GIF, битый файл или слишком большая картинка.
var ErrBadImage = errors.New("funpay: unsupported or too large image")

// imageHostAllowed: картинки чата лежат на funpay.com / sfunpay.com (и их поддоменах).
// Хост BaseURL тоже разрешён (тесты с локальным сервером).
func (c *Client) imageHostAllowed(u *url.URL) bool {
	if u.Port() != "" && !strings.EqualFold(u.Host, c.base.Host) {
		return false
	}
	if strings.EqualFold(u.Host, c.base.Host) && u.Scheme == c.base.Scheme {
		return true
	}
	if u.Scheme != "https" {
		return false
	}
	h := strings.ToLower(u.Hostname())
	for _, d := range []string{"funpay.com", "sfunpay.com"} {
		if h == d || strings.HasSuffix(h, "."+d) {
			return true
		}
	}
	return false
}

// FetchImage скачивает картинку из чата через транспорт аккаунта (тот же прокси),
// но без cookie и без редиректов, и возвращает её как data:-URL.
// Принимаются только JPEG/PNG/GIF (по содержимому) не больше maxImagePixels; SVG и прочее отклоняются.
func (c *Client) FetchImage(ctx context.Context, rawURL string) (string, error) {
	u, err := url.Parse(rawURL)
	if err != nil || u.User != nil || u.Host == "" || !c.imageHostAllowed(u) {
		return "", ErrImageNotAllowed
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return "", ErrImageNotAllowed
	}
	req.Header.Set("User-Agent", c.ua)
	req.Header.Set("Accept", "image/png,image/jpeg,image/gif;q=0.9,*/*;q=0.5")

	hc := &http.Client{
		Transport: c.hc.Transport,
		Timeout:   c.hc.Timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return errors.New("redirect blocked")
		},
	}
	logPath := u.Path
	resp, err := hc.Do(req)
	if err != nil {
		return "", c.sanitizeErr(http.MethodGet, logPath, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return "", &HTTPError{Status: resp.StatusCode, Method: http.MethodGet, Path: logPath}
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxImageSize+1))
	if err != nil {
		return "", c.sanitizeErr(http.MethodGet, logPath, err)
	}
	if len(data) > maxImageSize {
		return "", ErrBadImage
	}
	ct := http.DetectContentType(data)
	switch ct {
	case "image/jpeg", "image/png", "image/gif":
	default:
		return "", ErrBadImage
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 {
		return "", ErrBadImage
	}
	if int64(cfg.Width)*int64(cfg.Height) > maxImagePixels {
		return "", ErrBadImage
	}
	return "data:" + ct + ";base64," + base64.StdEncoding.EncodeToString(data), nil
}
