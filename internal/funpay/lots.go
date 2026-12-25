package funpay

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/PuerkitoBio/goquery"
	"golang.org/x/net/html"
)

// LotShort - строка списка лотов профиля.
type LotShort struct {
	ID           int64
	Title        string  // описание лота
	Price        float64 // числовое значение (data-s); для раздела chips - разобранное из текста
	PriceText    string  // как на сайте, например "54.99 ₽"
	Currency     string  // знак валюты из блока цены
	Amount       int     // количество, 0 - не указано
	Server       string
	Side         string
	AutoDelivery bool
	Active       bool   // false, если у карточки класс warning (лот деактивирован/требует внимания)
	NodeID       int64  // ID подкатегории (из ссылки /lots/NODE/ или /chips/NODE/)
	Category     string // заголовок группы, например "Аккаунты Abyss of Dungeons"
	IsChips      bool   // раздел "валюта" (chips)
}

var nodeLinkRe = regexp.MustCompile(`/(lots|chips)/(\d+)/?`)

// MyLots возвращает лоты аккаунта со страницы профиля /users/{id}/.
func (c *Client) MyLots(ctx context.Context) ([]LotShort, error) {
	if err := c.ensureInit(ctx); err != nil {
		return nil, err
	}
	uid, _ := c.me()
	var body []byte
	if err := c.withReauth(ctx, func() (err error) {
		body, err = c.do(ctx, "/users/"+strconv.FormatInt(uid, 10)+"/", nil, false)
		return err
	}); err != nil {
		return nil, err
	}
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(string(body)))
	if err != nil {
		return nil, &ParseError{Op: "my lots", Reason: "invalid HTML"}
	}
	if doc.Find(".user-link-name").Length() == 0 {
		return nil, ErrUnauthorized
	}
	return parseUserLots(doc), nil
}

func parseUserLots(doc *goquery.Document) []LotShort {
	var out []LotShort
	doc.Find(".offer-list-title-container").Each(func(_ int, box *goquery.Selection) {
		link := box.Find("h3 a").First()
		href, _ := link.Attr("href")
		m := nodeLinkRe.FindStringSubmatch(href)
		if m == nil {
			return
		}
		node, _ := strconv.ParseInt(m[2], 10, 64)
		category := cleanText(link.Text())
		isChips := m[1] == "chips"
		box.Parent().Find("a.tc-item").Each(func(_ int, it *goquery.Selection) {
			lot := LotShort{
				NodeID: node, Category: category, IsChips: isChips,
				Title:        cleanText(it.Find(".tc-desc-text").First().Text()),
				Server:       cleanText(it.Find(".tc-server").First().Text()),
				Side:         cleanText(it.Find(".tc-side").First().Text()),
				AutoDelivery: it.Find(".auto-dlv-icon").Length() > 0,
				Active:       !it.HasClass("warning"),
			}
			lot.ID = lotIDFromItem(it)
			if lot.ID == 0 {
				return
			}
			price := it.Find(".tc-price").First()
			lot.Currency = cleanText(price.Find(".unit").First().Text())
			lot.PriceText = cleanText(price.Children().First().Text())
			if s, ok := price.Attr("data-s"); ok {
				lot.Price, _ = strconv.ParseFloat(strings.TrimSpace(s), 64)
			} else {
				lot.Price = firstNumber(lot.PriceText)
			}
			if amt := strings.ReplaceAll(cleanText(it.Find(".tc-amount").First().Text()), " ", ""); amt != "" {
				lot.Amount, _ = strconv.Atoi(amt)
			}
			out = append(out, lot)
		})
	})
	return out
}

func lotIDFromItem(it *goquery.Selection) int64 {
	if v, ok := it.Attr("data-offer"); ok {
		if n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64); err == nil {
			return n
		}
	}
	href, _ := it.Attr("href")
	u, err := url.Parse(href)
	if err != nil {
		return 0
	}
	for _, k := range []string{"id", "offer"} {
		if n, err := strconv.ParseInt(u.Query().Get(k), 10, 64); err == nil {
			return n
		}
	}
	return 0
}

var numberRe = regexp.MustCompile(`\d[\d\s]*(?:[.,]\d+)?`)

func firstNumber(s string) float64 {
	m := numberRe.FindString(s)
	m = strings.ReplaceAll(strings.ReplaceAll(m, " ", ""), ",", ".")
	f, _ := strconv.ParseFloat(m, 64)
	return f
}

// GameIDForNode возвращает ID игры (data-game) для подкатегории - он нужен RaiseLots.
// Читает публичную страницу /lots/{node}/.
func (c *Client) GameIDForNode(ctx context.Context, nodeID int64) (int64, error) {
	body, err := c.do(ctx, "/lots/"+strconv.FormatInt(nodeID, 10)+"/", nil, false)
	if err != nil {
		return 0, err
	}
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(string(body)))
	if err != nil {
		return 0, &ParseError{Op: "game id", Reason: "invalid HTML"}
	}
	v, ok := doc.Find("[data-game]").First().Attr("data-game")
	id, perr := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
	if !ok || perr != nil {
		return 0, &ParseError{Op: "game id", Reason: "data-game not found"}
	}
	return id, nil
}

// ---- форма лота ----

// FieldType - тип поля формы.
type FieldType string

const (
	FieldText     FieldType = "text"
	FieldTextarea FieldType = "textarea"
	FieldSelect   FieldType = "select"
	FieldCheckbox FieldType = "checkbox"
	FieldHidden   FieldType = "hidden"
	FieldRadio    FieldType = "radio"
)

// Option - вариант select/radio.
type Option struct {
	Value string
	Label string
}

// FormField - поле формы offerEdit.
//
// Checkbox: Value == CheckedValue - отмечен, Value == "" - нет (не отправляется). CheckedValue - атрибут value
// чекбокса, по умолчанию "on" (как у браузера).
// Radio: Value == "" - ничего не выбрано, поле не отправляется.
// Select с Multiple: выбранные значения в Values (Value - первое из них); отправляются все.
type FormField struct {
	Name         string
	Label        string
	Type         FieldType
	Value        string
	Options      []Option
	Required     bool
	CheckedValue string   // только checkbox
	Checked      bool     // только checkbox: отмечен (нужно, т. к. value="" отмеченного чекбокса пустое)
	emptyValue   bool     // атрибут value у чекбокса есть и пуст: браузер отправит пустую строку
	Multiple     bool     // только select multiple
	Values       []string // только select multiple
}

// LotForm - форма редактирования лота. Порядок полей как на странице.
type LotForm struct {
	LotID  int64 // 0 для нового лота
	NodeID int64
	Fields []FormField
}

var (
	// ErrUnknownField: в форме нет поля с таким именем.
	ErrUnknownField = errors.New("funpay: unknown form field")
	// ErrInvalidOption: значение не входит в варианты select/radio.
	ErrInvalidOption = errors.New("funpay: value is not among the field options")
)

// Get возвращает значение первого поля с указанным именем.
func (f *LotForm) Get(name string) (string, bool) {
	for i := range f.Fields {
		if f.Fields[i].Name == name {
			return f.Fields[i].Value, true
		}
	}
	return "", false
}

// Set меняет значение первого поля с указанным именем. Для select/radio значение должно быть среди Options.
// Для checkbox "on"/"1"/"true" включает, "", "0", "off", "false" выключает.
func (f *LotForm) Set(name, value string) error {
	for i := range f.Fields {
		fl := &f.Fields[i]
		if fl.Name != name {
			continue
		}
		switch fl.Type {
		case FieldSelect, FieldRadio:
			ok := false
			for _, o := range fl.Options {
				if o.Value == value {
					ok = true
					break
				}
			}
			if !ok {
				return fmt.Errorf("%w: field %q", ErrInvalidOption, name)
			}
		case FieldCheckbox:
			cv := fl.checkedValue()
			switch {
			case value == "", value == "0", strings.EqualFold(value, "off"), strings.EqualFold(value, "false"):
				value, fl.Checked = "", false
			case value == cv, strings.EqualFold(value, "on"), value == "1", strings.EqualFold(value, "true"):
				value, fl.Checked = cv, true
			default:
				return fmt.Errorf("funpay: field %q is a checkbox, use on/off", name)
			}
		}
		fl.Value = value
		if fl.Multiple {
			fl.Values = []string{value}
		}
		return nil
	}
	return fmt.Errorf("%w: %q", ErrUnknownField, name)
}

func (f *FormField) checkedValue() string {
	if f.CheckedValue == "" && !f.emptyValue {
		return "on"
	}
	return f.CheckedValue
}

// SetMulti задаёт все выбранные значения поля select multiple.
func (f *LotForm) SetMulti(name string, values ...string) error {
	for i := range f.Fields {
		fl := &f.Fields[i]
		if fl.Name != name {
			continue
		}
		if !fl.Multiple {
			return fmt.Errorf("funpay: field %q is not a multiple select", name)
		}
		for _, v := range values {
			ok := false
			for _, o := range fl.Options {
				if o.Value == v {
					ok = true
					break
				}
			}
			if !ok {
				return fmt.Errorf("%w: field %q", ErrInvalidOption, name)
			}
		}
		fl.Values = append([]string(nil), values...)
		fl.Value = ""
		if len(values) > 0 {
			fl.Value = values[0]
		}
		return nil
	}
	return fmt.Errorf("%w: %q", ErrUnknownField, name)
}

// LotForm загружает форму существующего лота: GET /lots/offerEdit?offer=ID.
func (c *Client) LotForm(ctx context.Context, lotID int64) (*LotForm, error) {
	if lotID <= 0 {
		return nil, errors.New("funpay: invalid lot id")
	}
	return c.loadForm(ctx, "/lots/offerEdit?offer="+strconv.FormatInt(lotID, 10))
}

// NewLotForm загружает пустую форму нового лота: GET /lots/offerEdit?node=ID.
func (c *Client) NewLotForm(ctx context.Context, nodeID int64) (*LotForm, error) {
	if nodeID <= 0 {
		return nil, errors.New("funpay: invalid node id")
	}
	return c.loadForm(ctx, "/lots/offerEdit?node="+strconv.FormatInt(nodeID, 10))
}

func (c *Client) loadForm(ctx context.Context, path string) (*LotForm, error) {
	if err := c.ensureInit(ctx); err != nil {
		return nil, err
	}
	var body []byte
	if err := c.withReauth(ctx, func() (err error) {
		body, err = c.do(ctx, path, nil, true)
		return err
	}); err != nil {
		return nil, err
	}
	return parseLotForm(body)
}

func parseLotForm(body []byte) (*LotForm, error) {
	htmlText := string(body)
	if t := strings.TrimSpace(htmlText); strings.HasPrefix(t, "{") { // старый вариант: JSON с полем html
		var j struct {
			HTML  string          `json:"html"`
			Error json.RawMessage `json:"error"`
		}
		if err := json.Unmarshal([]byte(t), &j); err != nil {
			return nil, &ParseError{Op: "lot form", Reason: "response is not valid JSON"}
		}
		if j.HTML == "" {
			return nil, &ParseError{Op: "lot form", Reason: "JSON response without html"}
		}
		htmlText = j.HTML
	}
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(htmlText))
	if err != nil {
		return nil, &ParseError{Op: "lot form", Reason: "invalid HTML"}
	}
	form := doc.Find("form.form-offer-editor").First()
	if form.Length() == 0 {
		form = doc.Find(`form[action*="offerSave"]`).First()
	}
	if form.Length() == 0 {
		if msg := cleanText(doc.Find("p.lead").First().Text()); msg != "" {
			return nil, &ParseError{Op: "lot form", Reason: "site says: " + msg}
		}
		if doc.Find(".user-link-name").Length() == 0 {
			return nil, ErrUnauthorized
		}
		return nil, &ParseError{Op: "lot form", Reason: "offer form not found"}
	}

	lf := &LotForm{}
	radios := map[string]int{} // name -> индекс в Fields
	inputs := form.Find("input, textarea, select")
	if inputs.Length() > maxLotFormFields {
		return nil, &ParseError{Op: "lot form", Reason: "too many form fields"}
	}
	labels := newLabelIndex(form)
	inputs.Each(func(_ int, s *goquery.Selection) {
		name, _ := s.Attr("name")
		if name == "" {
			return
		}
		if _, dis := s.Attr("disabled"); dis {
			return
		}
		_, required := s.Attr("required")
		fld := FormField{Name: name, Label: labels.field(s), Required: required}
		switch goquery.NodeName(s) {
		case "textarea":
			fld.Type = FieldTextarea
			fld.Value = s.Text()
			// браузер отбрасывает один ведущий перевод строки в textarea; парсер HTML уже сделал это
		case "select":
			if hiddenGroup(s) {
				return // скрытые зависимые селекторы браузер-логика сайта не использует (как в FunPayAPI)
			}
			fld.Type = FieldSelect
			_, fld.Multiple = s.Attr("multiple")
			s.Find("option").Each(func(_ int, o *goquery.Selection) {
				v, hasV := o.Attr("value")
				if !hasV {
					v = cleanText(o.Text())
				}
				fld.Options = append(fld.Options, Option{Value: v, Label: cleanText(o.Text())})
				if _, sel := o.Attr("selected"); sel {
					if fld.Multiple {
						fld.Values = append(fld.Values, v)
						if fld.Value == "" {
							fld.Value = v
						}
					} else {
						fld.Value = v
					}
				}
			})
			if fld.Multiple {
				break // multiple: без selected ничего не отправляется, первый option не подставляется
			}
			if fld.Value == "" {
				if _, hasSel := s.Find("option[selected]").First().Attr("selected"); !hasSel && len(fld.Options) > 0 {
					fld.Value = fld.Options[0].Value // браузер отправит первый вариант
				}
			}
		default: // input
			t := strings.ToLower(attrOr(s, "type", "text"))
			v, _ := s.Attr("value")
			switch t {
			case "submit", "button", "image", "file", "reset":
				return
			case "hidden":
				fld.Type, fld.Value = FieldHidden, v
			case "checkbox":
				fld.Type = FieldCheckbox
				if _, hasV := s.Attr("value"); hasV {
					fld.CheckedValue, fld.emptyValue = v, v == ""
				} else {
					fld.CheckedValue = "on"
				}
				if _, ch := s.Attr("checked"); ch {
					fld.Checked = true
					fld.Value = fld.CheckedValue
				}
			case "radio":
				idx, ok := radios[name]
				if !ok {
					fld.Type = FieldRadio
					lf.Fields = append(lf.Fields, fld)
					idx = len(lf.Fields) - 1
					radios[name] = idx
				}
				rf := &lf.Fields[idx]
				rf.Options = append(rf.Options, Option{Value: v, Label: labels.radio(s)})
				if _, ch := s.Attr("checked"); ch {
					rf.Value = v
				}
				return
			default:
				fld.Type, fld.Value = FieldText, v
			}
		}
		lf.Fields = append(lf.Fields, fld)
	})
	if len(lf.Fields) == 0 {
		return nil, &ParseError{Op: "lot form", Reason: "form has no fields"}
	}
	if v, ok := lf.Get("offer_id"); ok {
		lf.LotID, _ = strconv.ParseInt(v, 10, 64)
	}
	if v, ok := lf.Get("node_id"); ok {
		lf.NodeID, _ = strconv.ParseInt(v, 10, 64)
	}
	return lf, nil
}

func attrOr(s *goquery.Selection, name, def string) string {
	if v, ok := s.Attr(name); ok {
		return v
	}
	return def
}

func hiddenGroup(s *goquery.Selection) bool {
	return s.ParentsFiltered(".form-group.hidden, .hidden").Length() > 0
}

// maxLotFormFields — сколько полей формы лота разбирается. В настоящей форме их десятки; предел
// не даёт ответу с огромным числом полей занять CPU надолго.
const maxLotFormFields = 1000

// labelIndex — подписи полей формы, собранные за один проход: поиск подписи для каждого поля
// заново по всей форме был бы квадратичным по размеру ответа.
type labelIndex struct {
	byFor map[string]string          // label[for] -> текст первой такой подписи
	group map[*html.Node]*groupLabel // .form-group -> его первая подпись (nil — подписи нет)
}

type groupLabel struct{ text string }

func newLabelIndex(form *goquery.Selection) *labelIndex {
	li := &labelIndex{byFor: map[string]string{}, group: map[*html.Node]*groupLabel{}}
	form.Find("label").Each(func(_ int, l *goquery.Selection) {
		if f, ok := l.Attr("for"); ok && f != "" {
			if _, seen := li.byFor[f]; !seen {
				li.byFor[f] = labelText(l)
			}
		}
	})
	return li
}

func (li *labelIndex) field(s *goquery.Selection) string {
	if id, ok := s.Attr("id"); ok && id != "" {
		if t, ok := li.byFor[id]; ok {
			return t
		}
	}
	if g := s.Closest(".form-group"); g.Length() > 0 {
		n := g.Get(0)
		gl, cached := li.group[n]
		if !cached {
			if l := g.Find(".control-label, label").First(); l.Length() > 0 {
				gl = &groupLabel{text: labelText(l)}
			}
			li.group[n] = gl
		}
		if gl != nil {
			return gl.text
		}
	}
	return cleanText(attrOr(s, "placeholder", ""))
}

// Подпись поля — короткий текст. Предел обхода не даёт подписи с огромным (или вложенным в другие
// подписи) содержимым превратить разбор формы в «число полей × размер ответа».
const (
	maxLabelBytes = 1000
	maxLabelNodes = 5000
)

// labelText — текст подписи (как Selection.Text, затем cleanText), не больше maxLabelBytes байт
// и не дальше maxLabelNodes узлов от начала подписи.
func labelText(l *goquery.Selection) string {
	if l.Length() == 0 {
		return ""
	}
	var b strings.Builder
	nodes := 0
	var walk func(n *html.Node) bool
	walk = func(n *html.Node) bool {
		nodes++
		if nodes > maxLabelNodes || b.Len() >= maxLabelBytes {
			return false
		}
		if n.Type == html.TextNode {
			b.WriteString(n.Data)
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			if !walk(c) {
				return false
			}
		}
		return true
	}
	walk(l.Get(0))
	t := b.String()
	if len(t) > maxLabelBytes {
		t = strings.ToValidUTF8(t[:maxLabelBytes], "")
	}
	return cleanText(t)
}

func (li *labelIndex) radio(s *goquery.Selection) string {
	if l := s.Closest("label"); l.Length() > 0 {
		return labelText(l)
	}
	return li.field(s)
}

// SaveLot отправляет форму на POST /lots/offerSave. Отправляются все поля, как это делает браузер
// (включая скрытые); csrf_token подставляется актуальный. Отказ сайта возвращается как *LotSaveError.
func (c *Client) SaveLot(ctx context.Context, f *LotForm) error {
	if f == nil || len(f.Fields) == 0 {
		return errors.New("funpay: empty lot form")
	}
	if err := c.ensureInit(ctx); err != nil {
		return err
	}
	return c.postOffer(ctx, f.LotID, func() url.Values {
		v := url.Values{}
		for _, fl := range f.Fields {
			if fl.Type == FieldCheckbox {
				if !fl.Checked && fl.Value == "" {
					continue // неотмеченный checkbox браузер не отправляет
				}
				val := fl.Value
				if val == "" {
					val = fl.checkedValue() // отмечен с пустым value: уйдёт пустая строка
				}
				v.Add(fl.Name, val)
				continue
			}
			if fl.Type == FieldRadio && fl.Value == "" {
				continue // radio без выбора браузер не отправляет
			}
			if fl.Multiple {
				for _, mv := range fl.Values {
					v.Add(fl.Name, mv)
				}
				continue
			}
			if fl.Name == "csrf_token" {
				continue
			}
			v.Add(fl.Name, fl.Value)
		}
		v.Set("csrf_token", c.csrfToken())
		if !v.Has("location") {
			v.Set("location", "trade")
		}
		return v
	})
}

// DeleteLot удаляет лот: POST /lots/offerSave с deleted=1.
func (c *Client) DeleteLot(ctx context.Context, lotID int64) error {
	if lotID <= 0 {
		return errors.New("funpay: invalid lot id")
	}
	if err := c.ensureInit(ctx); err != nil {
		return err
	}
	return c.postOffer(ctx, lotID, func() url.Values {
		return url.Values{
			"csrf_token": {c.csrfToken()},
			"offer_id":   {strconv.FormatInt(lotID, 10)},
			"deleted":    {"1"},
		}
	})
}

func (c *Client) postOffer(ctx context.Context, lotID int64, build func() url.Values) error {
	return c.withReauth(ctx, func() error {
		body, err := c.do(ctx, "/lots/offerSave", build(), true)
		if err != nil {
			return err
		}
		var resp struct {
			Done   json.RawMessage `json:"done"`
			Error  json.RawMessage `json:"error"`
			Errors json.RawMessage `json:"errors"`
		}
		if err := json.Unmarshal(body, &resp); err != nil {
			return &ParseError{Op: "save lot", Reason: "response is not valid JSON"}
		}
		se := &LotSaveError{LotID: lotID, FieldErrors: map[string]string{}}
		failed := false
		if truthy(resp.Error) {
			failed = true
			var s string
			if json.Unmarshal(resp.Error, &s) == nil {
				se.Message = cleanText(s)
			}
		}
		if hasOfferFieldErrors(resp.Errors) {
			failed = true
			parseFieldErrors(resp.Errors, se.FieldErrors)
		}
		if failed {
			return se
		}
		if strings.TrimSpace(string(resp.Done)) != "true" {
			return &ParseError{Op: "save lot", Reason: "response does not confirm success"}
		}
		return nil
	})
}

// Empty collections contain no field errors; unknown nonempty values remain failures.
func hasOfferFieldErrors(raw json.RawMessage) bool {
	if !truthy(raw) {
		return false
	}
	var list []json.RawMessage
	if json.Unmarshal(raw, &list) == nil {
		return len(list) != 0
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) == nil {
		return len(fields) != 0
	}
	return true
}

// parseFieldErrors понимает оба формата: [["field","text"],...] и {"field":"text"}.
func parseFieldErrors(raw json.RawMessage, into map[string]string) {
	var pairs [][]string
	if json.Unmarshal(raw, &pairs) == nil {
		for _, p := range pairs {
			if len(p) >= 2 {
				into[p[0]] = cleanText(p[1])
			}
		}
		return
	}
	var m map[string]string
	if json.Unmarshal(raw, &m) == nil {
		for k, v := range m {
			into[k] = cleanText(v)
		}
	}
}

// maxRaiseWait - предел срока до следующего поднятия, секунд: ответ сайта не должен остановить поднятие навсегда.
const maxRaiseWait = 24 * 3600

// Raised - лоты подняты. Wait - через сколько секунд можно снова; 0, если сайт не сообщил.
type Raised struct {
	Message string
	Wait    int
}

// UserID возвращает id владельца ключа на FunPay; 0, если Init ещё не выполнялся.
func (c *Client) UserID() int64 {
	id, _ := c.me()
	return id
}

// RaiseLots поднимает лоты разделов nodeIDs игры gameID: POST /lots/raise. Перерыв между поднятиями у FunPay общий
// на всю игру, поэтому её разделы передаются одним запросом. Отказ ("подождите N часов") - *RaiseError.
func (c *Client) RaiseLots(ctx context.Context, gameID int64, nodeIDs []int64) (Raised, error) {
	if gameID <= 0 || len(nodeIDs) == 0 || slices.Min(nodeIDs) <= 0 {
		return Raised{}, errors.New("funpay: invalid game or node id")
	}
	if err := c.ensureInit(ctx); err != nil {
		return Raised{}, err
	}
	var out Raised
	err := c.withReauth(ctx, func() error {
		resp, err := c.postRaise(ctx, gameID, nodeIDs)
		if err != nil {
			return err
		}
		if window := resp.modal(); window != "" {
			// Сайт просит отметить разделы в окне. Отвечаем, как его кнопка, но только своими разделами.
			offered := modalNodes(window)
			nodes := slices.DeleteFunc(slices.Clone(nodeIDs), func(id int64) bool { return !slices.Contains(offered, id) })
			if len(nodes) == 0 {
				return &RaiseError{Message: "Сайт не предложил поднять эти разделы"}
			}
			if resp, err = c.postRaise(ctx, gameID, nodes); err != nil {
				return err
			}
			if resp.modal() != "" {
				return &RaiseError{Message: "Сайт повторно просит выбрать разделы"}
			}
		}
		msg := cleanText(resp.Msg)
		wait := int(min(max(int64(resp.Wait), 0), maxRaiseWait))
		switch {
		case truthy(resp.Error):
			if wait == 0 {
				wait = waitFromText(msg)
			}
			return &RaiseError{Message: msg, Wait: wait}
		case resp.URL != "":
			return &RaiseError{Message: "FunPay просит подтвердить поднятие в браузере", Wait: wait, Confirm: true}
		case len(resp.Error) == 0 && msg == "":
			return &ParseError{Op: "raise", Reason: "response has no result"}
		}
		out = Raised{Message: msg, Wait: wait}
		return nil
	})
	return out, err
}

type raiseResponse struct {
	Error json.RawMessage `json:"error"`
	Msg   string          `json:"msg"`
	URL   string          `json:"url"`
	Wait  flexInt         `json:"wait"`
	Modal json.RawMessage `json:"modal"`
}

func (r *raiseResponse) modal() string {
	var window string
	_ = json.Unmarshal(r.Modal, &window) // не строка - окна нет
	return window
}

func (c *Client) postRaise(ctx context.Context, gameID int64, nodeIDs []int64) (*raiseResponse, error) {
	form := url.Values{"game_id": {strconv.FormatInt(gameID, 10)}, "node_id": {strconv.FormatInt(nodeIDs[0], 10)}}
	for _, id := range nodeIDs {
		form.Add("node_ids[]", strconv.FormatInt(id, 10))
	}
	body, err := c.do(ctx, "/lots/raise", form, true)
	if err != nil {
		return nil, err
	}
	var resp raiseResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, &ParseError{Op: "raise", Reason: "response is not valid JSON"}
	}
	return &resp, nil
}

// modalNodes - разделы, которые сайт предлагает отметить в окне поднятия.
func modalNodes(window string) []int64 {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(window))
	if err != nil {
		return nil
	}
	var out []int64
	doc.Find(`input[type="checkbox"]`).Each(func(_ int, in *goquery.Selection) {
		v, _ := in.Attr("value")
		if id, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64); err == nil && id > 0 {
			out = append(out, id)
		}
	})
	return out
}

var waitTokenRe = regexp.MustCompile(`\d+|\p{L}+`)

// waitFromText достаёт срок из отказа вроде «Подождите 3 часа.», в секундах; 0 - срока в тексте нет.
// Сайт округляет срок вверх, поэтому из одной единицы вычитается часть: лишняя попытка лучше лишнего часа ожидания.
func waitFromText(s string) int {
	total, units, num := 0, 0, -1
	one := 0
	for _, t := range waitTokenRe.FindAllString(strings.ToLower(s), -1) {
		if t[0] >= '0' && t[0] <= '9' {
			n, err := strconv.Atoi(t)
			if err != nil || n > maxRaiseWait {
				n = maxRaiseWait
			}
			num = n
			continue
		}
		starts := func(prefixes ...string) bool {
			return slices.ContainsFunc(prefixes, func(p string) bool { return strings.HasPrefix(t, p) })
		}
		n := num
		num = -1
		switch {
		case starts("секунд", "second"):
			total += max(n, 0)
			one = n
			if n < 0 {
				one = 2
			}
		case starts("минут", "хвилин", "minute"):
			total += max(n, 1) * 60
			one = max(n-1, 1) * 60
		case t == "час", t == "часа", t == "часов", starts("годин", "hour"):
			total += max(n, 1) * 3600
			one = n*3600 - 1800
			if n < 0 {
				one = 3600
			}
		default:
			continue
		}
		units++
	}
	if units == 1 {
		total = one
	}
	return min(max(total, 0), maxRaiseWait)
}
