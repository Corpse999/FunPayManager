package core

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"unicode/utf8"

	"funpay-manager/internal/accounts"
	"funpay-manager/internal/funpay"
	"funpay-manager/internal/plugins"
)

func itoa(n int) string { return strconv.Itoa(n) }

func errText(msg string) error { return errors.New(msg) }

// ---- аккаунты ----

func (c *Core) ListAccounts() ([]accounts.Public, error) {
	s, err := c.need()
	if err != nil {
		return nil, err
	}
	l, err := s.accs.List()
	return l, c.wrap(err)
}

func (c *Core) AddAccount(in AccountInput) (accounts.Public, error) {
	s, err := c.need()
	if err != nil {
		return accounts.Public{}, err
	}
	a := accounts.Account{
		Name: in.Name, GoldenKey: in.GoldenKey, UserAgent: in.UserAgent, Enabled: in.Enabled,
		Proxy: accounts.Proxy{Enabled: in.ProxyEnabled, Type: in.ProxyType, Host: in.ProxyHost, Port: in.ProxyPort,
			Username: in.ProxyUsername, Password: in.ProxyPassword},
	}
	res, err := s.accs.Add(a)
	if err != nil {
		return accounts.Public{}, c.wrap(err, in.GoldenKey, in.ProxyPassword)
	}
	c.logf(s, res.ID, "info", "core", "добавлен аккаунт «"+res.Name+"»")
	c.startWorker(s, res.ID)
	return res.Public(), nil
}

// ImportAccount добавляет аккаунт с заданным ID (перенос с ПК). Повтор с тем же ID ничего не меняет
// и возвращает существующий аккаунт.
func (c *Core) ImportAccount(in AccountInput) (accounts.Public, error) {
	s, err := c.need()
	if err != nil {
		return accounts.Public{}, err
	}
	a := accounts.Account{
		ID: in.ID, Name: in.Name, GoldenKey: in.GoldenKey, UserAgent: in.UserAgent, Enabled: in.Enabled,
		Proxy: accounts.Proxy{Enabled: in.ProxyEnabled, Type: in.ProxyType, Host: in.ProxyHost, Port: in.ProxyPort,
			Username: in.ProxyUsername, Password: in.ProxyPassword},
	}
	res, created, err := s.accs.Import(a)
	if err != nil {
		return accounts.Public{}, c.wrap(err, in.GoldenKey, in.ProxyPassword)
	}
	if created {
		c.logf(s, res.ID, "info", "core", "импортирован аккаунт «"+res.Name+"»")
		c.startWorker(s, res.ID)
	}
	return res.Public(), nil
}

func (c *Core) UpdateAccount(in AccountInput) (accounts.Public, error) {
	s, err := c.need()
	if err != nil {
		return accounts.Public{}, err
	}
	old, err := s.accs.Get(in.ID)
	if err != nil {
		return accounts.Public{}, c.wrap(err)
	}
	a := old
	a.Name, a.UserAgent, a.Enabled = in.Name, in.UserAgent, in.Enabled
	if in.GoldenKey != "" {
		a.GoldenKey = in.GoldenKey
	}
	a.Proxy.Enabled, a.Proxy.Type, a.Proxy.Host, a.Proxy.Port = in.ProxyEnabled, in.ProxyType, in.ProxyHost, in.ProxyPort
	if in.ClearProxyAuth {
		a.Proxy.Username, a.Proxy.Password = "", ""
	} else {
		// Пароль никогда не подставляем здесь: «не менять» решает accounts.Update, и только если
		// адрес прокси не менялся (иначе старый пароль ушёл бы на новый хост).
		if in.ProxyUsername != "" {
			a.Proxy.Username = in.ProxyUsername
		}
		a.Proxy.Password = in.ProxyPassword
	}
	res, err := s.accs.Update(a)
	if err != nil {
		return accounts.Public{}, c.wrap(err, in.GoldenKey, in.ProxyPassword)
	}
	c.logf(s, res.ID, "info", "core", "изменён аккаунт «"+res.Name+"»")
	c.startWorker(s, res.ID)
	return res.Public(), nil
}

func (c *Core) DeleteAccount(id string) error {
	s, err := c.need()
	if err != nil {
		return err
	}
	s.lcMu.Lock()
	old, _ := s.accs.Get(id)
	c.stopWorkerLocked(s, id)
	err = s.accs.Delete(id)
	if err == nil {
		_ = s.st.KVDelete(raiseKV, id)
	}
	s.lcMu.Unlock()
	if err != nil {
		return c.wrap(err)
	}
	c.accountOff(s, id, old.Name)
	c.logf(s, id, "info", "core", "аккаунт удалён")
	return nil
}

// Statuses — статусы всех аккаунтов (у выключенных — disabled).
func (c *Core) Statuses() ([]AccountStatus, error) {
	s, err := c.need()
	if err != nil {
		return nil, err
	}
	list, err := s.accs.List()
	if err != nil {
		return nil, c.wrap(err)
	}
	out := make([]AccountStatus, 0, len(list))
	for _, p := range list {
		st := AccountStatus{AccountID: p.ID, State: StateDisabled}
		s.wmu.Lock()
		w := s.workers[p.ID]
		s.wmu.Unlock()
		if w != nil {
			st = w.getStatus()
		}
		out = append(out, st)
	}
	return out, nil
}

// ---- чаты ----

func (c *Core) GetChats(ctx context.Context, accountID string) ([]ChatDTO, error) {
	s, err := c.need()
	if err != nil {
		return nil, err
	}
	return c.getChats(ctx, s, accountID)
}

func (c *Core) getChats(ctx context.Context, s *session, accountID string) ([]ChatDTO, error) {
	cl, w, err := c.clientFor(s, accountID)
	if err != nil {
		return nil, c.wrap(err)
	}
	ctx, cancel := s.opCtx(ctx)
	defer cancel()
	list, err := cl.Chats(ctx)
	if err != nil {
		return nil, c.wrap(err, w.secrets()...)
	}
	out := make([]ChatDTO, 0, len(list))
	for _, ch := range list {
		out = append(out, ChatDTO{ID: ch.ID, Name: ch.Name, LastMessage: ch.LastMessage, LastMessageID: ch.LastMessageID,
			Unread: ch.Unread, Time: ch.Time, PartnerID: ch.PartnerID})
	}
	return out, nil
}

func (c *Core) GetChatHistory(ctx context.Context, accountID string, chatID, beforeID int64) ([]MessageDTO, error) {
	s, err := c.need()
	if err != nil {
		return nil, err
	}
	if chatID <= 0 || beforeID < 0 {
		return nil, errText("Некорректный идентификатор чата")
	}
	cl, w, err := c.clientFor(s, accountID)
	if err != nil {
		return nil, c.wrap(err)
	}
	ctx, cancel := s.opCtx(ctx)
	defer cancel()
	h, err := cl.ChatHistory(ctx, chatID, beforeID)
	if err != nil {
		return nil, c.wrap(err, w.secrets()...)
	}
	out := make([]MessageDTO, 0, len(h))
	for _, m := range h {
		m.ChatID = chatID
		out = append(out, toMessageDTO(m))
	}
	return out, nil
}

// GetChatImage скачивает картинку из сообщения через клиент аккаунта (его прокси)
// и возвращает data:-URL: CSP интерфейса не пускает внешние картинки напрямую.
func (c *Core) GetChatImage(ctx context.Context, accountID, imageURL string) (string, error) {
	s, err := c.need()
	if err != nil {
		return "", err
	}
	cl, w, err := c.clientFor(s, accountID)
	if err != nil {
		return "", c.wrap(err)
	}
	ctx, cancel := s.opCtx(ctx)
	defer cancel()
	data, err := cl.FetchImage(ctx, imageURL)
	if err != nil {
		if errors.Is(err, funpay.ErrImageNotAllowed) {
			return "", errText("Картинка не с сервера FunPay, загрузка отменена")
		}
		if errors.Is(err, funpay.ErrBadImage) {
			return "", errText("Показываются только картинки JPEG и PNG размером до 8 МБ")
		}
		return "", c.wrap(err, w.secrets()...)
	}
	return data, nil
}

func toMessageDTO(m funpay.Message) MessageDTO {
	return MessageDTO{ID: m.ID, ChatID: m.ChatID, AuthorID: m.AuthorID, Author: m.Author, Text: m.Text,
		ImageURL: m.ImageURL, Time: m.Time, Mine: m.Mine, System: m.System, ReviewOrder: m.ReviewOrder}
}

func (c *Core) SendMessage(ctx context.Context, accountID string, chatID int64, text string) error {
	s, err := c.need()
	if err != nil {
		return err
	}
	if err := c.sendMessage(ctx, s, accountID, chatID, text); err != nil {
		return err
	}
	c.logf(s, accountID, "info", "core", "отправлено сообщение в чат "+strconv.FormatInt(chatID, 10))
	return nil
}

func (c *Core) sendMessage(ctx context.Context, s *session, accountID string, chatID int64, text string) error {
	if chatID <= 0 {
		return errText("Некорректный идентификатор чата")
	}
	if strings.TrimSpace(text) == "" {
		return errText("Сообщение пустое")
	}
	if n := utf8.RuneCountInString(text); n > MaxMessageRunes {
		return errText("Сообщение слишком длинное: " + itoa(n) + " из " + itoa(MaxMessageRunes) + " символов")
	}
	cl, w, err := c.clientFor(s, accountID)
	if err != nil {
		return c.wrap(err)
	}
	ctx, cancel := s.opCtx(ctx)
	defer cancel()
	return c.wrapAction(cl.SendMessage(ctx, chatID, text), w.secrets()...)
}

// OrderReview читает отзыв покупателя к заказу orderID (номер без «#»).
func (c *Core) OrderReview(ctx context.Context, accountID, orderID string) (OrderReviewDTO, error) {
	s, err := c.need()
	if err != nil {
		return OrderReviewDTO{}, err
	}
	return c.orderReview(ctx, s, accountID, orderID)
}

func (c *Core) orderReview(ctx context.Context, s *session, accountID, orderID string) (OrderReviewDTO, error) {
	if !funpay.ValidOrderID(orderID) {
		return OrderReviewDTO{}, errText("Некорректный номер заказа")
	}
	cl, w, err := c.clientFor(s, accountID)
	if err != nil {
		return OrderReviewDTO{}, c.wrap(err)
	}
	ctx, cancel := s.opCtx(ctx)
	defer cancel()
	r, err := cl.OrderReview(ctx, orderID)
	if err != nil {
		return OrderReviewDTO{}, c.wrap(err, w.secrets()...)
	}
	return OrderReviewDTO{Exists: r.Exists, Stars: r.Stars, Text: r.Text, HasReply: r.HasReply, Lot: r.Lot}, nil
}

// replyReview публикует ответ продавца на отзыв к заказу orderID.
func (c *Core) replyReview(ctx context.Context, s *session, accountID, orderID, text string) error {
	if !funpay.ValidOrderID(orderID) {
		return errText("Некорректный номер заказа")
	}
	if strings.TrimSpace(text) == "" {
		return errText("Ответ на отзыв пустой")
	}
	if n := utf8.RuneCountInString(text); n > MaxReviewReplyRunes {
		return errText("Ответ на отзыв слишком длинный: " + itoa(n) + " из " + itoa(MaxReviewReplyRunes) + " символов")
	}
	cl, w, err := c.clientFor(s, accountID)
	if err != nil {
		return c.wrap(err)
	}
	ctx, cancel := s.opCtx(ctx)
	defer cancel()
	return c.wrapAction(cl.ReplyReview(ctx, orderID, text), w.secrets()...)
}

func (c *Core) MarkChatRead(ctx context.Context, accountID string, chatID int64) error {
	s, err := c.need()
	if err != nil {
		return err
	}
	if chatID <= 0 {
		return errText("Некорректный идентификатор чата")
	}
	cl, w, err := c.clientFor(s, accountID)
	if err != nil {
		return c.wrap(err)
	}
	ctx, cancel := s.opCtx(ctx)
	defer cancel()
	return c.wrap(cl.MarkChatRead(ctx, chatID), w.secrets()...)
}

// GetUserStatus возвращает статус пользователя FunPay (для заголовка чата).
func (c *Core) GetUserStatus(ctx context.Context, accountID string, userID int64) (UserStatusDTO, error) {
	s, err := c.need()
	if err != nil {
		return UserStatusDTO{}, err
	}
	if userID <= 0 {
		return UserStatusDTO{}, errText("Некорректный идентификатор пользователя")
	}
	cl, w, err := c.clientFor(s, accountID)
	if err != nil {
		return UserStatusDTO{}, c.wrap(err)
	}
	ctx, cancel := s.opCtx(ctx)
	defer cancel()
	st, err := cl.UserStatusOf(ctx, userID)
	if err != nil {
		return UserStatusDTO{}, c.wrap(err, w.secrets()...)
	}
	return UserStatusDTO{Online: st.Online, Text: st.Text}, nil
}

// ---- шаблоны ----

func checkTemplate(title, text string) (string, string, error) {
	title, text = strings.TrimSpace(title), strings.TrimSpace(text)
	if title == "" || utf8.RuneCountInString(title) > maxTemplateName {
		return "", "", errText("Название шаблона: от 1 до 100 символов")
	}
	if text == "" || utf8.RuneCountInString(text) > maxTemplateText {
		return "", "", errText("Текст шаблона: от 1 до 2000 символов")
	}
	return title, text, nil
}

func (c *Core) ListTemplates() ([]TemplateDTO, error) {
	s, err := c.need()
	if err != nil {
		return nil, err
	}
	l, err := s.st.ListTemplates()
	if err != nil {
		return nil, c.wrap(err)
	}
	out := make([]TemplateDTO, 0, len(l))
	for _, t := range l {
		out = append(out, TemplateDTO{ID: t.ID, Title: t.Title, Text: t.Text})
	}
	return out, nil
}

func (c *Core) AddTemplate(title, text string) (TemplateDTO, error) {
	s, err := c.need()
	if err != nil {
		return TemplateDTO{}, err
	}
	title, text, err = checkTemplate(title, text)
	if err != nil {
		return TemplateDTO{}, err
	}
	t, err := s.st.AddTemplate(title, text)
	if err != nil {
		return TemplateDTO{}, c.wrap(err)
	}
	return TemplateDTO{ID: t.ID, Title: t.Title, Text: t.Text}, nil
}

func (c *Core) UpdateTemplate(id int64, title, text string) error {
	s, err := c.need()
	if err != nil {
		return err
	}
	title, text, err = checkTemplate(title, text)
	if err != nil {
		return err
	}
	return c.wrap(s.st.UpdateTemplate(id, title, text))
}

func (c *Core) DeleteTemplate(id int64) error {
	s, err := c.need()
	if err != nil {
		return err
	}
	return c.wrap(s.st.DeleteTemplate(id))
}

// ---- лоты ----

func (c *Core) GetLots(ctx context.Context, accountID string) ([]LotDTO, error) {
	s, err := c.need()
	if err != nil {
		return nil, err
	}
	return c.getLots(ctx, s, accountID)
}

func (c *Core) getLots(ctx context.Context, s *session, accountID string) ([]LotDTO, error) {
	cl, w, err := c.clientFor(s, accountID)
	if err != nil {
		return nil, c.wrap(err)
	}
	ctx, cancel := s.opCtx(ctx)
	defer cancel()
	list, err := cl.MyLots(ctx)
	if err != nil {
		return nil, c.wrap(err, w.secrets()...)
	}
	out := make([]LotDTO, 0, len(list))
	for _, l := range list {
		out = append(out, LotDTO{ID: l.ID, Title: l.Title, Price: l.Price, PriceText: l.PriceText, Currency: l.Currency,
			Amount: l.Amount, Server: l.Server, Side: l.Side, AutoDelivery: l.AutoDelivery, Active: l.Active,
			NodeID: l.NodeID, Category: l.Category, IsChips: l.IsChips})
	}
	return out, nil
}

func toFormDTO(f *funpay.LotForm) *LotFormDTO {
	d := &LotFormDTO{LotID: f.LotID, NodeID: f.NodeID, Fields: make([]FieldDTO, 0, len(f.Fields))}
	for _, fl := range f.Fields {
		fd := FieldDTO{Name: fl.Name, Label: fl.Label, Type: string(fl.Type), Value: fl.Value, Required: fl.Required,
			Options: make([]OptionDTO, 0, len(fl.Options)), Multiple: fl.Multiple, Values: []string{}}
		if fl.Type == funpay.FieldCheckbox {
			fd.Checked = fl.Checked
		}
		if fl.Multiple {
			fd.Values = append(fd.Values, fl.Values...)
		}
		for _, o := range fl.Options {
			fd.Options = append(fd.Options, OptionDTO{Value: o.Value, Label: o.Label})
		}
		d.Fields = append(d.Fields, fd)
	}
	return d
}

func (c *Core) GetLotForm(ctx context.Context, accountID string, lotID int64) (*LotFormDTO, error) {
	s, err := c.need()
	if err != nil {
		return nil, err
	}
	if lotID <= 0 {
		return nil, errText("Некорректный идентификатор лота")
	}
	cl, w, err := c.clientFor(s, accountID)
	if err != nil {
		return nil, c.wrap(err)
	}
	ctx, cancel := s.opCtx(ctx)
	defer cancel()
	f, err := cl.LotForm(ctx, lotID)
	if err != nil {
		return nil, c.wrap(err, w.secrets()...)
	}
	return toFormDTO(f), nil
}

func (c *Core) GetNewLotForm(ctx context.Context, accountID string, nodeID int64) (*LotFormDTO, error) {
	s, err := c.need()
	if err != nil {
		return nil, err
	}
	if nodeID <= 0 {
		return nil, errText("Некорректный ID категории")
	}
	cl, w, err := c.clientFor(s, accountID)
	if err != nil {
		return nil, c.wrap(err)
	}
	ctx, cancel := s.opCtx(ctx)
	defer cancel()
	f, err := cl.NewLotForm(ctx, nodeID)
	if err != nil {
		return nil, c.wrap(err, w.secrets()...)
	}
	return toFormDTO(f), nil
}

// SaveLot применяет values к свежей форме лота (lotID>0) или новой формы категории nodeID и сохраняет.
// Значения: строка (text/textarea/select/radio), bool (checkbox), массив строк (select multiple).
// base — исходные значения тех же полей: если на сайте значение уже другое, лот не сохраняется (иначе, например,
// вернулись бы проданные ключи автовыдачи). nil — без проверки (старая панель).
// Скрытые поля формы с фронтенда не принимаются. Отказ сайта возвращается в результате, а не как ошибка.
func (c *Core) SaveLot(ctx context.Context, accountID string, lotID, nodeID int64, values, base map[string]any) (*SaveLotResult, error) {
	s, err := c.need()
	if err != nil {
		return nil, err
	}
	if lotID < 0 || nodeID < 0 || (lotID == 0 && nodeID == 0) {
		return nil, errText("Некорректный идентификатор лота или категории")
	}
	cl, w, err := c.clientFor(s, accountID)
	if err != nil {
		return nil, c.wrap(err)
	}
	ctx, cancel := s.opCtx(ctx)
	defer cancel()
	var f *funpay.LotForm
	if lotID > 0 {
		f, err = cl.LotForm(ctx, lotID)
	} else {
		f, err = cl.NewLotForm(ctx, nodeID)
	}
	if err != nil {
		return nil, c.wrap(err, w.secrets()...)
	}
	fields := map[string]funpay.FormField{}
	for _, fl := range f.Fields {
		if _, dup := fields[fl.Name]; !dup {
			fields[fl.Name] = fl
		}
	}
	bad := func(name string) (*SaveLotResult, error) {
		return &SaveLotResult{Message: "Недопустимое значение", FieldErrors: map[string]string{name: "Недопустимое значение"}}, nil
	}
	conflicts := map[string]string{}
	for name, v := range values {
		fl, ok := fields[name]
		if base != nil && (!ok || fl.Type == funpay.FieldHidden) {
			conflicts[name] = "Поля больше нет в форме"
			continue
		}
		if !ok || fl.Type == funpay.FieldHidden {
			continue
		}
		if sameValue(fl, v) {
			continue // значение не менялось (в т.ч. пустой radio): форма сохранится как есть
		}
		if base != nil && !unchangedSince(fl, base[name]) {
			conflicts[name] = "Значение на сайте изменилось"
			continue
		}
		var serr error
		switch x := v.(type) {
		case bool:
			if fl.Type != funpay.FieldCheckbox {
				return bad(name)
			}
			val := ""
			if x {
				val = "on"
			}
			serr = f.Set(name, val)
		case string:
			if len(x) > 20000 {
				return nil, errText("Слишком длинное значение поля")
			}
			if fl.Multiple {
				if x == "" {
					serr = f.SetMulti(name)
				} else {
					serr = f.SetMulti(name, x)
				}
			} else {
				serr = f.Set(name, x)
			}
		case []any:
			vals := make([]string, 0, len(x))
			for _, e := range x {
				sv, ok := e.(string)
				if !ok {
					return bad(name)
				}
				vals = append(vals, sv)
			}
			serr = f.SetMulti(name, vals...)
		default:
			return bad(name)
		}
		if serr != nil {
			return bad(name)
		}
	}
	if len(conflicts) > 0 {
		return &SaveLotResult{Message: "Лот изменился на сайте, пока вы его редактировали. Ничего не сохранено: откройте лот заново и повторите правку",
			FieldErrors: conflicts}, nil
	}
	err = cl.SaveLot(ctx, f)
	var lse *funpay.LotSaveError
	if errors.As(err, &lse) {
		c.logf(s, accountID, "warn", "core", "сайт отклонил сохранение лота "+strconv.FormatInt(f.LotID, 10))
		fe := lse.FieldErrors
		if fe == nil {
			fe = map[string]string{}
		}
		return &SaveLotResult{Message: lse.Message, FieldErrors: fe}, nil
	}
	if err != nil {
		return nil, c.wrap(err, w.secrets()...)
	}
	c.logf(s, accountID, "info", "core", "лот сохранён (id "+strconv.FormatInt(f.LotID, 10)+", категория "+strconv.FormatInt(f.NodeID, 10)+")")
	return &SaveLotResult{OK: true, FieldErrors: map[string]string{}}, nil
}

func (c *Core) DeleteLot(ctx context.Context, accountID string, lotID int64) error {
	s, err := c.need()
	if err != nil {
		return err
	}
	if lotID <= 0 {
		return errText("Некорректный идентификатор лота")
	}
	cl, w, err := c.clientFor(s, accountID)
	if err != nil {
		return c.wrap(err)
	}
	ctx, cancel := s.opCtx(ctx)
	defer cancel()
	err = cl.DeleteLot(ctx, lotID)
	var lse *funpay.LotSaveError
	if errors.As(err, &lse) {
		msg := lse.Message
		if msg == "" {
			msg = "Сайт отказал в удалении лота"
		}
		return errText(msg)
	}
	if err != nil {
		return c.wrap(err, w.secrets()...)
	}
	c.logf(s, accountID, "info", "core", "лот "+strconv.FormatInt(lotID, 10)+" удалён")
	return nil
}

func (c *Core) RaiseLots(ctx context.Context, accountID string, nodeID int64) (*RaiseResult, error) {
	s, err := c.need()
	if err != nil {
		return nil, err
	}
	if nodeID <= 0 {
		return nil, errText("Некорректный ID категории")
	}
	cl, w, err := c.clientFor(s, accountID)
	if err != nil {
		return nil, c.wrap(err)
	}
	ctx, cancel := s.opCtx(ctx)
	defer cancel()
	gameID, err := cl.GameIDForNode(ctx, nodeID)
	if err != nil {
		return nil, c.wrap(err, w.secrets()...)
	}
	res, err := cl.RaiseLots(ctx, gameID, []int64{nodeID})
	var re *funpay.RaiseError
	if errors.As(err, &re) {
		m := re.Message
		if m == "" {
			m = "Поднять лоты сейчас нельзя"
		}
		return &RaiseResult{Message: m, Wait: re.Wait}, nil
	}
	if err != nil {
		return nil, c.wrap(err, w.secrets()...)
	}
	c.logf(s, accountID, "info", "core", "подняты лоты категории "+strconv.FormatInt(nodeID, 10))
	return &RaiseResult{OK: true, Message: cmp.Or(res.Message, "Лоты подняты"), Wait: res.Wait}, nil
}

// ---- плагины ----

func (c *Core) ListPlugins() ([]plugins.PluginInfo, error) {
	s, err := c.need()
	if err != nil {
		return nil, err
	}
	return s.pm.Scan(), nil
}

func (c *Core) EnablePlugin(id string) error {
	s, err := c.need()
	if err != nil {
		return err
	}
	if err := s.pm.Enable(id); err != nil {
		return c.wrap(err)
	}
	c.logf(s, "", "info", "core", "включён плагин "+id)
	return nil
}

// InstallPlugin устанавливает или заменяет плагин из набора файлов (путь со «/» → содержимое).
func (c *Core) InstallPlugin(files map[string][]byte) (plugins.PluginInfo, error) {
	s, err := c.need()
	if err != nil {
		return plugins.PluginInfo{}, err
	}
	info, err := s.pm.Install(files)
	if err != nil {
		return plugins.PluginInfo{}, c.wrap(err)
	}
	c.logf(s, "", "info", "core", "установлен плагин "+info.ID)
	return info, nil
}

// DeletePlugin останавливает и удаляет плагин вместе с его папкой, настройками и данными.
func (c *Core) DeletePlugin(id string) error {
	s, err := c.need()
	if err != nil {
		return err
	}
	if err := s.pm.Delete(id); err != nil {
		return c.wrap(err)
	}
	c.logf(s, "", "info", "core", "удалён плагин "+id)
	return nil
}

func (c *Core) DisablePlugin(id string) error {
	s, err := c.need()
	if err != nil {
		return err
	}
	if err := s.pm.Disable(id); err != nil {
		return c.wrap(err)
	}
	c.logf(s, "", "info", "core", "выключен плагин "+id)
	return nil
}

func (c *Core) ReloadPlugin(id string) error {
	s, err := c.need()
	if err != nil {
		return err
	}
	return c.wrap(s.pm.Reload(id))
}

func (c *Core) ReloadPlugins() ([]plugins.PluginInfo, error) {
	s, err := c.need()
	if err != nil {
		return nil, err
	}
	return s.pm.ReloadAll(), nil
}

func (c *Core) PluginSettings(id string) ([]plugins.SettingView, error) {
	s, err := c.need()
	if err != nil {
		return nil, err
	}
	v, err := s.pm.Settings(id)
	return v, c.wrap(err)
}

func (c *Core) SetPluginSettings(id string, values map[string]any) error {
	s, err := c.need()
	if err != nil {
		return err
	}
	return c.wrap(s.pm.SetSettings(id, values))
}

func (c *Core) PluginTabs() ([]plugins.TabInfo, error) {
	s, err := c.need()
	if err != nil {
		return nil, err
	}
	t := s.pm.Tabs()
	if t == nil {
		t = []plugins.TabInfo{}
	}
	return t, nil
}

// RenderPluginTab возвращает проверенное дерево компонентов как JSON-строку.
func (c *Core) RenderPluginTab(pluginID, tabID string) (string, error) {
	s, err := c.need()
	if err != nil {
		return "", err
	}
	raw, err := s.pm.RenderTab(pluginID, tabID)
	if err != nil {
		return "", c.wrap(err)
	}
	if !json.Valid(raw) {
		return "", errText("Плагин вернул некорректный интерфейс")
	}
	return string(raw), nil
}

func (c *Core) PluginTabAction(pluginID, tabID, actionID string, values map[string]any) error {
	s, err := c.need()
	if err != nil {
		return err
	}
	return c.wrap(s.pm.TabAction(pluginID, tabID, actionID, values))
}

// ---- журнал ----

// ClearLogs очищает журнал ноды.
func (c *Core) ClearLogs() error {
	s, err := c.need()
	if err != nil {
		return err
	}
	if err := s.st.ClearLogs(); err != nil {
		return c.wrap(err)
	}
	c.logf(s, "", "warn", "core", "журнал очищен")
	return nil
}

func (c *Core) RecentLogs(limit int) ([]LogDTO, error) {
	s, err := c.need()
	if err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 1000 {
		limit = 500
	}
	l, err := s.st.RecentLogs(limit)
	if err != nil {
		return nil, c.wrap(err)
	}
	out := make([]LogDTO, 0, len(l))
	for _, e := range l {
		out = append(out, LogDTO{ID: e.ID, TS: e.TS.UnixMilli(), AccountID: e.AccountID, Level: e.Level, Source: e.Source, Message: e.Message})
	}
	return out, nil
}

// unchangedSince — осталось ли поле таким, каким его видел пользователь при открытии формы.
func unchangedSince(fl funpay.FormField, base any) bool {
	if s, ok := base.(string); ok && s == "" && fl.Type == funpay.FieldRadio {
		return fl.Value == "" // sameValue считает пустой radio «не менять», здесь важно, что вариант появился
	}
	return sameValue(fl, base)
}

// sameValue — равно ли присланное значение текущему значению поля формы.
func sameValue(fl funpay.FormField, v any) bool {
	switch x := v.(type) {
	case bool:
		return fl.Type == funpay.FieldCheckbox && x == fl.Checked
	case string:
		if fl.Multiple {
			return len(fl.Values) == 1 && fl.Values[0] == x || len(fl.Values) == 0 && x == ""
		}
		if fl.Type == funpay.FieldRadio && x == "" {
			return true // «не выбрано» не применяется
		}
		return x == fl.Value
	case []any:
		if !fl.Multiple || len(x) != len(fl.Values) {
			return false
		}
		for i, e := range x {
			if sv, ok := e.(string); !ok || sv != fl.Values[i] {
				return false
			}
		}
		return true
	}
	return false
}
