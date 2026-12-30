# GM 邮件管理浏览器验收

从仓库根目录运行。需要本机已有 Node.js 22 或 24、`web/gm-console/node_modules`、Playwright Core 和匹配的 Chromium。已验证的工具组合为 Node.js 24、Playwright Core 1.62.1、Chromium 151。脚本不会安装依赖或下载浏览器。

```powershell
# 使用 Node 可解析到的 playwright-core 和对应的本机 Chromium
node tests/gmmail-ui/run.mjs

# 工具另装时，两个选项只接受本机路径
node tests/gmmail-ui/run.mjs --playwright 'C:\tools\node_modules\playwright-core' --chromium 'C:\tools\chromium\chrome.exe'

# 单独检查临时构建、离线拦截、分页样本和标签页存储隔离
node tests/gmmail-ui/run.mjs --preflight

# 按名称片段复测一组
node tests/gmmail-ui/run.mjs --only '过期缓存'
node tests/gmmail-ui/run.mjs --only '会话复核'
node tests/gmmail-ui/run.mjs --only '自定义角色'
node tests/gmmail-ui/run.mjs --only '同账号撤权'
```

运行前请在独立进程中清除外部测试变量和 Node 预加载配置。入口还会在加载构建工具和启动浏览器前只保留系统路径、临时目录等基本环境变量。

## 隔离与判定

- 复制当前控制台的 `index.html`、`src` 到本轮临时目录。只复用前端依赖，禁用 Vite 配置、环境文件、公共目录与磁盘输出。结束删除副本。输出的 SHA-256 标识构建前的源码快照，排除 `.test.js`。
- 以随机回环端口组成虚拟同源地址，不监听端口，不启开发服务器、代理或已有浏览器。每例新建离线上下文和虚拟 Cookie。静态文件与模拟 HTTP 响应均从内存返回，禁用 Service Worker，阻断 WebSocket、其他来源和未登记的请求。
- 默认运行真实路由和界面。只有 `--preflight` 会在临时副本中单独挂载概览面板，便于邮件页面不完整时自检。自检不计为邮件通过。任何用例失败、页面缺失或名称未匹配都会返回非零退出码。
- `checks.mjs` 通过可见控件、页面文本、浏览器存储和实际发给桩的请求断言。测试覆盖精确编号与收件错配、分页及乱序、纯文本、附件合并、角色与目标变化、手输全服确认、双击、超时及原号重试、跨标签清理、固定期限、暂停恢复和进度刷新。时间推进使用浏览器虚拟时钟。
- 「会话复核」在两个标签页分别制造未决单，核实 `/gm/auth/me` 连续返回 HTTP 503、业务码 40090 时只显示重试页，保留两单及原截止时间。另验提示页停留至过期后恢复不重发，以及真正收到 401 时跳转登录、跨标签清理。
- 登录响应和邮件上下文均不带权限。桩通过 `/gm/auth/me` 返回字符串账号编号和当前授权列表，按接口逐项校验权限。混带令牌分别在会话入口和邮件上下文两处验证拒绝。
- 「自定义角色」分别以单发、全服发送、恢复任务所需的最小授权操作。「同账号撤权」在确认框已打开时只收回一个权限，检查复核响应、后续读取范围、隐藏表单和实际写请求。未提交的内容不得进入存储。已有未知结果的原单不得回显正文或重发，当前标签的暂存仍按最初的 15 分钟期限清理。
- `stub.mjs` 只提供合成数据。对身份混用、断连和业务拒绝的检查限于浏览器行为。服务端鉴权、真实库绑定、发放、名单冻结、事务、幂等和审计需独立后端用例验证。不要将本入口改为指向真实环境。
