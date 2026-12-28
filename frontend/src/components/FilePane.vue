<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref, watch } from 'vue'
import { formatSize, parentDirectory, type BrowserState, type FileAction } from '../browser'
import type { Entry } from '../../bindings/github.com/yebi511/PortPilot/internal/filesystem/models'

const props = defineProps<{ label: string; browser: BrowserState; available: boolean; remote?: boolean; transferEnabled?: boolean; connectionId?: string }>()
const emit = defineEmits<{ navigate: [path: string]; history: [index: number]; refresh: []; connect: []; operation: [action: FileAction, entries: Entry[]]; transfer: []; dragStart: [paths: string[]]; dragEnd: []; pointerDrop: [pane: string, target: string] }>()
const pathDraft = ref('')
const path = computed(() => props.browser.directory?.path ?? '')
const finderTarget = computed(() => props.remote && props.available && props.connectionId && path.value)
function finderAttributes(target: string) {
  return finderTarget.value ? { 'data-file-drop-target': '', 'data-pp-connection': props.connectionId, 'data-pp-target': target } : {}
}
watch(() => [path.value, props.browser], () => { pathDraft.value = path.value })
pathDraft.value = path.value

const types: Record<string, string> = { directory: '文件夹', file: '文件', symlink: '符号链接', other: '其他' }
const dateFormat = new Intl.DateTimeFormat('zh-CN', { dateStyle: 'short', timeStyle: 'short' })
const collator = new Intl.Collator('zh-CN', { numeric: true, sensitivity: 'base' })
const entries = computed(() => {
  const key = props.browser.sortKey
  const direction = props.browser.ascending ? 1 : -1
  return [...(props.browser.directory?.entries ?? [])].sort((a, b) => {
    let compared = 0
    if (key === 'size') compared = a.size - b.size
    else if (key === 'modifiedAt') compared = Date.parse(a.modifiedAt) - Date.parse(b.modifiedAt)
    else if (key === 'kind') compared = collator.compare(types[a.kind] ?? a.kind, types[b.kind] ?? b.kind)
    else compared = collator.compare(a.name, b.name)
    return direction * (compared || collator.compare(a.name, b.name))
  })
})

const rowHeight = 29
const scrollArea = ref<HTMLElement>()
const scrollTop = ref(props.browser.scrollTop)
const viewport = ref(600)
const menu = ref<{ x: number; y: number; entry: Entry | null } | null>(null)
const menuElement = ref<HTMLElement>()
const firstIndex = computed(() => Math.max(0, Math.min(entries.value.length, Math.floor(scrollTop.value / rowHeight) - 8)))
const lastIndex = computed(() => Math.min(entries.value.length, firstIndex.value + Math.ceil(viewport.value / rowHeight) + 18))
const visible = computed(() => entries.value.slice(firstIndex.value, lastIndex.value))
const selectedEntries = computed(() => {
  const selected = new Set(props.browser.selected)
  return entries.value.filter(entry => selected.has(entry.path))
})
const selectedSet = computed(() => new Set(props.browser.selected))
let resizeObserver: ResizeObserver | undefined
const dragPreview = ref<{ x: number; y: number; count: number } | null>(null)
let pointer: { id: number; x: number; y: number; entry: Entry; dragged: boolean } | null = null
let highlighted: HTMLElement | null = null
let suppressClick = false

function beginPointer(entry: Entry, event: PointerEvent) {
  suppressClick = false
  if (!props.transferEnabled || event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey) return
  pointer = { id: event.pointerId, x: event.clientX, y: event.clientY, entry, dragged: false }
  ;(event.currentTarget as HTMLElement).setPointerCapture(event.pointerId)
}

function pointerTarget(event: PointerEvent) {
  const element = document.elementFromPoint(event.clientX, event.clientY)
  const pane = element?.closest<HTMLElement>('[data-portpilot-pane]')
  if (!pane || pane.dataset.portpilotPane === (props.remote ? 'remote' : 'local') || !pane.dataset.panePath) return null
  const directory = element?.closest<HTMLElement>('[data-drop-directory]')
  return { pane: pane.dataset.portpilotPane!, path: directory?.dataset.dropDirectory || pane.dataset.panePath, element: directory ?? pane }
}

function movePointer(event: PointerEvent) {
  if (!pointer || event.pointerId !== pointer.id) return
  if (!pointer.dragged && Math.hypot(event.clientX - pointer.x, event.clientY - pointer.y) < 5) return
  if (!pointer.dragged) {
    window.getSelection()?.removeAllRanges()
    if (!selectedSet.value.has(pointer.entry.path)) select(pointer.entry)
    pointer.dragged = true
    emit('dragStart', selectedEntries.value.map(entry => entry.path))
  }
  event.preventDefault()
  dragPreview.value = { x: event.clientX + 12, y: event.clientY + 12, count: selectedEntries.value.length }
  highlighted?.classList.remove('pointer-drop-target')
  highlighted = pointerTarget(event)?.element ?? null
  highlighted?.classList.add('pointer-drop-target')
}

function finishPointer(event: PointerEvent, canceled = false) {
  if (!pointer || event.pointerId !== pointer.id) return
  const dragged = pointer.dragged
  pointer = null
  dragPreview.value = null
  highlighted?.classList.remove('pointer-drop-target')
  highlighted = null
  if (!dragged) return
  suppressClick = true
  const target = !canceled ? pointerTarget(event) : null
  if (target) emit('pointerDrop', target.pane, target.path)
  emit('dragEnd')
}

watch(menuElement, element => element?.querySelector('button')?.focus())

function handleMenuKey(event: KeyboardEvent) {
  if (event.key === 'Escape') {
    menu.value = null
    scrollArea.value?.focus()
    return
  }
  if (!['ArrowDown', 'ArrowUp'].includes(event.key)) return
  event.preventDefault()
  const buttons = Array.from(menuElement.value?.querySelectorAll('button') ?? [])
  const index = buttons.findIndex(button => button === document.activeElement)
  const next = (index + (event.key === 'ArrowDown' ? 1 : -1) + buttons.length) % buttons.length
  buttons[next]?.focus()
}

function updateViewport() {
  viewport.value = scrollArea.value?.clientHeight ?? 600
}

watch(scrollArea, (element) => {
  resizeObserver?.disconnect()
  if (element) {
    resizeObserver = new ResizeObserver(updateViewport)
    resizeObserver.observe(element)
    updateViewport()
    element.scrollTop = props.browser.scrollTop
  }
})

watch(() => [path.value, props.browser], () => {
  const position = props.browser.scrollTop
  if (scrollArea.value) scrollArea.value.scrollTop = position
  scrollTop.value = position
  menu.value = null
}, { flush: 'post' })

function sort(key: BrowserState['sortKey']) {
  if (props.browser.sortKey === key) props.browser.ascending = !props.browser.ascending
  else {
    props.browser.sortKey = key
    props.browser.ascending = true
  }
  if (scrollArea.value) scrollArea.value.scrollTop = 0
  scrollTop.value = 0
  props.browser.scrollTop = 0
}

function rememberScroll(event: Event) {
  scrollTop.value = (event.target as HTMLElement).scrollTop
  props.browser.scrollTop = scrollTop.value
}

function select(entry: Entry, range = false, toggle = false) {
  const browser = props.browser
  if (range && browser.anchor) {
    const from = entries.value.findIndex(item => item.path === browser.anchor)
    const to = entries.value.findIndex(item => item.path === entry.path)
    if (from !== -1 && to !== -1) browser.selected = entries.value.slice(Math.min(from, to), Math.max(from, to) + 1).map(item => item.path)
  } else if (toggle) {
    browser.selected = browser.selected.includes(entry.path)
      ? browser.selected.filter(item => item !== entry.path)
      : [...browser.selected, entry.path]
    browser.anchor = entry.path
  } else {
    browser.selected = [entry.path]
    browser.anchor = entry.path
  }
  browser.focused = entry.path
}

function clickEntry(entry: Entry, event: MouseEvent) {
  if (suppressClick) { suppressClick = false; return }
  select(entry, event.shiftKey, event.metaKey || event.ctrlKey)
  scrollArea.value?.focus({ preventScroll: true })
}

function open(entry?: Entry) {
  if (entry && (entry.kind === 'directory' || entry.kind === 'symlink')) emit('navigate', entry.path)
}

function selectAll() {
  props.browser.selected = entries.value.map(entry => entry.path)
}

function ensureVisible(index: number) {
  const element = scrollArea.value
  if (!element) return
  const top = index * rowHeight
  if (top < element.scrollTop) element.scrollTop = top
  else if (top + rowHeight > element.scrollTop + element.clientHeight - 28) element.scrollTop = top + rowHeight - element.clientHeight + 28
}

function handleKey(event: KeyboardEvent) {
  const browser = props.browser
  if (menu.value && event.key === 'Escape') {
    menu.value = null
    event.preventDefault()
    return
  }
  if ((event.metaKey || event.ctrlKey) && event.key.toLowerCase() === 'a') {
    event.preventDefault()
    selectAll()
    return
  }
  if ((event.metaKey || event.ctrlKey) && event.key === 'Backspace' && selectedEntries.value.length) {
    event.preventDefault()
    request('delete')
    return
  }
  if ((event.metaKey || event.ctrlKey) && event.shiftKey && event.key.toLowerCase() === 'n' && path.value) {
    event.preventDefault()
    request('new-directory')
    return
  }
  if (event.key === 'F2' && selectedEntries.value.length === 1) {
    event.preventDefault()
    request('rename')
    return
  }
  if (event.key === 'Enter') {
    event.preventDefault()
    if (selectedEntries.value.length === 1) open(selectedEntries.value[0])
    return
  }
  if (event.key === 'Escape') {
    browser.selected = []
    browser.focused = ''
    browser.anchor = ''
    return
  }
  if (event.key === 'ContextMenu' || event.shiftKey && event.key === 'F10') {
    event.preventDefault()
    const bounds = scrollArea.value?.getBoundingClientRect()
    if (bounds) showMenu(bounds.left + 12, bounds.top + 38, selectedEntries.value[0] ?? null)
    return
  }
  if (!['ArrowUp', 'ArrowDown', 'Home', 'End'].includes(event.key) || entries.value.length === 0) return
  event.preventDefault()
  const index = entries.value.findIndex(entry => entry.path === browser.focused)
  let next = index < 0 ? 0 : index
  if (event.key === 'ArrowUp' && index >= 0) next--
  else if (event.key === 'ArrowDown' && index >= 0) next++
  else if (event.key === 'Home') next = 0
  else if (event.key === 'End') next = entries.value.length - 1
  next = Math.max(0, Math.min(entries.value.length - 1, next))
  select(entries.value[next], event.shiftKey)
  ensureVisible(next)
}

function showMenu(x: number, y: number, entry: Entry | null) {
  if (entry && !selectedSet.value.has(entry.path)) select(entry)
  menu.value = { x: Math.max(5, Math.min(x, window.innerWidth - 175)), y: Math.max(5, Math.min(y, window.innerHeight - 280)), entry }
}

function contextMenu(event: MouseEvent, entry: Entry | null) {
  event.preventDefault()
  showMenu(event.clientX, event.clientY, entry)
}

function request(action: FileAction) {
  menu.value = null
  emit('operation', action, selectedEntries.value)
}

function menuAction(action: () => void) {
  menu.value = null
  action()
}

function dismissMenu(event: MouseEvent) {
  if (!(event.target as HTMLElement).closest('.file-context-menu')) menu.value = null
}
onMounted(() => document.addEventListener('mousedown', dismissMenu))
onUnmounted(() => {
  resizeObserver?.disconnect()
  document.removeEventListener('mousedown', dismissMenu)
})
</script>

<template>
  <section class="file-pane" :aria-label="label" :data-portpilot-pane="remote ? 'remote' : 'local'" :data-pane-path="available ? path : ''">
    <div class="pane-toolbar">
      <div class="nav-group">
        <button class="tool-button" title="后退" :aria-label="`${label}后退`" :disabled="browser.historyIndex <= 0" @click="emit('history', browser.historyIndex - 1)">‹</button>
        <button class="tool-button" title="前进" :aria-label="`${label}前进`" :disabled="browser.historyIndex >= browser.history.length - 1" @click="emit('history', browser.historyIndex + 1)">›</button>
        <button class="tool-button up-button" title="上级目录" :aria-label="`${label}上级目录`" :disabled="!available || !path || path === '/'" @click="emit('navigate', parentDirectory(path))">↑</button>
      </div>
      <form class="path-form" @submit.prevent="emit('navigate', pathDraft)">
        <svg viewBox="0 0 20 20" fill="none" stroke="currentColor" stroke-width="1.4" aria-hidden="true"><path d="M2.5 6.5v9h15v-11h-7l-2-2h-6z" stroke-linejoin="round"/></svg>
        <input v-model="pathDraft" :aria-label="`${label}路径`" :placeholder="remote ? '远程路径' : '本地路径'" :disabled="!available" spellcheck="false" />
      </form>
      <button class="tool-button" title="文件操作" :aria-label="`${label}文件操作`" :disabled="!available || !path" @click="showMenu(($event.currentTarget as HTMLElement).getBoundingClientRect().left, ($event.currentTarget as HTMLElement).getBoundingClientRect().bottom, null)">＋</button>
      <button class="tool-button" title="刷新" :aria-label="`${label}刷新`" :disabled="!available || !path" @click="emit('refresh')">
        <svg viewBox="0 0 20 20" fill="none" stroke="currentColor" stroke-width="1.5" aria-hidden="true"><path d="M16 6a6.5 6.5 0 1 0 .4 7M16 2.5V7h-4.5" stroke-linecap="round" stroke-linejoin="round"/></svg>
      </button>
    </div>
    <p v-if="browser.error" class="pane-error" role="alert">{{ browser.error }}</p>
    <div v-if="!available && !browser.loading" class="pane-empty">
      <strong>连接 SFTP 服务器</strong>
      <p>选择已保存的服务器，开始浏览远程文件。</p>
      <button class="button primary" @click="emit('connect')">选择服务器</button>
    </div>
    <div v-else ref="scrollArea" class="file-area" tabindex="0" :aria-label="`${label}文件列表`" v-bind="finderAttributes(path)" @scroll="rememberScroll"
      @keydown="handleKey" @contextmenu.self="contextMenu($event, null)" @click.self="browser.selected = []; browser.focused = ''">
      <table class="file-table" role="grid" aria-multiselectable="true" :aria-rowcount="entries.length + 1">
        <thead><tr>
          <th v-for="column in [{ key: 'name', label: '名称' }, { key: 'size', label: '大小' }, { key: 'kind', label: '类型' }, { key: 'modifiedAt', label: '修改时间' }]" :key="column.key"
            :aria-sort="browser.sortKey === column.key ? browser.ascending ? 'ascending' : 'descending' : 'none'">
            <button class="sort-button" @click="sort(column.key as BrowserState['sortKey'])">{{ column.label }}<span v-if="browser.sortKey === column.key" aria-hidden="true">{{ browser.ascending ? '▴' : '▾' }}</span></button>
          </th>
        </tr></thead>
        <tbody>
          <tr v-if="firstIndex > 0" aria-hidden="true" class="virtual-spacer"><td colspan="4" :style="{ height: firstIndex * rowHeight + 'px' }"></td></tr>
          <tr v-for="(entry, index) in visible" :key="entry.path" :title="entry.name" :aria-rowindex="firstIndex + index + 2" :aria-selected="selectedSet.has(entry.path)"
            :class="{ selected: selectedSet.has(entry.path), focused: browser.focused === entry.path }" :data-drop-directory="entry.kind === 'directory' ? entry.path : undefined" v-bind="entry.kind === 'directory' ? finderAttributes(entry.path) : {}" @pointerdown="beginPointer(entry, $event)" @pointermove="movePointer" @pointerup="finishPointer($event)" @pointercancel="finishPointer($event, true)"
            @click="clickEntry(entry, $event)" @dblclick="open(entry)" @contextmenu.stop="contextMenu($event, entry)">
            <td>
              <div class="entry-name">
                <svg v-if="entry.kind === 'directory'" class="entry-icon folder" viewBox="0 0 22 20" aria-hidden="true"><path d="M1 4a2 2 0 0 1 2-2h6l2 2h8a2 2 0 0 1 2 2v11a2 2 0 0 1-2 2H3a2 2 0 0 1-2-2z" fill="currentColor"/><path d="M1 6h20" stroke="white" stroke-opacity=".45"/></svg>
                <svg v-else class="entry-icon document" viewBox="0 0 20 22" aria-hidden="true"><path d="M4 1h8l5 5v14H4z" fill="var(--surface)" stroke="currentColor" stroke-width="1.2" stroke-linejoin="round"/><path d="M12 1v5h5M7 11h7M7 14h7" fill="none" stroke="currentColor" stroke-width="1.2" stroke-linecap="round"/></svg>
                <span class="entry-text">{{ entry.name }}</span>
                <span v-if="entry.kind === 'symlink'" class="link-marker" :title="types[entry.kind]">↗</span>
              </div>
            </td>
            <td>{{ entry.kind === 'directory' ? '—' : formatSize(entry.size) }}</td>
            <td>{{ types[entry.kind] }}</td>
            <td>{{ dateFormat.format(new Date(entry.modifiedAt)) }}</td>
          </tr>
          <tr v-if="lastIndex < entries.length" aria-hidden="true" class="virtual-spacer"><td colspan="4" :style="{ height: (entries.length - lastIndex) * rowHeight + 'px' }"></td></tr>
        </tbody>
      </table>
      <div v-if="browser.loading" class="pane-loading" role="status">加载中…</div>
      <div v-else-if="entries.length === 0 && !browser.error && browser.directory" class="pane-loading">此文件夹为空</div>
    </div>
    <footer class="pane-footer"><span>{{ browser.loading ? '加载中…' : browser.directory ? `${entries.length} 个项目${browser.selected.length ? ` · 已选 ${browser.selected.length}` : ''}` : '未连接' }}</span><span v-if="path" class="footer-path" :title="path">{{ path }}</span></footer>
    <Teleport to="body">
      <div v-if="dragPreview" class="drag-preview" :style="{ left: dragPreview.x + 'px', top: dragPreview.y + 'px' }">{{ dragPreview.count }} 个项目</div>
      <div v-if="menu" ref="menuElement" class="file-context-menu" role="menu" :style="{ left: menu.x + 'px', top: menu.y + 'px' }" @keydown="handleMenuKey">
        <button v-if="menu.entry?.kind === 'directory' || menu.entry?.kind === 'symlink'" role="menuitem" @click="menuAction(() => open(selectedEntries[0]))">打开</button>
        <button v-if="transferEnabled && selectedEntries.length" role="menuitem" @click="menuAction(() => emit('transfer'))">{{ remote ? '下载' : '上传' }}</button>
        <button role="menuitem" @click="request('new-file')">新建空文件…</button>
        <button role="menuitem" @click="request('new-directory')">新建文件夹…</button>
        <button v-if="selectedEntries.length === 1" role="menuitem" @click="request('rename')">重命名…</button>
        <button v-if="remote && selectedEntries.length === 1" role="menuitem" @click="request('permissions')">权限…</button>
        <button v-if="selectedEntries.length" role="menuitem" class="danger" @click="request('delete')">删除…</button>
        <button role="menuitem" @click="menuAction(() => emit('refresh'))">刷新目录</button>
        <button role="menuitem" @click="menuAction(selectAll)">全选</button>
        <button role="menuitem" @click="menuAction(() => emit('navigate', parentDirectory(path)))">上级目录</button>
      </div>
    </Teleport>
  </section>
</template>
