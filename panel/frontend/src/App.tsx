import {useCallback, useEffect, useMemo, useRef, useState} from 'react'
import {EventsOn} from '../wailsjs/runtime/runtime'
import {api, errMsg} from './api'
import {AppCtx, Ctx, fpBus, pluginUiBus, ToastKind} from './ctx'
import {starsText} from './ui'
import {clearReviews, noteReview} from './reviews'
import {LockScreen} from './Lock'
import {SettingsView} from './Settings'
import {WindowBar, WindowControls} from './WindowBar'
import {AccountsView, STATE_LABEL, StatusDot} from './Accounts'
import {useActivity} from './activity'
import {ChatsView, clearChatUi, openChat} from './Chats'
import {LotsView} from './Lots'
import {PluginsView} from './Plugins'
import {PluginTabView} from './PluginTab'
import {LogView} from './Log'
import {ErrorBoundary} from './ErrorBoundary'
import {ServersView} from './Servers'
import type {Account, AccountStatus, Chat, FpEvent, LockEvent, PluginUIEvent, ServerInfo, TabInfo} from './types'

interface ToastItem {
  id: number
  kind: ToastKind
  text: string
}

const short = (s: string, n: number) => ([...s].length > n ? [...s].slice(0, n).join('') + '…' : s)

// Где пользователь остановился: экран пароля после бездействия возвращает его туда же.
const resume = {view: 'chats', accountId: ''}

function forgetSession() {
  resume.view = 'chats'
  resume.accountId = ''
  clearChatUi()
}

function Main(props: {onLocked: () => void; onIdle: () => void}) {
  const [servers, setServers] = useState<ServerInfo[]>([])
  const serversRef = useRef<ServerInfo[]>([])
  serversRef.current = servers
  const [accounts, setAccounts] = useState<Account[]>([])
  const [statuses, setStatuses] = useState<Record<string, AccountStatus>>({})
  const [accountId, setAccountId] = useState(resume.accountId)
  const [chats, setChats] = useState<Chat[]>([])
  const [chatsError, setChatsError] = useState('')
  // false, пока для текущего аккаунта не пришёл ни ответ, ни ошибка: пустой список ещё не значит «чатов нет»
  const [chatsLoaded, setChatsLoaded] = useState(false)
  const [tabs, setTabs] = useState<TabInfo[]>([])
  const [view, setView] = useState(resume.view)
  const [navOpen, setNavOpen] = useState(true)
  const [toasts, setToasts] = useState<ToastItem[]>([])
  const toastId = useRef(0)
  const accountIdRef = useRef('')
  const accountsRef = useRef<Account[]>([])
  const statusesRef = useRef<Record<string, AccountStatus>>({})
  accountIdRef.current = accountId
  accountsRef.current = accounts
  statusesRef.current = statuses
  resume.view = view
  resume.accountId = accountId
  useActivity(props.onIdle)

  const toast = useCallback((kind: ToastKind, text: string) => {
    const id = ++toastId.current
    setToasts(t => [...t.slice(-4), {id, kind, text}])
    window.setTimeout(() => setToasts(t => t.filter(x => x.id !== id)), kind === 'error' ? 8000 : 5000)
  }, [])

  const eventAt = useRef<Record<string, number>>({})

  const reloadAccounts = useCallback(async () => {
    const t0 = Date.now()
    try {
      const [list, st] = await Promise.all([api.listAccounts(), api.statuses()])
      setAccounts(list)
      // статус из более свежего события не затираем устаревшим ответом
      setStatuses(prev => Object.fromEntries(st.map(s => [s.account_id, (eventAt.current[s.account_id] ?? 0) > t0 && prev[s.account_id] ? prev[s.account_id] : s])))
      setAccountId(cur => (list.some(a => a.id === cur) ? cur : list[0]?.id ?? ''))
    } catch (e) {
      toast('error', errMsg(e))
    }
  }, [toast])

  const reloadServers = useCallback(async () => {
    try {
      setServers(await api.listServers())
    } catch (e) {
      toast('error', errMsg(e))
    }
  }, [toast])

  const reloadTabs = useCallback(() => {
    api.pluginTabs().then(setTabs).catch(() => setTabs([]))
  }, [])

  // чаты: загрузка по требованию (смена аккаунта, события), без постоянного опроса
  const chatTimer = useRef<number | undefined>(undefined)
  const chatSeq = useRef(0)
  const reloadChats = useCallback(() => {
    window.clearTimeout(chatTimer.current)
    chatTimer.current = window.setTimeout(async () => {
      const acc = accountIdRef.current
      if (!acc) return
      const seq = ++chatSeq.current
      try {
        const list = await api.getChats(acc)
        if (accountIdRef.current === acc && seq === chatSeq.current) {
          setChats(list)
          setChatsError('')
          setChatsLoaded(true)
        }
      } catch (e) {
        if (accountIdRef.current === acc && seq === chatSeq.current) {
          setChatsError(errMsg(e))
          setChatsLoaded(true)
        }
      }
    }, 150)
  }, [])
  useEffect(() => () => window.clearTimeout(chatTimer.current), [])

  useEffect(() => {
    reloadServers()
    reloadAccounts()
    reloadTabs()
  }, [reloadServers, reloadAccounts, reloadTabs])

  const accState = statuses[accountId]?.state
  // очищаем список чатов только при смене аккаунта
  useEffect(() => {
    chatSeq.current++
    setChats([])
    setChatsError('')
    setChatsLoaded(false)
  }, [accountId])
  // загружаем при смене аккаунта и при смене состояния, но ничего не стираем
  useEffect(() => {
    if (accountId && accState !== 'unauthorized' && accState !== 'disabled') reloadChats()
  }, [accountId, accState, reloadChats])

  useEffect(() => {
    const offs = [
      EventsOn('fp:event', (ev: FpEvent) => {
        noteReview(ev)
        fpBus.publish(ev)
        const name = accountsRef.current.find(a => a.id === ev.account_id)?.name ?? ''
        const prefix = accountsRef.current.length > 1 && name ? `[${name}] ` : ''
        if (ev.type === 'new_message' && ev.message && !ev.message.mine) {
          toast('info', `${prefix}${ev.message.author || 'Покупатель'}: ${short(ev.message.text, 80)}${ev.message.system && ev.message.stars ? ' ' + starsText(ev.message.stars) : ''}`)
        } else if (ev.type === 'new_order') {
          toast('success', `${prefix}Новый заказ. Активных продаж: ${ev.active_sales}`)
        }
        if (ev.account_id === accountIdRef.current && (ev.type === 'new_message' || ev.type === 'chats_changed')) reloadChats()
      }),
      EventsOn('fp:account_status', (st: AccountStatus) => {
        const prev = statusesRef.current[st.account_id]?.state
        eventAt.current[st.account_id] = Date.now()
        setStatuses(p => ({...p, [st.account_id]: st}))
        const name = accountsRef.current.find(a => a.id === st.account_id)?.name ?? 'Аккаунт'
        if (prev !== st.state) {
          if (st.state === 'offline') return
          if (st.state === 'error' || st.state === 'unauthorized') toast('error', `${name}: ${st.error || STATE_LABEL[st.state]}`)
          else if (st.state === 'online' && (prev === 'error' || prev === 'unauthorized')) toast('success', `${name}: соединение восстановлено`)
        }
      }),
      EventsOn('server:status', (si: ServerInfo) => {
        const prev = serversRef.current.find(x => x.id === si.id)?.state
        setServers(p => (p.some(x => x.id === si.id) ? p.map(x => (x.id === si.id ? si : x)) : [...p, si]))
        if (prev !== si.state) {
          if (prev === 'online' && si.state === 'offline') toast('error', `Сервер «${si.name}» недоступен${si.error ? ': ' + si.error : ''}`)
          else if (prev === 'offline' && si.state === 'online') toast('success', `Сервер «${si.name}» снова в сети`)
          if (si.state === 'online' || si.state === 'offline') reloadTabs()
          if (si.state === 'online') reloadAccounts() // до подключения список мог быть пустым или устаревшим
        }
      }),
      EventsOn('plugin:ui', (ev: PluginUIEvent) => {
        if (ev.kind === 'notify' && ev.text) {
          const sn = serversRef.current.length > 1 ? serversRef.current.find(x => x.id === ev.server_id)?.name : ''
          toast('info', `${sn ? sn + ' · ' : ''}${ev.plugin_id}: ${ev.text}`)
        }
        pluginUiBus.publish(ev)
      }),
    ]
    return () => {
      offs.forEach(f => f())
      clearReviews() // дальше уведомления об изменённых отзывах не слышны
    }
  }, [toast, reloadChats, reloadTabs, reloadAccounts])

  // щелчок по оповещению Windows: цель могла появиться, пока был открыт экран пароля
  useEffect(() => {
    const open = () => {
      api.takeNotifyTarget().then(t => {
        if (!t) return
        const known = accountsRef.current
        if (t.account_id && (known.length === 0 || known.some(a => a.id === t.account_id))) {
          setAccountId(t.account_id)
          if (t.chat_id) openChat(t.account_id, t.chat_id)
        }
        setView(t.view)
      }).catch(() => { /* панель успела закрыться: цель останется до ввода пароля */ })
    }
    open()
    return EventsOn('notify:open', open)
  }, [])

  const unread = useMemo(() => chats.filter(c => c.unread).length, [chats])

  const ctx: Ctx = {
    servers, reloadServers, accounts, statuses, accountId, setAccountId, reloadAccounts, chats, chatsLoaded, chatsError, reloadChats, toast, goto: setView,
  }

  async function lock() {
    try {
      await api.lock()
    } finally {
      props.onLocked()
    }
  }

  const st = statuses[accountId]
  const state = accounts.find(a => a.id === accountId)?.enabled === false ? 'disabled' : st?.state ?? 'connecting'
  const multiServer = servers.length > 1
  const tabKey = (t: TabInfo) => `tab:${t.server_id}:${t.plugin_id}:${t.id}`
  const serverName = (id: string) => servers.find(x => x.id === id)?.name ?? ''
  const activeTab = tabs.find(t => tabKey(t) === view)

  return (
    <AppCtx.Provider value={ctx}>
      <div className="shell">
        <header className="topbar">
          <button type="button" className="nav-toggle" aria-label={navOpen ? 'Свернуть меню' : 'Показать меню'} aria-expanded={navOpen} aria-controls="main-navigation" title={navOpen ? 'Свернуть меню' : 'Показать меню'} onClick={() => setNavOpen(open => !open)}>
            <svg viewBox="0 0 20 20" aria-hidden="true"><path d="M3 5h14M3 10h14M3 15h14" /></svg>
          </button>
          <div className="brand">FunPay Manager</div>
          <div className="account-box">
            <select aria-label="Аккаунт" value={accountId} onChange={e => setAccountId(e.target.value)} disabled={accounts.length === 0}>
              {accounts.length === 0 && <option value="">Нет аккаунтов</option>}
              {accounts.map(a => <option key={a.id} value={a.id}>{multiServer && a.server_name ? `${a.name} · ${a.server_name}` : a.name}</option>)}
            </select>
            {accountId && (
              <>
                <span className="status"><StatusDot state={state} /> {STATE_LABEL[state]}</span>
                {st?.username && <span className="muted">{st.username}</span>}
                {st?.balance && <span className="balance">{st.balance}</span>}
              </>
            )}
          </div>
          <div className="topbar-drag" aria-hidden="true" />
          <button className="btn" onClick={lock}>Заблокировать</button>
          <WindowControls />
        </header>
        <div className="body">
          <nav id="main-navigation" aria-label="Разделы" className={'nav' + (navOpen ? '' : ' collapsed')}>
            <NavItem id="chats" label="Чаты" view={view} setView={setView} unread={unread} />
            <NavItem id="lots" label="Лоты" view={view} setView={setView} />
            <NavItem id="servers" label="Серверы" view={view} setView={setView} />
            <NavItem id="accounts" label="Аккаунты" view={view} setView={setView} />
            <NavItem id="plugins" label="Плагины" view={view} setView={setView} />
            <NavItem id="log" label="Журнал" view={view} setView={setView} />
            <NavItem id="settings" label="Настройки" view={view} setView={setView} />
            {/* Название вкладки задаёт плагин, поэтому рядом всегда его id: вкладка не должна сойти за раздел приложения. */}
            {tabs.length > 0 && <div className="nav-group"><span className="nav-label">Вкладки плагинов</span></div>}
            {tabs.map(t => (
              <NavItem key={tabKey(t)} id={tabKey(t)} label={t.title} view={view} setView={setView}
                owner={`плагин ${t.plugin_id}` + (multiServer && serverName(t.server_id) ? ` · ${serverName(t.server_id)}` : '')} />
            ))}
          </nav>
          <main className="content">
            {/* сбой одного раздела не должен закрывать меню и «Заблокировать» */}
            <ErrorBoundary key={view} resetKey={accountId}>
            {view === 'chats' && <ChatsView />}
            {view === 'lots' && <LotsView />}
            {view === 'servers' && <ServersView />}
            {view === 'accounts' && <AccountsView />}
            {view === 'plugins' && <PluginsView onChanged={reloadTabs} />}
            {view === 'log' && <LogView />}
            {view === 'settings' && <SettingsView />}
            {activeTab && <PluginTabView key={tabKey(activeTab)} serverId={activeTab.server_id} pluginId={activeTab.plugin_id} tabId={activeTab.id} title={activeTab.title} />}
            </ErrorBoundary>
          </main>
        </div>
        <div className="toasts" aria-live="polite">
          {toasts.map(t => <div key={t.id} className={'toast ' + t.kind}>{t.text}</div>)}
        </div>
      </div>
    </AppCtx.Provider>
  )
}

function NavItem(props: {id: string; label: string; view: string; setView: (v: string) => void; unread?: number; owner?: string}) {
  const icon = props.id.startsWith('tab:') ? 'tab' : props.id
  const paths: Record<string, React.ReactNode> = {
    chats: <path d="M21 11.5a8.4 8.4 0 0 1-8.5 8.5 9 9 0 0 1-4-.9L3 21l1.9-5.5a9 9 0 0 1-.9-4A8.4 8.4 0 0 1 12.5 3h.5a8.4 8.4 0 0 1 8 8z" />,
    lots: <><path d="M20 12V5a2 2 0 0 0-2-2h-7L3 11l10 10z" /><circle cx="16" cy="8" r="1" /></>,
    servers: <><rect x="3" y="4" width="18" height="6" rx="1.5" /><rect x="3" y="14" width="18" height="6" rx="1.5" /><path d="M7 7h.01M7 17h.01" /></>,
    accounts: <><circle cx="9" cy="8" r="3" /><path d="M3 20v-2a6 6 0 0 1 12 0v2M16 5a3 3 0 0 1 0 6M17 14a5 5 0 0 1 4 5v1" /></>,
    plugins: <><path d="M12 3v3M12 18v3M3 12h3M18 12h3" /><rect x="7" y="7" width="10" height="10" rx="2" /></>,
    tab: <><rect x="3" y="4" width="18" height="16" rx="2" /><path d="M3 9h18" /></>,
    log: <><path d="M6 3h9l4 4v14H6zM15 3v5h4M9 12h7M9 16h7" /></>,
    settings: <><circle cx="12" cy="12" r="3" /><path d="M12 2v2M12 20v2M4.93 4.93l1.42 1.42m11.3 11.3 1.42 1.42M2 12h2m16 0h2M4.93 19.07l1.42-1.42m11.3-11.3 1.42-1.42" /><circle cx="12" cy="12" r="8" /></>,
  }
  const accessibleLabel = props.unread ? `${props.label}, непрочитанных: ${props.unread}` : props.owner ? `${props.owner}: ${props.label}` : props.label
  return (
    <button type="button" className={'nav-item' + (icon === 'tab' ? ' plugin-tab' : '') + (props.view === props.id ? ' active' : '')} onClick={() => props.setView(props.id)} title={accessibleLabel} aria-label={accessibleLabel} aria-current={props.view === props.id ? 'page' : undefined}>
      <svg className="nav-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.5" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">{paths[icon]}</svg>
      <span className="nav-label"><bdi>{props.label}</bdi>{props.owner && <span className="nav-owner">{props.owner}</span>}</span>
      {!!props.unread && <span className="badge">{props.unread}</span>}
    </button>
  )
}

export default function App() {
  const [phase, setPhase] = useState<'boot' | 'lock' | 'main'>('boot')
  const [exists, setExists] = useState(true)
  const [bootError, setBootError] = useState('')
  const [lockNotice, setLockNotice] = useState('')
  const [idle, setIdle] = useState(false)

  const boot = useCallback(async () => {
    try {
      if (await api.isUnlocked()) return setPhase('main')
      setExists(await api.vaultExists())
      setPhase('lock')
    } catch (e) {
      setBootError(errMsg(e))
    }
  }, [])

  useEffect(() => {
    boot()
  }, [boot])

  // full — сессия завершена: забываем всё, что в ней было открыто
  const showLock = useCallback((full: boolean, notice = '') => {
    if (full) forgetSession()
    setIdle(!full)
    setLockNotice(notice)
    setExists(true)
    setPhase('lock')
  }, [])
  const onIdle = useCallback(() => showLock(false), [showLock])
  useEffect(() => EventsOn('session:locked', (e: LockEvent) => showLock(e.full, e.reason)), [showLock])

  if (!bootError && phase === 'main') return <Main onLocked={() => showLock(true)} onIdle={onIdle} />
  return (
    <div className="app-frame">
      <WindowBar />
      <div className="app-content">
        {bootError ? <div className="lock-wrap"><div className="error-box">{bootError}</div></div>
          : phase === 'boot' ? <div className="lock-wrap"><div className="muted">Загрузка…</div></div>
          : <LockScreen exists={exists} notice={lockNotice} idle={idle} onUnlocked={() => { setLockNotice(''); setPhase('main') }} />}
      </div>
    </div>
  )
}
