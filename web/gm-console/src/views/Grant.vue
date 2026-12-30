<template>
  <n-card title="发放道具">
    <p>按角色入库。背包类型按道具配表自动路由，无需手填。</p>
    <n-space vertical>
      <n-input v-model:value="playerId" placeholder="角色 ID" />
      <n-input v-if="!itemOpts.length" v-model:value="itemId" placeholder="道具 ID" />
      <n-select v-else v-model:value="itemId" :options="itemOpts" placeholder="选择道具" filterable />
      <n-input v-model:value="count" placeholder="数量" />
      <n-button type="primary" :loading="busy" @click="submit">发放</n-button>
      <n-alert v-if="error" type="error">{{ error }}</n-alert>
      <n-alert v-if="ok" type="success">{{ ok }}</n-alert>
    </n-space>
  </n-card>
</template>

<script setup>
import { ref, onMounted } from 'vue'
import { can } from '../auth.js'
import { useConfirmedWrite } from '../ops/confirmWrite.js'
import { exactId, intField } from '../ops/writeModel.js'
import { bagTypeName, itemName, itemOptions, loadCatalog } from '../catalog.js'

const { busy, error, ok, confirmWrite } = useConfirmedWrite()
const playerId = ref('')
const itemId = ref(null)
const count = ref('1')
const itemOpts = ref([])

// 没有配表查询权限时仍可按已知编号操作，不请求未授权的目录。
onMounted(async () => {
  if (!can('gm.config.read')) return
  try {
    await loadCatalog()
    itemOpts.value = itemOptions()
  } catch { error.value = '无法读取目录，请核对后填写编号' }
})

// 角色使用精确十进制文本，道具和数量按 int32 边界校验。
function submit() {
  try {
    const body = { playerId: exactId(playerId.value), count: intField(count.value, '数量') }
    body.itemId = intField(itemId.value, '道具 ID')
    const target = `${itemName(body.itemId)}（${body.itemId}）`
    confirmWrite({
      title: '发放', detail: `角色 ${body.playerId}\n发放 ${target} × ${body.count}`,
      permission: 'gm.bag.grant', path: '/gm/bag/grant', body,
      success: data => {
        const pushed = data.pushed ? '已推送给在线玩家' : '玩家不在线，仅改库'
        ok.value = `发放成功，背包「${bagTypeName(data.bagType)}」，${pushed}`
      },
    })
  } catch (e) { error.value = e.message }
}
</script>
