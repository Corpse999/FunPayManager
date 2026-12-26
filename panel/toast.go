package main

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"git.sr.ht/~jackmordaunt/go-toast/v2"
	"git.sr.ht/~jackmordaunt/go-toast/v2/tmpl"
	"git.sr.ht/~jackmordaunt/go-toast/v2/wintoast"
	wruntime "github.com/wailsapp/wails/v2/pkg/runtime"

	"funpay-manager/internal/panel"
	"funpay-manager/internal/winui"
)

const (
	toastName  = "FunPay Manager"
	toastQueue = 128
)

//go:embed build/appicon.png
var toastIcon []byte

// toaster показывает оповещения Windows. Все обращения к ним идут из одной горутины, закреплённой за потоком:
// COM инициализируется в потоке, а не в процессе. Поля ниже jobs меняет только она.
type toaster struct {
	jobs chan func()
	icon string // куда положить значок оповещений

	onClick func(id string)
	ctx     context.Context
	comErr  error
	ready   bool
	err     error // последняя ошибка подготовки или показа
}

func newToaster(dir string, onClick func(id string)) *toaster {
	return &toaster{jobs: make(chan func(), toastQueue), icon: filepath.Join(dir, "toast.png"), onClick: onClick}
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
	icon := t.icon
	if err := os.WriteFile(icon, toastIcon, 0o600); err != nil {
		icon = ""
	}
	_ = winui.SetToastApp(toastAppID(), toastName, icon) // без имени и значка оповещения всё равно работают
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
	var xml string
	if xml, t.err = toastXML(n); t.err != nil {
		return
	}
	t.err = wintoast.Push(toastAppID(), xml)
	if t.err != nil {
		// Первый показ библиотека проваливает, если COM в потоке уже инициализирован (S_FALSE она считает ошибкой),
		// а без него не проходит регистрация в prepare. Второй раз COM она не инициализирует. Поздние сбои тоже
		// стоят повтора: при ошибке Windows оповещение не показала.
		t.err = wintoast.Push(toastAppID(), xml)
	}
}

// toastXML собирает оповещение так же, как SendNotification в Wails, но со своим звуком: там его задать нельзя.
// Щелчок по-прежнему разбирает Wails, поэтому в launch лежат данные в его формате.
func toastXML(n panel.Notification) (string, error) {
	launch, err := json.Marshal(map[string]any{"action": "DEFAULT_ACTION", "payload": wruntime.NotificationOptions{ID: n.ID}})
	if err != nil {
		return "", err
	}
	audio := toast.Silent
	if n.Sound != "" {
		audio = "ms-winsoundevent:" + n.Sound
	}
	var out bytes.Buffer
	err = tmpl.XMLTemplate.Execute(&out, &toast.Notification{Title: n.Title, Body: n.Body, Audio: audio, Duration: toast.Short,
		ActivationType: toast.Foreground, ActivationArguments: base64.StdEncoding.EncodeToString(launch)})
	return out.String(), err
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
