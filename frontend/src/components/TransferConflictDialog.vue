<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { ConflictDecision, TransferStatus, type TransferTask } from '../../bindings/github.com/yebi511/PortPilot/internal/storage/models'
import { ResolveBatchMerge, ResolveConflicts } from '../../bindings/github.com/yebi511/PortPilot/transferservice'
import { formatSize } from '../browser'

const props = defineProps<{ task: TransferTask; batch: TransferTask[]; discoveredTotal: number }>()
const emit = defineEmits<{ defer: [task: TransferTask]; resolved: [] }>()
const dialog = ref<HTMLDialogElement>()
const applyAll = ref(false)
const fileDecision = ref(ConflictDecision.Overwrite)
const busy = ref(false)
const error = ref('')
onMounted(() => dialog.value?.showModal())
onBeforeUnmount(() => dialog.value?.close())

const targetKind = computed(() => {
  switch (props.task.targetIdentity?.kind) {
    case 'file': return '文件'
    case 'directory': return '文件夹'
    case 'symlink': return '符号链接'
    default: return '项目'
  }
})
const waiting = computed(() => props.batch.filter(task => task.status === TransferStatus.WaitingConflict).length)
const canApplyAll = computed(() => props.batch.some(task =>
  task.id !== props.task.id || task.kind === 'directory'
))
const canMerge = computed(() => props.task.kind === 'directory' && props.task.targetIdentity?.kind === 'directory')
const decisions = computed(() => {
  const { task } = props
  const options: { value: ConflictDecision; label: string }[] = []
  if (task.kind === 'file' && task.targetIdentity?.kind === 'file' && !task.overwriteUnsupported) {
    options.push({ value: ConflictDecision.Overwrite, label: '覆盖' })
    if (task.canResume) options.push({ value: ConflictDecision.Resume, label: '安全续传' })
  }
  if (canMerge.value) {
    options.push({ value: ConflictDecision.Merge, label: '合并文件夹' })
  }
  options.push({ value: ConflictDecision.KeepBoth, label: '保留两者' }, { value: ConflictDecision.Skip, label: '跳过' }, { value: ConflictDecision.Cancel, label: '取消任务' })
  return options
})

function defer() {
  if (!busy.value) emit('defer', props.task)
}

async function resolve(decision: ConflictDecision) {
  if (busy.value) return
  busy.value = true
  error.value = ''
  try {
    if (applyAll.value && decision === ConflictDecision.Merge) {
      await ResolveBatchMerge(props.task.id, props.task.revision, fileDecision.value)
    } else {
      await ResolveConflicts(props.task.id, props.task.revision, decision, applyAll.value)
    }
    emit('resolved')
  } catch (err) {
    error.value = String(err)
    busy.value = false
  }
}
</script>

<template>
  <dialog ref="dialog" class="connection-prompt transfer-action-dialog conflict-dialog" aria-labelledby="conflict-title" @cancel.prevent="defer">
    <div class="panel-title">
      <div>
        <h2 id="conflict-title">{{ task.direction === 'upload' ? '上传' : '下载' }}冲突</h2>
        <p>{{ task.route?.at(-1)?.profile.name }} · {{ task.name }}</p>
      </div>
      <button class="tool-button" aria-label="稍后处理" :disabled="busy" @click="defer">×</button>
    </div>
    <p v-if="task.overwriteUnsupported">{{ task.error }}</p>
    <p v-else-if="task.targetChanged">目标已发生变化，请重新选择处理方式。</p>
    <p v-else>目标位置已有同名{{ targetKind }}。</p>
    <dl class="detail-list">
      <div>
        <dt>来源</dt>
        <dd>
          {{ task.source }}
          <span v-if="task.kind === 'file'">{{ formatSize(task.total) }}</span>
          <span v-else-if="task.total >= 0">文件夹 · {{ formatSize(task.total) }}</span>
          <span v-else-if="discoveredTotal > 0">文件夹 · 已发现 {{ formatSize(discoveredTotal) }}，扫描中</span>
          <span v-else>文件夹 · 正在计算大小</span>
        </dd>
      </div>
      <div><dt>目标</dt><dd>{{ task.target }}<span v-if="task.targetIdentity?.kind === 'file'">{{ formatSize(task.targetIdentity.size) }}</span></dd></div>
    </dl>
    <p v-if="error" class="notice error" role="alert">{{ error }}</p>
    <label v-if="canApplyAll" class="checkbox-row conflict-batch">
      <input v-model="applyAll" type="checkbox" :disabled="busy" />
      对本次传输中所有适用的冲突使用此规则
      <span v-if="waiting > 1">（当前 {{ waiting }} 项）</span>
    </label>
    <label v-if="applyAll && canMerge" class="conflict-file-rule">
      合并时遇到同名文件
      <select v-model="fileDecision" :disabled="busy">
        <option :value="ConflictDecision.Overwrite">覆盖</option>
        <option :value="ConflictDecision.KeepBoth">保留两者</option>
        <option :value="ConflictDecision.Skip">跳过</option>
      </select>
    </label>
    <div class="conflict-options">
      <button v-for="option in decisions" :key="option.value" class="button" :disabled="busy"
        :class="{ danger: option.value === ConflictDecision.Overwrite || option.value === ConflictDecision.Cancel }"
        @click="resolve(option.value)">{{ option.label }}</button>
      <button class="button" :disabled="busy" @click="defer">稍后处理</button>
    </div>
  </dialog>
</template>
