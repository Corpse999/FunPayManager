package funpay

import (
	"context"
	"encoding/json"
	"net/url"
	"time"
)

// EventType - тип события Poll.
type EventType string

const (
	// EventNewMessage: в чате появилось новое последнее сообщение. Message содержит превью из списка чатов
	// (текст может быть обрезан сайтом); полный текст - через ChatHistory.
	EventNewMessage EventType = "new_message"
	// EventChatsChanged: в списке чатов появился новый чат либо чат сменил статус прочитанности без нового сообщения.
	EventChatsChanged EventType = "chats_changed"
	// EventOrdersCounters: изменились счётчики заказов.
	EventOrdersCounters EventType = "orders_counters"
	// EventNewOrder: счётчик активных продаж вырос. Это эвристика по счётчику, а не разбор конкретного заказа.
	EventNewOrder EventType = "new_order"
)

// OrderCounters - счётчики заказов из объекта orders_counters.
type OrderCounters struct {
	ActivePurchases int // "buyer"
	ActiveSales     int // "seller"
}

// Event - событие, обнаруженное Poll.
type Event struct {
	Type     EventType
	ChatID   int64
	Message  *Message
	Counters *OrderCounters
	Time     time.Time
}

type runnerObject struct {
	Type string          `json:"type"`
	ID   json.RawMessage `json:"id"`
	Tag  string          `json:"tag"`
	Data json.RawMessage `json:"data"`
}

type runnerResponse struct {
	Objects  []runnerObject  `json:"objects"`
	Response json.RawMessage `json:"response"`
}

// runnerCall отправляет POST /runner/ и разбирает ответ. При протухшей сессии один раз выполняет Init.
func (c *Client) runnerCall(ctx context.Context, objects []map[string]any, request any) (*runnerResponse, error) {
	if err := c.ensureInit(ctx); err != nil {
		return nil, err
	}
	var out *runnerResponse
	err := c.withReauth(ctx, func() error {
		objJSON, err := json.Marshal(objects)
		if err != nil {
			return err
		}
		reqJSON := "false"
		if request != nil {
			b, err := json.Marshal(request)
			if err != nil {
				return err
			}
			reqJSON = string(b)
		}
		form := url.Values{
			"objects":    {string(objJSON)},
			"request":    {reqJSON},
			"csrf_token": {c.csrfToken()},
		}
		body, err := c.do(ctx, "/runner/", form, true)
		if err != nil {
			return err
		}
		var rr runnerResponse
		if err := json.Unmarshal(body, &rr); err != nil {
			return &ParseError{Op: "runner", Reason: "response is not valid JSON"}
		}
		out = &rr
		return nil
	})
	return out, err
}

// pollState - то, что Poll помнит между вызовами. Защищён Client.pollMu.
type pollState struct {
	ordersTag   string
	bookmarkTag string
	counters    OrderCounters
	haveCount   bool
	chats       map[int64]chatSnapshot
}

type chatSnapshot struct {
	lastMsgID int64
	lastText  string
	unread    bool
}

// maxHistoryLookups - сколько чатов за один Poll дополняется данными из ChatHistory (полный текст и авторство).
const maxHistoryLookups = 5

// Poll делает один запрос /runner/ (orders_counters + chat_bookmarks) и возвращает обнаруженные изменения.
// Первый вызов только запоминает текущее состояние: он вернёт EventOrdersCounters с текущими счётчиками и
// не вернёт событий по чатам, чтобы не выдавать старые сообщения за новые.
//
// Для каждого new_message (не более maxHistoryLookups чатов за вызов) последнее сообщение дотягивается через
// ChatHistory: полный текст, AuthorID, Author, Mine, MineKnown=true. Для остальных Message - превью из списка
// чатов; MineKnown=true (Mine=false) только если чат непрочитан (непрочитанное последнее сообщение входящее),
// иначе MineKnown=false: автор неизвестен, отвечать на такое сообщение автоматически нельзя.
// Состояние (теги, счётчики, чаты) обновляется только после успешного разбора всего ответа.
// Вызовы Poll сериализуются; из разных горутин вызывать безопасно.
func (c *Client) Poll(ctx context.Context) ([]Event, error) {
	if err := c.ensureInit(ctx); err != nil {
		return nil, err
	}
	c.pollMu.Lock()
	defer c.pollMu.Unlock()

	uid, _ := c.me()
	st := &c.poll
	ordersTag, bookmarkTag := st.ordersTag, st.bookmarkTag
	if ordersTag == "" {
		ordersTag = randomTag()
	}
	if bookmarkTag == "" {
		bookmarkTag = randomTag()
	}
	objects := []map[string]any{
		{"type": "orders_counters", "id": uid, "tag": ordersTag, "data": false},
		{"type": "chat_bookmarks", "id": uid, "tag": bookmarkTag, "data": false},
	}
	rr, err := c.runnerCall(ctx, objects, nil)
	if err != nil {
		return nil, err
	}

	// Всё считаем на локальных копиях, фиксируем в st только в конце.
	now := time.Now()
	newOrdersTag, newBookmarkTag := ordersTag, bookmarkTag
	counters, haveCount := st.counters, st.haveCount
	var chatsState map[int64]chatSnapshot
	if st.chats != nil {
		chatsState = make(map[int64]chatSnapshot, len(st.chats))
		for k, v := range st.chats {
			chatsState[k] = v
		}
	}
	var events []Event

	for _, obj := range rr.Objects {
		switch obj.Type {
		case "orders_counters":
			if obj.Tag != "" {
				newOrdersTag = obj.Tag
			}
			if !truthy(obj.Data) {
				continue
			}
			var d struct {
				Buyer  flexInt `json:"buyer"`
				Seller flexInt `json:"seller"`
			}
			if err := json.Unmarshal(obj.Data, &d); err != nil {
				return nil, &ParseError{Op: "poll", Reason: "orders_counters data is malformed"}
			}
			cnt := OrderCounters{ActivePurchases: int(d.Buyer), ActiveSales: int(d.Seller)}
			prev, had := counters, haveCount
			counters, haveCount = cnt, true
			if !had || cnt != prev {
				typ := EventOrdersCounters
				if had && cnt.ActiveSales > prev.ActiveSales {
					typ = EventNewOrder
				}
				cc := cnt
				events = append(events, Event{Type: typ, Counters: &cc, Time: now})
			}
		case "chat_bookmarks":
			if obj.Tag != "" {
				newBookmarkTag = obj.Tag
			}
			if !truthy(obj.Data) {
				continue
			}
			var d struct {
				HTML string `json:"html"`
			}
			if err := json.Unmarshal(obj.Data, &d); err != nil {
				return nil, &ParseError{Op: "poll", Reason: "chat_bookmarks data is malformed"}
			}
			chats, err := parseContactItems(d.HTML, c.logf)
			if err != nil {
				return nil, err
			}
			var evs []Event
			evs, chatsState = diffChats(chatsState, chats, now)
			events = append(events, evs...)
		}
	}

	st.ordersTag, st.bookmarkTag = newOrdersTag, newBookmarkTag
	st.counters, st.haveCount = counters, haveCount
	st.chats = chatsState

	c.enrichMessages(ctx, events)
	return events, nil
}

// enrichMessages дополняет события new_message данными из ChatHistory. Берётся именно сообщение с
// ID == ID превью (data-node-msg): более новые сообщения из истории в это событие не попадают, их выдаст
// следующий Poll. Если ID у превью нет, истории нет, она ошибочна или нужного сообщения в ней нет, остаётся
// превью: MineKnown=true только для непрочитанного чата (последнее сообщение входящее), а при ID == 0 - false.
func (c *Client) enrichMessages(ctx context.Context, events []Event) {
	lookups := 0
	for i := range events {
		ev := &events[i]
		if ev.Type != EventNewMessage || ev.Message == nil {
			continue
		}
		preview := ev.Message
		if preview.ID == 0 {
			preview.MineKnown = false
			continue
		}
		if lookups < maxHistoryLookups && ctx.Err() == nil {
			lookups++
			hist, err := c.ChatHistory(ctx, ev.ChatID, 0)
			if err != nil {
				c.debugf("funpay: poll: chat history lookup failed for chat %d", ev.ChatID)
			}
			found := false
			for _, m := range hist {
				if m.ID == preview.ID && m.MineKnown {
					mm := m
					ev.Message = &mm
					found = true
					break
				}
			}
			if found {
				continue
			}
		}
		preview.MineKnown = preview.Author != ""
	}
}

func diffChats(state map[int64]chatSnapshot, chats []ChatShort, now time.Time) ([]Event, map[int64]chatSnapshot) {
	first := state == nil
	if first {
		state = make(map[int64]chatSnapshot, len(chats))
	}
	var events []Event
	for _, ch := range chats {
		prev, known := state[ch.ID]
		state[ch.ID] = chatSnapshot{lastMsgID: ch.LastMessageID, lastText: ch.LastMessage, unread: ch.Unread}
		if first {
			continue
		}
		changed := ch.LastMessageID != prev.lastMsgID
		if ch.LastMessageID == 0 { // сайт не дал id - сравниваем по тексту
			changed = ch.LastMessage != prev.lastText
		}
		if !known {
			events = append(events, Event{Type: EventChatsChanged, ChatID: ch.ID, Time: now})
		}
		if changed && ch.LastMessage != "" {
			m := &Message{
				ID:     ch.LastMessageID,
				ChatID: ch.ID,
				Text:   ch.LastMessage,
				Time:   ch.Time,
			}
			if ch.Unread { // непрочитанное последнее сообщение всегда входящее
				m.Author = ch.Name
			}
			events = append(events, Event{Type: EventNewMessage, ChatID: ch.ID, Message: m, Time: now})
		} else if known && ch.Unread != prev.unread {
			events = append(events, Event{Type: EventChatsChanged, ChatID: ch.ID, Time: now})
		}
	}
	return events, state
}
