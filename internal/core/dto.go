package core

// AccountInput — данные формы аккаунта. Секреты приходят только сюда и никогда не уходят обратно.
// Для Update: пустые GoldenKey и ProxyPassword означают «не менять».
type AccountInput struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	GoldenKey     string `json:"golden_key"`
	UserAgent     string `json:"user_agent"`
	Enabled       bool   `json:"enabled"`
	ProxyEnabled  bool   `json:"proxy_enabled"`
	ProxyType     string `json:"proxy_type"`
	ProxyHost     string `json:"proxy_host"`
	ProxyPort     int    `json:"proxy_port"`
	ProxyUsername string `json:"proxy_username"`
	ProxyPassword string `json:"proxy_password"`
	// ClearProxyAuth — при Update удалить сохранённые логин и пароль прокси
	// (иначе пустые логин и пароль означают «не менять»).
	ClearProxyAuth bool `json:"clear_proxy_auth"`
}

// Состояния аккаунта.
const (
	StateDisabled     = "disabled"
	StateConnecting   = "connecting"
	StateOnline       = "online"
	StateError        = "error"
	StateUnauthorized = "unauthorized"
)

// AccountStatus — состояние воркера аккаунта.
type AccountStatus struct {
	AccountID       string `json:"account_id"`
	State           string `json:"state"`
	Username        string `json:"username"`
	Balance         string `json:"balance"`
	ActiveSales     int    `json:"active_sales"`
	ActivePurchases int    `json:"active_purchases"`
	Error           string `json:"error"`
}

type ChatDTO struct {
	ID            int64  `json:"id"`
	Name          string `json:"name"`
	LastMessage   string `json:"last_message"`
	LastMessageID int64  `json:"last_message_id"`
	Unread        bool   `json:"unread"`
	Time          string `json:"time"`
	PartnerID     int64  `json:"partner_id"`
}

// UserStatusDTO — статус собеседника ("в сети" / "был …").
type UserStatusDTO struct {
	Online bool   `json:"online"`
	Text   string `json:"text"`
}

type MessageDTO struct {
	ID       int64  `json:"id"`
	ChatID   int64  `json:"chat_id"`
	AuthorID int64  `json:"author_id"`
	Author   string `json:"author"`
	Text     string `json:"text"`
	ImageURL string `json:"image_url"`
	Time     string `json:"time"`
	Mine     bool   `json:"mine"`
	System   bool   `json:"system"`
	// ReviewOrder — номер заказа из уведомления FunPay об отзыве; пусто — это другое сообщение.
	ReviewOrder string `json:"review_order,omitempty"`
	// Stars — оценка из этого отзыва, 1–5. Есть только в событиях; 0 — её нет или узнать не удалось.
	Stars int `json:"stars,omitempty"`
}

// EventDTO — событие FunPay для фронтенда ("fp:event").
type EventDTO struct {
	AccountID       string      `json:"account_id"`
	Type            string      `json:"type"` // new_message | chats_changed | orders_counters | new_order
	ChatID          int64       `json:"chat_id"`
	Message         *MessageDTO `json:"message,omitempty"`
	ActiveSales     int         `json:"active_sales"`
	ActivePurchases int         `json:"active_purchases"`
	Missed          bool        `json:"missed,omitempty"` // new_message: в чате уже есть более новое сообщение
}

type LotDTO struct {
	ID           int64   `json:"id"`
	Title        string  `json:"title"`
	Price        float64 `json:"price"`
	PriceText    string  `json:"price_text"`
	Currency     string  `json:"currency"`
	Amount       int     `json:"amount"`
	Server       string  `json:"server"`
	Side         string  `json:"side"`
	AutoDelivery bool    `json:"auto_delivery"`
	Active       bool    `json:"active"`
	NodeID       int64   `json:"node_id"`
	Category     string  `json:"category"`
	IsChips      bool    `json:"is_chips"`
}

type OptionDTO struct {
	Value string `json:"value"`
	Label string `json:"label"`
}

type FieldDTO struct {
	Name     string      `json:"name"`
	Label    string      `json:"label"`
	Type     string      `json:"type"`
	Value    string      `json:"value"`
	Options  []OptionDTO `json:"options"`
	Required bool        `json:"required"`
	// Checked — для checkbox: отмечен ли. Multiple/Values — для select multiple.
	Checked  bool     `json:"checked"`
	Multiple bool     `json:"multiple"`
	Values   []string `json:"values"`
}

type LotFormDTO struct {
	LotID  int64      `json:"lot_id"`
	NodeID int64      `json:"node_id"`
	Fields []FieldDTO `json:"fields"`
}

// SaveLotResult — результат сохранения лота. Отказ сайта (ошибки полей) — не ошибка вызова.
type SaveLotResult struct {
	OK          bool              `json:"ok"`
	Message     string            `json:"message"`
	FieldErrors map[string]string `json:"field_errors"`
}

// RaiseResult — результат поднятия лотов.
type RaiseResult struct {
	OK      bool   `json:"ok"`
	Message string `json:"message"`
	Wait    int    `json:"wait"`
}

// AutoRaiseDTO — автоподнятие лотов аккаунта. Время — unix ms, 0 — неизвестно.
type AutoRaiseDTO struct {
	Supported bool   `json:"supported"` // false: нода старой версии
	Enabled   bool   `json:"enabled"`
	Games     int    `json:"games"`      // сколько игр поднимается
	NextAt    int64  `json:"next_at"`    // ближайшая попытка
	RaisedAt  int64  `json:"raised_at"`  // последнее поднятие
	CheckedAt int64  `json:"checked_at"` // когда прочитан список лотов
	Error     string `json:"error"`
}

type TemplateDTO struct {
	ID    int64  `json:"id"`
	Title string `json:"title"`
	Text  string `json:"text"`
}

type LogDTO struct {
	ID        int64  `json:"id"`
	TS        int64  `json:"ts"` // unix ms
	AccountID string `json:"account_id"`
	Level     string `json:"level"`
	Source    string `json:"source"`
	Message   string `json:"message"`
}

// OrderReviewDTO — отзыв покупателя к заказу.
type OrderReviewDTO struct {
	Exists   bool   `json:"exists"`
	Stars    int    `json:"stars"`
	Text     string `json:"text"`
	HasReply bool   `json:"hasReply"`
	Lot      string `json:"lot"`
}
