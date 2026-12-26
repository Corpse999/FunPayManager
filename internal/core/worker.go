package core

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"sync"
	"time"

	"funpay-manager/internal/accounts"
	"funpay-manager/internal/funpay"
	"funpay-manager/internal/plugins"
)

// maxDenied — сколько обновлений профиля подряд сайт должен показать страницу гостя, чтобы признать ключ
// недействительным: пока опрос работает, это может быть и разовый сбой сайта, а опрос после этого останавливается.
const maxDenied = 3

// profileTimeout — предел обновления профиля: пока оно идёт, опрос стоит.
const profileTimeout = 15 * time.Second

type worker struct {
	c    *Core
	s    *session
	acc  accounts.Account // копия с секретами, только в памяти
	stop context.CancelFunc
	done chan struct{}

	mu     sync.Mutex
	client *funpay.Client
	status AccountStatus

	lastClientLog string
	orderChecks   int  // сверок превью с историей за текущий опрос (только горутина run)
	ordersMoved   bool // счётчики заказов изменились: баланс, скорее всего, тоже (только горутина run)

	reviewStars map[string]int // оценки для событий текущего опроса: номер заказа -> звёзды (только горутина run)
	reviewFails int            // ошибок чтения подряд (только горутина run)
	reviewAfter time.Time      // раньше оценки не читать (только горутина run)

	raiseSkipped map[int64]bool // разделы, о которых уже сказано в журнале (только горутина raiseLoop)
}

// maxOrderChecks — предел таких сверок за опрос: их вызывает текст покупателя, а запросы идут последовательно.
const maxOrderChecks = 5

// Оценки в уведомлении об отзыве нет, она читается со страницы заказа. Пока это идёт, события и опрос ждут.
const (
	maxReviewReads = 5               // заказов за опрос
	reviewTimeout  = 4 * time.Second // на весь опрос; оповещение о заказе ждёт сообщение об оплате 10 секунд, нужен запас
	reviewRetry    = time.Second     // пауза перед повтором: отзыв может появиться на странице не сразу
	maxReviewFails = 3               // ошибок подряд до паузы
	reviewPause    = 5 * time.Minute // пауза после них или сразу после отказа FunPay
)

// clientLog пишет предупреждения клиента (пропущенные битые элементы) в журнал; повторы подряд подавляются.
func (w *worker) clientLog(format string, args ...any) {
	msg := redact(fmt.Sprintf(format, args...), w.secrets())
	w.mu.Lock()
	dup := msg == w.lastClientLog
	w.lastClientLog = msg
	w.mu.Unlock()
	if !dup {
		w.c.logf(w.s, w.acc.ID, "warn", "funpay", msg)
	}
}

func (w *worker) secrets() []string {
	return []string{w.acc.GoldenKey, w.acc.Proxy.Username, w.acc.Proxy.Password}
}

func (w *worker) getClient() *funpay.Client {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.client
}

func (w *worker) getStatus() AccountStatus {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.status
}

// setStatus обновляет статус и, если он изменился, шлёт событие на фронтенд и в плагины.
func (w *worker) setStatus(f func(st *AccountStatus)) {
	w.mu.Lock()
	old := w.status
	f(&w.status)
	cur := w.status
	w.mu.Unlock()
	if cur == old {
		return
	}
	w.c.emit("fp:account_status", cur)
	if cur.State != old.State {
		w.dispatch("account_status", statusData(cur))
	}
}

func statusData(st AccountStatus) map[string]any {
	return map[string]any{"state": st.State, "username": st.Username, "error": st.Error}
}

// dispatch отправляет плагинам событие своего аккаунта.
func (w *worker) dispatch(typ string, data map[string]any) {
	w.c.dispatch(w.s, plugins.Event{Type: typ, AccountID: w.acc.ID, AccountName: w.acc.Name, Username: w.getStatus().Username, Data: data})
}

// accountOff сообщает плагинам, что аккаунт выключен или удалён.
func (c *Core) accountOff(s *session, id, name string) {
	c.dispatch(s, plugins.Event{Type: "account_status", AccountID: id, AccountName: name,
		Data: statusData(AccountStatus{State: StateDisabled})})
}

func (c *Core) dispatch(s *session, ev plugins.Event) {
	if c.cfg.OnPluginEvent != nil {
		c.cfg.OnPluginEvent(ev)
	}
	s.pm.Dispatch(ev)
}

// startWorker перезапускает воркер аккаунта. Весь цикл «остановить, прочитать аккаунт, вставить»
// выполняется под s.lcMu, поэтому параллельные вызовы и Lock не оставляют осиротевших воркеров.
func (c *Core) startWorker(s *session, id string) {
	s.lcMu.Lock()
	defer s.lcMu.Unlock()
	c.stopWorkerLocked(s, id)
	if s.closed {
		return
	}
	a, err := s.accs.Get(id)
	if err != nil {
		return
	}
	if !a.Enabled {
		c.emit("fp:account_status", AccountStatus{AccountID: id, State: StateDisabled})
		c.accountOff(s, id, a.Name)
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	w := &worker{c: c, s: s, acc: a, stop: cancel, done: make(chan struct{}), raiseSkipped: map[int64]bool{},
		status: AccountStatus{AccountID: id, State: StateConnecting}}
	s.wmu.Lock()
	s.workers[id] = w
	s.wmu.Unlock()
	c.emit("fp:account_status", w.status)
	go w.run(ctx)
}

func (c *Core) stopWorker(s *session, id string) {
	s.lcMu.Lock()
	defer s.lcMu.Unlock()
	c.stopWorkerLocked(s, id)
}

func (c *Core) stopWorkerLocked(s *session, id string) {
	s.wmu.Lock()
	w := s.workers[id]
	delete(s.workers, id)
	s.wmu.Unlock()
	if w != nil {
		w.stop()
		<-w.done
	}
}

func (c *Core) stopAllWorkers(s *session) {
	s.wmu.Lock()
	ws := make([]*worker, 0, len(s.workers))
	for _, w := range s.workers {
		ws = append(ws, w)
	}
	s.workers = map[string]*worker{}
	s.wmu.Unlock()
	for _, w := range ws {
		w.stop()
	}
	for _, w := range ws {
		<-w.done
	}
}

func (c *Core) workerFor(s *session, id string) (*worker, error) {
	s.wmu.Lock()
	w := s.workers[id]
	s.wmu.Unlock()
	if w == nil {
		return nil, ErrAccountNoConn
	}
	return w, nil
}

// clientFor возвращает клиента аккаунта для действий пользователя и плагинов.
func (c *Core) clientFor(s *session, id string) (*funpay.Client, *worker, error) {
	w, err := c.workerFor(s, id)
	if err != nil {
		return nil, nil, err
	}
	cl := w.getClient()
	if cl == nil {
		return nil, nil, ErrAccountNoConn
	}
	if w.getStatus().State == StateUnauthorized {
		return nil, nil, funpay.ErrUnauthorized
	}
	return cl, w, nil
}

func (w *worker) run(ctx context.Context) {
	defer close(w.done)
	c := w.c
	cl, err := funpay.New(funpay.Config{
		GoldenKey: w.acc.GoldenKey, UserAgent: w.acc.UserAgent,
		ProxyURL: w.acc.ProxyURL(), BaseURL: c.cfg.BaseURL,
		Logf: w.clientLog,
	})
	if err != nil {
		msg := c.humanError(err, w.secrets()...)
		w.setStatus(func(st *AccountStatus) {
			st.State, st.Error = StateError, "Некорректные настройки аккаунта: "+msg
		})
		c.logf(w.s, w.acc.ID, "error", "account", "не удалось создать клиента: "+msg)
		return
	}
	w.mu.Lock()
	w.client = cl
	w.mu.Unlock()
	rctx, stopRaise := context.WithCancel(ctx)
	raiseDone := make(chan struct{})
	go func() { defer close(raiseDone); w.raiseLoop(rctx, cl) }()
	defer func() { stopRaise(); <-raiseDone }()

	needInit := true
	var lastInit time.Time
	failures := 0
	hadError := false
	denied := 0
	unauthorized := func() {
		w.setStatus(func(st *AccountStatus) {
			st.State, st.Error = StateUnauthorized, "Ключ недействителен: обновите golden_key"
		})
		c.logf(w.s, w.acc.ID, "error", "account", "ключ golden_key недействителен, опрос остановлен")
	}
	for {
		var evs []funpay.Event
		var prof *funpay.Profile
		var err error
		switch {
		case needInit:
			cctx, cancel := context.WithTimeout(ctx, opTimeout)
			prof, err = cl.Init(cctx)
			cancel()
		default:
			cctx, cancel := context.WithTimeout(ctx, opTimeout)
			evs, err = cl.Poll(cctx)
			cancel()
		}
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			if errors.Is(err, funpay.ErrUnauthorized) {
				unauthorized()
				return
			}
			failures++
			msg := c.humanError(err, w.secrets()...)
			w.setStatus(func(st *AccountStatus) { st.State, st.Error = StateError, msg })
			if failures == 1 {
				c.logf(w.s, w.acc.ID, "warn", "account", "ошибка соединения: "+msg)
			}
			hadError = true
			if !sleepCtx(ctx, backoff(failures, c.cfg.BackoffBase, c.cfg.BackoffMax)) {
				return
			}
			continue
		}
		failures = 0
		if prof != nil {
			needInit, lastInit = false, time.Now()
			w.setStatus(func(st *AccountStatus) {
				st.State, st.Error = StateOnline, ""
				st.Username, st.Balance = prof.Username, prof.Balance
				st.ActiveSales, st.ActivePurchases = prof.ActiveSales, prof.ActivePurchases
			})
			if hadError {
				c.logf(w.s, w.acc.ID, "info", "account", "соединение восстановлено")
			} else {
				c.logf(w.s, w.acc.ID, "info", "account", "подключён как "+prof.Username)
			}
			hadError = false
		} else if w.getStatus().State != StateOnline {
			w.setStatus(func(st *AccountStatus) { st.State, st.Error = StateOnline, "" })
			c.logf(w.s, w.acc.ID, "info", "account", "соединение восстановлено")
			hadError = false
		}
		w.orderChecks = 0
		w.readStars(ctx, cl, evs)
		for _, ev := range evs {
			w.handleEvent(ctx, cl, ev)
		}
		if w.ordersMoved || time.Since(lastInit) >= c.cfg.ProfileRefresh {
			w.ordersMoved, lastInit = false, time.Now()
			err := w.refreshProfile(ctx, cl)
			if ctx.Err() != nil {
				return
			}
			if !errors.Is(err, funpay.ErrUnauthorized) {
				denied = 0
			} else if denied++; denied >= maxDenied {
				unauthorized()
				return
			}
		}
		if !sleepCtx(ctx, jitter(c.cfg.PollInterval)) {
			return
		}
	}
}

// refreshProfile перечитывает имя и баланс. Счётчики заказов точнее знает опрос. Ошибка не меняет состояние
// аккаунта: связь с сайтом проверяет опрос.
func (w *worker) refreshProfile(ctx context.Context, cl *funpay.Client) error {
	cctx, cancel := context.WithTimeout(ctx, profileTimeout)
	defer cancel()
	prof, err := cl.Init(cctx)
	if err != nil {
		if ctx.Err() == nil {
			w.clientLog("не удалось обновить баланс: %s", w.c.humanError(err, w.secrets()...))
		}
		return err
	}
	w.setStatus(func(st *AccountStatus) { st.Username, st.Balance = prof.Username, prof.Balance })
	return nil
}

func (w *worker) handleEvent(ctx context.Context, cl *funpay.Client, ev funpay.Event) {
	c := w.c
	id := w.acc.ID
	switch ev.Type {
	case funpay.EventNewMessage:
		if ev.Message == nil {
			return
		}
		if ev.Pending { // то же сообщение придёт из истории уже проверенным
			c.emit("fp:event", EventDTO{AccountID: id, Type: string(funpay.EventChatsChanged), ChatID: ev.ChatID})
			return
		}
		m := w.fullMessage(ctx, cl, ev)
		if !m.MineKnown {
			// Авторство неизвестно: плагинам не отдаём (автоответчик мог бы ответить сам себе),
			// фронтенду — только сигнал обновить список чатов.
			c.emit("fp:event", EventDTO{AccountID: id, Type: string(funpay.EventChatsChanged), ChatID: ev.ChatID})
			return
		}
		dto := toMessageDTO(m)
		dto.Stars = w.reviewStars[m.ReviewOrder]
		if !ev.Missed || !m.Mine { // о чужом сообщении панель оповещает, даже если после него в чате уже есть новые
			c.emit("fp:event", EventDTO{AccountID: id, Type: string(ev.Type), ChatID: ev.ChatID, Message: &dto, Missed: ev.Missed})
		}
		w.dispatch("message", map[string]any{
			"chatId": ev.ChatID, "text": m.Text, "author": m.Author, "isMine": m.Mine, "messageId": m.ID,
			"system": m.System, "authorId": m.AuthorID, "stars": dto.Stars,
		})
	case funpay.EventChatsChanged:
		c.emit("fp:event", EventDTO{AccountID: id, Type: string(ev.Type), ChatID: ev.ChatID})
		w.dispatch("chats_changed", map[string]any{"chatId": ev.ChatID})
	case funpay.EventOrdersCounters, funpay.EventNewOrder:
		d := EventDTO{AccountID: id, Type: string(ev.Type)}
		data := map[string]any{}
		if ev.Counters != nil {
			d.ActiveSales, d.ActivePurchases = ev.Counters.ActiveSales, ev.Counters.ActivePurchases
			data["activeSales"], data["activePurchases"] = d.ActiveSales, d.ActivePurchases
			if st := w.getStatus(); st.ActiveSales != d.ActiveSales || st.ActivePurchases != d.ActivePurchases {
				w.ordersMoved = true
			}
			w.setStatus(func(st *AccountStatus) { st.ActiveSales, st.ActivePurchases = d.ActiveSales, d.ActivePurchases })
		}
		c.emit("fp:event", d)
		if ev.Type == funpay.EventNewOrder {
			c.logf(w.s, id, "info", "account", "новый заказ (активных продаж: "+itoa(d.ActiveSales)+")")
			w.dispatch("order", data)
		}
		w.dispatch("orders_counters", data)
	}
}

// readStars читает оценки из отзывов, о которых сообщают события. Не во время их раздачи, а до неё: плагины рассчитывают,
// что сообщения одного опроса приходят подряд, и среди них может быть ответ продавца на вопрос покупателя.
func (w *worker) readStars(ctx context.Context, cl *funpay.Client, evs []funpay.Event) {
	w.reviewStars = map[string]int{}
	cctx, cancel := context.WithTimeout(ctx, reviewTimeout)
	defer cancel()
	for _, ev := range evs {
		if ev.Message == nil || ev.Message.ReviewOrder == "" {
			continue
		}
		order := ev.Message.ReviewOrder
		if _, known := w.reviewStars[order]; known {
			continue
		}
		if len(w.reviewStars) >= maxReviewReads || cctx.Err() != nil || time.Now().Before(w.reviewAfter) {
			return
		}
		r, err := cl.OrderReview(cctx, order)
		if (err != nil || !r.Exists) && !refused(err) && sleepCtx(cctx, reviewRetry) {
			r, err = cl.OrderReview(cctx, order)
		}
		if err == nil {
			w.reviewFails = 0
		} else if w.reviewFails++; refused(err) || w.reviewFails >= maxReviewFails {
			w.reviewFails, w.reviewAfter = 0, time.Now().Add(reviewPause)
		}
		if err != nil && ctx.Err() == nil {
			w.clientLog("не удалось узнать оценку в отзыве к заказу #%s: %s", order, w.c.humanError(err, w.secrets()...))
		}
		w.reviewStars[order] = r.Stars
	}
}

// refused: FunPay отказал в запросе, повторять его сразу нельзя.
func refused(err error) bool {
	return errors.Is(err, funpay.ErrRateLimited) || errors.Is(err, funpay.ErrUnauthorized)
}

// fullMessage возвращает сообщение с достоверным авторством. Poll уже подгружает последние сообщения
// из истории (MineKnown=true); для остальных (превью) пробуем дотянуть историю сами.
// Если авторство определить не удалось, MineKnown остаётся false.
// Превью, похожее на уведомление о заказе («…#ABC12345»), тоже сверяется с историей: только она отличает
// уведомление FunPay от такого же текста, набранного покупателем.
func (w *worker) fullMessage(ctx context.Context, cl *funpay.Client, ev funpay.Event) funpay.Message {
	m := *ev.Message
	m.ChatID = ev.ChatID
	fromHistory := m.AuthorID != 0 || m.System
	if m.MineKnown && (fromHistory || !funpay.MentionsOrder(m.Text)) {
		return m
	}
	if m.MineKnown {
		if w.orderChecks >= maxOrderChecks {
			return m // system останется false: уведомлением это никто не посчитает
		}
		w.orderChecks++
	}
	cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	hist, err := cl.ChatHistory(cctx, ev.ChatID, 0)
	if err != nil || len(hist) == 0 {
		return m
	}
	var pick *funpay.Message
	if m.ID != 0 {
		for i := range hist {
			if hist[i].ID == m.ID {
				pick = &hist[i]
				break
			}
		}
	}
	if pick == nil { // нужного сообщения нет в истории: авторство неизвестно
		return m
	}
	full := *pick
	full.ChatID = ev.ChatID
	return full
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// jitter — интервал ±20%.
func jitter(d time.Duration) time.Duration {
	return d - d/5 + time.Duration(rand.Int63n(int64(d)*2/5+1))
}

// backoff — base * 2^(n-1), не больше max.
func backoff(n int, base, max time.Duration) time.Duration {
	d := base
	for i := 1; i < n && d < max; i++ {
		d *= 2
	}
	if d > max {
		d = max
	}
	return d
}
