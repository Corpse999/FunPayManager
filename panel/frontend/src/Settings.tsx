import {FormEvent, useEffect, useRef, useState, type ReactNode} from 'react'
import {api, errMsg} from './api'
import {useApp} from './ctx'
import {ThemeControl} from './ThemeControl'
import {Field, SettingRow} from './ui'
import {setShowUserStatus, useShowUserStatus} from './prefs'
import {UpdateCard} from './UpdateCard'
import type {NotifySettings, PanelSettings} from './types'

const MIN_LEN = 8

function SettingsGroup(props: {title: string; children: ReactNode}) {
  return (
    <section className="set-section">
      <h3 className="set-section-title">{props.title}</h3>
      <div className="set-group">{props.children}</div>
    </section>
  )
}

function ChangePassword() {
  const app = useApp()
  const [open, setOpen] = useState(false)
  const [cur, setCur] = useState('')
  const [next, setNext] = useState('')
  const [next2, setNext2] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')

  function close() {
    setOpen(false)
    setCur('')
    setNext('')
    setNext2('')
    setError('')
  }

  async function submit(e: FormEvent) {
    e.preventDefault()
    if (busy) return
    setError('')
    if (cur === '') return setError('Введите текущий пароль')
    if (next.length < MIN_LEN) return setError(`Новый пароль должен быть не короче ${MIN_LEN} символов`)
    if (next !== next2) return setError('Новые пароли не совпадают')
    if (next === cur) return setError('Новый пароль совпадает с текущим')
    setBusy(true)
    try {
      await api.changePassword(cur, next)
      close()
      app.toast('success', 'Мастер-пароль изменён')
    } catch (err) {
      // если панель при этом закрылась (срок вышел или 5 ошибок подряд), экран пароля покажет событие session:locked
      setCur('')
      setError(errMsg(err))
    } finally {
      setBusy(false)
    }
  }

  return (
    <>
      <SettingRow title="Мастер-пароль" hint="Шифрует ключи доступа к серверам. Забытый пароль восстановить нельзя.">
        {!open && <button className="btn" onClick={() => setOpen(true)}>Сменить пароль</button>}
      </SettingRow>
      {open && (
        <form className="set-panel password-form" onSubmit={submit}>
          <div className="password-fields">
            <Field label="Текущий пароль">
              <input type="password" autoComplete="current-password" autoFocus value={cur} onChange={e => setCur(e.target.value)} disabled={busy} />
            </Field>
            <Field label="Новый пароль" hint={`Не короче ${MIN_LEN} символов`}>
              <input type="password" autoComplete="new-password" value={next} onChange={e => setNext(e.target.value)} disabled={busy} />
            </Field>
            <Field label="Повторите новый пароль">
              <input type="password" autoComplete="new-password" value={next2} onChange={e => setNext2(e.target.value)} disabled={busy} />
            </Field>
          </div>
          <ul className="set-notes">
            <li>Ключи доступа к серверам будут перешифрованы новым паролем.</li>
            <li>Бэкапы и синхронизированные копии хранилища останутся под старым паролем. Если пароль мог утечь, пересоздайте ключи доступа к серверам.</li>
            <li>Пароль не защищает шаблоны ответов (лежат в локальной базе без шифрования) и golden_key аккаунтов FunPay (хранятся на серверах).</li>
          </ul>
          {error && <div className="error-box">{error}</div>}
          <div className="set-panel-actions">
            <button className="btn primary" type="submit" disabled={busy}>{busy ? 'Смена пароля…' : 'Сменить пароль'}</button>
            <button className="btn" type="button" onClick={close} disabled={busy}>Отмена</button>
          </div>
        </form>
      )}
    </>
  )
}

function ChatPrefs() {
  const show = useShowUserStatus()
  return (
    <SettingRow
      as="label"
      title="Статус собеседника"
      hint="«В сети» или «был …» в шапке чата. Если выключить, профиль собеседника не загружается."
    >
      <input type="checkbox" role="switch" className="switch" checked={show} onChange={e => setShowUserStatus(e.target.checked)} />
    </SettingRow>
  )
}

// Настройки панели хранит Go. Изменение видно сразу и сохраняется по очереди; при ошибке возвращается сохранённое.
function usePanelSettings() {
  const app = useApp()
  const [value, setValue] = useState<PanelSettings | null>(null)
  const latest = useRef<PanelSettings | null>(null)
  const saved = useRef<PanelSettings | null>(null)
  const queue = useRef(Promise.resolve())
  const show = (v: PanelSettings | null) => { latest.current = v; setValue(v) }

  useEffect(() => {
    let alive = true
    api.getSettings().then(v => {
      if (!alive) return
      saved.current = v
      show(v)
    }).catch(e => { if (alive) app.toast('error', errMsg(e)) })
    return () => { alive = false }
  }, [app.toast])

  function change(f: (v: PanelSettings) => PanelSettings): Promise<void> {
    if (!latest.current) return Promise.resolve()
    const next = f(latest.current)
    show(next)
    queue.current = queue.current.then(async () => {
      try {
        await api.setSettings(next)
        saved.current = next
      } catch (e) {
        app.toast('error', errMsg(e))
        if (latest.current === next) show(saved.current)
      }
    })
    return queue.current
  }
  return {value, change}
}

type SettingsProps = ReturnType<typeof usePanelSettings>

const NOTIFY_KINDS: {key: 'messages' | 'orders' | 'failures' | 'plugins'; title: string; hint: string}[] = [
  {key: 'messages', title: 'Сообщения', hint: 'Новые сообщения покупателей и FunPay'},
  {key: 'orders', title: 'Заказы', hint: 'Покупатель оплатил заказ'},
  {key: 'failures', title: 'Сбои', hint: 'Ключ аккаунта недействителен, аккаунт или сервер недоступен дольше 30 секунд'},
  {key: 'plugins', title: 'Плагины', hint: 'Оповещения, которые присылают плагины'},
]

// Звуки самой Windows: какой файл играет, решает её звуковая схема.
const NOTIFY_SOUNDS: [string, string][] = [['', 'Стандартный'], ['message', 'Сообщение'], ['mail', 'Почта'], ['reminder', 'Напоминание']]

function NotifyPrefs({value, change}: SettingsProps) {
  const [problem, setProblem] = useState('')
  const enabled = value?.notify.enabled ?? false
  const check = () => { api.notificationsError().then(setProblem).catch(() => setProblem('')) }
  useEffect(() => { if (enabled) check(); else setProblem('') }, [enabled])

  const toggle = (key: Exclude<keyof NotifySettings, 'sound_name'>, on: boolean) => {
    change(v => ({...v, notify: {...v.notify, [key]: on}})).then(() => { if (key === 'enabled' && on) check() })
  }
  const app = useApp()
  const sound = enabled && (value?.notify.sound ?? false)
  const soundName = value?.notify.sound_name ?? ''
  const play = (name: string) => { api.playNotifySound(name).catch(e => app.toast('error', errMsg(e))) }
  const pick = (name: string) => {
    change(v => ({...v, notify: {...v.notify, sound_name: name}}))
    play(name)
  }
  return (
    <>
      <SettingRow as="label" title="Оповещения Windows"
        hint={problem ? <span className="danger-text">{problem}</span>
          : 'Приходят, даже если окно панели активно. Не приходят сообщения из чата, который открыт у вас на экране. При автоблокировке текст и имена скрыты, а после кнопки «Заблокировать» оповещений нет до ввода пароля.'}>
        <input type="checkbox" role="switch" className="switch" disabled={!value} checked={enabled} onChange={e => toggle('enabled', e.target.checked)} />
      </SettingRow>
      {NOTIFY_KINDS.map(k => (
        <SettingRow key={k.key} as="label" title={k.title} hint={k.hint}>
          <input type="checkbox" role="switch" className="switch" disabled={!enabled} checked={value?.notify[k.key] ?? false}
            onChange={e => toggle(k.key, e.target.checked)} />
        </SettingRow>
      ))}
      <SettingRow as="label" title="Звук" hint="Играет вместе с оповещением Windows. В режиме «Не беспокоить» звука нет.">
        <input type="checkbox" role="switch" className="switch" disabled={!enabled} checked={value?.notify.sound ?? false}
          onChange={e => toggle('sound', e.target.checked)} />
      </SettingRow>
      <SettingRow title="Мелодия" hint="Стандартные звуки Windows">
        <select aria-label="Мелодия оповещений" disabled={!sound} value={soundName} onChange={e => pick(e.target.value)}>
          {NOTIFY_SOUNDS.map(([key, label]) => <option key={key} value={key}>{label}</option>)}
        </select>
        <button className="btn" disabled={!sound} onClick={() => play(soundName)}>Прослушать</button>
      </SettingRow>
    </>
  )
}

const AUTO_LOCK: [number, string][] = [[0, 'Никогда'], [1, '1 минута'], [5, '5 минут'], [15, '15 минут'], [30, '30 минут'], [60, '1 час']]

function AutoLock({value, change}: SettingsProps) {
  return (
    <SettingRow as="label" title="Автоблокировка"
      hint="Экран пароля, если в окне панели не было действий. Связь с серверами и оповещения сохраняются. Кнопка «Заблокировать» отключает панель полностью.">
      <select aria-label="Автоблокировка" disabled={!value} value={value?.auto_lock_minutes ?? 0}
        onChange={e => { const minutes = Number(e.target.value); change(v => ({...v, auto_lock_minutes: minutes})) }}>
        {AUTO_LOCK.map(([m, label]) => <option key={m} value={m}>{label}</option>)}
      </select>
    </SettingRow>
  )
}

export function SettingsView() {
  const settings = usePanelSettings()
  return (
    <div className="page narrow">
      <div className="page-head"><h2>Настройки</h2></div>
      <SettingsGroup title="Интерфейс">
        <ThemeControl />
        <ChatPrefs />
      </SettingsGroup>
      <SettingsGroup title="Оповещения">
        <NotifyPrefs {...settings} />
      </SettingsGroup>
      <SettingsGroup title="Безопасность">
        <AutoLock {...settings} />
        <ChangePassword />
      </SettingsGroup>
      <SettingsGroup title="О программе">
        <UpdateCard />
      </SettingsGroup>
    </div>
  )
}
