package panel

import (
	"errors"
	"slices"

	"funpay-manager/internal/vault"
)

// vaultSettingsKey — настройки панели в зашифрованном хранилище: с экрана пароля их не изменить.
const vaultSettingsKey = "panel_settings"

// autoLockChoices — допустимое время до автоблокировки в минутах; 0 — никогда.
var autoLockChoices = []int{0, 1, 5, 15, 30, 60}

// NotifySettings — какие оповещения Windows показывать.
type NotifySettings struct {
	Enabled  bool `json:"enabled"` // общий выключатель
	Messages bool `json:"messages"`
	Orders   bool `json:"orders"`
	Failures bool `json:"failures"`
	Plugins  bool `json:"plugins"`
}

// Settings — настройки панели.
type Settings struct {
	AutoLockMinutes int            `json:"auto_lock_minutes"`
	Notify          NotifySettings `json:"notify"`
}

func defaultSettings() Settings {
	return Settings{Notify: NotifySettings{Enabled: true, Messages: true, Orders: true, Failures: true}}
}

// loadSettings читает настройки; недостающие поля — по умолчанию. Если сохранённое время автоблокировки
// непонятно (файл от другой версии), действует самое короткое: молча выключать защиту нельзя.
func loadSettings(v *vault.Vault) Settings {
	st := defaultSettings()
	err := v.Get(vaultSettingsKey, &st)
	if errors.Is(err, vault.ErrNotFound) {
		return defaultSettings()
	}
	if err != nil || !slices.Contains(autoLockChoices, st.AutoLockMinutes) {
		st.AutoLockMinutes = 1
	}
	return st
}

// GetSettings возвращает настройки панели.
func (p *Panel) GetSettings() (Settings, error) {
	s, err := p.need()
	if err != nil {
		return Settings{}, err
	}
	return s.getSettings(), nil
}

// SetSettings сохраняет настройки; отсчёт бездействия начинается заново.
func (p *Panel) SetSettings(in Settings) error {
	p.opMu.Lock()
	defer p.opMu.Unlock()
	s, err := p.need()
	if err != nil {
		return err
	}
	if !slices.Contains(autoLockChoices, in.AutoLockMinutes) {
		return errors.New("Недопустимое время автоблокировки")
	}
	if err := s.vault.Put(vaultSettingsKey, in); err != nil {
		return wrapErr(err)
	}
	s.lkMu.Lock()
	s.settings, s.lastActive = in, p.cfg.clock()
	s.lkMu.Unlock()
	return nil
}

func (s *session) getSettings() Settings {
	s.lkMu.Lock()
	defer s.lkMu.Unlock()
	return s.settings
}
