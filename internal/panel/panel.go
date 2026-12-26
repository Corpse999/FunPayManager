package panel

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"funpay-manager/internal/accounts"
	"funpay-manager/internal/core"
	"funpay-manager/internal/nodeapi"
	"funpay-manager/internal/store"
	"funpay-manager/internal/vault"
)

const (
	maxTemplateText = core.MaxMessageRunes
	maxTemplateName = 100
	// maxPasswordFails — сколько раз подряд можно ошибиться со старым паролем при смене,
	// после этого хранилище блокируется (как в core).
	maxPasswordFails = 5
)

// Config — параметры панели.
type Config struct {
	// Dir — каталог данных (vault.dat, data.db).
	Dir string
	// Emit — отправка события на фронтенд ("fp:event", "fp:account_status", "plugin:ui", "server:status", "session:locked").
	Emit func(name string, data any)

	// Необязательные настройки (в тестах уменьшаются).
	ReconnectMin time.Duration // по умолчанию 2 с
	ReconnectMax time.Duration // по умолчанию 30 с
	CallTimeout  time.Duration // по умолчанию 75 с
	IdleTimeout  time.Duration // тишина в потоке событий до разрыва; по умолчанию 3 интервала heartbeat
	IdleCheck    time.Duration // как часто проверять срок автоблокировки; по умолчанию 1 с
	OrderWait    time.Duration // сколько рост счётчика продаж ждёт сообщение об оплате; по умолчанию 10 с
	FailureWait  time.Duration // сбой короче этого срока не показывается; по умолчанию 30 с
	HoldWait     time.Duration // как часто отложенное оповещение проверяет, есть ли место в лимите; по умолчанию 6 с

	// Notify показывает оповещение Windows; не должна блокировать. nil — оповещений нет.
	Notify func(Notification)
	// WindowActive — активно ли окно панели: сообщение в открытом чате тогда видно и без оповещения.
	WindowActive func() bool

	clock func() instant // часы (в тестах подменяются)
}

// Panel — корневой объект приложения-панели.
type Panel struct {
	cfg  Config
	opMu sync.Mutex // сериализует Create/Unlock/Lock/Shutdown/ChangePassword

	mu   sync.RWMutex
	sess *session
}

type session struct {
	vault *vault.Vault
	accs  *accounts.Store // только для переноса локальных аккаунтов
	st    *store.Store    // только шаблоны ответов

	pwFails int // под Panel.opMu

	lkMu       sync.Mutex // автоблокировка и настройки
	settings   Settings
	lastActive instant
	locked     bool // закрыта экраном пароля: связь с серверами остаётся, вызовы отклоняются
	idleStop   chan struct{}
	idleDone   chan struct{}

	notify *notifier

	smu     sync.Mutex // записи серверов и коннекторы
	records []serverRecord
	conns   map[string]*connector

	mmu sync.Mutex // сериализует переносы аккаунтов

	rmu    sync.Mutex
	routes map[string]string              // accountID -> serverID (только аккаунты, которые заявил ровно один сервер)
	claims map[string]map[string]struct{} // accountID -> серверы, заявившие этот аккаунт
	owner  map[string]*connector          // serverID -> текущий коннектор (только он меняет маршруты)
}

// New создаёт панель. Ничего не открывает до Unlock/CreateVault.
func New(cfg Config) (*Panel, error) {
	if cfg.Dir == "" {
		return nil, errors.New("panel: не задан каталог данных")
	}
	if cfg.ReconnectMin <= 0 {
		cfg.ReconnectMin = 2 * time.Second
	}
	if cfg.ReconnectMax <= 0 {
		cfg.ReconnectMax = 30 * time.Second
	}
	if cfg.CallTimeout <= 0 {
		cfg.CallTimeout = 75 * time.Second
	}
	if cfg.IdleTimeout <= 0 {
		cfg.IdleTimeout = 3 * nodeapi.HeartbeatSeconds * time.Second
	}
	if cfg.IdleCheck <= 0 {
		cfg.IdleCheck = time.Second
	}
	if cfg.OrderWait <= 0 {
		cfg.OrderWait = 10 * time.Second
	}
	if cfg.FailureWait <= 0 {
		cfg.FailureWait = 30 * time.Second
	}
	if cfg.HoldWait <= 0 {
		cfg.HoldWait = notifyEvery
	}
	if cfg.clock == nil {
		cfg.clock = realClock
	}
	if err := os.MkdirAll(cfg.Dir, 0o700); err != nil {
		return nil, err
	}
	return &Panel{cfg: cfg}, nil
}

func (p *Panel) vaultPath() string { return filepath.Join(p.cfg.Dir, "vault.dat") }
func (p *Panel) dbPath() string    { return filepath.Join(p.cfg.Dir, "data.db") }

func (p *Panel) emit(name string, data any) {
	if p.cfg.Emit != nil {
		p.cfg.Emit(name, data)
	}
}

func (p *Panel) current() *session {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.sess
}

// need — сессия для вызова из интерфейса. На экране пароля её нет: через need проходит каждый такой вызов.
func (p *Panel) need() (*session, error) {
	s := p.current()
	if s == nil || p.checkIdle(s) {
		return nil, core.ErrLocked
	}
	return s, nil
}

// VaultExists — создано ли хранилище.
func (p *Panel) VaultExists() bool { return vault.Exists(p.vaultPath()) }

// IsUnlocked — открыта ли сессия и не закрыта ли она экраном пароля.
func (p *Panel) IsUnlocked() bool {
	s := p.current()
	return s != nil && !p.checkIdle(s)
}

// CreateVault создаёт хранилище с мастер-паролем и открывает сессию.
func (p *Panel) CreateVault(password string) error {
	p.opMu.Lock()
	defer p.opMu.Unlock()
	if p.current() != nil || p.VaultExists() {
		return core.ErrVaultExists
	}
	v, err := vault.Create(p.vaultPath(), password)
	if err != nil {
		return wrapErr(err)
	}
	return p.start(v)
}

// Unlock открывает хранилище и подключается к серверам, а на экране пароля — возвращает к открытой сессии.
func (p *Panel) Unlock(password string) error {
	p.opMu.Lock()
	defer p.opMu.Unlock()
	if s := p.current(); s != nil {
		if !p.checkIdle(s) {
			return errors.New("Хранилище уже разблокировано")
		}
		return p.unlockScreen(s, password)
	}
	if !p.VaultExists() {
		return core.ErrNoVault
	}
	v, err := vault.Open(p.vaultPath(), password)
	if err != nil {
		return wrapErr(err)
	}
	return p.start(v)
}

func (p *Panel) start(v *vault.Vault) error {
	var recs []serverRecord
	if err := v.Get(vaultServersKey, &recs); err != nil && !errors.Is(err, vault.ErrNotFound) {
		v.Lock()
		return wrapErr(err)
	}
	st, err := store.Open(p.dbPath())
	if err != nil {
		v.Lock()
		return wrapErr(err)
	}
	s := &session{vault: v, accs: accounts.New(v), st: st, records: recs,
		conns: map[string]*connector{}, routes: map[string]string{}, claims: map[string]map[string]struct{}{}, owner: map[string]*connector{},
		settings: loadSettings(v), lastActive: p.cfg.clock(), idleStop: make(chan struct{}), idleDone: make(chan struct{})}
	s.notify = newNotifier(p, s)
	s.smu.Lock()
	for _, r := range recs {
		s.conns[r.ID] = p.newConnector(s, r, nil)
	}
	s.smu.Unlock()
	p.mu.Lock()
	p.sess = s
	p.mu.Unlock()
	go p.watchIdle(s)
	return nil
}

// Lock останавливает коннекторы, закрывает БД и затирает ключ хранилища.
func (p *Panel) Lock() {
	p.opMu.Lock()
	defer p.opMu.Unlock()
	p.teardown()
}

// Shutdown — корректное закрытие при выходе из приложения.
func (p *Panel) Shutdown() { p.Lock() }

func (p *Panel) teardown() {
	p.mu.Lock()
	s := p.sess
	p.sess = nil
	p.mu.Unlock()
	if s == nil {
		return
	}
	close(s.idleStop)
	<-s.idleDone
	s.notify.stop()
	s.lkMu.Lock()
	s.locked = true // вызовы, успевшие взять эту сессию, больше ничего не сделают
	s.lkMu.Unlock()
	s.smu.Lock()
	conns := s.conns
	s.conns = map[string]*connector{}
	s.smu.Unlock()
	for _, c := range conns {
		c.cancel()
	}
	for _, c := range conns {
		c.wait()
	}
	_ = s.st.Close()
	s.vault.Lock()
}

// ChangePassword меняет мастер-пароль; 5 неверных попыток подряд блокируют хранилище.
func (p *Panel) ChangePassword(oldPassword, newPassword string) error {
	p.opMu.Lock()
	defer p.opMu.Unlock()
	s, err := p.need()
	if err != nil {
		return err
	}
	if oldPassword == newPassword {
		return errors.New("Новый пароль совпадает с текущим")
	}
	err = s.vault.ChangePassword(oldPassword, newPassword)
	if errors.Is(err, vault.ErrWrongPassword) {
		return p.passwordFailed(s, "Неверный текущий пароль")
	}
	if err != nil {
		return wrapErr(err)
	}
	s.pwFails = 0
	return nil
}

// ---- шаблоны ----

func checkTemplate(title, text string) (string, string, error) {
	title, text = strings.TrimSpace(title), strings.TrimSpace(text)
	if title == "" || utf8.RuneCountInString(title) > maxTemplateName {
		return "", "", errors.New("Название шаблона: от 1 до 100 символов")
	}
	if text == "" || utf8.RuneCountInString(text) > maxTemplateText {
		return "", "", errors.New("Текст шаблона: от 1 до 2000 символов")
	}
	return title, text, nil
}

func (p *Panel) ListTemplates() ([]core.TemplateDTO, error) {
	s, err := p.need()
	if err != nil {
		return nil, err
	}
	l, err := s.st.ListTemplates()
	if err != nil {
		return nil, wrapErr(err)
	}
	out := make([]core.TemplateDTO, 0, len(l))
	for _, t := range l {
		out = append(out, core.TemplateDTO{ID: t.ID, Title: t.Title, Text: t.Text})
	}
	return out, nil
}

func (p *Panel) AddTemplate(title, text string) (core.TemplateDTO, error) {
	s, err := p.need()
	if err != nil {
		return core.TemplateDTO{}, err
	}
	title, text, err = checkTemplate(title, text)
	if err != nil {
		return core.TemplateDTO{}, err
	}
	t, err := s.st.AddTemplate(title, text)
	if err != nil {
		return core.TemplateDTO{}, wrapErr(err)
	}
	return core.TemplateDTO{ID: t.ID, Title: t.Title, Text: t.Text}, nil
}

func (p *Panel) UpdateTemplate(id int64, title, text string) error {
	s, err := p.need()
	if err != nil {
		return err
	}
	title, text, err = checkTemplate(title, text)
	if err != nil {
		return err
	}
	return wrapErr(s.st.UpdateTemplate(id, title, text))
}

func (p *Panel) DeleteTemplate(id int64) error {
	s, err := p.need()
	if err != nil {
		return err
	}
	return wrapErr(s.st.DeleteTemplate(id))
}

// ---- серверы ----

func (s *session) info(r serverRecord) ServerInfo {
	if c := s.conns[r.ID]; c != nil {
		return c.info()
	}
	return ServerInfo{ID: r.ID, Name: r.Name, Address: r.Address, State: StateOffline}
}

func (s *session) saveRecords() error { return s.vault.Put(vaultServersKey, s.records) }

func (p *Panel) ListServers() ([]ServerInfo, error) {
	s, err := p.need()
	if err != nil {
		return nil, err
	}
	s.smu.Lock()
	defer s.smu.Unlock()
	out := make([]ServerInfo, 0, len(s.records))
	for _, r := range s.records {
		out = append(out, s.info(r))
	}
	return out, nil
}

func secretFor(info ServerInfo, r serverRecord) ServerSecret {
	return ServerSecret{Server: info, SecretKey: r.SecretKey, Env: envText(r.Address, r.SecretKey), Compose: composeText(),
		Image: NodeImage, ImageFromRegistry: imageFromRegistry(NodeImage),
		InstallCommand: installCommand(), InstallConfig: installConfig(r.Address, r.SecretKey)}
}

// AddServer создаёт ключи новой ноды и подключается к ней (когда она будет развёрнута).
func (p *Panel) AddServer(name, address string) (ServerSecret, error) {
	s, err := p.need()
	if err != nil {
		return ServerSecret{}, err
	}
	name, err = checkServerName(name)
	if err != nil {
		return ServerSecret{}, err
	}
	address, err = normalizeAddress(address)
	if err != nil {
		return ServerSecret{}, err
	}
	sk, pc, err := nodeapi.NewNode()
	if err != nil {
		return ServerSecret{}, wrapErr(err)
	}
	enc, err := sk.Encode()
	if err != nil {
		return ServerSecret{}, wrapErr(err)
	}
	rec := serverRecord{ID: sk.NodeID, Name: name, Address: address, Creds: pc, SecretKey: enc, CreatedAt: nowMs()}

	s.smu.Lock()
	defer s.smu.Unlock()
	if len(s.records) >= maxServers {
		return ServerSecret{}, errors.New("Слишком много серверов")
	}
	if p.current() != s {
		return ServerSecret{}, core.ErrLocked
	}
	old := s.records
	s.records = append(append([]serverRecord(nil), old...), rec)
	if err := s.saveRecords(); err != nil {
		s.records = old
		return ServerSecret{}, wrapErr(err)
	}
	c := p.newConnector(s, rec, nil)
	s.conns[rec.ID] = c
	return secretFor(c.info(), rec), nil
}

func (s *session) findLocked(id string) int {
	for i, r := range s.records {
		if r.ID == id {
			return i
		}
	}
	return -1
}

var errNoServer = errors.New("Сервер не найден")

// UpdateServer меняет имя и адрес сервера. Ключи не меняются.
func (p *Panel) UpdateServer(id, name, address string) (ServerInfo, error) {
	s, err := p.need()
	if err != nil {
		return ServerInfo{}, err
	}
	name, err = checkServerName(name)
	if err != nil {
		return ServerInfo{}, err
	}
	address, err = normalizeAddress(address)
	if err != nil {
		return ServerInfo{}, err
	}
	s.smu.Lock()
	if p.current() != s {
		s.smu.Unlock()
		return ServerInfo{}, core.ErrLocked
	}
	i := s.findLocked(id)
	if i < 0 {
		s.smu.Unlock()
		return ServerInfo{}, errNoServer
	}
	old := s.records
	recs := append([]serverRecord(nil), old...)
	addrChanged := recs[i].Address != address
	recs[i].Name, recs[i].Address = name, address
	s.records = recs
	if err := s.saveRecords(); err != nil {
		s.records = old
		s.smu.Unlock()
		return ServerInfo{}, wrapErr(err)
	}
	var stopped *connector
	if addrChanged {
		if stopped = s.conns[id]; stopped != nil {
			stopped.cancel()
		}
		s.conns[id] = p.newConnector(s, recs[i], stopped)
	} else if c := s.conns[id]; c != nil {
		c.rename(name)
	}
	info := s.info(recs[i])
	s.smu.Unlock()
	if stopped != nil {
		stopped.wait() // вне smu: горутина коннектора может ждать smu
	}
	return info, nil
}

// DeleteServer удаляет сервер из панели (сама нода и её данные не затрагиваются).
func (p *Panel) DeleteServer(id string) error {
	s, err := p.need()
	if err != nil {
		return err
	}
	s.smu.Lock()
	if p.current() != s {
		s.smu.Unlock()
		return core.ErrLocked
	}
	i := s.findLocked(id)
	if i < 0 {
		s.smu.Unlock()
		return errNoServer
	}
	old := s.records
	recs := append(append([]serverRecord(nil), old[:i]...), old[i+1:]...)
	s.records = recs
	if err := s.saveRecords(); err != nil {
		s.records = old
		s.smu.Unlock()
		return wrapErr(err)
	}
	c := s.conns[id]
	delete(s.conns, id)
	if c != nil {
		c.cancel()
	}
	s.smu.Unlock()
	if c != nil {
		c.wait()
	}
	if c != nil {
		s.dropRoutes(c)
		s.notify.forget(s.unclaimed(c.cachedAccounts()))
		s.notify.forgetServer(id)
	}
	return nil
}

// ServerSecret возвращает SECRET_KEY, .env и docker-compose.yml сервера повторно.
func (p *Panel) ServerSecret(id string) (ServerSecret, error) {
	s, err := p.need()
	if err != nil {
		return ServerSecret{}, err
	}
	s.smu.Lock()
	defer s.smu.Unlock()
	i := s.findLocked(id)
	if i < 0 {
		return ServerSecret{}, errNoServer
	}
	return secretFor(s.info(s.records[i]), s.records[i]), nil
}

// ---- вспомогательное ----

// wrapErr превращает ошибку в понятный русский текст без деталей реализации.
func wrapErr(err error, secrets ...string) error {
	if err == nil {
		return nil
	}
	return errors.New(humanError(err, secrets...))
}

var errPrefixes = []string{"accounts: ", "vault: ", "store: ", "plugins: ", "panel: "}

func humanError(err error, secrets ...string) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "Превышено время ожидания ответа"
	case errors.Is(err, context.Canceled):
		return "Операция отменена"
	case errors.Is(err, vault.ErrWrongPassword):
		return "Неверный мастер-пароль"
	case errors.Is(err, vault.ErrPasswordShort):
		return "Пароль должен быть не короче 8 символов"
	case errors.Is(err, vault.ErrCorrupted):
		return "Файл хранилища повреждён"
	case errors.Is(err, vault.ErrLocked):
		return core.ErrLocked.Error()
	case errors.Is(err, accounts.ErrNotFound):
		return "Аккаунт не найден"
	case errors.Is(err, store.ErrNotFound):
		return "Запись не найдена"
	}
	msg := err.Error()
	for _, p := range errPrefixes {
		msg = strings.TrimPrefix(msg, p)
	}
	return truncate(redact(msg, secrets), 300)
}

func redact(s string, secrets []string) string {
	for _, sec := range secrets {
		if len(sec) >= 3 {
			s = strings.ReplaceAll(s, sec, "***")
		}
	}
	return s
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}
