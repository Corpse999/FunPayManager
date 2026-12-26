package funpay

import (
	"context"
	"encoding/json"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/PuerkitoBio/goquery"
)

// orderIDRe - формат номера заказа FunPay (без «#»).
var orderIDRe = regexp.MustCompile(`^[A-Za-z0-9]{6,12}$`)

// ValidOrderID сообщает, похоже ли s на номер заказа FunPay (без «#»).
func ValidOrderID(s string) bool { return orderIDRe.MatchString(s) }

var reviewNoticeRe = regexp.MustCompile(`^(?:Покупатель|The buyer)\s+(\S+)\s+(?:написал отзыв к заказу|изменил отзыв к заказу|` +
	`has given feedback to the order|has edited their feedback to the order)\s+#([A-Za-z0-9]{6,12})\b`)

// reviewOrder возвращает номер заказа (без «#») из уведомления FunPay о новом или изменённом отзыве; пусто - это не оно
// или отзыв оставил сам пользователь me.
func reviewOrder(text, me string) string {
	f := reviewNoticeRe.FindStringSubmatch(cleanText(text))
	if f == nil || strings.EqualFold(f[1], me) {
		return ""
	}
	return f[2]
}

// ReplyReview публикует ответ продавца на отзыв покупателя к заказу orderID
// (POST /orders/review, как кнопка «Ответить» на странице заказа). Повторный вызов заменяет ответ.
// ВНИМАНИЕ: формат ответа сайта взят из открытых клиентов FunPay, на живом сайте не проверен.
func (c *Client) ReplyReview(ctx context.Context, orderID, text string) error {
	if !ValidOrderID(orderID) {
		return &ReviewError{OrderID: orderID, Reason: "invalid order id"}
	}
	if strings.TrimSpace(text) == "" {
		return &ReviewError{OrderID: orderID, Reason: "empty text"}
	}
	if err := c.ensureInit(ctx); err != nil {
		return err
	}
	return c.withReauth(ctx, func() error {
		me, _ := c.me()
		form := url.Values{
			"authorId":   {strconv.FormatInt(me, 10)},
			"text":       {text},
			"rating":     {"5"}, // так шлют открытые клиенты; для ответа продавца сайт оценку не меняет
			"csrf_token": {c.csrfToken()},
			"orderId":    {orderID},
		}
		body, redirected, err := c.doRedirect(ctx, "/orders/review", form, true)
		if err != nil {
			return err
		}
		var resp struct {
			Error   json.RawMessage `json:"error"`
			Msg     string          `json:"msg"`
			Content json.RawMessage `json:"content"`
		}
		if err := json.Unmarshal(body, &resp); err != nil {
			return &unconfirmedError{&ParseError{Op: "reply review", Reason: "response is not valid JSON"}}
		}
		if truthy(resp.Error) {
			err := &ReviewError{OrderID: orderID, Reason: cleanText(resp.Msg)}
			if redirected {
				return &unconfirmedError{err}
			}
			return err
		}
		if !truthy(resp.Content) {
			return &unconfirmedError{&ParseError{Op: "reply review", Reason: "response does not confirm success"}}
		}
		return nil
	})
}

// OrderReview - отзыв покупателя на странице заказа.
type OrderReview struct {
	Exists   bool   // покупатель оставил отзыв
	Stars    int    // оценка 1..5; 0, если отзыва нет
	Text     string // текст отзыва
	HasReply bool   // у отзыва уже есть ответ продавца
	Lot      string // краткое описание товара из заказа; пусто, если не нашлось
}

// OrderReview читает отзыв к заказу orderID со страницы /orders/<id>/.
// ВНИМАНИЕ: разметка взята из открытых клиентов FunPay, на живом сайте не проверена.
// Если блока отзыва на странице нет, возвращается *ParseError: вызывающий не должен считать это «отзыва нет».
func (c *Client) OrderReview(ctx context.Context, orderID string) (OrderReview, error) {
	if !ValidOrderID(orderID) {
		return OrderReview{}, &ParseError{Op: "order review", Reason: "invalid order id"}
	}
	if err := c.ensureInit(ctx); err != nil {
		return OrderReview{}, err
	}
	var body []byte
	if err := c.withReauth(ctx, func() (err error) {
		body, err = c.do(ctx, "/orders/"+orderID+"/", nil, false)
		return err
	}); err != nil {
		return OrderReview{}, err
	}
	return parseOrderReview(string(body))
}

var ratingClassRe = regexp.MustCompile(`^rating([1-5])$`)

func parseOrderReview(html string) (OrderReview, error) {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(html))
	if err != nil {
		return OrderReview{}, &ParseError{Op: "order review", Reason: "invalid HTML"}
	}
	box := doc.Find(".order-review").First()
	if box.Length() == 0 {
		return OrderReview{}, &ParseError{Op: "order review", Reason: "review block not found"}
	}
	r := OrderReview{Lot: orderLotTitle(doc)}
	box.Find(".rating, .rating *").EachWithBreak(func(_ int, s *goquery.Selection) bool {
		cls, _ := s.Attr("class")
		for _, c := range strings.Fields(cls) {
			if m := ratingClassRe.FindStringSubmatch(c); m != nil {
				r.Stars = int(m[1][0] - '0')
				return false
			}
		}
		return true
	})
	if r.Stars == 0 {
		return OrderReview{Lot: r.Lot}, nil
	}
	r.Exists = true
	r.Text = cleanText(selText(box.Find(".review-item-text").First()))
	// Опубликованный ответ продавца - блок с обоими классами (так его ищут открытые клиенты);
	// форму ответа с кнопкой за ответ не принимаем.
	box.Find(".review-item-answer.review-compiled-reply").EachWithBreak(func(_ int, s *goquery.Selection) bool {
		if cleanText(s.Text()) != "" {
			r.HasReply = true
			return false
		}
		return true
	})
	return r, nil
}

// orderLotTitle возвращает «Краткое описание» товара со страницы заказа (блок .param-item с заголовком h5).
func orderLotTitle(doc *goquery.Document) string {
	title := ""
	doc.Find(".param-item").EachWithBreak(func(_ int, s *goquery.Selection) bool {
		h := strings.ToLower(cleanText(s.Find("h5").First().Text()))
		if h != "краткое описание" && h != "short description" && h != "короткий опис" {
			return true
		}
		v := s.Clone()
		v.Find("h5").Remove()
		title = strings.Join(strings.Fields(cleanText(v.Text())), " ")
		return false
	})
	return title
}
