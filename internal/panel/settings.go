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
	Sound    bool `json:"sound"`
	// SoundName — ключ notifySounds; пусто — стандартный звук.
	SoundName string `json:"sound_name"`
}

// notifySounds — звуки, которые есть в самой Windows. Значение — её название события: какой файл за ним стоит,
// пользователь может поменять в параметрах Windows.
var notifySounds = map[string]string{
	"":         "Notification.Default",
	"message":  "Notification.IM",
	"mail":     "Notification.Mail",
	"reminder": "Notification.Reminder",
}

// Settings — настройки панели.
type Settings struct {
	AutoLockMinutes int            `json:"auto_lock_minutes"`
	Notify          NotifySettings `json:"notify"`
}

func defaultSettings() Settings {
	return Settings{Notify: NotifySettings{Enabled: true, Messages: true, Orders: true, Failures: true, Sound: true}}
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
	if _, ok := notifySounds[st.Notify.SoundName]; !ok {
		st.Notify.SoundName = ""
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
	if _, ok := notifySounds[in.Notify.SoundName]; !ok {
		return errUnknownSound
	}
	if err := s.vault.Put(vaultSettingsKey, in); err != nil {
		return wrapErr(err)
	}
	s.lkMu.Lock()
	s.settings, s.lastActive = in, p.cfg.clock()
	s.lkMu.Unlock()
	return nil
}

var errUnknownSound = errors.New("Неизвестный звук оповещения")

// NotifySound возвращает событие Windows, которое звучит при выборе звука name.
func (p *Panel) NotifySound(name string) (string, error) {
	if _, err := p.need(); err != nil {
		return "", err
	}
	event, ok := notifySounds[name]
	if !ok {
		return "", errUnknownSound
	}
	return event, nil
}

func (s *session) getSettings() Settings {
	s.lkMu.Lock()
	defer s.lkMu.Unlock()
	return s.settings
}
