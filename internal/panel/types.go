// Package panel — «панель» FunPay Manager: хранит ключи подключения к удалённым нодам
// (серверам в Docker), проксирует вызовы интерфейса на нужную ноду и собирает события со всех нод.
// Аккаунты FunPay и плагины живут на нодах; локально остаются мастер-пароль (vault),
// ключи нод и шаблоны ответов.
package panel

import (
	"funpay-manager/internal/core"
)

// Состояния сервера.
const (
	StateConnecting = "connecting"
	StateOnline     = "online"
	StateOffline    = "offline"
)

// StateOfflineAccount — состояние аккаунта, чей сервер недоступен.
const StateOfflineAccount = "offline"

// ServerInfo — сервер (нода) для интерфейса. Секретов не содержит.
type ServerInfo struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Address  string `json:"address"`
	State    string `json:"state"`
	Error    string `json:"error"`
	Version  string `json:"version"`
	LastSeen int64  `json:"last_seen"` // unix ms, 0 — связи ещё не было
	Accounts int    `json:"accounts"`
}

// ServerSecret — данные для развёртывания ноды: команда и конфигурация установки, SECRET_KEY, .env и docker-compose.yml.
type ServerSecret struct {
	Server    ServerInfo `json:"server"`
	SecretKey string     `json:"secret_key"`
	Env       string     `json:"env"`
	Compose   string     `json:"compose"`
	// Image — образ ноды; ImageFromRegistry — скачивается ли он из реестра (иначе собирается из репозитория).
	Image             string `json:"image"`
	ImageFromRegistry bool   `json:"image_from_registry"`
	// InstallCommand — команда установки ноды (без секретов, пустая при недопустимом образе);
	// InstallConfig — «Конфигурация установки»: base64 с портом и SECRET_KEY, секретна.
	InstallCommand string `json:"install_command"`
	InstallConfig  string `json:"install_config"`
}

// String не выводит ключ.
func (s ServerSecret) String() string   { return "ServerSecret{id:" + s.Server.ID + ", ***}" }
func (s ServerSecret) GoString() string { return s.String() }

// Account — аккаунт FunPay на каком-либо сервере.
type Account struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	UserAgent    string `json:"user_agent"`
	ProxyEnabled bool   `json:"proxy_enabled"`
	ProxyType    string `json:"proxy_type"`
	ProxyHost    string `json:"proxy_host"`
	ProxyPort    int    `json:"proxy_port"`
	HasProxyAuth bool   `json:"has_proxy_auth"`
	Enabled      bool   `json:"enabled"`
	ServerID     string `json:"server_id"`
	ServerName   string `json:"server_name"`
}

// AccountInput — форма аккаунта. ServerID обязателен: при добавлении это сервер нового аккаунта,
// при изменении — сервер, для которого открыта форма; если маршрут аккаунта ведёт на другой сервер,
// изменение отклоняется (введённые golden_key и пароль прокси не уходят чужой ноде).
type AccountInput struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	GoldenKey      string `json:"golden_key"`
	UserAgent      string `json:"user_agent"`
	Enabled        bool   `json:"enabled"`
	ProxyEnabled   bool   `json:"proxy_enabled"`
	ProxyType      string `json:"proxy_type"`
	ProxyHost      string `json:"proxy_host"`
	ProxyPort      int    `json:"proxy_port"`
	ProxyUsername  string `json:"proxy_username"`
	ProxyPassword  string `json:"proxy_password"`
	ClearProxyAuth bool   `json:"clear_proxy_auth"`
	ServerID       string `json:"server_id"`
}

func (in AccountInput) core() core.AccountInput {
	return core.AccountInput{
		ID: in.ID, Name: in.Name, GoldenKey: in.GoldenKey, UserAgent: in.UserAgent, Enabled: in.Enabled,
		ProxyEnabled: in.ProxyEnabled, ProxyType: in.ProxyType, ProxyHost: in.ProxyHost, ProxyPort: in.ProxyPort,
		ProxyUsername: in.ProxyUsername, ProxyPassword: in.ProxyPassword, ClearProxyAuth: in.ClearProxyAuth,
	}
}

// String/GoString не выводят секреты.
func (in AccountInput) String() string   { return "AccountInput{id:" + in.ID + ", ***}" }
func (in AccountInput) GoString() string { return in.String() }

// TabInfo — вкладка плагина на сервере.
type TabInfo struct {
	ServerID string `json:"server_id"`
	PluginID string `json:"plugin_id"`
	ID       string `json:"id"`
	Title    string `json:"title"`
}

// LogEntry — запись журнала сервера.
type LogEntry struct {
	ID         int64  `json:"id"`
	TS         int64  `json:"ts"` // unix ms
	AccountID  string `json:"account_id"`
	Level      string `json:"level"`
	Source     string `json:"source"`
	Message    string `json:"message"`
	ServerID   string `json:"server_id"`
	ServerName string `json:"server_name"`
}

// MigrateResult — итог переноса аккаунтов из локального хранилища на сервер.
type MigrateResult struct {
	Moved  int      `json:"moved"`
	Errors []string `json:"errors"`
}

// PluginUIEvent — событие "plugin:ui" для фронтенда.
type PluginUIEvent struct {
	ServerID string `json:"server_id"`
	PluginID string `json:"plugin_id"`
	Kind     string `json:"kind"`
	TabID    string `json:"tab_id"`
	Text     string `json:"text"`
}
