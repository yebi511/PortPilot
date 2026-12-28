<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import TransferConflictDialog from './TransferConflictDialog.vue'
import type { TaskAuthentication, TransferView } from '../../bindings/github.com/yebi511/PortPilot/internal/transfers/models'
import { AuthMethod, TransferStatus, type TransferTask } from '../../bindings/github.com/yebi511/PortPilot/internal/storage/models'
import { formatSize } from '../browser'
import * as Transfers from '../../bindings/github.com/yebi511/PortPilot/transferservice'

const props = defineProps<{ transfers: TransferView[]; expanded: boolean; error: string; blocked: boolean }>()
const emit = defineEmits<{ toggle: []; refresh: [] }>()
const actionId = ref('')
const actionBusy = ref(false)
const actionError = ref('')
const authentication = ref<TaskAuthentication | null>(null)
const secret = ref('')
const actionTask = computed(() => props.transfers.find(view => view.task.id === actionId.value)?.task)
const terminal = (task: TransferTask) => ['completed', 'canceled', 'skipped'].includes(task.status)
async function showAction(task: TransferTask) {
  actionId.value = task.id
  actionError.value = ''
  authentication.value = null
  secret.value = ''
  if (task.status !== TransferStatus.WaitingAuth) return
  actionBusy.value = true
  try { authentication.value = await Transfers.Authentication(task.id) }
  catch (error) { actionError.value = String(error) }
  finally { actionBusy.value = false }
}
function closeAction() {
  actionId.value = ''
  authentication.value = null
  secret.value = ''
}
function submitAuthentication() {
  const task = actionTask.value
  const challenge = authentication.value?.authentication
  if (!task || !challenge) return
  const credential = secret.value
  secret.value = ''
  perform(() => Transfers.RetryAuthentication(task.id, challenge.profileId, credential))
}
function confirmHostKey(accepted: boolean) {
  const task = actionTask.value
  const challenge = authentication.value?.hostKey
  if (!task || !challenge) return
  perform(() => Transfers.ConfirmAuthenticationHostKey(task.id, challenge.id, accepted))
}
async function perform(action: () => Promise<unknown>) {
  actionBusy.value = true
  actionError.value = ''
  try {
    await action()
    closeAction()
    emit('refresh')
  } catch (error) {
    actionError.value = String(error)
  } finally {
    actionBusy.value = false
  }
}
const deferred = ref(new Map<string, number>())
const conflicts = computed(() => props.transfers.map(view => view.task).filter(task => task.status === TransferStatus.WaitingConflict))
watch(conflicts, tasks => {
  for (const [id, revision] of deferred.value) {
    if (!tasks.some(task => task.id === id && task.revision === revision)) deferred.value.delete(id)
  }
})
// Keep the current choice visible as other workers report new conflicts.
const conflict = computed<TransferTask | undefined>(previous => {
  if (props.blocked) return
  if (actionTask.value) return actionTask.value.status === TransferStatus.WaitingConflict ? actionTask.value : undefined
  const pending = conflicts.value.filter(task => deferred.value.get(task.id) !== task.revision)
  return pending.find(task => task.id === previous?.id) ?? pending[0]
})
const batch = computed(() => {
  const id = conflict.value?.batchId
  return id ? props.transfers.filter(view => view.task.batchId === id).map(view => view.task) : []
})
const discoveredTotal = computed(() => props.transfers.find(view => view.task.id === conflict.value?.id)?.discoveredTotal ?? 0)
function deferConflict(task: TransferTask) {
  deferred.value.set(task.id, task.revision)
  closeAction()
}
function conflictResolved() {
  closeAction()
  emit('refresh')
}

const openDirectories = ref(new Set<string>())
const statusLabels: Record<string,string> = {
  queued: '排队中', scanning: '扫描中', running: '传输中', finalizing: '提交中', 'waiting-network': '等待网络',
  reconnecting: '正在重连', 'waiting-conflict': '等待冲突处理', 'waiting-auth': '等待认证', 'waiting-recovery': '等待恢复确认',
  failed: '失败', completed: '已完成', canceled: '已取消', skipped: '已跳过',
}
const active = computed(() => props.transfers.filter(({ task }) => !(task.kind === 'directory' && task.scanComplete) && [TransferStatus.Running, TransferStatus.Scanning, TransferStatus.Finalizing, TransferStatus.Reconnecting].includes(task.status)).length)
const waiting = computed(() => props.transfers.filter(({ task }) => !task.parentId && ![TransferStatus.Completed, TransferStatus.Canceled, TransferStatus.Skipped, TransferStatus.Failed].includes(task.status)).length)
const skippedDialog = ref<HTMLDialogElement>()
const skippedBatches = computed(() => {
  const pending = new Set<string>()
  const skipped = new Map<string, TransferTask[]>()
  for (const { task } of props.transfers) {
    if (task.direction !== 'upload') continue
    if (!terminal(task) && task.status !== TransferStatus.Failed) pending.add(task.batchId)
    if (task.status !== TransferStatus.Skipped || !task.error) continue
    const entries = skipped.get(task.batchId) ?? []
    entries.push(task)
    skipped.set(task.batchId, entries)
  }
  for (const id of pending) skipped.delete(id)
  return [...skipped.values()].reverse()
})
const skippedCount = computed(() => skippedBatches.value.reduce((total, entries) => total + entries.length, 0))
const rows = computed(() => {
  const children = new Map<string, TransferView[]>()
  for (const view of props.transfers) {
    const parent = view.task.parentId
    children.set(parent, [...(children.get(parent) ?? []), view])
  }
  const rows: { view: TransferView; level: number; children: boolean }[] = []
  function append(view: TransferView, level: number) {
    const items = children.get(view.task.id) ?? []
    rows.push({ view, level, children: items.length > 0 })
    if (openDirectories.value.has(view.task.id)) for (const child of items) append(child, level + 1)
  }
  for (const root of children.get('') ?? []) append(root, 0)
  return rows
})

function toggleDirectory(id: string) {
  if (openDirectories.value.has(id)) openDirectories.value.delete(id)
  else openDirectories.value.add(id)
}

function preparing(task: TransferTask) {
  return task.status === TransferStatus.Running && task.kind === 'file' && task.bytes === 0
}

function statusLabel(task: TransferTask) {
  if (preparing(task)) return '准备中'
  if (task.status === TransferStatus.Running && task.kind === 'file' && task.total > 0 && task.bytes === task.total) return '提交中'
  if (task.status === TransferStatus.Scanning && task.scanComplete) return '子任务处理中'
  return statusLabels[task.status] ?? task.status
}

function transferRate(view: TransferView) {
  const { task, rate } = view
  if (preparing(task)) return '—'
  const transferring = task.status === TransferStatus.Running || (task.status === TransferStatus.Scanning && task.scanComplete)
  return transferring || rate > 0 ? `${formatSize(Math.round(rate))}/s` : '—'
}

function eta(seconds: number | null) {
  if (seconds === null || !Number.isFinite(seconds)) return '—'
  const value = Math.ceil(seconds)
  if (value < 60) return `${value} 秒`
  if (value < 3600) return `${Math.floor(value / 60)} 分 ${value % 60} 秒`
  return `${Math.floor(value / 3600)} 小时 ${Math.floor((value % 3600) / 60)} 分`
}
</script>

<template>
  <section class="transfer-queue" :class="{ expanded }" aria-label="传输队列">
    <div class="queue-heading">
      <button class="queue-toggle" :aria-expanded="expanded" @click="emit('toggle')">
        <span class="queue-title">
          <span class="queue-disclosure" aria-hidden="true">{{ expanded ? '▾' : '▸' }}</span>
          <strong>传输队列</strong>
          <span v-if="active" class="queue-count">{{ active }} 项活动中</span>
          <span v-else-if="waiting" class="queue-count">{{ waiting }} 项待处理</span>
          <span v-else class="queue-count">{{ transfers.filter(view => !view.task.parentId).length }} 项任务</span>
        </span>
        <span class="queue-chevron">{{ expanded ? '收起' : '展开' }}</span>
      </button>
      <button v-if="skippedCount" class="button compact queue-skipped" @click="skippedDialog?.showModal()">
        <span role="status">{{ skippedBatches.length }} 批上传结束，已跳过 {{ skippedCount }} 项</span> · 查看详情
      </button>
    </div>
    <p v-if="error" class="pane-error" role="alert">{{ error }}</p>
    <div v-if="expanded" class="queue-content">
      <div v-if="!transfers.length" class="queue-empty">选择文件或目录，即可开始上传或下载。</div>
      <table v-else class="queue-table">
        <thead><tr><th>名称</th><th>服务器</th><th>方向</th><th>状态</th><th>进度</th><th>已传输 / 总大小</th><th>速度</th><th>剩余时间</th><th>操作</th></tr></thead>
        <tbody>
          <tr v-for="row in rows" :key="row.view.task.id" :class="{ 'failed-row': row.view.task.status === TransferStatus.Failed }">
            <td :class="{ 'queue-folder-cell': row.children }" @click="row.children && toggleDirectory(row.view.task.id)">
              <div class="queue-name" :style="{ paddingLeft: row.level * 15 + 'px' }">
                <button v-if="row.children" class="queue-tree-toggle" :aria-label="`${openDirectories.has(row.view.task.id) ? '收起' : '展开'} ${row.view.task.name}`" :aria-expanded="openDirectories.has(row.view.task.id)" @click.stop="toggleDirectory(row.view.task.id)">{{ openDirectories.has(row.view.task.id) ? '▾' : '▸' }}</button>
                <span v-else class="queue-tree-toggle placeholder"></span>
                <span class="queue-name-text" :title="`${row.view.task.source} → ${row.view.task.target}`">{{ row.view.task.name }}</span>
              </div>
            </td>
            <td :title="row.view.task.route?.at(-1)?.profile.name">{{ row.view.task.route?.at(-1)?.profile.name ?? '—' }}</td>
            <td>{{ row.view.task.direction === 'upload' ? '上传 ↑' : '下载 ↓' }}</td>
            <td><span :class="['queue-status', row.view.task.status]">{{ statusLabel(row.view.task) }}</span><span v-if="row.view.task.error" class="queue-error-detail" :title="row.view.task.error">{{ row.view.task.error }}</span></td>
            <td>
              <div class="queue-progress">
                <template v-if="preparing(row.view.task)">—</template>
                <template v-else-if="row.view.percent !== null">
                  <progress :value="row.view.percent" max="100"></progress>
                  <span>{{ Math.floor(row.view.percent) }}%</span>
                </template>
                <template v-else-if="row.view.scanning"><progress></progress><span>扫描中</span></template>
                <span v-else>—</span>
              </div>
            </td>
            <td v-if="row.view.scanning && row.view.discoveredTotal > 0">
              已传输 {{ formatSize(row.view.task.bytes) }}
              <span class="queue-discovered">已发现 {{ formatSize(row.view.discoveredTotal) }}</span>
            </td>
            <td v-else>{{ formatSize(row.view.task.bytes) }} / {{ row.view.task.total < 0 ? '计算中' : formatSize(row.view.task.total) }}</td>
            <td>{{ transferRate(row.view) }}</td>
            <td>{{ eta(row.view.etaSeconds) }}</td>
            <td>
              <button v-if="row.view.task.status === TransferStatus.Skipped && row.view.task.error" class="button compact" @click="showAction(row.view.task)">重试…</button>
              <button v-else-if="row.view.task.status !== TransferStatus.Completed && row.view.task.status !== TransferStatus.Skipped" class="button compact" :aria-label="`处理 ${row.view.task.name}`" @click="showAction(row.view.task)">{{ row.view.task.status === TransferStatus.WaitingAuth ? '认证…' : row.view.task.status === TransferStatus.WaitingConflict || row.view.task.status === TransferStatus.WaitingRecovery || row.view.task.status === TransferStatus.Failed ? '处理…' : row.view.task.status === TransferStatus.Canceled ? '重试…' : '详情…' }}</button>
            </td>
          </tr>
        </tbody>
      </table>
    </div>
    <Teleport to="body">
      <dialog ref="skippedDialog" class="connection-prompt transfer-action-dialog conflict-dialog" aria-labelledby="skipped-title">
        <div class="panel-title">
          <h2 id="skipped-title">上传失败，已跳过 {{ skippedCount }} 项</h2>
          <button class="tool-button" aria-label="关闭" @click="skippedDialog?.close()">×</button>
        </div>
        <div class="skipped-list">
          <section v-for="entries in skippedBatches" :key="entries[0].batchId">
            <h3>{{ entries[0].route?.at(-1)?.profile.name }} · {{ new Date(entries[0].createdAt).toLocaleString() }} · {{ entries.length }} 项</h3>
            <dl class="detail-list">
              <div v-for="task in entries" :key="task.id">
                <dt>{{ task.name }}</dt>
                <dd>{{ task.target }}<span>{{ task.error }}</span></dd>
              </div>
            </dl>
          </section>
        </div>
        <div class="form-actions"><button class="button" @click="skippedDialog?.close()">关闭</button></div>
      </dialog>
      <TransferConflictDialog v-if="conflict" :key="conflict.id + ':' + conflict.revision" :task="conflict" :batch="batch" :discovered-total="discoveredTotal"
        @defer="deferConflict" @resolved="conflictResolved" />
      <div v-else-if="actionTask && actionTask.status !== TransferStatus.WaitingConflict" class="modal-backdrop">
        <section class="connection-prompt transfer-action-dialog" role="dialog" aria-modal="true" aria-label="传输任务处理">
          <div class="panel-title"><div><h2>{{ actionTask.name }}</h2><p>{{ statusLabel(actionTask) }}</p></div></div>
          <dl class="detail-list"><div><dt>源路径</dt><dd>{{ actionTask.source }}</dd></div><div><dt>目标路径</dt><dd>{{ actionTask.target }}</dd></div></dl>
          <p v-if="actionTask.error" class="notice" role="status">{{ actionTask.error }}</p>
          <p v-if="actionError" class="notice error" role="alert">{{ actionError }}</p>
          <div v-if="actionTask.status === TransferStatus.WaitingAuth">
            <template v-if="authentication?.hostKey">
              <p>请确认 {{ authentication.hostKey.host }}:{{ authentication.hostKey.port }} 的 SSH 指纹。</p>
              <dl class="fingerprints">
                <template v-if="authentication.hostKey.previousFingerprint"><dt>原指纹</dt><dd>{{ authentication.hostKey.previousFingerprint }}</dd></template>
                <dt>当前指纹</dt><dd>{{ authentication.hostKey.fingerprint }}</dd>
              </dl>
              <div class="conflict-options">
                <button class="button primary" :disabled="actionBusy" @click="confirmHostKey(true)">更新信任</button>
                <button class="button danger" :disabled="actionBusy" @click="confirmHostKey(false)">拒绝并取消</button>
              </div>
            </template>
            <form v-else-if="authentication?.authentication" class="auth-form" @submit.prevent="submitAuthentication">
              <p>{{ authentication.authentication.name }} · {{ authentication.authentication.reason }}</p>
              <label v-if="authentication.authentication.method !== AuthMethod.AuthAgent">{{ authentication.authentication.method === AuthMethod.AuthPrivateKey ? '私钥口令' : '密码' }}
                <input v-model="secret" type="password" autocomplete="off" />
              </label>
              <button class="button primary" :disabled="actionBusy">继续认证</button>
            </form>
            <div class="conflict-options">
              <button class="button" :disabled="actionBusy" @click="perform(() => Transfers.RetryAuthentication(actionTask!.id, '', ''))">重新获取认证提示</button>
              <button class="button danger" :disabled="actionBusy" @click="perform(() => Transfers.Cancel(actionTask!.id))">取消任务</button>
            </div>
          </div>
          <div v-else class="conflict-options">
            <button v-if="['failed', 'canceled', 'waiting-recovery', 'skipped'].includes(actionTask.status)" class="button primary" :disabled="actionBusy" @click="perform(() => Transfers.Retry(actionTask!.id))">重试</button>
            <button v-if="actionTask.status === TransferStatus.WaitingRecovery && actionTask.kind !== 'directory'" class="button" :disabled="actionBusy" @click="perform(() => Transfers.Restart(actionTask!.id))">重新开始传输</button>
            <button v-if="!terminal(actionTask)" class="button danger" :disabled="actionBusy" @click="perform(() => Transfers.Cancel(actionTask!.id))">取消任务</button>
          </div>
          <div class="form-actions"><button class="button" :disabled="actionBusy" @click="closeAction">关闭</button></div>
        </section>
      </div>
    </Teleport>
  </section>
</template>
