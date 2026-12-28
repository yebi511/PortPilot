<script setup lang="ts">
import { computed, ref } from 'vue'
import { ChoosePrivateKey } from '../../bindings/github.com/yebi511/PortPilot/serverservice'
import type { ImportPreview, ImportSelection, ImportJump } from '../../bindings/github.com/yebi511/PortPilot/internal/profiles/models'
import { AuthMethod, type ServerProfile } from '../../bindings/github.com/yebi511/PortPilot/internal/storage/models'

const props = defineProps<{ preview: ImportPreview; servers: ServerProfile[]; busy: boolean }>()
const emit = defineEmits<{ apply: [selections: ImportSelection[]]; cancel: [] }>()

const candidates = props.preview.candidates ?? []
const selections = ref<ImportSelection[]>(candidates.map(candidate => ({
  key: candidate.key,
  action: candidate.conflicts?.length ? 'skip' : 'import',
  existingId: candidate.conflicts?.length === 1 ? candidate.conflicts[0].id : '',
  profile: { ...candidate.profile },
  jumps: (candidate.jumps ?? []).map(jump => ({ ...jump })),
})))
const activeCount = computed(() => selections.value.filter(selection => selection.action !== 'skip').length)
const pickerError = ref('')

async function chooseKey(profile: ServerProfile) {
  try {
    const path = await ChoosePrivateKey()
    if (path) profile.privateKeyPath = path
  } catch (error) {
    pickerError.value = String(error)
  }
}

function jumpValue(jump: ImportJump) {
  if (jump.existingId) return `saved:${jump.existingId}`
  if (jump.candidateKey) return `import:${jump.candidateKey}`
  return ''
}

function selectJump(jump: ImportJump, event: Event) {
  const value = (event.target as HTMLSelectElement).value
  jump.existingId = value.startsWith('saved:') ? value.slice(6) : ''
  jump.candidateKey = value.startsWith('import:') ? value.slice(7) : ''
}
</script>

<template>
  <section class="import-preview">
    <div class="panel-title">
      <div><h2>导入 SSH 配置</h2><p>核对服务器、跳板机和已有连接的合并方式。</p></div>
    </div>
    <div v-if="preview.warnings?.length" class="notice warning" role="status">
      <p v-for="warning in preview.warnings" :key="warning">{{ warning }}</p>
    </div>
    <div v-if="pickerError" class="notice error" role="alert">{{ pickerError }}</div>
    <p v-if="candidates.length === 0" class="field-hint">配置中没有可导入的具名主机。</p>
    <article v-for="(candidate, index) in candidates" :key="candidate.key" class="import-card">
      <div class="import-card-header">
        <div class="server-label"><strong>{{ selections[index].profile.name }}</strong><span>{{ selections[index].profile.username }}@{{ selections[index].profile.host }}:{{ selections[index].profile.port }}</span></div>
        <select v-model="selections[index].action" :aria-label="`${candidate.profile.name} 导入操作`">
          <option v-if="!candidate.conflicts?.length" value="import">导入</option>
          <option v-if="candidate.conflicts?.length" value="update">更新已有服务器</option>
          <option value="separate">另存</option>
          <option value="skip">跳过</option>
        </select>
      </div>
      <label v-if="selections[index].action === 'update' || selections[index].action === 'skip' && candidate.conflicts?.length" class="existing-choice">
        对应已有服务器
        <select v-model="selections[index].existingId">
          <option value="">不关联已有服务器</option>
          <option v-for="server in servers" :key="server.id" :value="server.id">{{ server.name }} — {{ server.host }}</option>
        </select>
      </label>
      <ul v-if="candidate.warnings?.length" class="import-warnings"><li v-for="warning in candidate.warnings" :key="warning">{{ warning }}</li></ul>
      <details v-if="selections[index].action !== 'skip'" class="import-details">
        <summary>检查或修改连接设置</summary>
        <div class="form-grid">
          <label>名称<input v-model="selections[index].profile.name" /></label>
          <label>主机<input v-model="selections[index].profile.host" /></label>
          <label>用户名<input v-model="selections[index].profile.username" /></label>
          <label>端口<input v-model.number="selections[index].profile.port" type="number" min="1" max="65535" /></label>
        </div>
        <label>认证方式
          <select v-model="selections[index].profile.authMethod">
            <option :value="AuthMethod.AuthPassword">密码</option>
            <option :value="AuthMethod.AuthPrivateKey">SSH 私钥</option>
            <option :value="AuthMethod.AuthAgent">SSH Agent</option>
          </select>
        </label>
        <div v-if="selections[index].profile.authMethod === AuthMethod.AuthPrivateKey" class="field-row">
          <input v-model="selections[index].profile.privateKeyPath" aria-label="私钥路径" />
          <button type="button" class="button" @click="chooseKey(selections[index].profile)">选择私钥…</button>
        </div>
      </details>
      <div v-if="selections[index].action !== 'skip' && selections[index].jumps?.length" class="import-jumps">
        <strong>有序跳板机</strong>
        <label v-for="(jump, jumpIndex) in selections[index].jumps" :key="jumpIndex">
          {{ jumpIndex + 1 }}. {{ jump.alias }}
          <select :value="jumpValue(jump)" @change="selectJump(jump, $event)">
            <option value="">选择引用的服务器</option>
            <optgroup label="本次导入">
              <option v-for="other in candidates.filter(item => item.key !== candidate.key)" :key="other.key" :value="`import:${other.key}`">{{ other.profile.name }}</option>
            </optgroup>
            <optgroup v-if="servers.length" label="已保存服务器">
              <option v-for="server in servers" :key="server.id" :value="`saved:${server.id}`">{{ server.name }}</option>
            </optgroup>
          </select>
        </label>
      </div>
    </article>
    <div class="form-actions">
      <button class="button" :disabled="busy" @click="emit('cancel')">取消</button>
      <button class="button primary" :disabled="busy || activeCount === 0" @click="emit('apply', selections)">导入 {{ activeCount }} 项</button>
    </div>
  </section>
</template>
