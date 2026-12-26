package panel

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"funpay-manager/internal/core"
	"funpay-manager/internal/nodeapi"
)

const reviewText = "Покупатель yarmiss написал отзыв к заказу #QKVHWUVD."

func TestNotifyReviewStars(t *testing.T) {
	ne := newNotifyEnv(t)
	for i, m := range []core.MessageDTO{
		{System: true, ReviewOrder: "QKVHWUVD", Stars: 4},
		{System: true, ReviewOrder: "QKVHWUVD", Stars: 5},
		{System: true, ReviewOrder: "QKVHWUVD"}, // оценку узнать не удалось
		// нода недоверенная: оценка вне 1–5, не тот номер заказа, сообщение покупателя
		{System: true, ReviewOrder: "QKVHWUVD", Stars: -1},
		{System: true, ReviewOrder: "QKVHWUVD", Stars: 1e9},
		{System: true, ReviewOrder: strings.Repeat("A", 1000), Stars: 5},
		{Author: "Buyer", ReviewOrder: "QKVHWUVD", Stars: 5},
	} {
		m.ID, m.Text = int64(i+1), reviewText
		ne.message(m)
	}
	want := []string{"Отзыв ★★★★☆ (4 из 5)", "Отзыв ★★★★★ (5 из 5)", "Уведомление FunPay", "Уведомление FunPay", "Уведомление FunPay", "Уведомление FunPay", "Сообщение от Buyer"}
	for i, n := range ne.expect(len(want), "отзывы") {
		if n.Title != want[i] || n.Body != reviewText {
			t.Errorf("%d: %+v, нужно %q", i, n, want[i])
		}
	}
}

func TestOrderReview(t *testing.T) {
	e := newEnv(t)
	n := e.addNode("n1")
	n.setAccounts("a1")
	e.waitOnline(n)
	n.handle(nodeapi.MOrdersReview, func(json.RawMessage) (any, string) {
		return core.OrderReviewDTO{Exists: true, Stars: 4, Text: "Норм", HasReply: true, Lot: "Аккаунт"}, ""
	})
	r, err := e.p.OrderReview(context.Background(), "a1", "QKVHWUVD")
	if err != nil || r != (core.OrderReviewDTO{Exists: true, Stars: 4, Text: "Норм", HasReply: true, Lot: "Аккаунт"}) {
		t.Fatalf("%+v %v", r, err)
	}
	if got := string(n.callsOf(nodeapi.MOrdersReview)[0].Params); got != `{"account_id":"a1","order_id":"QKVHWUVD"}` {
		t.Fatalf("параметры %s", got)
	}
	// нода недоверенная: размер и оценка ограничены
	n.handle(nodeapi.MOrdersReview, func(json.RawMessage) (any, string) {
		return core.OrderReviewDTO{Exists: true, Stars: 1e9, Text: "\x1b" + strings.Repeat("я", 1e6), Lot: strings.Repeat("я", 1e6)}, ""
	})
	r, err = e.p.OrderReview(context.Background(), "a1", "QKVHWUVD")
	if err != nil || r.Exists || r.Stars != 0 || len([]rune(r.Text)) != maxReviewText+1 || len([]rune(r.Lot)) != maxReviewLot+1 || r.Text[0] == 0x1b {
		t.Fatalf("exists=%v stars=%d текст %d лот %d %v", r.Exists, r.Stars, len(r.Text), len(r.Lot), err)
	}
	n.handle(nodeapi.MChatsHistory, func(json.RawMessage) (any, string) {
		return []core.MessageDTO{{ID: 1, System: true, ReviewOrder: "QKVHWUVD"}, {ID: 2, System: true, ReviewOrder: "../x"}, {ID: 3, ReviewOrder: "QKVHWUVD", Stars: 5}}, ""
	})
	h, err := e.p.GetChatHistory(context.Background(), "a1", 7, 0)
	if err != nil || len(h) != 3 || h[0].ReviewOrder != "QKVHWUVD" || h[1].ReviewOrder != "" || h[2].ReviewOrder != "" || h[2].Stars != 0 {
		t.Fatalf("%+v %v", h, err)
	}
}
