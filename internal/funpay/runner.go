package funpay

import (
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"net/url"
	"regexp"
	"slices"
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
	// Missed: в чате уже есть более новое сообщение, чем это.
	Missed bool
	// Pending: Message - непроверенное превью (автор неизвестен или текст похож на уведомление о заказе), а история
	// чата пока не прочиталась. То же сообщение придёт из истории отдельным событием, до этого отвечать на него нельзя.
	Pending bool
}

var orderRefRe = regexp.MustCompile(`#[A-Za-z0-9]{6,12}`)

// MentionsOrder сообщает, есть ли в тексте номер заказа: так выглядят уведомления FunPay о заказах.
func MentionsOrder(text string) bool { return orderRefRe.MatchString(text) }

type runnerObject struct {
	Type string          `json:"type"`
	ID   json.RawMessage `json:"id"`
	Tag  string          `json:"tag"`
	Data json.RawMessage `json:"data"`
}

type runnerResponse struct {
	Objects  []runnerObject  `json:"objects"`
	Response json.RawMessage `json:"response"`

	redirected bool // ответ пришёл после перенаправления, см. doRedirect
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
		body, redirected, err := c.doRedirect(ctx, "/runner/", form, true)
		if err != nil {
			return err
		}
		var rr runnerResponse
		if err := json.Unmarshal(body, &rr); err != nil {
			return &unconfirmedError{&ParseError{Op: "runner", Reason: "response is not valid JSON"}}
		}
		rr.redirected = redirected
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
	at          time.Time // когда список чатов последний раз был известен
}

type chatSnapshot struct {
	lastMsgID int64 // наибольший ID, который показывал список; не уменьшается
	lastText  string
	unread    bool
	owed      *owedHistory // nil - все сообщения чата выданы
}

// owedHistory - сообщения чата с after < ID <= upto, которые ещё нужно выдать, прочитав историю.
type owedHistory struct {
	after, upto int64
	done        []int64    // из них уже выданы по превью
	marks       []owedMark // когда какие появились, по возрастанию; у каждой части свой срок
	tries       int        // попыток после появления upto
	triedAt     time.Time  // последняя попытка
	retryAt     time.Time  // раньше историю не перечитывать
}

// owedMark: сообщения с ID <= upto (и больше прошлой отметки) появились в since.
type owedMark struct {
	upto  int64
	since time.Time
	read  bool // с тех пор история хоть раз прочиталась
}

// expire отбрасывает сообщения, которые ждут дольше maxMissedGap; nil - ждать больше нечего. o не изменяется.
// lost - среди отброшенных могли быть невыданные.
func (o *owedHistory) expire(now time.Time) (rest *owedHistory, lost bool) {
	n := 0
	for n < len(o.marks) && now.Sub(o.marks[n].since) > maxMissedGap {
		n++
	}
	if n == 0 {
		return o, false
	}
	upto := o.marks[n-1].upto
	lost = upto > o.after && !(o.marks[n-1].read && slices.Contains(o.done, upto))
	if n == len(o.marks) {
		return nil, lost
	}
	r := *o
	r.after, r.marks = max(r.after, upto), r.marks[n:]
	return &r, lost
}

const maxRetryPause = 30 * time.Second

// retryPause - пауза после неудачной попытки: сначала повтор в следующем опросе, затем всё реже, до maxRetryPause.
func retryPause(tries int) time.Duration {
	if tries <= 1 {
		return 0
	}
	return min(5*time.Second<<min(tries-2, 3), maxRetryPause)
}

// maxHistoryLookups - сколько чатов за один Poll дополняется данными из ChatHistory (полный текст и авторство).
const maxHistoryLookups = 5

const (
	// maxMissedPerChat - сколько пропущенных сообщений одного чата выдаётся за опрос (самые новые). Очередь
	// событий плагина - 256: поток сообщений в одном чате не должен вытеснить из неё остальные.
	maxMissedPerChat = 20
	// maxMissedGap - сколько времени пропущенные сообщения ещё актуальны. После более долгого перерыва между
	// опросами они не выдаются, а история, которая столько не читается, больше не запрашивается.
	maxMissedGap = 10 * time.Minute
)

// Poll делает один запрос /runner/ (orders_counters + chat_bookmarks) и возвращает обнаруженные изменения.
// Первый вызов только запоминает текущее состояние: он вернёт EventOrdersCounters с текущими счётчиками и
// не вернёт событий по чатам, чтобы не выдавать старые сообщения за новые.
//
// Новые сообщения берутся из ChatHistory (не более maxHistoryLookups чатов за вызов): полный текст, AuthorID,
// Author, Mine, MineKnown=true. Выдаются все сообщения, пришедшие с прошлого опроса, по порядку; у всех, кроме
// последнего, Missed=true. Если история не прочиталась, последнее сообщение выдаётся по превью из списка чатов, а
// остальные - следующими вызовами, когда она прочитается. У превью MineKnown=true (Mine=false), только если чат
// непрочитан (непрочитанное последнее сообщение входящее); превью с Pending=true придёт ещё раз из истории.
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
	now := time.Now().Round(0) // без монотонных часов: на Linux они стоят, пока машина спит
	gap := now.Sub(st.at) > maxMissedGap
	newOrdersTag, newBookmarkTag := ordersTag, bookmarkTag
	counters, haveCount := st.counters, st.haveCount
	var chatsState map[int64]chatSnapshot
	if st.chats != nil {
		chatsState = make(map[int64]chatSnapshot, len(st.chats))
		for k, v := range st.chats {
			if v.owed != nil {
				var lost bool
				if v.owed, lost = v.owed.expire(now); lost {
					c.debugf("funpay: poll: gave up reading history of chat %d, some messages were not delivered", k)
				}
			}
			chatsState[k] = v
		}
	}
	var events []Event
	listed := false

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
			if !truthy(obj.Data) { // список не изменился
				listed = true
				if obj.Tag != "" {
					newBookmarkTag = obj.Tag
				}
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
			if len(chats) == 0 && len(chatsState) > 0 {
				continue // чаты не могли исчезнуть все сразу: это сбой сайта. Тег прежний, список придёт ещё раз
			}
			listed = true
			if obj.Tag != "" {
				newBookmarkTag = obj.Tag
			}
			var evs []Event
			evs, chatsState = diffChats(chatsState, chats, now, gap)
			events = append(events, evs...)
		}
	}

	st.ordersTag, st.bookmarkTag = newOrdersTag, newBookmarkTag
	st.counters, st.haveCount = counters, haveCount
	st.chats = chatsState
	if listed {
		st.at = now
	}

	return c.deliver(ctx, events, now), nil
}

// deliver читает историю чатов с невыданными сообщениями (сначала тех, где это давно или ни разу не пробовали, но
// один запрос достаётся тому, кто ждёт дольше всех: иначе поток новых чатов не дал бы ему повторить попытку) и заменяет
// события new_message из списка чатов сообщениями из неё. Если история чата не прочиталась, остаётся превью.
func (c *Client) deliver(ctx context.Context, events []Event, now time.Time) []Event {
	chats := c.poll.chats
	var due []int64
	for id, ch := range chats {
		if ch.owed == nil {
			continue
		}
		for i := range ch.owed.marks { // часы перевели назад: не ждём, пока они догонят прежнее время
			if m := &ch.owed.marks[i]; m.since.After(now) {
				m.since = now
			}
		}
		if wait := ch.owed.retryAt.Sub(now); wait <= 0 || wait > maxRetryPause {
			due = append(due, id)
		}
	}
	slices.SortFunc(due, func(a, b int64) int {
		x, y := chats[a].owed, chats[b].owed
		return cmp.Or(x.triedAt.Compare(y.triedAt), x.marks[0].since.Compare(y.marks[0].since), cmp.Compare(x.upto, y.upto))
	})
	if len(due) > maxHistoryLookups {
		longest := slices.MinFunc(due[maxHistoryLookups-1:], func(a, b int64) int {
			return chats[a].owed.marks[0].since.Compare(chats[b].owed.marks[0].since)
		})
		due = append(due[:maxHistoryLookups-1], longest)
	}
	read := make(map[int64][]Event, len(due))
	for _, id := range due {
		if ctx.Err() != nil {
			break
		}
		read[id] = c.readOwed(ctx, id, now)
	}

	out := make([]Event, 0, len(events))
	for _, ev := range events {
		if ev.Type != EventNewMessage {
			out = append(out, ev)
			continue
		}
		out = append(out, read[ev.ChatID]...)
		delete(read, ev.ChatID)
		if owed := chats[ev.ChatID].owed; owed != nil || ev.Message.ID == 0 {
			out = append(out, previewEvent(ev, owed))
		}
	}
	for _, id := range due { // чаты, в которых нового нет, но история наконец прочиталась
		out = append(out, read[id]...)
	}
	return out
}

// readOwed читает историю чата и возвращает события о его невыданных сообщениях. Сообщения новее upto не выдаются:
// их покажет список в следующем опросе.
func (c *Client) readOwed(ctx context.Context, chatID int64, now time.Time) []Event {
	ch := c.poll.chats[chatID]
	owed := ch.owed
	hist, err := c.ChatHistory(ctx, chatID, 0)
	if err != nil {
		c.debugf("funpay: poll: chat history lookup failed for chat %d", chatID)
	}
	var missed []Message
	var last *Message
	seen := owed.after
	for _, m := range hist {
		if m.ID <= owed.after || m.ID > owed.upto {
			continue
		}
		seen = max(seen, m.ID)
		switch {
		case slices.Contains(owed.done, m.ID):
		case m.ID == owed.upto:
			last = &m
		default:
			missed = append(missed, m)
		}
	}
	if seen == owed.upto {
		ch.owed = nil
		c.poll.chats[chatID] = ch
	} else {
		owed.after = seen
		for i := range owed.marks {
			owed.marks[i].read = owed.marks[i].read || err == nil && len(hist) > 0
		}
		owed.tries++
		owed.triedAt = time.Now().Round(0) // после чтения: зависший запрос длится дольше самой паузы
		owed.retryAt = owed.triedAt.Add(retryPause(owed.tries))
	}

	kept := limitMissed(missed)
	if n := len(missed) - len(kept); n > 0 {
		c.debugf("funpay: poll: too many new messages in chat %d, %d skipped", chatID, n)
	}
	var out []Event
	for _, m := range kept {
		out = append(out, Event{Type: EventNewMessage, ChatID: chatID, Message: &m, Time: now, Missed: true})
	}
	if last != nil {
		out = append(out, Event{Type: EventNewMessage, ChatID: chatID, Message: last, Time: now})
	}
	return out
}

// limitMissed оставляет не больше maxMissedPerChat сообщений. Первыми выбрасываются самые старые сообщения
// покупателя, затем собственные (по ним видно, что продавец уже ответил сам), последними - уведомления FunPay.
func limitMissed(msgs []Message) []Message {
	extra := len(msgs) - maxMissedPerChat
	drop := func(match func(Message) bool) {
		msgs = slices.DeleteFunc(slices.Clone(msgs), func(m Message) bool {
			if extra <= 0 || !match(m) {
				return false
			}
			extra--
			return true
		})
	}
	if extra > 0 {
		drop(func(m Message) bool { return !m.System && !m.Mine })
		drop(func(m Message) bool { return !m.System })
		drop(func(Message) bool { return true })
	}
	return msgs
}

// previewEvent - событие о последнем сообщении чата, история которого не прочиталась. Превью с известным автором
// считается выданным; остальные помечаются Pending и придут из истории.
func previewEvent(ev Event, owed *owedHistory) Event {
	m := ev.Message
	if m.ID == 0 { // сверить с историей не по чему: автор остаётся неизвестным
		return ev
	}
	if m.Text == "" {
		return Event{Type: EventChatsChanged, ChatID: ev.ChatID, Time: ev.Time}
	}
	m.MineKnown = m.Author != ""
	ev.Pending = !m.MineKnown || MentionsOrder(m.Text)
	if !ev.Pending {
		owed.done = append(owed.done, m.ID)
	}
	return ev
}

// diffChats сравнивает список чатов с прошлым состоянием; state изменяется. gap - после прошлого опроса прошло
// больше maxMissedGap: из новых сообщений чата нужно только последнее.
func diffChats(state map[int64]chatSnapshot, chats []ChatShort, now time.Time, gap bool) ([]Event, map[int64]chatSnapshot) {
	first := state == nil
	if first {
		state = make(map[int64]chatSnapshot, len(chats))
	}
	// ID сообщений на сайте общие и растут. В чате, которого раньше не было в списке, новыми считаются только
	// сообщения новее всех, что были видны в прошлый опрос: иначе за новую сошла бы давняя переписка.
	var newest int64
	for _, s := range state {
		newest = max(newest, s.lastMsgID)
	}
	if gap { // чаты вне списка забываем, иначе позже они принесли бы сообщения времён перерыва
		listed := make(map[int64]bool, len(chats))
		for _, ch := range chats {
			listed[ch.ID] = true
		}
		maps.DeleteFunc(state, func(id int64, _ chatSnapshot) bool { return !listed[id] })
	}
	var events []Event
	for _, ch := range chats {
		prev, known := state[ch.ID]
		cur := chatSnapshot{lastMsgID: max(prev.lastMsgID, ch.LastMessageID), lastText: ch.LastMessage, unread: ch.Unread, owed: prev.owed}
		var isNew bool
		switch {
		case first:
		case ch.LastMessageID == 0: // сайт не дал id - сравниваем по тексту
			isNew = ch.LastMessage != "" && ch.LastMessage != prev.lastText
		case prev.lastMsgID > 0:
			isNew = ch.LastMessageID > prev.lastMsgID
		case known: // раньше сайт не отдавал id этого чата
			isNew = ch.LastMessageID > newest && ch.LastMessage != prev.lastText
		default:
			isNew = ch.LastMessageID > newest
		}
		if isNew && ch.LastMessageID > 0 {
			owed := owedHistory{after: prev.lastMsgID}
			if owed.after == 0 {
				owed.after = newest
			}
			if gap || owed.after == 0 || owed.after >= ch.LastMessageID {
				owed.after = ch.LastMessageID - 1 // сравнивать не с чем: только последнее
			}
			if prev.owed != nil {
				owed = *prev.owed
				// прежнее состояние ещё может понадобиться, если ответ не разберётся
				owed.done, owed.marks = slices.Clone(owed.done), slices.Clone(owed.marks)
			}
			owed.upto, owed.marks = ch.LastMessageID, append(owed.marks, owedMark{upto: ch.LastMessageID, since: now})
			owed.tries, owed.retryAt = 0, time.Time{}
			cur.owed = &owed
		}
		state[ch.ID] = cur
		if first {
			continue
		}
		if !known {
			events = append(events, Event{Type: EventChatsChanged, ChatID: ch.ID, Time: now})
		}
		if isNew {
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
		} else if known && (ch.Unread != prev.unread || ch.LastMessage != prev.lastText) {
			events = append(events, Event{Type: EventChatsChanged, ChatID: ch.ID, Time: now})
		}
	}
	return events, state
}
