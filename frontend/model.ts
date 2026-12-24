import { APIError, request } from '@panasms/client'
import { locale, registerTranslations, translator } from '@panasms/i18n'
import en from './locales/en.json'
import ru from './locales/ru.json'
import uk from './locales/uk.json'

registerTranslations('drive', { en, ru, uk })
export const t = translator('drive')
export const title = 'PaNas Drive'
export const sections = ['overview', 'folders', 'devices', 'versions', 'activity', 'settings']
export type Folder = { id: string; path: string }
export type Device = {
  id: string
  name: string
  folder: string
  folderId: string
  created: number
  expired?: boolean
}
export type Settings = { maxUploadGiB: number; budgetGiB: number; keepVersions: number }
export type Event = {
  at: number
  op: string
  folder?: string
  path?: string
  device?: string
  status: number
}
export type Panel = {
  dataPicker: boolean
  folders: Folder[]
  devices: Device[]
  settings: Settings
  events: Event[]
  journalUnavailable?: boolean
  stats: { completed: number; conflicts: number; failed: number; lastSync: number }
}
export type Version = {
  id: string
  path: string
  size: number
  saved: number
  revision?: string
  unavailable?: boolean
}
export type History = { history?: Version[]; used: number; more?: boolean; offset: number; legacy?: boolean }
export type Action =
  | { kind: 'addFolder' }
  | { kind: 'removeFolder'; folder: Folder }
  | { kind: 'enroll'; folder: Folder }
  | { kind: 'revoke'; device: Device }
  | { kind: 'editSettings'; settings: Settings }
  | { kind: 'restore'; folder: Folder; version: Version }

export const panelKey = ['drive', 'panel']
export const api = <T>(route: string, method = 'GET', data?: unknown) =>
  request<T>('module-api/drive/' + route, method, data)
export const date = (seconds: number) =>
  seconds ? new Date(seconds * 1000).toLocaleString(locale()) : t('none')
export const count = (n: number) => n.toLocaleString(locale())
export const toast = (key: string) =>
  window.dispatchEvent(new CustomEvent('panasms:toast', { detail: t(key) }))
export const uncertain = (error: unknown) =>
  !(error instanceof APIError) || [0, 408, 502, 504].includes(error.status)
export function problem(error: unknown, write = false) {
  if (write && uncertain(error)) return t('unknown')
  if (!(error instanceof APIError)) return t('readFailed')
  if (error.status === 403 && error.message.includes('HTTPS')) return t('secure')
  return t(
    (
      {
        400: 'invalid',
        401: 'signIn',
        403: 'denied',
        404: 'missing',
        409: 'changed',
        507: 'quota',
        503: 'busy',
      } as Record<number, string>
    )[error.status] ?? 'readFailed',
  )
}
