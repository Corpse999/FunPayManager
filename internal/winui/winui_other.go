//go:build !windows

// Package winui — небольшие обращения к Windows, которых нет в Wails.
package winui

import "errors"

var errNotWindows = errors.New("доступно только в Windows")

func IsForeground() bool { return false }

func InitCOM() error { return errNotWindows }

func ToastsBlocked(appID string) (all, app bool) { return false, false }

func SetToastApp(appID, name, icon string) error { return errNotWindows }

func PlaySound(event string) error { return errNotWindows }
