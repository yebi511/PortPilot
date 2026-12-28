<script setup lang="ts">
import { ref } from 'vue'
import type { AuthenticationChallenge, HostKeyChallenge } from '../../bindings/github.com/yebi511/PortPilot/internal/connections/models'
import { AuthMethod } from '../../bindings/github.com/yebi511/PortPilot/internal/storage/models'

defineProps<{ hostKey: HostKeyChallenge | null; authentication: AuthenticationChallenge | null; busy: boolean }>()
const emit = defineEmits<{ trust: [accepted: boolean]; authenticate: [secret: string]; cancel: [] }>()
const secret = ref('')
function submit() {
  emit('authenticate', secret.value)
  secret.value = ''
}
</script>

<template>
  <div class="modal-backdrop">
    <section class="connection-prompt" role="dialog" aria-modal="true" aria-label="连接认证">
      <template v-if="hostKey">
        <div class="panel-title"><div><h2>{{ hostKey.previousFingerprint ? '主机密钥已变化' : '信任此 SSH 主机？' }}</h2><p>{{ hostKey.host }}:{{ hostKey.port }} · {{ hostKey.algorithm }}</p></div></div>
        <p>请核对服务器提供的指纹，再决定是否建立连接。</p>
        <dl class="fingerprints">
          <template v-if="hostKey.previousFingerprint"><dt>原指纹</dt><dd>{{ hostKey.previousFingerprint }}</dd></template>
          <dt>当前指纹</dt><dd>{{ hostKey.fingerprint }}</dd>
        </dl>
        <div class="form-actions">
          <button class="button" :disabled="busy" @click="emit('trust', false)">拒绝</button>
          <button class="button primary" :disabled="busy" @click="emit('trust', true)">{{ hostKey.previousFingerprint ? '更新信任并连接' : '信任并连接' }}</button>
        </div>
      </template>
      <template v-else-if="authentication">
        <div class="panel-title"><div><h2>连接认证</h2><p>{{ authentication.name }}</p></div></div>
        <p>{{ authentication.reason }}</p>
        <form class="auth-form" @submit.prevent="submit">
          <label v-if="authentication.method !== AuthMethod.AuthAgent">{{ authentication.method === AuthMethod.AuthPrivateKey ? '私钥口令' : '密码' }}
            <input v-model="secret" type="password" autocomplete="off" />
          </label>
          <div class="form-actions">
            <button type="button" class="button" :disabled="busy" @click="emit('cancel')">取消</button>
            <button type="submit" class="button primary" :disabled="busy">继续连接</button>
          </div>
        </form>
      </template>
    </section>
  </div>
</template>
