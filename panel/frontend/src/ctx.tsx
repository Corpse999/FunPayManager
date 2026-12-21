import {createContext, useContext} from 'react'
import type {Account, AccountStatus, ServerInfo, Chat, FpEvent, PluginUIEvent} from './types'
import {createBus} from './bus'

export type ToastKind = 'info' | 'success' | 'error'

export const fpBus = createBus<FpEvent>()
export const pluginUiBus = createBus<PluginUIEvent>()

export interface Ctx {
  servers: ServerInfo[]
  reloadServers: () => Promise<void>
  accounts: Account[]
  statuses: Record<string, AccountStatus>
  accountId: string
  setAccountId: (id: string) => void
  reloadAccounts: () => Promise<void>
  chats: Chat[]
  chatsLoaded: boolean
  chatsError: string
  reloadChats: () => void
  toast: (kind: ToastKind, text: string) => void
  goto: (view: string) => void
}

export const AppCtx = createContext<Ctx | null>(null)

export function useApp(): Ctx {
  const v = useContext(AppCtx)
  if (!v) throw new Error('AppCtx отсутствует')
  return v
}
