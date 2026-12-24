package funpay

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/PuerkitoBio/goquery"
)

// Profile - данные аккаунта с главной страницы.
type Profile struct {
	UserID          int64
	Username        string
	Balance         string // как показано на сайте, например "1 234 ₽"; пусто, если на странице не найден
	ActiveSales     int
	ActivePurchases int
}

type appData struct {
	CSRF   string  `json:"csrf-token"`
	UserID flexInt `json:"userId"`
}

// Init загружает главную страницу, получает csrf_token и userID. Должна быть вызвана до остальных методов
// (они вызовут её сами при необходимости). ErrUnauthorized - если golden_key недействителен.
func (c *Client) Init(ctx context.Context) (*Profile, error) {
	if err := c.lockInit(ctx); err != nil {
		return nil, err
	}
	defer c.unlockInit()
	return c.initLocked(ctx)
}

// lockInit ждёт своей очереди на Init; отмена ctx прерывает ожидание.
func (c *Client) lockInit(ctx context.Context) error {
	select {
	case c.initSem <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (c *Client) unlockInit() { <-c.initSem }

func (c *Client) initLocked(ctx context.Context) (*Profile, error) {
	body, err := c.do(ctx, "/", nil, false)
	if err != nil {
		return nil, err
	}
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(string(body)))
	if err != nil {
		return nil, &ParseError{Op: "init", Reason: "invalid HTML"}
	}

	username := cleanText(doc.Find(".user-link-name").First().Text())
	raw, _ := doc.Find("body").First().Attr("data-app-data")
	var ad appData
	if raw != "" {
		if err := json.Unmarshal([]byte(raw), &ad); err != nil {
			return nil, &ParseError{Op: "init", Reason: "data-app-data is not valid JSON"}
		}
	}
	// Страница гостя: нет имени пользователя и userId == 0.
	if username == "" || ad.UserID == 0 {
		return nil, ErrUnauthorized
	}
	if ad.CSRF == "" {
		return nil, &ParseError{Op: "init", Reason: "csrf-token not found in data-app-data"}
	}

	p := &Profile{
		UserID:          int64(ad.UserID),
		Username:        username,
		Balance:         cleanText(doc.Find(".badge-balance").First().Text()),
		ActiveSales:     atoiLoose(doc.Find(".badge-trade").First().Text()),
		ActivePurchases: atoiLoose(doc.Find(".badge-orders").First().Text()),
	}

	c.mu.Lock()
	c.csrf = secret(ad.CSRF)
	c.userID = p.UserID
	c.username = p.Username
	c.initialized = true
	c.initGen++
	c.mu.Unlock()
	return p, nil
}
