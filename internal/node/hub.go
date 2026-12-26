package node

import (
	"crypto/rand"
	"encoding/json"
	"log"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"funpay-manager/internal/core"
	"funpay-manager/internal/nodeapi"
	"funpay-manager/internal/plugins"
)

const (
	// subBuffer — размер очереди кадров одного подписчика SSE; переполнение отключает подписчика.
	subBuffer = 256
	// maxSubscribers — предел одновременных подписчиков SSE (панель обычно одна).
	maxSubscribers = 16

	// История для панели, у которой оборвалась связь. Плагины и заказы занимают в ней не больше своей доли,
	// остальное — сообщения; лишним становится старое событие того, от кого их больше всего.
	historyFrames  = 64
	historyPlugins = 16
	historyOrders  = 32
	historyAge     = 10 * time.Minute

	// maxEventText — сколько знаков текста оставлять в событии, о котором панель оповещает: показывает она меньше,
	// а весь текст читает из истории чата.
	maxEventText = 500
)

var knownEvents = map[string]bool{
	nodeapi.EventFP: true, nodeapi.EventAccountStatus: true, nodeapi.EventPluginUI: true,
}

// subscriber — один клиент потока событий.
type subscriber struct {
	frames chan []byte
	kicked chan struct{} // закрывается, когда подписчика отключили (переполнение или остановка хаба)
	once   sync.Once
}

func (s *subscriber) kick() { s.once.Do(func() { close(s.kicked) }) }

// pastFrame — отправленный кадр, который панель могла пропустить.
type pastFrame struct {
	seq   uint64
	at    time.Time
	from  origin
	frame []byte
}

type originKind int

const (
	fromChat originKind = iota
	fromOrders
	fromPlugin
)

// origin — от кого событие: чат, счётчик заказов аккаунта или плагин.
type origin struct {
	kind originKind
	id   string
	chat int64
}

// Hub рассылает события ядра подписчикам SSE. Emit никогда не блокируется:
// медленного подписчика отключают, панель переподключится и перечитает состояние.
// Состояние не помнит, о чём оповещать, поэтому такие события нумеруются и недолго хранятся: после обрыва
// панель называет последний полученный номер (Last-Event-ID) и получает остальные.
type Hub struct {
	epoch string // отличает номера этого запуска ноды от прежних

	mu     sync.Mutex
	subs   map[*subscriber]struct{}
	closed bool
	seq    uint64
	past   []pastFrame
}

func NewHub() *Hub { return &Hub{epoch: rand.Text(), subs: map[*subscriber]struct{}{}} }

func (h *Hub) idLine(seq uint64) string {
	return "id: " + h.epoch + "-" + strconv.FormatUint(seq, 10) + "\n"
}

// replayable: событие, о котором панель оповещает; его длинные тексты обрезаются. Остальное панель перечитывает
// при подключении.
func replayable(data any) (out any, from origin, keep bool) {
	switch ev := data.(type) {
	case core.EventDTO:
		if ev.Type == "new_order" {
			return ev, origin{kind: fromOrders, id: ev.AccountID}, true
		}
		if ev.Type != "new_message" || ev.Message == nil || ev.Message.Mine {
			break
		}
		m := *ev.Message
		for _, s := range []*string{&m.Text, &m.Author, &m.ImageURL, &m.Time} {
			*s = truncate(*s, maxEventText)
		}
		ev.Message = &m
		if m.System { // так FunPay сообщает об оплате
			return ev, origin{kind: fromOrders, id: ev.AccountID, chat: ev.ChatID}, true
		}
		return ev, origin{kind: fromChat, id: ev.AccountID, chat: ev.ChatID}, true
	case plugins.UIEvent:
		return ev, origin{kind: fromPlugin, id: ev.PluginID}, ev.Kind == "notify"
	}
	return data, origin{}, false
}

// remember добавляет кадр в историю и убирает устаревшие и лишние. Под mu.
func (h *Hub) remember(f pastFrame) {
	h.past = append(slices.DeleteFunc(h.past, func(x pastFrame) bool { return f.at.Sub(x.at) > historyAge }), f)
	kinds, from := map[originKind]int{}, map[origin]int{}
	for _, x := range h.past {
		kinds[x.from.kind]++
		from[x.from]++
	}
	var kind originKind
	switch {
	case kinds[fromPlugin] > historyPlugins:
		kind = fromPlugin
	case kinds[fromOrders] > historyOrders:
		kind = fromOrders
	case len(h.past) > historyFrames:
		kind = fromChat
	default:
		return
	}
	drop := -1
	for i, x := range h.past {
		if x.from.kind == kind && (drop < 0 || from[x.from] > from[h.past[drop].from]) {
			drop = i
		}
	}
	h.past = slices.Delete(h.past, drop, drop+1)
}

// Emit подходит как core.Config.Emit.
func (h *Hub) Emit(name string, data any) {
	if !knownEvents[name] {
		return
	}
	data, from, keep := replayable(data)
	h.mu.Lock()
	n := len(h.subs)
	h.mu.Unlock()
	if n == 0 && !keep {
		return
	}
	b, err := json.Marshal(data)
	if err != nil {
		log.Printf("node: событие %s не сериализовано: %v", name, err)
		return
	}
	// json.Marshal не выводит переводов строк, поэтому формат SSE (одна строка data) не ломается
	text := "event: " + name + "\ndata: " + string(b) + "\n\n"
	h.mu.Lock()
	defer h.mu.Unlock()
	if keep {
		h.seq++
		text = h.idLine(h.seq) + text
	}
	frame := []byte(text)
	if keep {
		h.remember(pastFrame{seq: h.seq, at: time.Now(), from: from, frame: frame})
	}
	for s := range h.subs {
		select {
		case s.frames <- frame:
		default:
			delete(h.subs, s)
			s.kick()
		}
	}
}

// subscribe регистрирует подписчика; nil — хаб закрыт или подписчиков слишком много. last — номер последнего события,
// которое он получил (пусто — подключается впервые). Второй результат — что отправить ему до новых событий:
// пропущенное, а если его нет — текущий номер.
func (h *Hub) subscribe(last string) (*subscriber, [][]byte) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed || len(h.subs) >= maxSubscribers {
		return nil, nil
	}
	s := &subscriber{frames: make(chan []byte, subBuffer), kicked: make(chan struct{})}
	h.subs[s] = struct{}{}
	var out [][]byte
	if last != "" {
		var seen uint64 // номер от прежнего запуска ноды: из истории этого подписчик не видел ничего
		if num, ok := strings.CutPrefix(last, h.epoch+"-"); ok {
			seen, _ = strconv.ParseUint(num, 10, 64)
		}
		for _, f := range h.past {
			if f.seq > seen && time.Since(f.at) <= historyAge {
				out = append(out, f.frame)
			}
		}
	}
	if len(out) == 0 {
		out = [][]byte{[]byte(h.idLine(h.seq) + "\n")}
	}
	return s, out
}

func (h *Hub) unsubscribe(s *subscriber) {
	h.mu.Lock()
	delete(h.subs, s)
	h.mu.Unlock()
}

// Close отключает всех подписчиков (при остановке сервера, иначе Shutdown ждал бы потоки SSE).
func (h *Hub) Close() {
	h.mu.Lock()
	h.closed = true
	for s := range h.subs {
		delete(h.subs, s)
		s.kick()
	}
	h.mu.Unlock()
}

// Subscribers — число подписчиков (для тестов и диагностики).
func (h *Hub) Subscribers() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.subs)
}
