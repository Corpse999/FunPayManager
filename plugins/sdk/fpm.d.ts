// Типы API плагинов FunPay Manager. Только для подсказок и проверки в редакторе:
// на ноду этот файл не нужен, движок плагинов его игнорирует.
//
// Подключение: jsconfig.json из plugins/template (include "../sdk/fpm.d.ts") или строки в начале main.js:
//   // @ts-check
//   /// <reference path="../sdk/fpm.d.ts" />   (путь от main.js до этого файла)
// Документация: plugins/README.md.

/** Права из `manifest.json` → `permissions`. */
type FpmPermission = "events" | "actions" | "ui" | "storage" | "net" | "fs";

/** Любое значение, которое переживает `JSON.stringify`/`JSON.parse`. */
type FpmJSON = string | number | boolean | null | FpmJSON[] | { [key: string]: FpmJSON };

// ───────────────────────────── События ─────────────────────────────

interface FpmMessageData {
  /** id чата; передавайте в `fpm.chats.send`. */
  chatId: number;
  /** id сообщения на FunPay; `0`, если неизвестен. */
  messageId: number;
  text: string;
  /** Имя автора. */
  author: string;
  /** id автора на FunPay; `0` у системных уведомлений. */
  authorId: number;
  /** Сообщение отправил этот аккаунт (вы, другой плагин или этот же плагин). Всегда фильтруйте. */
  isMine: boolean;
  /** Уведомление FunPay (оплата, подтверждение, отзыв, возврат). Достоверно только при `true`. */
  system: boolean;
  /** Оценка 1–5 в уведомлении о новом или изменённом отзыве; `0` — это другое сообщение или оценку узнать не удалось. Ноды до 0.2.7 поле не присылают. */
  stars?: number;
}

interface FpmOrdersCounters {
  /** Отсутствует, если FunPay не прислал счётчики. */
  activeSales?: number;
  activePurchases?: number;
}

type FpmAccountState = "disabled" | "connecting" | "online" | "error" | "unauthorized";

interface FpmEventMap {
  message: FpmMessageData;
  chats_changed: { chatId: number };
  order: FpmOrdersCounters;
  orders_counters: FpmOrdersCounters;
  account_status: { state: FpmAccountState; username: string; error: string };
  /** Уведомление (`fpm.ui.notify`) другого плагина. Своё не приходит; `accountId` пуст. */
  plugin_notify: { pluginId: string; text: string };
}

type FpmEventType = keyof FpmEventMap;

interface FpmEvent<T extends FpmEventType = FpmEventType> {
  type: T;
  /** Внутренний id аккаунта в приложении (не id пользователя FunPay). */
  accountId: string;
  /** Имя аккаунта в панели. */
  accountName: string;
  /** Имя аккаунта на FunPay; пусто, пока аккаунт не подключился. */
  username: string;
  data: FpmEventMap[T];
}

// ───────────────────────────── Данные FunPay ─────────────────────────────

interface FpmAccount {
  id: string;
  name: string;
  enabled: boolean;
  user_agent: string;
  proxy_enabled: boolean;
  proxy_type: string;
  proxy_host: string;
  proxy_port: number;
  has_proxy_auth: boolean;
}

interface FpmChat {
  id: number;
  name: string;
  last_message: string;
  last_message_id: number;
  unread: boolean;
  time: string;
  partner_id: number;
}

interface FpmOrderReview {
  /** Есть ли отзыв. */
  exists: boolean;
  /** Оценка 1–5; `0`, если отзыва нет. */
  stars: number;
  text: string;
  /** Продавец уже ответил на отзыв. */
  hasReply: boolean;
  /** «Краткое описание» товара; может быть пустым. */
  lot: string;
}

interface FpmLot {
  id: number;
  title: string;
  price: number;
  price_text: string;
  currency: string;
  amount: number;
  server: string;
  side: string;
  auto_delivery: boolean;
  active: boolean;
  node_id: number;
  category: string;
  is_chips: boolean;
}

// ───────────────────────────── UI ─────────────────────────────

type FpmSelectOption = string | { value: string; label?: string };

type FpmUINode =
  | { type: "column"; children: FpmUINode[] }
  | { type: "row"; children: FpmUINode[] }
  | { type: "heading"; text: string; level?: 1 | 2 | 3 }
  | { type: "text"; text: string }
  | { type: "table"; columns: string[]; rows: (string | number | boolean | null)[][] }
  | { type: "button"; id: string; label: string }
  | { type: "input"; id: string; label: string; value?: string; placeholder?: string }
  | { type: "textarea"; id: string; label: string; value?: string; placeholder?: string }
  | { type: "checkbox"; id: string; label: string; value?: boolean }
  | { type: "select"; id: string; label: string; value?: string; options: FpmSelectOption[] };

interface FpmTab {
  /** `A-Za-z0-9_.-`, до 64 символов. */
  id: string;
  /** До 100 символов. */
  title: string;
  /** Синхронно, до 3 секунд. Без сетевых запросов. */
  render(): FpmUINode;
}

interface FpmUIAction {
  tabId: string;
  /** `id` нажатой кнопки. */
  actionId: string;
  /** Значения всех полей вкладки: строки для input/textarea/select, boolean для checkbox. */
  values: Record<string, string | boolean>;
}

// ───────────────────────────── net / fs ─────────────────────────────

type FpmHttpMethod = "GET" | "POST" | "PUT" | "PATCH" | "DELETE" | "HEAD";

interface FpmFetchOptions {
  method?: FpmHttpMethod;
  headers?: Record<string, string>;
  /** Только строка, до 1 МБ. Объекты сериализуйте через JSON.stringify. */
  body?: string;
  /** Миллисекунды, по умолчанию 15000, максимум 30000. */
  timeout?: number;
}

interface FpmResponse {
  status: number;
  /** `true` для 200–299. Ответы 4xx/5xx не отклоняют промис. */
  ok: boolean;
  /** Имена в нижнем регистре. */
  headers: Record<string, string>;
  text(): string;
  /** Бросает исключение, если тело — не JSON. */
  json(): any;
}

interface FpmFsEntry {
  name: string;
  dir: boolean;
  size: number;
}

// ───────────────────────────── fpm ─────────────────────────────

interface Fpm {
  /** `id` и `version` из манифеста. Доступно всегда. */
  readonly plugin: { readonly id: string; readonly version: string };

  /** Журнал событий с источником `plugin:<id>`. 50 записей/с, до 2000 байт. Доступно всегда. */
  readonly log: {
    info(...args: unknown[]): void;
    warn(...args: unknown[]): void;
    error(...args: unknown[]): void;
  };

  /** Настройки из `manifest.json` → `settings`. Доступно всегда. */
  readonly settings: {
    /** Сохранённое значение, иначе `default`, иначе `undefined`. */
    get(key: string): any;
    all(): Record<string, any>;
  };

  /** Вызывается после сохранения настроек пользователем. До 20 обработчиков. */
  onSettingsChanged(fn: (settings: Record<string, any>) => void): void;

  /** Право `events`. Подписывайтесь на верхнем уровне main.js. До 20 обработчиков на тип. */
  on<T extends FpmEventType>(type: T, handler: (ev: FpmEvent<T>) => void | Promise<void>): void;

  /** Право `actions`. */
  readonly accounts: { list(): FpmAccount[] };
  /** Право `actions`. */
  readonly chats: {
    /** `text` — непустой, до 2000 символов. */
    send(accountId: string, chatId: number, text: string): Promise<void>;
    list(accountId: string): Promise<FpmChat[]>;
  };
  /** Право `actions`. `orderId` — 6–12 латинских букв и цифр, ведущий `#` допустим. */
  readonly orders: {
    review(accountId: string, orderId: string): Promise<FpmOrderReview>;
    /** Публичный ответ под отзывом, до 999 символов. Повторный вызов заменяет ответ. */
    replyReview(accountId: string, orderId: string, text: string): Promise<void>;
  };
  /** Право `actions`. */
  readonly lots: { list(accountId: string): Promise<FpmLot[]> };

  /** Право `storage`. Синхронное хранилище: ключ до 200 байт, значение до 256 КБ, до 1000 ключей. */
  readonly storage: {
    get<T = any>(key: string): T | undefined;
    set(key: string, value: FpmJSON | object): void;
    delete(key: string): void;
    keys(): string[];
  };

  /** Право `ui`. */
  readonly ui: {
    /** До 10 вкладок; повторная регистрация того же `id` заменяет вкладку. */
    registerTab(tab: FpmTab): void;
    /** Один обработчик на плагин: повторный вызов заменяет предыдущий. */
    onAction(fn: (action: FpmUIAction) => void | Promise<void>): void;
    /** Перерисовать вкладку, если она открыта. Не чаще 2 раз в секунду. */
    refresh(tabId: string): void;
    /** Всплывающее уведомление, до 500 символов, не больше 5 в секунду. */
    notify(text: string): void;
  };

  /** Право `net`. Только HTTPS к хостам из `net_hosts`. */
  readonly http: {
    fetch(url: string, options?: FpmFetchOptions): Promise<FpmResponse>;
  };

  /** Право `fs`. Только внутри папки `data/` плагина, файлы до 5 МБ, папка `data/` до 50 МБ и 2000 файлов и папок. */
  readonly fs: {
    read(path: string): string;
    write(path: string, text: string): void;
    list(path?: string): FpmFsEntry[];
    /** Удаляет файл или пустую папку. */
    remove(path: string): void;
    exists(path: string): boolean;
  };
}

declare const fpm: Fpm;

/** Задержка 0 мс – 24 ч, не больше 100 активных таймеров. `setInterval` нет. */
declare function setTimeout(fn: (...args: any[]) => void, ms?: number, ...args: any[]): number;
declare function clearTimeout(id: number): void;
