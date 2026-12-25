package panel

import (
	"errors"
	"testing"

	"funpay-manager/internal/core"
)

func (e *env) reopen() {
	e.t.Helper()
	e.p.Lock()
	if err := e.p.Unlock(testPassword); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) settings() Settings {
	e.t.Helper()
	st, err := e.p.GetSettings()
	if err != nil {
		e.t.Fatal(err)
	}
	return st
}

func TestSettingsDefaults(t *testing.T) {
	e := newEnv(t)
	want := Settings{AutoLockMinutes: 0, Notify: NotifySettings{Enabled: true, Messages: true, Orders: true, Failures: true}}
	if got := e.settings(); got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestSettingsPersistAcrossUnlock(t *testing.T) {
	e := newEnv(t)
	want := Settings{AutoLockMinutes: 15, Notify: NotifySettings{Messages: true, Plugins: true}}
	if err := e.p.SetSettings(want); err != nil {
		t.Fatal(err)
	}
	e.reopen()
	if got := e.settings(); got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	e.p.Lock()
	if _, err := e.p.GetSettings(); !errors.Is(err, core.ErrLocked) {
		t.Fatalf("чтение при закрытом хранилище: %v", err)
	}
	if err := e.p.SetSettings(want); !errors.Is(err, core.ErrLocked) {
		t.Fatalf("запись при закрытом хранилище: %v", err)
	}
}

func TestSettingsRejectBadAutoLock(t *testing.T) {
	e := newEnv(t)
	good := e.settings()
	good.AutoLockMinutes = 5
	if err := e.p.SetSettings(good); err != nil {
		t.Fatal(err)
	}
	for _, m := range []int{-1, 2, 61} {
		bad := good
		bad.AutoLockMinutes = m
		if err := e.p.SetSettings(bad); err == nil {
			t.Errorf("%d минут принято", m)
		}
	}
	if got := e.settings(); got != good {
		t.Fatalf("прежние настройки изменились: %+v", got)
	}
}

// Непонятное значение не должно молча выключать автоблокировку; недостающие поля — по умолчанию.
func TestSettingsUnknownStoredMinutes(t *testing.T) {
	for _, stored := range []any{
		map[string]any{"auto_lock_minutes": 7},
		map[string]any{"auto_lock_minutes": "никогда"},
	} {
		e := newEnv(t)
		if err := e.p.current().vault.Put(vaultSettingsKey, stored); err != nil {
			t.Fatal(err)
		}
		e.reopen()
		got := e.settings()
		if got.AutoLockMinutes != 1 {
			t.Errorf("%v: действует %d минут, нужно 1", stored, got.AutoLockMinutes)
		}
		if got.Notify != defaultSettings().Notify {
			t.Errorf("%v: оповещения %+v", stored, got.Notify)
		}
	}
}
