package node

import (
	"encoding/json"
	"log"
	"sync"

	"funpay-manager/internal/nodeapi"
)

const (
	// subBuffer — размер очереди кадров одного подписчика SSE; переполнение отключает подписчика.
	subBuffer = 256
	// maxSubscribers — предел одновременных подписчиков SSE (панель обычно одна).
	maxSubscribers = 16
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

// Hub рассылает события ядра подписчикам SSE. Emit никогда не блокируется:
// медленного подписчика отключают, панель переподключится и перечитает состояние.
type Hub struct {
	mu     sync.Mutex
	subs   map[*subscriber]struct{}
	closed bool
}

func NewHub() *Hub { return &Hub{subs: map[*subscriber]struct{}{}} }

// Emit подходит как core.Config.Emit.
func (h *Hub) Emit(name string, data any) {
	if !knownEvents[name] {
		return
	}
	h.mu.Lock()
	n := len(h.subs)
	h.mu.Unlock()
	if n == 0 {
		return
	}
	b, err := json.Marshal(data)
	if err != nil {
		log.Printf("node: событие %s не сериализовано: %v", name, err)
		return
	}
	// json.Marshal не выводит переводов строк, поэтому формат SSE (одна строка data) не ломается
	frame := []byte("event: " + name + "\ndata: " + string(b) + "\n\n")
	h.mu.Lock()
	defer h.mu.Unlock()
	for s := range h.subs {
		select {
		case s.frames <- frame:
		default:
			delete(h.subs, s)
			s.kick()
		}
	}
}

// subscribe регистрирует подписчика; nil — хаб закрыт или подписчиков слишком много.
func (h *Hub) subscribe() *subscriber {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed || len(h.subs) >= maxSubscribers {
		return nil
	}
	s := &subscriber{frames: make(chan []byte, subBuffer), kicked: make(chan struct{})}
	h.subs[s] = struct{}{}
	return s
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
