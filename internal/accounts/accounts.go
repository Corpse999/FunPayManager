// Package accounts — CRUD аккаунтов FunPay поверх зашифрованного vault.
package accounts

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
	"sync"

	"github.com/google/uuid"

	"funpay-manager/internal/vault"
)

const vaultKey = "accounts"

var (
	ErrNotFound = errors.New("accounts: аккаунт не найден")
	ErrInvalid  = errors.New("accounts: некорректные данные")
)

type Proxy struct {
	Enabled  bool   `json:"enabled"`
	Type     string `json:"type"` // http|https|socks5
	Host     string `json:"host"`
	Port     int    `json:"port"`
	Username string `json:"username"`
	Password string `json:"password"`
}

type Account struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	GoldenKey string `json:"golden_key"`
	UserAgent string `json:"user_agent"`
	Proxy     Proxy  `json:"proxy"`
	Enabled   bool   `json:"enabled"`
}

// Public — представление без секретов, для GUI и плагинов.
type Public struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	UserAgent    string `json:"user_agent"`
	ProxyEnabled bool   `json:"proxy_enabled"`
	ProxyType    string `json:"proxy_type"`
	ProxyHost    string `json:"proxy_host"`
	ProxyPort    int    `json:"proxy_port"`
	HasProxyAuth bool   `json:"has_proxy_auth"`
	Enabled      bool   `json:"enabled"`
}

func (a Account) Public() Public {
	return Public{
		ID: a.ID, Name: a.Name, UserAgent: a.UserAgent,
		ProxyEnabled: a.Proxy.Enabled, ProxyType: a.Proxy.Type, ProxyHost: a.Proxy.Host,
		ProxyPort: a.Proxy.Port, HasProxyAuth: a.Proxy.Username != "" || a.Proxy.Password != "",
		Enabled: a.Enabled,
	}
}

// ProxyURL возвращает URL прокси или "" если прокси выключен.
func (a Account) ProxyURL() string {
	p := a.Proxy
	if !p.Enabled {
		return ""
	}
	u := url.URL{Scheme: p.Type, Host: net.JoinHostPort(p.Host, strconv.Itoa(p.Port))}
	if p.Username != "" || p.Password != "" {
		u.User = url.UserPassword(p.Username, p.Password)
	}
	return u.String()
}

func mask(s string) string {
	if s == "" {
		return ""
	}
	return "***"
}

func (a Account) String() string {
	return fmt.Sprintf("Account{ID:%s Name:%q GoldenKey:%s UserAgent:%q Proxy:{Enabled:%t %s://%s:%d user:%q pass:%s} Enabled:%t}",
		a.ID, a.Name, mask(a.GoldenKey), a.UserAgent, a.Proxy.Enabled, a.Proxy.Type, a.Proxy.Host, a.Proxy.Port,
		a.Proxy.Username, mask(a.Proxy.Password), a.Enabled)
}

func (a Account) GoString() string { return a.String() }

func (p Proxy) String() string {
	return fmt.Sprintf("Proxy{Enabled:%t %s://%s:%d user:%q pass:%s}", p.Enabled, p.Type, p.Host, p.Port, p.Username, mask(p.Password))
}

func (p Proxy) GoString() string { return p.String() }

// Store — хранилище аккаунтов.
type Store struct {
	mu sync.Mutex
	v  *vault.Vault
}

func New(v *vault.Vault) *Store { return &Store{v: v} }

func (s *Store) load() ([]Account, error) {
	var list []Account
	err := s.v.Get(vaultKey, &list)
	if errors.Is(err, vault.ErrNotFound) {
		return nil, nil
	}
	return list, err
}

// List возвращает аккаунты без секретов.
func (s *Store) List() ([]Public, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	list, err := s.load()
	if err != nil {
		return nil, err
	}
	out := make([]Public, 0, len(list))
	for _, a := range list {
		out = append(out, a.Public())
	}
	return out, nil
}

// Get возвращает полный аккаунт (с секретами) — только для бэкенда.
func (s *Store) Get(id string) (Account, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	list, err := s.load()
	if err != nil {
		return Account{}, err
	}
	for _, a := range list {
		if a.ID == id {
			return a, nil
		}
	}
	return Account{}, ErrNotFound
}

// Add добавляет аккаунт; ID генерируется (uuid), значение из запроса игнорируется.
func (s *Store) Add(a Account) (Account, error) {
	a.ID = uuid.NewString()
	if err := Validate(&a); err != nil {
		return Account{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	list, err := s.load()
	if err != nil {
		return Account{}, err
	}
	list = append(list, a)
	if err := s.v.Put(vaultKey, list); err != nil {
		return Account{}, err
	}
	return a, nil
}

// Import добавляет аккаунт с заданным ID (канонический UUID). Идемпотентно: если аккаунт с таким ID
// уже есть, он возвращается без изменений (created=false). Остальная валидация как в Add.
func (s *Store) Import(a Account) (acc Account, created bool, err error) {
	if len(a.ID) != 36 {
		return Account{}, false, fmt.Errorf("%w: id", ErrInvalid)
	}
	u, perr := uuid.Parse(a.ID)
	if perr != nil {
		return Account{}, false, fmt.Errorf("%w: id", ErrInvalid)
	}
	a.ID = u.String()
	if err := Validate(&a); err != nil {
		return Account{}, false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	list, err := s.load()
	if err != nil {
		return Account{}, false, err
	}
	for _, x := range list {
		if x.ID == a.ID {
			return x, false, nil
		}
	}
	list = append(list, a)
	if err := s.v.Put(vaultKey, list); err != nil {
		return Account{}, false, err
	}
	return a, true, nil
}

// Update обновляет аккаунт. Пустые GoldenKey и Proxy.Password означают «не менять».
func (s *Store) Update(a Account) (Account, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	list, err := s.load()
	if err != nil {
		return Account{}, err
	}
	for i := range list {
		if list[i].ID != a.ID {
			continue
		}
		if a.GoldenKey == "" {
			a.GoldenKey = list[i].GoldenKey
		}
		if a.Proxy.Password == "" {
			op := list[i].Proxy
			unchanged := a.Proxy.Type == op.Type && strings.TrimSpace(a.Proxy.Host) == strings.TrimSpace(op.Host) &&
				a.Proxy.Port == op.Port && a.Proxy.Username == op.Username
			switch {
			case unchanged:
				a.Proxy.Password = op.Password
			case a.Proxy.Username != "" && a.Proxy.Enabled:
				// Параметры прокси изменились: старый пароль нельзя неявно отправить на новый адрес.
				return Account{}, fmt.Errorf("%w: при изменении параметров прокси нужно заново ввести пароль", ErrInvalid)
			}
		}
		if err := Validate(&a); err != nil {
			return Account{}, err
		}
		list[i] = a
		if err := s.v.Put(vaultKey, list); err != nil {
			return Account{}, err
		}
		return a, nil
	}
	return Account{}, ErrNotFound
}

func (s *Store) Delete(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	list, err := s.load()
	if err != nil {
		return err
	}
	for i := range list {
		if list[i].ID == id {
			list = append(list[:i], list[i+1:]...)
			return s.v.Put(vaultKey, list)
		}
	}
	return ErrNotFound
}

// Validate проверяет и нормализует аккаунт (обрезает пробелы).
func Validate(a *Account) error {
	a.Name = strings.TrimSpace(a.Name)
	a.GoldenKey = strings.TrimSpace(a.GoldenKey)
	a.Proxy.Host = strings.TrimSpace(a.Proxy.Host)
	if _, err := uuid.Parse(a.ID); err != nil {
		return fmt.Errorf("%w: id", ErrInvalid)
	}
	if a.Name == "" || len(a.Name) > 100 {
		return fmt.Errorf("%w: имя должно быть 1..100 символов", ErrInvalid)
	}
	if len(a.UserAgent) > 512 {
		return fmt.Errorf("%w: слишком длинный user-agent", ErrInvalid)
	}
	for _, c := range a.UserAgent {
		if c < 0x20 || c == 0x7f || (c >= 0x80 && c < 0xa0) {
			return fmt.Errorf("%w: user-agent содержит управляющие символы", ErrInvalid)
		}
	}
	if n := len(a.GoldenKey); n < 8 || n > 128 {
		return fmt.Errorf("%w: golden_key должен быть 8..128 символов", ErrInvalid)
	}
	for _, c := range a.GoldenKey {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'z') {
			return fmt.Errorf("%w: golden_key может содержать только [0-9a-z]", ErrInvalid)
		}
	}
	p := a.Proxy
	if p.Enabled {
		switch p.Type {
		case "http", "https", "socks5":
		default:
			return fmt.Errorf("%w: тип прокси должен быть http, https или socks5", ErrInvalid)
		}
		if p.Host == "" || len(p.Host) > 253 || strings.ContainsAny(p.Host, "/@ ?#\\") {
			return fmt.Errorf("%w: некорректный хост прокси", ErrInvalid)
		}
		if p.Port < 1 || p.Port > 65535 {
			return fmt.Errorf("%w: порт прокси 1..65535", ErrInvalid)
		}
	}
	return nil
}
