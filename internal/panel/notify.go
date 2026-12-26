package panel

import (
	"crypto/rand"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"funpay-manager/internal/core"
)

const (
	maxNotifyTitle   = 64
	maxNotifyBody    = 200
	maxNotifyTargets = 64

	// Лимит показов считается отдельно для каждого типа. У каждого чата (для заказов и сбоев — аккаунта) он свой,
	// чтобы один собеседник не вытеснил остальных; у сервера — общий и выше: нода может придумать сколько угодно чатов.
	notifyBurst = 10
	notifyEvery = 6 * time.Second
	serverBurst = 30
	serverEvery = time.Second

	// maxNotifyHeld — сколько оповещений сверх лимита ждут показа, на каждый сервер. В первой половине мест
	// у каждого источника своё, дальше — одно на аккаунт, а когда заняты все — ещё по одному общему на тип.
	maxNotifyHeld = 64

	// maxNotifyBuckets — с какого числа лимитов удаляются восстановившиеся.
	maxNotifyBuckets = 256
	// maxOrderMarks — сколько ещё не сведённых событий о покупках помнить на аккаунт.
	maxOrderMarks = 20

	// lateOrderMessage — сколько после показа заказа по счётчику сообщение об оплате считается сообщением о нём же.
	// Нода может дочитывать историю и дольше: тогда заказ покажется дважды, зато следующий не потеряется.
	lateOrderMessage = time.Minute
)

// Notification — оповещение для Windows. ID случайный: куда ведёт щелчок, знает только сессия панели.
type Notification struct {
	ID    string
	Title string
	Body  string
	Sound string // звуковое событие Windows; пусто — без звука
}

// NotifyTarget — что открыть по щелчку на оповещении.
type NotifyTarget struct {
	View      string `json:"view"` // раздел: chats | accounts | servers | plugins
	AccountID string `json:"account_id"`
	ChatID    int64  `json:"chat_id"`
}

type notifyKind int

const (
	kindMessage notifyKind = iota
	kindOrder
	kindFailure
	kindPlugin
	kindCount
)

func (k notifyKind) enabled(s NotifySettings) bool {
	return s.Enabled && [kindCount]bool{s.Messages, s.Orders, s.Failures, s.Plugins}[k]
}

// lockedTitle — всё, что видно на экране пароля: только тип события.
func (k notifyKind) lockedTitle() string {
	return [kindCount]string{"Новое сообщение", "Новый заказ", "Сбой подключения", "Оповещение плагина"}[k]
}

// paidRe — системное сообщение FunPay об оплате. Применяется только к сообщениям с признаком System:
// такой же текст может набрать и покупатель.
var paidRe = regexp.MustCompile(`(?i)^(?:Покупатель|The buyer)\s+(\S+)\s+(?:оплатил заказ|has paid for order)\s+#[A-Za-z0-9]{6,12}`)

// notifier решает, какие события серверов показать оповещением Windows. Живёт вместе с сессией.
// Порядок блокировок: session.smu можно держать при входе сюда, поэтому под mu её не берут.
type notifier struct {
	p *Panel
	s *session

	mu      sync.Mutex
	stopped bool
	buckets map[string]*notifyBucket
	users   map[string]string // accountID -> имя на FunPay
	orders  map[string]*orderState
	fails   map[string]*failState
	targets map[string]NotifyTarget
	ids     []string // ключи targets в порядке показа
	clicked *NotifyTarget
	held    map[string]*heldNotice

	openAccount string // чат, открытый в окне панели; пусто — никакой
	openChat    int64
}

// heldNotice — оповещение, которому не хватило лимита. Следующие от того же источника заменяют его текст.
type heldNotice struct {
	kind        notifyKind
	src         notifySource
	title, body string
	target      NotifyTarget
	mixed       bool // собрано из разных чатов: открытый чат показывает не всё
	count       int
	timer       *time.Timer
}

func newNotifier(p *Panel, s *session) *notifier {
	return &notifier{p: p, s: s, buckets: map[string]*notifyBucket{}, users: map[string]string{}, orders: map[string]*orderState{},
		fails: map[string]*failState{}, targets: map[string]NotifyTarget{}, held: map[string]*heldNotice{}}
}

// stop отменяет отложенные показы; после него ничего не показывается.
func (n *notifier) stop() {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.stopped = true
	for _, o := range n.orders {
		for _, w := range o.waiting {
			w.timer.Stop()
		}
	}
	for _, f := range n.fails {
		f.stopTimer()
	}
	n.dropHeld(func(*heldNotice) bool { return true })
}

// dropHeld забывает отложенные оповещения, подходящие под match. Под mu.
func (n *notifier) dropHeld(match func(h *heldNotice) bool) {
	for k, h := range n.held {
		if match(h) {
			h.timer.Stop()
			delete(n.held, k)
		}
	}
}

// forget удаляет состояние аккаунтов, которых больше нет ни на одном сервере.
func (n *notifier) forget(ids []string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, id := range ids {
		if o := n.orders[id]; o != nil {
			for _, w := range o.waiting {
				w.timer.Stop()
			}
			o.waiting = nil
		}
		if f := n.fails["account:"+id]; f != nil {
			f.stopTimer()
		}
		delete(n.orders, id)
		delete(n.fails, "account:"+id)
		delete(n.users, id)
	}
	if len(n.held) > 0 {
		n.dropHeld(func(h *heldNotice) bool { return h.target.AccountID != "" && slices.Contains(ids, h.target.AccountID) })
	}
}

// forgetServer удаляет состояние сервера, удалённого из панели.
func (n *notifier) forgetServer(id string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if f := n.fails["server:"+id]; f != nil {
		f.stopTimer()
		delete(n.fails, "server:"+id)
	}
	n.dropHeld(func(h *heldNotice) bool { return h.src.server == id })
}

// event разбирает событие сервера. locked — панель закрыта экраном пароля.
func (n *notifier) event(c *connector, data any, locked bool) {
	if n.p.cfg.Notify == nil {
		return
	}
	switch ev := data.(type) {
	case core.EventDTO:
		switch {
		case ev.Type == "new_order":
			n.orderCounted(c, ev)
		case ev.Type == "new_message" && ev.Message != nil && !ev.Message.Mine:
			n.message(c, ev, !locked && n.onScreen(ev.AccountID, ev.ChatID))
		}
	case core.AccountStatus:
		n.accountStatus(c, ev)
	case ServerInfo:
		n.serverStatus(ev)
	case PluginUIEvent:
		if ev.Kind == "notify" && ev.Text != "" {
			n.show(kindPlugin, notifySource{c.id, ev.PluginID}, "Плагин "+ev.PluginID, ev.Text, NotifyTarget{View: "plugins"})
		}
	}
}

// onScreen: этот чат открыт в активном окне панели. Только тогда оповещение не нужно.
func (n *notifier) onScreen(accountID string, chatID int64) bool {
	n.mu.Lock()
	open := chatID != 0 && n.openChat == chatID && n.openAccount == accountID
	n.mu.Unlock()
	return open && n.p.cfg.WindowActive != nil && n.p.cfg.WindowActive()
}

// OpenedChat сообщает, какой чат открыт в окне панели; пустой аккаунт — никакой.
func (p *Panel) OpenedChat(accountID string, chatID int64) {
	if s := p.current(); s != nil {
		s.notify.mu.Lock()
		s.notify.openAccount, s.notify.openChat = accountID, chatID
		s.notify.mu.Unlock()
	}
}

// notifySource — чей лимит расходует оповещение: сервер и чат, аккаунт или плагин на нём.
type notifySource struct{ server, key string }

// show отдаёт оповещение в Windows, если этот тип включён. Сверх лимита оно откладывается, а не пропадает.
func (n *notifier) show(kind notifyKind, src notifySource, title, body string, target NotifyTarget) {
	if !kind.enabled(n.s.getSettings().Notify) {
		return
	}
	title, body = cleanNotify(title, maxNotifyTitle), cleanNotify(body, maxNotifyBody)
	key := strconv.Itoa(int(kind)) + "|" + src.server + "|" + src.key
	count := 1
	n.mu.Lock()
	if n.stopped {
		n.mu.Unlock()
		return
	}
	if !n.allow(kind, src, time.Now()) {
		n.hold(key, kind, src, title, body, target)
		n.mu.Unlock()
		return
	}
	if h := n.held[key]; h != nil { // отложенные раньше уходят вместе с этим
		count += h.count
		h.timer.Stop()
		delete(n.held, key)
	}
	n.mu.Unlock()
	n.emit(kind, title, body, count, target)
}

// hold откладывает оповещение до свободного места в лимите. Под mu.
func (n *notifier) hold(key string, kind notifyKind, src notifySource, title, body string, target NotifyTarget) {
	h, used := n.held[key], 0
	for _, x := range n.held {
		if x.src.server == src.server {
			used++
		}
	}
	if h == nil && used >= maxNotifyHeld/2 {
		title, body = kind.lockedTitle(), truncate(title+": "+body, maxNotifyBody)
		// лимит у общего оповещения свой: по лимиту последнего отправителя его задерживал бы самый болтливый
		common := strconv.Itoa(int(kind)) + "|" + src.server
		key, src.key = "account|"+common+"|"+target.AccountID, "account|"+target.AccountID
		if h = n.held[key]; h == nil && used >= maxNotifyHeld {
			key, src.key, target = "all|"+common, "all", NotifyTarget{View: target.View}
			h = n.held[key]
		}
	}
	if h == nil {
		h = &heldNotice{target: target}
		h.timer = time.AfterFunc(n.p.cfg.HoldWait, func() { n.release(key, h) })
		n.held[key] = h
	}
	h.mixed = h.mixed || h.target != target
	h.kind, h.src, h.title, h.body, h.target = kind, src, title, body, target
	h.count++
}

// release показывает отложенное оповещение, если место уже есть, иначе ждёт дальше.
func (n *notifier) release(key string, h *heldNotice) {
	n.mu.Lock()
	target, mixed := h.target, h.mixed
	n.mu.Unlock()
	seen := !mixed && !n.p.checkIdle(n.s) && n.onScreen(target.AccountID, target.ChatID)
	n.mu.Lock()
	if n.stopped || n.held[key] != h {
		n.mu.Unlock()
		return
	}
	if seen = seen && !h.mixed && h.target == target; !seen && !n.allow(h.kind, h.src, time.Now()) {
		h.timer.Reset(n.p.cfg.HoldWait)
		n.mu.Unlock()
		return
	}
	h.timer.Stop()
	delete(n.held, key)
	out := *h
	n.mu.Unlock()
	if !seen {
		n.emit(out.kind, out.title, out.body, out.count, out.target)
	}
}

// emit показывает оповещение; count — сколько событий оно заменяет.
func (n *notifier) emit(kind notifyKind, title, body string, count int, target NotifyTarget) {
	st := n.s.getSettings().Notify
	if !kind.enabled(st) { // тип могли выключить, пока оповещение ждало
		return
	}
	if count > 1 {
		more := " (и ещё " + strconv.Itoa(count-1) + ")"
		body = truncate(body, maxNotifyBody-len([]rune(more))) + more
	}
	sound := ""
	if st.Sound {
		sound = notifySounds[st.SoundName]
	}
	if n.p.checkIdle(n.s) {
		title, body = kind.lockedTitle(), "Введите мастер-пароль, чтобы увидеть подробности"
	}
	id := rand.Text()
	n.mu.Lock()
	if n.stopped {
		n.mu.Unlock()
		return
	}
	n.targets[id] = target
	n.ids = append(n.ids, id)
	if len(n.ids) > maxNotifyTargets {
		delete(n.targets, n.ids[0])
		n.ids = n.ids[1:]
	}
	n.mu.Unlock()
	n.p.cfg.Notify(Notification{ID: id, Title: title, Body: body, Sound: sound})
}

// accountName — имя аккаунта в панели.
func accountName(c *connector, id string) string {
	for _, a := range c.cachedAccounts() {
		if a.ID == id {
			return a.Name
		}
	}
	return ""
}

// withAccount добавляет к заголовку имя аккаунта, если аккаунтов несколько.
func (n *notifier) withAccount(title string, c *connector, id string) string {
	total := 0
	for _, x := range n.s.connList() {
		total += len(x.accountIDs())
	}
	name := accountName(c, id)
	if total < 2 || name == "" {
		return title
	}
	return truncate(title, 36) + " · " + truncate(name, 24)
}

// ---- сообщения и заказы ----

// orderState сводит два события об одной покупке: рост счётчика продаж и системное сообщение об оплате.
type orderState struct {
	waiting []*orderWait // счётчик вырос, сообщения ещё нет
	told    []time.Time  // сообщение было, счётчик ещё не вырос
	counted []time.Time  // показано по счётчику, сообщение может опоздать
}

type orderWait struct{ timer *time.Timer }

func addMark(list []time.Time, now time.Time) []time.Time {
	list = append(list, now)
	return list[max(0, len(list)-maxOrderMarks):]
}

// takeFresh убирает из списка записи старше ttl и самую старую из оставшихся; false — брать нечего.
func takeFresh(list *[]time.Time, now time.Time, ttl time.Duration) bool {
	l := *list
	for len(l) > 0 && now.Sub(l[0]) > ttl {
		l = l[1:]
	}
	ok := len(l) > 0
	if ok {
		l = l[1:]
	}
	*list = l
	return ok
}

func (n *notifier) order(accountID string) *orderState {
	o := n.orders[accountID]
	if o == nil {
		o = &orderState{}
		n.orders[accountID] = o
	}
	return o
}

func (n *notifier) message(c *connector, ev core.EventDTO, seen bool) {
	m, target := ev.Message, NotifyTarget{View: "chats", AccountID: ev.AccountID, ChatID: ev.ChatID}
	if m.System {
		if paid := paidRe.FindStringSubmatch(strings.TrimSpace(m.Text)); paid != nil && !n.isOwner(ev.AccountID, paid[1]) {
			if n.orderTold(ev.AccountID) && !seen {
				n.show(kindOrder, notifySource{c.id, ev.AccountID}, n.withAccount("Новый заказ", c, ev.AccountID), m.Text, target)
			}
			return
		}
	}
	if seen {
		return
	}
	// Имя выбирает сам собеседник, поэтому заголовок всегда начинается с наших слов: сообщение не выдать за заказ.
	title := "Уведомление FunPay"
	if !m.System {
		title = "Сообщение от " + orText(cleanNotify(m.Author, maxNotifyTitle), "покупателя")
	} else if m.Stars > 0 { // проверена в checkReview
		title = "Отзыв " + strings.Repeat("★", m.Stars) + strings.Repeat("☆", 5-m.Stars) + " (" + strconv.Itoa(m.Stars) + " из 5)"
	}
	empty := "Картинка"
	if m.ImageURL == "" {
		empty = "Сообщение без текста"
	}
	n.show(kindMessage, notifySource{c.id, ev.AccountID + ":" + strconv.FormatInt(ev.ChatID, 10)},
		n.withAccount(title, c, ev.AccountID), orText(cleanNotify(m.Text, maxNotifyBody), empty), target)
}

func (n *notifier) isOwner(accountID, buyer string) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	return strings.EqualFold(n.users[accountID], buyer)
}

// orderTold отмечает сообщение об оплате; false — об этой покупке пользователь уже знает.
func (n *notifier) orderTold(accountID string) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	o := n.order(accountID)
	if len(o.waiting) > 0 {
		w := o.waiting[0]
		o.waiting = o.waiting[1:]
		w.timer.Stop()
		return true
	}
	now := time.Now()
	if takeFresh(&o.counted, now, lateOrderMessage) {
		return false
	}
	o.told = addMark(o.told, now)
	return true
}

// orderCounted: счётчик продаж вырос. Показываем не сразу: в сообщении об оплате есть чат и номер заказа.
func (n *notifier) orderCounted(c *connector, ev core.EventDTO) {
	n.mu.Lock()
	defer n.mu.Unlock()
	o := n.order(ev.AccountID)
	if n.stopped || len(o.waiting) >= maxOrderMarks || takeFresh(&o.told, time.Now(), n.p.cfg.OrderWait) {
		return
	}
	w := &orderWait{}
	o.waiting = append(o.waiting, w)
	id, sales := ev.AccountID, strconv.Itoa(ev.ActiveSales) // таймер не должен удерживать всё событие: его размер задаёт нода
	w.timer = time.AfterFunc(n.p.cfg.OrderWait, func() {
		if !n.orderExpired(o, w) {
			return
		}
		n.show(kindOrder, notifySource{c.id, id}, n.withAccount("Новый заказ", c, id), "Активных продаж: "+sales,
			NotifyTarget{View: "chats", AccountID: id})
	})
}

// orderExpired: сообщения об оплате не дождались; false — оно успело прийти.
func (n *notifier) orderExpired(o *orderState, w *orderWait) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	for i, x := range o.waiting {
		if x == w {
			o.waiting = append(o.waiting[:i:i], o.waiting[i+1:]...)
			o.counted = addMark(o.counted, time.Now())
			return true
		}
	}
	return false
}

// ---- сбои ----

// failState — текущий сбой аккаунта или сервера; удаляется, когда связь восстановлена.
type failState struct {
	state, text string
	shown       string // состояние, о котором пользователь уже знает
	timer       *time.Timer
}

func (f *failState) stopTimer() {
	if f.timer != nil {
		f.timer.Stop()
		f.timer = nil
	}
}

func (n *notifier) accountStatus(c *connector, st core.AccountStatus) {
	key := "account:" + st.AccountID
	n.mu.Lock()
	if st.Username != "" {
		n.users[st.AccountID] = st.Username
	}
	f := n.fails[key]
	switch {
	case n.stopped:
	case st.State == core.StateOnline || st.State == core.StateDisabled:
		if f != nil {
			f.stopTimer()
			delete(n.fails, key)
		}
	case st.State == core.StateError || st.State == core.StateUnauthorized:
		if f == nil {
			f = &failState{}
			n.fails[key] = f
		}
		f.state, f.text = st.State, st.Error
		if st.State == core.StateUnauthorized && f.shown != st.State { // само не пройдёт, нужен новый ключ
			f.stopTimer()
			f.shown = st.State
			n.mu.Unlock()
			n.showAccountFailure(c, st.AccountID, st.Error)
			return
		}
		if f.shown == "" && f.timer == nil {
			f.timer = time.AfterFunc(n.p.cfg.FailureWait, func() { n.accountFailed(key, st.AccountID, f) })
		}
	case f != nil: // подключение или недоступный сервер: сбой не подтверждён, но и не снят
		f.state = st.State
	}
	n.mu.Unlock()
}

func (n *notifier) accountFailed(key, id string, f *failState) {
	c := n.s.routeOf(id) // за время ожидания аккаунт могли удалить, а серверу — сменить адрес
	if c == nil {
		n.mu.Lock()
		f.timer = nil // следующий статус начнёт ожидание заново
		n.mu.Unlock()
		return
	}
	if text, ok := n.failed(key, f, core.StateError); ok {
		n.showAccountFailure(c, id, text)
	}
}

func (n *notifier) serverStatus(si ServerInfo) {
	key := "server:" + si.ID
	n.mu.Lock()
	defer n.mu.Unlock()
	f := n.fails[key]
	switch {
	case n.stopped:
	case si.State == StateOnline:
		if f != nil {
			f.stopTimer()
			delete(n.fails, key)
		}
	case si.State == StateOffline:
		if f == nil {
			f = &failState{}
			n.fails[key] = f
		}
		f.state = si.State
		if f.shown == "" && f.timer == nil {
			f.timer = time.AfterFunc(n.p.cfg.FailureWait, func() { n.serverFailed(key, si.ID, f) })
		}
	}
}

func (n *notifier) serverFailed(key, id string, f *failState) {
	c := n.s.conn(id) // сервер могли удалить, переименовать или сменить ему адрес
	if c == nil {
		return
	}
	info := c.info()
	n.mu.Lock()
	if n.fails[key] == f {
		f.state = info.State
	}
	n.mu.Unlock()
	if _, ok := n.failed(key, f, StateOffline); ok {
		n.show(kindFailure, notifySource{server: id}, "Сервер "+info.Name+" недоступен", orText(info.Error, "Нет связи с сервером"), NotifyTarget{View: "servers"})
	}
}

// failed: время ожидания вышло. true — сбой всё ещё длится, и о нём ещё не сообщали.
func (n *notifier) failed(key string, f *failState, state string) (string, bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.stopped || n.fails[key] != f {
		return "", false
	}
	f.timer = nil
	if f.state != state || f.shown != "" {
		return "", false
	}
	f.shown = state
	return f.text, true
}

func (n *notifier) showAccountFailure(c *connector, accountID, text string) {
	n.show(kindFailure, notifySource{c.id, accountID}, "Аккаунт "+accountName(c, accountID), orText(text, "Нет связи с FunPay"),
		NotifyTarget{View: "accounts", AccountID: accountID})
}

func orText(s, def string) string {
	if strings.TrimSpace(s) == "" {
		return def
	}
	return s
}

// ---- щелчок по оповещению ----

// OpenNotification запоминает, что открыть по щелчку. true — окно может открыть это сразу,
// false — открывать нечего или сначала нужен мастер-пароль.
func (p *Panel) OpenNotification(id string) bool {
	s := p.current()
	if s == nil {
		return false
	}
	n := s.notify
	n.mu.Lock()
	target, ok := n.targets[id]
	if ok {
		n.clicked = &target
	}
	n.mu.Unlock()
	return ok && !p.checkIdle(s)
}

// TakeNotifyTarget отдаёт (один раз) то, что нужно открыть после щелчка; nil — ничего.
func (p *Panel) TakeNotifyTarget() (*NotifyTarget, error) {
	s, err := p.need()
	if err != nil {
		return nil, err
	}
	n := s.notify
	n.mu.Lock()
	defer n.mu.Unlock()
	t := n.clicked
	n.clicked = nil
	return t, nil
}

// ---- вспомогательное ----

// notifyBucket — лимит показов: burst подряд, затем один в every.
type notifyBucket struct {
	burst float64
	every time.Duration
	used  float64
	last  time.Time
}

// free учитывает прошедшее время и сообщает, есть ли место.
func (b *notifyBucket) free(now time.Time) bool {
	b.used = max(0, b.used-float64(now.Sub(b.last))/float64(b.every))
	b.last = now
	return b.used <= b.burst-1
}

// allow занимает место в лимитах сервера и источника. Под mu.
func (n *notifier) allow(kind notifyKind, src notifySource, now time.Time) bool {
	if len(n.buckets) >= maxNotifyBuckets { // до получения лимитов: иначе удалился бы и тот, что сейчас нужен
		for k, b := range n.buckets {
			if b.free(now); b.used == 0 {
				delete(n.buckets, k)
			}
		}
	}
	key := strconv.Itoa(int(kind)) + "|" + src.server
	server := n.bucket(key, serverBurst, serverEvery, now)
	if !server.free(now) { // лимит источника не заводим: иначе их число задавала бы нода
		return false
	}
	one := n.bucket(key+"|"+src.key, notifyBurst, notifyEvery, now)
	if !one.free(now) {
		return false
	}
	server.used++
	one.used++
	return true
}

func (n *notifier) bucket(key string, burst float64, every time.Duration, now time.Time) *notifyBucket {
	b := n.buckets[key]
	if b == nil {
		b = &notifyBucket{burst: burst, every: every, last: now}
		n.buckets[key] = b
	}
	return b
}

// cleanNotify готовит текст к показу. Библиотека оповещений вставляет его в XML внутри CDATA без проверки:
// «]]>» закрыл бы CDATA, а символы, недопустимые в XML, сорвали бы показ. Знаки смены направления текста
// и невидимые знаки убираются, чтобы покупатель не мог подделать вид заголовка. «$(» разрывается на случай, если
// библиотека станет показывать оповещения через PowerShell: там это выполнило бы команду.
func cleanNotify(s string, limit int) string {
	s = strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\r' || r == '\t':
			return ' '
		case r < 0x20, r >= 0x7f && r <= 0x9f, r == 0xFFFE, r == 0xFFFF,
			r == 0x061C, r == 0x200B, r == 0x2060, r == 0xFEFF, r == 0x200E, r == 0x200F, r >= 0x202A && r <= 0x202E, r >= 0x2066 && r <= 0x2069:
			return -1
		}
		return r
	}, strings.ToValidUTF8(s, ""))
	s = strings.NewReplacer("]]>", "]] >", "$(", "$ (").Replace(s)
	return truncate(strings.Join(strings.Fields(s), " "), limit)
}
