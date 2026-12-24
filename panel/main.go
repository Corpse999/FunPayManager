package main

import (
	"embed"
	"os"

	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
	"github.com/wailsapp/wails/v2/pkg/options/windows"

	"funpay-manager/internal/core"
	_ "funpay-manager/internal/dllpath" // системные DLL — только из System32
	"funpay-manager/internal/updater"
)

//go:embed all:frontend/dist
var assets embed.FS

func main() {
	// После обновления: дождаться завершения прежней копии и убрать её exe.
	waitPreviousInstance(os.Args[1:])
	updater.New().Cleanup()

	dir, err := core.DefaultDir()
	if err != nil {
		println("Ошибка: не удалось определить каталог данных:", err.Error())
		return
	}
	app, err := NewApp(dir)
	if err != nil {
		println("Ошибка:", err.Error())
		return
	}

	err = wails.Run(&options.App{
		Title:     "FunPay Manager",
		Width:     1280,
		Height:    800,
		MinWidth:  960,
		MinHeight: 600,
		Frameless: true,
		AssetServer: &assetserver.Options{
			Assets: assets,
		},
		BackgroundColour: &options.RGBA{R: 18, G: 20, B: 26, A: 255},
		OnStartup:        app.startup,
		OnShutdown:       app.shutdown,
		// Только одна копия приложения: вторая завершается и показывает окно первой.
		SingleInstanceLock: &options.SingleInstanceLock{
			UniqueId:               "funpay-manager-3f6c2a9e-8d41-4b7a-9c55-1e2d7f0b6a83",
			OnSecondInstanceLaunch: app.onSecondInstance,
		},
		Bind:        []interface{}{app},
		DragAndDrop: &options.DragAndDrop{EnableFileDrop: false, DisableWebViewDrop: true},
		Windows: &windows.Options{
			WebviewIsTransparent: false,
			// Контекстное меню и devtools: в production-сборке devtools по умолчанию недоступны.
			IsZoomControlEnabled: false,
		},
	})
	if err != nil {
		println("Error:", err.Error())
	}
}
