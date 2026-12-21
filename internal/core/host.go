package core

import (
	"context"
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
	if err == nil {
		source, who := "plugin", "плагин"
		if id, ok := plugins.PluginIDFromContext(ctx); ok {
			source, who = store.ActionSourcePrefix+id, "плагин "+id
		}
		h.c.logf(h.s, accountID, "info", source, who+" отправил сообщение в чат "+strconv.FormatInt(chatID, 10)+" аккаунта "+h.c.accountName(h.s, accountID))
	}
	return err
}

func (h *host) ReplyReview(ctx context.Context, accountID, orderID, text string) error {
	err := h.c.replyReview(ctx, h.s, accountID, orderID, text)
	if err == nil {
		source, who := "plugin", "плагин"
		if id, ok := plugins.PluginIDFromContext(ctx); ok {
			source, who = store.ActionSourcePrefix+id, "плагин "+id
		}
		h.c.logf(h.s, accountID, "info", source, who+" ответил на отзыв к заказу #"+orderID+" аккаунта "+h.c.accountName(h.s, accountID))
	}
	return err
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
