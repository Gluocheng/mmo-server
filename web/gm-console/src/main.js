import { createApp } from 'vue'
import naive from 'naive-ui'
import App from './App.vue'
import router from './router.js'
import { forgetMe } from './auth.js'
import { installMailSession, MAIL_RESET } from './mail/session.js'
import './style.css'

installMailSession()
// 同步清除其他标签页中的旧权限和页头，不再次广播。
window.addEventListener(MAIL_RESET, forgetMe)
createApp(App).use(router).use(naive).mount('#app')
