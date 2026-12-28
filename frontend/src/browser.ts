import type { Directory } from '../bindings/github.com/yebi511/PortPilot/internal/filesystem/models'

export interface BrowserState {
  directory: Directory | null
  loading: boolean
  error: string
  history: string[]
  historyIndex: number
  request: number
  scrollTop: number
  selected: string[]
  focused: string
  anchor: string
  sortKey: 'name' | 'size' | 'modifiedAt' | 'kind'
  ascending: boolean
}

export function newBrowser(): BrowserState {
  return { directory: null, loading: false, error: '', history: [], historyIndex: -1, request: 0, scrollTop: 0, selected: [], focused: '', anchor: '', sortKey: 'name', ascending: true }
}

export function parentDirectory(path: string) {
  if (!path || path === '/') return '/'
  return path.slice(0, path.lastIndexOf('/')) || '/'
}

export function recordDirectory(browser: BrowserState, directory: Directory, historyIndex?: number) {
  if (browser.directory?.path !== directory.path) {
    browser.scrollTop = 0
    browser.selected = []
    browser.focused = ''
    browser.anchor = ''
  } else {
    const paths = new Set((directory.entries ?? []).map(entry => entry.path))
    browser.selected = browser.selected.filter(path => paths.has(path))
    if (!paths.has(browser.focused)) browser.focused = ''
    if (!paths.has(browser.anchor)) browser.anchor = ''
  }
  browser.directory = directory
  if (historyIndex !== undefined) {
    browser.historyIndex = historyIndex
    browser.history[historyIndex] = directory.path
  } else if (browser.history[browser.historyIndex] !== directory.path) {
    browser.history = [...browser.history.slice(0, browser.historyIndex + 1), directory.path]
    browser.historyIndex = browser.history.length - 1
  }
}

export async function navigate(browser: BrowserState, load: () => Promise<Directory>, historyIndex?: number) {
  const request = ++browser.request
  browser.loading = true
  browser.error = ''
  try {
    const directory = await load()
    if (browser.request === request) recordDirectory(browser, directory, historyIndex)
  } catch (error) {
    if (browser.request === request) browser.error = String(error)
  } finally {
    if (browser.request === request) browser.loading = false
  }
}

export function formatSize(size: number) {
  if (size < 1024) return `${size} B`
  const units = ['KB', 'MB', 'GB', 'TB', 'PB']
  let value = size / 1024
  let unit = 0
  while (value >= 1024 && unit < units.length - 1) {
    value /= 1024
    unit++
  }
  return `${value < 10 ? value.toFixed(1) : Math.round(value)} ${units[unit]}`
}

export type FileAction = 'new-file' | 'new-directory' | 'rename' | 'delete' | 'permissions'
