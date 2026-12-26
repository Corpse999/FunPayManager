// Автоответчик FunPay Manager.
//
// Что делает (в порядке приоритета для каждого входящего сообщения):
//   1. Системные сообщения FunPay о заказах: благодарит в чате за оплату и подтверждение,
//      на отзыв отвечает под самим отзывом своим текстом для каждой оценки (1–5★),
//      если вы ещё не ответили сами.
//   2. Команда вызова продавца (например «!продавец»): отвечает покупателю и показывает уведомление.
//   3. Если вы сами недавно писали в этот чат вручную, молчит (вы ведёте диалог).
//   4. Собирает один ответ из частей: приветствие нового покупателя (а когда вас нет на месте — сообщение об этом
//      вместо приветствия) и ответы по правилам.
//
// Защита от спама: свои и системные сообщения не обрабатываются, одно сообщение не обрабатывается дважды,
// одинаковые ответы в чате не повторяются, есть лимит автоответов на чат и пауза после ручного ответа.
"use strict";

var DAY = 24 * 3600 * 1000;
var STORE_CHATS = "chats";     // { "acc:chat": {a: последняя активность, g: приветствие, w: «нет на месте», c: вызов продавца, r: {правило: время}} }
var STORE_SEEDED = "seeded";   // { accountId: true } — старые чаты отмечены как известные
var STORE_STATS = "stats";
var STORE_HISTORY = "history";
var STORE_NAMES = "usernames"; // { accountId: имя аккаунта на FunPay }
var STORE_REVIEWS = "reviews"; // { accountId:заказ: отзыв, на который ещё не ответили }
var MAX_CHATS = 800;     // лимит значения в storage 256 КБ
var KEEP_MARKS = 30 * DAY; // сколько помнить сработавшие правила и заказы
var MAX_HISTORY = 30;
var CALL_COOLDOWN = 5 * 60 * 1000; // не чаще одного уведомления о вызове продавца на чат
var MAX_SEND = 2000; // длиннее FunPay не принимает
// Ответ уходит не раньше: сообщения одного опроса приходят подряд, и среди них может быть ваш собственный ответ.
var MIN_DELAY = 400;
var SLOW_PAUSE = 10 * 60 * 1000; // на сколько отключается слишком медленное регулярное выражение
var SLOW_PER_MINUTE = 1000;      // сколько мс поиска в минуту разрешено одному выражению
var REGEX_PER_MESSAGE = 2000;    // сколько мс занимают все выражения на одном сообщении: обработчик прерывается через 5 с
var SEND_MAX = 2 * 60 * 1000;    // дольше отправка не длится: следующий ответ чата её больше не ждёт
var STALE = 10 * 60 * 1000;      // ответ, который настолько опоздал, уже не нужен

// Паузы между попытками ответить на отзыв: уведомление о нём приходит один раз, а сайт может не ответить
// или показать отзыв на странице заказа не сразу.
var REVIEW_RETRY = [15000, 60000, 180000, 600000, 1800000];
var REVIEW_MAX_WAIT = 1800000; // дольше самой длинной паузы не ждём, даже если часы перевели назад
var REVIEW_BUSY = 4 * 60 * 1000;   // дольше попытка (три запроса) не длится
var REVIEW_OFFLINE = 5 * 60 * 1000; // пауза, пока аккаунт не подключён; его подключение её прерывает
var REVIEW_LIMITED = 60000;        // пауза, если нода отклонила запрос из-за частоты
var REVIEW_MAX_AGE = 7 * DAY;      // сколько ждать подключения, не расходуя попытки
var MAX_REVIEWS = 200; // сколько отзывов могут ждать ответа одновременно

// ---------- утилиты ----------

function num(key, def, min, max) {
  var v = Number(fpm.settings.get(key));
  if (!isFinite(v)) v = def;
  if (v < min) v = min;
  if (v > max) v = max;
  return v;
}

function str(key) {
  var v = fpm.settings.get(key);
  return v === undefined || v === null ? "" : String(v);
}

function bool(key) {
  return fpm.settings.get(key) === true;
}

function norm(s) {
  return String(s || "").toLowerCase().replace(/ё/g, "е").replace(/\s+/g, " ").trim();
}

function splitList(s) {
  return String(s || "").split(",").map(function (x) { return x.trim(); }).filter(function (x) { return x; });
}

function fill(tpl, vars) {
  return String(tpl).replace(/\{(buyer|order|lot|stars)\}/g, function (_, k) { return vars[k] || ""; }).trim();
}

// Короткий стабильный id правила: кулдаун не сбрасывается, если поменять только текст ответа.
function hashId(s) {
  var h = 5381;
  for (var i = 0; i < s.length; i++) h = ((h << 5) + h + s.charCodeAt(i)) | 0;
  return "k" + (h >>> 0).toString(36);
}

// Летнее время в Европе: с последнего воскресенья марта до последнего воскресенья октября, 01:00 UTC.
function euSummer(ms) {
  var y = new Date(ms).getUTCFullYear();
  var lastSunday = function (month) { // в марте и октябре 31 день
    var d = new Date(Date.UTC(y, month, 31, 1));
    return d.getTime() - d.getUTCDay() * DAY;
  };
  return ms >= lastSunday(2) && ms < lastSunday(9);
}

// Дата в часовом поясе из настроек; читать её нужно через getUTC*. Базы поясов на сервере нет, поэтому пояс задан
// смещением в часах, «eu» — с переходом на летнее время. Любое другое значение — время сервера.
function zoned(ms) {
  var m = /^([+-]\d{1,2})(eu)?$/.exec(str("timezone"));
  var min = m ? Number(m[1]) * 60 + (m[2] && euSummer(ms) ? 60 : 0) : -new Date(ms).getTimezoneOffset();
  return new Date(ms + min * 60 * 1000);
}

function two(n) {
  return (n < 10 ? "0" : "") + n;
}

function fmtClock(ms) {
  var d = zoned(ms);
  return two(d.getUTCHours()) + ":" + two(d.getUTCMinutes());
}

function fmtTime(ms) {
  var d = zoned(ms);
  return two(d.getUTCDate()) + "." + two(d.getUTCMonth() + 1) + " " + fmtClock(ms);
}

function isWordChar(ch) {
  return /[a-zа-я0-9_]/.test(ch);
}

// kw совпадает с началом слова в text (оба нормализованы): «цен» найдёт «цена», но не «уценка».
function hasWordPrefix(text, kw) {
  var from = 0;
  for (;;) {
    var i = text.indexOf(kw, from);
    if (i < 0) return false;
    if (i === 0 || !isWordChar(text.charAt(i - 1))) return true;
    from = i + 1;
  }
}

function load(key, def) {
  var v = fpm.storage.get(key);
  return v && typeof v === "object" ? v : def;
}

// ---------- состояние ----------

var chats = load(STORE_CHATS, {});
var seeded = load(STORE_SEEDED, {});
var names = load(STORE_NAMES, {});
var reviews = load(STORE_REVIEWS, {}); // ждут ответа: {acc, chat, buyer, order, tries, since, at, off}; at — время следующей попытки, off — аккаунт не подключён
var onlineAt = {};      // accountId -> когда аккаунт подключился
var accState = {};      // accountId -> последнее известное состояние аккаунта
var reviewBusy = 0;     // время начала текущей попытки
var reviewTimer = null;
var seen = {};          // messageId -> true, защита от повторной обработки
var seenOrder = [];
var manualAt = {};      // chatKey -> время последнего ручного сообщения
var manualId = {};      // chatKey -> его messageId (на сайте они растут)
var outbox = {};        // chatKey -> {jobs: [{question, wait, run, cancel}], busy} — ответы, ждущие отправки; busy — время начала текущей
var botSent = {};       // chatKey -> [{t: нормализованный текст, at}] — наши недавние ответы
var recent = {};        // chatKey -> [{at, soft}] — автоответы за последние 10 минут; soft — ещё не отправлен
var seeding = {};
var saveTimer = null;
var lastTest = null;

function chatState(key) {
  var c = chats[key];
  if (!c) c = chats[key] = { a: 0, g: 0, w: 0, r: {} };
  if (!c.r) c.r = {};
  return c;
}

function prune(limit) {
  var now = Date.now();
  var keys = Object.keys(chats);
  keys.forEach(function (k) {
    var r = chats[k].r || {};
    Object.keys(r).forEach(function (id) { if (now - r[id] > KEEP_MARKS) delete r[id]; });
  });
  if (keys.length <= limit) return;
  keys.sort(function (x, y) { return (chats[x].a || 0) - (chats[y].a || 0); });
  for (var i = 0; i < keys.length - limit; i++) delete chats[keys[i]];
}

function saveNow() {
  saveTimer = null;
  var limit = MAX_CHATS;
  for (var attempt = 0; attempt < 3; attempt++) {
    prune(limit);
    try {
      fpm.storage.set(STORE_CHATS, chats);
      return;
    } catch (e) {
      if (attempt === 2) fpm.log.error("не удалось сохранить состояние чатов:", String(e));
      limit = Math.floor(Math.min(limit, Object.keys(chats).length) / 2); // не влезло в лимит: забываем самые старые
    }
  }
}

function save() {
  if (saveTimer !== null) return;
  try {
    saveTimer = setTimeout(saveNow, 1500);
  } catch (e) {
    saveNow();
  }
}

function markSeen(acc, id) {
  if (!id) return false;
  var k = acc + ":" + id;
  if (seen[k]) return true;
  seen[k] = true;
  seenOrder.push(k);
  if (seenOrder.length > 1000) delete seen[seenOrder.shift()];
  return false;
}

function bump(kind) {
  var s = load(STORE_STATS, {});
  s[kind] = (s[kind] || 0) + 1;
  s.lastAt = Date.now();
  try { fpm.storage.set(STORE_STATS, s); } catch (e) { /* статистика не критична */ }
}

function addHistory(entry) {
  var h = fpm.storage.get(STORE_HISTORY);
  if (!Array.isArray(h)) h = [];
  h.unshift(entry);
  if (h.length > MAX_HISTORY) h.length = MAX_HISTORY;
  try { fpm.storage.set(STORE_HISTORY, h); } catch (e) { /* история не критична */ }
}

// ---------- аккаунты ----------

function accountAllowed(accountId) {
  var list = splitList(str("accounts")).map(norm);
  if (list.length === 0) return true;
  if (list.indexOf(norm(accountId)) >= 0) return true;
  var accs = [];
  try { accs = fpm.accounts.list() || []; } catch (e) { return false; }
  for (var i = 0; i < accs.length; i++) {
    if (accs[i].id === accountId && list.indexOf(norm(accs[i].name)) >= 0) return true;
  }
  return false;
}

// Отмечает все текущие чаты аккаунта как известные, чтобы не приветствовать старых покупателей.
function seedAccount(accountId) {
  if (seeded[accountId] || seeding[accountId] || bool("greet_old_chats")) return;
  seeding[accountId] = true;
  fpm.chats.list(accountId).then(function (list) {
    var now = Date.now();
    (list || []).forEach(function (ch) {
      if (!ch || !ch.id) return;
      var c = chatState(accountId + ":" + ch.id);
      if (!c.a) c.a = now;
    });
    seeded[accountId] = true;
    fpm.storage.set(STORE_SEEDED, seeded);
    save();
    seeding[accountId] = false;
    fpm.log.info("известных чатов отмечено: " + (list || []).length + " (аккаунт " + accountId + ")");
  }, function () {
    seeding[accountId] = false; // аккаунт ещё не подключён: попробуем при следующем событии
  });
}

// ---------- правила ----------

var rulesCache = { src: null, list: [] };

// Делит левую часть правила по запятым, не разрезая /регулярные выражения/ (в них запятая допустима).
function splitKeys(left) {
  var out = [], i = 0;
  while (i < left.length) {
    while (i < left.length && /[\s,]/.test(left.charAt(i))) i++;
    if (i >= left.length) break;
    var j;
    if (left.charAt(i) === "/") {
      j = i + 1;
      while (j < left.length && left.charAt(j) !== "/") j += left.charAt(j) === "\\" ? 2 : 1;
      j++; // закрывающий «/»
      while (j < left.length && /[a-z]/.test(left.charAt(j))) j++;
      if (j > left.length || (j < left.length && !/[\s,]/.test(left.charAt(j)))) {
        j = left.indexOf(",", i); // не похоже на regex: берём до запятой как обычное слово
        if (j < 0) j = left.length;
      }
    } else {
      j = left.indexOf(",", i);
      if (j < 0) j = left.length;
    }
    var tok = left.slice(i, j).trim();
    if (tok) out.push(tok);
    i = j;
  }
  return out;
}

function parseRules() {
  var src = str("rules");
  if (rulesCache.src === src) return rulesCache.list;
  var list = [];
  src.split(/\r?\n/).forEach(function (line, n) {
    line = line.trim();
    if (!line || line.charAt(0) === "#") return;
    var p = line.indexOf("=>");
    if (p < 0) {
      fpm.log.warn("правило в строке " + (n + 1) + " без «=>», пропущено");
      return;
    }
    var left = line.slice(0, p).trim();
    var reply = line.slice(p + 2).trim().replace(/\\n/g, "\n");
    if (!left || !reply) {
      fpm.log.warn("правило в строке " + (n + 1) + " без слов или ответа, пропущено");
      return;
    }
    var matchers = [];
    splitKeys(left).forEach(function (k) {
      var m = /^\/(.+)\/([a-z]*)$/.exec(k);
      if (m) {
        try {
          // всегда без учёта регистра; g и y убираем, чтобы test() не зависел от lastIndex
          matchers.push({ re: new RegExp(m[1], m[2].replace(/[gyi]/g, "") + "i") });
        } catch (e) {
          fpm.log.warn("строка " + (n + 1) + ": некорректное регулярное выражение " + k);
        }
      } else if (k.charAt(0) === "/") {
        fpm.log.warn("строка " + (n + 1) + ": регулярное выражение без закрывающего «/»: " + k);
      } else {
        var w = norm(k);
        if (w) matchers.push({ word: w });
      }
    });
    if (matchers.length) list.push({ id: hashId(norm(left)), label: left, matchers: matchers, reply: reply });
  });
  rulesCache = { src: src, list: list };
  return list;
}

// testRegex не даёт выражению занять плагин: текст пишет покупатель, и на тяжёлом выражении поиск идёт очень долго.
// Приложение прерывает поиск через секунду, а выражение, которое тратит больше секунды в минуту, отключается.
function testRegex(m, raw, label) {
  var start = Date.now();
  if (m.slowUntil && start < m.slowUntil) return false;
  if (!m.since || start - m.since > 60 * 1000) { m.since = start; m.spent = 0; }
  var hit = false, stopped = false;
  try {
    hit = m.re.test(raw);
  } catch (e) {
    stopped = true;
  }
  m.spent += Date.now() - start;
  if (stopped || m.spent > SLOW_PER_MINUTE) {
    m.slowUntil = Date.now() + SLOW_PAUSE;
    fpm.log.warn("правило «" + label + "»: регулярное выражение слишком медленное и отключено на 10 минут, упростите его");
  }
  return hit;
}

function matchRules(text) {
  var t = norm(text);
  var raw = String(text || "");
  var out = [];
  var spent = 0;
  var rules = parseRules();
  for (var i = 0; i < rules.length; i++) {
    var r = rules[i];
    for (var j = 0; j < r.matchers.length; j++) {
      var m = r.matchers[j], hit = false;
      if (m.re) {
        if (spent >= REGEX_PER_MESSAGE) continue; // остальные выражения проверим на следующем сообщении
        var start = Date.now();
        hit = testRegex(m, raw, r.label);
        spent += Date.now() - start;
      } else {
        hit = hasWordPrefix(t, m.word);
      }
      if (hit) {
        out.push(r);
        break;
      }
    }
  }
  return out;
}

// ---------- системные сообщения FunPay ----------

var ORDER_ID = "#([A-Za-z0-9]{6,12})";
var SYS = [
  { kind: "paid", re: new RegExp("^(?:Покупатель|The buyer)\\s+(\\S+)\\s+(?:оплатил заказ|has paid for order)\\s+" + ORDER_ID + "\\.?\\s*([\\s\\S]*)$", "i") },
  { kind: "confirmed", re: new RegExp("^(?:Покупатель|The buyer)\\s+(\\S+)\\s+(?:подтвердил успешное выполнение заказа|has confirmed that order)\\s+" + ORDER_ID, "i") },
  { kind: "review", re: new RegExp("^(?:Покупатель|The buyer)\\s+(\\S+)\\s+(?:написал отзыв к заказу|has given feedback to the order)\\s+" + ORDER_ID, "i") }
];
// Любое другое уведомление FunPay о заказе (возврат, изменение отзыва, арбитраж и т. п.).
var SYS_GENERIC = /^(?:Покупатель|Продавец|Администратор|The buyer|The seller|The administrator)\s+\S+\s[\s\S]*#[A-Za-z0-9]{6,12}/i;

function parseSystem(text) {
  var t = String(text || "").trim();
  for (var i = 0; i < SYS.length; i++) {
    var m = SYS[i].re.exec(t);
    if (m) {
      var lot = "";
      if (SYS[i].kind === "paid" && m[3]) {
        // «Лот. Имя, не забудьте потом нажать кнопку …» — хвост с напоминанием отрезаем
        lot = m[3].replace(new RegExp("\\s*" + m[1].replace(/[.*+?^${}()|[\]\\]/g, "\\$&") + ",\\s*(?:не забудьте|do not forget)[\\s\\S]*$", "i"), "").trim();
      }
      return { kind: SYS[i].kind, buyer: m[1], order: m[2], lot: lot };
    }
  }
  if (SYS_GENERIC.test(t)) return { kind: "other" };
  return null;
}

// ---------- рабочие часы ----------

function parseHM(s) {
  var m = /^\s*(\d{1,2})(?::(\d{2}))?\s*$/.exec(s);
  if (!m) return -1;
  var h = Number(m[1]), mi = Number(m[2] || 0);
  if (h > 24 || mi > 59) return -1;
  return h * 60 + mi;
}

function isAway(now) {
  var mode = str("away_mode");
  if (mode === "always") return true;
  if (mode !== "schedule") return false;
  var parts = str("work_hours").split("-");
  var from = parts.length === 2 ? parseHM(parts[0]) : -1;
  var to = parts.length === 2 ? parseHM(parts[1]) : -1;
  if (from < 0 || to < 0 || from === to) return false; // некорректный интервал: считаем, что на месте
  var d = zoned(now);
  var cur = d.getUTCHours() * 60 + d.getUTCMinutes();
  var inside = from < to ? cur >= from && cur < to : cur >= from || cur < to; // поддержка «22:00-06:00»
  return !inside;
}

// ---------- решение, что ответить ----------

// plan возвращает {parts: [{kind, text, rule?}], reason} без побочных эффектов.
// st — состояние чата; test=true — проверка из вкладки, без учёта пауз и кулдаунов.
function plan(text, author, st, now, opts) {
  var vars = { buyer: author };
  var parts = [];

  var callCmd = norm(str("call_cmd"));
  if (callCmd && norm(text).indexOf(callCmd) === 0) {
    var cr = str("call_reply");
    return { parts: cr ? [{ kind: "call", text: fill(cr, vars) }] : [], call: true };
  }
  if (!opts.test && opts.manual) return { parts: [], reason: "вы недавно писали в этот чат" };

  var away = isAway(now);
  // в нерабочее время вместо приветствия уходит сообщение об отсутствии: «отвечу в ближайшее время» было бы неправдой
  if (!away && bool("greet_enabled") && str("greet_text") && (opts.test || opts.canGreet)) {
    var days = num("greet_days", 14, 0, 3650);
    if (opts.test || !st.a || now - st.a > days * DAY) {
      parts.push({ kind: "greet", text: fill(str("greet_text"), vars) });
    }
  }

  if (away && str("away_text")) {
    var awayCd = num("away_cooldown_h", 6, 0, 720) * 3600 * 1000;
    if (opts.test || !st.w || now - st.w >= awayCd) {
      parts.push({ kind: "away", text: fill(str("away_text"), vars) });
    }
  }

  if (bool("rules_enabled")) {
    var cd = num("rule_cooldown_min", 30, 0, 10080) * 60 * 1000;
    var max = num("max_rules_per_message", 2, 1, 10);
    var matched = matchRules(text);
    for (var i = 0; i < matched.length && parts.filter(function (p) { return p.kind === "rule"; }).length < max; i++) {
      var r = matched[i];
      var last = st.r[r.id];
      if (!opts.test && last && now - last < cd) continue;
      parts.push({ kind: "rule", text: fill(r.reply, vars), rule: r.id, label: r.label });
    }
  }
  return { parts: parts, reason: parts.length ? "" : "ни одно условие не подошло" };
}

// ---------- отправка ----------

function rememberSent(key, text) {
  var list = (botSent[key] || []).filter(function (x) { return Date.now() - x.at < 10 * 60 * 1000; });
  list.push({ t: norm(text), at: Date.now() });
  botSent[key] = list;
}

// Наше ли это сообщение, отправленное автоответчиком (превью FunPay может обрезать текст).
function isBotEcho(key, text) {
  var t = norm(text);
  var list = botSent[key] || [];
  for (var i = 0; i < list.length; i++) {
    if (Date.now() - list[i].at > 10 * 60 * 1000) continue;
    if (list[i].t === t || (t.length >= 20 && list[i].t.indexOf(t.replace(/(\.\.\.|…)$/, "")) === 0)) return true;
  }
  return false;
}

// Лимит автоответов на чат. Ответ на сообщение (soft) занимает место условно, пока ждёт отправки: если за это время
// пришло уведомление о заказе, последнее место достаётся ему.
function takeSlot(key, soft) {
  var now = Date.now();
  var list = recent[key] = (recent[key] || []).filter(function (x) { return now - x.at < 10 * 60 * 1000; });
  if ((soft ? list.length : sentCount(key)) >= num("chat_limit", 4, 1, 100)) return null;
  var slot = { at: now, soft: soft };
  list.push(slot);
  return slot;
}

function sentCount(key) {
  return (recent[key] || []).filter(function (x) { return !x.soft; }).length;
}

// keepSlot закрепляет условно занятое место; false — его уже заняли уведомления о заказах.
function keepSlot(key, slot) {
  if (!slot.soft) return true;
  if (sentCount(key) >= num("chat_limit", 4, 1, 100)) return false;
  slot.soft = false;
  return true;
}

function freeSlot(key, slot) {
  recent[key] = (recent[key] || []).filter(function (x) { return x !== slot; });
}

function anyReviewTemplate() {
  for (var s = 1; s <= 5; s++) if (str("review_" + s)) return true;
  return false;
}

// cutChars обрезает строку до n символов, не разрывая суррогатные пары (эмодзи).
function cutChars(s, n) {
  var out = "", count = 0;
  for (var i = 0; i < s.length && count < n; i++, count++) {
    var c = s.charCodeAt(i);
    if (c >= 0xD800 && c <= 0xDBFF && i + 1 < s.length) { out += s.charAt(i) + s.charAt(i + 1); i++; } else out += s.charAt(i);
  }
  return out;
}

// Вы недавно писали в этот чат сами: диалог ведёте вы, автоответчик молчит.
function manualPause(key, now) {
  return !!manualAt[key] && now - manualAt[key] < num("manual_pause_min", 30, 0, 1440) * 60 * 1000;
}

// Ответили ли вы сами на сообщение q = {id, at} (ваше сообщение новее). История могла прийти с опозданием,
// поэтому сравниваем номера сообщений, а время — только если номера нет.
function answered(key, q) {
  if (!manualAt[key]) return false;
  return q.id && manualId[key] ? manualId[key] > q.id : manualAt[key] >= q.at;
}

// Ответы одного чата уходят по одному и в том порядке, в котором поставлены.
function later(key, delay, job) {
  var box = outbox[key] = outbox[key] || { jobs: [], busy: 0 };
  job.due = Date.now() + delay;
  box.jobs.push(job);
  var fire = function () { job.ready = true; pump(key); };
  try {
    setTimeout(fire, delay);
  } catch (e) {
    fire(); // кончились таймеры: отправляем без задержки
  }
}

// pump отправляет первый ответ чата, если его задержка прошла, а предыдущий уже отправлен. Срабатывание таймера может
// потеряться (очередь плагина полна), поэтому такой ответ отправит следующий вызов по времени due.
function pump(key) {
  var box = outbox[key], now = Date.now();
  if (!box || (box.busy && now - box.busy < SEND_MAX)) return;
  box.busy = 0;
  while (box.jobs.length) {
    var j = box.jobs[0];
    if (!j.cancelled && j.wait && now - j.due < SEND_MAX) return; // место в очереди занято, но ответ ещё проверяется
    if (!j.cancelled && !j.ready && now < j.due) return; // дождёмся его таймера
    box.jobs.shift();
    if (j.cancelled) continue;
    if (j.wait || now - j.due > STALE) {
      j.cancel();
      continue;
    }
    box.busy = now;
    if (j.run(function () { if (box.busy === now) box.busy = 0; pump(key); })) return;
    box.busy = 0;
  }
  delete outbox[key];
}

// Вы ответили сами: ждущие ответы на более ранние вопросы отменяются сразу, чтобы их отметки и место в лимите
// не помешали ответить на следующий вопрос.
function cancelAnswered(key) {
  if (!outbox[key]) return;
  outbox[key].jobs.forEach(function (j) {
    if (j.cancelled || !j.question || !answered(key, j.question)) return;
    j.cancelled = true;
    j.cancel();
  });
}

// meta.slot — место в лимите чата (takeSlot).
// meta.question = {id, at, call} — ответ на сообщение покупателя: не отправляем, если вы уже ответили сами.
// meta.wait — поставить в очередь, но не отправлять, пока у возвращённого задания не снимут wait (и не вызовут pump).
function send(accountId, chatId, key, text, meta) {
  var cut = cutChars(text, MAX_SEND);
  if (cut !== text) fpm.log.warn("ответ в чат " + chatId + " длиннее " + MAX_SEND + " символов и обрезан: сократите тексты в настройках");
  text = cut;
  var cancel = function () { // ответ не отправлялся: место в лимите свободно
    freeSlot(key, meta.slot);
    if (meta.onFail) meta.onFail();
  };
  var report = function (err) {
    fpm.log.error("не удалось отправить автоответ в чат " + chatId + ":", String(err));
  };
  // run возвращает true, если отправка началась; тогда по её завершении вызывается done
  var job = { question: meta.question, wait: !!meta.wait, cancel: cancel, run: function (done) {
    var q = meta.question;
    // команда вызова работает и во время паузы после вашего сообщения
    if ((q && !q.call && manualPause(key, Date.now())) || !keepSlot(key, meta.slot)) {
      cancel();
      return false;
    }
    var op;
    try {
      rememberSent(key, text);
      op = fpm.chats.send(accountId, chatId, text);
    } catch (e) {
      report(e);
      cancel();
      return false;
    }
    op.then(function () {
      done();
      meta.kinds.forEach(bump);
      addHistory({ at: Date.now(), acc: accountId, chat: chatId, buyer: meta.buyer, what: meta.kinds.join(", ") });
      fpm.ui.refresh("main");
    }, function (err) {
      // место в лимите не освобождаем: иначе чат, в который сайт не принимает сообщения, израсходовал бы попытками
      // лимит отправки всего аккаунта
      report(err);
      if (meta.onFail) meta.onFail();
      done();
    });
    return true;
  } };
  later(key, replyDelay(), job);
  return job;
}

function replyDelay() {
  return Math.max(MIN_DELAY, Math.round(num("delay_sec", 3, 0, 60) * 1000 * (0.5 + Math.random())));
}

// ---------- ответы на отзывы ----------

function saveReviews() {
  try {
    fpm.storage.set(STORE_REVIEWS, reviews);
  } catch (e) {
    fpm.log.error("не удалось сохранить список отзывов без ответа:", String(e));
  }
}

function addReview(acc, chatId, sys) {
  var keys = Object.keys(reviews);
  if (keys.length >= MAX_REVIEWS) {
    var old = keys.reduce(function (a, b) { return reviews[a].at <= reviews[b].at ? a : b; });
    giveUpReview(old, "слишком много отзывов ждут ответа");
  }
  reviews[acc + ":" + sys.order] = { acc: acc, chat: chatId, buyer: sys.buyer, order: sys.order, tries: 0, since: Date.now(), at: Date.now() + replyDelay() };
  saveReviews();
  pumpReviews();
}

// pumpReviews отвечает на отзывы по одному и ставит таймер на ближайшую попытку. Срабатывание таймера может
// потеряться (очередь плагина полна), поэтому её вызывает и каждое новое сообщение.
function pumpReviews() {
  var now = Date.now();
  if (reviewBusy && now - reviewBusy < REVIEW_BUSY) return;
  reviewBusy = 0;
  if (reviewTimer !== null) clearTimeout(reviewTimer);
  reviewTimer = null;
  var next = null;
  Object.keys(reviews).forEach(function (k) {
    reviews[k].at = Math.min(reviews[k].at, now + REVIEW_MAX_WAIT); // часы могли перевести назад
    if (next === null || reviews[k].at < reviews[next].at) next = k;
  });
  if (next === null) return;
  var wait = reviews[next].at - now;
  if (wait <= 0) {
    answerReview(next);
    return;
  }
  try {
    reviewTimer = setTimeout(function () { reviewTimer = null; pumpReviews(); }, wait);
  } catch (e) { /* кончились таймеры: попытку сделает следующее сообщение */ }
}

function giveUpReview(k, why) {
  var p = reviews[k];
  delete reviews[k];
  delete chatState(p.acc + ":" + p.chat).r["order:review:" + p.order]; // уведомление придёт ещё раз — попробуем снова
  saveNow();
  fpm.log.error("не удалось ответить на отзыв к заказу #" + p.order + ": " + why + "; ответьте вручную");
  fpm.ui.notify("Отзыв к заказу #" + p.order + " остался без ответа");
}

// answerReview: проверяет, что отзыв оставил собеседник из чата, читает оценку на странице заказа и публикует ответ.
// Каждая попытка читает страницу заново, поэтому уже опубликованный ответ (ваш или автоответчика) не заменяется.
function answerReview(k) {
  var p = reviews[k], started = reviewBusy = Date.now(), closed = false;
  var finish = function (note) { // отзыв больше не ждёт ответа
    if (closed) return;
    closed = true;
    delete reviews[k];
    if (note) fpm.log.info("отзыв к заказу #" + p.order + ": " + note);
    next();
  };
  var fail = function (err) {
    if (closed) return;
    closed = true;
    var now = Date.now();
    p.since = Math.min(p.since || now, now);
    // Отказ 403 работающему аккаунту выглядит так же, как недействительный ключ: ждём, только если аккаунт не в сети.
    var state = accState[p.acc];
    var offline = /не подключ[её]н/.test(String(err)) || (/golden_key/.test(String(err)) && !!state && state !== "online");
    if (offline && now - p.since < REVIEW_MAX_AGE) {
      // нода ещё запускается, аккаунт выключен или ключ недействителен: попытку не тратим
      if (!p.off) fpm.log.info("отзыв к заказу #" + p.order + " подождёт подключения аккаунта");
      p.off = true;
      p.at = now + (onlineAt[p.acc] >= started ? 1000 : REVIEW_OFFLINE);
      next();
      return;
    }
    if (/слишком частые запросы/.test(String(err)) && now - p.since < REVIEW_MAX_AGE) { // до сайта запрос не дошёл
      p.at = now + REVIEW_LIMITED;
      next();
      return;
    }
    var pause = REVIEW_RETRY[p.tries];
    p.tries++;
    if (pause === undefined) {
      giveUpReview(k, String(err));
    } else {
      p.at = Date.now() + pause;
      fpm.log.warn("пока не удалось ответить на отзыв к заказу #" + p.order + ": " + String(err) + "; повтор через " + Math.round(pause / 1000) + " с");
    }
    next();
  };
  var next = function () {
    saveReviews();
    if (reviewBusy === started) reviewBusy = 0;
    pumpReviews();
  };
  var ask = function (call, then) { // запрос может и сразу бросить исключение: одновременных запросов слишком много
    try {
      call().then(function (r) { if (!closed) then(r); }).then(null, fail);
    } catch (e) {
      fail(e);
    }
  };
  if (!bool("enabled") || !accountAllowed(p.acc)) return finish("автоответчик выключен, ответа не будет");

  // Покупатель из уведомления должен быть собеседником в этом чате. Иначе покупатель — мы сами.
  ask(function () { return fpm.chats.list(p.acc); }, function (list) {
    var ch = null;
    (list || []).forEach(function (c) { if (c && c.id === p.chat) ch = c; });
    if (!ch || !ch.name) return fail("чат " + p.chat + " не найден в списке чатов");
    if (norm(ch.name) !== norm(p.buyer)) return finish("его оставил не собеседник из чата " + p.chat + ", не отвечаем");
    ask(function () { return fpm.orders.review(p.acc, p.order); }, function (r) {
      if (!r || !r.exists) return fail("на странице заказа отзыва нет");
      if (r.hasReply) return finish("уже есть ответ продавца, не заменяем");
      var stars = Number(r.stars);
      var tpl = stars >= 1 && stars <= 5 ? str("review_" + stars) : "";
      if (!tpl) return finish(r.stars + "★, для этой оценки ответ не задан");
      var text = cutChars(fill(tpl, { buyer: p.buyer, order: p.order, stars: String(stars), lot: String(r.lot || "") }), 999);
      ask(function () { return fpm.orders.replyReview(p.acc, p.order, text); }, function () {
        finish("ответ опубликован");
        bump("review");
        addHistory({ at: Date.now(), acc: p.acc, chat: p.chat, buyer: p.buyer, what: "review" });
        fpm.ui.refresh("main");
      });
    });
  });
}

// ---------- обработка событий ----------

function onMessage(ev) {
  var d = ev.data || {};
  var acc = ev.accountId;
  if (!acc || !d.chatId || typeof d.text !== "string") return;
  if (markSeen(acc, d.messageId)) return;

  var key = acc + ":" + d.chatId;
  var now = Date.now();
  pumpReviews();

  if (d.isMine) {
    if (d.author && names[acc] !== d.author) { // своё имя на FunPay: нужно, чтобы не благодарить самих себя
      names[acc] = String(d.author);
      try { fpm.storage.set(STORE_NAMES, names); } catch (e) { /* не критично */ }
    }
    if (!isBotEcho(key, d.text)) { // вы ответили сами
      manualAt[key] = now;
      manualId[key] = Math.max(manualId[key] || 0, Number(d.messageId) || 0);
      cancelAnswered(key);
    }
    chatState(key).a = now;
    save();
    return;
  }
  if (!bool("enabled") || !accountAllowed(acc)) return;

  var author = String(d.author || "");
  var ignore = splitList(str("ignore_users")).map(norm);
  // Системное ли сообщение. Если приложение знает автора (authorId > 0), это сообщение человека,
  // и текст «Покупатель X оплатил заказ #…» от покупателя уведомлением не считается.
  // Превью без истории (authorId 0, system false) с текстом уведомления мог набрать и покупатель:
  // обычным сообщением его не считаем, но и не отвечаем (см. handleSystem).
  var authorId = Number(d.authorId) || 0;
  var sys = null;
  var isSystem = false;
  if (d.system === true) {
    isSystem = true;
    sys = parseSystem(d.text);
  } else if (authorId === 0) {
    sys = parseSystem(d.text);
    isSystem = sys !== null || norm(author) === "funpay";
  }
  if (isSystem) {
    if (sys && sys.buyer && ignore.indexOf(norm(sys.buyer)) >= 0) return;
    handleSystem(acc, d.chatId, key, sys, now, d.system === true);
    return;
  }

  if (author && ignore.indexOf(norm(author)) >= 0) return;

  if (!seeded[acc]) seedAccount(acc);
  var st = chatState(key);
  var question = { id: Number(d.messageId) || 0, at: now, call: false };
  if (question.id && answered(key, question)) { // вопрос дочитан из истории позже вашего ответа на него
    st.a = now;
    save();
    return;
  }
  var p = plan(d.text, author, st, now, {
    manual: manualPause(key, now),
    // пока старые чаты не отмечены, не приветствуем: иначе поздороваемся со всеми давними покупателями
    canGreet: seeded[acc] || bool("greet_old_chats")
  });
  st.a = now;

  // повторный вызов из того же чата уведомление не шлёт: иначе покупатель завалит ими продавца
  if (p.call && !(st.c && now - st.c < CALL_COOLDOWN)) {
    st.c = now;
    fpm.ui.notify("Покупатель " + (author || "?") + " зовёт продавца (чат " + d.chatId + ")");
    fpm.log.info("покупатель " + author + " вызвал продавца в чате " + d.chatId);
    bump("calls");
  }
  var slot = p.parts.length ? takeSlot(key, true) : null;
  if (!slot) {
    save();
    return;
  }

  var prev = { g: st.g, w: st.w, r: {} };
  p.parts.forEach(function (part) { if (part.kind === "rule") prev.r[part.rule] = st.r[part.rule]; });
  var kinds = [];
  p.parts.forEach(function (part) {
    if (part.kind === "greet") st.g = now;
    if (part.kind === "away") st.w = now;
    if (part.kind === "rule") st.r[part.rule] = now;
    if (kinds.indexOf(part.kind) < 0) kinds.push(part.kind);
  });
  save();

  var text = p.parts.map(function (x) { return x.text; }).filter(function (x) { return x; }).join("\n\n");
  question.call = !!p.call;
  send(acc, d.chatId, key, text, { kinds: kinds, buyer: author, slot: slot, question: question, onFail: function () {
    // ответ не ушёл: снимаем отметки, чтобы следующий вопрос покупателя получил ответ.
    // Только свои (со временем now): остальные поставили другие ответы.
    var cs = chatState(key);
    if (cs.g === now) cs.g = prev.g;
    if (cs.w === now) cs.w = prev.w;
    Object.keys(prev.r).forEach(function (id) {
      if (cs.r[id] !== now) return;
      if (prev.r[id]) cs.r[id] = prev.r[id]; else delete cs.r[id];
    });
    save();
  } });
}

// confirmed — уведомление подтверждено историей чата (system: true). Текст превью без истории покупатель
// может набрать сам, поэтому на него не отвечаем: иначе продавец подтвердил бы несуществующий заказ.
function handleSystem(acc, chatId, key, sys, now, confirmed) {
  if (!sys || sys.kind === "other") return;
  if (!confirmed) {
    fpm.log.warn("уведомление о заказе #" + sys.order + " не подтверждено историей чата, автоответ не отправлен; проверьте заказ и ответьте вручную");
    return;
  }
  var tpl = sys.kind === "review" ? (anyReviewTemplate() ? "-" : "") : str({ paid: "order_paid_text", confirmed: "order_confirmed_text" }[sys.kind]);
  if (!tpl) return;
  // Если покупатель — это мы (покупка с этого аккаунта), благодарить некого.
  if (names[acc] && norm(names[acc]) === norm(sys.buyer)) return;
  // Один заказ — одно сообщение каждого вида, даже если уведомление пришло повторно.
  var st = chatState(key);
  var orderKey = "order:" + sys.kind + ":" + sys.order;
  if (st.r[orderKey]) return;
  if (sys.kind === "review") { // ответ уходит под отзыв, а не в чат: лимит автоответов чата на него не действует
    st.r[orderKey] = st.a = now;
    saveNow();
    addReview(acc, chatId, sys);
    return;
  }
  var slot = takeSlot(key, false); // сразу, пока место не занял ответ на следующее сообщение
  if (!slot) {
    fpm.log.warn("достигнут лимит автоответов в чате " + chatId + ", на уведомление о заказе #" + sys.order + " ответ не отправлен");
    return;
  }
  st.r[orderKey] = now; // ставим сразу: повторное уведомление, пришедшее во время проверки, не ответит дважды
  st.a = now;
  saveNow();
  var job;
  var release = function () {
    freeSlot(key, slot);
    job.cancelled = true;
    pump(key);
  };
  var forget = function () { // уведомление придёт ещё раз — попробуем снова
    delete chatState(key).r[orderKey];
    saveNow();
  };
  var unmark = function () {
    release();
    forget();
  };
  var ask = function (call, what, then) { // запрос может и сразу бросить исключение: одновременных запросов слишком много
    var failed = function (err) {
      unmark();
      fpm.log.warn("не удалось " + what + " #" + sys.order + ": " + String(err));
    };
    try {
      call().then(then, failed);
    } catch (e) {
      failed(e);
    }
  };
  // место в очереди занимаем до проверки: ответ на следующий вопрос не должен её обогнать
  job = send(acc, chatId, key, fill(tpl, sys), { kinds: [sys.kind], buyer: sys.buyer, slot: slot, onFail: forget, wait: true });
  // Покупатель из уведомления должен быть собеседником в этом чате. Иначе покупатель — мы сами
  // (заказ сделан с этого аккаунта), и благодарить некого.
  ask(function () { return fpm.chats.list(acc); }, "проверить чат " + chatId + " для заказа", function (list) {
    var ch = null;
    (list || []).forEach(function (c) { if (c && c.id === chatId) ch = c; });
    if (!ch || !ch.name) {
      fpm.log.warn("чат " + chatId + " не найден в списке чатов, ответ на уведомление о заказе #" + sys.order + " не отправлен");
      unmark();
      return;
    }
    if (norm(ch.name) !== norm(sys.buyer)) {
      release();
      return;
    }
    job.wait = false;
    pump(key);
  });
}

fpm.on("message", function (ev) {
  try {
    onMessage(ev);
  } catch (e) {
    fpm.log.error("ошибка обработки сообщения:", String(e && e.stack || e));
  }
});

fpm.on("account_status", function (ev) {
  var d = ev.data || {};
  if (d.username && names[ev.accountId] !== d.username) {
    names[ev.accountId] = d.username;
    fpm.storage.set(STORE_NAMES, names);
  }
  if (d.state) accState[ev.accountId] = d.state;
  if (d.state === "online") {
    onlineAt[ev.accountId] = Date.now();
    Object.keys(reviews).forEach(function (k) {
      var p = reviews[k];
      if (p.acc !== ev.accountId || !p.off) return;
      p.off = false;
      p.at = Math.min(p.at, Date.now());
    });
    pumpReviews();
  }
  if (d.state === "online" && bool("enabled") && accountAllowed(ev.accountId)) seedAccount(ev.accountId);
});

fpm.onSettingsChanged(function () {
  rulesCache.src = null;
  var n = parseRules().length;
  fpm.log.info("настройки обновлены, правил: " + n);
  fpm.ui.refresh("main");
});

// ---------- вкладка ----------

var KIND_LABEL = { greet: "Приветствия", rule: "Ответы по правилам", away: "«Нет на месте»", call: "Ответы на вызов", calls: "Вызовы продавца", paid: "После оплаты", confirmed: "После подтверждения", review: "Ответы на отзывы" };

fpm.ui.registerTab({
  id: "main",
  title: "Автоответчик",
  render: function () {
    var s = load(STORE_STATS, {});
    var statRows = Object.keys(KIND_LABEL).map(function (k) { return [KIND_LABEL[k], s[k] || 0]; });
    var h = fpm.storage.get(STORE_HISTORY);
    if (!Array.isArray(h)) h = [];
    var histRows = h.map(function (x) {
      return [typeof x.at === "number" ? fmtTime(x.at) : "", x.buyer || "", String(x.chat), String(x.what || "").split(", ").map(function (k) { return KIND_LABEL[k] || k; }).join(", ")];
    });
    var status = bool("enabled") ? "Включён" : "Выключен в настройках";
    if (bool("enabled") && isAway(Date.now())) status += ", сейчас режим «нет на месте»";
    if (str("away_mode") === "schedule") status += ". Рабочие часы: " + str("work_hours") + ", по часам плагина сейчас " + fmtClock(Date.now());

    var children = [
      { type: "heading", text: "Автоответчик" },
      { type: "text", text: "Статус: " + status + ". Правил: " + parseRules().length + "." },
      { type: "heading", level: 3, text: "Проверка" },
      { type: "textarea", id: "test_text", label: "Сообщение покупателя", value: lastTest ? lastTest.input : "", placeholder: "Например: здравствуйте, сколько стоит и когда выдадите?" },
      { type: "button", id: "test", label: "Что ответит автоответчик" }
    ];
    if (lastTest) {
      if (lastTest.parts.length) {
        children.push({ type: "table", columns: ["Часть ответа", "Текст"], rows: lastTest.parts.map(function (p) {
          return [p.kind === "rule" ? "Правило: " + p.label : (KIND_LABEL[p.kind] || p.kind) + (p.kind === "review" && p.label ? ", " + p.label : ""), p.text];
        }) });
      } else {
        children.push({ type: "text", text: "Ответа не будет: " + (lastTest.reason || "ни одно условие не подошло") + "." });
      }
    }
    children.push(
      { type: "heading", level: 3, text: "Статистика" },
      { type: "table", columns: ["Что", "Сколько"], rows: statRows },
      { type: "text", text: typeof s.lastAt === "number" ? "Последний ответ: " + fmtTime(s.lastAt) : "Ещё не отвечал" },
      { type: "heading", level: 3, text: "Последние ответы" },
      histRows.length ? { type: "table", columns: ["Время", "Покупатель", "Чат", "Что отправлено"], rows: histRows } : { type: "text", text: "Пока пусто" },
      { type: "button", id: "reset", label: "Сбросить статистику" }
    );
    return { type: "column", children: children };
  }
});

fpm.ui.onAction(function (a) {
  if (a.tabId !== "main") return;
  if (a.actionId === "test") {
    var input = String((a.values && a.values.test_text) || "");
    var sys = parseSystem(input);
    if (sys && sys.kind !== "other") {
      var parts = [];
      if (sys.kind === "review") {
        // оценку бот узнает со страницы заказа, поэтому показываем ответ для каждой оценки
        for (var s = 5; s >= 1; s--) {
          var rt = str("review_" + s);
          parts.push({ kind: "review", label: s + "★", text: rt ? fill(rt, { buyer: sys.buyer, order: sys.order, stars: String(s), lot: "Название товара" }) : "(не отвечать)" });
        }
        if (!anyReviewTemplate()) parts = [];
      } else {
        var tpl = str({ paid: "order_paid_text", confirmed: "order_confirmed_text" }[sys.kind]);
        if (tpl) parts.push({ kind: sys.kind, text: fill(tpl, sys) });
      }
      lastTest = { input: input, parts: parts, reason: sys.kind === "review" ? "ответы на отзывы не заданы" : "шаблон для этого уведомления пустой" };
    } else if (sys) {
      lastTest = { input: input, parts: [], reason: "это системное уведомление FunPay, на него автоответчик не отвечает" };
    } else {
      var p = plan(input, "Покупатель", { a: 0, g: 0, w: 0, r: {} }, Date.now(), { test: true });
      lastTest = { input: input, parts: p.parts, reason: p.reason };
    }
    fpm.ui.refresh("main");
  } else if (a.actionId === "reset") {
    fpm.storage.set(STORE_STATS, {});
    fpm.storage.set(STORE_HISTORY, []);
    fpm.ui.refresh("main");
    fpm.ui.notify("Статистика автоответчика сброшена");
  }
});

pumpReviews(); // отзывы, на которые не успели ответить до перезапуска

// При запуске отмечаем старые чаты подключённых аккаунтов (у неподключённых — при выходе в онлайн).
try {
  fpm.accounts.list().forEach(function (acc) { if (acc.enabled && accountAllowed(acc.id)) seedAccount(acc.id); });
} catch (e) { /* аккаунты недоступны: отметим позже */ }

fpm.log.info("автоответчик загружен, правил: " + parseRules().length);
