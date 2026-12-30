<template>
  <n-card title="扣除道具">
    <p>按角色扣减。按道具名时自动路由背包；按槽位时需选择背包类型。</p>
    <n-space vertical>
      <n-input v-model:value="playerId" placeholder="角色 ID" />
      <n-radio-group v-model:value="mode">
        <n-radio value="item">按道具</n-radio>
        <n-radio value="slot">按槽位</n-radio>
      </n-radio-group>
      <n-input v-if="mode === 'item' && !itemOpts.length" v-model:value="itemId" placeholder="道具 ID" />
      <n-select v-else-if="mode === 'item'" v-model:value="itemId" :options="itemOpts" placeholder="选择道具" filterable />
      <n-input v-else v-model:value="slot" placeholder="槽位（从 0 起）" />
      <n-input v-model:value="count" placeholder="数量" />
      <n-input v-if="mode === 'slot' && !bagOpts.length" v-model:value="bagType" placeholder="背包类型 ID" />
      <n-select
        v-else-if="mode === 'slot'"
        v-model:value="bagType"
        :options="bagOpts"
        placeholder="选择背包类型"
        filterable
      />
      <n-button type="error" :loading="busy" @click="submit">扣除</n-button>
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
import { bagTypeName, itemName, itemOptions, loadCatalog, bagTypeOptions } from '../catalog.js'

const { busy, error, ok, confirmWrite } = useConfirmedWrite()
const playerId = ref('')
const itemId = ref(null)
const count = ref('1')
const itemOpts = ref([])
const mode = ref('item')
const slot = ref('0')
const bagType = ref(null)
const bagOpts = ref([])

// 没有配表查询权限时仍可按已知编号操作，不请求未授权的目录。
onMounted(async () => {
  if (!can('gm.config.read')) return
  try {
    await loadCatalog()
    itemOpts.value = itemOptions()
    bagOpts.value = bagTypeOptions(false)
  } catch { error.value = '无法读取目录，请核对后填写编号' }
})

// 角色使用精确十进制文本，道具和数量按 int32 边界校验。
function submit() {
  try {
    const body = { playerId: exactId(playerId.value), count: intField(count.value, '数量') }
    let target
    if (mode.value === 'slot') {
      body.slot = intField(slot.value, '槽位', 0)
      body.bagType = intField(bagType.value, '背包类型')
      target = `${bagTypeName(body.bagType)}（${body.bagType}）槽位 ${body.slot}`
    } else {
      body.itemId = intField(itemId.value, '道具 ID')
      target = `${itemName(body.itemId)}（${body.itemId}）`
    }
    confirmWrite({
      title: '扣除', detail: `角色 ${body.playerId}\n扣除 ${target} × ${body.count}`,
      permission: 'gm.bag.deduct', path: '/gm/bag/deduct', body,
      success: data => {
        const pushed = data.pushed ? '已推送给在线玩家' : '玩家不在线，仅改库'
        ok.value = `扣除成功，背包「${bagTypeName(data.bagType)}」，${pushed}`
      },
    })
  } catch (e) { error.value = e.message }
}
</script>
