<script setup lang="ts">
import { computed, onMounted, onUnmounted, reactive, ref } from 'vue'
import { Events } from '@wailsio/runtime'
import { ApplicationReady, TransfersSnapshot, FinderDrop, FinderExport } from '../bindings/events'
import { Initialize } from '../bindings/github.com/yebi511/PortPilot/appservice'
import * as Files from '../bindings/github.com/yebi511/PortPilot/fileservice'
import * as Transfers from '../bindings/github.com/yebi511/PortPilot/transferservice'
import type { TransferSnapshot } from '../bindings/github.com/yebi511/PortPilot/models'
import type { TransferView } from '../bindings/github.com/yebi511/PortPilot/internal/transfers/models'
import { ConnectionStatus, type AuthenticationChallenge, type HostKeyChallenge } from '../bindings/github.com/yebi511/PortPilot/internal/connections/models'
import type { Entry } from '../bindings/github.com/yebi511/PortPilot/internal/filesystem/models'
import { TransferDirection, type ServerProfile } from '../bindings/github.com/yebi511/PortPilot/internal/storage/models'
import { navigate, newBrowser, recordDirectory, type BrowserState, type FileAction } from './browser'
import ServerManager from './components/ServerManager.vue'
import FilePane from './components/FilePane.vue'
import ConnectionPrompt from './components/ConnectionPrompt.vue'
import FileOperationDialog from './components/FileOperationDialog.vue'
import TransferQueue from './components/TransferQueue.vue'
import TransferSettings from './components/TransferSettings.vue'

const appName = ref('PortPilot')
const initializedVersion = ref('')
const startupError = ref('')
const showServers = ref(false)
const showSettings = ref(false)
const local = reactive(newBrowser())
interface RemoteTab {
  key: number
  connectionId: string
  profile: ServerProfile
  browser: BrowserState
  status: ConnectionStatus
  connecting: boolean
  closed: boolean
  attempt: number
  hostKey: HostKeyChallenge | null
  authentication: AuthenticationChallenge | null
}
const tabs = ref<RemoteTab[]>([])
const activeKey = ref(0)
let nextTab = 0
const emptyRemote = reactive(newBrowser())
const activeTab = computed(() => tabs.value.find(tab => tab.key === activeKey.value))
const remote = computed(() => activeTab.value?.browser ?? emptyRemote)
const split = ref(50)
const panes = ref<HTMLElement>()
const remoteAvailable = computed(() => Boolean(activeTab.value?.connectionId && remote.value.directory))
const statusLabels = { connecting: '连接中', ready: '已连接', disconnected: '已断开', failed: '连接失败', '': '未连接' }
let stateTimer: ReturnType<typeof setInterval> | undefined
let unsubscribe: (() => void) | undefined
let unsubscribeTransfers: (() => void) | undefined
let unsubscribeFinderDrop: (() => void) | undefined
let unsubscribeFinderExport: (() => void) | undefined
const transferViews = ref<TransferView[]>([])
const queueExpanded = ref(false)
const queueError = ref('')
let queueSequence = 0
const enqueueBusy = ref(false)
const finderArmed = ref(false)
const finderBusy = ref(false)
const finderButton = ref<HTMLButtonElement>()
const finderMessage = ref('')
let finderToken = ''
let finderSequence = 0

async function prepareFinderExport() {
  const tab = activeTab.value
  const button = finderButton.value
  if (!tab?.connectionId || !button || finderBusy.value) return
  if (finderArmed.value) {
    await Transfers.CancelFinderExport()
    finderArmed.value = false
    return
  }
  const selected = new Set(tab.browser.selected)
  const entries = tab.browser.directory?.entries?.filter(entry =>
    selected.has(entry.path) && (entry.kind === 'file' || entry.kind === 'directory')
  ) ?? []
  if (!entries.length) return
  const bounds = button.getBoundingClientRect()
  finderToken = String(++finderSequence)
  finderBusy.value = true
  finderMessage.value = ''
  try {
    await Transfers.ArmFinderExport(tab.connectionId, entries, { x: bounds.x, y: bounds.y, width: bounds.width, height: bounds.height }, finderToken)
    finderArmed.value = true
  } catch (error) {
    finderMessage.value = String(error)
  } finally {
    finderBusy.value = false
  }
}

function applyTransferSnapshot(snapshot: TransferSnapshot) {
  if (snapshot.sequence < queueSequence) return
  queueSequence = snapshot.sequence
  transferViews.value = snapshot.transfers ?? []
}

async function refreshQueue() {
  try {
    applyTransferSnapshot(await Transfers.Snapshot())
    queueError.value = ''
  } catch (error) {
    queueError.value = String(error)
  }
}

type DragSelection = { direction: TransferDirection; paths: string[]; connectionId: string }
const dragging = ref<DragSelection | null>(null)

function beginDrag(direction: TransferDirection, paths: string[]) {
  dragging.value = { direction, paths: [...paths], connectionId: activeTab.value?.connectionId ?? '' }
}

function dropTransfer(direction: TransferDirection, target: string) {
  const drag = dragging.value
  dragging.value = null
  if (!drag || drag.direction !== direction) return
  const id = direction === TransferDirection.Upload ? activeTab.value?.connectionId ?? '' : drag.connectionId
  return enqueuePaths(direction, drag.paths, target, id)
}

async function enqueueTransfer(direction: TransferDirection) {
  const tab = activeTab.value
  if (!tab?.connectionId || !tab.browser.directory || !local.directory) return
  const upload = direction === TransferDirection.Upload
  const sources = [...(upload ? local.selected : tab.browser.selected)]
  const target = upload ? tab.browser.directory.path : local.directory.path
  return enqueuePaths(direction, sources, target, tab.connectionId)
}

async function enqueuePaths(direction: TransferDirection, sources: string[], target: string, connectionId: string) {
  if (!connectionId || !target || !sources.length) return
  enqueueBusy.value = true
  queueExpanded.value = true
  queueError.value = ''
  try {
    await Transfers.Enqueue(connectionId, { direction, sources, targetDirectory: target })
    await refreshQueue()
  } catch (error) {
    queueError.value = String(error)
  } finally {
    enqueueBusy.value = false
  }
}
interface Operation {
  action: FileAction
  tab: RemoteTab | undefined
  directory: string
  entries: Entry[]
  permissions?: number
  busy: boolean
  error: string
}
const operation = ref<Operation | null>(null)

async function requestOperation(action: FileAction, entries: Entry[], tab?: RemoteTab) {
  const browser = tab?.browser ?? local
  if (!browser.directory) return
  if ((action === 'rename' || action === 'permissions') && entries.length !== 1) return
  if (action === 'delete' && !entries.length) return
  const request = reactive<Operation>({ action, tab, directory: browser.directory.path, entries: [...entries], busy: false, error: '' })
  operation.value = request
  if (action === 'permissions') {
    request.busy = true
    try {
      const info = await Files.StatEntry(tab?.connectionId ?? '', entries[0].path)
      request.permissions = info.mode
    } catch (error) {
      request.error = String(error)
    } finally {
      request.busy = false
    }
  }
}

async function submitOperation(value: string) {
  const request = operation.value
  if (!request) return
  request.busy = true
  request.error = ''
  const id = request.tab?.connectionId ?? ''
  const browser = request.tab?.browser ?? local
  try {
    let failures: string[] = []
    switch (request.action) {
      case 'new-file':
      case 'new-directory':
        await Files.CreateEntry(id, request.directory, value, request.action === 'new-directory')
        break
      case 'rename':
        await Files.RenameEntry(id, request.entries[0].path, value)
        break
      case 'permissions':
        await Files.SetPermissions(id, request.entries[0].path, Number.parseInt(value, 8))
        break
      case 'delete': {
        const results = await Files.DeleteEntries(id, request.entries.map(entry => entry.path))
        failures = (results ?? []).filter(result => result.error).map(result => `${result.path}: ${result.error}`)
        break
      }
    }
    operation.value = null
    if (!request.tab?.closed) {
      const current = browser.directory?.path ?? request.directory
      if (request.tab) await loadRemoteTab(request.tab, current, browser.historyIndex)
      else await loadLocal(current, browser.historyIndex)
      if (failures.length) browser.error = `部分项目删除失败：${failures.join('；')}`
    }
  } catch (error) {
    request.error = String(error)
  } finally {
    request.busy = false
  }
}


function loadLocal(path: string, index?: number) {
  return navigate(local, () => Files.ListLocal(local.directory?.path ?? '', path), index)
}

function loadRemote(path: string, index?: number) {
  const tab = activeTab.value
  if (!tab?.connectionId) return
  return loadRemoteTab(tab, path, index)
}

function loadRemoteTab(tab: RemoteTab, path: string, index?: number) {
  const id = tab.connectionId
  return navigate(tab.browser, () => Files.ListRemote(id, tab.browser.directory?.path ?? '', path), index)
}

function loadHistory(browser: BrowserState, index: number, load: (path: string, index?: number) => unknown) {
  const path = browser.history[index]
  if (path) load(path, index)
}

function resize(event: PointerEvent) {
  const divider = event.currentTarget as HTMLElement
  if (!panes.value) return
  divider.setPointerCapture(event.pointerId)
  const bounds = panes.value.getBoundingClientRect()
  const move = (e: PointerEvent) => { split.value = Math.max(25, Math.min(75, (e.clientX - bounds.left) / bounds.width * 100)) }
  const end = () => {
    divider.removeEventListener('pointermove', move)
    divider.removeEventListener('pointerup', end)
    divider.removeEventListener('pointercancel', end)
  }
  divider.addEventListener('pointermove', move)
  divider.addEventListener('pointerup', end)
  divider.addEventListener('pointercancel', end)
}

async function connectRoute(route: ServerProfile[]) {
  const destination = route.at(-1)
  if (!destination) return
  showServers.value = false
  const tab = reactive<RemoteTab>({
    key: ++nextTab, profile: destination, connectionId: '', browser: newBrowser(),
    status: ConnectionStatus.StatusConnecting, connecting: true, closed: false,
    attempt: 0, hostKey: null, authentication: null,
  })
  tabs.value.push(tab)
  activeKey.value = tab.key
  tab.browser.loading = true
  try {
    const state = await Files.CreateConnection(destination.id)
    if (tab.closed) {
      await Files.CloseConnection(state.id)
      return
    }
    tab.connectionId = state.id
    await connectAttempt(tab)
  } catch (error) {
    tab.status = ConnectionStatus.StatusFailed
    tab.browser.error = String(error)
    tab.browser.loading = false
    tab.connecting = false
  }
}

async function connectAttempt(tab: RemoteTab, secrets: Record<string, string> = {}) {
  const id = tab.connectionId
  if (!id || tab.closed) return
  const attempt = ++tab.attempt
  const request = ++tab.browser.request
  tab.connecting = true
  tab.status = ConnectionStatus.StatusConnecting
  tab.browser.loading = true
  tab.browser.error = ''
  tab.hostKey = null
  tab.authentication = null
  try {
    const result = await Files.Connect(id, secrets)
    if (tab.closed || attempt !== tab.attempt) return
    tab.hostKey = result.hostKey
    tab.authentication = result.authentication
    tab.status = result.state.status
    if (tab.browser.request !== request) return
    tab.browser.error = result.error
    if (result.directory.path) {
      const previous = tab.browser.directory?.path
      if (previous && previous !== result.directory.path) await loadRemoteTab(tab, previous, tab.browser.historyIndex)
      else recordDirectory(tab.browser, result.directory)
    }
  } catch (error) {
    if (!tab.closed && attempt === tab.attempt) {
      tab.status = ConnectionStatus.StatusFailed
      if (tab.browser.request === request) tab.browser.error = String(error)
    }
  } finally {
    if (!tab.closed && attempt === tab.attempt) {
      tab.connecting = false
      if (tab.browser.request === request) tab.browser.loading = false
    }
  }
}

async function confirmKey(accepted: boolean) {
  const tab = activeTab.value
  const challenge = tab?.hostKey
  if (!tab || !challenge) return
  try {
    await Files.ConfirmHostKey(challenge.id, accepted)
    tab.hostKey = null
    if (accepted) await connectAttempt(tab)
    else {
      await Files.DismissConnectionPrompt(tab.connectionId)
      tab.browser.error = '已拒绝主机密钥，连接已停止。'
    }
  } catch (error) {
    tab.hostKey = null
    await Files.DismissConnectionPrompt(tab.connectionId).catch(() => {})
    tab.browser.error = String(error)
  }
}

function authenticate(secret: string) {
  const tab = activeTab.value
  if (tab?.authentication) connectAttempt(tab, { [tab.authentication.profileId]: secret })
}

async function cancelAuth() {
  const tab = activeTab.value
  if (!tab) return
  await Files.DismissConnectionPrompt(tab.connectionId).catch(() => {})
  tab.authentication = null
  tab.browser.error = '认证已取消。'
}

async function closeRemote(tab: RemoteTab) {
  tab.closed = true
  tab.browser.request++
  tab.attempt++
  const index = tabs.value.findIndex(item => item.key === tab.key)
  tabs.value = tabs.value.filter(item => item.key !== tab.key)
  if (activeKey.value === tab.key) activeKey.value = tabs.value[Math.max(0, index - 1)]?.key ?? 0
  if (tab.hostKey) await Files.ConfirmHostKey(tab.hostKey.id, false).catch(() => {})
  if (tab.connectionId) await Files.CloseConnection(tab.connectionId)
}

async function refreshConnectionStates() {
  await Promise.all(tabs.value.map(async tab => {
    if (tab.closed || tab.connecting || !tab.connectionId || tab.hostKey || tab.authentication) return
    try {
      const state = await Files.ConnectionState(tab.connectionId)
      if (!tab.closed && !tab.connecting) {
        tab.status = state.status
        tab.hostKey = state.hostKey
        tab.authentication = state.authentication
        if (state.status !== ConnectionStatus.StatusReady && state.error && !tab.browser.error) tab.browser.error = state.error
      }
    } catch {
      if (!tab.closed && !tab.connecting) tab.status = ConnectionStatus.StatusDisconnected
    }
  }))
}

onMounted(async () => {
  unsubscribe = Events.On(ApplicationReady, (event) => { initializedVersion.value = event.data.version })
  unsubscribeTransfers = Events.On(TransfersSnapshot, event => applyTransferSnapshot(event.data))
  unsubscribeFinderDrop = Events.On(FinderDrop, event => {
    queueExpanded.value = true
    if (event.data.error) queueError.value = event.data.error
    else refreshQueue()
  })
  unsubscribeFinderExport = Events.On(FinderExport, event => {
    const { token, state, message } = event.data
    if (token === finderToken && ['started', 'accepted', 'canceled'].includes(state)) finderArmed.value = false
    if (state === 'queued') {
      queueExpanded.value = true
      refreshQueue()
    }
    if (state === 'failed') { queueExpanded.value = true; finderMessage.value = message }
  })
  refreshQueue()
  loadLocal('')
  stateTimer = setInterval(refreshConnectionStates, 1500)
  try {
    const info = await Initialize()
    appName.value = info.name
  } catch (error) {
    startupError.value = String(error)
  }
})
onUnmounted(() => {
  unsubscribe?.()
  unsubscribeTransfers?.()
  unsubscribeFinderDrop?.()
  unsubscribeFinderExport?.()
  if (stateTimer) clearInterval(stateTimer)
  for (const tab of tabs.value) if (tab.connectionId) Files.CloseConnection(tab.connectionId)
})
</script>

<template>
  <main class="window-content">
    <header class="app-toolbar">
      <div class="brand"><strong>{{ appName }}</strong><span class="version">{{ initializedVersion }}</span></div>
      <div class="toolbar-actions">
        <button class="button toolbar-action" :disabled="!remoteAvailable || !local.selected.length || enqueueBusy" @click="enqueueTransfer(TransferDirection.Upload)"><span aria-hidden="true">↑</span> 上传</button>
        <button class="button toolbar-action" :disabled="!remoteAvailable || !remote.selected.length || enqueueBusy" @click="enqueueTransfer(TransferDirection.Download)"><span aria-hidden="true">↓</span> 下载</button>
        <button ref="finderButton" class="button toolbar-action finder-drag" :class="{ armed: finderArmed }" :disabled="!finderArmed && (!remoteAvailable || !remote.selected.length || finderBusy)" :title="finderArmed ? '按住此按钮并拖向 Finder，或点击取消' : '将选中的远程项目拖到 Finder'" @click="prepareFinderExport">{{ finderArmed ? '拖动此处' : '拖到 Finder' }}</button>
        <button class="button toolbar-action" @click="showSettings = true">设置</button>
        <button class="button toolbar-action" @click="showServers = true">
          <svg viewBox="0 0 22 22" fill="none" stroke="currentColor" stroke-width="1.5" aria-hidden="true"><rect x="3" y="3" width="16" height="7" rx="2"/><rect x="3" y="12" width="16" height="7" rx="2"/><path d="M7 6.5h.1M7 15.5h.1M11 6.5h5M11 15.5h5" stroke-linecap="round"/></svg>
          服务器
        </button>
      </div>
    </header>
    <p v-if="finderArmed" class="notice finder-hint" role="status">按住「拖动此处」按钮，将所选项目拖到 Finder 的目标文件夹。</p>
    <p v-else-if="finderMessage" class="notice error" role="alert">{{ finderMessage }} <button class="button compact" @click="finderMessage = ''">关闭</button></p>
    <p v-if="startupError" class="notice error" role="alert">{{ startupError }}</p>
    <div ref="panes" class="browser-panes" :style="{ gridTemplateColumns: `minmax(0, ${split}fr) 5px minmax(0, ${100 - split}fr)` }">
      <div class="browser-column">
        <div class="pane-heading"><strong>本地</strong><span class="pane-subtitle">这台 Mac</span></div>
        <FilePane label="本地" :browser="local" :available="true" :transfer-enabled="remoteAvailable" @transfer="enqueueTransfer(TransferDirection.Upload)" @drag-start="paths => beginDrag(TransferDirection.Upload, paths)" @drag-end="dragging = null" @pointer-drop="(pane, target) => dropTransfer(pane === 'remote' ? TransferDirection.Upload : TransferDirection.Download, target)" @navigate="loadLocal" @history="loadHistory(local, $event, loadLocal)" @refresh="loadLocal(local.directory?.path ?? '')" @operation="(action, entries) => requestOperation(action, entries)" />
      </div>
      <div class="splitter" role="separator" aria-label="调整左右文件栏" aria-orientation="vertical" tabindex="0" :aria-valuenow="Math.round(split)" @pointerdown="resize" @keydown.left.prevent="split = Math.max(25, split - 3)" @keydown.right.prevent="split = Math.min(75, split + 3)"></div>
      <div class="browser-column">
        <div class="pane-heading">
          <strong>远程</strong>
          <div v-if="tabs.length" class="remote-tabs" role="tablist" aria-label="远程服务器">
            <div v-for="tab in tabs" :key="tab.key" class="remote-tab" :class="{ active: activeKey === tab.key }">
              <button role="tab" :aria-selected="activeKey === tab.key" :title="`${tab.profile.name} · ${tab.hostKey ? '等待主机确认' : tab.authentication ? '等待认证' : statusLabels[tab.status]}`" @click="activeKey = tab.key">
                <span class="connection-dot" :class="{ online: tab.status === ConnectionStatus.StatusReady, waiting: tab.connecting || tab.hostKey || tab.authentication }"></span>{{ tab.profile.name }}
              </button>
              <button class="tab-close" title="关闭连接" :aria-label="`关闭 ${tab.profile.name} 标签页`" @click="closeRemote(tab)">×</button>
            </div>
          </div>
          <span v-else class="pane-subtitle">SFTP</span>
          <button v-if="activeTab && activeTab.status !== ConnectionStatus.StatusReady && !activeTab.connecting" class="button compact" @click="connectAttempt(activeTab)">重连</button>
          <button class="tool-button add-server" title="连接服务器" aria-label="连接服务器" @click="showServers = true">＋</button>
        </div>
        <FilePane label="远程" :connection-id="activeTab?.connectionId" :browser="remote" :available="remoteAvailable" remote :transfer-enabled="remoteAvailable && Boolean(local.directory)" @transfer="enqueueTransfer(TransferDirection.Download)" @drag-start="paths => beginDrag(TransferDirection.Download, paths)" @drag-end="dragging = null" @pointer-drop="(pane, target) => dropTransfer(pane === 'remote' ? TransferDirection.Upload : TransferDirection.Download, target)" @navigate="loadRemote" @history="loadHistory(remote, $event, loadRemote)" @refresh="loadRemote(remote.directory?.path ?? '')" @connect="showServers = true" @operation="(action, entries) => requestOperation(action, entries, activeTab)" />
      </div>
    </div>
    <TransferQueue :transfers="transferViews" :expanded="queueExpanded" :error="queueError"
      :blocked="showServers || showSettings || !!operation || !!activeTab?.hostKey || !!activeTab?.authentication"
      @toggle="queueExpanded = !queueExpanded" @refresh="refreshQueue" />
    <TransferSettings v-if="showSettings" @close="showSettings = false" />
    <div v-if="showServers" class="modal-backdrop">
      <section class="server-modal" role="dialog" aria-modal="true" aria-label="服务器管理">
        <header class="modal-title"><strong>服务器管理</strong><button class="tool-button" aria-label="关闭服务器管理" @click="showServers = false">×</button></header>
        <ServerManager @connect="connectRoute" />
      </section>
    </div>
    <FileOperationDialog v-if="operation" :action="operation.action" :entries="operation.entries" :directory="operation.directory" :permissions="operation.permissions" :busy="operation.busy" :error="operation.error" @submit="submitOperation" @cancel="operation = null" />
    <ConnectionPrompt v-if="activeTab && (activeTab.hostKey || activeTab.authentication)" :key="activeTab.key" :host-key="activeTab.hostKey" :authentication="activeTab.authentication" :busy="activeTab.connecting" @trust="confirmKey" @authenticate="authenticate" @cancel="cancelAuth" />
  </main>
</template>

<style src="./style.css"></style>
