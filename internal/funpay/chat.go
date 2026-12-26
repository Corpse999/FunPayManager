package funpay

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"

	"github.com/PuerkitoBio/goquery"
)

// ChatShort - строка списка чатов.
type ChatShort struct {
	ID            int64
	Name          string // имя собеседника
	LastMessage   string // превью последнего сообщения
	LastMessageID int64  // data-node-msg; 0, если сайт не передал
	Unread        bool
	Time          string // как на сайте: "12:34", "вчера" и т. п.
	NodeName      string // служебное имя чата вида users-1-2
	PartnerID     int64  // ID собеседника из NodeName; 0, если определить не удалось
}

// UserStatus - статус пользователя со страницы профиля.
type UserStatus struct {
	Online bool
	Text   string // как на сайте: "Онлайн", "Был 5 минут назад" и т. п.
}

// Message - сообщение чата.
type Message struct {
	ID       int64
	ChatID   int64
	AuthorID int64 // 0 - системное сообщение FunPay; 0 также в превью из Poll (автор неизвестен)
	Author   string
	Text     string
	ImageURL string
	Time     string // как на сайте (атрибут title или текст блока даты)
	Mine     bool   // отправлено этим аккаунтом (достоверно только если MineKnown)
	// MineKnown: авторство определено надёжно. false - сообщение из превью Poll без проверки по истории;
	// Mine в этом случае ничего не означает, не отвечайте на такие сообщения автоматически.
	MineKnown bool
	System    bool // системное сообщение FunPay
	// ReviewOrder: номер заказа, если это уведомление FunPay об отзыве покупателя. Только у сообщений из истории:
	// такой же текст, набранный покупателем, уведомлением не считается.
	ReviewOrder string
}

// Chats возвращает список чатов (объект chat_bookmarks runner'а).
func (c *Client) Chats(ctx context.Context) ([]ChatShort, error) {
	if err := c.ensureInit(ctx); err != nil {
		return nil, err
	}
	uid, _ := c.me()
	rr, err := c.runnerCall(ctx, []map[string]any{
		{"type": "chat_bookmarks", "id": uid, "tag": randomTag(), "data": false},
	}, nil)
	if err != nil {
		return nil, err
	}
	for _, obj := range rr.Objects {
		if obj.Type != "chat_bookmarks" || !truthy(obj.Data) {
			continue
		}
		var d struct {
			HTML string `json:"html"`
		}
		if err := json.Unmarshal(obj.Data, &d); err != nil {
			return nil, &ParseError{Op: "chats", Reason: "chat_bookmarks data is malformed"}
		}
		list, err := parseContactItems(d.HTML, c.logf)
		for i := range list {
			list[i].PartnerID = partnerFromNode(list[i].NodeName, uid)
		}
		return list, err
	}
	return nil, nil
}

func parseContactItems(html string, logf func(string, ...any)) ([]ChatShort, error) {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(html))
	if err != nil {
		return nil, &ParseError{Op: "chats", Reason: "invalid HTML"}
	}
	var out []ChatShort
	doc.Find("a.contact-item").EachWithBreak(func(_ int, s *goquery.Selection) bool {
		idStr, _ := s.Attr("data-id")
		id, err := strconv.ParseInt(strings.TrimSpace(idStr), 10, 64)
		if err != nil { // битый элемент не должен ронять весь список
			if logf != nil {
				logf("funpay: skipped contact-item without numeric data-id")
			}
			return true
		}
		msgSel := s.Find(".contact-item-message").First()
		if msgSel.Length() == 0 { // чат удалён администрацией
			return true
		}
		ch := ChatShort{
			ID:          id,
			Name:        cleanText(s.Find(".media-user-name").First().Text()),
			LastMessage: strings.TrimLeft(cleanText(msgSel.Text()), botChar),
			Unread:      s.HasClass("unread"),
			Time:        cleanText(s.Find(".contact-item-time").First().Text()),
		}
		if v, ok := s.Attr("data-node-msg"); ok {
			ch.LastMessageID, _ = strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		}
		ch.NodeName, _ = s.Attr("data-name")
		out = append(out, ch)
		return true
	})
	return out, nil
}

// partnerFromNode достаёт ID собеседника из имени чата "users-A-B" (A и B - ID участников).
func partnerFromNode(node string, me int64) int64 {
	parts := strings.Split(node, "-")
	if len(parts) != 3 || parts[0] != "users" || me <= 0 {
		return 0
	}
	a, errA := strconv.ParseInt(parts[1], 10, 64)
	b, errB := strconv.ParseInt(parts[2], 10, 64)
	switch {
	case errA != nil || errB != nil || a <= 0 || b <= 0:
		return 0
	case a == me && b != me:
		return b
	case b == me && a != me:
		return a
	}
	return 0
}

// UserStatusOf возвращает статус пользователя ("Онлайн" / "Был …") со страницы /users/{id}/.
// ВНИМАНИЕ: разметка статуса на живом сайте не проверена.
func (c *Client) UserStatusOf(ctx context.Context, userID int64) (UserStatus, error) {
	if userID <= 0 {
		return UserStatus{}, &ParseError{Op: "user status", Reason: "invalid user id"}
	}
	if err := c.ensureInit(ctx); err != nil {
		return UserStatus{}, err
	}
	var body []byte
	if err := c.withReauth(ctx, func() (err error) {
		body, err = c.do(ctx, "/users/"+strconv.FormatInt(userID, 10)+"/", nil, false)
		return err
	}); err != nil {
		return UserStatus{}, err
	}
	return parseUserStatus(string(body))
}

func parseUserStatus(html string) (UserStatus, error) {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(html))
	if err != nil {
		return UserStatus{}, &ParseError{Op: "user status", Reason: "invalid HTML"}
	}
	if doc.Find(".user-link-name").Length() == 0 {
		return UserStatus{}, ErrUnauthorized
	}
	sel := doc.Find(".profile-header .media-user-status").First()
	if sel.Length() == 0 {
		sel = doc.Find(".media-user-status").First()
	}
	if sel.Length() == 0 {
		return UserStatus{}, &ParseError{Op: "user status", Reason: "status not found"}
	}
	st := UserStatus{Text: cleanText(sel.Text())}
	low := strings.ToLower(st.Text)
	st.Online = sel.Closest(".media-user").HasClass("online") ||
		strings.Contains(low, "онлайн") || strings.Contains(low, "online") || strings.Contains(low, "в сети")
	if strings.HasPrefix(low, "был") || strings.HasPrefix(low, "was") || strings.HasPrefix(low, "last") {
		st.Online = false
	}
	return st, nil
}

// botChar - невидимый символ, которым другие боты помечают свои сообщения. Из превью вырезаем.
const botChar = "⁤"

// historyLatest - значение last_message, которое браузер/FunPayAPI шлют, чтобы получить самые свежие сообщения.
const historyLatest = "99999999999999999999999"

// ChatHistory возвращает до ~100 сообщений чата. beforeMessageID == 0 - самые свежие;
// иначе сообщения, предшествующие указанному (фильтр last_message сайта).
// Порядок - от старых к новым, как отдаёт сайт.
func (c *Client) ChatHistory(ctx context.Context, chatID int64, beforeMessageID int64) ([]Message, error) {
	if err := c.ensureInit(ctx); err != nil {
		return nil, err
	}
	last := historyLatest
	if beforeMessageID > 0 {
		last = strconv.FormatInt(beforeMessageID, 10)
	}
	path := "/chat/history?node=" + strconv.FormatInt(chatID, 10) + "&last_message=" + last
	var body []byte
	if err := c.withReauth(ctx, func() (err error) {
		body, err = c.do(ctx, path, nil, true)
		return err
	}); err != nil {
		return nil, err
	}
	var resp struct {
		Chat *struct {
			Node struct {
				ID flexInt `json:"id"`
			} `json:"node"`
			Messages []struct {
				ID     flexInt `json:"id"`
				Author flexInt `json:"author"`
				HTML   string  `json:"html"`
			} `json:"messages"`
		} `json:"chat"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, &ParseError{Op: "chat history", Reason: "response is not valid JSON"}
	}
	if resp.Chat == nil || len(resp.Chat.Messages) == 0 {
		return nil, nil
	}
	if n := int64(resp.Chat.Node.ID); n != 0 && n != chatID {
		return nil, &ParseError{Op: "chat history", Reason: "response belongs to a different chat"}
	}
	uid, uname := c.me()
	names := map[int64]string{uid: uname, 0: "FunPay"}
	out := make([]Message, 0, len(resp.Chat.Messages))
	for _, m := range resp.Chat.Messages {
		msg, err := parseMessageHTML(m.HTML)
		if err != nil {
			return nil, err
		}
		msg.ID = int64(m.ID)
		msg.ChatID = chatID
		msg.AuthorID = int64(m.Author)
		msg.System = msg.AuthorID == 0
		if msg.System {
			msg.ReviewOrder = reviewOrder(msg.Text, uname)
		}
		msg.Mine = msg.AuthorID == uid
		msg.MineKnown = true
		// имя автора указано только в первом сообщении серии; запоминаем для последующих
		if msg.Author != "" {
			names[msg.AuthorID] = msg.Author
		} else {
			msg.Author = names[msg.AuthorID]
		}
		out = append(out, *msg)
	}
	return out, nil
}

func parseMessageHTML(html string) (*Message, error) {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(html))
	if err != nil {
		return nil, &ParseError{Op: "chat history", Reason: "invalid message HTML"}
	}
	m := &Message{}
	m.Author = cleanText(doc.Find(".media-user-name a").First().Text())
	if d := doc.Find(".chat-msg-date").First(); d.Length() > 0 {
		if t, ok := d.Attr("title"); ok && t != "" {
			m.Time = t
		} else {
			m.Time = cleanText(d.Text())
		}
	}
	if img := doc.Find("a.chat-img-link").First(); img.Length() > 0 {
		if href, _ := img.Attr("href"); strings.HasPrefix(strings.ToLower(href), "https://") {
			m.ImageURL = href // небезопасные схемы (http:, javascript:, data:) отбрасываем
		}
		return m, nil
	}
	text := doc.Find(".chat-msg-text").First()
	if text.Length() == 0 {
		text = doc.Find(".message-text").First() // старая разметка
	}
	if text.Length() == 0 {
		text = doc.Find(".alert").First() // системные сообщения
	}
	m.Text = strings.TrimPrefix(selText(text), botChar)
	return m, nil
}

// SendMessage отправляет текст в чат (POST /runner/, request.action = chat_message).
func (c *Client) SendMessage(ctx context.Context, chatID int64, text string) error {
	if strings.TrimSpace(text) == "" {
		return &MessageError{ChatID: chatID, Reason: "empty text"}
	}
	rr, err := c.runnerCall(ctx,
		[]map[string]any{chatNodeObject(chatID)},
		map[string]any{
			"action": "chat_message",
			"data":   map[string]any{"node": chatID, "last_message": -1, "content": text},
		})
	if err != nil {
		return err
	}
	// Успех - непустой объект response без поля error. Без response сообщение считается недоставленным.
	var resp map[string]json.RawMessage
	if !truthy(rr.Response) || json.Unmarshal(rr.Response, &resp) != nil || len(resp) == 0 {
		return &unconfirmedError{&MessageError{ChatID: chatID}} // причины отказа нет, поэтому и уверенности в нём нет
	}
	if e, ok := resp["error"]; ok && truthy(e) {
		var s string
		if json.Unmarshal(e, &s) != nil {
			s = ""
		}
		err := &MessageError{ChatID: chatID, Reason: s}
		if rr.redirected {
			return &unconfirmedError{err}
		}
		return err
	}
	return nil
}

// MarkChatRead помечает чат прочитанным: отправляет runner-объект chat_node (так сайт делает, пока чат
// открыт в браузере). ВНИМАНИЕ: на живом сайте не проверено.
func (c *Client) MarkChatRead(ctx context.Context, chatID int64) error {
	_, err := c.runnerCall(ctx, []map[string]any{chatNodeObject(chatID)}, nil)
	return err
}

func chatNodeObject(chatID int64) map[string]any {
	return map[string]any{
		"type": "chat_node",
		"id":   chatID,
		"tag":  "00000000",
		"data": map[string]any{"node": chatID, "last_message": -1, "content": ""},
	}
}
