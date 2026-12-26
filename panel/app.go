package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"time"

	"github.com/wailsapp/wails/v2/pkg/options"
	wruntime "github.com/wailsapp/wails/v2/pkg/runtime"

	"funpay-manager/internal/accounts"
	"funpay-manager/internal/core"
	"funpay-manager/internal/nodeapi"
	"funpay-manager/internal/panel"
	"funpay-manager/internal/plugins"
	"funpay-manager/internal/updater"
	"funpay-manager/internal/winui"
)

// App — тонкий слой биндингов Wails: вся логика в internal/panel (ключи нод, проксирование вызовов).
type App struct {
	ctx    context.Context
	panel  *panel.Panel
	upd    *updater.Updater
	toasts *toaster
}

// NewApp создаёт панель в каталоге данных пользователя.
func NewApp(dir string) (*App, error) {
	a := &App{upd: updater.New()}
	a.toasts = newToaster(dir, a.openNotification)
	p, err := panel.New(panel.Config{
		Dir: dir,
		Emit: func(name string, data any) {
			if a.ctx != nil {
				wruntime.EventsEmit(a.ctx, name, data)
			}
		},
		Notify: a.toasts.push,
		WindowActive: func() bool {
			return a.ctx != nil && winui.IsForeground() && !wruntime.WindowIsMinimised(a.ctx)
		},
	})
	if err != nil {
		return nil, err
	}
	a.panel = p
	return a, nil
}

func (a *App) startup(ctx context.Context) {
	a.ctx = ctx
	go a.toasts.run(ctx)
}

// bg — контекст вызовов: отменяется при закрытии приложения.
func (a *App) bg() context.Context {
	if a.ctx == nil {
		return context.Background()
	}
	return a.ctx
}

// onSecondInstance вызывается в уже запущенной копии, когда пользователь запускает вторую:
// вторая копия завершается, а окно первой разворачивается и выводится на передний план.
func (a *App) onSecondInstance(options.SecondInstanceData) { a.raiseWindow() }

// openNotification — щелчок по оповещению: показать окно и то, о чём оно сообщало.
func (a *App) openNotification(id string) {
	open := a.panel.OpenNotification(id)
	a.raiseWindow()
	if open {
		wruntime.EventsEmit(a.ctx, "notify:open")
	}
}

func (a *App) raiseWindow() {
	ctx := a.ctx
	if ctx == nil {
		return
	}
	if wruntime.WindowIsMinimised(ctx) { // у развёрнутого окна этот вызов сбросил бы размер
		wruntime.WindowUnminimise(ctx)
	}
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

// Activity — пользователь что-то сделал в окне. false — панель закрыта экраном пароля.
func (a *App) Activity() bool { return a.panel.Activity() }

// ---- настройки и оповещения ----

func (a *App) GetSettings() (panel.Settings, error) { return a.panel.GetSettings() }
func (a *App) SetSettings(in panel.Settings) error  { return a.panel.SetSettings(in) }

// NotificationsError — почему Windows не показывает оповещения; пусто — работают или выключены.
func (a *App) NotificationsError() string {
	st, err := a.panel.GetSettings()
	if err != nil || !st.Notify.Enabled {
		return ""
	}
	if err := a.toasts.check(); err != nil {
		return "Windows не показывает оповещения: " + err.Error()
	}
	return ""
}

// PlayNotifySound проигрывает звук оповещений name из настроек.
func (a *App) PlayNotifySound(name string) error {
	event, err := a.panel.NotifySound(name)
	if err != nil {
		return err
	}
	return winui.PlaySound(event)
}

// OpenedChat — какой чат сейчас открыт в окне; пустой аккаунт — никакой. О сообщениях в нём оповещать не нужно.
func (a *App) OpenedChat(accountID string, chatID int64) { a.panel.OpenedChat(accountID, chatID) }

// TakeNotifyTarget — что открыть после щелчка по оповещению; nil — ничего.
func (a *App) TakeNotifyTarget() (*panel.NotifyTarget, error) { return a.panel.TakeNotifyTarget() }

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

// OrderReview — отзыв покупателя к заказу (кнопка в чате).
func (a *App) OrderReview(accountID, orderID string) (core.OrderReviewDTO, error) {
	return a.panel.OrderReview(a.bg(), accountID, orderID)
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
func (a *App) SaveLot(accountID string, lotID, nodeID int64, values, base map[string]any) (*core.SaveLotResult, error) {
	return a.panel.SaveLot(a.bg(), accountID, lotID, nodeID, values, base)
}
func (a *App) DeleteLot(accountID string, lotID int64) error {
	return a.panel.DeleteLot(a.bg(), accountID, lotID)
}
func (a *App) RaiseLots(accountID string, nodeID int64) (*core.RaiseResult, error) {
	return a.panel.RaiseLots(a.bg(), accountID, nodeID)
}

func (a *App) AutoRaise(accountID string) (core.AutoRaiseDTO, error) {
	return a.panel.AutoRaise(a.bg(), accountID)
}
func (a *App) SetAutoRaise(accountID string, on bool) (core.AutoRaiseDTO, error) {
	return a.panel.SetAutoRaise(a.bg(), accountID, on)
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
	if !a.panel.IsUnlocked() {
		return nil, core.ErrLocked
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

// ---- обновление ноды ----

// NodeUpdateStatus — можно ли обновить ноду сервера из панели и как идёт обновление.
func (a *App) NodeUpdateStatus(serverID string) (nodeapi.UpdateStatus, error) {
	return a.panel.NodeUpdateStatus(a.bg(), serverID)
}

// NodeVersions — опубликованные версии, на которые можно перевести ноду сервера.
func (a *App) NodeVersions(serverID string) ([]updater.NodeVersion, error) {
	// Версию спрашиваем у самой ноды: известная панели обновляется только после переподключения.
	st, err := a.panel.NodeUpdateStatus(a.bg(), serverID)
	if err != nil {
		return nil, err
	}
	return a.upd.NodeVersions(a.bg(), st.Current)
}

// UpdateNode после подтверждения в системном диалоге просит ноду перейти на версию version.
// false без ошибки — пользователь отказался. Подтверждение спрашивает Go, а не страница, как и в InstallUpdate.
func (a *App) UpdateNode(serverID, version string) (bool, error) {
	if a.ctx == nil {
		return false, errors.New("Окно приложения ещё не готово")
	}
	s, err := a.panel.Server(serverID)
	if err != nil {
		return false, err
	}
	st, err := a.panel.NodeUpdateStatus(a.ctx, serverID)
	if err != nil {
		return false, err
	}
	from := ""
	if nodeapi.ValidVersion(st.Current) { // текст присылает нода, в системном диалоге ему не место
		from = " с версии " + st.Current
	}
	versions, err := a.upd.NodeVersions(a.ctx, st.Current)
	if err != nil {
		return false, err
	}
	i := slices.IndexFunc(versions, func(v updater.NodeVersion) bool { return v.Version == version })
	if i < 0 {
		return false, errors.New("Такой версии нет среди опубликованных")
	}
	text := "Перевести ноду «" + s.Name + "»" + from + " на версию " + version + "?\n\n" +
		"На время обновления нода остановится, автоответы работать не будут. Перед обновлением сервер сделает копию данных, " +
		"а при неудаче сам вернёт прежнюю версию."
	if versions[i].Relation == "older" {
		text += "\n\nЭта версия старше установленной: в ней может не быть последних исправлений безопасности."
	}
	if versions[i].AbovePanel {
		text += "\n\nЭта версия новее панели: панель может не подключиться к ноде, пока вы не обновите и её."
	}
	answer, err := wruntime.MessageDialog(a.ctx, wruntime.MessageDialogOptions{
		Type: wruntime.QuestionDialog, Title: "Обновление ноды", Message: text,
		DefaultButton: "No"}) // случайный Enter не должен запустить обновление
	if err != nil {
		return false, errors.New("Не удалось показать окно подтверждения")
	}
	if answer != "Yes" {
		return false, nil
	}
	return true, a.panel.StartNodeUpdate(a.ctx, serverID, version)
}

// ---- обновления ----

// AppVersion — версия панели ("dev" для сборки из исходников).
func (a *App) AppVersion() string { return updater.Version }

// CheckUpdate запрашивает последний релиз на GitHub.
func (a *App) CheckUpdate() (updater.Info, error) { return a.upd.Check(a.bg()) }

// OpenReleasePage открывает в браузере страницу последнего релиза (адрес строится в Go, не приходит из интерфейса).
func (a *App) OpenReleasePage() {
	if a.ctx != nil {
		wruntime.BrowserOpenURL(a.ctx, a.upd.ReleasePage())
	}
}

// InstallUpdate после подтверждения в системном диалоге скачивает и устанавливает последнюю версию,
// затем перезапускает приложение. false без ошибки — пользователь отказался.
// Подтверждение спрашивает Go, а не страница: вызов из WebView сам по себе обновление не запускает.
// Ход загрузки приходит событиями "update:progress".
func (a *App) InstallUpdate() (bool, error) {
	if a.ctx == nil {
		return false, errors.New("Окно приложения ещё не готово")
	}
	ctx := a.ctx
	answer, err := wruntime.MessageDialog(ctx, wruntime.MessageDialogOptions{
		Type:    wruntime.QuestionDialog,
		Title:   "Обновление FunPay Manager",
		Message: "Скачать и установить новую версию? После установки программа перезапустится.",
	})
	if err != nil {
		return false, errors.New("Не удалось показать окно подтверждения")
	}
	if answer != "Yes" {
		return false, nil
	}
	if _, err := a.upd.Install(ctx, func(p updater.Progress) { wruntime.EventsEmit(ctx, "update:progress", p) }); err != nil {
		return false, err
	}
	const manual = "Обновление установлено. Перезапустите программу вручную"
	exe, err := a.upd.Executable()
	if err != nil {
		return false, errors.New(manual)
	}
	// Новая копия ждёт завершения этой: иначе её остановит блокировка единственного экземпляра.
	cmd := exec.Command(exe, waitPidFlag+strconv.Itoa(os.Getpid()))
	cmd.Dir = filepath.Dir(exe)
	if err := cmd.Start(); err != nil {
		return false, errors.New(manual)
	}
	_ = cmd.Process.Release()
	go func() {
		time.Sleep(300 * time.Millisecond) // дать интерфейсу получить ответ
		wruntime.Quit(ctx)
	}()
	return true, nil
}

// ---- перенос локальных аккаунтов ----

func (a *App) LegacyAccounts() ([]accounts.Public, error) { return a.panel.LegacyAccounts() }
func (a *App) MigrateAccounts(serverID string, ids []string) (panel.MigrateResult, error) {
	return a.panel.MigrateAccounts(a.bg(), serverID, ids)
}
