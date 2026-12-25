package plugins

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"funpay-manager/internal/accounts"
	"funpay-manager/internal/store"
)

type ctxKey struct{}

// PluginIDFromContext возвращает id плагина, от имени которого вызван метод Host
// (SendMessage, ReplyReview, Chats, Lots). Для журнала и аудита.
func PluginIDFromContext(ctx context.Context) (string, bool) {
	id, ok := ctx.Value(ctxKey{}).(string)
	return id, ok && id != ""
}

// Host — то, что плагины могут просить у приложения (реализуется интеграцией).
type Host interface {
	Accounts() []accounts.Public
	SendMessage(ctx context.Context, accountID string, chatID int64, text string) error
	// ReplyReview публикует ответ продавца на отзыв покупателя к заказу orderID (номер без «#»).
	ReplyReview(ctx context.Context, accountID, orderID, text string) error
	// OrderReview возвращает отзыв покупателя к заказу orderID: {exists, stars, text, hasReply}.
	OrderReview(ctx context.Context, accountID, orderID string) (any, error)
	Chats(ctx context.Context, accountID string) (any, error)
	Lots(ctx context.Context, accountID string) (any, error)
}

// Event — событие для плагинов. Data должна сериализоваться в JSON.
type Event struct {
	Type        string
	AccountID   string
	AccountName string // имя аккаунта в панели
	Username    string // имя на FunPay; пусто, пока аккаунт не подключился
	Data        any
}

// UIEvent — уведомление фронтенду от плагина.
type UIEvent struct {
	PluginID string `json:"plugin_id"`
	Kind     string `json:"kind"` // "notify" | "refresh"
	TabID    string `json:"tab_id,omitempty"`
	Text     string `json:"text,omitempty"`
}

type Options struct {
	Dir            string
	Store          *store.Store
	Host           Host
	OnUIEvent      func(UIEvent)
	HandlerTimeout time.Duration // по умолчанию 5с
	QueueSize      int           // по умолчанию 256
	// HostCommand создаёт команду запуска процесса плагина (по умолчанию: текущий exe + HostFlag).
	HostCommand func(pluginID string) *exec.Cmd
	// MemoryLimit — лимит памяти процесса плагина (Job Object на Windows), по умолчанию 256 МБ.
	MemoryLimit int64
	// PingInterval — период проверки живости процесса плагина (по умолчанию 5 с).
	PingInterval time.Duration
	// RestartBackoff — начальная задержка авто-рестарта, удваивается (по умолчанию 1 с).
	RestartBackoff time.Duration
}

// PluginInfo — состояние плагина для GUI.
type PluginInfo struct {
	ID          string         `json:"id"`
	Name        string         `json:"name"`
	Version     string         `json:"version"`
	Author      string         `json:"author"`
	Description string         `json:"description"`
	Permissions []string       `json:"permissions"`
	NetHosts    []string       `json:"net_hosts"`
	Settings    []SettingField `json:"settings"`
	Enabled     bool           `json:"enabled"`
	Running     bool           `json:"running"`
	Error       string         `json:"error,omitempty"`
	// NeedsReapproval — права/автор плагина изменились с момента включения; нужно включить заново.
	NeedsReapproval bool `json:"needs_reapproval"`
}

const (
	maxRestarts    = 3
	restartWindow  = 5 * time.Minute
	reapprovalText = "права изменились — включите заново"
	// updateText — плагин заменён новой версией. Автор в manifest ничем не подтверждён, поэтому
	// новая версия не запускается с прежним утверждением: пользователь включает её сам.
	updateText = "плагин обновлён — проверьте автора и права и включите заново"
	// pendingUpdate — значение sys:enabled после обновления: не совпадает ни с одним отпечатком.
	pendingUpdate = "update"
)

type entry struct {
	folder    string
	man       Manifest
	loadErr   string // ошибка manifest, запуска или причина падения процесса
	p         *proc
	enabled   bool
	starting  bool
	stopped   bool // авто-рестарты исчерпаны: ждём ручного Enable/Reload
	reapprove bool
	crashes   []time.Time
	// startDone закрывается, когда finishStart этой записи завершился полностью
	// (в т.ч. остановил и дождался процесса, если запись за время старта устарела).
	startDone chan struct{}
	// epoch растёт при каждом Disable: запуск, начатый до выключения, устаревает, даже если
	// плагин тут же включили снова (иначе его подключил бы новый Enable, а остановил Disable).
	epoch uint64
}

// startReq — один запуск записи: его канал завершения и эпоха включения на момент начала.
type startReq struct {
	e     *entry
	done  chan struct{}
	epoch uint64
}

type testNet struct {
	AllowLoopback bool
	RootPEM       string
}

type Manager struct {
	dir       string
	store     *store.Store
	host      Host
	onUI      func(UIEvent)
	timeout   time.Duration
	queueSize int

	hostCommand  func(string) *exec.Cmd
	memoryLimit  int64
	pingInterval time.Duration
	backoff      time.Duration
	guiTimeout   time.Duration // таймаут renderTab/tabAction для GUI
	testNet      *testNet      // только тесты
	testPurgeErr error         // только тесты: сбой очистки данных плагина
	hostLim      *hostLimiter  // частота действий плагинов; переживает перезапуск процесса

	// installMu сериализует Install/Delete и не пускает Reload/ReloadAll в середину замены папки.
	// Порядок захвата: installMu, затем mu.
	installMu sync.Mutex

	mu      sync.Mutex
	plugins map[string]*entry
	closed  bool

	// secrets — значения secret-настроек каждого плагина (текущие и прежние), которые вырезаются из
	// журнала и текстов ошибок плагина на стороне родителя. Своя блокировка: читается без m.mu.
	secMu   sync.RWMutex
	secrets map[string][]string

	// Незавершённые запуски и живые процессы по папке плагина (под mu). Нужны, чтобы при смене
	// автора дождаться ВСЕХ процессов прежнего кода, включая устаревшие после Reload/Install
	// и ещё не подключённые к записи, прежде чем удалять его данные.
	starts map[string]map[chan struct{}]struct{}
	live   map[string]map[*proc]struct{}
}

const (
	kvEnabled  = "sys:enabled"
	kvSettings = "sys:settings"
)

func NewManager(o Options) (*Manager, error) {
	if o.Dir == "" || o.Store == nil {
		return nil, errors.New("plugins: нужны Dir и Store")
	}
	m := &Manager{
		dir: o.Dir, store: o.Store, host: o.Host, onUI: o.OnUIEvent,
		timeout: o.HandlerTimeout, queueSize: o.QueueSize,
		hostCommand: o.HostCommand, memoryLimit: o.MemoryLimit,
		pingInterval: o.PingInterval, backoff: o.RestartBackoff,
		plugins: map[string]*entry{},
	}
	if m.timeout <= 0 {
		m.timeout = 5 * time.Second
	}
	if m.queueSize <= 0 {
		m.queueSize = 256
	}
	if m.memoryLimit <= 0 {
		m.memoryLimit = 256 << 20
	}
	if m.pingInterval <= 0 {
		m.pingInterval = 5 * time.Second
	}
	if m.backoff <= 0 {
		m.backoff = time.Second
	}
	m.guiTimeout = 3 * time.Second
	m.hostLim = newHostLimiter()
	return m, nil
}

// logPlugin — единая точка записи в журнал от имени плагина: секреты вырезаются, длина ограничивается
// (огромные записи не дали бы панели загрузить журнал).
func (m *Manager) logPlugin(id, level, msg string) {
	_ = m.store.AppendLog("", level, store.PluginSourcePrefix+id, clipText(m.redactFor(id, msg)))
}

// clipText обрезает текст от плагина до maxLogMsg байт. Вызывать после вырезания секретов.
func clipText(s string) string {
	if len(s) <= maxLogMsg {
		return s
	}
	return strings.ToValidUTF8(s[:maxLogMsg], "") + "…"
}

const (
	// minSecretLen — значения secret короче не маскируются (иначе «***» заменил бы обычные слова).
	minSecretLen = 4
	// maxRememberedSecrets — сколько значений secret (с учётом прежних после смены) помнить на плагин.
	maxRememberedSecrets = 32
)

// secretValues возвращает значения secret-полей manifest из настроек.
func secretValues(man Manifest, settings map[string]any) []string {
	var out []string
	for _, f := range man.Settings {
		if f.Type != "secret" {
			continue
		}
		if s, ok := settings[f.Key].(string); ok && len(s) >= minSecretLen {
			out = append(out, s)
			if t := strings.TrimSpace(s); t != s && len(t) >= minSecretLen { // пробелы по краям плагин обычно отрезает
				out = append(out, t)
			}
		}
	}
	return out
}

// rememberSecrets добавляет значения secret-настроек плагина к маскируемым. Прежние значения
// сохраняются: плагин их уже знает и мог бы вывести после смены настройки.
func (m *Manager) rememberSecrets(man Manifest, settings map[string]any) {
	add := secretValues(man, settings)
	if len(add) == 0 {
		return
	}
	m.secMu.Lock()
	defer m.secMu.Unlock()
	if m.secrets == nil {
		m.secrets = map[string][]string{}
	}
	cur := m.secrets[man.ID]
	for _, s := range add {
		// текущее значение переносится в конец: при обрезке до лимита выпадают самые старые
		kept := cur[:0:0]
		for _, c := range cur {
			if c != s {
				kept = append(kept, c)
			}
		}
		cur = append(kept, s)
	}
	if len(cur) > maxRememberedSecrets {
		cur = append([]string(nil), cur[len(cur)-maxRememberedSecrets:]...)
	}
	m.secrets[man.ID] = cur
}

func (m *Manager) forgetSecrets(id string) {
	m.secMu.Lock()
	delete(m.secrets, id)
	m.secMu.Unlock()
}

// redactFor заменяет известные значения secret-настроек плагина id на «***».
func (m *Manager) redactFor(id, s string) string {
	m.secMu.RLock()
	secs := m.secrets[id]
	m.secMu.RUnlock()
	return redactSecrets(s, secs)
}

// jsonEscaped — строка в том виде, в каком она стоит внутри JSON (без кавычек, без экранирования HTML,
// как у JSON.stringify).
func jsonEscaped(s string) string {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if enc.Encode(s) != nil {
		return s
	}
	out := strings.TrimSuffix(b.String(), "\n")
	if len(out) >= 2 {
		out = out[1 : len(out)-1]
	}
	return out
}

// redactSecrets заменяет значения на «***», начиная с самых длинных: значение, которое является
// частью другого, не должно оставить в тексте хвост более длинного секрета.
func redactSecrets(s string, secs []string) string {
	if len(secs) == 0 || s == "" {
		return s
	}
	// плагин может вывести значение внутри JSON.stringify: маскируем и экранированную форму
	sorted := make([]string, 0, 2*len(secs))
	for _, sec := range secs {
		sorted = append(sorted, sec)
		if esc := jsonEscaped(sec); esc != sec {
			sorted = append(sorted, esc)
		}
	}
	sort.SliceStable(sorted, func(i, j int) bool { return len(sorted[i]) > len(sorted[j]) })
	for _, sec := range sorted {
		if sec != "" {
			s = strings.ReplaceAll(s, sec, "***")
		}
	}
	return s
}

func (m *Manager) emitUI(e UIEvent) {
	if m.onUI != nil {
		defer func() { _ = recover() }()
		m.onUI(e)
	}
}

// fingerprint — отпечаток утверждённых пользователем прав плагина.
func fingerprint(man Manifest) string {
	perms := append([]string(nil), man.Permissions...)
	hosts := append([]string(nil), man.NetHosts...)
	sort.Strings(perms)
	sort.Strings(hosts)
	h := sha256.New()
	fmt.Fprintf(h, "v1\nid=%s\nauthor=%s\nperms=%s\nhosts=%s\n", man.ID, man.Author, strings.Join(perms, ","), strings.Join(hosts, ","))
	return "fp1:" + hex.EncodeToString(h.Sum(nil))
}

// approved: включён ли плагин с текущими правами; reapprove — был включён, но права/автор изменились.
func (m *Manager) approved(man Manifest) (enabled, reapprove bool) {
	v, ok, _ := m.store.KVGet(kvEnabled, man.ID)
	if !ok {
		return false, false
	}
	if v == fingerprint(man) {
		return true, false
	}
	return false, true
}

var errClosed = errors.New("менеджер плагинов закрыт")

// Scan перечитывает каталог плагинов, запускает включённые, ещё не запущенные.
// Запущенные плагины не перезапускаются (используйте Reload).
// Старт и остановка процессов выполняются вне m.mu.
func (m *Manager) Scan() []PluginInfo {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil
	}
	found := map[string]bool{}
	var toStart []*startReq
	var toStop []*proc
	if dirEntries, err := os.ReadDir(m.dir); err == nil {
		for _, de := range dirEntries {
			if !de.IsDir() && de.Type()&os.ModeSymlink == 0 {
				continue
			}
			folder := de.Name()
			found[folder] = true
			if e := m.plugins[folder]; e != nil && (e.p != nil || e.starting || e.stopped) {
				continue
			}
			e := m.loadEntryLocked(folder)
			if r := m.beginStartLocked(e); r != nil {
				toStart = append(toStart, r)
			}
		}
	}
	for id, e := range m.plugins {
		if !found[id] {
			if e.p != nil {
				toStop = append(toStop, e.p)
			}
			delete(m.plugins, id)
		}
	}
	m.mu.Unlock()
	for _, p := range toStop {
		p.stop()
	}
	var wg sync.WaitGroup
	for _, r := range toStart {
		wg.Add(1)
		go func(r *startReq) { defer wg.Done(); _ = m.finishStart(r) }(r)
	}
	wg.Wait()
	return m.List()
}

// loadEntryLocked читает manifest папки и создаёт запись (без запуска).
func (m *Manager) loadEntryLocked(folder string) *entry {
	e := &entry{folder: folder}
	m.plugins[folder] = e
	man, err := loadManifest(m.dir, folder)
	if err != nil {
		e.loadErr = err.Error()
		return e
	}
	e.man = man
	e.enabled, e.reapprove = m.approved(man)
	if e.reapprove {
		e.loadErr = reapprovalText
		if v, _, _ := m.store.KVGet(kvEnabled, man.ID); v == pendingUpdate {
			e.loadErr = updateText
		}
	}
	return e
}

// beginStartLocked помечает запись как «запускается»; не nil — вызывающий обязан вызвать finishStart.
func (m *Manager) beginStartLocked(e *entry) *startReq {
	if m.closed || !e.enabled || e.p != nil || e.starting || e.man.ID == "" {
		return nil
	}
	r := m.markStartingLocked(e)
	e.stopped = false
	e.loadErr = ""
	return r
}

// markStartingLocked помечает запись как запускающуюся и регистрирует запуск. Под m.mu.
// Каждый такой вызов обязан завершиться endStart (через finishStart или отменой).
func (m *Manager) markStartingLocked(e *entry) *startReq {
	e.starting = true
	ch := make(chan struct{})
	e.startDone = ch
	if m.starts == nil {
		m.starts = map[string]map[chan struct{}]struct{}{}
	}
	if m.starts[e.folder] == nil {
		m.starts[e.folder] = map[chan struct{}]struct{}{}
	}
	m.starts[e.folder][ch] = struct{}{}
	return &startReq{e: e, done: ch, epoch: e.epoch}
}

// clearStartingLocked снимает флаг «запускается», если он ещё относится к запуску r
// (после Disable флаг мог перейти к новому запуску). Под m.mu.
func clearStartingLocked(r *startReq) {
	if r.e.startDone == r.done {
		r.e.starting = false
		r.e.startDone = nil
	}
}

// endStart снимает регистрацию запуска e (ch — его канал) и будит ожидающих.
func (m *Manager) endStart(folder string, ch chan struct{}) {
	if ch == nil {
		return
	}
	m.mu.Lock()
	delete(m.starts[folder], ch)
	m.mu.Unlock()
	close(ch)
}

// trackProc регистрирует живой процесс; регистрация снимается, когда родитель перестал
// обрабатывать его запросы (rpcDone).
func (m *Manager) trackProc(folder string, p *proc) {
	m.mu.Lock()
	if m.live == nil {
		m.live = map[string]map[*proc]struct{}{}
	}
	if m.live[folder] == nil {
		m.live[folder] = map[*proc]struct{}{}
	}
	m.live[folder][p] = struct{}{}
	m.mu.Unlock()
	go func() {
		<-p.rpcDone
		m.mu.Lock()
		delete(m.live[folder], p)
		m.mu.Unlock()
	}()
}

// quiesce дожидается, пока завершатся все запуски и затихнут все процессы плагина folder.
// Вызывать, когда запись уже заменена заглушкой (beginReplace): новых запусков не будет.
func (m *Manager) quiesce(folder string, timeout time.Duration) error {
	m.mu.Lock()
	starts, ps := m.activityLocked(folder)
	m.mu.Unlock()
	return waitActivity(starts, ps, timeout)
}

// activityLocked — снимок незавершённых запусков и живых процессов папки (folder == "" — всех). Под m.mu.
func (m *Manager) activityLocked(folder string) (starts []chan struct{}, ps []*proc) {
	for f, set := range m.starts {
		if folder == "" || f == folder {
			for ch := range set {
				starts = append(starts, ch)
			}
		}
	}
	for f, set := range m.live {
		if folder == "" || f == folder {
			for p := range set {
				ps = append(ps, p)
			}
		}
	}
	return starts, ps
}

// waitActivity ждёт завершения запусков из снимка (устаревший запуск сам останавливает свой
// процесс до endStart), затем останавливает процессы из снимка и ждёт, пока они затихнут.
func waitActivity(starts []chan struct{}, ps []*proc, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for _, ch := range starts {
		select {
		case <-ch:
			continue // уже завершённый запуск важнее истёкшего срока
		default:
		}
		select {
		case <-ch:
		case <-time.After(time.Until(deadline)):
			return errors.New("прежний процесс плагина не завершил запуск")
		}
	}
	var wg sync.WaitGroup
	var failed atomic.Bool
	for _, p := range ps {
		wg.Add(1)
		go func(p *proc) {
			defer wg.Done()
			p.stop()
			if !p.waitQuiet(time.Until(deadline)) {
				failed.Store(true)
			}
		}(p)
	}
	wg.Wait()
	if failed.Load() {
		return errors.New("прежний процесс плагина не остановился")
	}
	return nil
}

// finishStart запускает процесс БЕЗ m.mu и затем под локом подключает его, если запись
// не была заменена, выключена или менеджер не закрыт за время старта.
func (m *Manager) finishStart(r *startReq) error {
	e := r.e
	defer m.endStart(e.folder, r.done)
	p, err := startProc(m, e.man, e.folder)
	m.mu.Lock()
	clearStartingLocked(r)
	stale := m.closed || !e.enabled || m.plugins[e.folder] != e || e.epoch != r.epoch || e.p != nil
	if err == nil && !stale {
		e.p = p
		m.mu.Unlock()
		go m.watch(e, p)
		return nil
	}
	if err != nil {
		err = errors.New(clipText(m.redactFor(e.man.ID, err.Error())))
	}
	if err != nil && !stale {
		e.loadErr = err.Error()
	}
	m.mu.Unlock()
	if err == nil {
		// устаревший процесс должен затихнуть до endStart: его ждёт Install при смене автора
		p.stop()
		p.waitQuiet(10 * time.Second)
		return nil
	}
	m.logPlugin(e.man.ID, "error", "не удалось запустить: "+err.Error())
	return err
}

// watch ждёт завершения процесса и решает, перезапускать ли плагин.
func (m *Manager) watch(e *entry, p *proc) {
	<-p.done
	m.mu.Lock()
	if e.p != p { // остановлен/заменён намеренно
		m.mu.Unlock()
		return
	}
	e.p = nil
	if m.closed || !e.enabled || m.plugins[e.folder] != e {
		m.mu.Unlock()
		return
	}
	reason := m.redactFor(e.man.ID, "процесс плагина завершился: "+p.reason())
	e.loadErr = reason
	now := time.Now()
	recent := e.crashes[:0]
	for _, t := range e.crashes {
		if now.Sub(t) < restartWindow {
			recent = append(recent, t)
		}
	}
	e.crashes = append(recent, now)
	if len(e.crashes) > maxRestarts {
		e.stopped = true
		e.loadErr = reason + "; автоперезапуск остановлен, нужен Reload"
		m.mu.Unlock()
		m.logPlugin(e.man.ID, "error", e.loadErr)
		return
	}
	delay := m.backoff << (len(e.crashes) - 1)
	r := m.markStartingLocked(e)
	m.mu.Unlock()
	m.logPlugin(e.man.ID, "error", reason+fmt.Sprintf("; перезапуск через %v", delay))
	time.AfterFunc(delay, func() {
		m.mu.Lock()
		if m.closed || !e.enabled || m.plugins[e.folder] != e || e.p != nil || e.epoch != r.epoch {
			clearStartingLocked(r)
			m.mu.Unlock()
			m.endStart(e.folder, r.done)
			return
		}
		m.mu.Unlock()
		_ = m.finishStart(r) // starting уже true
	})
}

func (m *Manager) infoLocked() []PluginInfo {
	out := make([]PluginInfo, 0, len(m.plugins))
	for folder, e := range m.plugins {
		pi := PluginInfo{ID: folder, Name: folder, Enabled: e.enabled, Running: e.p != nil, Error: e.loadErr, NeedsReapproval: e.reapprove}
		if e.man.ID != "" {
			pi.ID, pi.Name, pi.Version, pi.Author, pi.Description = e.man.ID, e.man.Name, e.man.Version, e.man.Author, e.man.Description
			pi.Permissions, pi.NetHosts, pi.Settings = e.man.Permissions, e.man.NetHosts, e.man.Settings
		}
		if pi.Permissions == nil {
			pi.Permissions = []string{}
		}
		out = append(out, pi)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// List возвращает текущее состояние без пересканирования.
func (m *Manager) List() []PluginInfo {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.infoLocked()
}

func (m *Manager) get(id string) (*entry, error) {
	e := m.plugins[id]
	if e == nil {
		return nil, fmt.Errorf("плагин %q не найден", id)
	}
	if e.man.ID == "" {
		return nil, fmt.Errorf("плагин %q: %s", id, e.loadErr)
	}
	return e, nil
}

// Enable включает плагин и сохраняет отпечаток утверждённых прав.
func (m *Manager) Enable(id string) error {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return errClosed
	}
	e, err := m.get(id)
	if err != nil {
		m.mu.Unlock()
		return err
	}
	if err := m.store.KVSet(kvEnabled, id, fingerprint(e.man)); err != nil {
		m.mu.Unlock()
		return err
	}
	e.enabled = true
	e.reapprove = false
	e.stopped = false
	e.crashes = nil // ручное включение сбрасывает счётчик падений
	if e.loadErr == reapprovalText || e.loadErr == updateText {
		e.loadErr = ""
	}
	r := m.beginStartLocked(e)
	m.mu.Unlock()
	if r == nil {
		return nil
	}
	return m.finishStart(r)
}

// Disable выключает плагин и возвращается, только когда все его процессы, включая ещё
// запускающиеся, остановлены и родитель закончил обработку их запросов.
func (m *Manager) Disable(id string) error {
	m.mu.Lock()
	e, err := m.get(id)
	if err != nil {
		m.mu.Unlock()
		return err
	}
	if err := m.store.KVDelete(kvEnabled, id); err != nil {
		m.mu.Unlock()
		return err
	}
	e.enabled = false
	e.reapprove = false
	e.stopped = false
	e.loadErr = ""
	e.p = nil
	// Начатый запуск устаревает: следующий Enable начнёт свой, а не подхватит этот.
	e.epoch++
	e.starting = false
	e.startDone = nil
	// Снимок под тем же локом: запуски и процессы, начатые после выключения (новый Enable), не трогаем.
	starts, ps := m.activityLocked(e.folder)
	m.mu.Unlock()
	if err := waitActivity(starts, ps, m.timeout+30*time.Second); err != nil {
		return fmt.Errorf("плагин выключен, но его процесс ещё не остановлен: %w", err)
	}
	return nil
}

// Reload перечитывает manifest и код плагина и перезапускает его (если включён).
func (m *Manager) Reload(id string) error {
	m.installMu.Lock()
	defer m.installMu.Unlock()
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return errClosed
	}
	old := m.plugins[id]
	if old == nil {
		m.mu.Unlock()
		return fmt.Errorf("плагин %q не найден", id)
	}
	p := old.p
	old.p = nil
	ne := m.loadEntryLocked(old.folder) // заменяет запись; старый старт (если был) станет stale
	r := m.beginStartLocked(ne)
	loadErr := ne.loadErr // читаем под локом: поле пишут Disable/finishStart/watch
	m.mu.Unlock()
	if p != nil {
		p.stop()
	}
	if loadErr != "" {
		return errors.New(loadErr)
	}
	if r != nil {
		return m.finishStart(r)
	}
	return nil
}

func (m *Manager) ReloadAll() []PluginInfo {
	m.installMu.Lock()
	defer m.installMu.Unlock()
	m.mu.Lock()
	var ps []*proc
	for _, e := range m.plugins {
		if e.p != nil {
			ps = append(ps, e.p)
			e.p = nil
		}
	}
	m.plugins = map[string]*entry{}
	m.mu.Unlock()
	stopAll(ps)
	return m.Scan()
}

func stopAll(ps []*proc) {
	var wg sync.WaitGroup
	for _, p := range ps {
		wg.Add(1)
		go func(p *proc) { defer wg.Done(); p.stop() }(p)
	}
	wg.Wait()
}

// Dispatch асинхронно рассылает событие подписанным включённым плагинам (не блокируется).
func (m *Manager) Dispatch(ev Event) { m.dispatch(ev, "") }

// dispatch — Dispatch всем, кроме плагина except.
func (m *Manager) dispatch(ev Event, except string) {
	if !EventTypes[ev.Type] {
		return
	}
	data, err := json.Marshal(ev.Data)
	if err != nil {
		data = []byte("null")
	}
	payload, err := json.Marshal(struct {
		Type        string          `json:"type"`
		AccountID   string          `json:"accountId"`
		AccountName string          `json:"accountName"`
		Username    string          `json:"username"`
		Data        json.RawMessage `json:"data"`
	}{ev.Type, ev.AccountID, ev.AccountName, ev.Username, data})
	if err != nil {
		return
	}
	m.mu.Lock()
	var ps []*proc
	for _, e := range m.plugins {
		if e.p != nil && e.p.man.ID != except {
			ps = append(ps, e.p)
		}
	}
	m.mu.Unlock()
	for _, p := range ps {
		p.sendEvent(ev.Type, string(payload))
	}
}

// Close останавливает все процессы плагинов (shutdown, затем kill через 2 с), включая
// запускающиеся, и ждёт, пока родитель закончит обработку их запросов.
func (m *Manager) Close() {
	m.mu.Lock()
	m.closed = true
	for _, e := range m.plugins {
		e.p = nil
	}
	starts, ps := m.activityLocked("")
	m.mu.Unlock()
	if err := waitActivity(starts, ps, m.timeout+10*time.Second); err != nil {
		m.logPlugin("", "error", "закрытие менеджера плагинов: "+err.Error())
	}
}

func (m *Manager) procOf(id string) (*proc, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e := m.plugins[id]
	if e == nil || e.p == nil {
		return nil, fmt.Errorf("плагин %q не запущен", id)
	}
	return e.p, nil
}

// Tabs возвращает вкладки всех запущенных плагинов с правом ui.
func (m *Manager) Tabs() []TabInfo {
	m.mu.Lock()
	var ps []*proc
	for _, e := range m.plugins {
		if e.p != nil {
			ps = append(ps, e.p)
		}
	}
	m.mu.Unlock()
	out := []TabInfo{}
	for _, p := range ps {
		out = append(out, p.tabList()...)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].PluginID != out[j].PluginID {
			return out[i].PluginID < out[j].PluginID
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// RenderTab вызывает render вкладки и возвращает проверенное и очищенное дерево компонентов (JSON).
func (m *Manager) RenderTab(pluginID, tabID string) (json.RawMessage, error) {
	p, err := m.procOf(pluginID)
	if err != nil {
		return nil, err
	}
	if !uiIDRe.MatchString(tabID) || !p.hasTab(tabID) {
		return nil, fmt.Errorf("вкладка %q не найдена", tabID)
	}
	raw, err := p.request("renderTab", map[string]string{"tabId": tabID}, m.guiTimeout)
	if err != nil {
		return nil, guiErr(err)
	}
	if len(raw) > maxUITree {
		return nil, errors.New("render: дерево слишком большое")
	}
	return sanitizeUI(raw)
}

// TabAction передаёт действие пользователя (нажатие кнопки и т.п.) в fpm.ui.onAction плагина.
func (m *Manager) TabAction(pluginID, tabID, actionID string, values map[string]any) error {
	if !uiIDRe.MatchString(tabID) || !uiIDRe.MatchString(actionID) {
		return errors.New("некорректный идентификатор вкладки или действия")
	}
	arg := struct {
		TabID    string         `json:"tabId"`
		ActionID string         `json:"actionId"`
		Values   map[string]any `json:"values"`
	}{tabID, actionID, nonNil(values)}
	b, err := json.Marshal(arg)
	if err != nil {
		return err
	}
	if len(b) > maxActionBytes {
		return errors.New("значения действия слишком большие")
	}
	p, err := m.procOf(pluginID)
	if err != nil {
		return err
	}
	if !p.hasTab(tabID) {
		return fmt.Errorf("вкладка %q не найдена", tabID)
	}
	// Действие, однажды поставленное в очередь ребёнка, будет выполнено, даже если
	// GUI перестанет ждать. Поэтому ждём дольше худшего случая (текущий обработчик +
	// само действие), а при таймауте честно сообщаем, что действие принято, —
	// иначе пользователь нажмёт кнопку повторно и действие выполнится дважды.
	_, err = p.request("tabAction", arg, 2*m.timeout+2*time.Second)
	if errors.Is(err, errReqTimeout) {
		return errors.New("действие передано плагину, но он ещё не ответил — не повторяйте его")
	}
	return guiErr(err)
}

var errBusy = errors.New("плагин занят, попробуйте позже")

func guiErr(err error) error {
	if errors.Is(err, errReqTimeout) || errors.Is(err, errQueueFull) {
		return errBusy
	}
	return err
}

func nonNil(m map[string]any) map[string]any {
	if m == nil {
		return map[string]any{}
	}
	return m
}

// ---- настройки ----

func (m *Manager) loadSaved(id string) map[string]any {
	saved := map[string]any{}
	if raw, ok, _ := m.store.KVGet(kvSettings, id); ok {
		_ = json.Unmarshal([]byte(raw), &saved)
	}
	return saved
}

// effectiveSettings — значения по умолчанию, поверх них сохранённые (проверенные по схеме).
func (m *Manager) effectiveSettings(man Manifest) (map[string]any, error) {
	saved := m.loadSaved(man.ID)
	out := map[string]any{}
	for _, f := range man.Settings {
		if f.Default != nil {
			if v, err := coerceSetting(f, f.Default); err == nil {
				out[f.Key] = v
			}
		}
		if sv, ok := saved[f.Key]; ok {
			if v, err := coerceSetting(f, sv); err == nil {
				out[f.Key] = v
			}
		}
	}
	return out, nil
}

// SettingView — поле настроек для GUI; значение secret наружу не отдаётся.
type SettingView struct {
	SettingField
	Value    any  `json:"value"`
	HasValue bool `json:"has_value"`
}

func (m *Manager) Settings(id string) ([]SettingView, error) {
	m.mu.Lock()
	e, err := m.get(id)
	m.mu.Unlock()
	if err != nil {
		return nil, err
	}
	vals, _ := m.effectiveSettings(e.man)
	out := make([]SettingView, 0, len(e.man.Settings))
	for _, f := range e.man.Settings {
		v, has := vals[f.Key]
		sv := SettingView{SettingField: f, HasValue: has}
		if f.Type == "secret" {
			sv.Default = nil
		} else {
			sv.Value = v
		}
		out = append(out, sv)
	}
	return out, nil
}

// SetSettings сохраняет значения (неизвестные ключи отклоняются; пустой secret = не менять)
// и уведомляет запущенный плагин через fpm.onSettingsChanged.
func (m *Manager) SetSettings(id string, values map[string]any) error {
	// Поиск записи, чтение, слияние и запись — под одним m.mu: иначе запись настроек старой версии
	// могла бы пройти после очистки данных при смене автора (Install). Пока идёт установка, запись —
	// заглушка, и get вернёт ошибку.
	m.mu.Lock()
	e, err := m.get(id)
	if err != nil {
		m.mu.Unlock()
		return err
	}
	fields := map[string]SettingField{}
	for _, f := range e.man.Settings {
		fields[f.Key] = f
	}
	saved := m.loadSaved(id)
	for k, v := range values {
		f, ok := fields[k]
		if !ok {
			m.mu.Unlock()
			return fmt.Errorf("неизвестная настройка %q", k)
		}
		if f.Type == "secret" {
			if s, _ := v.(string); s == "" {
				continue
			}
		}
		cv, err := coerceSetting(f, v)
		if err != nil {
			m.mu.Unlock()
			return fmt.Errorf("настройка %q: %w", k, err)
		}
		saved[k] = cv
	}
	b, err := json.Marshal(saved)
	if err == nil {
		err = m.store.KVSet(kvSettings, id, string(b))
	}
	m.mu.Unlock()
	if err != nil {
		return err
	}
	if eff, err := m.effectiveSettings(e.man); err == nil {
		m.rememberSecrets(e.man, eff)
	}
	m.mu.Lock()
	p := e.p
	m.mu.Unlock()
	if p != nil {
		eff, _ := m.effectiveSettings(e.man)
		p.sendSettings(eff)
	}
	return nil
}
