package panel

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"

	"funpay-manager/internal/accounts"
	"funpay-manager/internal/core"
	"funpay-manager/internal/funpay"
	"funpay-manager/internal/nodeapi"
	"funpay-manager/internal/plugins"
	"funpay-manager/internal/store"
)

var errNoAccount = errors.New("Аккаунт не найден")

// errAccountConflict: один и тот же ID аккаунта заявили несколько серверов. Какой из них настоящий,
// панель проверить не может, поэтому действия с аккаунтом и его события блокируются до устранения.
var errAccountConflict = errors.New("Аккаунт с этим ID заявлен несколькими серверами: действия с ним заблокированы. Удалите дубликат на одном из серверов")

// setRoutes заменяет маршруты сервера. Остановленный коннектор маршрутов не добавляет (проверка под
// тем же мьютексом, что и dropRoutes). Маршрут есть только у аккаунта, который заявил ровно один
// сервер: нода не должна уметь «забрать» чужой accountID, а при коллизии панель не знает, какой
// сервер настоящий, поэтому не выбирает ни один (порядок подключения ничего не доказывает).
func (s *session) setRoutes(c *connector, ids []string) {
	s.rmu.Lock()
	defer s.rmu.Unlock()
	if s.owner[c.id] != c { // коннектор заменён или удалён: чужих маршрутов не трогаем
		return
	}
	s.removeRoutesLocked(c.id)
	if c.ctx.Err() != nil {
		return
	}
	for _, id := range ids {
		if s.claims[id] == nil {
			s.claims[id] = map[string]struct{}{}
		}
		s.claims[id][c.id] = struct{}{}
		s.rebuildRouteLocked(id)
	}
}

// rebuildRouteLocked пересчитывает маршрут аккаунта по заявкам серверов. Под rmu.
func (s *session) rebuildRouteLocked(id string) {
	set := s.claims[id]
	if len(set) != 1 {
		delete(s.routes, id)
		return
	}
	for sid := range set {
		s.routes[id] = sid
	}
}

// routedTo: маршрут аккаунта ведёт именно на сервер serverID.
func (s *session) routedTo(accountID, serverID string) bool {
	s.rmu.Lock()
	defer s.rmu.Unlock()
	return s.routes[accountID] == serverID
}

// conflicted: аккаунт заявлен несколькими серверами.
func (s *session) conflicted(accountID string) bool {
	s.rmu.Lock()
	defer s.rmu.Unlock()
	return len(s.claims[accountID]) > 1
}

// unclaimed — ID аккаунтов из списка, которых сейчас не заявляет ни один сервер.
func (s *session) unclaimed(list []accounts.Public) []string {
	s.rmu.Lock()
	defer s.rmu.Unlock()
	var out []string
	for _, a := range list {
		if len(s.claims[a.ID]) == 0 {
			out = append(out, a.ID)
		}
	}
	return out
}

// registerOwner делает c текущим коннектором своего сервера (вызывается при создании).
func (s *session) registerOwner(c *connector) {
	s.rmu.Lock()
	s.owner[c.id] = c
	s.rmu.Unlock()
}

func (s *session) removeRoutesLocked(serverID string) {
	for id, set := range s.claims {
		if _, ok := set[serverID]; !ok {
			continue
		}
		delete(set, serverID)
		if len(set) == 0 {
			delete(s.claims, id)
		}
		s.rebuildRouteLocked(id)
	}
}

// dropRoutes снимает маршруты удаляемого коннектора, если он ещё текущий.
func (s *session) dropRoutes(c *connector) {
	s.rmu.Lock()
	defer s.rmu.Unlock()
	if s.owner[c.id] != c {
		return
	}
	delete(s.owner, c.id)
	s.removeRoutesLocked(c.id)
}

func (s *session) conn(id string) *connector {
	s.smu.Lock()
	defer s.smu.Unlock()
	return s.conns[id]
}

// connList — коннекторы в порядке добавления серверов.
func (s *session) connList() []*connector {
	s.smu.Lock()
	defer s.smu.Unlock()
	out := make([]*connector, 0, len(s.records))
	for _, r := range s.records {
		if c := s.conns[r.ID]; c != nil {
			out = append(out, c)
		}
	}
	return out
}

func (s *session) onlineConns() []*connector {
	var out []*connector
	for _, c := range s.connList() {
		if c.isOnline() {
			out = append(out, c)
		}
	}
	return out
}

func (s *session) routeOf(accountID string) *connector {
	s.rmu.Lock()
	sid, ok := s.routes[accountID]
	s.rmu.Unlock()
	if !ok {
		return nil
	}
	return s.conn(sid)
}

// forEach выполняет f параллельно для коннекторов; результаты — в порядке коннекторов.
func forEach[T any](conns []*connector, f func(c *connector) (T, error)) ([]T, []error) {
	res := make([]T, len(conns))
	errs := make([]error, len(conns))
	var wg sync.WaitGroup
	for i, c := range conns {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res[i], errs[i] = f(c)
		}()
	}
	wg.Wait()
	return res, errs
}

// accountConn находит сервер аккаунта; при неизвестном id перечитывает списки онлайн-серверов.
func (p *Panel) accountConn(ctx context.Context, s *session, accountID string) (*connector, error) {
	if c := s.routeOf(accountID); c != nil {
		return c, nil
	}
	forEach(s.onlineConns(), func(c *connector) (struct{}, error) {
		return struct{}{}, c.refreshAccounts(ctx, false)
	})
	if c := s.routeOf(accountID); c != nil {
		return c, nil
	}
	if s.conflicted(accountID) {
		return nil, errAccountConflict
	}
	return nil, errNoAccount
}

func (p *Panel) serverConn(s *session, serverID string) (*connector, error) {
	c := s.conn(serverID)
	if c == nil {
		return nil, errNoServer
	}
	return c, nil
}

// callAccount вызывает метод на сервере аккаунта.
func (p *Panel) callAccount(ctx context.Context, accountID, method string, params, out any, secrets ...string) error {
	s, err := p.need()
	if err != nil {
		return err
	}
	c, err := p.accountConn(ctx, s, accountID)
	if err != nil {
		return err
	}
	return wrapRemote(c.call(ctx, method, params, out), secrets)
}

// callServer вызывает метод на указанном сервере.
func (p *Panel) callServer(ctx context.Context, serverID, method string, params, out any) error {
	s, err := p.need()
	if err != nil {
		return err
	}
	c, err := p.serverConn(s, serverID)
	if err != nil {
		return err
	}
	return wrapRemote(c.call(ctx, method, params, out), nil)
}

// wrapRemote оставляет тексты ошибок как есть (они уже русские), вырезая секреты.
func wrapRemote(err error, secrets []string) error {
	if err == nil {
		return nil
	}
	var ae *appError
	if errors.As(err, &ae) {
		return errors.New(redact(ae.msg, secrets))
	}
	return wrapErr(err, secrets...)
}

// ---- аккаунты ----

func toAccount(pub accounts.Public, c *connector) Account {
	return Account{ID: pub.ID, Name: pub.Name, UserAgent: pub.UserAgent, ProxyEnabled: pub.ProxyEnabled,
		ProxyType: pub.ProxyType, ProxyHost: pub.ProxyHost, ProxyPort: pub.ProxyPort, HasProxyAuth: pub.HasProxyAuth,
		Enabled: pub.Enabled, ServerID: c.id, ServerName: c.serverName()}
}

// ListAccounts — аккаунты всех серверов. Для недоступного сервера берётся последний известный список.
func (p *Panel) ListAccounts(ctx context.Context) ([]Account, error) {
	s, err := p.need()
	if err != nil {
		return nil, err
	}
	conns := s.connList()
	lists, _ := forEach(conns, func(c *connector) ([]accounts.Public, error) {
		if !c.isOnline() {
			return c.cachedAccounts(), nil
		}
		if err := c.refreshAccounts(ctx, false); err != nil {
			return c.cachedAccounts(), nil
		}
		return c.cachedAccounts(), nil
	})
	out := []Account{}
	for i, c := range conns {
		for _, a := range lists[i] {
			out = append(out, toAccount(a, c))
		}
	}
	return out, nil
}

func (p *Panel) AddAccount(ctx context.Context, in AccountInput) (Account, error) {
	s, err := p.need()
	if err != nil {
		return Account{}, err
	}
	c, err := p.serverConn(s, in.ServerID)
	if err != nil {
		return Account{}, err
	}
	ci := in.core()
	ci.ID = ""
	var pub accounts.Public
	if err := c.call(ctx, nodeapi.MAccountsAdd, ci, &pub); err != nil {
		return Account{}, wrapRemote(err, []string{in.GoldenKey, in.ProxyPassword})
	}
	_ = c.refreshAccounts(ctx, false)
	return toAccount(pub, c), nil
}

func (p *Panel) UpdateAccount(ctx context.Context, in AccountInput) (Account, error) {
	s, err := p.need()
	if err != nil {
		return Account{}, err
	}
	c, err := p.accountConn(ctx, s, in.ID)
	if err != nil {
		return Account{}, err
	}
	// Введённые данные (golden_key, пароль прокси) уходят только на сервер, для которого их вводили.
	if in.ServerID == "" || c.id != in.ServerID {
		return Account{}, errors.New("аккаунт сейчас относится к другому серверу: обновите список и откройте форму заново")
	}
	var pub accounts.Public
	if err := c.call(ctx, nodeapi.MAccountsUpdate, in.core(), &pub); err != nil {
		return Account{}, wrapRemote(err, []string{in.GoldenKey, in.ProxyPassword})
	}
	_ = c.refreshAccounts(ctx, false)
	return toAccount(pub, c), nil
}

func (p *Panel) DeleteAccount(ctx context.Context, id string) error {
	s, err := p.need()
	if err != nil {
		return err
	}
	c, err := p.accountConn(ctx, s, id)
	if err != nil {
		return err
	}
	if err := c.call(ctx, nodeapi.MAccountsDelete, nodeapi.IDParams{ID: id}, nil); err != nil {
		return wrapRemote(err, nil)
	}
	_ = c.refreshAccounts(ctx, false)
	return nil
}

// AccountStatuses — статусы всех аккаунтов; у аккаунтов недоступных серверов состояние "offline".
func (p *Panel) AccountStatuses(ctx context.Context) ([]core.AccountStatus, error) {
	s, err := p.need()
	if err != nil {
		return nil, err
	}
	conns := s.connList()
	lists, _ := forEach(conns, func(c *connector) ([]core.AccountStatus, error) {
		offline := func() []core.AccountStatus {
			var out []core.AccountStatus
			for _, id := range c.accountIDs() {
				if !c.owns(id) {
					continue
				}
				out = append(out, core.AccountStatus{AccountID: id, State: StateOfflineAccount,
					Error: "Сервер «" + c.serverName() + "» недоступен"})
			}
			return out
		}
		if !c.isOnline() {
			return offline(), nil
		}
		var sts []core.AccountStatus
		if err := c.call(ctx, nodeapi.MAccountsStatuses, nil, &sts); err != nil {
			return offline(), nil
		}
		out := sts[:0]
		for _, st := range sts {
			if c.owns(st.AccountID) {
				out = append(out, st)
			}
		}
		return out, nil
	})
	out := []core.AccountStatus{}
	for _, l := range lists {
		out = append(out, l...)
	}
	return out, nil
}

// ---- чаты ----

func (p *Panel) GetChats(ctx context.Context, accountID string) ([]core.ChatDTO, error) {
	var out []core.ChatDTO
	err := p.callAccount(ctx, accountID, nodeapi.MChatsList, nodeapi.AccountParams{AccountID: accountID}, &out)
	return out, err
}

func (p *Panel) GetChatHistory(ctx context.Context, accountID string, chatID, beforeID int64) ([]core.MessageDTO, error) {
	var out []core.MessageDTO
	err := p.callAccount(ctx, accountID, nodeapi.MChatsHistory,
		nodeapi.ChatHistoryParams{AccountID: accountID, ChatID: chatID, BeforeID: beforeID}, &out)
	for i := range out {
		checkReview(&out[i])
	}
	return out, err
}

func (p *Panel) GetChatImage(ctx context.Context, accountID, imageURL string) (string, error) {
	var out string
	err := p.callAccount(ctx, accountID, nodeapi.MChatsImage, nodeapi.ChatImageParams{AccountID: accountID, URL: imageURL}, &out)
	return out, err
}

func (p *Panel) SendMessage(ctx context.Context, accountID string, chatID int64, text string) error {
	return p.callAccount(ctx, accountID, nodeapi.MChatsSend,
		nodeapi.ChatSendParams{AccountID: accountID, ChatID: chatID, Text: text}, nil)
}

func (p *Panel) MarkChatRead(ctx context.Context, accountID string, chatID int64) error {
	return p.callAccount(ctx, accountID, nodeapi.MChatsRead, nodeapi.ChatParams{AccountID: accountID, ChatID: chatID}, nil)
}

func (p *Panel) GetUserStatus(ctx context.Context, accountID string, userID int64) (core.UserStatusDTO, error) {
	var out core.UserStatusDTO
	err := p.callAccount(ctx, accountID, nodeapi.MUserStatus, nodeapi.UserStatusParams{AccountID: accountID, UserID: userID}, &out)
	return out, err
}

// Пределы текста отзыва: на сайте он до 1000 знаков, а нода может прислать сколько угодно.
const (
	maxReviewText = 5000
	maxReviewLot  = 300
)

// checkStars: оценка вне 1–5 — неизвестная.
func checkStars(n int) int {
	if n < 1 || n > 5 {
		return 0
	}
	return n
}

// checkReview проверяет то, что нода сообщила об отзыве в сообщении чата.
func checkReview(m *core.MessageDTO) {
	m.Stars = checkStars(m.Stars)
	if !m.System || !funpay.ValidOrderID(m.ReviewOrder) {
		m.ReviewOrder, m.Stars = "", 0
	}
}

// OrderReview — отзыв покупателя к заказу orderID.
func (p *Panel) OrderReview(ctx context.Context, accountID, orderID string) (core.OrderReviewDTO, error) {
	var out core.OrderReviewDTO
	err := p.callAccount(ctx, accountID, nodeapi.MOrdersReview, nodeapi.OrderParams{AccountID: accountID, OrderID: orderID}, &out)
	out.Stars = checkStars(out.Stars)
	out.Exists = out.Exists && out.Stars > 0
	out.Text, out.Lot = truncate(sanitize(out.Text), maxReviewText), truncate(sanitize(out.Lot), maxReviewLot)
	return out, err
}

// ---- лоты ----

func (p *Panel) GetLots(ctx context.Context, accountID string) ([]core.LotDTO, error) {
	var out []core.LotDTO
	err := p.callAccount(ctx, accountID, nodeapi.MLotsList, nodeapi.AccountParams{AccountID: accountID}, &out)
	return out, err
}

func (p *Panel) GetLotForm(ctx context.Context, accountID string, lotID int64) (*core.LotFormDTO, error) {
	out := &core.LotFormDTO{}
	if err := p.callAccount(ctx, accountID, nodeapi.MLotsForm, nodeapi.LotParams{AccountID: accountID, LotID: lotID}, out); err != nil {
		return nil, err
	}
	return out, nil
}

func (p *Panel) GetNewLotForm(ctx context.Context, accountID string, categoryID int64) (*core.LotFormDTO, error) {
	out := &core.LotFormDTO{}
	if err := p.callAccount(ctx, accountID, nodeapi.MLotsNewForm,
		nodeapi.CategoryParams{AccountID: accountID, CategoryID: categoryID}, out); err != nil {
		return nil, err
	}
	return out, nil
}

func (p *Panel) SaveLot(ctx context.Context, accountID string, lotID, categoryID int64, values, base map[string]any) (*core.SaveLotResult, error) {
	out := &core.SaveLotResult{}
	if err := p.callAccount(ctx, accountID, nodeapi.MLotsSave,
		nodeapi.LotSaveParams{AccountID: accountID, LotID: lotID, CategoryID: categoryID, Values: values, Base: base}, out); err != nil {
		return nil, err
	}
	return out, nil
}

func (p *Panel) DeleteLot(ctx context.Context, accountID string, lotID int64) error {
	return p.callAccount(ctx, accountID, nodeapi.MLotsDelete, nodeapi.LotParams{AccountID: accountID, LotID: lotID}, nil)
}

func (p *Panel) RaiseLots(ctx context.Context, accountID string, categoryID int64) (*core.RaiseResult, error) {
	out := &core.RaiseResult{}
	if err := p.callAccount(ctx, accountID, nodeapi.MLotsRaise,
		nodeapi.CategoryParams{AccountID: accountID, CategoryID: categoryID}, out); err != nil {
		return nil, err
	}
	return out, nil
}

// AutoRaise — автоподнятие лотов аккаунта; Supported == false — нода его ещё не умеет.
func (p *Panel) AutoRaise(ctx context.Context, accountID string) (core.AutoRaiseDTO, error) {
	d, err := p.autoRaise(ctx, accountID, nodeapi.MLotsAutoRaise, nodeapi.AccountParams{AccountID: accountID})
	if errors.Is(err, errOldNode) {
		return core.AutoRaiseDTO{}, nil
	}
	return d, err
}

func (p *Panel) SetAutoRaise(ctx context.Context, accountID string, on bool) (core.AutoRaiseDTO, error) {
	return p.autoRaise(ctx, accountID, nodeapi.MLotsSetAutoRaise, nodeapi.AutoRaiseParams{AccountID: accountID, Enabled: on})
}

var errOldNode = errors.New("Эта версия ноды не умеет поднимать лоты автоматически: обновите ноду")

func (p *Panel) autoRaise(ctx context.Context, accountID, method string, params any) (core.AutoRaiseDTO, error) {
	var d core.AutoRaiseDTO
	if err := p.callAccount(ctx, accountID, method, params, &d); err != nil {
		if strings.HasPrefix(err.Error(), nodeapi.UnknownMethodText) {
			err = errOldNode
		}
		return core.AutoRaiseDTO{}, err
	}
	d.Supported, d.Error = true, truncate(sanitize(d.Error), maxAppErrRunes)
	return d, nil
}

// ---- плагины ----

func (p *Panel) ListPlugins(ctx context.Context, serverID string) ([]plugins.PluginInfo, error) {
	out := []plugins.PluginInfo{}
	err := p.callServer(ctx, serverID, nodeapi.MPluginsList, nil, &out)
	return out, err
}

func (p *Panel) pluginID(ctx context.Context, serverID, method, id string) error {
	return p.callServer(ctx, serverID, method, nodeapi.IDParams{ID: id}, nil)
}

func (p *Panel) EnablePlugin(ctx context.Context, serverID, id string) error {
	return p.pluginID(ctx, serverID, nodeapi.MPluginsEnable, id)
}
func (p *Panel) DisablePlugin(ctx context.Context, serverID, id string) error {
	return p.pluginID(ctx, serverID, nodeapi.MPluginsDisable, id)
}
func (p *Panel) ReloadPlugin(ctx context.Context, serverID, id string) error {
	return p.pluginID(ctx, serverID, nodeapi.MPluginsReload, id)
}
func (p *Panel) DeletePlugin(ctx context.Context, serverID, id string) error {
	return p.pluginID(ctx, serverID, nodeapi.MPluginsDelete, id)
}

func (p *Panel) ReloadPlugins(ctx context.Context, serverID string) ([]plugins.PluginInfo, error) {
	out := []plugins.PluginInfo{}
	err := p.callServer(ctx, serverID, nodeapi.MPluginsReloadAll, nil, &out)
	return out, err
}

func (p *Panel) PluginSettings(ctx context.Context, serverID, id string) ([]plugins.SettingView, error) {
	out := []plugins.SettingView{}
	err := p.callServer(ctx, serverID, nodeapi.MPluginsSettings, nodeapi.IDParams{ID: id}, &out)
	return out, err
}

func (p *Panel) SetPluginSettings(ctx context.Context, serverID, id string, values map[string]any) error {
	return p.callServer(ctx, serverID, nodeapi.MPluginsSetSettings, nodeapi.PluginSettingsParams{ID: id, Values: values}, nil)
}

// PluginTabs — вкладки плагинов всех онлайн-серверов.
func (p *Panel) PluginTabs(ctx context.Context) ([]TabInfo, error) {
	s, err := p.need()
	if err != nil {
		return nil, err
	}
	conns := s.onlineConns()
	lists, _ := forEach(conns, func(c *connector) ([]plugins.TabInfo, error) {
		var l []plugins.TabInfo
		err := c.call(ctx, nodeapi.MPluginsTabs, nil, &l)
		return l, err
	})
	out := []TabInfo{}
	for i, c := range conns {
		for _, t := range lists[i] {
			out = append(out, TabInfo{ServerID: c.id, PluginID: t.PluginID, ID: t.ID, Title: t.Title})
		}
	}
	return out, nil
}

func (p *Panel) RenderPluginTab(ctx context.Context, serverID, pluginID, tabID string) (string, error) {
	var out string
	err := p.callServer(ctx, serverID, nodeapi.MPluginsRenderTab, nodeapi.TabParams{PluginID: pluginID, TabID: tabID}, &out)
	return out, err
}

func (p *Panel) PluginTabAction(ctx context.Context, serverID, pluginID, tabID, actionID string, values map[string]any) error {
	return p.callServer(ctx, serverID, nodeapi.MPluginsTabAction,
		nodeapi.TabActionParams{PluginID: pluginID, TabID: tabID, ActionID: actionID, Values: values}, nil)
}

// ---- журнал ----

const maxLogs = 1000

// ClearLogs очищает журнал сервера serverID, а при пустом serverID — журналы всех онлайн-серверов.
// Ошибки отдельных серверов возвращаются вместе, по строке на сервер.
func (p *Panel) ClearLogs(ctx context.Context, serverID string) error {
	s, err := p.need()
	if err != nil {
		return err
	}
	if serverID != "" {
		c, err := p.serverConn(s, serverID)
		if err != nil {
			return err
		}
		return clearLogs(ctx, c)
	}
	conns := s.onlineConns()
	_, errs := forEach(conns, func(c *connector) (struct{}, error) { return struct{}{}, clearLogs(ctx, c) })
	return errors.Join(errs...)
}

func clearLogs(ctx context.Context, c *connector) error {
	err := c.call(ctx, nodeapi.MLogsClear, nil, nil)
	var ae *appError
	if errors.As(err, &ae) {
		if strings.HasPrefix(ae.msg, "неизвестный метод") {
			return fmt.Errorf("Сервер «%s» не поддерживает очистку журнала: обновите ноду", c.serverName())
		}
		return fmt.Errorf("Сервер «%s»: %w", c.serverName(), wrapRemote(err, nil))
	}
	return wrapRemote(err, nil) // ошибка связи уже содержит имя сервера
}

// RecentLogs — последние записи журналов всех онлайн-серверов (новые первыми).
func (p *Panel) RecentLogs(ctx context.Context, limit int) ([]LogEntry, error) {
	s, err := p.need()
	if err != nil {
		return nil, err
	}
	if limit <= 0 || limit > maxLogs {
		limit = maxLogs
	}
	conns := s.onlineConns()
	lists, errs := forEach(conns, func(c *connector) ([]core.LogDTO, error) {
		var l []core.LogDTO
		err := c.call(ctx, nodeapi.MLogsRecent, nodeapi.LogsParams{Limit: limit}, &l)
		return l, err
	})
	out := []LogEntry{}
	for i, c := range conns {
		if errs[i] != nil { // пустой журнал без объяснения выглядел бы как «ничего не происходило»
			out = append(out, LogEntry{TS: nowMs(), Level: "error", Source: "panel", ServerID: c.id, ServerName: c.serverName(),
				Message: "Не удалось получить журнал: " + truncate(wrapRemote(errs[i], nil).Error(), 500)})
			continue
		}
		for _, e := range lists[i] {
			out = append(out, LogEntry{ID: e.ID, TS: e.TS, AccountID: e.AccountID, Level: e.Level, Source: e.Source,
				Message: truncate(e.Message, 2000), ServerID: c.id, ServerName: c.serverName()})
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].TS != out[j].TS {
			return out[i].TS > out[j].TS
		}
		return out[i].ID > out[j].ID
	})
	return trimLogs(out, limit), nil
}

// trimLogs оставляет limit записей из отсортированного списка. Как и на ноде, места делятся поровну между
// источниками (у каждого сервера свои): шум одного плагина не скрывает события на этом и других серверах.
func trimLogs(l []LogEntry, limit int) []LogEntry {
	groups := make([]string, len(l))
	for i, e := range l {
		groups[i] = e.ServerID + "|" + store.LogGroup(e.Source)
	}
	out := make([]LogEntry, 0, min(limit, len(l)))
	for _, i := range store.FairPick(groups, limit) {
		out = append(out, l[i])
	}
	return out
}
