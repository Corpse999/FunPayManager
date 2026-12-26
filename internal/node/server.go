// Package node — HTTPS-сервер ноды FunPay Manager поверх core.Core. Протокол и формат mTLS
// описаны в internal/nodeapi; здесь только транспорт: маршруты, ограничения размеров, SSE.
package node

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"sync"
	"time"

	"funpay-manager/internal/core"
	"funpay-manager/internal/nodeapi"
)

const (
	readHeaderTimeout = 10 * time.Second
	idleTimeout       = 2 * time.Minute
	maxHeaderBytes    = 64 << 10
	bodyReadTimeout   = 60 * time.Second // чтение тела /call (до 8 МБ)
	writeTimeout      = 30 * time.Second // запись ответа /call и одного кадра SSE
	maxConcurrent     = 32               // одновременных вызовов /call
	maxImages         = 4                // из них с картинками чата: каждая занимает десятки МБ
	imageWait         = 30 * time.Second // сколько картинка ждёт места: вместе с загрузкой меньше таймаута панели
)

// Server — обработчик API ноды.
type Server struct {
	hub       *Hub
	nodeID    string
	started   time.Time
	methods   map[string]handler
	sem       chan struct{}
	images    chan struct{}
	imageWait time.Duration
}

// New создаёт обработчик. hub должен быть подключён к core.Config.Emit (hub.Emit).
// updateDir — каталог обмена с помощником обновления (см. update.go).
func New(c *core.Core, hub *Hub, nodeID, updateDir string) *Server {
	return &Server{hub: hub, nodeID: nodeID, started: time.Now(), methods: methods(c, &updates{dir: updateDir}),
		sem: make(chan struct{}, maxConcurrent), images: make(chan struct{}, maxImages), imageWait: imageWait}
}

// Handler возвращает http.Handler с ровно тремя маршрутами протокола.
func (s *Server) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil && rec != http.ErrAbortHandler {
				log.Printf("node: паника в обработчике %s: %v", r.URL.Path, rec)
				writeJSON(w, http.StatusInternalServerError, nodeapi.CallResponse{Error: "внутренняя ошибка ноды"})
			}
		}()
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		switch r.URL.Path {
		case nodeapi.PathInfo:
			if !allow(w, r, http.MethodGet) {
				return
			}
			writeJSON(w, http.StatusOK, nodeapi.Info{Protocol: nodeapi.ProtocolVersion, Version: nodeapi.Version,
				NodeID: s.nodeID, StartedAt: s.started.UnixMilli()})
		case nodeapi.PathCall:
			if !allow(w, r, http.MethodPost) {
				return
			}
			s.handleCall(w, r)
		case nodeapi.PathEvents:
			if !allow(w, r, http.MethodGet) {
				return
			}
			s.handleEvents(w, r)
		default:
			http.NotFound(w, r)
		}
	})
}

func allow(w http.ResponseWriter, r *http.Request, method string) bool {
	if r.Method == method {
		return true
	}
	w.Header().Set("Allow", method)
	writeJSON(w, http.StatusMethodNotAllowed, nodeapi.CallResponse{Error: "метод HTTP не поддерживается"})
	return false
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		status, b = http.StatusInternalServerError, []byte(`{"error":"внутренняя ошибка ноды"}`)
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(b)
}

func (s *Server) handleCall(w http.ResponseWriter, r *http.Request) {
	rc := http.NewResponseController(w)
	_ = rc.SetReadDeadline(time.Now().Add(bodyReadTimeout)) // ошибка: не поддерживается — тогда остаётся ReadHeaderTimeout/Idle
	r.Body = http.MaxBytesReader(w, r.Body, nodeapi.MaxRequestBytes)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			s.reply(w, rc, http.StatusRequestEntityTooLarge, nodeapi.CallResponse{Error: fmt.Sprintf("тело запроса больше %d байт", nodeapi.MaxRequestBytes)})
			return
		}
		s.reply(w, rc, http.StatusBadRequest, nodeapi.CallResponse{Error: "не удалось прочитать тело запроса"})
		return
	}
	var req nodeapi.CallRequest
	if err := json.Unmarshal(body, &req); err != nil {
		s.reply(w, rc, http.StatusBadRequest, nodeapi.CallResponse{Error: "некорректный JSON запроса"})
		return
	}
	h, ok := s.methods[req.Method]
	if !ok {
		s.reply(w, rc, http.StatusBadRequest, nodeapi.CallResponse{Error: errUnknownMethod.Error() + ": " + truncate(req.Method, 64)})
		return
	}
	if req.Method == nodeapi.MChatsImage {
		// Лишние картинки ждут очереди до общего sem, чтобы не занимать места обычных вызовов.
		// Место освобождается после записи ответа: до этого картинка остаётся в памяти.
		wait := time.NewTimer(s.imageWait)
		defer wait.Stop()
		select {
		case s.images <- struct{}{}:
			defer func() { <-s.images }()
		case <-r.Context().Done(): // панель отключилась
			return
		case <-wait.C:
			s.reply(w, rc, http.StatusOK, nodeapi.CallResponse{Error: "слишком много картинок сразу, повторите загрузку"})
			return
		}
	}
	select {
	case s.sem <- struct{}{}:
		defer func() { <-s.sem }()
	default:
		s.reply(w, rc, http.StatusServiceUnavailable, nodeapi.CallResponse{Error: "нода перегружена, повторите позже"})
		return
	}
	res, err := s.safeCall(h, req.Params)
	if err != nil {
		if errors.Is(err, errBadParams) {
			s.reply(w, rc, http.StatusBadRequest, nodeapi.CallResponse{Error: err.Error()})
			return
		}
		// ошибка приложения: текст уже человекочитаемый (core.wrap)
		s.reply(w, rc, http.StatusOK, nodeapi.CallResponse{Error: err.Error()})
		return
	}
	out, err := json.Marshal(res)
	if err != nil {
		log.Printf("node: результат %s не сериализован: %v", req.Method, err)
		s.reply(w, rc, http.StatusOK, nodeapi.CallResponse{Error: "не удалось сформировать ответ"})
		return
	}
	s.reply(w, rc, http.StatusOK, nodeapi.CallResponse{Result: out})
}

// safeCall превращает панику внутри core в ошибку приложения без деталей.
func (s *Server) safeCall(h handler, raw json.RawMessage) (res any, err error) {
	defer func() {
		if rec := recover(); rec != nil {
			log.Printf("node: паника в методе: %v", rec)
			res, err = nil, errors.New("внутренняя ошибка ноды")
		}
	}()
	return h(raw)
}

// reply пишет ответ /call с дедлайном записи (глобального WriteTimeout нет из-за SSE).
func (s *Server) reply(w http.ResponseWriter, rc *http.ResponseController, status int, resp nodeapi.CallResponse) {
	_ = rc.SetWriteDeadline(time.Now().Add(writeTimeout))
	writeJSON(w, status, resp)
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	sub, past := s.hub.subscribe(r.Header.Get("Last-Event-ID"))
	if sub == nil {
		writeJSON(w, http.StatusServiceUnavailable, nodeapi.CallResponse{Error: "слишком много подписчиков событий"})
		return
	}
	defer s.hub.unsubscribe(sub)
	rc := http.NewResponseController(w)
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	write := func(b []byte) bool {
		_ = rc.SetWriteDeadline(time.Now().Add(writeTimeout)) // зависший клиент не держит поток вечно
		if _, err := w.Write(b); err != nil {
			return false
		}
		return rc.Flush() == nil
	}
	if !write([]byte(": ok\n\n")) {
		return
	}
	for _, f := range past {
		select {
		case <-sub.kicked: // клиент медленный: остальное он получит, когда подключится снова
			return
		default:
		}
		if !write(f) {
			return
		}
	}
	tick := time.NewTicker(nodeapi.HeartbeatSeconds * time.Second)
	defer tick.Stop()
	for {
		select {
		case f := <-sub.frames:
			if !write(f) {
				return
			}
		case <-tick.C:
			if !write([]byte(": ping\n\n")) {
				return
			}
		case <-sub.kicked:
			return
		case <-r.Context().Done():
			return
		}
	}
}

// HTTPServer создаёт http.Server с mTLS-конфигурацией. Глобального WriteTimeout нет (SSE живёт долго):
// дедлайны записи ставятся на каждый ответ отдельно. HTTP/2 отключён.
func (s *Server) HTTPServer(addr string, tlsCfg *tls.Config) *http.Server {
	srv := &http.Server{
		Addr:              addr,
		Handler:           s.Handler(),
		TLSConfig:         tlsCfg,
		ReadHeaderTimeout: readHeaderTimeout,
		IdleTimeout:       idleTimeout,
		MaxHeaderBytes:    maxHeaderBytes,
		ErrorLog:          log.New(&limitedLogWriter{}, "node http: ", 0),
		TLSNextProto:      map[string]func(*http.Server, *tls.Conn, http.Handler){},
	}
	srv.RegisterOnShutdown(s.hub.Close)
	return srv
}

// Serve запускает HTTPS на listener (сертификат берётся из TLSConfig). Возвращает nil после Shutdown.
func Serve(srv *http.Server, ln net.Listener) error {
	err := srv.ServeTLS(ln, "", "")
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// Shutdown останавливает сервер: отключает подписчиков SSE и ждёт завершения запросов до ctx.
func Shutdown(ctx context.Context, srv *http.Server) error {
	err := srv.Shutdown(ctx)
	if err != nil {
		_ = srv.Close()
	}
	return err
}

// limitedLogWriter пишет в стандартный лог не чаще одной строки в секунду: сканеры порта сыплют
// ошибками рукопожатия. Сообщения http.Server содержат только адреса и причины TLS, не секреты.
type limitedLogWriter struct {
	mu   sync.Mutex
	last time.Time
}

func (w *limitedLogWriter) Write(p []byte) (int, error) {
	// healthcheck и балансировщики просто открывают TCP-соединение и закрывают его: это не ошибка
	if bytes.Contains(p, []byte("TLS handshake error")) && bytes.HasSuffix(bytes.TrimSpace(p), []byte(": EOF")) {
		return len(p), nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if now := time.Now(); now.Sub(w.last) >= time.Second {
		w.last = now
		log.Print(string(p))
	}
	return len(p), nil
}
