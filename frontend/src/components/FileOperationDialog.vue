<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import type { Entry } from '../../bindings/github.com/yebi511/PortPilot/internal/filesystem/models'
import type { FileAction } from '../browser'

const props = defineProps<{ action: FileAction; entries: Entry[]; directory: string; busy: boolean; error: string; permissions?: number }>()
const emit = defineEmits<{ submit: [value: string]; cancel: [] }>()
const labels = { 'new-file': '新建空文件', 'new-directory': '新建文件夹', rename: '重命名', delete: '确认删除', permissions: '修改权限' }
const field = ref<HTMLInputElement>()
const value = ref(props.action === 'rename' ? props.entries[0]?.name ?? '' : props.action === 'permissions' ? (props.permissions ?? 0).toString(8).padStart(4, '0') : '')
const valid = computed(() => props.action === 'delete' || (props.action === 'permissions' ? props.permissions !== undefined && /^[0-7]{3,4}$/.test(value.value) : value.value.length > 0))
watch(() => props.permissions, mode => {
  if (mode !== undefined && props.action === 'permissions') value.value = mode.toString(8).padStart(4, '0')
})
onMounted(() => {
  field.value?.focus()
  field.value?.select()
})
</script>

<template>
  <div class="modal-backdrop">
    <section class="connection-prompt" role="dialog" aria-modal="true" :aria-label="labels[action]">
      <div class="panel-title"><div><h2>{{ labels[action] }}</h2><p>{{ directory }}</p></div></div>
      <p v-if="error" class="notice error" role="alert">{{ error }}</p>
      <form @submit.prevent="valid && emit('submit', value)">
        <template v-if="action === 'delete'">
          <p>确定删除 {{ entries.length }} 个项目？目录中的内容也将被删除。</p>
          <ul class="delete-preview">
            <li v-for="entry in entries.slice(0, 8)" :key="entry.path">{{ entry.name }}</li>
            <li v-if="entries.length > 8">还有 {{ entries.length - 8 }} 个项目</li>
          </ul>
        </template>
        <template v-else-if="action === 'permissions'">
          <p>{{ entries[0]?.name }}</p>
          <label class="operation-field">权限（八进制）
            <input ref="field" v-model="value" required placeholder="0644" pattern="[0-7]{3,4}" />
          </label>
          <p class="field-hint">例如 0644 允许所有者读写，其他用户只读。</p>
        </template>
        <label v-else class="operation-field">名称<input ref="field" v-model="value" required spellcheck="false" /></label>
        <div class="form-actions">
          <button type="button" class="button" :disabled="busy" @click="emit('cancel')">取消</button>
          <button type="submit" class="button" :class="action === 'delete' ? 'danger' : 'primary'" :disabled="busy || !valid">{{ busy ? '处理中…' : action === 'delete' ? '确认删除' : '确定' }}</button>
        </div>
      </form>
    </section>
  </div>
</template>
