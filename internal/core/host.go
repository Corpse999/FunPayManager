package core

import (
	"context"
	"errors"
	"strconv"

	"funpay-manager/internal/accounts"
	"funpay-manager/internal/plugins"
	"funpay-manager/internal/store"
)

// host реализует plugins.Host поверх воркеров. Секреты плагинам не отдаются.
type host struct {
	c *Core
	s *session
}

func (h *host) Accounts() []accounts.Public {
	list, err := h.s.accs.List()
	if err != nil {
		return []accounts.Public{}
	}
	return list
}

func (h *host) SendMessage(ctx context.Context, accountID string, chatID int64, text string) error {
	err := h.c.sendMessage(ctx, h.s, accountID, chatID, text)
	h.logAction(ctx, accountID, err, "отправил сообщение", "отправлял сообщение", "в чат "+strconv.FormatInt(chatID, 10))
	return err
}

func (h *host) ReplyReview(ctx context.Context, accountID, orderID, text string) error {
	err := h.c.replyReview(ctx, h.s, accountID, orderID, text)
	h.logAction(ctx, accountID, err, "ответил на отзыв", "отвечал на отзыв", "к заказу #"+orderID)
	return err
}

// logAction записывает действие плагина в журнал: выполненное (did) и то, о котором неизвестно, выполнил ли его сайт
// (tried). Иначе плагин скрыл бы отправку, завершив свой процесс до ответа сайта: запрос при этом отменяется.
func (h *host) logAction(ctx context.Context, accountID string, err error, did, tried, where string) {
	var unconfirmed errUnconfirmed
	level, what, note := "info", did, ""
	switch {
	case errors.As(err, &unconfirmed):
		level, what, note = "warn", tried, "; подтверждения от сайта нет, выполнено ли действие, неизвестно"
	case err != nil:
		return // запрос не ушёл или сайт отказал
	}
	source, who := "plugin", "плагин"
	if id, ok := plugins.PluginIDFromContext(ctx); ok {
		source, who = store.ActionSourcePrefix+id, "плагин "+id
	}
	h.c.logf(h.s, accountID, level, source, who+" "+what+" "+where+" аккаунта "+h.c.accountName(h.s, accountID)+note)
}

func (h *host) OrderReview(ctx context.Context, accountID, orderID string) (any, error) {
	return h.c.orderReview(ctx, h.s, accountID, orderID)
}

func (h *host) Chats(ctx context.Context, accountID string) (any, error) {
	return h.c.getChats(ctx, h.s, accountID)
}

func (h *host) Lots(ctx context.Context, accountID string) (any, error) {
	return h.c.getLots(ctx, h.s, accountID)
}

func (c *Core) accountName(s *session, id string) string {
	if a, err := s.accs.Get(id); err == nil {
		return "«" + a.Name + "»"
	}
	return id
}
