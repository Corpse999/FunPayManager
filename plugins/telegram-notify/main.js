// @ts-check
/// <reference path="../sdk/fpm.d.ts" />
//
// Оповещения FunPay Manager в Telegram.
//
// Плагин отправляет сообщения только в один личный чат. Чат привязывается кодом с вкладки плагина: имя бота может
// узнать кто угодно, а код видит лишь тот, кто открыл панель. Сообщения бота читаются только во время привязки.
//
// Текст покупателя уходит цитатой, а не разметкой: выдать его за оповещение о заказе нельзя.
"use strict";

const API = "https://api.telegram.org";

const ORDER_WAIT = 10 * 1000;     // сколько рост счётчика продаж ждёт сообщение об оплате: в нём есть номер заказа
const ORDER_LATE = 60 * 1000;     // опоздавшее сообщение об оплате ещё считается сообщением об уже показанном заказе
const FAIL_WAIT = 30 * 1000;      // более короткий сбой связи не показывается
const GLUE = 5 * 1000;            // сообщения одного чата за это время уходят одним оповещением
const GLUE_BUSY = 60 * 1000;      // то же для чата, из которого пишут без остановки
const BUSY_COUNT = 10;            // столько оповещений чата за BUSY_TIME - уже «без остановки»
const BUSY_TIME = 10 * 60 * 1000;
const SEND_GAP = 1000;            // Telegram просит не больше сообщения в секунду в один чат
const RETRY_FIRST = 5 * 1000;     // пауза после сбоя сети; с каждым сбоем подряд удваивается
const RETRY_MAX = 5 * 60 * 1000;
const PAUSE_MAX = 24 * 3600 * 1000;
const STALE = 3600 * 1000;        // более старое оповещение уже не нужно
const MAX_QUEUE = 100;
const MAX_QUOTE = 3000;           // у Telegram предел сообщения - 4096 символов
const TICK = 500;
const SPARE = 5000;               // запасной таймер: при полной очереди плагина нода отбрасывает срабатывание
const PAIR_TIME = 10 * 60 * 1000;
const PAIR_PAUSE = 3000;          // пауза после неудачного запроса во время привязки
const PAIR_POLL = 10;             // секунд ожидания ответа: дольше 20 нода соединение не держит

/**
 * @typedef {{text: string, url: string}} Button
 * @typedef {{key: string, at: number, ready: number, title: (n: number) => string, lines: string[], quotes: string[],
 *   dropped: boolean, count: number, buttons: Button[], minor: boolean, done?: string}} Item
 * @typedef {{bot: string, botName: string, chat: number, name: string}} Bind
 * @typedef {{ok: boolean, status: number, result: any, retry: number, text: string}} Reply
 */

// ---------- утилиты ----------

/** @param {string} key */
const on = (key) => fpm.settings.get(key) === true;

/** Токен; пусто - не задан или не похож на токен. */
function token() {
  const t = String(fpm.settings.get("token") || "").trim();
  return /^\d{3,20}:[A-Za-z0-9_-]{20,100}$/.test(t) ? t : "";
}

/** Срок наступил. Слишком далёкий срок значит, что часы сервера перевели назад. @param {number} at @param {number} max */
function due(at, max) {
  const left = at - Date.now();
  return left <= 0 || left > max;
}

/** Обрезает по символам, а не по половинам эмодзи. @param {string} s @param {number} n */
function cut(s, n) {
  if (s.length <= n) return s;
  let out = s.slice(0, n - 1);
  if (/[\uD800-\uDBFF]$/.test(out)) out = out.slice(0, -1);
  return out + "…";
}

/** Убирает управляющие знаки и знаки смены направления текста: ими подделывают вид сообщения. @param {unknown} s */
function clean(s) {
  return String(s === undefined || s === null ? "" : s).replace(/\r\n?/g, "\n").replace(/\t/g, " ")
    .replace(/[\u0000-\u0009\u000B-\u001F\u007F-\u009F\u00AD\u061C\u200B\u200E\u200F\u2028-\u202E\u2060-\u2069\u2800\u3164\uFEFF]/g, "")
    .replace(/\n{3,}/g, "\n\n").trim();
}

/** Одна короткая строка. @param {unknown} s @param {number} n */
const line = (s, n) => cut(clean(s).replace(/\s+/g, " "), n);

/** setTimeout с запасным таймером на случай, если срабатывание основного потеряется. @param {() => void} fn @param {number} ms */
function later(fn, ms) {
  let done = false;
  const run = () => {
    if (done) return;
    done = true;
    clearTimeout(main);
    clearTimeout(spare);
    fn();
  };
  const main = setTimeout(run, ms), spare = setTimeout(run, ms + SPARE);
}

/** @param {number} ms @returns {Promise<void>} */
const sleep = (ms) => new Promise((resolve) => { later(resolve, ms); });

// ---------- Telegram ----------

/** Запрос к Telegram. Исключений не бросает; status 0 - ответа от Telegram нет. @param {string} tok @param {string} method @param {object} params @param {number} [timeout] @returns {Promise<Reply>} */
async function call(tok, method, params, timeout) {
  try {
    const res = await fpm.http.fetch(API + "/bot" + tok + "/" + method, {
      method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(params), timeout: timeout || 15000,
    });
    let b = null;
    try { b = res.json(); } catch (e) { /* не JSON: ответил не Telegram */ }
    if (!b || typeof b !== "object") return { ok: false, status: 0, result: null, retry: 0, text: "непонятный ответ, HTTP " + res.status };
    const retry = Number(b.parameters && b.parameters.retry_after) || 0;
    return { ok: b.ok === true, status: res.status, result: b.result, retry: retry, text: line(b.description, 200) };
  } catch (e) {
    return { ok: false, status: 0, result: null, retry: 0, text: line(e instanceof Error ? e.message : e, 200) };
  }
}

/** Отказ, который сам не пройдёт; пусто - можно повторить. @param {Reply} r */
function fatal(r) {
  if (r.status === 401 || r.status === 404) return "Telegram не принял токен бота: проверьте его в настройках плагина";
  if (r.status === 403) return "Бот заблокирован в Telegram: разблокируйте его и отправьте проверочное сообщение";
  if (r.status === 400 && /chat not found/i.test(r.text)) return "Telegram не нашёл чат: привяжите его заново";
  return "";
}

// ---------- привязка чата ----------

/** @type {{code: string, until: number, botName: string} | null} */
let pairing = null;
let pairError = "";

/** Привязка действует только для того бота, которому отправили код. @returns {Bind | null} */
function target() {
  const b = fpm.storage.get("bind"), t = token();
  return b && typeof b === "object" && t && b.bot === t.split(":")[0] && typeof b.chat === "number" ? b : null;
}

function newCode() {
  const abc = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"; // без похожих знаков
  let s = "";
  for (let i = 0; i < 8; i++) s += abc.charAt(Math.floor(Math.random() * abc.length)); // генератор ноды непредсказуем
  return s;
}

async function pair() {
  const tok = token();
  const p = pairing = { code: newCode(), until: Date.now() + PAIR_TIME, botName: "" };
  pairError = "";
  const active = () => pairing === p;
  /** @param {string} text */
  const stop = (text) => {
    pairing = null;
    pairError = text;
    fpm.ui.refresh("main");
  };
  const me = await call(tok, "getMe", {});
  if (!active()) return;
  if (!me.ok || !me.result) return stop(fatal(me) || "Telegram недоступен с сервера: " + me.text);
  p.botName = line(me.result.username, 64);
  fpm.ui.refresh("main");

  let offset = -1; // старые сообщения бота не нужны
  let conflicts = 0;
  while (active()) {
    if (due(p.until, PAIR_TIME)) return stop("Код не пришёл за 10 минут. Привяжите чат ещё раз");
    const r = await call(tok, "getUpdates", { offset: offset, timeout: PAIR_POLL, limit: 10, allowed_updates: ["message"] }, (PAIR_POLL + 8) * 1000);
    if (!active()) return;
    if (!r.ok || !Array.isArray(r.result)) {
      const bad = fatal(r);
      if (bad) return stop(bad);
      // Прежний запрос ещё не закончился, либо сообщения этого бота забирает другая программа.
      if (r.status === 409 && ++conflicts >= 5) return stop("Этого бота уже использует другая программа. Создайте в @BotFather отдельного бота");
      await sleep(r.retry > 0 ? Math.min(r.retry * 1000, PAIR_TIME) : PAIR_PAUSE);
      continue;
    }
    if (offset < 0) offset = 0; // старые сообщения пропущены, дальше нужны все
    for (const u of r.result) {
      if (!u || typeof u.update_id !== "number") continue;
      offset = u.update_id + 1;
      const m = u.message;
      if (!m || !m.chat || m.chat.type !== "private" || typeof m.chat.id !== "number" || typeof m.text !== "string") continue;
      if (m.text.trim().replace(/^\/start\s+/, "").toUpperCase() !== p.code) continue;
      const from = m.from || {};
      try {
        fpm.storage.set("bind", { bot: tok.split(":")[0], botName: p.botName, chat: m.chat.id, name: line(from.username ? "@" + from.username : from.first_name, 64) || "без имени" });
      } catch (e) {
        return stop("Не удалось сохранить привязку");
      }
      halted = "";
      clearQueue();
      fpm.log.info("чат Telegram привязан");
      push({ title: () => "Чат привязан", lines: ["Сюда будут приходить оповещения FunPay Manager."] });
      tellFails();
      return stop("");
    }
    await sleep(SEND_GAP / 2); // на случай, если Telegram отвечает сразу
  }
}

// ---------- очередь ----------

/** @type {Item[]} */
let queue = [];
let busy = false;
let nextAt = 0;    // раньше не отправлять
let pause = 0;     // длина этой паузы
let fails = 0;     // сбоев подряд
let halted = "";   // почему отправка остановлена до действий пользователя
let lastError = "";
let sent = 0;
let lost = 0;
let sentAt = 0;
let ticking = false;
let tickAt = 0;
/** Недавние оповещения чатов: ключ -> время отправки. @type {Record<string, number[]>} */
const recent = {};

/** Очищает очередь. О текущих сбоях следующий чат должен узнать заново. */
function clearQueue() {
  queue = [];
  Object.keys(failed).forEach((acc) => { failed[acc].told = ""; });
}

/** Ставит оповещение в очередь; false - отправлять некуда. @param {{title: (n: number) => string, key?: string, lines?: string[], quote?: string, buttons?: Button[], minor?: boolean, done?: string}} o */
function push(o) {
  if (!target()) return false;
  const now = Date.now(), key = o.key || "";
  const same = key ? queue.find((x) => x.key === key) : undefined;
  if (same) {
    same.count++;
    same.at = now; // свежее сообщение не должно устареть вместе с давним
    if (o.quote) same.quotes.push(o.quote);
    while (same.quotes.length > 1 && same.quotes.join("\n").length > MAX_QUOTE) { // последние сообщения важнее первых
      same.quotes.shift();
      same.dropped = true;
    }
    tick();
    return true;
  }
  const often = key && (recent[key] || []).filter((t) => !due(t + BUSY_TIME, BUSY_TIME)).length >= BUSY_COUNT;
  queue.push({
    key: key, at: now, ready: key ? now + (often ? GLUE_BUSY : GLUE) : now, title: o.title, lines: (o.lines || []).filter((s) => s),
    quotes: o.quote ? [o.quote] : [], dropped: false, count: 1, buttons: o.buttons || [], minor: o.minor === true, done: o.done,
  });
  if (queue.length > MAX_QUEUE) { // заказы и сбои важнее сообщений
    const i = queue.findIndex((x) => x.minor);
    queue.splice(Math.max(i, 0), 1);
    lost++;
  }
  tick();
  return true;
}

/** @param {Item} it @param {number} chat */
function payload(it, chat) {
  const title = it.title(it.count);
  const entities = [{ type: "bold", offset: 0, length: title.length }];
  let text = [title].concat(it.lines).join("\n");
  const quote = cut((it.dropped ? "…\n" : "") + it.quotes.join("\n"), MAX_QUOTE);
  if (quote) {
    entities.push({ type: "blockquote", offset: text.length + 1, length: quote.length });
    text += "\n" + quote;
  }
  /** @type {Record<string, any>} */
  const p = { chat_id: chat, text: text, entities: entities, link_preview_options: { is_disabled: true } };
  if (it.buttons.length) p.reply_markup = { inline_keyboard: it.buttons.map((b) => [b]) };
  return p;
}

async function send() {
  const to = target();
  if (busy || halted || !to || !due(nextAt, pause)) return;
  const time = Date.now();
  queue.forEach((x) => { x.at = Math.min(x.at, time); }); // часы могли перевести назад
  const fresh = queue.filter((x) => time - x.at <= STALE);
  if (fresh.length < queue.length) {
    lost += queue.length - fresh.length;
    fpm.log.warn("не доставлено в Telegram за час, отброшено оповещений: " + (queue.length - fresh.length));
    queue = fresh;
  }
  let i = queue.findIndex((x) => !x.minor && due(x.ready, GLUE_BUSY)); // заказы и сбои не ждут накопившихся сообщений
  if (i < 0) i = queue.findIndex((x) => due(x.ready, GLUE_BUSY));
  if (i < 0) return;
  const it = queue.splice(i, 1)[0];
  busy = true;
  const r = await call(token(), "sendMessage", payload(it, to.chat));
  busy = false;
  const now = target();
  if (!now || now.chat !== to.chat || now.bot !== to.bot) return; // за это время чат отвязали или сменили
  /** @param {number} ms */
  const wait = (ms) => { pause = Math.min(ms, PAUSE_MAX); nextAt = Date.now() + pause; };
  if (r.ok) {
    sent++;
    sentAt = Date.now();
    fails = 0;
    lastError = "";
    remember(it.key);
    wait(SEND_GAP);
    if (it.done) fpm.ui.notify(it.done);
    fpm.ui.refresh("main");
    return;
  }
  const bad = fatal(r);
  if (bad) {
    queue.unshift(it);
    halted = bad;
    fpm.log.error(bad);
    fpm.ui.notify(bad);
  } else if (r.status === 429) {
    queue.unshift(it);
    wait((r.retry > 0 ? r.retry + 1 : 30) * 1000);
    lastError = "Telegram просит отправлять реже, оповещения придут позже";
  } else if (r.status >= 400 && r.status < 500) { // повтор не поможет
    lost++;
    wait(SEND_GAP);
    lastError = "Telegram не принял оповещение: " + r.text;
    fpm.log.error(lastError);
  } else {
    queue.unshift(it);
    lastError = "Telegram недоступен, оповещения ждут отправки: " + r.text;
    if (fails === 0) fpm.log.warn(lastError);
    wait(Math.min(RETRY_FIRST * Math.pow(2, Math.min(fails, 10)), RETRY_MAX));
    fails++;
  }
  fpm.ui.refresh("main");
}

/** @param {string} key */
function remember(key) {
  if (!key) return;
  const keys = Object.keys(recent);
  if (keys.length > 300) keys.forEach((k) => { if (recent[k].every((t) => due(t + BUSY_TIME, BUSY_TIME))) delete recent[k]; });
  recent[key] = (recent[key] || []).concat(Date.now()).slice(-BUSY_COUNT);
}

/** Один таймер на всё: число таймеров у плагина ограничено. */
function tick() {
  if (ticking && !due(tickAt + 3 * SPARE, 3 * SPARE)) return; // дольше - потеряны оба таймера, начинаем заново
  const work = (queue.length > 0 && !halted && target() !== null) || Object.keys(orders).some((a) => orders[a].waiting.length > 0) ||
    Object.keys(failed).some((a) => failed[a].due > 0);
  if (!work) return;
  ticking = true;
  tickAt = Date.now();
  later(() => {
    ticking = false;
    try {
      expireOrders();
      expireFails();
      send().catch((e) => { busy = false; fpm.log.error("отправка:", String(e)); }).then(tick); // неудачное снова в очереди
    } finally {
      tick();
    }
  }, TICK);
}

// ---------- заказы ----------

// Покупка приходит двумя событиями: растёт счётчик продаж и появляется системное сообщение об оплате. Оповещение одно.
/** @type {Record<string, {name: string, waiting: {due: number, sales: number}[], told: number[], counted: number[]}>} */
const orders = {};

const PAID = /^(?:Покупатель|The buyer)\s+(\S+)\s+(?:оплатил заказ|has paid for order)\s+#([A-Za-z0-9]{6,12})\.?\s*([\s\S]*)$/i;

/** @param {string} acc @param {string} name */
function orderOf(acc, name) {
  const o = orders[acc] || (orders[acc] = { name: name, waiting: [], told: [], counted: [] });
  o.name = name || o.name;
  return o;
}

/** Забирает самую старую отметку не старше ttl. @param {number[]} list @param {number} ttl */
function take(list, ttl) {
  while (list.length && due(list[0] + ttl, ttl)) list.shift();
  return list.shift() !== undefined;
}

/** @param {string} name */
const accountLine = (name) => (name ? "Аккаунт: " + line(name, 64) : "");

function expireOrders() {
  Object.keys(orders).forEach((acc) => {
    const o = orders[acc];
    while (o.waiting.length && due(o.waiting[0].due, ORDER_WAIT)) {
      const w = o.waiting.shift();
      o.counted = o.counted.concat(Date.now()).slice(-20);
      if (w && on("orders")) {
        push({ title: () => "Новый заказ", lines: [accountLine(o.name), "Активных продаж: " + w.sales],
          buttons: [{ text: "Открыть продажи", url: "https://funpay.com/orders/trade" }] });
      }
    }
  });
}

fpm.on("order", (ev) => {
  const o = orderOf(ev.accountId, ev.accountName);
  if (take(o.told, ORDER_WAIT) || o.waiting.length >= 20) return;
  o.waiting.push({ due: Date.now() + ORDER_WAIT, sales: Number(ev.data.activeSales) || 0 });
  tick();
});

/** @param {FpmEvent<"message">} ev @param {RegExpExecArray} m */
function paid(ev, m) {
  const o = orderOf(ev.accountId, ev.accountName);
  if (o.waiting.length) o.waiting.shift();
  else if (take(o.counted, ORDER_LATE)) return; // об этой покупке уже сообщили по счётчику
  else o.told = o.told.concat(Date.now()).slice(-20);
  if (!on("orders")) return;
  // «Лот. Имя, не забудьте потом нажать кнопку…»: напоминание покупателю здесь лишнее
  const at = m[3].lastIndexOf(m[1] + ",");
  const lot = clean(at >= 0 ? m[3].slice(0, at) : m[3]);
  push({
    title: () => "Новый заказ #" + m[2], lines: [accountLine(ev.accountName), "Покупатель: " + line(m[1], 64)], quote: on("hide_text") ? "" : lot,
    buttons: [{ text: "Открыть заказ", url: "https://funpay.com/orders/" + m[2] + "/" }, { text: "Открыть чат", url: chatURL(ev.data.chatId) }],
  });
}

// ---------- сообщения ----------

/** @param {number} id */
const chatURL = (id) => "https://funpay.com/chat/?node=" + Math.trunc(Number(id) || 0);

/** @type {Record<string, boolean>} */
const seen = {};
/** @type {string[]} */
const seenOrder = [];

/** Одно и то же сообщение приложение может прислать дважды. @param {string} key */
function repeated(key) {
  if (seen[key]) return true;
  seen[key] = true;
  seenOrder.push(key);
  if (seenOrder.length > 1000) delete seen[String(seenOrder.shift())];
  return false;
}

fpm.on("message", (ev) => {
  const d = ev.data;
  if (d.isMine || (d.messageId > 0 && repeated(ev.accountId + ":" + d.messageId))) return;
  if (d.system === true) { // такой же текст, набранный покупателем, сюда не попадёт
    const m = PAID.exec(d.text.trim());
    if (m && m[1].toLowerCase() !== String(ev.username || "").toLowerCase()) return paid(ev, m); // иначе покупатель - вы сами
  }
  if (!on("messages")) return;
  const who = line(d.author, 64) || "покупателя";
  const n = d.system === true ? Number(d.stars) : 0; // оценка из отзыва; ноды до 0.2.7 её не присылают
  const stars = n >= 1 && n <= 5 ? "\n" + "★★★★★☆☆☆☆☆".slice(5 - n, 10 - n) + " (" + n + " из 5)" : "";
  push({
    key: [ev.accountId, d.chatId, d.system === true ? "" : "от " + who].join(":"), minor: true,
    title: d.system === true ? (n) => "Уведомление FunPay" + (n > 1 ? " (" + n + ")" : "")
      : (n) => (n > 1 ? "Сообщения от " + who + " (" + n + ")" : "Сообщение от " + who),
    lines: [accountLine(ev.accountName)],
    quote: on("hide_text") ? "" : (cut(clean(d.text), MAX_QUOTE) || "Картинка или сообщение без текста") + stars,
    buttons: [{ text: "Открыть чат", url: chatURL(d.chatId) }],
  });
});

try {
  fpm.on("plugin_notify", (ev) => {
    if (!on("plugins")) return;
    const id = line(ev.data.pluginId, 64), hide = on("hide_text"); // в уведомлении может быть и текст покупателя
    push({ key: "plugin:" + id, title: () => "Плагин " + id, lines: [hide ? "Новое уведомление, текст скрыт" : ""], quote: hide ? "" : clean(ev.data.text) });
  });
} catch (e) { // к ноде вернули прежнюю версию: остальные оповещения работают и на ней
  fpm.log.warn("уведомления других плагинов недоступны: обновите ноду");
}

// ---------- сбои ----------

/** Текущие сбои аккаунтов. told - о каком состоянии пользователь знает; due - когда сообщить. @type {Record<string, {name: string, state: string, error: string, told: string, due: number}>} */
const failed = {};

/** @param {string} acc */
function tellFail(acc) {
  const f = failed[acc];
  f.due = 0;
  if (on("failures") && push({ title: () => "Сбой подключения", lines: [accountLine(f.name), f.error || "Нет связи с FunPay"] })) f.told = f.state;
}

/** Сообщает о сбоях, которые начались, когда отправлять было некуда. */
function tellFails() {
  Object.keys(failed).forEach((acc) => { if (!failed[acc].told && !failed[acc].due) tellFail(acc); });
}

function expireFails() {
  Object.keys(failed).forEach((acc) => { if (failed[acc].due > 0 && due(failed[acc].due, FAIL_WAIT)) tellFail(acc); });
}

fpm.on("account_status", (ev) => {
  const acc = ev.accountId, st = ev.data.state;
  const f = failed[acc];
  if (st === "online" || st === "disabled") {
    if (f && f.told && st === "online" && on("failures")) push({ title: () => "Связь восстановлена", lines: [accountLine(ev.accountName)] });
    delete failed[acc];
    if (st === "disabled") delete orders[acc];
    return;
  }
  if (st !== "error" && st !== "unauthorized") return;
  const cur = f || (failed[acc] = { name: "", state: "", error: "", told: "", due: 0 });
  cur.name = ev.accountName;
  cur.state = st;
  cur.error = line(ev.data.error, 300);
  if (st === "unauthorized") { // само не пройдёт, нужен новый ключ
    if (cur.told !== st) tellFail(acc);
  } else if (!cur.told && !cur.due) {
    cur.due = Date.now() + FAIL_WAIT;
    tick();
  }
});

// ---------- вкладка ----------

/** @param {number} at */
function ago(at) {
  const min = Math.floor(Math.max(0, Date.now() - at) / 60000);
  return min < 1 ? "только что" : min < 60 ? min + " мин назад" : Math.floor(min / 60) + " ч назад";
}

fpm.ui.registerTab({
  id: "main",
  title: "Telegram",
  render: () => {
    /** @type {FpmUINode[]} */
    const out = [];
    /** @param {string} s */
    const text = (s) => { out.push({ type: "text", text: s }); };
    const to = target();
    if (!token()) {
      text(fpm.settings.get("token") ? "Сохранённый токен не похож на токен бота. Скопируйте его из @BotFather целиком." : "Чтобы получать оповещения, нужен свой бот. Это бесплатно и займёт пару минут.");
      text("1. Откройте в Telegram @BotFather, отправьте ему /newbot и ответьте на вопросы. В конце он пришлёт токен.");
      text("2. Вставьте токен в настройки этого плагина: «Плагины» → «Оповещения в Telegram» → «Настройки».");
      text("3. Вернитесь на эту вкладку и привяжите чат.");
      return { type: "column", children: out };
    }
    if (pairing) {
      if (!pairing.botName) text("Проверяем бота…");
      else {
        text("Откройте в Telegram бота @" + pairing.botName + ", нажмите «Старт» и отправьте ему этот код:");
        out.push({ type: "heading", level: 2, text: pairing.code });
        text("Код действует 10 минут. Никому его не показывайте: оповещения будут приходить тому, кто отправит код.");
      }
      out.push({ type: "button", id: "cancel", label: "Отменить привязку" });
      return { type: "column", children: out };
    }
    if (pairError) text(pairError + ".");
    if (!to) {
      text("Токен сохранён. Осталось привязать чат, в который придут оповещения.");
      out.push({ type: "button", id: "pair", label: "Привязать чат" });
      return { type: "column", children: out };
    }
    text("Оповещения приходят в чат " + to.name + " от бота @" + to.botName + ".");
    if (halted) text("Отправка остановлена. " + halted + ".");
    else if (lastError) text(lastError + ".");
    text("С запуска плагина отправлено: " + sent + (sentAt ? " (последнее " + ago(sentAt) + ")" : "") + ", ждут отправки: " + queue.length + (lost ? ", не доставлено: " + lost : "") + ".");
    out.push({ type: "row", children: [
      { type: "button", id: "test", label: "Отправить проверочное" },
      { type: "button", id: "pair", label: "Привязать другой чат" },
      { type: "button", id: "unbind", label: "Отвязать чат" },
    ] });
    return { type: "column", children: out };
  },
});

fpm.ui.onAction((a) => {
  if (a.actionId === "pair" && token() && !pairing) {
    pair().catch((e) => {
      pairing = null;
      pairError = "Не удалось привязать чат";
      fpm.log.error("привязка:", String(e));
      fpm.ui.refresh("main");
    });
  } else if (a.actionId === "cancel") {
    pairing = null;
  } else if (a.actionId === "unbind") {
    fpm.storage.delete("bind");
    clearQueue();
    halted = lastError = pairError = "";
  } else if (a.actionId === "test") {
    halted = "";
    nextAt = 0;
    push({ title: () => "Проверка", lines: ["Оповещения FunPay Manager приходят в этот чат."], done: "Проверочное сообщение отправлено в Telegram" });
  }
});

let lastToken = token();
fpm.onSettingsChanged(() => {
  if (token() !== lastToken) {
    lastToken = token();
    pairing = null; // код отправляли прежнему боту
    halted = lastError = pairError = "";
    nextAt = 0;
  }
  if (!target()) clearQueue();
  tellFails();
  fpm.ui.refresh("main");
  tick();
});
