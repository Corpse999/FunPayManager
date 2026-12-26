package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"funpay-manager/internal/core"
	"funpay-manager/internal/nodeapi"
)

// Вызовы core выполняются с context.Background(): обрыв связи с панелью не должен прерывать
// операцию на полпути (например, отправку сообщения); таймауты есть внутри core.
var bg = context.Background()

var (
	errUnknownMethod = errors.New(nodeapi.UnknownMethodText)
	errBadParams     = errors.New("некорректные параметры")
)

// handler разбирает параметры и вызывает core. Ошибка errBadParams — ошибка протокола (HTTP 400),
// любая другая — ошибка приложения (HTTP 200 + error).
type handler func(raw json.RawMessage) (any, error)

func decode[P any](raw json.RawMessage) (P, error) {
	var p P
	if len(raw) == 0 || string(raw) == "null" {
		return p, nil
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return p, fmt.Errorf("%w: %v", errBadParams, err)
	}
	return p, nil
}

// val: метод с параметрами и значением в результате.
func val[P, R any](f func(P) (R, error)) handler {
	return func(raw json.RawMessage) (any, error) {
		p, err := decode[P](raw)
		if err != nil {
			return nil, err
		}
		return f(p)
	}
}

// act: метод с параметрами без результата (null).
func act[P any](f func(P) error) handler {
	return func(raw json.RawMessage) (any, error) {
		p, err := decode[P](raw)
		if err != nil {
			return nil, err
		}
		return nil, f(p)
	}
}

// get: метод без параметров.
func get[R any](f func() (R, error)) handler {
	return func(json.RawMessage) (any, error) { return f() }
}

// arr превращает nil-срез в пустой массив: панель ожидает [] вместо null.
func arr[T any](v []T, err error) (any, error) {
	if err != nil {
		return nil, err
	}
	if v == nil {
		v = []T{}
	}
	return v, nil
}

func listOf[P, T any](f func(P) ([]T, error)) handler {
	return val(func(p P) (any, error) { return arr(f(p)) })
}

func methods(c *core.Core, u *updates) map[string]handler {
	return map[string]handler{
		nodeapi.MAccountsList:     get(func() (any, error) { return arr(c.ListAccounts()) }),
		nodeapi.MAccountsAdd:      val(c.AddAccount),
		nodeapi.MAccountsImport:   val(c.ImportAccount),
		nodeapi.MAccountsUpdate:   val(c.UpdateAccount),
		nodeapi.MAccountsDelete:   act(func(p nodeapi.IDParams) error { return c.DeleteAccount(p.ID) }),
		nodeapi.MAccountsStatuses: get(func() (any, error) { return arr(c.Statuses()) }),

		nodeapi.MChatsList: listOf(func(p nodeapi.AccountParams) ([]core.ChatDTO, error) {
			return c.GetChats(bg, p.AccountID)
		}),
		nodeapi.MChatsHistory: listOf(func(p nodeapi.ChatHistoryParams) ([]core.MessageDTO, error) {
			return c.GetChatHistory(bg, p.AccountID, p.ChatID, p.BeforeID)
		}),
		nodeapi.MChatsImage: val(func(p nodeapi.ChatImageParams) (string, error) {
			return c.GetChatImage(bg, p.AccountID, p.URL)
		}),
		nodeapi.MChatsSend: act(func(p nodeapi.ChatSendParams) error {
			return c.SendMessage(bg, p.AccountID, p.ChatID, p.Text)
		}),
		nodeapi.MChatsRead: act(func(p nodeapi.ChatParams) error {
			return c.MarkChatRead(bg, p.AccountID, p.ChatID)
		}),
		nodeapi.MUserStatus: val(func(p nodeapi.UserStatusParams) (core.UserStatusDTO, error) {
			return c.GetUserStatus(bg, p.AccountID, p.UserID)
		}),

		nodeapi.MOrdersReview: val(func(p nodeapi.OrderParams) (core.OrderReviewDTO, error) {
			return c.OrderReview(bg, p.AccountID, p.OrderID)
		}),

		nodeapi.MLotsList: listOf(func(p nodeapi.AccountParams) ([]core.LotDTO, error) {
			return c.GetLots(bg, p.AccountID)
		}),
		nodeapi.MLotsForm: val(func(p nodeapi.LotParams) (*core.LotFormDTO, error) {
			return c.GetLotForm(bg, p.AccountID, p.LotID)
		}),
		// CategoryID панели — это nodeID FunPay в core
		nodeapi.MLotsNewForm: val(func(p nodeapi.CategoryParams) (*core.LotFormDTO, error) {
			return c.GetNewLotForm(bg, p.AccountID, p.CategoryID)
		}),
		nodeapi.MLotsSave: val(func(p nodeapi.LotSaveParams) (*core.SaveLotResult, error) {
			return c.SaveLot(bg, p.AccountID, p.LotID, p.CategoryID, p.Values, p.Base)
		}),
		nodeapi.MLotsDelete: act(func(p nodeapi.LotParams) error { return c.DeleteLot(bg, p.AccountID, p.LotID) }),
		nodeapi.MLotsRaise: val(func(p nodeapi.CategoryParams) (*core.RaiseResult, error) {
			return c.RaiseLots(bg, p.AccountID, p.CategoryID)
		}),
		nodeapi.MLotsAutoRaise: val(func(p nodeapi.AccountParams) (core.AutoRaiseDTO, error) { return c.AutoRaise(p.AccountID) }),
		nodeapi.MLotsSetAutoRaise: val(func(p nodeapi.AutoRaiseParams) (core.AutoRaiseDTO, error) {
			return c.SetAutoRaise(p.AccountID, p.Enabled)
		}),

		nodeapi.MPluginsList:      get(func() (any, error) { return arr(c.ListPlugins()) }),
		nodeapi.MPluginsEnable:    act(func(p nodeapi.IDParams) error { return c.EnablePlugin(p.ID) }),
		nodeapi.MPluginsDisable:   act(func(p nodeapi.IDParams) error { return c.DisablePlugin(p.ID) }),
		nodeapi.MPluginsReload:    act(func(p nodeapi.IDParams) error { return c.ReloadPlugin(p.ID) }),
		nodeapi.MPluginsReloadAll: get(func() (any, error) { return arr(c.ReloadPlugins()) }),
		nodeapi.MPluginsSettings: val(func(p nodeapi.IDParams) (any, error) {
			return arr(c.PluginSettings(p.ID))
		}),
		nodeapi.MPluginsSetSettings: act(func(p nodeapi.PluginSettingsParams) error {
			return c.SetPluginSettings(p.ID, p.Values)
		}),
		nodeapi.MPluginsTabs: get(func() (any, error) { return arr(c.PluginTabs()) }),
		nodeapi.MPluginsRenderTab: val(func(p nodeapi.TabParams) (string, error) {
			return c.RenderPluginTab(p.PluginID, p.TabID)
		}),
		nodeapi.MPluginsTabAction: act(func(p nodeapi.TabActionParams) error {
			return c.PluginTabAction(p.PluginID, p.TabID, p.ActionID, p.Values)
		}),
		nodeapi.MPluginsInstall: val(func(p nodeapi.PluginInstallParams) (any, error) {
			return c.InstallPlugin(p.Files)
		}),
		nodeapi.MPluginsDelete: act(func(p nodeapi.IDParams) error { return c.DeletePlugin(p.ID) }),

		nodeapi.MLogsRecent: listOf(func(p nodeapi.LogsParams) ([]core.LogDTO, error) {
			return c.RecentLogs(p.Limit)
		}),
		nodeapi.MLogsClear: get(func() (any, error) { return nil, c.ClearLogs() }),

		nodeapi.MNodeUpdate:       act(func(p nodeapi.UpdateParams) error { return u.request(p.Version) }),
		nodeapi.MNodeUpdateStatus: get(func() (any, error) { return u.status(), nil }),
	}
}
