<script setup lang="ts">
import { computed, reactive, ref, watch } from 'vue'
import { ChoosePrivateKey } from '../../bindings/github.com/yebi511/PortPilot/serverservice'
import type { SaveRequest } from '../../bindings/github.com/yebi511/PortPilot/internal/profiles/models'
import { AuthMethod, type ServerProfile } from '../../bindings/github.com/yebi511/PortPilot/internal/storage/models'

const props = defineProps<{ profile: ServerProfile | null; servers: ServerProfile[]; busy: boolean }>()
const emit = defineEmits<{ save: [request: SaveRequest]; cancel: [] }>()

function blankProfile(): ServerProfile {
  return {
    id: '', name: '', host: '', port: 22, username: '', authMethod: AuthMethod.AuthPassword,
    privateKeyPath: '', credentialId: '', initialRemoteDirectory: '', connectionLimit: 0, jumpHostIds: [],
  }
}

const draft = reactive(blankProfile())
const remember = ref(false)
const secret = ref('')
const keyError = ref('')
const selectedJump = ref('')
const jumps = computed(() => draft.jumpHostIds ?? [])
const availableJumps = computed(() => props.servers.filter(server => server.id !== draft.id && !jumps.value.includes(server.id)))

watch(() => props.profile, (profile) => {
  Object.assign(draft, profile ? { ...profile, jumpHostIds: [...(profile.jumpHostIds ?? [])] } : blankProfile())
  remember.value = Boolean(profile?.credentialId)
  secret.value = ''
  keyError.value = ''
  selectedJump.value = ''
}, { immediate: true })

async function chooseKey() {
  keyError.value = ''
  try {
    const path = await ChoosePrivateKey()
    if (path) draft.privateKeyPath = path
  } catch (error) {
    keyError.value = String(error)
  }
}

function addJump() {
  if (!selectedJump.value) return
  draft.jumpHostIds = [...jumps.value, selectedJump.value]
  selectedJump.value = ''
}

function moveJump(index: number, offset: number) {
  const order = [...jumps.value]
  const target = index + offset
  if (target < 0 || target >= order.length) return
  ;[order[index], order[target]] = [order[target], order[index]]
  draft.jumpHostIds = order
}

function submit() {
  emit('save', {
    profile: { ...draft, jumpHostIds: [...jumps.value] },
    rememberCredential: remember.value && draft.authMethod !== AuthMethod.AuthAgent,
    credential: secret.value === '' ? null : secret.value,
  })
  secret.value = ''
}
</script>

<template>
  <section class="server-form">
    <div class="panel-title">
      <div>
        <h2>{{ profile ? '编辑服务器' : '新建服务器' }}</h2>
        <p>配置 SFTP 连接及认证方式。</p>
      </div>
    </div>
    <form class="form" @submit.prevent="submit">
      <div class="form-section">
        <h3>连接信息</h3>
        <label>名称<input v-model="draft.name" required placeholder="例如：生产服务器" /></label>
        <div class="form-grid host-grid">
          <label>主机地址<input v-model="draft.host" required placeholder="192.168.1.100" spellcheck="false" /></label>
          <label>端口<input v-model.number="draft.port" type="number" min="1" max="65535" required /></label>
        </div>
        <label>用户名<input v-model="draft.username" required spellcheck="false" /></label>
        <label>初始远程目录<input v-model="draft.initialRemoteDirectory" placeholder="服务器默认目录" spellcheck="false" /></label>
      </div>
      <div class="form-section">
        <h3>认证</h3>
        <label>认证方式
          <select v-model="draft.authMethod" @change="remember = false; secret = ''">
            <option :value="AuthMethod.AuthPassword">密码</option>
            <option :value="AuthMethod.AuthPrivateKey">SSH 私钥</option>
            <option :value="AuthMethod.AuthAgent">SSH Agent</option>
          </select>
        </label>
        <div v-if="draft.authMethod === AuthMethod.AuthPrivateKey" class="field">
          <label for="private-key">私钥文件</label>
          <div class="field-row">
            <input id="private-key" :value="draft.privateKeyPath" placeholder="选择私钥文件" readonly required />
            <button type="button" class="button" @click="chooseKey">选择…</button>
          </div>
          <p v-if="keyError" class="inline-error" role="alert">{{ keyError }}</p>
        </div>
        <template v-if="draft.authMethod !== AuthMethod.AuthAgent">
          <label class="checkbox-row"><input v-model="remember" type="checkbox" />在 macOS 钥匙串记住{{ draft.authMethod === AuthMethod.AuthPassword ? '密码' : '私钥口令' }}</label>
          <label v-if="remember">{{ draft.authMethod === AuthMethod.AuthPassword ? '密码' : '私钥口令' }}
            <input v-model="secret" type="password" autocomplete="new-password" :placeholder="profile?.credentialId && profile.authMethod === draft.authMethod ? '已保存，留空保留' : '输入凭据'" />
          </label>
        </template>
        <p v-else class="field-hint">连接时使用本机 SSH Agent 中的密钥。</p>
      </div>
      <div class="form-section">
        <h3>跳板机</h3>
        <p v-if="jumps.length === 0" class="field-hint">直连服务器。可以从已保存的服务器中添加跳板机。</p>
        <ol v-else class="jump-list">
          <li v-for="(id, index) in jumps" :key="id">
            <span class="jump-number">{{ index + 1 }}</span>
            <span class="jump-name">{{ servers.find(server => server.id === id)?.name ?? id }}</span>
            <button type="button" class="button icon-button" title="上移" aria-label="上移跳板机" :disabled="index === 0" @click="moveJump(index, -1)">↑</button>
            <button type="button" class="button icon-button" title="下移" aria-label="下移跳板机" :disabled="index === jumps.length - 1" @click="moveJump(index, 1)">↓</button>
            <button type="button" class="button icon-button" title="移除" aria-label="移除跳板机" @click="draft.jumpHostIds = jumps.filter(jump => jump !== id)">−</button>
          </li>
        </ol>
        <select v-model="selectedJump" aria-label="选择跳板机" :disabled="availableJumps.length === 0" @change="addJump">
          <option value="">选择并添加已保存的服务器</option>
          <option v-for="server in availableJumps" :key="server.id" :value="server.id">{{ server.name }}</option>
        </select>
      </div>
      <div class="form-section">
        <h3>高级</h3>
        <label>服务器连接上限<input v-model.number="draft.connectionLimit" type="number" min="0" /></label>
        <p class="field-hint">0 表示使用应用的默认连接策略。</p>
      </div>
      <div class="form-actions">
        <button type="button" class="button" :disabled="busy" @click="emit('cancel')">取消</button>
        <button type="submit" class="button primary" :disabled="busy">{{ busy ? '保存中…' : '保存服务器' }}</button>
      </div>
    </form>
  </section>
</template>
