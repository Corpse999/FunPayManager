export interface AccountPublic {
  id: string
  name: string
  user_agent: string
  proxy_enabled: boolean
  proxy_type: string
  proxy_host: string
  proxy_port: number
  has_proxy_auth: boolean
  enabled: boolean
}

export interface Account extends AccountPublic {
  server_id: string
  server_name: string
}

export type ServerState = 'connecting' | 'online' | 'offline'

export interface ServerInfo {
  id: string
  name: string
  address: string
  state: ServerState
  error: string
  version: string
  last_seen: number
  accounts: number
}

export interface ServerSecret {
  server: ServerInfo
  secret_key: string
  env: string
  compose: string
  image: string
  image_from_registry: boolean
  /** Команда установщика без секретов; пустая, если образ ноды задан некорректно. */
  install_command: string
  /** base64 с NODE_PORT и SECRET_KEY — секрет, вводится в установщик скрытым вводом. */
  install_config: string
}

/** Обновление ноды: можно ли запустить его из панели и чем закончилось последнее. */
export interface NodeUpdateStatus {
  supported: boolean
  reason: string
  current: string
  state: 'idle' | 'waiting' | 'running' | 'done' | 'failed'
  step: string
  version: string
  from: string
  error: string
  updated_at: number
}

export interface NodeVersion {
  version: string
  prerelease: boolean
  publishedAt: string
  /** К версии ноды; пусто — версия ноды неизвестна (сборка из исходников). */
  relation: 'newer' | 'current' | 'older' | ''
  abovePanel: boolean
}

export interface MigrateResult {
  moved: number
  errors: string[]
}

export interface AccountInput {
  id: string
  server_id: string
  name: string
  golden_key: string
  user_agent: string
  enabled: boolean
  proxy_enabled: boolean
  proxy_type: string
  proxy_host: string
  proxy_port: number
  proxy_username: string
  proxy_password: string
  clear_proxy_auth: boolean
}

export type AccountState = 'disabled' | 'connecting' | 'online' | 'error' | 'unauthorized' | 'offline'

export interface AccountStatus {
  account_id: string
  state: AccountState
  username: string
  balance: string
  active_sales: number
  active_purchases: number
  error: string
}

export interface Chat {
  id: number
  name: string
  last_message: string
  last_message_id: number
  unread: boolean
  time: string
  partner_id?: number
}

export interface UserStatus {
  online: boolean
  text: string
}

export interface Message {
  id: number
  chat_id: number
  author_id: number
  author: string
  text: string
  image_url: string
  time: string
  mine: boolean
  system: boolean
  /** Номер заказа из уведомления FunPay об отзыве */
  review_order?: string
  /** Оценка из этого отзыва, 1–5. Приходит только в событиях; нет — узнать её не удалось */
  stars?: number
}

export interface OrderReview {
  exists: boolean
  stars: number
  text: string
  hasReply: boolean
  lot: string
}

export interface NotifySettings {
  enabled: boolean
  messages: boolean
  orders: boolean
  failures: boolean
  plugins: boolean
  sound: boolean
  /** '' | 'message' | 'mail' | 'reminder' */
  sound_name: string
}

export interface PanelSettings {
  auto_lock_minutes: number
  notify: NotifySettings
}

/** Что открыть после щелчка по оповещению Windows. */
export interface NotifyTarget {
  view: string
  account_id: string
  chat_id: number
}

/** Событие "session:locked": full — сессия завершена полностью, иначе связь с серверами остаётся. */
export interface LockEvent {
  full: boolean
  reason?: string
}

export interface FpEvent {
  account_id: string
  type: 'new_message' | 'chats_changed' | 'orders_counters' | 'new_order'
  chat_id: number
  message?: Message
  active_sales: number
  active_purchases: number
  /** new_message: в чате уже есть более новое сообщение. Событие о нём обычно идёт следом, но не всегда */
  missed?: boolean
}

export interface Lot {
  id: number
  title: string
  price: number
  price_text: string
  currency: string
  amount: number
  server: string
  side: string
  auto_delivery: boolean
  active: boolean
  node_id: number
  category: string
  is_chips: boolean
}

export interface FormOption {
  value: string
  label: string
}

export interface FormField {
  name: string
  label: string
  type: string
  value: string
  options: FormOption[]
  required: boolean
  checked: boolean
  multiple: boolean
  values: string[]
}

export interface LotForm {
  lot_id: number
  node_id: number
  fields: FormField[]
}

export interface SaveLotResult {
  ok: boolean
  message: string
  field_errors: Record<string, string>
}

export interface RaiseResult {
  ok: boolean
  message: string
  wait: number
}

/** Автоподнятие лотов аккаунта. Время — unix ms, 0 — неизвестно. */
export interface AutoRaise {
  /** false — нода старой версии */
  supported: boolean
  enabled: boolean
  games: number
  next_at: number
  raised_at: number
  checked_at: number
  error: string
}

export interface Template {
  id: number
  title: string
  text: string
}

export interface LogEntry {
  id: number
  ts: number
  account_id: string
  server_id: string
  server_name: string
  level: string
  source: string
  message: string
}

export interface SettingOption {
  value: string
  label: string
}

export interface PluginInfo {
  id: string
  name: string
  version: string
  author: string
  description: string
  permissions: string[]
  net_hosts: string[]
  settings: unknown[]
  enabled: boolean
  running: boolean
  error?: string
  needs_reapproval?: boolean
}

export interface SettingView {
  key: string
  label: string
  type: string
  default?: unknown
  options?: SettingOption[]
  group?: string
  value?: unknown
  has_value: boolean
}

export interface TabInfo {
  server_id: string
  plugin_id: string
  id: string
  title: string
}

export interface PluginUIEvent {
  server_id: string
  plugin_id: string
  kind: 'notify' | 'refresh'
  tab_id?: string
  text?: string
}

/** Узел декларативного UI плагина (недоверенные данные: рендерится только текстом). */
export interface UINode {
  type: string
  id?: string
  text?: string
  label?: string
  level?: number
  value?: unknown
  placeholder?: string
  columns?: unknown[]
  rows?: unknown[][]
  options?: unknown[]
  children?: UINode[]
}

export interface UpdateInfo {
  current: string
  latest: string
  hasUpdate: boolean
  canInstall: boolean
  reason: string
  publishedAt: string
  installed: boolean
}

export interface UpdateProgress {
  done: number
  total: number
}
