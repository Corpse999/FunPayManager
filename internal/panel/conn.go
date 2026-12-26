package panel

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"funpay-manager/internal/accounts"
	"funpay-manager/internal/core"
	"funpay-manager/internal/nodeapi"
	"funpay-manager/internal/plugins"
)

const (
	dialTimeout     = 10 * time.Second
	infoTimeout     = 10 * time.Second
	maxResponseSize = 16 << 20
	maxInfoSize     = 64 << 10
	maxSSELine      = 1 << 20
	maxAppErrRunes  = 500
	maxNodeAccounts = 1000 // сколько аккаунтов принимается от одной ноды
	maxAccountID    = 100  // байт в ID аккаунта (как на ноде)
)

// connError — ошибка подключения с готовым русским текстом.
type connError struct{ msg string }

func (e *connError) Error() string { return e.msg }

// appError — ошибка приложения с ноды (CallResponse.error): текст как есть, но с ограничением длины.
type appError struct{ msg string }

func (e *appError) Error() string { return e.msg }

// connector — подключение к одному серверу: вызовы, поток событий, переподключение.
type connector struct {
	p   *Panel
	s   *session
	id  string
	rec serverRecord

	client   *http.Client // вызовы (общий таймаут)
	evClient *http.Client // поток событий (без общего таймаута)
	tr       *http.Transport
	base     string

	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}

	mu          sync.Mutex
	name        string
	state       string
	errText     string
	version     string
	lastSeen    int64
	accs        []accounts.Public
	lastRefresh time.Time
	lastEvent   string // номер последнего полученного события

	refreshing atomic.Bool
	resyncing  atomic.Bool    // запланирована пересинхронизация статусов после отброшенных событий
	bg         sync.WaitGroup // фоновые обновления списка; run дожидается их перед закрытием done

	rlMu     sync.Mutex // ограничение частоты событий потока
	rlTokens float64
	rlLast   time.Time
}

// newConnector подключает сервер. prev — остановленное подключение к нему по прежнему адресу или nil.
func (p *Panel) newConnector(s *session, r serverRecord, prev *connector) *connector {
	ctx, cancel := context.WithCancel(context.Background())
	c := &connector{p: p, s: s, id: r.ID, rec: r, ctx: ctx, cancel: cancel, done: make(chan struct{}),
		name: r.Name, state: StateConnecting, base: "https://" + r.Address,
		accs: append([]accounts.Public(nil), r.Accounts...), rlTokens: eventBurst, rlLast: time.Now()}
	ids := make([]string, 0, len(r.Accounts))
	for _, a := range r.Accounts {
		ids = append(ids, a.ID)
	}
	s.registerOwner(c)
	s.setRoutes(c, ids)
	tlsCfg, err := r.Creds.ClientTLS()
	if err != nil {
		c.state, c.errText = StateOffline, "Ключи сервера повреждены: добавьте сервер заново"
		close(c.done)
		return c
	}
	c.tr = &http.Transport{
		TLSClientConfig:       tlsCfg,
		DialContext:           (&net.Dialer{Timeout: dialTimeout}).DialContext,
		TLSHandshakeTimeout:   dialTimeout,
		ResponseHeaderTimeout: p.cfg.CallTimeout,
		Proxy:                 nil, // ноды ходят напрямую: системный прокси не должен видеть трафик
		MaxIdleConnsPerHost:   2,
		IdleConnTimeout:       60 * time.Second,
	}
	c.client = &http.Client{Transport: c.tr, Timeout: p.cfg.CallTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	evTr := c.tr.Clone()
	evTr.ResponseHeaderTimeout = dialTimeout
	c.evClient = &http.Client{Transport: evTr,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	go c.run(evTr, prev)
	return c
}

func (c *connector) wait() { <-c.done }

// publish — единственный путь событий сервера в окно: на экране пароля они туда не попадают
// (после ввода пароля интерфейс перечитывает всё заново), а оповещения Windows продолжают приходить.
func (c *connector) publish(name string, data any) {
	locked := c.p.checkIdle(c.s)
	c.s.notify.event(c, data, locked)
	if !locked {
		c.p.emit(name, data)
	}
}

func (c *connector) info() ServerInfo {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.infoLocked()
}

func (c *connector) infoLocked() ServerInfo {
	return ServerInfo{ID: c.id, Name: c.name, Address: c.rec.Address, State: c.state, Error: c.errText,
		Version: c.version, LastSeen: c.lastSeen, Accounts: len(c.accs)}
}

func (c *connector) rename(name string) {
	c.mu.Lock()
	c.name = name
	info := c.infoLocked()
	c.mu.Unlock()
	c.publish("server:status", info)
}

func (c *connector) lastEventID() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lastEvent
}

func (c *connector) touch() {
	c.mu.Lock()
	c.lastSeen = nowMs()
	c.mu.Unlock()
}

func (c *connector) serverName() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.name
}

func (c *connector) accountIDs() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	ids := make([]string, 0, len(c.accs))
	for _, a := range c.accs {
		ids = append(ids, a.ID)
	}
	return ids
}

func (c *connector) knows(accountID string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, a := range c.accs {
		if a.ID == accountID {
			return true
		}
	}
	return false
}

// owns: аккаунт есть в списке этого сервера и маршрут ведёт именно сюда (не заявлен другим сервером).
func (c *connector) owns(accountID string) bool {
	return c.knows(accountID) && c.s.routedTo(accountID, c.id)
}

func (c *connector) cachedAccounts() []accounts.Public {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]accounts.Public(nil), c.accs...)
}

func (c *connector) isOnline() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.state == StateOnline
}

// run — цикл «подключиться → читать события → при обрыве подождать и повторить».
func (c *connector) run(evTr *http.Transport, prev *connector) {
	defer close(c.done)
	defer c.bg.Wait()
	defer c.tr.CloseIdleConnections()
	defer evTr.CloseIdleConnections()
	if prev != nil {
		prev.wait() // оно ещё могло показывать событие: пока номер не записан, нода прислала бы его снова
		last := prev.lastEventID()
		c.mu.Lock()
		c.lastEvent = last
		c.mu.Unlock()
	}
	delay := c.p.cfg.ReconnectMin
	for c.ctx.Err() == nil {
		wasOnline, err := c.session()
		if c.ctx.Err() != nil {
			return
		}
		c.goOffline(err)
		if wasOnline {
			delay = c.p.cfg.ReconnectMin
		}
		t := time.NewTimer(delay)
		select {
		case <-c.ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
		if delay *= 2; delay > c.p.cfg.ReconnectMax {
			delay = c.p.cfg.ReconnectMax
		}
	}
}

// goOffline переводит сервер в offline; при реальном переходе рассылает статусы аккаунтов.
func (c *connector) goOffline(err error) {
	text := c.humanConnError(err)
	c.mu.Lock()
	prev, prevErr := c.state, c.errText
	c.state, c.errText = StateOffline, text
	info := c.infoLocked()
	name := c.name
	ids := make([]string, 0, len(c.accs))
	for _, a := range c.accs {
		ids = append(ids, a.ID)
	}
	c.mu.Unlock()
	if prev == StateOffline && prevErr == text {
		return
	}
	c.publish("server:status", info)
	if prev != StateOffline {
		for _, id := range ids {
			if !c.owns(id) { // аккаунт, заявленный и другим сервером, этот сервер не «гасит»
				continue
			}
			c.publish("fp:account_status", core.AccountStatus{AccountID: id, State: StateOfflineAccount,
				Error: "Сервер «" + name + "» недоступен"})
		}
	}
}

func (c *connector) humanConnError(err error) string {
	var ce *connError
	var ae *appError
	switch {
	case err == nil:
		return "Соединение закрыто"
	case errors.As(err, &ce):
		return ce.msg
	case errors.As(err, &ae):
		return ae.msg
	case errors.Is(err, errLineTooLong):
		return "Сервер прислал слишком длинное событие"
	case errors.Is(err, context.DeadlineExceeded):
		return "Превышено время ожидания ответа сервера"
	}
	var ne net.Error
	var oe *net.OpError
	msg := err.Error()
	switch {
	case strings.Contains(msg, "tls") || strings.Contains(msg, "certificate"):
		return "Ошибка TLS: ключи не совпадают (проверьте SECRET_KEY ноды)"
	case errors.As(err, &ne) && ne.Timeout():
		return "Превышено время ожидания ответа сервера"
	case errors.As(err, &oe):
		return "Не удалось подключиться к серверу"
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return "Соединение с сервером закрыто"
	}
	return "Сервер недоступен"
}

// session — одна попытка подключения. Возвращает, был ли сервер онлайн, и причину завершения.
func (c *connector) session() (wasOnline bool, err error) {
	c.setConnecting()
	info, err := c.fetchInfo()
	if err != nil {
		return false, err
	}
	// Поток открываем до чтения списков: события между чтением и подпиской не потеряются.
	sctx, scancel := context.WithCancel(c.ctx)
	defer scancel()
	req, err := http.NewRequestWithContext(sctx, http.MethodGet, c.base+nodeapi.PathEvents, nil)
	if err != nil {
		return false, err
	}
	req.Header.Set("Accept", "text/event-stream")
	if last := c.lastEventID(); last != "" { // нода дошлёт то, что пришло за время обрыва
		req.Header.Set("Last-Event-ID", last)
	}
	resp, err := c.evClient.Do(req)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false, &connError{fmt.Sprintf("Сервер ответил ошибкой HTTP %d", resp.StatusCode)}
	}
	if err := c.refreshAccounts(sctx, true); err != nil {
		return false, err
	}
	c.mu.Lock()
	c.state, c.errText, c.version, c.lastSeen = StateOnline, "", truncate(info.Version, 64), nowMs()
	view := c.infoLocked()
	c.mu.Unlock()
	c.publish("server:status", view)

	idle := time.AfterFunc(c.p.cfg.IdleTimeout, scancel)
	defer idle.Stop()
	err = c.readEvents(sctx, resp.Body, func() { idle.Reset(c.p.cfg.IdleTimeout); c.touch() })
	return true, err
}

func (c *connector) setConnecting() {
	c.mu.Lock()
	if c.state == StateOffline {
		// Остаёмся offline до успешного подключения: интерфейс не «мигает» при каждой повторной попытке.
		c.mu.Unlock()
		return
	}
	c.state = StateConnecting
	c.mu.Unlock()
}

func (c *connector) fetchInfo() (nodeapi.Info, error) {
	ctx, cancel := context.WithTimeout(c.ctx, infoTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+nodeapi.PathInfo, nil)
	if err != nil {
		return nodeapi.Info{}, err
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return nodeapi.Info{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nodeapi.Info{}, &connError{fmt.Sprintf("Сервер ответил ошибкой HTTP %d", resp.StatusCode)}
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxInfoSize+1))
	if err != nil {
		return nodeapi.Info{}, err
	}
	var info nodeapi.Info
	if len(b) > maxInfoSize || json.Unmarshal(b, &info) != nil {
		return nodeapi.Info{}, &connError{"Сервер вернул некорректный ответ"}
	}
	if info.Protocol != nodeapi.ProtocolVersion {
		return nodeapi.Info{}, &connError{"Версия протокола сервера не поддерживается: обновите панель или ноду"}
	}
	if info.NodeID != c.id {
		return nodeapi.Info{}, &connError{"Сервер представился другой нодой (проверьте адрес и SECRET_KEY)"}
	}
	return info, nil
}

// refreshAccounts перечитывает список и статусы аккаунтов сервера. emitStatuses — разослать статусы.
func (c *connector) refreshAccounts(ctx context.Context, emitStatuses bool) error {
	var list []accounts.Public
	if err := c.callCtx(ctx, nodeapi.MAccountsList, nil, &list); err != nil {
		return err
	}
	list = slices.DeleteFunc(list, func(a accounts.Public) bool { return len(a.ID) > maxAccountID })
	if len(list) > maxNodeAccounts {
		list = list[:maxNodeAccounts]
	}
	c.setAccounts(list)
	if !emitStatuses {
		return nil
	}
	var sts []core.AccountStatus
	if err := c.callCtx(ctx, nodeapi.MAccountsStatuses, nil, &sts); err != nil {
		return err
	}
	for _, st := range sts {
		if c.owns(st.AccountID) {
			c.publish("fp:account_status", trimStatus(st))
		}
	}
	return nil
}

// trimStatus ограничивает тексты статуса: их присылает нода, а панель их хранит.
func trimStatus(st core.AccountStatus) core.AccountStatus {
	st.State, st.Error = truncate(st.State, 32), truncate(st.Error, maxAppErrRunes)
	st.Username, st.Balance = truncate(st.Username, 64), truncate(st.Balance, 64)
	return st
}

func (c *connector) setAccounts(list []accounts.Public) {
	c.mu.Lock()
	old := c.accs
	c.accs = append([]accounts.Public(nil), list...)
	c.lastRefresh = time.Now()
	c.mu.Unlock()
	ids := make([]string, 0, len(list))
	for _, a := range list {
		ids = append(ids, a.ID)
	}
	c.s.setRoutes(c, ids)
	c.s.notify.forget(c.s.unclaimed(old))
	c.persistAccounts(list)
}

// persistAccounts сохраняет последний известный список аккаунтов в записи сервера (без секретов),
// чтобы после разблокировки аккаунты недоступного сервера были видны. Ошибка записи не критична:
// это только кэш для отображения.
func (c *connector) persistAccounts(list []accounts.Public) {
	if c.ctx.Err() != nil {
		return
	}
	s := c.s
	s.smu.Lock()
	defer s.smu.Unlock()
	if c.p.current() != s || c.ctx.Err() != nil || s.conns[c.id] != c {
		return
	}
	i := s.findLocked(c.id)
	if i < 0 || reflect.DeepEqual(s.records[i].Accounts, list) {
		return
	}
	old := s.records
	recs := append([]serverRecord(nil), old...)
	recs[i].Accounts = append([]accounts.Public(nil), list...)
	s.records = recs
	if err := s.saveRecords(); err != nil {
		s.records = old
	}
}

// ---- вызовы ----

// call выполняет метод на ноде. params и out могут быть nil.
func (c *connector) call(ctx context.Context, method string, params, out any) error {
	return c.callCtx(ctx, method, params, out)
}

func (c *connector) callCtx(ctx context.Context, method string, params, out any) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if c.client == nil {
		return &connError{"Сервер «" + c.serverName() + "» недоступен"}
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(c.ctx, cancel)
	defer stop()

	req := nodeapi.CallRequest{Method: method}
	if params != nil {
		b, err := json.Marshal(params)
		if err != nil {
			return errors.New("Не удалось подготовить запрос")
		}
		req.Params = b
	}
	body, err := json.Marshal(req)
	if err != nil {
		return errors.New("Не удалось подготовить запрос")
	}
	hr, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+nodeapi.PathCall, bytes.NewReader(body))
	if err != nil {
		return err
	}
	hr.Header.Set("Content-Type", "application/json")
	resp, err := c.client.Do(hr)
	if err != nil {
		if ctx.Err() != nil && c.ctx.Err() == nil && errors.Is(ctx.Err(), context.Canceled) {
			return context.Canceled
		}
		return &connError{"Сервер «" + c.serverName() + "» недоступен: " + c.humanConnError(err)}
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseSize+1))
	if err != nil {
		return &connError{"Сервер «" + c.serverName() + "» недоступен: " + c.humanConnError(err)}
	}
	if len(b) > maxResponseSize {
		return &connError{"Ответ сервера «" + c.serverName() + "» слишком большой"}
	}
	var cr nodeapi.CallResponse
	jerr := json.Unmarshal(b, &cr)
	if cr.Error != "" && jerr == nil {
		return &appError{truncate(sanitize(cr.Error), maxAppErrRunes)}
	}
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return &connError{"Сервер «" + c.serverName() + "» недоступен"}
	default:
		return &connError{fmt.Sprintf("Сервер «%s» ответил ошибкой HTTP %d", c.serverName(), resp.StatusCode)}
	}
	if jerr != nil {
		return &connError{"Сервер «" + c.serverName() + "» вернул некорректный ответ"}
	}
	if out == nil || len(cr.Result) == 0 || string(cr.Result) == "null" {
		return nil
	}
	if err := json.Unmarshal(cr.Result, out); err != nil {
		return &connError{"Сервер «" + c.serverName() + "» вернул некорректный ответ"}
	}
	return nil
}

// sanitize убирает управляющие символы из текста, пришедшего с ноды.
func sanitize(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 && r != '\n' && r != '\t' || r == 0x7f {
			return -1
		}
		return r
	}, s)
}

// ---- поток событий ----

// minRefreshGap — минимальный интервал между перечитываниями списка по неизвестному аккаунту из события.
var minRefreshGap = 3 * time.Second

// eventIDRe — номер события: он возвращается ноде в заголовке запроса.
var eventIDRe = regexp.MustCompile(`^[A-Za-z0-9-]{1,64}$`)

var errLineTooLong = errors.New("строка потока событий слишком длинная")

// readLine читает строку, не накапливая больше maxSSELine байт.
func readLine(r *bufio.Reader) (string, error) {
	var buf []byte
	for {
		part, err := r.ReadSlice('\n')
		if len(buf)+len(part) > maxSSELine+2 {
			return "", errLineTooLong
		}
		buf = append(buf, part...)
		if err == nil {
			break
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		return "", err
	}
	return strings.TrimRight(string(buf), "\r\n"), nil
}

func (c *connector) readEvents(ctx context.Context, body io.Reader, activity func()) error {
	r := bufio.NewReaderSize(body, 32<<10)
	var name, id string
	var data []byte
	for {
		line, err := readLine(r)
		if err != nil {
			if ctx.Err() != nil && c.ctx.Err() == nil {
				return &connError{"Сервер не присылает данные (таймаут)"}
			}
			return err
		}
		activity()
		switch {
		case line == "":
			if name != "" && len(data) > 0 {
				if id == "" {
					c.dispatch(name, data)
				} else if err := c.waitEvent(ctx); err != nil {
					return err
				} else {
					c.deliver(name, data)
				}
			}
			if id != "" {
				c.mu.Lock()
				c.lastEvent = id
				c.mu.Unlock()
			}
			name, id, data = "", "", nil
		case line[0] == ':':
		default:
			field, val, _ := strings.Cut(line, ":")
			val = strings.TrimPrefix(val, " ")
			switch field {
			case "event":
				name = val
			case "id":
				if eventIDRe.MatchString(val) {
					id = val
				}
			case "data":
				if len(data)+len(val)+1 > maxSSELine {
					return errLineTooLong
				}
				if len(data) > 0 {
					data = append(data, '\n')
				}
				data = append(data, val...)
			}
		}
	}
}

// Ограничение частоты событий от ноды (token bucket): лишние отбрасываются, а те, о которых надо оповестить
// (они с номером), ждут: пока они ждут, поток не читается.
const (
	eventRate  = 50.0  // событий в секунду
	eventBurst = 100.0 // запас
)

func (c *connector) allowEvent() bool {
	c.rlMu.Lock()
	defer c.rlMu.Unlock()
	now := time.Now()
	c.rlTokens += now.Sub(c.rlLast).Seconds() * eventRate
	if c.rlTokens > eventBurst {
		c.rlTokens = eventBurst
	}
	c.rlLast = now
	if c.rlTokens < 1 {
		return false
	}
	c.rlTokens--
	return true
}

// waitEvent ждёт места в лимите; ошибка — поток закрыли раньше.
func (c *connector) waitEvent(ctx context.Context) error {
	for !c.allowEvent() {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second / eventRate):
		}
	}
	return nil
}

// statusResyncDelay — пауза перед перечитыванием статусов после всплеска событий.
var statusResyncDelay = time.Second

// scheduleStatusResync: статус аккаунта нельзя терять молча, поэтому после отброшенного статуса
// через statusResyncDelay перечитываются списки и статусы (одно перечитывание за раз).
func (c *connector) scheduleStatusResync() {
	if c.ctx.Err() != nil || !c.resyncing.CompareAndSwap(false, true) {
		return
	}
	c.bg.Add(1)
	go func() {
		defer c.bg.Done()
		t := time.NewTimer(statusResyncDelay)
		defer t.Stop()
		select {
		case <-c.ctx.Done():
			c.resyncing.Store(false)
			return
		case <-t.C:
		}
		c.resyncing.Store(false)
		_ = c.refreshAccounts(c.ctx, true)
	}()
}

func (c *connector) dispatch(name string, data []byte) {
	if !c.allowEvent() {
		if name == nodeapi.EventAccountStatus {
			c.scheduleStatusResync()
		}
		return
	}
	c.deliver(name, data)
}

func (c *connector) deliver(name string, data []byte) {
	if len(bytes.TrimSpace(data)) == 0 || bytes.TrimSpace(data)[0] != '{' {
		return // ожидается JSON-объект
	}
	switch name {
	case nodeapi.EventFP:
		var ev core.EventDTO
		if json.Unmarshal(data, &ev) != nil || !c.accountKnown(ev.AccountID) {
			return
		}
		if ev.Message != nil {
			checkReview(ev.Message)
		}
		c.publish("fp:event", ev)
	case nodeapi.EventAccountStatus:
		var st core.AccountStatus
		if json.Unmarshal(data, &st) != nil || !c.accountKnown(st.AccountID) {
			return
		}
		c.publish("fp:account_status", trimStatus(st))
	case nodeapi.EventPluginUI:
		var ev plugins.UIEvent
		if json.Unmarshal(data, &ev) != nil {
			return
		}
		c.publish("plugin:ui", PluginUIEvent{ServerID: c.id, PluginID: truncate(ev.PluginID, 100), Kind: truncate(ev.Kind, 32),
			TabID: truncate(ev.TabID, 100), Text: truncate(ev.Text, 2000)})
	}
}

// accountKnown: событие принимается, только если аккаунт принадлежит этому серверу. Неизвестный
// аккаунт — повод асинхронно перечитать список (по одному за раз, не чаще раза в minRefreshGap);
// само событие отбрасывается, чтобы не блокировать чтение потока.
func (c *connector) accountKnown(id string) bool {
	if id == "" {
		return false
	}
	if c.knows(id) {
		return c.s.routedTo(id, c.id) // заявлен и другим сервером — события не принимаются ни от кого
	}
	c.mu.Lock()
	recent := time.Since(c.lastRefresh) < minRefreshGap
	c.mu.Unlock()
	if recent || c.ctx.Err() != nil || !c.refreshing.CompareAndSwap(false, true) {
		return false
	}
	c.bg.Add(1)
	go func() {
		defer c.bg.Done()
		defer c.refreshing.Store(false)
		_ = c.refreshAccounts(c.ctx, true)
	}()
	return false
}
