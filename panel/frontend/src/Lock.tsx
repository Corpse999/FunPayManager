import {FormEvent, useState} from 'react'
import {api, errMsg} from './api'

const MIN_LEN = 8

export function LockScreen(props: {exists: boolean; notice?: string; idle?: boolean; onUnlocked: () => void}) {
  const [pwd, setPwd] = useState('')
  const [pwd2, setPwd2] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState(props.notice ?? '')
  const create = !props.exists

  async function submit(e: FormEvent) {
    e.preventDefault()
    if (busy) return
    setError('')
    if (create) {
      if (pwd.length < MIN_LEN) return setError(`Пароль должен быть не короче ${MIN_LEN} символов`)
      if (pwd !== pwd2) return setError('Пароли не совпадают')
    } else if (pwd === '') {
      return setError('Введите мастер-пароль')
    }
    setBusy(true)
    try {
      if (create) await api.createVault(pwd)
      else await api.unlock(pwd)
      setPwd('')
      setPwd2('')
      props.onUnlocked()
    } catch (err) {
      if (!create) setPwd('')
      setError(errMsg(err))
    } finally {
      setBusy(false)
    }
  }

  return (
    <div className="lock-wrap">
      <form className="lock-card" onSubmit={submit}>
        <h1>FunPay Manager</h1>
        <p className="muted">
          {create
            ? 'Придумайте мастер-пароль. Им шифруются ключи доступа к вашим серверам. Восстановить его нельзя.'
            : props.idle ? 'Панель заблокирована: не было действий. Введите мастер-пароль, чтобы продолжить.'
              : 'Введите мастер-пароль, чтобы открыть хранилище.'}
        </p>
        <label className="field">
          <span className="field-label">Мастер-пароль</span>
          <input type="password" autoFocus autoComplete="off" value={pwd} onChange={e => setPwd(e.target.value)} disabled={busy} />
        </label>
        {create && (
          <label className="field">
            <span className="field-label">Повторите пароль</span>
            <input type="password" autoComplete="off" value={pwd2} onChange={e => setPwd2(e.target.value)} disabled={busy} />
          </label>
        )}
        {error && <div className="error-box">{error}</div>}
        <button className="btn primary" type="submit" disabled={busy}>
          {busy ? 'Подождите…' : create ? 'Создать хранилище' : 'Открыть'}
        </button>
      </form>
    </div>
  )
}
