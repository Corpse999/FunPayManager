package funpay

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
)

var (
	// ErrUnauthorized: golden_key недействителен или протух (сайт отдал страницу гостя либо 401/403).
	ErrUnauthorized = errors.New("funpay: unauthorized (golden_key is invalid or expired)")
	// ErrRateLimited: сайт ограничил запросы (HTTP 429) или потребовал капчу.
	ErrRateLimited = errors.New("funpay: rate limited or captcha required")
	// ErrBodyTooLarge: тело ответа превысило лимит.
	ErrBodyTooLarge = errors.New("funpay: response body too large")
)

// HTTPError - неожиданный HTTP-статус ответа.
type HTTPError struct {
	Status int
	Method string
	Path   string // только путь запроса, без query и без хоста
}

func (e *HTTPError) Error() string {
	return fmt.Sprintf("funpay: %s %s: unexpected HTTP status %d", e.Method, e.Path, e.Status)
}

// ParseError - ответ сайта не удалось разобрать (разметка изменилась или пришло не то).
type ParseError struct {
	Op     string // операция, например "init"
	Reason string
}

func (e *ParseError) Error() string {
	return fmt.Sprintf("funpay: %s: cannot parse response: %s", e.Op, e.Reason)
}

// MessageError - сайт отказался доставить сообщение (например, флуд-лимит).
type MessageError struct {
	ChatID int64
	Reason string // текст с сайта, может быть пустым
}

func (e *MessageError) Error() string {
	if e.Reason == "" {
		return fmt.Sprintf("funpay: message to chat %d was not delivered", e.ChatID)
	}
	return fmt.Sprintf("funpay: message to chat %d was not delivered: %s", e.ChatID, e.Reason)
}

// LotSaveError - валидация/отказ сайта при сохранении или удалении лота.
type LotSaveError struct {
	LotID       int64
	Message     string            // общая ошибка
	FieldErrors map[string]string // имя поля -> текст ошибки
}

func (e *LotSaveError) Error() string {
	var parts []string
	if e.Message != "" {
		parts = append(parts, e.Message)
	}
	// детерминированный порядок не нужен для одного-двух полей, но сортируем ради стабильности
	keys := make([]string, 0, len(e.FieldErrors))
	for k := range e.FieldErrors {
		keys = append(keys, k)
	}
	sortStrings(keys)
	for _, k := range keys {
		parts = append(parts, k+": "+e.FieldErrors[k])
	}
	if len(parts) == 0 {
		parts = append(parts, "rejected by site")
	}
	return fmt.Sprintf("funpay: lot %d not saved: %s", e.LotID, strings.Join(parts, "; "))
}

// RaiseError - сайт отказал в поднятии лотов (обычно "подождите N часов").
type RaiseError struct {
	Message string
	Wait    int // секунд до следующей попытки, если сайт сообщил; иначе 0
	// Confirm: сайт просит подтвердить поднятие в браузере, повтор запроса не поможет.
	Confirm bool
}

func (e *RaiseError) Error() string {
	return "funpay: raise lots refused: " + e.Message
}

// transportError - ошибка сети с вычищенными секретами. Исходная ошибка намеренно не хранится
// (иначе через errors.As можно достать *url.Error с чувствительными данными), сохраняются
// только признаки отмены/таймаута.
type transportError struct {
	msg      string
	canceled bool
	deadline bool
	timeout  bool
}

func (e *transportError) Error() string { return e.msg }
func (e *transportError) Timeout() bool { return e.timeout || e.deadline }
func (e *transportError) Is(target error) bool {
	switch target {
	case context.Canceled:
		return e.canceled
	case context.DeadlineExceeded:
		return e.deadline
	}
	return false
}

// unconfirmedError - POST-запрос ушёл на сайт, но внятного ответа нет: сайт мог его выполнить.
type unconfirmedError struct{ error }

func (e *unconfirmedError) Unwrap() error { return e.error }

// MaybeDone сообщает, что действие, завершившееся ошибкой err, сайт мог выполнить: запрос ушёл, а подтверждения или
// отказа нет (обрыв связи, отмена, ошибка сервера, непонятный ответ).
func MaybeDone(err error) bool {
	var e *unconfirmedError
	return errors.As(err, &e)
}

// MaskProxyURL возвращает адрес прокси, безопасный для логов: учётные данные заменены на "***".
// Нераспознаваемая строка заменяется заглушкой целиком (она может содержать пароль).
func MaskProxyURL(raw string) string {
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.Scheme == "" {
		return "<invalid proxy url>"
	}
	host := u.Host
	if u.User != nil {
		host = "***@" + host
	}
	return u.Scheme + "://" + host
}

// ReviewError - сайт не принял ответ на отзыв.
type ReviewError struct {
	OrderID string
	Reason  string // текст с сайта, может быть пустым
}

func (e *ReviewError) Error() string {
	if e.Reason == "" {
		return fmt.Sprintf("funpay: reply to review of order %s was not published", e.OrderID)
	}
	return fmt.Sprintf("funpay: reply to review of order %s was not published: %s", e.OrderID, e.Reason)
}
