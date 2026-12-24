package core

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"

	"funpay-manager/internal/accounts"
	"funpay-manager/internal/funpay"
	"funpay-manager/internal/store"
	"funpay-manager/internal/vault"
)

var errPrefixes = []string{"accounts: ", "vault: ", "store: ", "plugins: ", "funpay: "}

// humanError превращает ошибку в понятный русский текст без секретов и деталей реализации.
// secrets — значения, которые нужно вырезать из текста, если они туда попали.
func (c *Core) humanError(err error, secrets ...string) string {
	if err == nil {
		return ""
	}
	var (
		me *funpay.MessageError
		re *funpay.ReviewError
		he *funpay.HTTPError
		pe *funpay.ParseError
		ne net.Error
	)
	switch {
	case errors.Is(err, funpay.ErrUnauthorized):
		return "Ключ golden_key недействителен или истёк"
	case errors.Is(err, funpay.ErrRateLimited):
		return "FunPay ограничил запросы или требует капчу, повторим позже"
	case errors.Is(err, context.DeadlineExceeded):
		return "Превышено время ожидания ответа FunPay"
	case errors.Is(err, context.Canceled):
		return "Операция отменена"
	case errors.Is(err, vault.ErrWrongPassword):
		return "Неверный мастер-пароль"
	case errors.Is(err, vault.ErrPasswordShort):
		return "Пароль должен быть не короче 8 символов"
	case errors.Is(err, vault.ErrCorrupted):
		return "Файл хранилища повреждён"
	case errors.Is(err, vault.ErrLocked):
		return ErrLocked.Error()
	case errors.As(err, &me):
		if me.Reason != "" {
			return "Сообщение не доставлено: " + redact(me.Reason, secrets)
		}
		return "Сообщение не доставлено"
	case errors.As(err, &re):
		if re.Reason != "" {
			return "Ответ на отзыв не опубликован: " + redact(re.Reason, secrets)
		}
		return "Ответ на отзыв не опубликован"
	case errors.As(err, &he):
		return fmt.Sprintf("FunPay ответил ошибкой HTTP %d", he.Status)
	case errors.As(err, &pe):
		return "Не удалось разобрать ответ FunPay (возможно, сайт изменился)"
	case errors.As(err, &ne):
		return "Нет связи с FunPay (проверьте сеть и прокси)"
	case errors.Is(err, accounts.ErrNotFound):
		return "Аккаунт не найден"
	case errors.Is(err, store.ErrNotFound):
		return "Запись не найдена"
	case errors.Is(err, funpay.ErrUnknownField), errors.Is(err, funpay.ErrInvalidOption):
		return "Недопустимое значение поля формы"
	}
	msg := err.Error()
	for _, p := range errPrefixes {
		msg = strings.TrimPrefix(msg, p)
	}
	return truncate(redact(msg, secrets), 300)
}

// wrap возвращает error с понятным русским текстом.
func (c *Core) wrap(err error, secrets ...string) error {
	if err == nil {
		return nil
	}
	return errors.New(c.humanError(err, secrets...))
}

// errUnconfirmed — запрос ушёл на сайт, но подтверждения нет: действие могло выполниться.
type errUnconfirmed struct{ error }

// wrapAction — wrap для действий на сайте, сохраняющий признак errUnconfirmed (для журнала действий плагинов).
func (c *Core) wrapAction(err error, secrets ...string) error {
	if funpay.MaybeDone(err) {
		return errUnconfirmed{c.wrap(err, secrets...)}
	}
	return c.wrap(err, secrets...)
}

func redact(s string, secrets []string) string {
	for _, sec := range secrets {
		if len(sec) >= 3 {
			s = strings.ReplaceAll(s, sec, "***")
		}
	}
	return s
}
