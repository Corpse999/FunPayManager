package panel

import (
	"errors"
	"strconv"
	"time"

	"funpay-manager/internal/core"
	"funpay-manager/internal/vault"
)

// instant — момент времени по монотонному таймеру и по часам, нс.
type instant struct{ mono, wall int64 }

var clockBase = time.Now()

func realClock() instant {
	now := time.Now()
	return instant{mono: int64(now.Sub(clockBase)), wall: now.UnixNano()}
}

// idleSince — сколько прошло между моментами. Берётся большее из двух значений: монотонный таймер может стоять
// во время сна компьютера, а часы можно перевести назад.
func idleSince(last, now instant) time.Duration {
	return time.Duration(max(now.mono-last.mono, now.wall-last.wall))
}

// LockEvent — событие "session:locked": панель закрыта экраном пароля. Full — сессия завершена полностью
// (связь с серверами разорвана, ключ стёрт), иначе связь остаётся.
type LockEvent struct {
	Full   bool   `json:"full"`
	Reason string `json:"reason"` // что показать на экране входа; пусто — обычный текст
}

// checkIdle закрывает сессию экраном пароля, если срок бездействия вышел, и сообщает, закрыта ли она.
// Срок проверяется при каждом обращении, а не только по таймеру: после сна первый же вызов будет отклонён.
func (p *Panel) checkIdle(s *session) bool { return p.touchIdle(s, false) }

// touchIdle — checkIdle; при activity=true ещё не закрытая сессия продлевается.
func (p *Panel) touchIdle(s *session, activity bool) bool {
	now := p.cfg.clock()
	s.lkMu.Lock()
	if s.locked {
		s.lkMu.Unlock()
		return true
	}
	limit := time.Duration(s.settings.AutoLockMinutes) * time.Minute
	if limit <= 0 || idleSince(s.lastActive, now) < limit {
		if activity {
			s.lastActive = now
		}
		s.lkMu.Unlock()
		return false
	}
	s.locked = true
	s.lkMu.Unlock()
	p.emit("session:locked", LockEvent{})
	return true
}

// Activity сообщает о действии пользователя в окне. false — панель закрыта, нужен мастер-пароль.
func (p *Panel) Activity() bool {
	s := p.current()
	return s != nil && !p.touchIdle(s, true)
}

// watchIdle закрывает панель по сроку, даже если вызовов нет.
func (p *Panel) watchIdle(s *session) {
	defer close(s.idleDone)
	t := time.NewTicker(p.cfg.IdleCheck)
	defer t.Stop()
	for {
		select {
		case <-s.idleStop:
			return
		case <-t.C:
			p.checkIdle(s)
		}
	}
}

// unlockScreen снимает экран пароля, не трогая соединения с серверами. Под opMu.
func (p *Panel) unlockScreen(s *session, password string) error {
	err := s.vault.CheckPassword(password)
	if errors.Is(err, vault.ErrWrongPassword) {
		return p.passwordFailed(s, "Неверный мастер-пароль")
	}
	if err != nil {
		return wrapErr(err)
	}
	s.pwFails = 0
	s.lkMu.Lock()
	s.locked, s.lastActive = false, p.cfg.clock()
	s.lkMu.Unlock()
	return nil
}

// passwordFailed считает неверные пароли подряд (общий счётчик для смены пароля и экрана пароля);
// после maxPasswordFails сессия завершается полностью. Под opMu.
func (p *Panel) passwordFailed(s *session, text string) error {
	s.pwFails++
	if s.pwFails >= maxPasswordFails {
		p.teardown()
		p.emit("session:locked", LockEvent{Full: true, Reason: core.ErrPasswordLockout.Error()})
		return core.ErrPasswordLockout
	}
	return errors.New(text + ". Осталось попыток: " + strconv.Itoa(maxPasswordFails-s.pwFails))
}
