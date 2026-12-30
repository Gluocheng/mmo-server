<template>
  <n-card title="账号与角色">
    <template #header-extra><n-button :loading="loading" :disabled="busy" @click="load">刷新</n-button></template>
    <n-space vertical>
      <n-alert v-if="!isAdmin()" type="info">当前账号可查看账号和权限。管理写操作仅限具名内置管理员。</n-alert>
      <n-alert v-if="error" type="error">{{ error }}</n-alert>
      <n-alert v-if="ok" type="success">{{ ok }}</n-alert>
      <n-spin :show="loading">
        <n-tabs v-if="roles.length" type="line" v-model:value="tab">
          <n-tab-pane name="users" tab="后台账号">
            <n-button v-if="isAdmin()" type="primary" :disabled="busy || loading" @click="edit('create')">创建账号</n-button>
            <div class="table">
              <n-table size="small" :single-line="false">
                <thead><tr><th>编号</th><th>用户名 / 显示名</th><th>角色</th><th>状态</th><th v-if="isAdmin()">操作</th></tr></thead>
                <tbody><tr v-for="row in users" :key="row.id">
                  <td>{{ row.id }}</td>
                  <td>{{ row.username }}<br /><n-text depth="3">{{ row.displayName }}</n-text></td>
                  <td>{{ row.role }}</td><td>{{ row.disabled ? '禁用' : '启用' }}</td>
                  <td v-if="isAdmin()">
                    <n-space>
                      <n-button size="small" :disabled="busy || loading" @click="edit('role', row)">改角色</n-button>
                      <n-button size="small" :disabled="busy || loading" @click="edit('password', row)">改密</n-button>
                      <n-button size="small" :disabled="busy || loading" @click="toggle(row)">{{ row.disabled ? '启用' : '禁用' }}</n-button>
                    </n-space>
                  </td>
                </tr></tbody>
              </n-table>
            </div>
          </n-tab-pane>
          <n-tab-pane name="roles" tab="角色权限">
            <RoleEditor :roles="roles" :catalog="catalog" :groups="groups" :busy="busy || loading" @write="write" />
          </n-tab-pane>
        </n-tabs>
      </n-spin>
    </n-space>
    <n-modal v-if="isAdmin()" :show="!!editing" preset="card" style="width:min(460px,94vw)"
      :title="titles[editing]" :mask-closable="false" @update:show="close">
      <n-space vertical>
        <template v-if="editing === 'create'">
          <n-input v-model:value="form.username" placeholder="用户名" autocomplete="off" />
          <n-input v-model:value="form.displayName" placeholder="显示名（可选）" />
        </template>
        <strong v-else>{{ target?.username }} · {{ target?.id }}</strong>
        <n-input v-if="editing !== 'role'" v-model:value="form.password" type="password"
          autocomplete="new-password" placeholder="密码（6 至 72 字节）" />
        <n-select v-if="editing !== 'password'" v-model:value="form.role" filterable :options="roleOptions" />
        <n-alert v-if="warning" type="warning">{{ warning }}</n-alert>
        <n-alert v-if="validation" type="error">{{ validation }}</n-alert>
        <n-space justify="end">
          <n-button @click="close">取消</n-button>
          <n-button type="primary" :disabled="busy" @click="submit">下一步</n-button>
        </n-space>
      </n-space>
    </n-modal>
  </n-card>
</template>

<script setup>
import { computed, onMounted, ref } from 'vue'
import { apiGet } from '../api.js'
import { can, currentUser, isAdmin, clearMe } from '../auth.js'
import { useConfirmedWrite } from '../ops/confirmWrite.js'
import { groupPermissions } from '../ops/roles.js'
import { exactId } from '../ops/writeModel.js'
import RoleEditor from './RoleEditor.vue'

const { busy, error, ok, confirmWrite } = useConfirmedWrite()
const users = ref([])
const roles = ref([])
const catalog = ref([])
const groups = ref([])
const loading = ref(false)
const tab = ref('users')
const target = ref(null)
const editing = ref('')
const titles = { create: '创建账号', role: '更改角色', password: '重置密码' }
const form = ref({})
const validation = ref('')
const roleOptions = computed(() => roles.value.map(r => ({ value: r.code, label: `${r.name} · ${r.code}` })))
const warning = computed(() => {
  if (editing.value === 'password') return ''
  if (editing.value === 'role' && target.value?.id === currentUser()?.userId && form.value.role !== 'admin') {
    return '正在降低自己的权限。保存后当前会话失效，需重新登录。'
  }
  const role = roles.value.find(r => r.code === form.value.role)
  if (role && !role.permissions.includes('gm.me')) return '此角色没有 gm.me，绑定后将无法进入控制台。'
  return role?.code === 'admin' ? '将授予内置管理员全部权限，包括账号管理。' : ''
})

// 三个接口均成功才展示，防止以空目录覆盖已有授权。
async function load() {
  if (loading.value || !can('gm.user.manage')) return
  loading.value = true
  error.value = ''
  try {
    const results = await Promise.all(['/gm/users', '/gm/roles', '/gm/permissions'].map(path => apiGet(path)))
    if (results.some(x => x._http !== 200 || x.code !== 0 || !Array.isArray(x.list))) throw new Error()
    const [accounts, records, permissions] = results.map(x => x.list)
    if (!records.length || records.some(r => !Array.isArray(r.permissions))) throw new Error()
    groups.value = groupPermissions(permissions)
    users.value = accounts.map(u => ({ ...u, id: exactId(u.id) }))
    catalog.value = permissions
    roles.value = records
  } catch {
    roles.value = users.value = catalog.value = groups.value = []
    error.value = '账号或角色目录加载失败，请确认权限后刷新'
  } finally { loading.value = false }
}
onMounted(load)

// 只有内置管理员可进入写流程。自身降级或禁用后立即清理当前标签及其他标签的旧会话。
function write(op, after) {
  if (busy.value || loading.value || !isAdmin()) return
  ok.value = ''
  confirmWrite({ ...op, admin: true, permission: 'gm.user.manage', success: () => {
    after?.()
    if (currentUser()) load()
  } })
}

// 切换表单时不保留明文密码。
function edit(kind, row = null) {
  if (!isAdmin() || busy.value) return
  validation.value = ''
  target.value = row
  form.value = { username: '', displayName: '', password: '', role: row?.role || 'operator' }
  editing.value = kind
}

// 关闭、取消、进入确认框均释放敏感输入。
function close() {
  editing.value = ''
  target.value = null
  form.value = {}
}

// 账号管理沿用旧协议字段，改绑使用新接口的字符串 userId。
function submit() {
  if (busy.value || !editing.value || !isAdmin()) return
  const kind = editing.value
  const row = target.value
  const { password, role } = form.value
  const username = form.value.username.trim()
  if (kind === 'create' && (!username || [...username].length > 64 || [...form.value.displayName.trim()].length > 64)) {
    validation.value = '请输入用户名，用户名和显示名均不能超过 64 字'
    return
  }
  const length = new TextEncoder().encode(password).length
  if (kind !== 'role' && (length < 6 || length > 72)) { validation.value = '密码须为 6 至 72 字节'; return }
  if (kind === 'role' && role === row.role) { validation.value = '请先选择其他角色'; return }
  if (kind !== 'password' && !roles.value.some(r => r.code === role)) { validation.value = '请选择有效角色'; return }
  const detail = (kind === 'create' ? `${username} · ${form.value.displayName.trim() || username} · ${role}` :
    `${row.username} · ${row.id}` + (kind === 'role' ? `，从 ${row.role} 改为 ${role}` : '')) + '\n' + warning.value
  const body = kind === 'create' ? { username, displayName: form.value.displayName.trim(), password, role } :
    kind === 'password' ? { id: row.id, password } : { userId: row.id, role }
  const selfChange = kind === 'role' && row.id === currentUser().userId
  close()
  write({ title: titles[kind], detail, body, path: '/gm/users' + (kind === 'create' ? '' : '/' + kind) }, selfChange ? clearMe : null)
}

// 禁用前展示目标。最后一个有效管理员的并发保护由数据库事务执行。
function toggle(row) {
  const disabled = !row.disabled
  const self = disabled && row.id === currentUser()?.userId
  write({ title: disabled ? '禁用账号' : '启用账号', detail: `${row.username} · ${row.id}` + (self ? '，将禁用自己并退出登录。' : ''),
    path: '/gm/users/disable', body: { id: row.id, disabled } }, self ? clearMe : null)
}
</script>

<style scoped>
.table { margin-top: 16px; overflow-x: auto; }
.table table { min-width: 720px; }
.table th:first-child { width: 165px; }
.table td { max-width: 220px; overflow-wrap: anywhere; }
</style>
