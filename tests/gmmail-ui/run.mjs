// 只接受本机工具路径，不接受服务地址、凭证、外部配置或浏览器档案。
import assert from 'node:assert/strict'
import { createHash, randomInt, randomUUID } from 'node:crypto'
import { cp, mkdtemp, readdir, readFile, rm, writeFile } from 'node:fs/promises'
import { createRequire } from 'node:module'
import { tmpdir } from 'node:os'
import { join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import { parseArgs } from 'node:util'
import { makeGM } from './stub.mjs'
import { checks, preflight } from './checks.mjs'

const { values } = parseArgs({ options: {
  playwright: { type: 'string' }, chromium: { type: 'string' },
  preflight: { type: 'boolean' }, only: { type: 'string' },
} })
const keep = /^(PATH|PATHEXT|SystemRoot|WINDIR|COMSPEC|TEMP|TMP|TMPDIR|HOME|USERPROFILE|LOCALAPPDATA|APPDATA|LANG|SystemDrive)$/i
for (const key of Object.keys(process.env)) if (!keep.test(key)) delete process.env[key]
const require = createRequire(import.meta.url)
const pw = values.playwright ? resolve(values.playwright) : 'playwright-core'
const { chromium } = require(pw)
const ui = fileURLToPath(new URL('../../web/gm-console/', import.meta.url))
// 仅作同源与安全上下文标识。无监听端口，无网络回退。
const origin = 'http://127.0.0.1:' + randomInt(49152, 65536)

// 隔离快照避免 Vite 写入正式静态资源、加载 .env 或使用开发代理。
async function bundle() {
  const dir = await mkdtemp(join(tmpdir(), 'gm-mail-ui-'))
  try {
    await cp(join(ui, 'index.html'), join(dir, 'index.html'))
    await cp(join(ui, 'src'), join(dir, 'src'), {
      recursive: true, filter: path => !/[\\/]\./.test(path.slice(ui.length)),
    })
    // 记录实际参与本轮验收的源码快照，便于多人共用工作树时定位版本。
    const digest = createHash('sha256')
    for (const file of (await readdir(dir, { recursive: true })).sort()) {
      if (/\.(js|vue|css|html)$/.test(file) && !file.endsWith('.test.js')) {
        digest.update(file.replaceAll('\\', '/')).update('\0').update(await readFile(join(dir, file))).update('\0')
      }
    }
    console.log('前端快照 SHA-256', digest.digest('hex'))
    // 单独自检仅在临时目录挂载真实健康面板，无需尚在开发的邮件路由。
    if (values.preflight) {
      await writeFile(join(dir, 'src/main.js'), [
        "import { createApp } from 'vue'",
        "import naive from 'naive-ui'",
        "import Health from './views/Health.vue'",
        "createApp(Health).use(naive).mount('#app')",
      ].join('\n'))
    }
    const local = createRequire(join(ui, 'package.json'))
    const { build } = local('vite')
    const vue = local('@vitejs/plugin-vue')
    // 读取同版 ESM 入口，避免将临时目录链接到原项目或安装另一套依赖。
    const alias = [{ find: '@', replacement: join(dir, 'src') }]
    for (const name of ['vue', 'vue-router', 'naive-ui', '@vicons/ionicons5']) {
      const base = join(ui, 'node_modules', name)
      const pkg = JSON.parse(await readFile(join(base, 'package.json'), 'utf8'))
      alias.push({ find: new RegExp('^' + name + '$'), replacement: join(base, pkg.module).replaceAll('\\', '/') })
    }
    const result = await build({
      root: dir, configFile: false, envFile: false, publicDir: false, logLevel: 'error',
      cacheDir: join(dir, 'cache'), plugins: [vue()], resolve: { alias },
      build: { write: false, minify: false },
    })
    const assets = new Map()
    for (const item of result.output) {
      const ext = item.fileName.split('.').pop()
      const contentType = { html: 'text/html', css: 'text/css', js: 'text/javascript', svg: 'image/svg+xml' }[ext]
      const body = Buffer.from(item.type === 'chunk' ? item.code : item.source)
      assets.set('/' + item.fileName, { body, contentType: contentType || 'application/octet-stream' })
    }
    assert(assets.has('/index.html'))
    return assets
  } finally {
    await rm(dir, { force: true, recursive: true })
  }
}

// 每例独享临时浏览器上下文、存储和 API 历史。未知请求不能穿透到本机。
async function run(test) {
  const context = await browser.newContext({
    offline: true, serviceWorkers: 'block', locale: 'zh-CN', viewport: { width: 1440, height: 900 },
  })
  context.setDefaultTimeout(5000)
  await context.addCookies([{ name: 'gm_session', value: randomUUID(), url: origin, httpOnly: true }])
  const gm = makeGM()
  const errors = []
  context.on('page', tab => tab.on('pageerror', error => errors.push(error.message)))
  await context.routeWebSocket('**/*', ws => {
    errors.push('意外 WebSocket')
    return ws.close()
  })
  await context.route('**/*', async route => {
    const request = route.request()
    const url = new URL(request.url())
    try {
      assert.equal(url.origin, origin, '检测到外部请求')
      if (url.pathname.startsWith('/gm/')) return await gm.reply(route, url)
      assert.equal(request.method(), 'GET')
      if (url.pathname === '/favicon.ico') return await route.fulfill({ status: 204 })
      const asset = assets.get(request.isNavigationRequest() ? '/index.html' : url.pathname)
      assert(asset, '未登记静态资源 ' + url.pathname)
      await route.fulfill(asset)
    } catch (error) {
      errors.push(error.message)
      await route.abort().catch(() => {})
    }
  })
  try {
    const page = await context.newPage()
    await test({ page, context, gm, origin })
    assert.deepEqual(errors, [], '页面或请求异常 ' + errors.join('、'))
  } finally {
    await context.close()
  }
}

const assets = await bundle().catch(error => { throw new Error('临时控制台构建失败 ' + error.message) })
const browser = await chromium.launch({
  executablePath: values.chromium ? resolve(values.chromium) : undefined,
  headless: true, env: { ...process.env },
  args: ['--disable-background-networking', '--disable-component-update', '--no-proxy-server', '--host-resolver-rules=MAP * ~NOTFOUND'],
})
try {
  console.log('Chromium', browser.version(), '离线拦截，独立内存构建')
  await run(preflight)
  console.log('PASS 控制台和隔离桩自检（不计入邮件验收）')
  if (!values.preflight) {
    const selected = Object.entries(checks).filter(([name]) => !values.only || name.includes(values.only))
    assert(selected.length, '未匹配到验收用例')
    // 缺少整个页面时一次报错即退出，不重复执行必然失败的用例。
    await run(async ({ page, origin }) => {
      await page.goto(origin + '/mail')
      await page.getByText('邮件管理', { exact: true }).first().waitFor()
    }).catch(error => { throw new Error('未找到邮件管理入口，邮件验收未执行', { cause: error }) })
    let passed = 0
    for (const [name, test] of selected) {
      try {
        await run(test)
        console.log('PASS', name)
        passed++
      } catch (error) {
        console.error('FAIL', name, String(error.stack || error).slice(0, 850))
      }
    }
    console.log('邮件 UI', passed + '/' + selected.length)
    if (passed !== selected.length) process.exitCode = 1
  }
} finally {
  await browser.close()
}
