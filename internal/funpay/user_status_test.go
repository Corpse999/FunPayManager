package funpay

import (
	"errors"
	"testing"
)

func TestPartnerFromNode(t *testing.T) {
	cases := []struct {
		node string
		me   int64
		want int64
	}{
		{"users-10-20", 10, 20},
		{"users-10-20", 20, 10},
		{"users-10-20", 30, 0}, // нас в чате нет
		{"users-10-10", 10, 0},
		{"users-10", 10, 0},
		{"flood-10-20", 10, 0},
		{"users-x-20", 20, 0},
		{"", 10, 0},
		{"users-10-20", 0, 0},
	}
	for _, c := range cases {
		if got := partnerFromNode(c.node, c.me); got != c.want {
			t.Errorf("partnerFromNode(%q, %d) = %d, want %d", c.node, c.me, got, c.want)
		}
	}
}

func TestParseUserStatus(t *testing.T) {
	page := func(cls, status string) string {
		return `<html><body><a class="user-link-name">me</a>
<div class="profile-header"><div class="media media-user ` + cls + `"><div class="media-body">
<h1>Petya</h1><span class="media-user-status"> ` + status + ` </span></div></div></div>
<div class="review-item"><div class="media-user-status">Онлайн</div></div></body></html>`
	}
	cases := []struct {
		html   string
		online bool
		text   string
	}{
		{page("online", "Онлайн"), true, "Онлайн"},
		{page("", "Онлайн"), true, "Онлайн"},
		{page("", "Был 5 минут назад"), false, "Был 5 минут назад"},
		{page("", "Была в сети 3 дня назад"), false, "Была в сети 3 дня назад"},
		{page("", "Online"), true, "Online"},
	}
	for _, c := range cases {
		st, err := parseUserStatus(c.html)
		if err != nil || st.Online != c.online || st.Text != c.text {
			t.Errorf("got %+v, %v; want online=%v text=%q", st, err, c.online, c.text)
		}
	}
	if _, err := parseUserStatus(`<html><body>login</body></html>`); !errors.Is(err, ErrUnauthorized) {
		t.Errorf("гостевая страница: %v", err)
	}
	if _, err := parseUserStatus(`<html><body><a class="user-link-name">me</a></body></html>`); err == nil {
		t.Error("ожидалась ошибка без статуса")
	}
}
