package core

import (
	"testing"
	"time"
)

func balanceCore(t *testing.T, refresh time.Duration) (*Core, *recorder, *fakeSite, string) {
	t.Helper()
	site := newSite(t)
	c, rec := newCoreWith(t, site, nil, func(cfg *Config) { cfg.ProfileRefresh = refresh })
	if err := c.CreateVault(testPwd); err != nil {
		t.Fatal(err)
	}
	id := addAcc(t, c)
	waitFor(t, "баланс", func() bool { return state(t, c, id).Balance == "1 234 ₽" })
	return c, rec, site, id
}

// Баланс обновляется сам, без правки аккаунта.
func TestBalanceRefreshesPeriodically(t *testing.T) {
	c, _, site, id := balanceCore(t, 100*time.Millisecond)
	site.setBalance("5 000 ₽")
	waitFor(t, "новый баланс", func() bool { return state(t, c, id).Balance == "5 000 ₽" })
}

// Заказ оплачен или закрыт — деньги на балансе изменились: ждать очередного обновления не нужно.
func TestBalanceRefreshesWhenOrdersChange(t *testing.T) {
	c, _, site, id := balanceCore(t, time.Hour)
	time.Sleep(150 * time.Millisecond) // первые опросы уже прошли
	hits := site.homeHits.Load()
	time.Sleep(150 * time.Millisecond)
	if got := site.homeHits.Load(); got != hits {
		t.Fatalf("без изменений профиль запрошен ещё %d раз", got-hits)
	}
	site.setBalance("5 000 ₽")
	site.set("-", "runner_poll2.json")
	waitFor(t, "баланс после изменения заказов", func() bool { return state(t, c, id).Balance == "5 000 ₽" })
}

// Сбой обновления баланса не мешает опросу: аккаунт остаётся в сети.
func TestBalanceRefreshFailureKeepsOnline(t *testing.T) {
	c, _, site, id := balanceCore(t, 50*time.Millisecond)
	site.set("", "-") // главная отвечает 500, опрос работает
	hits := site.homeHits.Load()
	waitFor(t, "повторы обновления", func() bool { return site.homeHits.Load() >= hits+3 })
	if st := state(t, c, id); st.State != StateOnline || st.Balance != "1 234 ₽" {
		t.Fatalf("статус %+v", st)
	}
}

// Недействительный ключ обнаруживается при обновлении профиля.
func TestBalanceRefreshDetectsUnauthorized(t *testing.T) {
	c, _, site, id := balanceCore(t, 50*time.Millisecond)
	site.set("init_guest.html", "-")
	waitFor(t, "unauthorized", func() bool { return state(t, c, id).State == StateUnauthorized })
}

// Разовая страница гостя не останавливает опрос; три подряд — ключ недействителен.
func TestBalanceRefreshToleratesGuestPage(t *testing.T) {
	c, _, site, id := balanceCore(t, 50*time.Millisecond)
	site.setBalance("5 000 ₽")
	site.guests.Store(2) // числа, а не maxDenied: тест закрепляет сам порог
	waitFor(t, "баланс после страниц гостя", func() bool { return site.guests.Load() == 0 && state(t, c, id).Balance == "5 000 ₽" })
	if st := state(t, c, id); st.State != StateOnline {
		t.Fatalf("статус %+v", st)
	}
	site.guests.Store(3)
	waitFor(t, "unauthorized", func() bool { return state(t, c, id).State == StateUnauthorized })
}
