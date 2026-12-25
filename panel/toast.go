package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"time"

	wruntime "github.com/wailsapp/wails/v2/pkg/runtime"

	"funpay-manager/internal/panel"
	"funpay-manager/internal/winui"
)

const (
	toastName  = "FunPay Manager"
	toastQueue = 128
)

// toaster показывает оповещения Windows. Все обращения к ним идут из одной горутины, закреплённой за потоком:
// COM инициализируется в потоке, а не в процессе. Поля ниже jobs меняет только она.
type toaster struct {
	jobs chan func()

	onClick func(id string)
	ctx     context.Context
	comErr  error
	ready   bool
	sent    bool
	err     error // последняя ошибка подготовки или показа
}

func newToaster(onClick func(id string)) *toaster {
	return &toaster{jobs: make(chan func(), toastQueue), onClick: onClick}
}

// run выполняет задания до закрытия приложения. Поток не освобождается: он завершится вместе с горутиной.
func (t *toaster) run(ctx context.Context) {
	runtime.LockOSThread()
	t.ctx, t.comErr = ctx, winui.InitCOM()
	for {
		select {
		case <-ctx.Done():
			return
		case job := <-t.jobs:
			job()
		}
	}
}

// push ставит оповещение в очередь; при переполнении оно отбрасывается, вызывающий не ждёт.
func (t *toaster) push(n panel.Notification) {
	select {
	case t.jobs <- func() { t.show(n) }:
	default:
	}
}

// prepare регистрирует приложение в Windows (записи в реестре пользователя). Пока оповещения выключены, не вызывается.
func (t *toaster) prepare() error {
	if t.ready {
		return nil
	}
	if t.comErr != nil {
		return t.comErr
	}
	if err := wruntime.InitializeNotifications(t.ctx); err != nil {
		return err
	}
	wruntime.OnNotificationResponse(t.ctx, func(r wruntime.NotificationResult) { t.onClick(r.Response.ID) })
	_ = winui.SetToastName(toastAppID(), toastName) // без имени оповещения всё равно работают
	t.ready = true
	return nil
}

// toastAppID — под этим именем Wails регистрирует приложение в Windows: имя exe-файла.
func toastAppID() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	return filepath.Base(exe)
}

func (t *toaster) show(n panel.Notification) {
	if t.err = t.prepare(); t.err != nil {
		return
	}
	opts := wruntime.NotificationOptions{ID: n.ID, Title: n.Title, Body: n.Body}
	t.err = wruntime.SendNotification(t.ctx, opts)
	if t.err != nil && !t.sent {
		// Первый показ библиотека проваливает, если COM в потоке уже инициализирован (S_FALSE она считает ошибкой),
		// а без него не проходит регистрация в prepare. Второй раз COM она не инициализирует.
		t.err = wruntime.SendNotification(t.ctx, opts)
	}
	t.sent = true
}

// check готовит оповещения и возвращает причину, по которой они не работают; nil — всё в порядке.
func (t *toaster) check() error {
	switch all, app := winui.ToastsBlocked(toastAppID()); {
	case all:
		return errors.New("они выключены в «Параметры» → «Система» → «Уведомления»")
	case app:
		return errors.New("для " + toastName + " они выключены в «Параметры» → «Система» → «Уведомления»")
	}
	done := make(chan error, 1)
	job := func() {
		if err := t.prepare(); err != nil {
			t.err = err
		}
		done <- t.err
	}
	timeout := time.After(5 * time.Second)
	noAnswer := errors.New("система не ответила за 5 секунд")
	select {
	case t.jobs <- job:
	case <-timeout:
		return noAnswer
	}
	select {
	case err := <-done:
		return err
	case <-timeout:
		return noAnswer
	}
}
