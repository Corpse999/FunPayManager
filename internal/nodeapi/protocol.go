package nodeapi

import (
	"encoding/json"
	"regexp"
)

// Протокол панель ↔ нода. Транспорт — HTTPS с mTLS (см. secret.go).
//
//	GET  PathInfo   → Info (JSON)
//	POST PathCall   → тело CallRequest, ответ CallResponse (JSON). Ошибка приложения
//	                  (понятный пользователю русский текст) — HTTP 200 и поле error;
//	                  ошибки протокола (неизвестный метод, плохой JSON, слишком большое тело) —
//	                  HTTP 4xx с CallResponse{error}.
//	GET  PathEvents → поток Server-Sent Events: "event: <имя>\ndata: <json>\n\n";
//	                  раз в HeartbeatSeconds — комментарий ": ping\n\n". У событий, о которых панель оповещает, есть
//	                  строка "id: <номер>"; с заголовком Last-Event-ID нода сначала досылает события после этого номера
//	                  (не старше 10 минут). Номер может прийти и без события. Длинные тексты в таких событиях обрезаны,
//	                  полные — в MChatsHistory.
const (
	ProtocolVersion = 1
	DefaultPort     = 7443

	PathInfo   = "/api/v1/info"
	PathCall   = "/api/v1/call"
	PathEvents = "/api/v1/events"

	HeartbeatSeconds = 15
	// MaxRequestBytes — предел тела запроса /call (установка плагина в base64 — самый крупный).
	MaxRequestBytes = 8 << 20
	// MaxPluginFiles / MaxPluginBytes — пределы установки плагина (число файлов и их суммарный размер).
	MaxPluginFiles = 200
	MaxPluginBytes = 5 << 20
)

// Version — версия сборки (задаётся через -ldflags "-X funpay-manager/internal/nodeapi.Version=...").
var Version = "dev"

// Info — ответ PathInfo.
type Info struct {
	Protocol  int    `json:"protocol"`
	Version   string `json:"version"`
	NodeID    string `json:"node_id"`
	StartedAt int64  `json:"started_at"` // unix ms
}

type CallRequest struct {
	Method string          `json:"method"`
	Params json.RawMessage `json:"params,omitempty"`
}

type CallResponse struct {
	Result json.RawMessage `json:"result,omitempty"`
	Error  string          `json:"error,omitempty"`
}

// Имена событий потока PathEvents (совпадают с событиями фронтенда).
const (
	EventFP            = "fp:event"          // data: core.EventDTO
	EventAccountStatus = "fp:account_status" // data: core.AccountStatus
	EventPluginUI      = "plugin:ui"         // data: plugins.UIEvent
)

// Методы PathCall. В комментарии: параметры → результат.
// Типы результатов — из internal/core, internal/accounts и internal/plugins.
const (
	MAccountsList     = "accounts.list"     // — → []accounts.Public
	MAccountsAdd      = "accounts.add"      // core.AccountInput → accounts.Public
	MAccountsUpdate   = "accounts.update"   // core.AccountInput → accounts.Public
	MAccountsDelete   = "accounts.delete"   // IDParams → null
	MAccountsStatuses = "accounts.statuses" // — → []core.AccountStatus
	// MAccountsImport — перенос аккаунта с ПК: core.AccountInput с заданным ID (UUID) → accounts.Public.
	// Идемпотентен: если аккаунт с таким ID уже есть на ноде, он возвращается без изменений (повтор
	// после потерянного ответа не создаёт дубль).
	MAccountsImport = "accounts.import"

	MChatsList    = "chats.list"    // AccountParams → []core.ChatDTO
	MChatsHistory = "chats.history" // ChatHistoryParams → []core.MessageDTO
	MChatsImage   = "chats.image"   // ChatImageParams → string (data:-URL)
	MChatsSend    = "chats.send"    // ChatSendParams → null
	MChatsRead    = "chats.read"    // ChatParams → null
	MUserStatus   = "users.status"  // UserStatusParams → core.UserStatusDTO

	MOrdersReview = "orders.review" // OrderParams → core.OrderReviewDTO

	MLotsList    = "lots.list"     // AccountParams → []core.LotDTO
	MLotsForm    = "lots.form"     // LotParams → core.LotFormDTO
	MLotsNewForm = "lots.new_form" // CategoryParams → core.LotFormDTO
	MLotsSave    = "lots.save"     // LotSaveParams → core.SaveLotResult
	MLotsDelete  = "lots.delete"   // LotParams → null
	MLotsRaise   = "lots.raise"    // CategoryParams → core.RaiseResult

	MLotsAutoRaise    = "lots.auto_raise"     // AccountParams → core.AutoRaiseDTO
	MLotsSetAutoRaise = "lots.set_auto_raise" // AutoRaiseParams → core.AutoRaiseDTO

	MPluginsList        = "plugins.list"         // — → []plugins.PluginInfo
	MPluginsEnable      = "plugins.enable"       // IDParams → null
	MPluginsDisable     = "plugins.disable"      // IDParams → null
	MPluginsReload      = "plugins.reload"       // IDParams → null
	MPluginsReloadAll   = "plugins.reload_all"   // — → []plugins.PluginInfo
	MPluginsSettings    = "plugins.settings"     // IDParams → []plugins.SettingView
	MPluginsSetSettings = "plugins.set_settings" // PluginSettingsParams → null
	MPluginsTabs        = "plugins.tabs"         // — → []plugins.TabInfo
	MPluginsRenderTab   = "plugins.render_tab"   // TabParams → string (JSON дерева)
	MPluginsTabAction   = "plugins.tab_action"   // TabActionParams → null
	MPluginsInstall     = "plugins.install"      // PluginInstallParams → plugins.PluginInfo
	MPluginsDelete      = "plugins.delete"       // IDParams → null

	MLogsRecent = "logs.recent" // LogsParams → []core.LogDTO
	MLogsClear  = "logs.clear"  // — → null

	MNodeUpdate       = "node.update"        // UpdateParams → null; обновляет помощник на сервере, нода только передаёт запрос
	MNodeUpdateStatus = "node.update_status" // — → UpdateStatus
)

// UnknownMethodText — начало ошибки, которой нода отвечает на незнакомый метод: так панель узнаёт старую ноду.
const UnknownMethodText = "неизвестный метод"

// Состояния обновления ноды.
const (
	UpdateIdle    = "idle"    // обновлений ещё не было
	UpdateWaiting = "waiting" // запрос передан, помощник его ещё не взял
	UpdateRunning = "running"
	UpdateDone    = "done"
	UpdateFailed  = "failed"
)

type UpdateParams struct {
	Version string `json:"version"`
}

// UpdateStatus — можно ли обновить ноду из панели и чем закончилось последнее обновление.
type UpdateStatus struct {
	Supported bool   `json:"supported"`
	Reason    string `json:"reason"` // почему нельзя (если !Supported)
	Current   string `json:"current"`
	State     string `json:"state"`
	Step      string `json:"step"` // pull, backup, start, rollback
	Version   string `json:"version"`
	From      string `json:"from"`
	Error     string `json:"error"`
	UpdatedAt int64  `json:"updated_at"` // unix ms
}

var versionRe = regexp.MustCompile(`^(0|[1-9]\d{0,5})\.(0|[1-9]\d{0,5})\.(0|[1-9]\d{0,5})(-[0-9A-Za-z-]+(\.[0-9A-Za-z-]+)*)?$`)

// ValidVersion — номер версии ноды без "v". Тот же шаблон — в помощнике (internal/panel/node-update.sh).
func ValidVersion(s string) bool { return len(s) <= 64 && versionRe.MatchString(s) }

type IDParams struct {
	ID string `json:"id"`
}

type AccountParams struct {
	AccountID string `json:"account_id"`
}

type ChatParams struct {
	AccountID string `json:"account_id"`
	ChatID    int64  `json:"chat_id"`
}

type ChatHistoryParams struct {
	AccountID string `json:"account_id"`
	ChatID    int64  `json:"chat_id"`
	BeforeID  int64  `json:"before_id"`
}

type ChatImageParams struct {
	AccountID string `json:"account_id"`
	URL       string `json:"url"`
}

type ChatSendParams struct {
	AccountID string `json:"account_id"`
	ChatID    int64  `json:"chat_id"`
	Text      string `json:"text"`
}

type UserStatusParams struct {
	AccountID string `json:"account_id"`
	UserID    int64  `json:"user_id"`
}

// OrderParams — заказ FunPay; номер без «#».
type OrderParams struct {
	AccountID string `json:"account_id"`
	OrderID   string `json:"order_id"`
}

type LotParams struct {
	AccountID string `json:"account_id"`
	LotID     int64  `json:"lot_id"`
}

// CategoryParams — категория (раздел) FunPay; в core это nodeID, не путать с нодой-сервером.
type CategoryParams struct {
	AccountID  string `json:"account_id"`
	CategoryID int64  `json:"category_id"`
}

type AutoRaiseParams struct {
	AccountID string `json:"account_id"`
	Enabled   bool   `json:"enabled"`
}

type LotSaveParams struct {
	AccountID  string         `json:"account_id"`
	LotID      int64          `json:"lot_id"`
	CategoryID int64          `json:"category_id"`
	Values     map[string]any `json:"values"`
	// Base — значения этих же полей на момент открытия формы. Если на сайте уже другое, нода вернёт конфликт.
	// Старые панели его не присылают (nil): тогда проверки нет.
	Base map[string]any `json:"base,omitempty"`
}

type PluginSettingsParams struct {
	ID     string         `json:"id"`
	Values map[string]any `json:"values"`
}

type TabParams struct {
	PluginID string `json:"plugin_id"`
	TabID    string `json:"tab_id"`
}

type TabActionParams struct {
	PluginID string         `json:"plugin_id"`
	TabID    string         `json:"tab_id"`
	ActionID string         `json:"action_id"`
	Values   map[string]any `json:"values"`
}

// PluginInstallParams — файлы плагина: относительный путь со слэшами "/" → содержимое
// ([]byte кодируется в JSON как base64). В корне обязателен manifest.json; папка плагина
// на ноде называется по id из манифеста. Существующий плагин с тем же id заменяется.
type PluginInstallParams struct {
	Files map[string][]byte `json:"files"`
}

type LogsParams struct {
	Limit int `json:"limit"`
}
