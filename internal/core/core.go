// Package core — вся прикладная логика FunPay Manager: сессия (мастер-пароль), воркеры аккаунтов,
// события, хост для плагинов. Слой биндингов Wails (app.go) только вызывает методы Core.
package core

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"time"

	"funpay-manager/internal/accounts"
	"funpay-manager/internal/plugins"
	"funpay-manager/internal/store"
	"funpay-manager/internal/vault"
)

const (
	// MaxMessageRunes — лимит длины исходящего сообщения (внутренний лимит приложения;
	// пакет funpay своего лимита не проверяет, плагинам разрешено до 5000, но здесь режем до 2000).
	MaxMessageRunes = 2000
	// MaxReviewReplyRunes — предел длины ответа на отзыв (сайт принимает до 1000 символов).
	MaxReviewReplyRunes = 999
	maxTemplateText     = MaxMessageRunes
	maxTemplateName     = 100
	opTimeout           = 60 * time.Second
)

// Config — параметры ядра.
type Config struct {
	// Dir — каталог данных (vault.dat, data.db, plugins/).
	Dir string
	// SeedPlugins — необязательная файловая система со встроенными плагинами (корень = содержимое plugins/);
	// каждый копируется в Dir/plugins один раз.
	SeedPlugins fs.FS
	// Emit — отправка события на фронтенд ("fp:event", "fp:account_status", "plugin:ui").
	Emit func(name string, data any)
	// OnPluginEvent — необязательный наблюдатель за событиями, уходящими в плагины.
	OnPluginEvent func(plugins.Event)

	BaseURL      string        // пусто — https://funpay.com (в тестах — httptest)
	PollInterval time.Duration // по умолчанию 5 с
	BackoffBase  time.Duration // по умолчанию 5 с
	// ProfileRefresh — как часто перечитывать профиль (баланс, счётчики); по умолчанию 1 мин.
	ProfileRefresh time.Duration
	BackoffMax     time.Duration // по умолчанию 1 мин
	// RaiseCheck — как часто автоподнятие проверяет сроки; RaisePause — пауза между его запросами. По умолчанию по 5 с.
	RaiseCheck time.Duration
	RaisePause time.Duration
}

// DefaultDir возвращает os.UserConfigDir()/FunpayManager.
func DefaultDir() (string, error) {
	d, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(d, "FunpayManager"), nil
}

var (
	ErrLocked          = errors.New("Хранилище заблокировано: введите мастер-пароль")
	ErrVaultExists     = errors.New("Хранилище уже создано")
	ErrNoVault         = errors.New("Хранилище ещё не создано")
	ErrAccountNoConn   = errors.New("Аккаунт не подключён (выключен или ещё не запущен)")
	ErrPasswordLockout = errors.New("Слишком много неверных попыток. Хранилище заблокировано, откройте его заново")
)

type session struct {
	vault *vault.Vault
	accs  *accounts.Store
	st    *store.Store
	pm    *plugins.Manager

	lcMu   sync.Mutex // сериализует запуск/остановку воркеров
	closed bool       // выставляется в teardown под lcMu

	wmu     sync.Mutex
	workers map[string]*worker

	raiseMu sync.Mutex // чтение с записью состояния автоподнятия

	pwFails int // неверные попытки смены мастер-пароля подряд; под Core.opMu

	// ctx отменяется в teardown: пользовательские операции, начатые до блокировки, прерываются,
	// а не завершаются уже после неё.
	ctx    context.Context
	cancel context.CancelFunc
}

// Core — корневой объект приложения.
type Core struct {
	cfg  Config
	opMu sync.Mutex // сериализует Create/Unlock/Lock/Shutdown

	mu   sync.RWMutex
	sess *session
}

// New создаёт ядро. Ничего не открывает до Unlock/CreateVault.
func New(cfg Config) (*Core, error) {
	if cfg.Dir == "" {
		return nil, errors.New("core: не задан каталог данных")
	}
	if cfg.PollInterval <= 0 {
		cfg.PollInterval = 5 * time.Second
	}
	if cfg.BackoffBase <= 0 {
		cfg.BackoffBase = 5 * time.Second
	}
	if cfg.BackoffMax <= 0 {
		cfg.BackoffMax = time.Minute
	}
	if cfg.ProfileRefresh <= 0 {
		cfg.ProfileRefresh = time.Minute
	}
	if cfg.RaiseCheck <= 0 {
		cfg.RaiseCheck = 5 * time.Second
	}
	if cfg.RaisePause <= 0 {
		cfg.RaisePause = 5 * time.Second
	}
	if err := os.MkdirAll(cfg.Dir, 0o700); err != nil {
		return nil, err
	}
	return &Core{cfg: cfg}, nil
}

func (c *Core) vaultPath() string  { return filepath.Join(c.cfg.Dir, "vault.dat") }
func (c *Core) dbPath() string     { return filepath.Join(c.cfg.Dir, "data.db") }
func (c *Core) PluginsDir() string { return filepath.Join(c.cfg.Dir, "plugins") }
func (c *Core) emit(name string, data any) {
	if c.cfg.Emit != nil {
		c.cfg.Emit(name, data)
	}
}

func (c *Core) current() *session {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.sess
}

func (c *Core) need() (*session, error) {
	s := c.current()
	if s == nil {
		return nil, ErrLocked
	}
	return s, nil
}

// VaultExists — создано ли хранилище.
func (c *Core) VaultExists() bool { return vault.Exists(c.vaultPath()) }

// IsUnlocked — открыта ли сессия.
func (c *Core) IsUnlocked() bool { return c.current() != nil }

// CreateVault создаёт хранилище с мастер-паролем и открывает сессию.
func (c *Core) CreateVault(password string) error {
	c.opMu.Lock()
	defer c.opMu.Unlock()
	if c.current() != nil || c.VaultExists() {
		return ErrVaultExists
	}
	v, err := vault.Create(c.vaultPath(), password)
	if err != nil {
		return c.wrap(err)
	}
	return c.start(v)
}

// Unlock открывает хранилище и запускает воркеры и плагины.
func (c *Core) Unlock(password string) error {
	c.opMu.Lock()
	defer c.opMu.Unlock()
	if c.current() != nil {
		return errors.New("Хранилище уже разблокировано")
	}
	if !c.VaultExists() {
		return ErrNoVault
	}
	v, err := vault.Open(c.vaultPath(), password)
	if err != nil {
		return c.wrap(err)
	}
	return c.start(v)
}

func (c *Core) start(v *vault.Vault) error {
	if err := os.MkdirAll(c.PluginsDir(), 0o700); err != nil {
		v.Lock()
		return c.wrap(err)
	}
	st, err := store.Open(c.dbPath())
	if err != nil {
		v.Lock()
		return c.wrap(err)
	}
	if c.cfg.SeedPlugins != nil {
		if err := seedPlugins(c.cfg.SeedPlugins, c.cfg.Dir, c.PluginsDir(), st); err != nil {
			_ = st.AppendLog("", "warn", "core", "не удалось скопировать встроенные плагины: "+err.Error())
		}
	}
	sctx, scancel := context.WithCancel(context.Background())
	s := &session{vault: v, accs: accounts.New(v), st: st, workers: map[string]*worker{}, ctx: sctx, cancel: scancel}
	pm, err := plugins.NewManager(plugins.Options{
		Dir: c.PluginsDir(), Store: st, Host: &host{c: c, s: s},
		OnUIEvent: func(e plugins.UIEvent) { c.emit("plugin:ui", e) },
	})
	if err != nil {
		_ = st.Close()
		v.Lock()
		return c.wrap(err)
	}
	s.pm = pm
	pm.Scan()
	c.mu.Lock()
	c.sess = s
	c.mu.Unlock()
	c.logf(s, "", "info", "core", "хранилище разблокировано")

	list, err := s.accs.List()
	if err != nil {
		c.logf(s, "", "error", "core", "не удалось прочитать аккаунты: "+c.humanError(err))
	}
	for _, p := range list {
		if p.Enabled {
			c.startWorker(s, p.ID)
		}
	}
	return nil
}

// Lock останавливает воркеры и плагины, закрывает БД и затирает ключ хранилища.
func (c *Core) Lock() {
	c.opMu.Lock()
	defer c.opMu.Unlock()
	c.teardown(true)
}

// Shutdown — корректное закрытие при выходе из приложения.
func (c *Core) Shutdown() {
	c.opMu.Lock()
	defer c.opMu.Unlock()
	c.teardown(false)
}

func (c *Core) teardown(logIt bool) {
	c.mu.Lock()
	s := c.sess
	c.sess = nil
	c.mu.Unlock()
	if s == nil {
		return
	}
	s.cancel() // прерывает начатые пользовательские операции (opCtx)
	s.lcMu.Lock()
	s.closed = true
	c.stopAllWorkers(s)
	s.lcMu.Unlock()
	if logIt {
		c.logf(s, "", "info", "core", "хранилище заблокировано")
	}
	s.pm.Close()
	_ = s.st.Close()
	s.vault.Lock()
}

// maxPasswordFails — сколько раз подряд можно ошибиться со старым паролем при смене,
// после этого хранилище блокируется: смена пароля не должна служить способом подобрать
// мастер-пароль на оставленном без присмотра разблокированном приложении.
const maxPasswordFails = 5

// ChangePassword меняет мастер-пароль. Под opMu: не пересекается с Lock/Unlock.
func (c *Core) ChangePassword(oldPassword, newPassword string) error {
	c.opMu.Lock()
	defer c.opMu.Unlock()
	s, err := c.need()
	if err != nil {
		return err
	}
	if oldPassword == newPassword {
		return errText("Новый пароль совпадает с текущим")
	}
	err = s.vault.ChangePassword(oldPassword, newPassword)
	if errors.Is(err, vault.ErrWrongPassword) {
		s.pwFails++
		if s.pwFails >= maxPasswordFails {
			c.logf(s, "", "warn", "core", "слишком много неверных попыток смены мастер-пароля, хранилище заблокировано")
			c.teardown(false)
			return ErrPasswordLockout
		}
		c.logf(s, "", "warn", "core", "неверный текущий пароль при смене мастер-пароля")
		return errText("Неверный текущий пароль. Осталось попыток: " + itoa(maxPasswordFails-s.pwFails))
	}
	if err != nil {
		return c.wrap(err)
	}
	s.pwFails = 0
	c.logf(s, "", "info", "core", "мастер-пароль изменён")
	return nil
}

// opCtx — контекст пользовательской операции: таймаут opTimeout и отмена при блокировке хранилища.
// Запрос, который внешний сервис уже принял, отменой не отзывается; прерывается ожидание и всё,
// что операция сделала бы после блокировки.
func (s *session) opCtx(parent context.Context) (context.Context, context.CancelFunc) {
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithTimeout(parent, opTimeout)
	stop := context.AfterFunc(s.ctx, cancel)
	return ctx, func() { stop(); cancel() }
}

func (c *Core) logf(s *session, accountID, level, source, msg string) {
	if s == nil || s.st == nil {
		return
	}
	_ = s.st.AppendLog(accountID, level, source, truncate(msg, 500))
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}
