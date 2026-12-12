// @ts-check
// Шаблон плагина FunPay Manager. Документация: plugins/README.md, типы API: plugins/sdk/fpm.d.ts.
"use strict";

// ── Состояние ────────────────────────────────────────────────────────────
// Переменные живут до перезапуска плагина. Всё, что должно пережить перезапуск, храните в fpm.storage.

/** @typedef {{ replies: number, lastAt: string }} Stats */

const STATS_KEY = "stats";

/** @type {Stats} */
let stats = fpm.storage.get(STATS_KEY) || { replies: 0, lastAt: "" };

/** "accountId:chatId" -> время последнего ответа, мс */
/** @type {Record<string, number>} */
const lastReplyAt = {};

// ── Помощники ────────────────────────────────────────────────────────────

/** @param {string} tpl @param {Record<string, string>} vars */
function fill(tpl, vars) {
  return tpl.replace(/\{(\w+)\}/g, (m, k) => (k in vars ? vars[k] : m));
}

/** Обрезка по символам, а не по UTF-16: не рвёт эмодзи. @param {string} s @param {number} n */
function cut(s, n) {
  return Array.from(s).slice(0, n).join("");
}

/** @param {string} accountId @param {number} chatId */
function cooldownPassed(accountId, chatId) {
  const key = accountId + ":" + chatId;
  const pause = Math.max(0, Number(fpm.settings.get("cooldown_sec")) || 0) * 1000;
  const now = Date.now();
  if (lastReplyAt[key] && now - lastReplyAt[key] < pause) return false;
  lastReplyAt[key] = now;
  return true;
}

// ── События ──────────────────────────────────────────────────────────────

fpm.on("message", (ev) => {
  const d = ev.data;
  if (d.isMine || d.system) return;                       // свои и системные сообщения не обрабатываем
  if (fpm.settings.get("enabled") !== true) return;

  const trigger = String(fpm.settings.get("trigger") || "").trim().toLowerCase();
  if (!trigger || d.text.trim().toLowerCase() !== trigger) return;

  const reply = fill(String(fpm.settings.get("reply") || ""), { buyer: d.author }).trim();
  if (!reply || !cooldownPassed(ev.accountId, d.chatId)) return;

  fpm.chats.send(ev.accountId, d.chatId, cut(reply, 2000))
    .then(() => {
      stats = { replies: stats.replies + 1, lastAt: new Date().toISOString() };
      fpm.storage.set(STATS_KEY, stats);
      fpm.ui.refresh("main");
    })
    .catch((err) => fpm.log.warn("ответ не отправлен:", String(err))); // каждый промис — с .catch
});

// ── Вкладка ──────────────────────────────────────────────────────────────

fpm.ui.registerTab({
  id: "main",
  title: "Шаблон плагина",
  render: () => ({
    type: "column",
    children: [
      { type: "heading", text: "Шаблон плагина" },
      { type: "text", text: fpm.settings.get("enabled") === true
          ? "Плагин отвечает на «" + fpm.settings.get("trigger") + "»."
          : "Ответы выключены. Включите их в настройках плагина." },
      { type: "table", columns: ["Показатель", "Значение"], rows: [
        ["Ответов отправлено", stats.replies],
        ["Последний ответ", stats.lastAt || "—"],
      ] },
      { type: "button", id: "reset", label: "Сбросить статистику" },
    ],
  }),
});

fpm.ui.onAction((a) => {
  if (a.actionId === "reset") {
    stats = { replies: 0, lastAt: "" };
    fpm.storage.set(STATS_KEY, stats);
    fpm.ui.notify("Статистика сброшена");
  }
});

fpm.onSettingsChanged(() => fpm.ui.refresh("main"));

fpm.log.info("загружен, версия", fpm.plugin.version);
