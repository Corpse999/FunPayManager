import {useSyncExternalStore} from 'react'
import {api, errMsg} from './api'
import type {FpEvent, OrderReview} from './types'

// Отзывы к заказам, общие для всех строк чата. Отзыв читается со страницы заказа, а FunPay ограничивает частые запросы:
// сами загружаются только отзывы из watchReviews, у каждого аккаунта по одному и с паузой. Остальные — по кнопке.

export interface ReviewState {
  /** 1–5; 0 — неизвестна или отзыва нет */
  stars: number
  /** Сам отзыв; null — известна разве что оценка из события */
  review: OrderReview | null
  error: string
  loading: boolean
  at: number
}

interface Watch {
  orders: string[]
  since: number
}

// У каждого аккаунта всё своё: нода одного аккаунта не должна влиять на запросы к FunPay от имени другого.
interface AccountReviews {
  states: Map<string, ReviewState>
  reading: Map<string, symbol> // последний запрос по каждому заказу: ответ более раннего уже не нужен
  watched: Set<Watch>
  busy: boolean
  fails: number // ошибок подряд
  pausedUntil: number
  timer?: number
}

const MAX_STATES = 200 // на аккаунт
const MAX_ACCOUNTS = 100
const READ_GAP = 1000
const MAX_FAILS = 2 // столько ошибок подряд — дело не в одном отзыве
const ERROR_PAUSE = 5 * 60_000
const FRESH = 10 * 60_000 // более старую оценку открытый заново чат перечитает: уведомление об изменении могло не дойти

const NONE: ReviewState = {stars: 0, review: null, error: '', loading: false, at: 0}
const accounts = new Map<string, AccountReviews>()
const listeners = new Set<() => void>()

function accountOf(acc: string): AccountReviews {
  let a = accounts.get(acc)
  if (!a) {
    if (accounts.size >= MAX_ACCOUNTS) { // список аккаунтов задаёт нода; забываем тот, который сейчас не нужен
      for (const [id, x] of accounts) {
        if (x.watched.size || x.busy || x.pausedUntil > Date.now()) continue
        accounts.delete(id)
        break
      }
    }
    a = {states: new Map(), reading: new Map(), watched: new Set(), busy: false, fails: 0, pausedUntil: 0}
    accounts.set(acc, a)
  }
  return a
}

function put(a: AccountReviews, order: string, s: ReviewState) {
  a.states.delete(order)
  a.states.set(order, s)
  if (a.states.size > MAX_STATES) a.states.delete(a.states.keys().next().value!)
  listeners.forEach(l => l())
}

function subscribe(l: () => void) {
  listeners.add(l)
  return () => { listeners.delete(l) }
}

export function useReview(acc: string, order: string): ReviewState {
  return useSyncExternalStore(subscribe, () => accounts.get(acc)?.states.get(order) ?? NONE)
}

/** Пришло уведомление об отзыве: прежние оценка и текст устарели, даже если чат сейчас закрыт. */
export function noteReview(ev: FpEvent) {
  const order = ev.message?.review_order
  if (!order) return
  const a = accountOf(ev.account_id)
  a.reading.delete(order)
  put(a, order, {...NONE, stars: ev.message?.stars ?? 0, at: Date.now()})
  pump(ev.account_id, a)
}

async function read(acc: string, a: AccountReviews, order: string) {
  if (a.reading.has(order)) return
  const me = Symbol()
  a.reading.set(order, me)
  put(a, order, {...(a.states.get(order) ?? NONE), error: '', loading: true})
  let next: Partial<ReviewState>
  try {
    const review = await api.orderReview(acc, order)
    a.fails = 0
    next = {stars: review.exists ? review.stars : 0, review}
  } catch (e) {
    if (++a.fails >= MAX_FAILS) {
      a.fails = 0
      a.pausedUntil = Date.now() + ERROR_PAUSE
    }
    next = {error: errMsg(e)}
  }
  if (a.reading.get(order) !== me) return // за это время отзыв изменили
  a.reading.delete(order)
  put(a, order, {...(a.states.get(order) ?? NONE), ...next, loading: false, at: Date.now()})
}

/** Читает отзыв сразу: его открыл пользователь. */
export async function loadReview(acc: string, order: string) {
  const a = accountOf(acc)
  await read(acc, a, order)
  pump(acc, a) // не прочитался — очередь повторит попытку позже
}

/** Когда отзыв пора загрузить самим; Infinity — не нужно. */
function dueAt(a: AccountReviews, order: string, since: number): number {
  const s = a.states.get(order)
  if (!s) return 0
  if (s.loading) return Infinity
  if (s.error) return s.at + ERROR_PAUSE
  return (!s.stars && !s.review) || s.at < since - FRESH ? 0 : Infinity
}

/** Загружает нужные отзывы аккаунта по очереди; если ещё рано, продолжит по таймеру. */
async function pump(acc: string, a: AccountReviews) {
  if (a.busy) return
  a.busy = true
  window.clearTimeout(a.timer)
  for (;;) {
    let order = '', due = Infinity
    for (const w of a.watched) {
      for (const o of w.orders) {
        const t = dueAt(a, o, w.since)
        if (t < due) [order, due] = [o, t]
      }
    }
    if (due === Infinity) break
    const wait = Math.max(due, a.pausedUntil) - Date.now()
    if (wait > 0) {
      a.timer = window.setTimeout(() => pump(acc, a), wait)
      break
    }
    await read(acc, a, order)
    await new Promise(resolve => window.setTimeout(resolve, READ_GAP))
  }
  a.busy = false
}

/** Держит загруженными оценки к заказам orders, пока не вызвана возвращённая функция. */
export function watchReviews(acc: string, orders: string[]): () => void {
  const a = accountOf(acc), w = {orders, since: Date.now()}
  a.watched.add(w)
  pump(acc, a)
  return () => { a.watched.delete(w) }
}

export function clearReviews() {
  accounts.forEach(a => { // начатые запросы закончатся, но уже ни на что не повлияют
    a.watched.clear()
    window.clearTimeout(a.timer)
  })
  accounts.clear()
}
