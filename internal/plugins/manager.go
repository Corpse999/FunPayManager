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
	Type      string
	AccountID string
	Data      any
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

	// installMu сериализует Install/Delete и не пускает Reload/ReloadAll в середину замены папки.
	// Порядок захвата: installMu, затем mu.
	installMu sync.Mutex

	mu      sync.Mutex
	plugins map[string]*entry
	closed  bool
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
	return m, nil
}

func (m *Manager) logPlugin(id, level, msg string) {
	_ = m.store.AppendLog("", level, store.PluginSourcePrefix+id, msg)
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
	var toStart []*entry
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
			if m.beginStartLocked(e) {
				toStart = append(toStart, e)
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
	for _, e := range toStart {
		wg.Add(1)
		go func(e *entry) { defer wg.Done(); _ = m.finishStart(e) }(e)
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
	}
	return e
}

// beginStartLocked помечает запись как «запускается»; true — вызывающий обязан вызвать finishStart.
func (m *Manager) beginStartLocked(e *entry) bool {
	if m.closed || !e.enabled || e.p != nil || e.starting || e.man.ID == "" {
		return false
	}
	e.starting = true
	e.stopped = false
	e.loadErr = ""
	return true
}

// finishStart запускает процесс БЕЗ m.mu и затем под локом подключает его, если запись
// не была заменена, выключена или менеджер не закрыт за время старта.
func (m *Manager) finishStart(e *entry) error {
	p, err := startProc(m, e.man, e.folder)
	m.mu.Lock()
	e.starting = false
	stale := m.closed || !e.enabled || m.plugins[e.folder] != e
	if err == nil && !stale {
		e.p = p
		m.mu.Unlock()
		go m.watch(e, p)
		return nil
	}
	if err != nil && !stale {
		e.loadErr = err.Error()
	}
	m.mu.Unlock()
	if err == nil {
		p.stop()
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
	reason := "процесс плагина завершился: " + p.reason()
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
	e.starting = true
	m.mu.Unlock()
	m.logPlugin(e.man.ID, "error", reason+fmt.Sprintf("; перезапуск через %v", delay))
	time.AfterFunc(delay, func() {
		m.mu.Lock()
		if m.closed || !e.enabled || m.plugins[e.folder] != e || e.p != nil {
			e.starting = false
			m.mu.Unlock()
			return
		}
		m.mu.Unlock()
		_ = m.finishStart(e) // starting уже true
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
	if e.loadErr == reapprovalText {
		e.loadErr = ""
	}
	start := m.beginStartLocked(e)
	m.mu.Unlock()
	if !start {
		return nil
	}
	return m.finishStart(e)
}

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
	p := e.p
	e.p = nil
	m.mu.Unlock()
	if p != nil {
		p.stop()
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
	start := m.beginStartLocked(ne)
	loadErr := ne.loadErr // читаем под локом: поле пишут Disable/finishStart/watch
	m.mu.Unlock()
	if p != nil {
		p.stop()
	}
	if loadErr != "" {
		return errors.New(loadErr)
	}
	if start {
		return m.finishStart(ne)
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
func (m *Manager) Dispatch(ev Event) {
	if !EventTypes[ev.Type] {
		return
	}
	data, err := json.Marshal(ev.Data)
	if err != nil {
		data = []byte("null")
	}
	payload, err := json.Marshal(struct {
		Type      string          `json:"type"`
		AccountID string          `json:"accountId"`
		Data      json.RawMessage `json:"data"`
	}{ev.Type, ev.AccountID, data})
	if err != nil {
		return
	}
	m.mu.Lock()
	var ps []*proc
	for _, e := range m.plugins {
		if e.p != nil {
			ps = append(ps, e.p)
		}
	}
	m.mu.Unlock()
	for _, p := range ps {
		p.sendEvent(ev.Type, string(payload))
	}
}

// Close останавливает все процессы плагинов (shutdown, затем kill через 2 с).
func (m *Manager) Close() {
	m.mu.Lock()
	m.closed = true
	var ps []*proc
	for _, e := range m.plugins {
		if e.p != nil {
			ps = append(ps, e.p)
			e.p = nil
		}
	}
	m.mu.Unlock()
	stopAll(ps)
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
	m.mu.Lock()
	e, err := m.get(id)
	m.mu.Unlock()
	if err != nil {
		return err
	}
	saved := m.loadSaved(id)
	fields := map[string]SettingField{}
	for _, f := range e.man.Settings {
		fields[f.Key] = f
	}
	for k, v := range values {
		f, ok := fields[k]
		if !ok {
			return fmt.Errorf("неизвестная настройка %q", k)
		}
		if f.Type == "secret" {
			if s, _ := v.(string); s == "" {
				continue
			}
		}
		cv, err := coerceSetting(f, v)
		if err != nil {
			return fmt.Errorf("настройка %q: %w", k, err)
		}
		saved[k] = cv
	}
	b, err := json.Marshal(saved)
	if err != nil {
		return err
	}
	if err := m.store.KVSet(kvSettings, id, string(b)); err != nil {
		return err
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
