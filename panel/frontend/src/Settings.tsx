import {FormEvent, useState} from 'react'
import {api, errMsg} from './api'
import {useApp} from './ctx'
import {ThemeControl} from './ThemeControl'
import {Field} from './ui'
import {setShowUserStatus, useShowUserStatus} from './prefs'
import {UpdateCard} from './UpdateCard'

const MIN_LEN = 8

function ChangePasswordForm(props: {onLocked: (notice: string) => void}) {
  const app = useApp()
  const [cur, setCur] = useState('')
  const [next, setNext] = useState('')
  const [next2, setNext2] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')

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
      setCur('')
      setNext('')
      setNext2('')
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
    <form className="password-form" onSubmit={submit}>
      <p className="muted small">
        Ключи доступа к серверам будут перешифрованы новым паролем. Восстановить забытый пароль нельзя.
        Старые копии файла хранилища (бэкапы, синхронизация) остаются под старым паролем: если подозреваете утечку,
        пересоздайте ключи доступа к серверам. Шаблоны ответов лежат в локальной базе без шифрования. Аккаунты FunPay (golden_key) хранятся на серверах и этим паролем не защищены.
      </p>
      <Field label="Текущий пароль">
        <input type="password" autoComplete="current-password" value={cur} onChange={e => setCur(e.target.value)} disabled={busy} />
      </Field>
      <Field label="Новый пароль" hint={`Не короче ${MIN_LEN} символов`}>
        <input type="password" autoComplete="new-password" value={next} onChange={e => setNext(e.target.value)} disabled={busy} />
      </Field>
      <Field label="Повторите новый пароль">
        <input type="password" autoComplete="new-password" value={next2} onChange={e => setNext2(e.target.value)} disabled={busy} />
      </Field>
      {error && <div className="error-box">{error}</div>}
      <div>
        <button className="btn primary" type="submit" disabled={busy}>{busy ? 'Подождите…' : 'Сменить пароль'}</button>
      </div>
    </form>
  )
}

function ChatPrefs() {
  const show = useShowUserStatus()
  return (
    <label className="switch-row">
      <span>
        Показывать статус собеседника
        <span className="hint">«в сети» / «был …» в шапке чата; при выключении профиль собеседника не загружается</span>
      </span>
      <input type="checkbox" role="switch" className="switch" checked={show} onChange={e => setShowUserStatus(e.target.checked)} />
    </label>
  )
}

export function SettingsView(props: {onLocked: (notice: string) => void}) {
  return (
    <div className="page">
      <div className="page-head"><h2>Настройки</h2></div>
      <div className="settings-columns">
        <div className="settings-col">
          <section className="card settings-card"><h3>Оформление</h3><ThemeControl /></section>
          <section className="card settings-card"><h3>Мастер-пароль</h3><ChangePasswordForm onLocked={props.onLocked} /></section>
        </div>
        <div className="settings-col">
          <section className="card settings-card"><h3>О программе</h3><UpdateCard /></section>
          <section className="card settings-card"><h3>Чаты</h3><ChatPrefs /></section>
        </div>
      </div>
    </div>
  )
}
