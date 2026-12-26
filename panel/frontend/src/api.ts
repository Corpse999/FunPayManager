import * as App from '../wailsjs/go/main/App'
import type {
  Account, AccountInput, AccountPublic, AccountStatus, AutoRaise, Chat, LogEntry, Lot, LotForm, MigrateResult, Message, NodeUpdateStatus, NodeVersion, NotifyTarget, OrderReview, PanelSettings, PluginInfo,
  RaiseResult, SaveLotResult, ServerInfo, ServerSecret, SettingView, TabInfo, Template, UpdateInfo, UserStatus,
} from './types'

/** Приводит ошибку, пришедшую из Go (строка) или из JS, к тексту для пользователя. */
export function errMsg(e: unknown): string {
  if (typeof e === 'string') return e
  if (e instanceof Error) return e.message
  return 'Неизвестная ошибка'
}

// Сгенерированные типы Wails — классы; наши интерфейсы структурно совместимы с ними.
const c = <T,>(p: Promise<unknown>) => p as Promise<T>
// Список: нода может прислать null вместо пустого массива, интерфейс от этого падать не должен.
const list = <T,>(p: Promise<unknown>) => p.then(v => (Array.isArray(v) ? v as T[] : []))

// Вызовы Go выполняются параллельно и могут обогнать друг друга, а «чат закрыт» не должно прийти раньше «чат открыт».
let openedChat: Promise<unknown> = Promise.resolve()

export const api = {
  vaultExists: () => App.VaultExists(),
  isUnlocked: () => App.IsUnlocked(),
  createVault: (pwd: string) => App.CreateVault(pwd),
  unlock: (pwd: string) => App.Unlock(pwd),
  lock: () => App.Lock(),
  changePassword: (oldPwd: string, newPwd: string) => App.ChangePassword(oldPwd, newPwd),

  /** Пользователь что-то сделал в окне; false — панель закрыта экраном пароля. */
  activity: () => App.Activity(),

  /** Какой чат сейчас на экране (пустой аккаунт — никакой): о сообщениях в нём Windows не оповещает. */
  openedChat: (accountId: string, chatId: number) => {
    openedChat = openedChat.then(() => App.OpenedChat(accountId, chatId)).catch(() => undefined)
  },

  getSettings: () => c<PanelSettings>(App.GetSettings()),
  setSettings: (s: PanelSettings) => App.SetSettings(s as never),
  /** Почему Windows не показывает оповещения; пустая строка — всё в порядке. */
  notificationsError: () => App.NotificationsError(),
  playNotifySound: (name: string) => App.PlayNotifySound(name),
  /** Что открыть после щелчка по оповещению (отдаётся один раз). */
  takeNotifyTarget: () => c<NotifyTarget | null>(App.TakeNotifyTarget()),

  listServers: () => list<ServerInfo>(App.ListServers()),
  addServer: (name: string, address: string) => c<ServerSecret>(App.AddServer(name, address)),
  updateServer: (id: string, name: string, address: string) => c<ServerInfo>(App.UpdateServer(id, name, address)),
  deleteServer: (id: string) => App.DeleteServer(id),
  serverSecret: (id: string) => c<ServerSecret>(App.ServerSecret(id)),
  nodeUpdateStatus: (id: string) => c<NodeUpdateStatus>(App.NodeUpdateStatus(id)),
  nodeVersions: (id: string) => list<NodeVersion>(App.NodeVersions(id)),
  /** Спрашивает подтверждение и запускает обновление ноды. false — пользователь отказался. */
  updateNode: (id: string, version: string) => App.UpdateNode(id, version),

  listAccounts: () => list<Account>(App.ListAccounts()),
  addAccount: (a: AccountInput) => c<Account>(App.AddAccount(a as never)),
  updateAccount: (a: AccountInput) => c<Account>(App.UpdateAccount(a as never)),
  deleteAccount: (id: string) => App.DeleteAccount(id),
  statuses: () => list<AccountStatus>(App.AccountStatuses()),

  getChats: (acc: string) => list<Chat>(App.GetChats(acc)),
  getChatHistory: (acc: string, chat: number, before: number) => list<Message>(App.GetChatHistory(acc, chat, before)),
  getChatImage: (acc: string, url: string) => App.GetChatImage(acc, url),
  sendMessage: (acc: string, chat: number, text: string) => App.SendMessage(acc, chat, text),
  markChatRead: (acc: string, chat: number) => App.MarkChatRead(acc, chat),
  getUserStatus: (acc: string, user: number) => c<UserStatus>(App.GetUserStatus(acc, user)),
  orderReview: (acc: string, order: string) => c<OrderReview>(App.OrderReview(acc, order)),

  listTemplates: () => list<Template>(App.ListTemplates()),
  addTemplate: (title: string, text: string) => c<Template>(App.AddTemplate(title, text)),
  updateTemplate: (id: number, title: string, text: string) => App.UpdateTemplate(id, title, text),
  deleteTemplate: (id: number) => App.DeleteTemplate(id),

  getLots: (acc: string) => list<Lot>(App.GetLots(acc)),
  getLotForm: (acc: string, id: number) => c<LotForm>(App.GetLotForm(acc, id)),
  getNewLotForm: (acc: string, node: number) => c<LotForm>(App.GetNewLotForm(acc, node)),
  saveLot: (acc: string, lot: number, node: number, values: Record<string, string | boolean | string[]>, base: Record<string, string | boolean | string[]>) =>
    c<SaveLotResult>(App.SaveLot(acc, lot, node, values, base)),
  deleteLot: (acc: string, lot: number) => App.DeleteLot(acc, lot),
  raiseLots: (acc: string, node: number) => c<RaiseResult>(App.RaiseLots(acc, node)),
  autoRaise: (acc: string) => c<AutoRaise>(App.AutoRaise(acc)),
  setAutoRaise: (acc: string, on: boolean) => c<AutoRaise>(App.SetAutoRaise(acc, on)),

  listPlugins: (sid: string) => list<PluginInfo>(App.ListPlugins(sid)),
  enablePlugin: (sid: string, id: string) => App.EnablePlugin(sid, id),
  disablePlugin: (sid: string, id: string) => App.DisablePlugin(sid, id),
  reloadPlugin: (sid: string, id: string) => App.ReloadPlugin(sid, id),
  reloadPlugins: (sid: string) => list<PluginInfo>(App.ReloadPlugins(sid)),
  pluginSettings: (sid: string, id: string) => list<SettingView>(App.PluginSettings(sid, id)),
  setPluginSettings: (sid: string, id: string, v: Record<string, unknown>) => App.SetPluginSettings(sid, id, v),
  pluginTabs: () => list<TabInfo>(App.PluginTabs()),
  renderPluginTab: (sid: string, p: string, t: string) => App.RenderPluginTab(sid, p, t),
  pluginTabAction: (sid: string, p: string, t: string, a: string, v: Record<string, unknown>) => App.PluginTabAction(sid, p, t, a, v),
  /** Открывает системный диалог выбора папки; null — пользователь отменил. */
  installPlugin: (sid: string) => c<PluginInfo | null>(App.InstallPlugin(sid)),
  deletePlugin: (sid: string, id: string) => App.DeletePlugin(sid, id),

  recentLogs: (n: number) => list<LogEntry>(App.RecentLogs(n)),
  clearLogs: (serverID: string) => App.ClearLogs(serverID),

  legacyAccounts: () => list<AccountPublic>(App.LegacyAccounts()),
  migrateAccounts: (serverId: string, ids: string[]) => c<MigrateResult>(App.MigrateAccounts(serverId, ids)),

  appVersion: () => App.AppVersion(),
  checkUpdate: () => c<UpdateInfo>(App.CheckUpdate()),
  /** Спрашивает подтверждение, скачивает и ставит обновление. true — приложение перезапускается, false — пользователь отказался. */
  installUpdate: () => App.InstallUpdate(),
  openReleasePage: () => App.OpenReleasePage(),
}
