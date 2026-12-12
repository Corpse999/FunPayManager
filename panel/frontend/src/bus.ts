// Простая шина событий внутри окна: App принимает события Wails и раздаёт их подписчикам-экранам.
type Handler<T> = (payload: T) => void

export function createBus<T>() {
  const handlers = new Set<Handler<T>>()
  return {
    subscribe(h: Handler<T>) {
      handlers.add(h)
      return () => {
        handlers.delete(h)
      }
    },
    publish(p: T) {
      handlers.forEach(h => h(p))
    },
  }
}
