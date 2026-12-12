import {useSyncExternalStore} from 'react'

// Локальные настройки интерфейса (localStorage), с подпиской для мгновенного применения.
function boolPref(key: string, def: boolean) {
  const listeners = new Set<() => void>()
  let value = def
  try {
    const v = localStorage.getItem(key)
    if (v === '1' || v === '0') value = v === '1'
  } catch { /* хранилище недоступно - значение по умолчанию */ }
  const set = (v: boolean) => {
    value = v
    try { localStorage.setItem(key, v ? '1' : '0') } catch { /* настройка проживёт до перезапуска */ }
    listeners.forEach(l => l())
  }
  const subscribe = (cb: () => void) => {
    listeners.add(cb)
    return () => { listeners.delete(cb) }
  }
  const use = () => useSyncExternalStore(subscribe, () => value)
  return {set, use}
}

const userStatus = boolPref('funpay-manager-show-user-status', true)
/** Показывать ли статус собеседника («в сети» / «был …») в шапке чата. */
export const useShowUserStatus = userStatus.use
export const setShowUserStatus = userStatus.set
