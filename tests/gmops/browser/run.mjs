// 只消费本机依赖，不接受服务地址、外部配置、登录档案或跳过参数。
import assert from 'node:assert/strict'
import { createHash, randomInt } from 'node:crypto'
import { cp, mkdtemp, readFile, readdir, rm } from 'node:fs/promises'
import { createRequire } from 'node:module'
import { homedir, tmpdir } from 'node:os'
import { basename, dirname, isAbsolute, join } from 'node:path'
import { fileURLToPath } from 'node:url'
import { fixture, diagnostic } from './fixture.mjs'
import { confirm, errors } from './writes.mjs'
import { devices, permissions } from './access.mjs'

const keep = /^(PATH|PATHEXT|SystemRoot|WINDIR|COMSPEC|TEMP|TMP|TMPDIR|HOME|USERPROFILE|LOCALAPPDATA|APPDATA|SystemDrive)$/i
for (const key of Object.keys(process.env)) if (!keep.test(key)) delete process.env[key]
const ui = fileURLToPath(new URL('../../../web/gm-console/', import.meta.url))
const local = createRequire(join(ui, 'package.json'))

// 优先使用仓库可解析的模块。工具独立安装时，只查 Playwright 本机浏览器缓存登记的依赖。
// .links 以安装路径散列命名，拒绝网络路径、非标准包或多个候选，不搜索其他项目。
async function loadBrowser() {
  const require = createRequire(import.meta.url)
  for (const from of [local, require]) {
    try {
      return from('playwright-core').chromium
    } catch (error) {
      if (error.code !== 'MODULE_NOT_FOUND') throw error
    }
  }
  const base = process.platform === 'win32' ? process.env.LOCALAPPDATA :
    join(homedir(), process.platform === 'darwin' ? 'Library/Caches' : '.cache')
  const links = join(base, 'ms-playwright', '.links')
  const candidates = []
  for (const file of await readdir(links, { withFileTypes: true })) {
    if (!file.isFile() || !/^[a-f0-9]{40}$/.test(file.name)) continue
    const path = (await readFile(join(links, file.name), 'utf8')).trim()
    if (!isAbsolute(path) || /^[\\/]{2}/.test(path) || basename(path) !== 'playwright-core' ||
        basename(dirname(path)) !== 'node_modules' || createHash('sha1').update(path).digest('hex') !== file.name) continue
    const pkg = await readFile(join(path, 'package.json'), 'utf8').catch(() => null)
    if (pkg && JSON.parse(pkg).name === 'playwright-core') candidates.push(path)
  }
  assert.equal(candidates.length, 1)
  return require(candidates[0]).chromium
}

// 复用 gmmail-ui 的临时源码快照和内存输出方式。保留原入口、真实路由与所有组件。
async function bundle(dir, build, vue) {
  await cp(join(ui, 'index.html'), join(dir, 'index.html'))
  await cp(join(ui, 'src'), join(dir, 'src'), {
    recursive: true, filter: path => !basename(path).startsWith('.') && !path.endsWith('.test.js'),
  })
  const alias = [{ find: '@', replacement: join(dir, 'src') }]
  for (const name of ['vue', 'vue-router', 'naive-ui', '@vicons/ionicons5']) {
    const base = join(ui, 'node_modules', name)
    const pkg = JSON.parse(await readFile(join(base, 'package.json'), 'utf8'))
    alias.push({ find: new RegExp('^' + name + '$'), replacement: join(base, pkg.module).replaceAll('\\', '/') })
  }
  const result = await build({
    root: dir, configFile: false, envFile: false, publicDir: false, logLevel: 'silent',
    cacheDir: join(dir, 'cache'), plugins: [vue()], resolve: { alias },
    build: { write: false, minify: false },
  })
  const assets = new Map()
  for (const item of result.output) {
    const ext = item.fileName.split('.').pop()
    const contentType = { html: 'text/html', css: 'text/css', js: 'text/javascript', svg: 'image/svg+xml' }[ext]
    assets.set('/' + item.fileName, { contentType: contentType || 'application/octet-stream',
      body: Buffer.from(item.type === 'chunk' ? item.code : item.source) })
  }
  assert(assets.has('/index.html'))
  return assets
}

// 每例只接收本轮虚拟源的内存资源和登记接口。没有监听端口、开发代理或网络回退。
async function run(browser, assets, name, test) {
  const context = await browser.newContext({
    offline: true, serviceWorkers: 'block', locale: 'zh-CN', acceptDownloads: true,
    viewport: { width: 1440, height: 920 },
  })
  context.setDefaultTimeout(5000)
  const origin = 'http://127.0.0.1:' + randomInt(49152, 65536)
  try {
    const gm = await fixture(context, origin, assets)
    try {
      await test(gm)
      await gm.verify()
      return gm.failure || 'pass'
    } catch (error) {
      return gm.failure || diagnostic(error)
    } finally {
      if (gm.retryButtons > 1) report.repeated[name] = gm.retryButtons
    }
  } finally {
    await context.close()
  }
}

const report = { stage: 'dependencies', results: {}, repeated: {} }
let dir, browser
try {
  assert.equal(process.argv.length, 2)
  // 浏览器缺失时 Playwright 也可能先创建档案目录，统一收在本轮目录内回收。
  dir = await mkdtemp(join(tmpdir(), 'gmops-ui-'))
  process.env.TMPDIR = process.env.TEMP = process.env.TMP = dir
  const chromium = await loadBrowser()
  const { build } = local('vite')
  const vue = local('@vitejs/plugin-vue')
  report.stage = 'build'
  const assets = await bundle(dir, build, vue)
  report.stage = 'launch'
  browser = await chromium.launch({
    headless: true, env: { ...process.env }, downloadsPath: join(dir, 'downloads'),
    args: ['--disable-background-networking', '--disable-component-update', '--no-proxy-server',
      '--host-resolver-rules=MAP * ~NOTFOUND', '--disable-sync', '--disable-domain-reliability'],
  })
  report.stage = 'running'
  for (const [group, cases] of Object.entries({ confirm, errors, devices, permissions })) {
    const results = report.results[group] = {}
    assert(Object.keys(cases).length > 0)
    for (const [name, test] of Object.entries(cases)) {
      results[name] = await run(browser, assets, name, test)
      if (results[name] !== 'pass') process.exitCode = 1
    }
  }
  report.stage = 'done'
} catch {
  process.exitCode = 1
} finally {
  // 退出错误也交给 Go 判为失败。只删除本轮 mkdtemp 返回的目录。
  try {
    await browser?.close()
  } catch {
    report.stage = 'cleanup'
    process.exitCode = 1
  }
  try {
    if (dir) await rm(dir, { recursive: true, force: true, maxRetries: 4 })
  } catch {
    report.stage = 'cleanup'
    process.exitCode = 1
  }
  process.stdout.write(JSON.stringify(report) + '\n')
}
