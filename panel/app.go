package main

import (
	"context"
	"errors"

	"github.com/wailsapp/wails/v2/pkg/options"
	wruntime "github.com/wailsapp/wails/v2/pkg/runtime"

	"funpay-manager/internal/accounts"
	"funpay-manager/internal/core"
	"funpay-manager/internal/panel"
	"funpay-manager/internal/plugins"
)

// App — тонкий слой биндингов Wails: вся логика в internal/panel (ключи нод, проксирование вызовов).
type App struct {
	ctx   context.Context
	panel *panel.Panel
}

// NewApp создаёт панель в каталоге данных пользователя.
func NewApp(dir string) (*App, error) {
	a := &App{}
	p, err := panel.New(panel.Config{
		Dir: dir,
		Emit: func(name string, data any) {
			if a.ctx != nil {
				wruntime.EventsEmit(a.ctx, name, data)
			}
		},
	})
	if err != nil {
		return nil, err
	}
	a.panel = p
	return a, nil
}

func (a *App) startup(ctx context.Context) { a.ctx = ctx }

// bg — контекст вызовов: отменяется при закрытии приложения.
func (a *App) bg() context.Context {
	if a.ctx == nil {
		return context.Background()
	}
	return a.ctx
}

// onSecondInstance вызывается в уже запущенной копии, когда пользователь запускает вторую:
// вторая копия завершается, а окно первой разворачивается и выводится на передний план.
func (a *App) onSecondInstance(options.SecondInstanceData) {
	ctx := a.ctx
	if ctx == nil {
		return
	}
	wruntime.WindowUnminimise(ctx)
	wruntime.WindowShow(ctx)
	// Windows не даёт фоновому процессу просто забрать фокус; кратковременный «поверх всех» поднимает окно.
	wruntime.WindowSetAlwaysOnTop(ctx, true)
	wruntime.WindowSetAlwaysOnTop(ctx, false)
}

func (a *App) shutdown(ctx context.Context) { a.panel.Shutdown() }

// ---- сессия ----

func (a *App) VaultExists() bool { return a.panel.VaultExists() }
func (a *App) IsUnlocked() bool  { return a.panel.IsUnlocked() }

func (a *App) CreateVault(password string) error { return a.panel.CreateVault(password) }
func (a *App) Unlock(password string) error      { return a.panel.Unlock(password) }
func (a *App) Lock()                             { a.panel.Lock() }
func (a *App) ChangePassword(oldPassword, newPassword string) error {
	return a.panel.ChangePassword(oldPassword, newPassword)
}

// ---- серверы ----

func (a *App) ListServers() ([]panel.ServerInfo, error) { return a.panel.ListServers() }
func (a *App) AddServer(name, address string) (panel.ServerSecret, error) {
	return a.panel.AddServer(name, address)
}
func (a *App) UpdateServer(id, name, address string) (panel.ServerInfo, error) {
	return a.panel.UpdateServer(id, name, address)
}
func (a *App) DeleteServer(id string) error { return a.panel.DeleteServer(id) }
func (a *App) ServerSecret(id string) (panel.ServerSecret, error) {
	return a.panel.ServerSecret(id)
}

// ---- аккаунты ----

func (a *App) ListAccounts() ([]panel.Account, error) { return a.panel.ListAccounts(a.bg()) }
func (a *App) AddAccount(in panel.AccountInput) (panel.Account, error) {
	return a.panel.AddAccount(a.bg(), in)
}
func (a *App) UpdateAccount(in panel.AccountInput) (panel.Account, error) {
	return a.panel.UpdateAccount(a.bg(), in)
}
func (a *App) DeleteAccount(id string) error { return a.panel.DeleteAccount(a.bg(), id) }
func (a *App) AccountStatuses() ([]core.AccountStatus, error) {
	return a.panel.AccountStatuses(a.bg())
}

// ---- чаты ----

func (a *App) GetChats(accountID string) ([]core.ChatDTO, error) {
	return a.panel.GetChats(a.bg(), accountID)
}
func (a *App) GetChatHistory(accountID string, chatID, beforeID int64) ([]core.MessageDTO, error) {
	return a.panel.GetChatHistory(a.bg(), accountID, chatID, beforeID)
}
func (a *App) GetChatImage(accountID, imageURL string) (string, error) {
	return a.panel.GetChatImage(a.bg(), accountID, imageURL)
}
func (a *App) SendMessage(accountID string, chatID int64, text string) error {
	return a.panel.SendMessage(a.bg(), accountID, chatID, text)
}
func (a *App) MarkChatRead(accountID string, chatID int64) error {
	return a.panel.MarkChatRead(a.bg(), accountID, chatID)
}
func (a *App) GetUserStatus(accountID string, userID int64) (core.UserStatusDTO, error) {
	return a.panel.GetUserStatus(a.bg(), accountID, userID)
}

// ---- шаблоны (локально) ----

func (a *App) ListTemplates() ([]core.TemplateDTO, error) { return a.panel.ListTemplates() }
func (a *App) AddTemplate(title, text string) (core.TemplateDTO, error) {
	return a.panel.AddTemplate(title, text)
}
func (a *App) UpdateTemplate(id int64, title, text string) error {
	return a.panel.UpdateTemplate(id, title, text)
}
func (a *App) DeleteTemplate(id int64) error { return a.panel.DeleteTemplate(id) }

// ---- лоты (nodeID — категория FunPay) ----

func (a *App) GetLots(accountID string) ([]core.LotDTO, error) {
	return a.panel.GetLots(a.bg(), accountID)
}
func (a *App) GetLotForm(accountID string, lotID int64) (*core.LotFormDTO, error) {
	return a.panel.GetLotForm(a.bg(), accountID, lotID)
}
func (a *App) GetNewLotForm(accountID string, nodeID int64) (*core.LotFormDTO, error) {
	return a.panel.GetNewLotForm(a.bg(), accountID, nodeID)
}
func (a *App) SaveLot(accountID string, lotID, nodeID int64, values map[string]any) (*core.SaveLotResult, error) {
	return a.panel.SaveLot(a.bg(), accountID, lotID, nodeID, values)
}
func (a *App) DeleteLot(accountID string, lotID int64) error {
	return a.panel.DeleteLot(a.bg(), accountID, lotID)
}
func (a *App) RaiseLots(accountID string, nodeID int64) (*core.RaiseResult, error) {
	return a.panel.RaiseLots(a.bg(), accountID, nodeID)
}

// ---- плагины (на серверах) ----

func (a *App) ListPlugins(serverID string) ([]plugins.PluginInfo, error) {
	return a.panel.ListPlugins(a.bg(), serverID)
}
func (a *App) EnablePlugin(serverID, id string) error {
	return a.panel.EnablePlugin(a.bg(), serverID, id)
}
func (a *App) DisablePlugin(serverID, id string) error {
	return a.panel.DisablePlugin(a.bg(), serverID, id)
}
func (a *App) ReloadPlugin(serverID, id string) error {
	return a.panel.ReloadPlugin(a.bg(), serverID, id)
}
func (a *App) ReloadPlugins(serverID string) ([]plugins.PluginInfo, error) {
	return a.panel.ReloadPlugins(a.bg(), serverID)
}
func (a *App) PluginSettings(serverID, id string) ([]plugins.SettingView, error) {
	return a.panel.PluginSettings(a.bg(), serverID, id)
}
func (a *App) SetPluginSettings(serverID, id string, values map[string]any) error {
	return a.panel.SetPluginSettings(a.bg(), serverID, id, values)
}
func (a *App) PluginTabs() ([]panel.TabInfo, error) { return a.panel.PluginTabs(a.bg()) }
func (a *App) RenderPluginTab(serverID, pluginID, tabID string) (string, error) {
	return a.panel.RenderPluginTab(a.bg(), serverID, pluginID, tabID)
}
func (a *App) PluginTabAction(serverID, pluginID, tabID, actionID string, values map[string]any) error {
	return a.panel.PluginTabAction(a.bg(), serverID, pluginID, tabID, actionID, values)
}
func (a *App) DeletePlugin(serverID, id string) error {
	return a.panel.DeletePlugin(a.bg(), serverID, id)
}

// InstallPlugin просит выбрать папку плагина и устанавливает её на сервер. Отмена выбора — (nil, nil).
func (a *App) InstallPlugin(serverID string) (*plugins.PluginInfo, error) {
	if a.ctx == nil {
		return nil, errors.New("Окно приложения ещё не готово")
	}
	dir, err := wruntime.OpenDirectoryDialog(a.ctx, wruntime.OpenDialogOptions{Title: "Выберите папку плагина"})
	if err != nil {
		return nil, errors.New("Не удалось открыть выбор папки")
	}
	if dir == "" {
		return nil, nil
	}
	return a.panel.InstallPluginDir(a.bg(), serverID, dir)
}

// ---- журнал ----

func (a *App) RecentLogs(limit int) ([]panel.LogEntry, error) {
	return a.panel.RecentLogs(a.bg(), limit)
}

// ClearLogs очищает журнал сервера serverID (пустой — всех онлайн-серверов).
func (a *App) ClearLogs(serverID string) error {
	return a.panel.ClearLogs(a.bg(), serverID)
}

// ---- перенос локальных аккаунтов ----

func (a *App) LegacyAccounts() ([]accounts.Public, error) { return a.panel.LegacyAccounts() }
func (a *App) MigrateAccounts(serverID string, ids []string) (panel.MigrateResult, error) {
	return a.panel.MigrateAccounts(a.bg(), serverID, ids)
}
