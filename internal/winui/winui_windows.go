// Package winui — небольшие обращения к Windows, которых нет в Wails.
package winui

import (
	"errors"
	"os"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// IsForeground: активное окно Windows принадлежит этому процессу. На заблокированном компьютере — false.
func IsForeground() bool {
	h := windows.GetForegroundWindow()
	if h == 0 {
		return false
	}
	var pid uint32
	if _, err := windows.GetWindowThreadProcessId(h, &pid); err != nil {
		return false
	}
	return pid == uint32(os.Getpid())
}

const sFalse = syscall.Errno(1) // S_FALSE: COM в этом потоке уже инициализирован

// InitCOM готовит COM в текущем потоке ОС; горутина должна быть закреплена за ним (runtime.LockOSThread).
func InitCOM() error {
	if err := windows.CoInitializeEx(0, windows.COINIT_MULTITHREADED); err != nil && !errors.Is(err, sFalse) {
		return err
	}
	return nil
}

// ToastsBlocked сообщает, что пользователь выключил оповещения в параметрах Windows: все сразу или приложения appID.
// Показ при этом завершается без ошибки, поэтому узнать об этом можно только из реестра.
func ToastsBlocked(appID string) (all, app bool) {
	const base = `Software\Microsoft\Windows\CurrentVersion\`
	return regZero(base+"PushNotifications", "ToastEnabled"), regZero(base+`Notifications\Settings\`+appID, "Enabled")
}

// regZero: параметр задан и равен нулю. Отсутствие параметра означает «включено».
func regZero(path, name string) bool {
	k, err := registry.OpenKey(registry.CURRENT_USER, path, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	defer k.Close()
	v, _, err := k.GetIntegerValue(name)
	return err == nil && v == 0
}

// SetToastApp задаёт имя и значок, с которыми Windows показывает оповещения приложения appID. Пустой icon не меняет значок.
func SetToastApp(appID, name, icon string) error {
	if appID == "" { // иначе имя записалось бы в общий раздел всех приложений
		return errors.New("не задано приложение")
	}
	k, _, err := registry.CreateKey(registry.CURRENT_USER, `Software\Classes\AppUserModelId\`+appID, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	if icon != "" {
		if err := k.SetStringValue("IconUri", icon); err != nil {
			return err
		}
	}
	return k.SetStringValue("DisplayName", name)
}

var playSound = windows.NewLazySystemDLL("winmm.dll").NewProc("PlaySoundW")

// PlaySound играет звуковое событие Windows (например, Notification.Default) и не ждёт его окончания.
func PlaySound(event string) error {
	const (
		async     = 0x1
		noDefault = 0x2 // без замены на системный сигнал: пользователь выбрал другой звук
		alias     = 0x10000
		system    = 0x200000 // громкость системных звуков, как у самих оповещений
	)
	name, err := windows.UTF16PtrFromString(event)
	if err != nil {
		return err
	}
	if ok, _, _ := playSound.Call(uintptr(unsafe.Pointer(name)), 0, async|noDefault|alias|system); ok == 0 {
		return errors.New("Windows не проиграла звук: возможно, он выключен в параметрах звука")
	}
	return nil
}
