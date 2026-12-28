<script setup lang="ts">
import { onMounted, ref } from 'vue'
import * as Transfers from '../../bindings/github.com/yebi511/PortPilot/transferservice'
import * as Servers from '../../bindings/github.com/yebi511/PortPilot/serverservice'
import type { ServerProfile } from '../../bindings/github.com/yebi511/PortPilot/internal/storage/models'

const emit = defineEmits<{ close: [] }>()
const limit = ref<number | ''>(8)
const profiles = ref<ServerProfile[]>([])
const drafts = ref<Record<string, number | ''>>({})
const loading = ref(true)
const saving = ref('')
const error = ref('')
const message = ref('')

onMounted(async () => {
  try {
    const [concurrency, servers] = await Promise.all([Transfers.Concurrency(), Servers.ListServers()])
    limit.value = concurrency
    profiles.value = servers ?? []
    drafts.value = Object.fromEntries(profiles.value.map(profile => [profile.id, profile.connectionLimit]))
  } catch (err) { error.value = String(err) }
  finally { loading.value = false }
})

async function save(id: string, action: () => Promise<unknown>) {
  saving.value = id
  error.value = ''
  message.value = ''
  try { await action(); message.value = '设置已保存' }
  catch (err) { error.value = String(err) }
  finally { saving.value = '' }
}
function saveGlobal() {
  const value = Number(limit.value)
  if (!Number.isInteger(value) || value < 1 || value > 64) { error.value = '并行传输数量必须在 1 至 64 之间'; return }
  save('global', () => Transfers.SetConcurrency(value))
}
function saveServer(profile: ServerProfile) {
  const value = drafts.value[profile.id]
  if (typeof value !== 'number' || !Number.isInteger(value) || value < 0 || value > 64) { error.value = '连接数量必须在 0 至 64 之间'; return }
  save(profile.id, async () => {
    const saved = await Servers.SetConnectionLimit(profile.id, value)
    profiles.value = profiles.value.map(item => item.id === saved.id ? saved : item)
  })
}
</script>

<template>
  <div class="modal-backdrop">
    <section class="connection-prompt settings-dialog" role="dialog" aria-modal="true" aria-label="传输设置">
      <div class="panel-title"><div><h2>传输设置</h2><p>调整并行文件传输和 SSH 连接数量。</p></div></div>
      <p v-if="loading" role="status">加载中…</p>
      <template v-else>
        <form class="form-section" @submit.prevent="saveGlobal">
          <h3>全局队列</h3>
          <label>同时传输文件数
            <div class="field-row"><input v-model.number="limit" type="number" min="1" max="64" required /><button class="button" :disabled="Boolean(saving)">保存</button></div>
          </label>
          <p class="field-hint">调整后，已进行的传输会继续完成，后续任务按新限制调度。</p>
        </form>
        <div class="form-section">
          <h3>单服务器 SSH 连接上限</h3>
          <p class="field-hint">0 使用默认上限 3。多个 SFTP 会话可以共享一条 SSH 连接。</p>
          <p v-if="!profiles.length" class="field-hint">尚无已保存服务器。</p>
          <form v-for="profile in profiles" :key="profile.id" class="settings-server" @submit.prevent="saveServer(profile)">
            <label><span>{{ profile.name }}</span><small>{{ profile.host }}:{{ profile.port }}</small>
              <div class="field-row"><input v-model.number="drafts[profile.id]" type="number" min="0" max="64" required :aria-label="`${profile.name} 连接上限`" /><button class="button" :disabled="Boolean(saving)">保存</button></div>
            </label>
          </form>
        </div>
      </template>
      <p v-if="error" class="notice error" role="alert">{{ error }}</p>
      <p v-if="message" class="notice" role="status">{{ message }}</p>
      <div class="form-actions"><button class="button primary" :disabled="Boolean(saving)" @click="emit('close')">完成</button></div>
    </section>
  </div>
</template>
