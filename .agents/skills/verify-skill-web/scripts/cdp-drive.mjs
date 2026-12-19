import fs from 'node:fs'
import path from 'node:path'
import process from 'node:process'

const [mode, baseURL, password, artifactDir] = process.argv.slice(2)
if (mode !== 'create-skill' || !baseURL || !password || !artifactDir) {
  console.error('usage: node cdp-drive.mjs create-skill <baseURL> <password> <artifactDir>')
  process.exit(2)
}
const chromePath = process.env.CHROME_PATH || 'C:/Program Files/Google/Chrome/Application/chrome.exe'
const debugPort = 62000 + Math.floor(Math.random() * 1500)
const profile = fs.mkdtempSync(path.join(process.env.TEMP || '.', 'skill-web-verify-chrome-'))
fs.mkdirSync(artifactDir, { recursive: true })
const chrome = await import('node:child_process').then(({ spawn }) => spawn(chromePath, [
  '--headless=new', '--disable-gpu', '--no-first-run', '--no-default-browser-check',
  '--remote-debugging-port=' + debugPort, '--user-data-dir=' + profile, 'about:blank',
], { stdio: 'ignore' }))

const sleep = ms => new Promise(resolve => setTimeout(resolve, ms))
async function getJSON(url, options) {
  const response = await fetch(url, options)
  const text = await response.text()
  if (!response.ok) throw new Error(`${response.status} ${url}: ${text}`)
  return text ? JSON.parse(text) : null
}
try {
  let target
  for (let attempt = 0; attempt < 80; attempt++) {
    try {
      const targets = await getJSON(`http://127.0.0.1:${debugPort}/json/list`)
      target = targets.find(item => item.type === 'page')
      if (target) break
    } catch {}
    await sleep(150)
  }
  if (!target) throw new Error('Chrome CDP target did not appear')
  const ws = new WebSocket(target.webSocketDebuggerUrl)
  await new Promise((resolve, reject) => { ws.onopen = resolve; ws.onerror = reject })
  let sequence = 0
  const pending = new Map()
  const runtimeDiagnostics = []
  ws.onmessage = event => {
    const message = JSON.parse(event.data)
    if (['Runtime.exceptionThrown', 'Runtime.consoleAPICalled', 'Log.entryAdded'].includes(message.method)) {
      runtimeDiagnostics.push(message)
    }
    if (message.id && pending.has(message.id)) {
      const { resolve, reject } = pending.get(message.id)
      pending.delete(message.id)
      if (message.error) reject(new Error(message.error.message))
      else resolve(message.result)
    }
  }
  function cdp(method, params = {}) {
    const id = ++sequence
    ws.send(JSON.stringify({ id, method, params }))
    return new Promise((resolve, reject) => pending.set(id, { resolve, reject }))
  }
  async function evaluate(expression, awaitPromise = true) {
    const result = await cdp('Runtime.evaluate', { expression, awaitPromise, returnByValue: true })
    if (result.exceptionDetails) throw new Error(result.exceptionDetails.text || 'browser evaluation failed')
    return result.result.value
  }
  async function waitFor(expression, label, timeout = 12000) {
    const deadline = Date.now() + timeout
    while (Date.now() < deadline) {
      if (await evaluate(`Boolean(${expression})`)) return
      await sleep(150)
    }
    const diagnostic = await evaluate(`JSON.stringify({url: location.href, title: document.title, text: document.body.innerText.slice(0, 1200), html: document.documentElement.outerHTML.slice(0, 800)})`).catch(() => 'unavailable')
    throw new Error(`waitFor timeout: ${label}: ${diagnostic}; diagnostics=${JSON.stringify(runtimeDiagnostics).slice(0, 3000)}`)
  }
  async function navigate(url) {
    await cdp('Page.navigate', { url })
    await waitFor(`document.readyState === 'complete'`, `navigation ${url}`)
  }

  await cdp('Page.enable')
  await cdp('Runtime.enable')
  await cdp('Log.enable')
  await navigate(`${baseURL}/login`)
  const loginHandle = await cdp('Runtime.evaluate', { expression: `document.querySelector('input[name="password"]')` })
  const objectId = loginHandle.result.objectId
  await cdp('Runtime.callFunctionOn', {
    objectId, functionDeclaration: `function(value) { this.value = value; this.dispatchEvent(new Event('input', {bubbles:true})); }`,
    arguments: [{ value: password }], returnByValue: true,
  })
  await evaluate(`document.querySelector('form[action="/login"] button[type="submit"]').click()`)
  await waitFor(`document.querySelector('meta[name="csrf-token"]') && document.body.innerText.includes('私人 Skill 仓库')`, 'login response')
  await navigate(`${baseURL}/app`)
  await waitFor(`document.querySelector('h1')?.textContent.includes('我的 Skill 库')`, 'React overview')
  const overviewText = await evaluate(`document.body.innerText`)
  if (!overviewText.includes('新建 Skill')) throw new Error('React overview has no 新建 Skill control')

  const unique = `Verify note ${Date.now()}`
  await evaluate(`Array.from(document.querySelectorAll('button')).find(b => b.textContent.includes('新建 Skill'))?.click()`)
  await waitFor(`document.querySelector('h2')?.textContent.includes('新建 Skill')`, 'create form')
  const fill = async (selector, value) => {
    const handle = await cdp('Runtime.evaluate', { expression: `document.querySelector(${JSON.stringify(selector)})` })
    if (!handle.result.objectId) throw new Error(`missing form control ${selector}`)
    await cdp('Runtime.callFunctionOn', {
      objectId: handle.result.objectId,
      functionDeclaration: `function(value) { const proto = this.tagName === 'TEXTAREA' ? HTMLTextAreaElement.prototype : this.tagName === 'SELECT' ? HTMLSelectElement.prototype : HTMLInputElement.prototype; const setter = Object.getOwnPropertyDescriptor(proto, 'value')?.set; setter ? setter.call(this, value) : (this.value = value); this.dispatchEvent(new Event('input', {bubbles:true})); this.dispatchEvent(new Event('change', {bubbles:true})); }`,
      arguments: [{ value }], returnByValue: true,
    })
  }
  await fill('form.skill-form input', unique)
  await fill('form.skill-form textarea', 'Saved by the real-browser verification skill')
  await fill('form.skill-form select', '其他')
  await fill('form.skill-form textarea.markdown-editor', '# Verify note\n\nThis was created through the React console.')
  await evaluate(`document.querySelector('form.skill-form button.btn.primary').click()`)
  await waitFor(`document.querySelector('h1')?.textContent.includes(${JSON.stringify(unique)})`, 'created Skill detail')
  await waitFor(`document.body.innerText.includes('v1') && document.body.innerText.includes('This was created through the React console.')`, 'detail proof')
  const detailText = await evaluate(`document.body.innerText`)
  const csrf = await evaluate(`document.querySelector('meta[name="csrf-token"]')?.content || ''`)
  const listResponse = await evaluate(`fetch('/api/app/skills?q=' + encodeURIComponent(${JSON.stringify(unique)}), {credentials:'same-origin'}).then(r => r.text())`)
  const parsedList = JSON.parse(listResponse)
  if (!parsedList.skills?.some(s => s.name === unique)) throw new Error('created Skill is absent from the reloadable API list')
  const aria = await evaluate(`document.body.innerText`)
  fs.writeFileSync(path.join(artifactDir, 'detail.text.txt'), detailText)
  fs.writeFileSync(path.join(artifactDir, 'detail.aria.txt'), aria)
  fs.writeFileSync(path.join(artifactDir, 'browser.json'), JSON.stringify({ feature: 'create-skill', uniqueName: unique, csrfPresent: Boolean(csrf), detailContainsName: detailText.includes(unique), detailContainsVersion: detailText.includes('v1'), listCount: parsedList.skills.length }, null, 2))
  const shot = await cdp('Page.captureScreenshot', { format: 'png', captureBeyondViewport: true })
  fs.writeFileSync(path.join(artifactDir, 'detail.png'), Buffer.from(shot.data, 'base64'))
  fs.writeFileSync(path.join(artifactDir, 'http-evidence.json'), JSON.stringify({ feature: 'create-skill', listQuery: unique, listStatus: 200, listSkills: parsedList.skills }, null, 2))
  ws.close()
  console.log(JSON.stringify({ ok: true, feature: 'create-skill', uniqueName: unique, artifactDir }))
} finally {
  chrome.kill()
  await sleep(300)
  fs.rmSync(profile, { recursive: true, force: true })
}
