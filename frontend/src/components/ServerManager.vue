<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import * as Servers from '../../bindings/github.com/yebi511/PortPilot/serverservice'
import type { ServerProfile } from '../../bindings/github.com/yebi511/PortPilot/internal/storage/models'
import type { ImportPreview, ImportSelection, SaveRequest } from '../../bindings/github.com/yebi511/PortPilot/internal/profiles/models'
import ServerProfileForm from './ServerProfileForm.vue'
import SSHImportPreview from './SSHImportPreview.vue'

const emit = defineEmits<{ connect: [route: ServerProfile[]] }>()
const servers = ref<ServerProfile[]>([])
const selectedId = ref('')
const selected = computed(() => servers.value.find(server => server.id === selectedId.value))
const view = ref<'details' | 'new' | 'edit' | 'import'>('details')
const preview = ref<ImportPreview | null>(null)
const busy = ref(false)
const error = ref('')
const notice = ref('')
const route = ref<ServerProfile[]>([])
const confirmingDelete = ref(false)

const authLabels = { password: '密码', 'private-key': 'SSH 私钥', agent: 'SSH Agent' }
async function reload(id = selectedId.value) {
  servers.value = await Servers.ListServers() ?? []
  selectedId.value = servers.value.some(server => server.id === id) ? id : servers.value[0]?.id ?? ''
}

async function perform(action: () => Promise<void>) {
  busy.value = true
  error.value = ''
  notice.value = ''
  try {
    await action()
  } catch (err) {
    error.value = String(err)
  } finally {
    busy.value = false
  }
}

function select(id: string) {
  selectedId.value = id
  confirmingDelete.value = false
  view.value = 'details'
  route.value = []
  error.value = ''
  notice.value = ''
}

function startNew() {
  view.value = 'new'
  error.value = ''
  notice.value = ''
}

async function save(request: SaveRequest) {
  await perform(async () => {
    const result = await Servers.SaveServer(request)
    await reload(result.profile.id)
    view.value = 'details'
    notice.value = result.warning || '服务器已保存。'
    route.value = []
  })
}

async function remove() {
  if (!selected.value) return
  confirmingDelete.value = false
  await perform(async () => {
    const result = await Servers.DeleteServer(selectedId.value)
    await reload()
    route.value = []
    notice.value = result.warning || '服务器已删除。'
  })
}

async function importConfig() {
  await perform(async () => {
    const result = await Servers.ChooseSSHConfig()
    if (!result.canceled) {
      preview.value = result.preview
      view.value = 'import'
    }
  })
}

async function applyImport(selections: ImportSelection[]) {
  await perform(async () => {
    const result = await Servers.ApplySSHConfig(selections)
    await reload(result.profiles?.[0]?.id)
    preview.value = null
    view.value = 'details'
    notice.value = result.warning || `已导入 ${result.profiles?.length ?? 0} 个服务器。`
    route.value = []
  })
}

async function connect() {
  if (!selected.value) return
  await perform(async () => {
    route.value = await Servers.PrepareConnection(selectedId.value) ?? []
    emit('connect', route.value)
    notice.value = '连接配置已就绪。'
  })
}

onMounted(() => perform(() => reload()))
</script>

<template>
  <div class="server-manager">
    <aside class="server-sidebar">
      <div class="sidebar-heading">
        <h2>服务器</h2>
        <button class="button icon-button" aria-label="新建服务器" title="新建服务器" :disabled="busy" @click="startNew">＋</button>
      </div>
      <div class="server-list" aria-label="已保存服务器">
        <button v-for="server in servers" :key="server.id" class="server-item"
          :class="{ active: server.id === selectedId && view !== 'new' }"
          :disabled="busy" @click="select(server.id)" @dblclick="connect">
          <span class="server-icon" aria-hidden="true"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.7"><rect x="3" y="4" width="18" height="7" rx="2"/><rect x="3" y="13" width="18" height="7" rx="2"/><path d="M7 7.5h.1M7 16.5h.1M11 7.5h6M11 16.5h6" stroke-linecap="round"/></svg></span>
          <span class="server-label"><strong>{{ server.name }}</strong><span>{{ server.host }}</span></span>
        </button>
        <p v-if="servers.length === 0" class="sidebar-empty">暂无服务器</p>
      </div>
      <div class="sidebar-footer">
        <button class="button" :disabled="busy" @click="importConfig">导入 SSH Config…</button>
      </div>
    </aside>
    <section class="manager-body">
      <p v-if="error" class="notice error" role="alert">{{ error }}</p>
      <p v-if="notice" class="notice" role="status">{{ notice }}</p>
      <ServerProfileForm v-if="view === 'new' || view === 'edit'" :profile="view === 'edit' ? selected ?? null : null"
        :servers="servers" :busy="busy" @save="save" @cancel="view = 'details'" />
      <SSHImportPreview v-else-if="view === 'import' && preview" :preview="preview" :servers="servers" :busy="busy"
        @apply="applyImport" @cancel="view = 'details'; preview = null" />
      <section v-else-if="selected" class="server-details">
        <div class="panel-title">
          <div><h2>{{ selected.name }}</h2><p>{{ selected.username }}@{{ selected.host }}:{{ selected.port }}</p></div>
          <button class="button primary" :disabled="busy" @click="connect">连接</button>
        </div>
        <dl class="detail-list">
          <div><dt>认证方式</dt><dd>{{ authLabels[selected.authMethod] || selected.authMethod }}</dd></div>
          <div v-if="selected.privateKeyPath"><dt>私钥文件</dt><dd>{{ selected.privateKeyPath }}</dd></div>
          <div><dt>初始目录</dt><dd>{{ selected.initialRemoteDirectory || '服务器默认目录' }}</dd></div>
          <div><dt>连接上限</dt><dd>{{ selected.connectionLimit || '默认' }}</dd></div>
          <div><dt>跳板机</dt><dd>{{ (selected.jumpHostIds ?? []).map(id => servers.find(server => server.id === id)?.name ?? id).join(' → ') || '直连' }}</dd></div>
          <div v-if="route.length"><dt>连接链路</dt><dd>{{ route.map(hop => hop.name).join(' → ') }}</dd></div>
        </dl>
        <div class="detail-actions">
          <button class="button" :disabled="busy" @click="view = 'edit'; error = ''; notice = ''">编辑</button>
          <button class="button danger" :disabled="busy" @click="confirmingDelete = true">删除…</button>
        </div>
        <section v-if="confirmingDelete" class="confirmation" role="alertdialog" aria-label="确认删除服务器">
          <p>删除服务器“{{ selected.name }}”？</p>
          <div class="detail-actions">
            <button class="button" @click="confirmingDelete = false">取消</button>
            <button class="button danger" :disabled="busy" @click="remove">确认删除</button>
          </div>
        </section>
      </section>
      <div v-else class="empty-state">
        <svg viewBox="0 0 64 64" fill="none" stroke="currentColor" stroke-width="1.5" aria-hidden="true"><rect x="10" y="14" width="44" height="16" rx="4"/><rect x="10" y="34" width="44" height="16" rx="4"/><path d="M18 22h1m-1 20h1m8-20h18m-18 20h18" stroke-linecap="round"/></svg>
        <h2>添加服务器</h2>
        <p>保存连接信息，以便快速访问 SFTP 服务器。</p>
        <button class="button primary" @click="startNew">新建服务器</button>
      </div>
    </section>
  </div>
</template>
