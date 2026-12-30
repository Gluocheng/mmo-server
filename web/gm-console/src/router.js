import { ref } from 'vue'
import { createRouter, createWebHistory, isNavigationFailure, NavigationFailureType } from 'vue-router'
import { authDecision, fetchMe } from './auth.js'
import NoAccess from './views/NoAccess.vue'
import AuthRetry from './views/AuthRetry.vue'
import Login from './views/Login.vue'
import Shell from './views/Shell.vue'
import Health from './views/Health.vue'
import Account from './views/Account.vue'
import Player from './views/Player.vue'
import Bag from './views/Bag.vue'
import Grant from './views/Grant.vue'
import Kick from './views/Kick.vue'
import Reload from './views/Reload.vue'
import Logs from './views/Logs.vue'
import Users from './views/Users.vue'
import Deduct from './views/Deduct.vue'
import Online from './views/Online.vue'
import Notice from './views/Notice.vue'
import Mail from './views/Mail.vue'
import Time from './views/Time.vue'
import Maintenance from './views/Maintenance.vue'

const router = createRouter({
  history: createWebHistory(),
  routes: [
    { path: '/no-access', component: NoAccess, meta: { public: true } },
    { path: '/login', component: Login, meta: { public: true } },
    { path: '/auth-retry', component: AuthRetry, meta: { public: true } },
    {
      path: '/',
      component: Shell,
      children: [
        { path: '', component: Health },
        { path: 'account', component: Account },
        { path: 'player', component: Player },
        { path: 'bag', component: Bag },
        { path: 'grant', component: Grant },
        { path: 'deduct', component: Deduct },
        { path: 'kick', component: Kick },
        { path: 'online', component: Online },
        { path: 'notice', component: Notice },
        { path: 'mail', component: Mail },
        { path: 'time', component: Time },
        { path: 'maintenance', component: Maintenance },
        { path: 'reload', component: Reload },
        { path: 'logs', component: Logs },
        { path: 'users', component: Users },
        { path: 'player-ops', component: () => import('./views/PlayerOps.vue') },
        { path: 'bag-ops', component: () => import('./views/BagOps.vue') },
        { path: 'gift-codes', component: () => import('./views/GiftCodes.vue') },
        { path: 'switches', component: () => import('./views/Switches.vue') },
      ],
    },
  ],
})

// 身份复查期间卸载旧页面，避免旧账号的数据和弹窗在新路由中短暂显示。
export const checking = ref(true)
let navigation = 0
router.beforeEach(async to => {
  const seq = ++navigation
  checking.value = true
  if (to.path === '/auth-retry' || to.path === '/no-access') return true
  const user = await fetchMe()
  if (seq !== navigation) return false
  return authDecision(to, user)
})

router.afterEach((_to, _from, failure) => {
  // 旧导航终止时新请求可能仍在等待，不能提前恢复旧视图。
  if (isNavigationFailure(failure, NavigationFailureType.cancelled | NavigationFailureType.aborted)) return
  checking.value = false
})

export default router
