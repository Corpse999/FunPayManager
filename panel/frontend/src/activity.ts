import {useEffect} from 'react'
import {api} from './api'

// Не чаще раза в 5 секунд: отсчёт бездействия ведёт Go, ему хватает и редких отметок.
const EVERY = 5000

/** Сообщает Go о действиях пользователя в окне. onLocked — срок уже вышел, панель закрыта экраном пароля. */
export function useActivity(onLocked: () => void) {
  useEffect(() => {
    let last = 0
    let timer: number | undefined
    let x = NaN, y = NaN
    const send = () => {
      timer = undefined
      last = Date.now()
      api.activity().then(ok => { if (!ok) onLocked() }).catch(() => { /* следующая отметка повторит */ })
    }
    const mark = () => {
      if (timer !== undefined) return // отметка в конце интервала уже запланирована
      const wait = last + EVERY - Date.now()
      if (wait <= 0 || wait > EVERY) send()
      else timer = window.setTimeout(send, wait)
    }
    // браузер присылает pointermove и без движения мыши, когда под курсором меняется страница
    const move = (e: PointerEvent) => {
      if (e.screenX === x && e.screenY === y) return
      const first = Number.isNaN(x)
      x = e.screenX
      y = e.screenY
      if (!first) mark()
    }
    const opts = {capture: true, passive: true}
    window.addEventListener('pointermove', move, opts)
    window.addEventListener('pointerdown', mark, opts)
    window.addEventListener('keydown', mark, opts)
    window.addEventListener('wheel', mark, opts)
    return () => {
      window.clearTimeout(timer)
      window.removeEventListener('pointermove', move, opts)
      window.removeEventListener('pointerdown', mark, opts)
      window.removeEventListener('keydown', mark, opts)
      window.removeEventListener('wheel', mark, opts)
    }
  }, [onLocked])
}
