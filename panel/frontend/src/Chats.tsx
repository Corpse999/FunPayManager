import {KeyboardEvent, useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState} from 'react'
import {api, errMsg} from './api'
import {createBus} from './bus'
import {fpBus, useApp} from './ctx'
import {Confirm, Empty, FIELD_MIN, Modal, ResizeGrip, starsText} from './ui'
import {loadReview, useReview, watchReviews} from './reviews'
import type {Chat, Message, Template, UserStatus} from './types'
import {useShowUserStatus} from './prefs'

const MAX_LEN = 2000

// Высота поля ввода: меняется перетаскиванием полоски над полем, запоминается между запусками.
const COMPOSER_KEY = 'funpay-manager-composer-height'
const COMPOSER_DEFAULT = 80
const composerMax = () => Math.max(FIELD_MIN, Math.min(400, Math.round(window.innerHeight * 0.5)))
const clampComposer = (h: number) => Math.round(Math.max(FIELD_MIN, Math.min(composerMax(), h)))
function readComposerHeight(): number {
  try {
    const v = Number(localStorage.getItem(COMPOSER_KEY))
    if (Number.isFinite(v) && v > 0) return clampComposer(v)
  } catch { /* хранилище недоступно */ }
  return COMPOSER_DEFAULT
}
const runeLen = (s: string) => [...s].length

// «1 непрочитанный чат», «2 непрочитанных чата», «5 непрочитанных чатов»
function unreadChatsLabel(n: number): string {
  const d = n % 10, h = n % 100
  if (d === 1 && h !== 11) return `${n} непрочитанный чат`
  if (d >= 2 && d <= 4 && (h < 12 || h > 14)) return `${n} непрочитанных чата`
  return `${n} непрочитанных чатов`
}

// Состояние интерфейса чатов вне компонентов: выбранный чат и черновики переживают переключение вкладок
// и смену статуса аккаунта, а также экран пароля после бездействия. Очищается при полной блокировке.
// sending — чаты, куда сообщение ещё отправляется: отправка может закончиться уже после закрытия поля ввода.
const chatUi = {sel: new Map<string, number | null>(), drafts: new Map<string, string>(), sending: new Map<string, symbol>()}
const sentBus = createBus<string>()
const openBus = createBus<{accountId: string; chatId: number}>()

const draftOf = (key: string) => chatUi.drafts.get(key) ?? ''
function saveDraft(key: string, text: string) {
  if (text === '') chatUi.drafts.delete(key)
  else chatUi.drafts.set(key, text)
}

/** Выбирает чат аккаунта; раздел «Чаты» может быть ещё не открыт. */
export function openChat(accountId: string, chatId: number) {
  chatUi.sel.set(accountId, chatId)
  openBus.publish({accountId, chatId})
}

// Картинки чатов: Go скачивает их через прокси аккаунта и отдаёт data:-URL (CSP не пускает внешние img).
// Кэш ограничен по числу записей, чтобы опрос и перерисовки не качали одно и то же заново.
const IMG_CACHE_MAX = 40
const imgCache = new Map<string, Promise<string>>()

// Нода отдаёт не больше 4 картинок одновременно; остальные ждут здесь, чтобы ожидание не съедало таймаут вызова.
// Первой идёт запрошенная последней: это картинки внизу чата и только что открытого чата.
const IMG_PARALLEL = 4
let imgActive = 0
const imgWaiting: (() => void)[] = []

async function fetchChatImage(acc: string, url: string): Promise<string> {
  if (imgActive >= IMG_PARALLEL) await new Promise<void>(resolve => imgWaiting.push(resolve))
  else imgActive++
  try {
    return await api.getChatImage(acc, url)
  } finally {
    const next = imgWaiting.pop()
    if (next) next() // место сразу переходит следующей
    else imgActive--
  }
}

function loadChatImage(acc: string, url: string): Promise<string> {
  const key = acc + '\n' + url
  let p = imgCache.get(key)
  if (!p) {
    p = fetchChatImage(acc, url)
    const cur = p
    cur.catch(() => { if (imgCache.get(key) === cur) imgCache.delete(key) }) // ошибку не кэшируем, «Повторить» скачает заново
    imgCache.set(key, p)
    while (imgCache.size > IMG_CACHE_MAX) imgCache.delete(imgCache.keys().next().value!)
  }
  return p
}

export function clearChatUi() {
  chatUi.sel.clear()
  chatUi.drafts.clear()
  chatUi.sending.clear()
  imgCache.clear()
}

// onResize: высота сообщения поменялась после асинхронной загрузки — чат держит прилипание к низу.
function ChatImage({accountId, url, onResize}: {accountId: string; url: string; onResize: () => void}) {
  const [src, setSrc] = useState<string | null>(null)
  const [err, setErr] = useState<string | null>(null)
  const [big, setBig] = useState(false)
  const [attempt, setAttempt] = useState(0)
  const thumbRef = useRef<HTMLButtonElement>(null)
  const closeBig = () => {
    setBig(false)
    thumbRef.current?.focus()
  }

  useEffect(() => {
    let alive = true
    setSrc(null)
    setErr(null)
    loadChatImage(accountId, url).then(
      d => alive && setSrc(d),
      e => alive && setErr(errMsg(e)),
    )
    return () => { alive = false }
  }, [accountId, url, attempt])

  useEffect(() => {
    if (err) onResize()
  }, [err]) // eslint-disable-line react-hooks/exhaustive-deps

  useEffect(() => {
    if (!big) return
    const onKey = (e: globalThis.KeyboardEvent) => { if (e.key === 'Escape') closeBig() }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [big]) // eslint-disable-line react-hooks/exhaustive-deps

  if (err) {
    return (
      <div className="msg-image muted small">
        Не удалось загрузить картинку: {err}{' '}
        <button className="link-btn" onClick={() => setAttempt(a => a + 1)}>Повторить</button>
      </div>
    )
  }
  if (!src) return <div className="msg-image-ph muted small">Загрузка картинки…</div>
  return (
    <>
      <button type="button" ref={thumbRef} className="msg-img-btn" aria-label="Открыть картинку" onClick={() => setBig(true)}>
        <img className="msg-img" src={src} alt="Картинка из чата" onLoad={onResize} />
      </button>
      {big && (
        <div className="modal-back img-view" role="dialog" aria-modal="true" aria-label="Картинка из чата">
          <button type="button" className="img-view-btn" aria-label="Закрыть" autoFocus onClick={closeBig}>
            <img src={src} alt="Картинка из чата" />
          </button>
        </div>
      )}
    </>
  )
}

// Под уведомлением об отзыве: сколько звёзд поставил покупатель и кнопка, открывающая сам отзыв.
function ReviewLine({accountId, order, onResize}: {accountId: string; order: string; onResize: () => void}) {
  const {stars, review, error, loading} = useReview(accountId, order)
  const [open, setOpen] = useState(false)
  useEffect(onResize, [stars, review, error, loading, onResize])

  const shown = stars > 0 && <span className="stars" role="img" aria-label={`Оценка ${stars} из 5`}>{starsText(stars)}</span>
  const note = loading ? 'Загрузка оценки…' : error ? 'Оценку узнать не удалось' : review ? 'Отзыва к заказу нет' : ''
  return (
    <div className="msg-review">
      {shown || (note && <span className="small">{note}</span>)}
      <button className="btn sm" onClick={() => { setOpen(true); loadReview(accountId, order) }}>Посмотреть отзыв</button>
      {open && (
        <Modal title={`Отзыв к заказу #${order}`} onClose={() => setOpen(false)}>
          {error && <div className="error-box">{error}</div>}
          {shown && <div className="review-stars">{shown} <span className="muted">{stars} из 5</span></div>}
          {!review && loading && <div className="muted">Загрузка…</div>}
          {!review && !loading && !error && ( // сам отзыв не перечитывается: покупатель может менять его сколько угодно
            <p>Покупатель изменил отзыв. <button className="link-btn" onClick={() => loadReview(accountId, order)}>Показать новый</button></p>
          )}
          {review && !review.exists && <p>На странице заказа отзыва нет: возможно, покупатель его удалил.</p>}
          {review?.exists && (
            <>
              <p className={'review-text' + (review.text ? '' : ' muted')}>{review.text || 'Покупатель не оставил текста.'}</p>
              <p className="muted small">{review.lot && <>Товар: {review.lot}<br /></>}{review.hasReply ? 'Вы ответили на этот отзыв.' : 'Вы ещё не ответили на этот отзыв.'}</p>
            </>
          )}
        </Modal>
      )}
    </div>
  )
}

// Оценки скольких последних отзывов чат загружает сам; остальные — по кнопке.
const AUTO_REVIEWS = 5

function mergeMessages(a: Message[], b: Message[]): Message[] {
  const byId = new Map<number, Message>()
  const noId: Message[] = []
  for (const m of [...a, ...b]) {
    if (m.id > 0) byId.set(m.id, m)
    else noId.push(m)
  }
  return [...[...byId.values()].sort((x, y) => x.id - y.id), ...noId]
}

function TemplatesModal(props: {onClose: () => void}) {
  const app = useApp()
  const [list, setList] = useState<Template[] | null>(null)
  // draft — редактируемый шаблон справа; id 0 — новый, ещё не сохранённый
  const [draft, setDraft] = useState<Template | null>(null)
  const [pending, setPending] = useState<(() => void) | null>(null) // действие, ждущее подтверждения потери правок
  const [del, setDel] = useState<Template | null>(null)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')

  const original = draft && draft.id ? list?.find(t => t.id === draft.id) : undefined
  const dirty = !!draft && (draft.id ? !!original && (original.title !== draft.title || original.text !== draft.text) : draft.title !== '' || draft.text !== '')
  const blank = (): Template => ({id: 0, title: '', text: ''})

  const load = useCallback(async (selectId?: number) => {
    try {
      const l = await api.listTemplates()
      setList(l)
      setDraft(cur => {
        const want = selectId ?? cur?.id
        const found = l.find(t => t.id === want)
        if (found) return {...found}
        if (cur && cur.id === 0 && selectId === undefined) return cur
        return l[0] ? {...l[0]} : blank()
      })
    } catch (e) {
      setError(errMsg(e))
    }
  }, [])
  useEffect(() => {
    load()
  }, [load])

  // переход к другому шаблону: при несохранённых правках сначала спрашиваем
  const guard = (fn: () => void) => (dirty ? setPending(() => fn) : fn())
  const select = (t: Template) => guard(() => { setError(''); setDraft({...t}) })
  const createNew = () => guard(() => { setError(''); setDraft(blank()) })

  async function save() {
    if (!draft || busy) return
    setError('')
    setBusy(true)
    try {
      let id = draft.id
      if (id) await api.updateTemplate(id, draft.title, draft.text)
      else id = (await api.addTemplate(draft.title, draft.text)).id
      await load(id)
      app.toast('success', 'Шаблон сохранён')
    } catch (e) {
      setError(errMsg(e))
    } finally {
      setBusy(false)
    }
  }

  async function remove() {
    if (!del) return
    try {
      await api.deleteTemplate(del.id)
      setDel(null)
      setDraft(null)
      load()
    } catch (e) {
      app.toast('error', errMsg(e))
    }
  }

  const len = draft ? runeLen(draft.text) : 0

  return (
    <Modal title="Шаблоны ответов" onClose={() => guard(props.onClose)} wide>
      <div className="tpl-layout">
        <div className="tpl-side">
          <button className="btn tpl-new" onClick={createNew}>+ Новый шаблон</button>
          <div className="tpl-nav">
            {list === null && <div className="muted small">Загрузка…</div>}
            {draft?.id === 0 && (
              <button className="tpl-item active"><span className="tpl-item-title muted">{draft.title || 'Новый шаблон'}</span></button>
            )}
            {list?.map(t => {
              const cur = draft?.id === t.id
              return (
                <button key={t.id} className={'tpl-item' + (cur ? ' active' : '')} onClick={() => !cur && select(t)}>
                  <span className="tpl-item-title">{(cur ? draft.title : t.title) || 'Без названия'}</span>
                  <span className="tpl-item-text">{(cur ? draft.text : t.text) || '—'}</span>
                </button>
              )
            })}
          </div>
        </div>
        <div className="tpl-editor form-grid">
          {error && <div className="error-box">{error}</div>}
          {draft ? (
            <>
              <label className="field">
                <span className="field-label">Название</span>
                <input value={draft.title} maxLength={100} placeholder="Например, «Приветствие»"
                  onChange={e => setDraft({...draft, title: e.target.value})} />
              </label>
              <label className="field tpl-text">
                <span className="field-label tpl-text-label">
                  Текст <span className={'counter' + (len > MAX_LEN ? ' over' : len > MAX_LEN * 0.9 ? ' near' : '')}>{len}/{MAX_LEN}</span>
                </span>
                <textarea value={draft.text} onChange={e => setDraft({...draft, text: e.target.value})} />
              </label>
              <div className="tpl-actions">
                {draft.id !== 0 && <button className="btn ghost danger" onClick={() => setDel(draft)}>Удалить</button>}
                <span className="spacer" />
                {dirty && (
                  <button className="btn" onClick={() => { setError(''); setDraft(original ? {...original} : list?.[0] ? {...list[0]} : blank()) }}>
                    Отменить
                  </button>
                )}
                <button className="btn primary" disabled={busy || !dirty} onClick={save}>Сохранить</button>
              </div>
            </>
          ) : (
            list !== null && <Empty>Выберите шаблон слева или создайте новый.</Empty>
          )}
        </div>
      </div>
      {del && <Confirm title="Удалить шаблон?" text={`Шаблон «${del.title}» будет удалён.`} onOk={remove} onCancel={() => setDel(null)} />}
      {pending && (
        <Confirm title="Несохранённые изменения" text="Изменения в текущем шаблоне будут потеряны." okLabel="Не сохранять"
          onOk={() => { const fn = pending; setPending(null); fn() }} onCancel={() => setPending(null)} />
      )}
    </Modal>
  )
}

function Composer(props: {accountId: string; chatId: number; onSent: () => void}) {
  const app = useApp()
  const draftKey = props.accountId + ':' + props.chatId
  const [text, setTextState] = useState(() => draftOf(draftKey)) // черновик и поле всегда совпадают
  const setText = (v: string) => {
    saveDraft(draftKey, v)
    setTextState(v)
  }
  const [busy, setBusy] = useState(() => chatUi.sending.has(draftKey))
  // отправку мог начать прежний экземпляр поля (до экрана пароля или переключения чата)
  useEffect(() => sentBus.subscribe(key => {
    if (key !== draftKey) return
    setBusy(false)
    setTextState(draftOf(key))
  }), [draftKey])
  const [tpls, setTpls] = useState<Template[]>([])
  const [menu, setMenu] = useState(false)
  const [manage, setManage] = useState(false)
  const menuWrap = useRef<HTMLDivElement>(null)
  const menuBtn = useRef<HTMLButtonElement>(null)

  // меню шаблонов закрывается щелчком мимо него и клавишей Escape
  useEffect(() => {
    if (!menu) return
    const onDown = (e: PointerEvent) => {
      if (!menuWrap.current?.contains(e.target as Node)) setMenu(false)
    }
    const onKey = (e: globalThis.KeyboardEvent) => {
      if (e.key !== 'Escape') return
      setMenu(false)
      menuBtn.current?.focus()
    }
    document.addEventListener('pointerdown', onDown)
    window.addEventListener('keydown', onKey)
    return () => {
      document.removeEventListener('pointerdown', onDown)
      window.removeEventListener('keydown', onKey)
    }
  }, [menu])
  const ref = useRef<HTMLTextAreaElement>(null)
  const [height, setHeight] = useState(readComposerHeight)

  // при уменьшении окна поле не должно занимать больше половины его высоты
  useEffect(() => {
    const onResize = () => setHeight(h => clampComposer(h))
    window.addEventListener('resize', onResize)
    return () => window.removeEventListener('resize', onResize)
  }, [])
  const saveHeight = (h: number) => {
    try { localStorage.setItem(COMPOSER_KEY, String(h)) } catch { /* не критично */ }
  }

  const loadTpls = useCallback(() => {
    api.listTemplates().then(setTpls).catch(() => setTpls([]))
  }, [])
  useEffect(loadTpls, [loadTpls])

  const len = runeLen(text)
  const canSend = !busy && text.trim() !== '' && len <= MAX_LEN

  async function send() {
    if (!canSend || chatUi.sending.has(draftKey)) return
    const job = Symbol()
    chatUi.sending.set(draftKey, job)
    setBusy(true)
    setText('') // пока сообщение уходит, в поле можно писать следующее
    let failed = false
    try {
      await api.sendMessage(props.accountId, props.chatId, text)
      props.onSent()
    } catch (e) {
      failed = true
      app.toast('error', errMsg(e))
    } finally {
      if (chatUi.sending.get(draftKey) === job) { // иначе панель успели заблокировать полностью и черновики забыты
        chatUi.sending.delete(draftKey)
        // не ушло: возвращаем текст, а написанное за это время оставляем после него
        if (failed) saveDraft(draftKey, [text, draftOf(draftKey)].filter(s => s !== '').join('\n'))
        sentBus.publish(draftKey)
      }
      ref.current?.focus()
    }
  }

  function onKey(e: KeyboardEvent<HTMLTextAreaElement>) {
    if (e.key === 'Enter' && !e.shiftKey && !e.nativeEvent.isComposing) {
      e.preventDefault()
      send()
    }
  }

  function insert(t: Template) {
    setText((text ? text + (text.endsWith('\n') ? '' : '\n') : '') + t.text)
    setMenu(false)
    ref.current?.focus()
  }

  return (
    <div className="composer">
      <ResizeGrip edge="top" height={height} max={composerMax()} onChange={setHeight} onDone={saveHeight}
        onReset={() => { const h = clampComposer(COMPOSER_DEFAULT); setHeight(h); saveHeight(h) }} />
      <div className="composer-box">
        <textarea
          ref={ref}
          rows={1}
          aria-label="Сообщение"
          style={{height}}
          value={text}
          placeholder="Сообщение (Enter — отправить, Shift+Enter — перенос)"
          onChange={e => setText(e.target.value)}
          onKeyDown={onKey}
        />
        <div className="composer-tools">
          <div className="menu-wrap" ref={menuWrap}>
            <button ref={menuBtn} className="btn ghost" aria-haspopup="true" aria-expanded={menu} onClick={() => setMenu(m => !m)}>Шаблоны ▾</button>
            {menu && (
              <div className="menu">
                {tpls.length === 0 && <div className="menu-empty">Шаблонов нет</div>}
                {tpls.map(t => (
                  <button key={t.id} className="menu-item" title={t.text} onClick={() => insert(t)}>{t.title}</button>
                ))}
                <hr />
                <button className="menu-item" onClick={() => { setMenu(false); setManage(true) }}>Управление шаблонами…</button>
              </div>
            )}
          </div>
          <span className={'counter' + (len > MAX_LEN ? ' over' : len > MAX_LEN * 0.9 ? ' near' : '')}>{len}/{MAX_LEN}</span>
          <button className="btn primary" disabled={!canSend} onClick={send}>Отправить</button>
        </div>
      </div>
      {manage && <TemplatesModal onClose={() => { setManage(false); loadTpls() }} />}
    </div>
  )
}

function ChatPane(props: {accountId: string; chat: Chat}) {
  const app = useApp()
  const {accountId, chat} = props
  const [msgs, setMsgs] = useState<Message[]>([])
  const [loading, setLoading] = useState(true)
  const [more, setMore] = useState(true)
  const [olderBusy, setOlderBusy] = useState(false)
  const [error, setError] = useState('')
  const box = useRef<HTMLDivElement>(null)
  const scrollMode = useRef<{kind: 'bottom'} | {kind: 'keep'; height: number} | null>({kind: 'bottom'})
  // был ли список у низа при последней прокрутке (рост картинки события scroll не даёт)
  const stuck = useRef(true)
  const onScroll = () => {
    const el = box.current
    if (el) stuck.current = el.scrollHeight - el.scrollTop - el.clientHeight < 80
  }
  const keepBottom = useCallback(() => {
    const el = box.current
    if (el && stuck.current) el.scrollTop = el.scrollHeight
  }, [])

  const loadLatest = useCallback(async () => {
    try {
      const fresh = await api.getChatHistory(accountId, chat.id, 0)
      const el = box.current
      const nearBottom = !el || el.scrollHeight - el.scrollTop - el.clientHeight < 80
      if (nearBottom) scrollMode.current = {kind: 'bottom'}
      setMsgs(prev => mergeMessages(prev, fresh))
      setError('')
    } catch (e) {
      setError(errMsg(e))
    } finally {
      setLoading(false)
    }
  }, [accountId, chat.id])

  // статус собеседника: ID из имени чата, иначе из его сообщений; обновляем раз в минуту
  const partnerId = chat.partner_id || msgs.find(m => !m.mine && !m.system && m.author_id > 0)?.author_id || 0
  const showStatus = useShowUserStatus()
  const [status, setStatus] = useState<UserStatus | null>(null)
  useEffect(() => {
    setStatus(null)
    if (!partnerId || !showStatus) return
    let alive = true
    const load = () => api.getUserStatus(accountId, partnerId).then(s => alive && setStatus(s)).catch(() => undefined)
    load()
    const t = window.setInterval(load, 60_000)
    return () => {
      alive = false
      window.clearInterval(t)
    }
  }, [accountId, partnerId, showStatus])

  useEffect(() => {
    api.openedChat(accountId, chat.id)
    return () => api.openedChat('', 0)
  }, [accountId, chat.id])

  const lastReviews = [...new Set(msgs.map(m => m.review_order).filter(o => o).reverse())].slice(0, AUTO_REVIEWS).join(' ')
  useEffect(() => watchReviews(accountId, lastReviews ? lastReviews.split(' ') : []), [accountId, lastReviews])

  const unreadRef = useRef(chat.unread)
  unreadRef.current = chat.unread

  const markRead = useCallback(() => {
    api.markChatRead(accountId, chat.id).then(() => app.reloadChats()).catch(() => undefined)
  }, [accountId, chat.id])

  useEffect(() => {
    loadLatest()
    if (chat.unread) markRead()
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [loadLatest])

  useEffect(() => {
    let timer: number | undefined
    const off = fpBus.subscribe(ev => {
      if (ev.account_id !== accountId || ev.chat_id !== chat.id) return
      if (ev.type === 'new_message' && ev.missed) { // таких бывает много подряд: чат перечитывается один раз
        timer ??= window.setTimeout(() => { timer = undefined; loadLatest(); markRead() }, 1000)
        return
      }
      if (ev.type === 'new_message' || ev.type === 'chats_changed') {
        window.clearTimeout(timer)
        timer = undefined
        loadLatest()
        if (ev.type === 'new_message' && ev.message && !ev.message.mine) markRead()
        else if (ev.type === 'chats_changed' && unreadRef.current) markRead()
      }
    })
    return () => {
      off()
      window.clearTimeout(timer)
    }
  }, [accountId, chat.id, loadLatest, markRead])

  useLayoutEffect(() => {
    const el = box.current
    const mode = scrollMode.current
    if (!el || !mode) return
    if (mode.kind === 'bottom') el.scrollTop = el.scrollHeight
    else el.scrollTop = el.scrollHeight - mode.height
    scrollMode.current = null
  }, [msgs])

  async function loadOlder() {
    const first = msgs.find(m => m.id > 0)
    if (!first || olderBusy) return
    setOlderBusy(true)
    try {
      const older = await api.getChatHistory(accountId, chat.id, first.id)
      const fresh = older.filter(m => !msgs.some(x => x.id === m.id))
      if (fresh.length === 0) setMore(false)
      scrollMode.current = {kind: 'keep', height: box.current?.scrollHeight ?? 0}
      setMsgs(prev => mergeMessages(fresh, prev))
    } catch (e) {
      app.toast('error', errMsg(e))
    } finally {
      setOlderBusy(false)
    }
  }

  return (
    <div className="chat-pane">
      <div className="chat-title">
        <div>{chat.name}</div>
        {status?.text && (
          <div className={'chat-status' + (status.online ? ' online' : '')}>
            {status.online ? 'в сети' : status.text.charAt(0).toLowerCase() + status.text.slice(1)}
          </div>
        )}
      </div>
      <div className="messages" ref={box} onScroll={onScroll}>
        {loading && <div className="muted center">Загрузка…</div>}
        {error && <div className="error-box">{error}</div>}
        {!loading && more && msgs.length > 0 && (
          <div className="center"><button className="btn" disabled={olderBusy} onClick={loadOlder}>{olderBusy ? 'Загрузка…' : 'Загрузить старые сообщения'}</button></div>
        )}
        {msgs.map((m, i) => (
          <div key={m.id || 'n' + i} className={'msg' + (m.mine ? ' mine' : '') + (m.system ? ' system' : '')}>
            {!m.system && <div className="msg-meta">{m.mine ? 'Вы' : m.author}{m.time ? ' · ' + m.time : ''}</div>}
            {m.text && <div className="msg-text">{m.text}</div>}
            {m.review_order && <ReviewLine accountId={accountId} order={m.review_order} onResize={keepBottom} />}
            {m.image_url && <ChatImage accountId={accountId} url={m.image_url} onResize={keepBottom} />}
          </div>
        ))}
      </div>
      <Composer accountId={accountId} chatId={chat.id} onSent={loadLatest} />
    </div>
  )
}

export function ChatsView() {
  const app = useApp()
  const [selId, setSelIdState] = useState<number | null>(chatUi.sel.get(app.accountId) ?? null)
  const [q, setQ] = useState('')
  const setSelId = (id: number | null) => {
    chatUi.sel.set(app.accountId, id)
    setSelIdState(id)
  }

  useEffect(() => setSelIdState(chatUi.sel.get(app.accountId) ?? null), [app.accountId])
  useEffect(() => openBus.subscribe(e => { if (e.accountId === app.accountId) setSelIdState(e.chatId) }), [app.accountId])

  const list = useMemo(() => {
    const needle = q.trim().toLowerCase()
    const f = app.chats.filter(c => needle === '' || c.name.toLowerCase().includes(needle) || c.last_message.toLowerCase().includes(needle))
    // непрочитанные сверху, дальше порядок сайта (свежие первыми)
    return [...f].sort((a, b) => Number(b.unread) - Number(a.unread))
  }, [app.chats, q])

  const sel = app.chats.find(c => c.id === selId) ?? null
  // порядок сайта: первый непрочитанный — самый свежий, он же верхний в списке
  const unreadChats = app.chats.filter(c => c.unread)
  const firstUnread = unreadChats[0]
  // для выключенного или неавторизованного аккаунта чаты не загружаются: говорим почему, а не «Чатов нет»
  const accState = app.accounts.find(a => a.id === app.accountId)?.enabled === false ? 'disabled' : app.statuses[app.accountId]?.state
  const blockedText = accState === 'disabled' ? 'Аккаунт выключен, чаты не загружаются.'
    : accState === 'unauthorized' ? 'Ключ аккаунта недействителен, чаты не загружаются.' : ''

  if (!app.accountId) return <div className="page"><Empty>Добавьте аккаунт на вкладке «Аккаунты».</Empty></div>

  return (
    <div className="chats">
      <div className="chat-list">
        <input className="search" placeholder="Поиск" aria-label="Поиск по чатам" value={q} onChange={e => setQ(e.target.value)} />
        {app.chatsError && <div className="error-box">{app.chatsError}</div>}
        {list.length === 0 && !app.chatsError && (
          app.chats.length === 0 && blockedText ? (
            <div className="muted center pad">
              {blockedText}{' '}
              <button type="button" className="link-btn" onClick={() => app.goto('accounts')}>Открыть «Аккаунты»</button>
            </div>
          ) : !app.chatsLoaded ? <div className="muted center pad">Загрузка…</div>
            : <div className="muted center pad">{app.chats.length > 0 ? 'Ничего не найдено' : 'Чатов нет'}</div>
        )}
        {list.map(c => (
          <button key={c.id} className={'chat-item' + (c.unread ? ' unread' : '') + (c.id === selId ? ' active' : '')} onClick={() => setSelId(c.id)}>
            <div className="chat-item-top">
              <span className="chat-name">{c.name}</span>
              <span className="muted small">{c.time}</span>
            </div>
            <div className="chat-item-bottom">
              <span className="chat-last clip">{c.last_message}</span>
              {c.unread && <span className="unread-dot" role="img" aria-label="Непрочитанные сообщения" />}
            </div>
          </button>
        ))}
      </div>
      {sel ? (
        <ChatPane key={app.accountId + ':' + sel.id} accountId={app.accountId} chat={sel} />
      ) : (
        <div className="chat-pane chat-pane-idle">
          {firstUnread ? (
            <>
              <div className="idle-title">{unreadChatsLabel(unreadChats.length)}</div>
              <button type="button" className="btn primary idle-action" onClick={() => setSelId(firstUnread.id)}>
                Открыть чат с {firstUnread.name}
              </button>
            </>
          ) : app.chats.length > 0 ? (
            <>
              <div className="idle-title">Новых сообщений нет</div>
              <div className="muted">Выберите чат слева</div>
            </>
          ) : null}
        </div>
      )}
    </div>
  )
}
