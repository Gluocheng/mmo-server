<template>
  <n-space vertical size="large">
    <n-space align="center">
      <n-select :value="selected" :options="options" filterable style="width: min(310px, 55vw)"
        :disabled="busy" @update:value="choose" />
      <n-button v-if="isAdmin()" :disabled="busy" @click="choose(null)">新增角色</n-button>
    </n-space>
    <div class="fields">
      <label>角色编码<n-input v-model:value="draft.code" :disabled="!!original || !editable" placeholder="例如 support_1" /></label>
      <label>显示名称<n-input v-model:value="draft.name" :disabled="!!original?.isBuiltin || !editable" placeholder="例如 客服" /></label>
    </div>
    <n-alert type="info">
      {{ original?.code === 'admin' ? '内置管理员自动拥有全部权限，不可修改或删除。' :
        original?.isBuiltin ? '内置运营角色仅可调整权限。' : '自定义角色可选择任意权限子集。' }}
      gm.me 是进入控制台的前提。gm.user.manage 只开放管理查询。
      邮件需要 mail.context，单发核对还需 gm.player.read 和 mail.read，恢复任务还需 mail.read。
    </n-alert>
    <n-alert v-if="!draft.permissions.includes('gm.me')" type="warning">
      {{ draft.permissions.length ? '' : '将撤销全部权限。' }}该角色无法进入控制台。
    </n-alert>
    <n-space align="center">
      <strong>已选 {{ draft.permissions.length }} / {{ catalog.length }} 项</strong>
      <n-button v-if="editable" size="small" @click="draft.permissions = []">清空选择</n-button>
    </n-space>
    <n-checkbox-group v-model:value="draft.permissions" :disabled="!editable">
      <section v-for="group in groups" :key="group.name">
        <h3>{{ group.name }}</h3>
        <div class="perms">
          <n-checkbox v-for="item in group.entries" :key="item.id" :value="item.id">
            {{ item.name }}<small>{{ item.id }}</small><small>{{ item.description }}</small>
          </n-checkbox>
        </div>
      </section>
    </n-checkbox-group>
    <n-alert v-if="error" type="error">{{ error }}</n-alert>
    <n-space v-if="editable">
      <n-button type="primary" @click="save">{{ original ? '保存角色' : '创建角色' }}</n-button>
      <n-button @click="choose(original?.code || roles[0]?.code)">取消修改</n-button>
      <n-button v-if="original && !original.isBuiltin" type="error" @click="remove">删除角色</n-button>
    </n-space>
  </n-space>
</template>

<script setup>
import { computed, ref, watch } from 'vue'
import { isAdmin } from '../auth.js'
import { roleChange } from '../ops/roles.js'

const props = defineProps({ roles: Array, catalog: Array, groups: Array, busy: Boolean })
const emit = defineEmits(['write'])
const selected = ref(null)
const draft = ref({ code: '', name: '', permissions: [] })
const error = ref('')
const options = computed(() => props.roles.map(role => ({
  value: role.code, label: `${role.name} · ${role.code}（${role.permissions.length} 项${role.isBuiltin ? '，内置' : ''}）`,
})))
const original = computed(() => props.roles.find(r => r.code === selected.value))
const editable = computed(() => isAdmin() && !props.busy && original.value?.code !== 'admin')

// 草稿不与列表共享权限数组。用户主动新建时只默认勾选进入控制台的权限。
function choose(code) {
  error.value = ''
  selected.value = code
  const role = original.value
  draft.value = role ? { code, name: role.name, permissions: [...role.permissions] } :
    { code: '', name: '', permissions: ['gm.me'] }
}

watch(() => props.roles, roles => {
  choose(roles.some(r => r.code === selected.value) ? selected.value : roles[0]?.code)
}, { immediate: true })

// 更新采用整组替换，确认框再次强调无权限的影响。
function save() {
  if (!editable.value) return
  try {
    const op = roleChange(original.value, draft.value, props.catalog)
    emit('write', op, () => { selected.value = draft.value.code })
  } catch (e) { error.value = e.message }
}

// 删除只允许已落库的自定义角色，被引用时以后端拒绝为准。
function remove() {
  const role = original.value
  if (!editable.value || !role || role.isBuiltin) return
  emit('write', { title: '删除角色', detail: `删除 ${role.name}（${role.code}）及其权限配置，无法撤销。`,
    method: 'DELETE', path: '/gm/roles/' + role.code, body: {} })
}
</script>

<style scoped>
.fields, .perms { display: grid; gap: 12px; grid-template-columns: repeat(auto-fit, minmax(min(210px, 100%), 1fr)); }
section { border-top: 1px solid #eee; padding-bottom: 16px; }
h3 { font-size: 14px; }
small { display: block; color: #667085; }
</style>
