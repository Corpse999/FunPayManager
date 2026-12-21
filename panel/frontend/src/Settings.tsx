import {FormEvent, useState, type ReactNode} from 'react'
import {api, errMsg} from './api'
import {useApp} from './ctx'
import {ThemeControl} from './ThemeControl'
import {Field, SettingRow} from './ui'
import {setShowUserStatus, useShowUserStatus} from './prefs'
import {UpdateCard} from './UpdateCard'

const MIN_LEN = 8

function SettingsGroup(props: {title: string; children: ReactNode}) {
  return (
    <section className="set-section">
      <h3 className="set-section-title">{props.title}</h3>
      <div className="set-group">{props.children}</div>
    </section>
  )
}

function ChangePassword(props: {onLocked: (notice: string) => void}) {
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
      setCur('')
      // после 5 неверных попыток подряд Go блокирует хранилище - уходим на экран входа, текст покажет он
      if (!(await api.isUnlocked().catch(() => true))) {
        props.onLocked(errMsg(err))
        return
      }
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

export function SettingsView(props: {onLocked: (notice: string) => void}) {
  return (
    <div className="page narrow">
      <div className="page-head"><h2>Настройки</h2></div>
      <SettingsGroup title="Интерфейс">
        <ThemeControl />
        <ChatPrefs />
      </SettingsGroup>
      <SettingsGroup title="Безопасность">
        <ChangePassword onLocked={props.onLocked} />
      </SettingsGroup>
      <SettingsGroup title="О программе">
        <UpdateCard />
      </SettingsGroup>
    </div>
  )
}
