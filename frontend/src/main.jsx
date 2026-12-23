import React, { useEffect, useMemo, useRef, useState } from 'react'
import { createRoot } from 'react-dom/client'
import { createPortal } from 'react-dom'
import {
  Archive, ArrowLeft, BookOpen, Check, ChevronRight, CircleAlert, CircleCheck,
  Clock, Copy, Download, ExternalLink, FileText, FolderTree, Import, Layers,
  Link2, ListFilter, Lock, LogOut, MoreHorizontal, Moon, Plus, Search, Settings2,
  Share2, ShieldCheck, Tag, Trash2, Upload, X, Plug, KeyRound
} from 'lucide-react'
import './styles.css'

const api = {
  async request(path, options = {}) {
    const headers = new Headers(options.headers || {})
    if (options.body && !(options.body instanceof FormData)) headers.set('Content-Type', 'application/json')
    const token = document.querySelector('meta[name="csrf-token"]')?.content
    if (token) headers.set('X-CSRF-Token', token)
    const response = await fetch(path, { ...options, headers, credentials: 'same-origin' })
    if (response.status === 401) {
      window.location.assign('/login')
      throw new Error('unauthorized')
    }
    const contentType = response.headers.get('content-type') || ''
    const body = contentType.includes('json') ? await response.json() : await response.text()
    if (!response.ok) throw new Error(body?.error || body || `Request failed (${response.status})`)
    return body
  },
  get(path) { return this.request(path) },
  send(path, method, data) { return this.request(path, { method, body: data instanceof FormData ? data : JSON.stringify(data) }) },
}

const VIEW_META = {
  overview: 'Skill 库',
  create: '新建 Skill',
  skill: 'Skill 详情',
  organize: '分类与标签',
  import: '导入 Skill',
  archive: '归档',
  mcp: 'MCP 接入',
  backup: '备份与恢复',
}

function routeFromLocation() {
  const raw = location.pathname.replace(/^\/app\/?/, '')
  if (raw.startsWith('skill/')) return { view: 'skill', id: decodeURIComponent(raw.slice(6)) }
  if (raw && VIEW_META[raw]) return { view: raw }
  return { view: 'overview' }
}

function App() {
  const [view, setView] = useState(() => routeFromLocation().view)
  const [skills, setSkills] = useState([])
  const [archived, setArchived] = useState([])
  const [categories, setCategories] = useState([])
  const [tags, setTags] = useState([])
  const [query, setQuery] = useState('')
  const [category, setCategory] = useState('')
  const [tag, setTag] = useState('')
  const [loading, setLoading] = useState(true)
  const [refreshing, setRefreshing] = useState(false)
  const [error, setError] = useState('')
  const [notice, setNotice] = useState('')
  const [mobileNav, setMobileNav] = useState(false)
  const [selected, setSelected] = useState(null)
  const [busy, setBusy] = useState(false)
  const [announcement, setAnnouncement] = useState('')

  const mainRef = useRef(null)
  const sidebarRef = useRef(null)
  const menuBtnRef = useRef(null)
  const searchAbortRef = useRef(null)
  const searchSeqRef = useRef(0)
  const loadedRef = useRef(false)
  const initialQueryRef = useRef(true)
  const prevQueryRef = useRef(query)
  const mountedRef = useRef(false)

  async function loadMeta() {
    try {
      const [categoryResult, tagResult, archivedResult] = await Promise.all([
        api.get('/api/app/categories'),
        api.get('/api/app/tags'),
        api.get('/api/app/archive'),
      ])
      setCategories(categoryResult.categories || [])
      setTags(tagResult.tags || [])
      setArchived(archivedResult.skills || [])
    } catch (err) {
      if (err.message !== 'unauthorized') setError(err.message)
    }
  }

  async function loadSkills() {
    searchAbortRef.current?.abort()
    const controller = new AbortController()
    searchAbortRef.current = controller
    const seq = ++searchSeqRef.current
    if (!loadedRef.current) setLoading(true)
    else setRefreshing(true)
    setError('')
    try {
      const params = new URLSearchParams()
      if (query.trim()) params.set('q', query.trim())
      if (category) params.set('category', category)
      if (tag) params.set('tag', tag)
      const skillResult = await api.request(`/api/app/skills?${params}`, { signal: controller.signal })
      if (seq !== searchSeqRef.current) return
      setSkills(skillResult.skills || [])
      loadedRef.current = true
    } catch (err) {
      if (err.name === 'AbortError' || err.message === 'unauthorized') return
      if (seq === searchSeqRef.current) setError(err.message)
    } finally {
      if (seq === searchSeqRef.current) { setLoading(false); setRefreshing(false) }
    }
  }

  async function reload() {
    await Promise.all([loadMeta(), loadSkills()])
  }

  useEffect(() => {
    loadMeta()
    const match = location.pathname.match(/^\/app\/skill\/([^/]+)$/)
    if (match) openSkill(decodeURIComponent(match[1]), { push: false })
  }, [])

  useEffect(() => {
    if (initialQueryRef.current) {
      initialQueryRef.current = false
      prevQueryRef.current = query
      loadSkills()
      return
    }
    const queryChanged = prevQueryRef.current !== query
    prevQueryRef.current = query
    if (!queryChanged) { loadSkills(); return }
    const timer = setTimeout(() => { loadSkills() }, 280)
    return () => clearTimeout(timer)
  }, [query, category, tag])

  useEffect(() => { setMobileNav(false) }, [view])

  useEffect(() => {
    if (!mobileNav) return
    sidebarRef.current?.querySelector('button')?.focus()
    function closeOnEscape(event) {
      if (event.key === 'Escape') { setMobileNav(false); menuBtnRef.current?.focus() }
    }
    window.addEventListener('keydown', closeOnEscape)
    return () => window.removeEventListener('keydown', closeOnEscape)
  }, [mobileNav])

  useEffect(() => {
    const pageTitle = view === 'skill' && selected ? selected.name : VIEW_META[view] || 'Skill 库'
    document.title = `${pageTitle} · Skill Vault`
    if (!mountedRef.current) { mountedRef.current = true; return }
    setAnnouncement(view === 'skill' && selected ? `已打开 ${selected.name}` : `已进入${VIEW_META[view] || '页面'}`)
    mainRef.current?.focus({ preventScroll: true })
  }, [view, selected?.id])

  useEffect(() => {
    if (!notice) return
    const timer = setTimeout(() => setNotice(''), 4500)
    return () => clearTimeout(timer)
  }, [notice])

  useEffect(() => {
    function onPopstate() {
      const route = routeFromLocation()
      setNotice('')
      if (route.view === 'skill' && route.id) {
        openSkill(route.id, { push: false })
      } else {
        setView(route.view)
        setSelected(null)
      }
    }
    window.addEventListener('popstate', onPopstate)
    return () => window.removeEventListener('popstate', onPopstate)
  }, [])

  function go(next) {
    setView(next)
    setSelected(null)
    setNotice('')
    const path = next === 'overview' ? '/app' : `/app/${next}`
    if (location.pathname !== path) history.pushState({ view: next }, '', path)
  }

  async function openSkill(id, { push = true } = {}) {
    try {
      const detail = await api.get(`/api/app/skills/${id}`)
      setSelected({ ...detail, mode: 'detail' })
      setView('skill')
      const path = `/app/skill/${detail.id}`
      if (push && location.pathname !== path) history.pushState({ view: 'skill', id: detail.id }, '', path)
    } catch (err) { if (err.message !== 'unauthorized') setError(err.message) }
  }

  async function mutate(action, successMessage) {
    if (busy) return
    setBusy(true)
    setError('')
    setNotice('')
    try {
      const result = await action()
      if (successMessage) setNotice(successMessage)
      await reload()
      return result
    } catch (err) {
      setError(err.message)
      throw err
    } finally { setBusy(false) }
  }

  async function search(e) {
    e?.preventDefault()
    await loadSkills()
  }

  const activeCount = skills.length
  const archivedCount = archived.length
  const navItems = [
    ['overview', Layers, 'Skill 库', activeCount],
    ['import', Import, '导入'],
    ['organize', FolderTree, '分类与标签'],
    ['archive', Archive, '归档', archivedCount],
    ['mcp', Plug, 'MCP 接入'],
    ['backup', ShieldCheck, '备份与恢复'],
  ]
  const currentViewLabel = VIEW_META[view] || 'Skill 库'

  return (
    <div className="app-shell">
      <a className="skip-link" href="#main-content">跳到主要内容</a>
      <div className="sr-only" role="status" aria-live="polite" aria-atomic="true">{announcement}</div>
      {mobileNav && <button type="button" className="nav-scrim" aria-label="关闭导航" onClick={() => { setMobileNav(false); menuBtnRef.current?.focus() }} />}
      <aside id="primary-sidebar" ref={sidebarRef} className={`sidebar ${mobileNav ? 'open' : ''}`} aria-label="主导航">
        <div className="brand">
          <div className="brand-mark"><BookOpen size={19} aria-hidden="true" /></div>
          <div><strong>Skill Vault</strong></div>
        </div>
        <div className="workspace-label">我的空间</div>
        <nav className="primary-nav" aria-label="工作区导航">
          {navItems.map(([key, Icon, label, count]) => (
            <button type="button" key={key} className={view === key ? 'active' : ''} aria-current={view === key ? 'page' : undefined} onClick={() => go(key)}>
              <Icon size={17} aria-hidden="true" /><span>{label}</span>{count !== undefined && <em>{count}</em>}
            </button>
          ))}
        </nav>
        <div className="sidebar-bottom">
          <div className="secure-note"><Lock size={15} aria-hidden="true" /><div><strong>私有仓库</strong><span>仅限你访问</span></div></div>
          <button type="button" className="profile" onClick={() => api.send('/api/app/logout', 'POST', {}).then(() => location.assign('/login'))}>
            <div className="avatar" aria-hidden="true">A</div><div><strong>管理员</strong></div><LogOut size={16} aria-hidden="true" />
          </button>
        </div>
      </aside>

      <main className="main" id="main-content" ref={mainRef} tabIndex="-1">
        <header className="topbar">
          <button type="button" ref={menuBtnRef} className="mobile-menu" aria-label="打开导航" aria-controls="primary-sidebar" aria-expanded={mobileNav} onClick={() => setMobileNav(v => !v)}><MoreHorizontal size={22} aria-hidden="true" /></button>
          {view === 'skill' && selected ? (
            <div className="breadcrumb"><button type="button" onClick={() => go('overview')}><ArrowLeft size={16} aria-hidden="true" /> 全部 Skill</button><ChevronRight size={14} aria-hidden="true" /><span aria-current="page">{selected.name}</span></div>
          ) : view === 'overview' ? (
            <div className="breadcrumb"><span aria-current="page">Skill 库</span></div>
          ) : (
            <div className="breadcrumb"><button type="button" onClick={() => go('overview')}>Skill 库</button><ChevronRight size={14} aria-hidden="true" /><span aria-current="page">{currentViewLabel}</span></div>
          )}
        </header>

        {notice && <div className="toast success" role="status" aria-live="polite"><CircleCheck size={17} aria-hidden="true" />{notice}<button type="button" aria-label="关闭提示" onClick={() => setNotice('')}><X size={14} aria-hidden="true" /></button></div>}
        {error && <div className="toast error" role="alert"><CircleAlert size={17} aria-hidden="true" />{error}<button type="button" aria-label="关闭错误提示" onClick={() => setError('')}><X size={14} aria-hidden="true" /></button></div>}

        {view === 'overview' && <Overview
          skills={skills} categories={categories} tags={tags} loading={loading} refreshing={refreshing}
          query={query} setQuery={setQuery} category={category} setCategory={setCategory} tag={tag} setTag={setTag}
          onSearch={search} onOpen={openSkill} onNew={() => go('create')} onImport={() => go('import')} onOrganize={() => go('organize')}
        />}
        {view === 'create' && <SkillForm categories={categories} onCancel={() => go('overview')} onSubmit={async data => {
          const skill = await mutate(() => api.send('/api/app/skills', 'POST', data), 'Skill 已创建')
          setSelected({ ...skill, mode: 'detail' }); setView('skill'); history.replaceState({}, '', `/app/skill/${skill.id}`)
        }} busy={busy} />}
        {view === 'skill' && !selected && <div className="page"><div className="loading-line">正在加载 Skill…</div></div>}
        {view === 'skill' && selected && <SkillDetail
          skill={selected} categories={categories} tags={tags} busy={busy}
          onBack={() => go('overview')}
          onRefresh={async () => { const next = await api.get(`/api/app/skills/${selected.id}`); setSelected({ ...next, mode: selected.mode || 'detail' }) }}
          onMutate={mutate}
        />}
        {view === 'organize' && <Organize categories={categories} tags={tags} onBack={() => go('overview')} onMutate={mutate} />}
        {view === 'import' && <ImportPanel categories={categories} hasImportRoot={false} onBack={() => go('overview')} onMutate={mutate} onCreated={async id => { await openSkill(id) }} />}
        {view === 'archive' && <ArchivePanel skills={archived} onBack={() => go('overview')} onMutate={mutate} onOpen={openSkill} />}
        {view === 'mcp' && <McpPanel onBack={() => go('overview')} onMutate={mutate} />}
        {view === 'backup' && <BackupPanel onBack={() => go('overview')} onMutate={mutate} />}
      </main>
    </div>
  )
}

function Overview({ skills, categories, tags, loading, refreshing, query, setQuery, category, setCategory, tag, setTag, onSearch, onOpen, onNew, onImport, onOrganize }) {
  const searchRef = useRef(null)
  const shortcut = /Mac|iPhone|iPad|iPod/.test(navigator.platform || navigator.userAgent) ? "⌘K" : "Ctrl K"
  useEffect(() => {
    function focusSearch(event) {
      const target = event.target
      const typing = target instanceof HTMLElement && (target.closest("input, textarea, select, [contenteditable=true]"))
      if ((event.metaKey || event.ctrlKey) && event.key.toLowerCase() === "k" && !typing) {
        event.preventDefault()
        searchRef.current?.focus()
      }
    }
    window.addEventListener("keydown", focusSearch)
    return () => window.removeEventListener("keydown", focusSearch)
  }, [])
  return <div className="page">
    <section className="hero-row">
      <div><h1>我的 Skill 库</h1><p className="subtitle">把值得复用的能力集中收好，随时查找、下载或分享。</p></div>
      <div className="hero-actions"><button type="button" className="btn secondary" onClick={onImport}><Import size={16} aria-hidden="true" /> 导入 Skill</button><button type="button" className="btn primary" onClick={onNew}><Plus size={17} aria-hidden="true" /> 新建 Skill</button></div>
    </section>
    <section className="toolbar">
      <form className="searchbox" role="search" onSubmit={onSearch}><Search size={17} aria-hidden="true" /><input ref={searchRef} value={query} onChange={e => setQuery(e.target.value)} placeholder="搜索名称、简介、标签、正文或附件名…" aria-label="搜索 Skill" /><kbd aria-hidden="true">{shortcut}</kbd></form>
      <select aria-label="筛选主分类" value={category} onChange={e => setCategory(e.target.value)}><option value="">全部分类</option>{categories.filter(c => c.active).map(c => <option key={c.id} value={c.name}>{c.name}</option>)}</select>
      <select aria-label="筛选标签" value={tag} onChange={e => setTag(e.target.value)}><option value="">全部标签</option>{tags.filter(t => t.active).map(t => <option key={t.id} value={t.name}>{t.name}</option>)}</select>
      <button type="button" className="btn secondary compact" onClick={onOrganize}><FolderTree size={15} aria-hidden="true" /> 分类与标签</button>
      {refreshing && <span className="refresh-flag" role="status">更新中…</span>}
    </section>
    {loading ? <div className="empty" aria-busy="true"><div className="spinner" aria-hidden="true" /><strong>正在加载你的 Skill…</strong></div> : skills.length === 0 ? <div className="empty"><div className="empty-icon"><BookOpen size={25} aria-hidden="true" /></div><h3>还没有匹配的 Skill</h3><p>创建第一个 Skill，或导入 ZIP、本地目录和公开 GitHub 仓库。</p><button type="button" className="btn primary" onClick={onNew}><Plus size={16} aria-hidden="true" /> 新建 Skill</button></div> : <div className="skill-grid" aria-busy={refreshing}>
      {skills.map(skill => <SkillCard key={skill.id} skill={skill} onOpen={() => onOpen(skill.id)} />)}
    </div>}
  </div>
}

function SkillCard({ skill, onOpen }) {
  function openFromKeyboard(event) { if (event.key === 'Enter' || event.key === ' ') { event.preventDefault(); onOpen() } }
  return <article className="skill-card" role="button" tabIndex="0" aria-label={`打开 ${skill.name}`} onClick={onOpen} onKeyDown={openFromKeyboard}>
    <div className="card-top"><div className="skill-glyph"><FileText size={20} aria-hidden="true" /></div><span className="category-chip">{skill.category}</span><span className="ghost-icon" aria-hidden="true"><ChevronRight size={18} /></span></div>
    <h3>{skill.name}</h3><p>{skill.summary}</p>
    <div className="tag-list">{skill.tags?.slice(0, 3).map(tag => <span key={tag}><Tag size={12} />{tag}</span>)}{skill.tags?.length > 3 && <span className="more-tags">+{skill.tags.length - 3}</span>}</div>
    <div className="card-foot"><span><Clock size={13} /> v{skill.version}</span><span className="source-label">{skill.source === 'web' ? '网页创建' : skill.source}</span></div>
  </article>
}

function SkillDetail({ skill, categories, tags, busy, onBack, onRefresh, onMutate }) {
  const [tab, setTab] = useState('overview')
  const [editing, setEditing] = useState(false)
  const [expanded, setExpanded] = useState(false)
  const [preview, setPreview] = useState(null)
  const [shares, setShares] = useState(null)
  const [versions, setVersions] = useState(null)
  const [newShare, setNewShare] = useState({ version: skill.version, expires_in: '7d' })
  const [createdLink, setCreatedLink] = useState('')

  async function loadShares() { const result = await api.get(`/api/app/skills/${skill.id}/shares`); setShares(result) }
  async function loadVersions() { const result = await api.get(`/api/app/skills/${skill.id}/versions`); setVersions(result.versions || []) }
  useEffect(() => { if (tab === 'shares') { loadShares(); loadVersions() } if (tab === 'versions') loadVersions() }, [tab, skill.id])

  async function saveEdit(data) {
    await onMutate(() => api.send(`/api/app/skills/${skill.id}`, 'PUT', {
      ...data, expectedVersion: skill.version, expectedRevision: skill.revision,
    }), '已保存新版本')
    setEditing(false)
    await onRefresh()
  }
  async function archive() { await onMutate(() => api.send(`/api/app/skills/${skill.id}/archive`, 'POST', { expectedRevision: skill.revision }), 'Skill 已归档'); onBack() }
  async function addTags(names) { await onMutate(() => api.send(`/api/app/skills/${skill.id}/tags`, 'PUT', { tags: names }), '标签已更新'); await onRefresh() }
  async function move(category) { await onMutate(() => api.send(`/api/app/skills/${skill.id}/move`, 'PUT', { category }), '分类已更新'); await onRefresh() }
  async function createShare() { const result = await onMutate(() => api.send(`/api/app/skills/${skill.id}/shares`, 'POST', newShare), '分享链接已创建'); setCreatedLink(result.url); await loadShares() }
  async function revoke(id) { await onMutate(() => api.send(`/api/app/skills/${skill.id}/shares/${id}/revoke`, 'POST', {}), '分享链接已撤销'); await loadShares() }

  if (editing) return <div className="page"><SkillForm categories={categories} initial={skill} busy={busy} onCancel={() => setEditing(false)} onSubmit={saveEdit} title={`编辑 ${skill.name}`} /></div>

  return <div className="page detail-page">
    <div className="detail-heading"><div className="detail-icon"><FileText size={25} /></div><div><div className="detail-kicker"><span className="category-chip">{skill.category}</span><span>v{skill.version}</span><span>revision {skill.revision}</span></div><h1>{skill.name}</h1><p>{skill.summary}</p></div><div className="detail-actions"><button type="button" className="btn primary" onClick={() => setEditing(true)}><Settings2 size={16} aria-hidden="true" /> 编辑</button></div></div>
    <div className="detail-tabs" role="tablist">{[['overview','概览'],['versions','版本历史'],['files','附件'],['shares','分享']].map(([key,label]) => <button type="button" key={key} role="tab" aria-selected={tab===key} className={tab===key?'active':''} onClick={() => setTab(key)}>{label}</button>)}</div>
    {tab === 'overview' && <div className="detail-columns">
      <section className="panel readme"><div className="panel-head"><h2><BookOpen size={17} /> 使用说明</h2><span className="safe-label"><ShieldCheck size={14} /> 安全预览</span></div><MarkdownPreview markdown={skill.markdown} /></section>
      <aside className="detail-side"><section className="panel"><h3>归属</h3><label>主分类<select value={skill.category} onChange={e => move(e.target.value)}>{categories.filter(c => c.active).map(c => <option key={c.id} value={c.name}>{c.name}</option>)}</select></label><div className="field-label" id="skill-tags-label">标签</div><TagEditor allTags={tags} selected={skill.tags || []} onSave={addTags} labelledBy="skill-tags-label" /></section><section className="panel"><h3>来源信息</h3><InfoRow label="创建方式" value={skill.source === 'web' ? '网页创建' : skill.source} />{skill.sourceRepository && <InfoRow label="仓库" value={skill.sourceRepository} />}<InfoRow label="当前版本" value={`v${skill.version}`} /><a className="btn secondary full" href={`/skills/${skill.id}/download`}><Download size={15} /> 下载规范 ZIP</a></section><section className="panel danger-panel"><h3>危险区域</h3><p>归档后 Skill 会从日常列表中隐藏，之后可在归档页面恢复。</p><button type="button" className="btn danger-soft" disabled={busy} onClick={archive}><Archive size={15} aria-hidden="true" /> 归档此 Skill</button></section></aside>
    </div>}
    {tab === 'versions' && <section className="panel"><div className="panel-head"><h2>版本历史</h2><span>保留每一次变更</span></div>{versions ? <VersionTable versions={versions} skillId={skill.id} onRefresh={async () => { await loadVersions(); await onRefresh() }} /> : <div className="loading-line">加载版本…</div>}</section>}
    {tab === 'files' && <FileBrowser skillId={skill.id} version={skill.version} onPreview={setPreview} />}
    {tab === 'shares' && <SharesPanel shares={shares} versions={versions} skill={skill} newShare={newShare} setNewShare={setNewShare} createdLink={createdLink} onCreate={createShare} onRevoke={revoke} />}
    {preview && <PreviewModal preview={preview} onClose={() => setPreview(null)} />}
  </div>
}

function InfoRow({ label, value }) { return <div className="info-row"><span>{label}</span><strong>{value}</strong></div> }

function MarkdownPreview({ markdown }) {
  const blocks = useMemo(() => parseMarkdown(markdown || ''), [markdown])
  return <article className="markdown">{blocks.map((b, i) => {
    if (b.type === 'heading') return React.createElement(b.level === 1 ? 'h2' : 'h3', { key: i }, b.text)
    if (b.type === 'code') return <pre key={i}><code>{b.text}</code></pre>
    if (b.type === 'list') return <ul key={i}>{b.items.map((item, j) => <li key={j}>{item}</li>)}</ul>
    if (b.type === 'quote') return <blockquote key={i}>{b.text}</blockquote>
    return <p key={i}>{b.text}</p>
  })}</article>
}

function parseMarkdown(source) {
  const lines = source.replace(/\r\n/g, '\n').split('\n')
  const out = []
  let code = null
  let list = null
  for (const line of lines) {
    if (line.startsWith('```')) {
      if (code) { out.push({ type: 'code', text: code.join('\n') }); code = null } else { if (list) { out.push(list); list = null } code = [] }
      continue
    }
    if (code) { code.push(line); continue }
    const heading = line.match(/^(#{1,2})\s+(.*)$/)
    if (heading) { if (list) { out.push(list); list = null } out.push({ type: 'heading', level: heading[1].length, text: stripMarkdown(heading[2]) }); continue }
    if (/^\s*[-*]\s+/.test(line)) { if (!list) list = { type: 'list', items: [] }; list.items.push(stripMarkdown(line.replace(/^\s*[-*]\s+/, ''))); continue }
    if (list) { out.push(list); list = null }
    if (line.startsWith('> ')) { out.push({ type: 'quote', text: stripMarkdown(line.slice(2)) }); continue }
    if (line.trim()) out.push({ type: 'paragraph', text: stripMarkdown(line) })
  }
  if (list) out.push(list)
  if (code) out.push({ type: 'code', text: code.join('\n') })
  return out
}

function stripMarkdown(value) { return value.replace(/\*\*(.+?)\*\*/g, '$1').replace(/`([^`]+)`/g, '$1') }

function SkillForm({ categories, initial, onCancel, onSubmit, busy, title }) {
  const [form, setForm] = useState({ name: initial?.name || '', summary: initial?.summary || '', category: initial?.category || categories.find(c => c.active)?.name || '', markdown: initial?.markdown || '# 新 Skill\n\n在这里写下你的 Skill 说明与操作步骤。\n' })
  const set = (key, value) => setForm(v => ({ ...v, [key]: value }))
  return <section className="panel form-panel"><div className="panel-head"><div><h2>{title || '新建 Skill'}</h2><span>一个清晰的说明，让能力可以复用。</span></div><button type="button" className="icon-btn" aria-label="关闭表单" onClick={onCancel}><X size={19} aria-hidden="true" /></button></div>
    <form className="skill-form" onSubmit={e => { e.preventDefault(); onSubmit(form) }}>
      <div className="form-row"><label>名称<input value={form.name} maxLength={120} required onChange={e => set('name', e.target.value)} placeholder="例如：SQL 审查助手" /></label><label>主分类<select value={form.category} required onChange={e => set('category', e.target.value)}><option value="">选择主分类</option>{categories.filter(c => c.active || c.name === initial?.category).map(c => <option key={c.id} value={c.name}>{c.name}</option>)}</select></label></div>
      <label>简介<textarea rows="2" maxLength={500} required value={form.summary} onChange={e => set('summary', e.target.value)} placeholder="用一句话说明它的用途和适用场景。" /></label>
      <label className="editor-label"><span>SKILL.md</span><small>支持 Markdown、标题、列表和代码块</small><textarea className="markdown-editor" required value={form.markdown} onChange={e => set('markdown', e.target.value)} /></label>
      <div className="form-footer"><button type="button" className="btn secondary" onClick={onCancel}>取消</button><button className="btn primary" disabled={busy}><Check size={16} /> {busy ? '保存中…' : '保存 Skill'}</button></div>
    </form>
  </section>
}

function TagEditor({ allTags, selected, onSave, labelledBy }) {
  const [values, setValues] = useState(selected || [])
  const [input, setInput] = useState('')
  const options = allTags.filter(t => t.active && !values.includes(t.name))
  function add(value) { const name = value.trim(); if (name && !values.includes(name)) setValues(v => [...v, name]); setInput('') }
  return <div className="tag-editor" role="group" aria-labelledby={labelledBy}><div className="selected-tags">{values.map(v => <span key={v}>{v}<button type="button" aria-label={`移除标签 ${v}`} onClick={() => setValues(vs => vs.filter(x => x !== v))}><X size={12} aria-hidden="true" /></button></span>)}</div><div className="tag-input"><input value={input} aria-label="新标签名称" onChange={e => setInput(e.target.value)} onKeyDown={e => { if (e.key === 'Enter') { e.preventDefault(); add(input) } }} placeholder="输入标签后回车" /><button type="button" aria-label="添加标签" onClick={() => add(input)}><Plus size={14} aria-hidden="true" /></button></div>{options.length > 0 && <div className="tag-suggestions">{options.slice(0, 8).map(t => <button type="button" key={t.id} onClick={() => add(t.name)}>{t.name}</button>)}</div>}<button type="button" className="btn secondary compact full" onClick={() => onSave(values)}>保存标签</button></div>
}

function VersionTable({ versions, skillId, onRefresh }) {
  const [compare, setCompare] = useState({ from: versions.at(-1)?.number || 1, to: versions[0]?.number || 1 })
  const [diff, setDiff] = useState(null)
  async function loadDiff() { setDiff(await api.get(`/api/app/skills/${skillId}/compare?from=${compare.from}&to=${compare.to}`)) }
  return <><div className="versions-layout"><div className="version-list">{versions.map(v => <div key={v.number} className="version-row"><div className="version-number">v{v.number}</div><div><strong>{v.restoredFrom ? `恢复自 v${v.restoredFrom}` : sourceName(v.source)}</strong><span>{v.createdAt} · {v.markdown.length} 字符</span></div><button className="btn secondary compact" onClick={async () => { await api.send(`/api/app/skills/${skillId}/restore`, 'POST', { sourceVersion: v.number, expectedVersion: versions[0].number }); await onRefresh() }}>恢复此版本</button></div>)}</div><div className="compare-box"><h3>版本比较</h3><div className="compare-selects"><select value={compare.from} onChange={e => setCompare({ ...compare, from: Number(e.target.value) })}>{versions.map(v => <option key={v.number} value={v.number}>v{v.number}</option>)}</select><span>→</span><select value={compare.to} onChange={e => setCompare({ ...compare, to: Number(e.target.value) })}>{versions.map(v => <option key={v.number} value={v.number}>v{v.number}</option>)}</select><button className="btn secondary compact" onClick={loadDiff}>比较</button></div>{diff && <pre className="diff">{diff.diff}</pre>}</div></div></>
}

function sourceName(source) { if (source === 'web') return '网页创建'; if (source === 'github') return 'GitHub 导入'; if (source === 'zip') return 'ZIP 导入'; if (source === 'directory') return '目录导入'; return source || '导入' }

function FileBrowser({ skillId, version, onPreview }) {
  const [files, setFiles] = useState(null)
  useEffect(() => { api.get(`/api/app/skills/${skillId}/versions/${version}/files`).then(setFiles).catch(() => setFiles({ files: [] })) }, [skillId, version])
  return <section className="panel"><div className="panel-head"><h2>附件</h2><span>{files ? `${files.files.length} 个文件` : '加载中…'}</span></div><div className="file-list">{files?.files?.map(file => <button key={file.path} className="file-row" onClick={() => onPreview({ ...file, skillId, version })}><div className="file-type">{file.previewable ? <FileText size={17} /> : <Archive size={17} />}</div><div><strong>{file.path}</strong><span>{file.size} bytes</span></div><ChevronRight size={16} /></button>)}</div>{files && files.files.length === 0 && <div className="empty small"><p>这个版本还没有额外附件。</p></div>}</section>
}

function useDialogFocus(containerRef, onClose) {
  const closeRef = useRef(onClose)
  closeRef.current = onClose
  useEffect(() => {
    const previous = document.activeElement
    const root = document.getElementById('root')
    if (root && 'inert' in root) root.inert = true
    const node = containerRef.current
    const getFocusable = () => Array.from(node ? node.querySelectorAll('button:not([disabled]), a[href], input:not([disabled]), select:not([disabled]), textarea:not([disabled]), [tabindex]:not([tabindex="-1"])') : [])
    const frame = requestAnimationFrame(() => { const items = getFocusable(); (items[0] || node)?.focus() })
    function onKeyDown(event) {
      if (event.key === 'Escape') { event.stopPropagation(); closeRef.current?.(); return }
      if (event.key !== 'Tab') return
      const items = getFocusable()
      if (items.length === 0) { event.preventDefault(); return }
      const first = items[0]
      const last = items[items.length - 1]
      if (event.shiftKey && document.activeElement === first) { event.preventDefault(); last.focus() }
      else if (!event.shiftKey && document.activeElement === last) { event.preventDefault(); first.focus() }
    }
    document.addEventListener('keydown', onKeyDown)
    return () => {
      cancelAnimationFrame(frame)
      document.removeEventListener('keydown', onKeyDown)
      if (root && 'inert' in root) root.inert = false
      if (previous instanceof HTMLElement) previous.focus()
    }
  }, [])
}

function ConfirmDialog({ title, message, confirmLabel = '确认', busy = false, onConfirm, onCancel }) {
  const dialogRef = useRef(null)
  useDialogFocus(dialogRef, onCancel)
  return createPortal(
    <div className="modal-backdrop" role="presentation" onClick={onCancel}>
      <div ref={dialogRef} className="modal confirm-dialog" role="alertdialog" aria-modal="true" aria-labelledby="confirm-title" aria-describedby="confirm-desc" tabIndex="-1" onClick={e => e.stopPropagation()}>
        <h2 id="confirm-title">{title}</h2>
        <p id="confirm-desc" className="confirm-message">{message}</p>
        <div className="confirm-actions">
          <button type="button" className="btn secondary" onClick={onCancel}>取消</button>
          <button type="button" className="btn danger" disabled={busy} onClick={onConfirm}>{confirmLabel}</button>
        </div>
      </div>
    </div>,
    document.body,
  )
}

function PreviewModal({ preview, onClose }) {
  const [data, setData] = useState(null)
  const dialogRef = useRef(null)
  useEffect(() => { api.get(`/api/app/skills/${preview.skillId}/versions/${preview.version}/files/${encodeURIComponent(preview.path)}`).then(setData) }, [preview])
  useDialogFocus(dialogRef, onClose)
  return createPortal(
    <div className="modal-backdrop" role="presentation" onClick={onClose}>
      <div ref={dialogRef} className="modal" role="dialog" aria-modal="true" aria-labelledby="preview-title" tabIndex="-1" onClick={e => e.stopPropagation()}>
        <div className="panel-head"><h2 id="preview-title">{preview.path}</h2><button type="button" className="icon-btn" aria-label="关闭预览" onClick={onClose}><X size={19} aria-hidden="true" /></button></div>
        {!data ? <div className="loading-line">加载预览…</div> : data.kind === 'image' ? <img className="attachment-image" src={data.dataUrl} alt={preview.path} /> : data.kind === 'text' ? <pre className="file-preview">{data.text}</pre> : <div className="empty small"><p>此文件类型不支持预览，可以下载完整 ZIP 查看。</p></div>}
      </div>
    </div>,
    document.body,
  )
}

function SharesPanel({ shares, versions, skill, newShare, setNewShare, createdLink, onCreate, onRevoke }) {
  return <section className="panel"><div className="panel-head"><h2>分享链接</h2><span>只读 · 固定版本 · 可撤销</span></div><p className="panel-lead">创建一个只读安装链接。收到链接的人和 Agent 无需登录主站即可查看说明并下载指定版本。</p><div className="share-create"><label>分享版本<select value={newShare.version} onChange={e => setNewShare({ ...newShare, version: Number(e.target.value) })}>{versions ? versions.map(v => <option key={v.number} value={v.number}>v{v.number}</option>) : <option value={skill.version}>v{skill.version}</option>}</select></label><label>有效期<select value={newShare.expires_in} onChange={e => setNewShare({ ...newShare, expires_in: e.target.value })}><option value="1d">1 天</option><option value="7d">7 天</option><option value="30d">30 天</option><option value="90d">90 天</option></select></label><button className="btn primary" onClick={onCreate}><Link2 size={16} /> 创建分享</button></div>{createdLink && <div className="created-link"><CircleCheck size={16} /><div><strong>链接已创建</strong><code>{createdLink}</code></div><button type="button" className="icon-btn" aria-label="复制分享链接" onClick={() => navigator.clipboard?.writeText(createdLink)}><Copy size={16} aria-hidden="true" /></button></div>}<div className="share-list">{shares?.links?.map(link => <div className="share-row" key={link.id}><div><strong>v{link.version}</strong><span>到期 {link.expiresAt}</span></div><span className={link.revokedAt ? 'state revoked' : 'state active'}>{link.revokedAt ? '已撤销' : '生效中'}</span>{!link.revokedAt && <button className="btn danger-soft compact" onClick={() => onRevoke(link.id)}>撤销</button>}</div>)}{shares && shares.links.length === 0 && <div className="empty small"><p>还没有分享链接。</p></div>}</div></section>
}

function Organize({ categories, tags, onBack, onMutate }) {
  const [categoryName, setCategoryName] = useState('')
  const [tagName, setTagName] = useState('')
  return <div className="page"><div className="section-heading"><div><h1>分类与标签</h1><p className="subtitle">让每一份 Skill 都处在清晰、可找到的位置。</p></div><button className="btn secondary" onClick={onBack}><ArrowLeft size={16} /> 返回库</button></div><div className="organize-grid"><section className="panel"><div className="panel-head"><h2><FolderTree size={18} /> 主分类</h2><span>{categories.filter(c => c.active).length} 个启用</span></div><form className="inline-create" onSubmit={async e => { e.preventDefault(); if (categoryName.trim()) await onMutate(() => api.send('/api/app/categories', 'POST', { name: categoryName }), '分类已创建'); setCategoryName('') }}><input value={categoryName} aria-label="新分类名称" onChange={e => setCategoryName(e.target.value)} placeholder="新分类名称" /><button className="btn primary compact"><Plus size={15} /> 添加</button></form><div className="manage-list">{categories.map(c => <div key={c.id} className="manage-row"><span className={c.active ? '' : 'disabled'}>{c.name}</span><span className="state">{c.active ? '启用' : '已停用'}</span>{c.active && <button className="btn secondary compact" onClick={() => onMutate(() => api.send(`/api/app/categories/stop`, 'POST', { name: c.name }), '分类已停用')}>停用</button>}</div>)}</div></section><section className="panel"><div className="panel-head"><h2><Tag size={18} /> 标签</h2><span>{tags.filter(t => t.active).length} 个启用</span></div><form className="inline-create" onSubmit={async e => { e.preventDefault(); if (tagName.trim()) await onMutate(() => api.send('/api/app/tags', 'POST', { name: tagName }), '标签已创建'); setTagName('') }}><input value={tagName} aria-label="新标签名称" onChange={e => setTagName(e.target.value)} placeholder="新标签名称" /><button className="btn primary compact"><Plus size={15} /> 添加</button></form><div className="manage-list">{tags.map(t => <div key={t.id} className="manage-row"><span className={t.active ? '' : 'disabled'}>{t.name}</span><span className="state">{t.active ? '启用' : '已停用'}</span>{t.active && <button className="btn secondary compact" onClick={() => onMutate(() => api.send('/api/app/tags/stop', 'POST', { name: t.name }), '标签已停用')}>停用</button>}</div>)}</div></section></div></div>
}

function ImportPanel({ categories, onBack, onMutate, onCreated }) {
  const [kind, setKind] = useState('zip')
  const [archive, setArchive] = useState(null)
  const [githubUrl, setGithubUrl] = useState('')
  const [directory, setDirectory] = useState('.')
  const [scan, setScan] = useState(null)
  const [selected, setSelected] = useState('')
  const [form, setForm] = useState({ name: '', summary: '', category: categories.find(c => c.active)?.name || '其他', mode: 'new' })
  const [duplicate, setDuplicate] = useState(null)
  async function scanSource(e) { e.preventDefault(); const data = new FormData(); if (kind === 'zip') { if (!archive) return; data.append('archive', archive) } else if (kind === 'github') data.append('github_url', githubUrl); else data.append('directory', directory); const result = await onMutate(() => api.send('/api/app/import/scan', 'POST', data)); setScan(result); setSelected(result.candidates[0]?.root || '') }
  return <div className="page"><div className="section-heading"><div><h1>导入 Skill</h1><p className="subtitle">先扫描候选，再选择真正要收进仓库的内容。</p></div><button className="btn secondary" onClick={onBack}><ArrowLeft size={16} /> 返回库</button></div><div className="import-layout"><section className="panel import-source"><h2>选择来源</h2><div className="segmented"><button className={kind === 'zip' ? 'active' : ''} onClick={() => setKind('zip')}><Upload size={15} /> ZIP 包</button><button className={kind === 'github' ? 'active' : ''} onClick={() => setKind('github')}><ExternalLink size={15} /> 公开 GitHub</button><button className={kind === 'directory' ? 'active' : ''} onClick={() => setKind('directory')}><FolderTree size={15} /> 本地目录</button></div><form className={`import-source-form kind-${kind}`} onSubmit={scanSource}>{kind === 'zip' ? <label className="dropzone"><Upload size={25} /><strong>{archive ? archive.name : '选择 ZIP 文件'}</strong><span>支持包含多个 SKILL.md 候选的压缩包</span><input type="file" accept=".zip,application/zip" onChange={e => setArchive(e.target.files[0])} /></label> : kind === 'github' ? <label className="source-field"><span className="source-label"><ExternalLink size={14} aria-hidden="true" />公开 GitHub 仓库或目录地址</span><span className="source-input"><input id="github-import-url" type="url" value={githubUrl} onChange={e => setGithubUrl(e.target.value)} placeholder="https://github.com/owner/repo" autoComplete="url" spellCheck="false" required /><span className="source-input-hint">支持仓库根目录或 tree 子目录</span></span></label> : <label className="source-field"><span className="source-label"><FolderTree size={14} aria-hidden="true" />导入根目录下的相对目录</span><span className="source-input"><input id="local-import-directory" type="text" value={directory} onChange={e => setDirectory(e.target.value)} placeholder="./skills" autoComplete="off" spellCheck="false" /></span><small className="source-help">部署时通过 <code>SKILLS_IMPORT_ROOT</code> 允许一个受控根目录。</small></label>}<button className="btn primary full" type="submit"><Search size={16} /> 扫描候选</button></form><p className="hint"><ShieldCheck size={14} /> 不会执行包内脚本，并自动检查大小、路径和符号链接。</p></section><section className="panel import-result"><h2>候选 Skill</h2>{!scan ? <div className="empty small"><p>扫描后会在这里列出找到的 Skill。</p></div> : <><div className="candidate-list">{scan.candidates.map(c => <button key={c.root} className={selected === c.root ? 'selected' : ''} onClick={() => { setSelected(c.root); setForm(v => ({ ...v, name: c.name, summary: c.summary })); setDuplicate(null) }}><div className="skill-glyph"><FileText size={18} /></div><div><strong>{c.name}</strong><span>{c.root || '根目录'} · {c.files.length} 个文件</span></div>{selected === c.root && <Check size={17} />}</button>)}</div>{selected && <form className="skill-form import-confirm" onSubmit={async e => { e.preventDefault(); const data = new FormData(); data.append('scan', scan.scanId); data.append('candidate', selected); data.append('name', form.name); data.append('summary', form.summary); data.append('category', form.category); data.append('mode', form.mode); if (duplicate?.existing) data.append('existing', duplicate.existing); const result = await onMutate(() => api.send('/api/app/import', 'POST', data)); if (result.duplicate) { setDuplicate(result); return } await onCreated(result.id) }}><div className="form-row"><label>名称<input value={form.name} onChange={e => setForm({ ...form, name: e.target.value })} required /></label><label>主分类<select value={form.category} onChange={e => setForm({ ...form, category: e.target.value })}>{categories.filter(c => c.active).map(c => <option key={c.id} value={c.name}>{c.name}</option>)}</select></label></div><label>简介<textarea rows="2" value={form.summary} onChange={e => setForm({ ...form, summary: e.target.value })} /></label>{duplicate && <div className="duplicate-choice"><strong>发现同名 Skill</strong><span>请选择创建独立条目，或把这次内容追加为新版本。</span><select value={duplicate.existing || ''} onChange={e => { const existing = e.target.value; setDuplicate({ ...duplicate, existing }); setForm({ ...form, mode: existing ? 'version' : 'new' }) }}><option value="">新增为独立 Skill</option>{duplicate.matches.map(m => <option key={m.id} value={m.id}>追加到 {m.name}（v{m.version}）</option>)}</select></div>}<button className="btn primary"><Check size={16} /> {duplicate ? '确认导入方式' : '确认导入'}</button></form>}</>}</section></div></div>
}

function ArchivePanel({ skills, onBack, onMutate, onOpen }) {
  const [pending, setPending] = useState(null)
  const [busy, setBusy] = useState(false)
  async function confirmDelete() {
    if (!pending) return
    setBusy(true)
    try {
      await onMutate(() => api.send(`/api/app/archive/${pending.id}/delete`, 'POST', { confirm: 'DELETE' }), '已永久删除')
      setPending(null)
    } catch { /* 错误提示由 onMutate 统一处理 */ } finally { setBusy(false) }
  }
  return <div className="page">
    <div className="section-heading"><div><h1>归档</h1><p className="subtitle">暂时收起，不占日常空间；内容仍然安全保留。</p></div><button type="button" className="btn secondary" onClick={onBack}><ArrowLeft size={16} aria-hidden="true" /> 返回库</button></div>
    {skills.length === 0 ? <div className="empty"><div className="empty-icon"><Archive size={25} aria-hidden="true" /></div><h3>归档是空的</h3><p>被归档的 Skill 会出现在这里。</p></div> : <div className="archive-list">
      {skills.map(s => <div className="archive-row" key={s.id}>
        <div className="skill-glyph"><FileText size={19} aria-hidden="true" /></div>
        <div><strong>{s.name}</strong><span>{s.summary}</span></div>
        <span className="category-chip">{s.category}</span>
        <button type="button" className="btn secondary compact" onClick={() => onMutate(() => api.send(`/api/app/archive/${s.id}/unarchive`, 'POST', {}), '已取消归档')}>恢复</button>
        <button type="button" className="btn danger-soft compact" onClick={() => setPending(s)}><Trash2 size={14} aria-hidden="true" /> 删除</button>
      </div>)}
    </div>}
    {pending && <ConfirmDialog
      title={`永久删除「${pending.name}」？`}
      message="此操作会清除该 Skill 的全部版本、附件与分享链接，且无法恢复。"
      confirmLabel={busy ? '删除中…' : '永久删除'}
      busy={busy}
      onConfirm={confirmDelete}
      onCancel={() => setPending(null)}
    />}
  </div>
}

function BackupPanel({ onBack, onMutate }) {
  const [password, setPassword] = useState('')
  const [file, setFile] = useState(null)
  const [restorePassword, setRestorePassword] = useState('')
  const [confirm, setConfirm] = useState(false)
  const [working, setWorking] = useState(false)
  async function exportBackup() { setWorking(true); try { const data = await api.send('/api/app/backup/export', 'POST', { password }); const bytes = Uint8Array.from(atob(data.archive), c => c.charCodeAt(0)); const url = URL.createObjectURL(new Blob([bytes], { type: 'application/zip' })); const a = document.createElement('a'); a.href = url; a.download = 'private-skill-hub-backup.zip'; a.click(); URL.revokeObjectURL(url) } finally { setWorking(false) } }
  async function restore(e) { e.preventDefault(); if (!file || !confirm) return; const data = new FormData(); data.append('backup', file); data.append('password', restorePassword); data.append('confirm', 'restore'); setWorking(true); try { await onMutate(() => api.send('/api/app/backup/restore', 'POST', data), '备份已恢复'); setFile(null); setConfirm(false) } finally { setWorking(false) } }
  return <div className="page"><div className="section-heading"><div><h1>备份与恢复</h1><p className="subtitle">把整个仓库握在自己手里。</p></div><button className="btn secondary" onClick={onBack}><ArrowLeft size={16} /> 返回库</button></div><div className="backup-grid"><section className="panel"><div className="panel-head"><h2><ShieldCheck size={18} /> 导出备份</h2><span>包含全部内容与历史</span></div><p className="panel-lead">下载完整备份包。可设置独立备份密码进行 AES-256-GCM 加密，密码丢失将无法恢复备份。</p><label>备份密码（可选）<input type="password" value={password} onChange={e => setPassword(e.target.value)} placeholder="留空则导出普通 ZIP" /></label><button className="btn primary full" onClick={exportBackup} disabled={working}><Download size={16} /> {working ? '处理中…' : '下载完整备份'}</button></section><section className="panel"><div className="panel-head"><h2><Upload size={18} /> 从备份恢复</h2><span>整库替换</span></div><p className="panel-lead warning-text">恢复会替换当前 Skill、版本、分类、标签和来源信息，并移除全部当前分享链接。登录状态和部署配置不会改变。</p><form className="skill-form" onSubmit={restore}><label>备份 ZIP<input type="file" accept=".zip,application/zip" onChange={e => setFile(e.target.files[0])} required /></label><label>备份密码（若有）<input type="password" value={restorePassword} onChange={e => setRestorePassword(e.target.value)} /></label><label className="check-label"><input type="checkbox" checked={confirm} onChange={e => setConfirm(e.target.checked)} /> 我已了解这会替换当前资料库</label><button className="btn danger full" disabled={!confirm || !file || working}><Upload size={16} /> 整库恢复</button></form></section></div></div>
}

const mcpToolGroups = [
  ['发现与阅读', ['list_skills', 'get_skill', 'list_skill_versions', 'get_skill_version', 'compare_skill_versions']],
  ['创建与维护', ['create_skill', 'update_skill', 'restore_skill_version']],
  ['分类与标签', ['list_categories', 'create_category', 'stop_category', 'move_skill_category', 'list_tags', 'create_tag', 'stop_tag', 'assign_skill_tags']],
  ['状态管理', ['archive_skill', 'unarchive_skill']],
]

function mcpDate(value) {
  if (!value) return '尚未使用'
  const parsed = new Date(value)
  if (Number.isNaN(parsed.getTime())) return value
  return parsed.toLocaleString('zh-CN', {hour12: false})
}

function McpPanel({ onBack, onMutate }) {
  const [keys, setKeys] = useState(null)
  const [name, setName] = useState('')
  const [created, setCreated] = useState(null)
  const [copied, setCopied] = useState('')
  const [showExample, setShowExample] = useState(false)
  const [revokeTarget, setRevokeTarget] = useState(null)
  const [revoking, setRevoking] = useState(false)
  const endpoint = `${location.origin}/mcp`
  const exampleConfig = JSON.stringify({
    mcpServers: {
      'skill-vault': {type: 'http', url: endpoint, headers: {Authorization: 'Bearer <YOUR_MCP_KEY>'}}
    }
  }, null, 2)

  async function loadKeys() {
    try {
      const result = await api.get('/api/app/mcp/keys')
      setKeys(result.keys || [])
    } catch (err) { setKeys([]) }
  }
  useEffect(() => { loadKeys() }, [])

  async function createKey(e) {
    e.preventDefault()
    const trimmed = name.trim()
    if (!trimmed) return
    const result = await onMutate(() => api.send('/api/app/mcp/keys', 'POST', {name: trimmed}), 'MCP Key 已创建')
    setCreated(result)
    setName('')
    await loadKeys()
  }

  async function confirmRevoke() {
    if (!revokeTarget) return
    const key = revokeTarget
    setRevoking(true)
    try {
      await onMutate(() => api.send(`/api/app/mcp/keys/${key.id}/revoke`, 'POST', {}), 'MCP Key 已撤销')
      if (created?.id === key.id) setCreated(null)
      setRevokeTarget(null)
      await loadKeys()
    } catch { /* 错误提示由 onMutate 统一处理 */ } finally { setRevoking(false) }
  }

  async function copy(value, marker) {
    try { await navigator.clipboard.writeText(value); setCopied(marker); setTimeout(() => setCopied(''), 1600) } catch { setCopied('failed') }
  }

  return <div className="page mcp-page">
    <div className="section-heading">
      <div><h1>MCP 接入</h1><p className="subtitle">让受信任的 Agent 经同一个 HTTPS 入口维护你的 Skill 库；每个 Key 独立命名、可单独撤销。</p></div>
      <button className="btn secondary" onClick={onBack}><ArrowLeft size={16} aria-hidden="true" /> 返回库</button>
    </div>

    <div className="mcp-grid">
      <section className="panel mcp-endpoint-panel">
        <div className="panel-head"><h2><Plug size={18} aria-hidden="true" /> MCP 端点</h2><span className="mcp-proto">Streamable HTTP · 无状态 · POST</span></div>
        <div className="mcp-endpoint"><code>{endpoint}</code><button type="button" className="btn secondary compact" onClick={() => copy(endpoint, 'endpoint')}><Copy size={14} aria-hidden="true" /> {copied === 'endpoint' ? '已复制' : '复制'}</button></div>
        <ul className="mcp-facts">
          <li><ShieldCheck size={14} aria-hidden="true" /><span>认证：请求头 <code>Authorization: Bearer mcp_…</code>；不依赖浏览器 Cookie 或 CSRF。</span></li>
          <li><Lock size={14} aria-hidden="true" /><span>生产环境只接受受信任反向代理转发的 HTTPS 请求；本地 HTTP 实例也可用于验收。</span></li>
          <li><FileText size={14} aria-hidden="true" /><span>协议：JSON-RPC 2.0 / MCP <code>2025-06-18</code>（兼容 <code>2025-03-26</code>）；<code>GET /mcp</code> 返回 405。</span></li>
        </ul>
      </section>

      <section className="panel mcp-create-panel">
        <div className="panel-head"><h2><KeyRound size={18} aria-hidden="true" /> 创建 MCP Key</h2><span>{keys ? `${keys.filter(k => !k.revokedAt).length} 个生效中` : '读取中…'}</span></div>
        <p className="panel-lead">给不同的 Agent 分配独立 Key。完整 Key 只在创建后的这一次显示，请立即保存到 Agent 的密钥管理器中。</p>
        <form className="mcp-create-form" onSubmit={createKey}>
          <label htmlFor="mcp-key-name">Key 名称</label>
          <div className="mcp-create-row"><input id="mcp-key-name" value={name} maxLength={80} onChange={e => setName(e.target.value)} placeholder="例如：Codex 桌面端" required /><button className="btn primary" disabled={!name.trim()}><Plus size={16} aria-hidden="true" /> 生成 Key</button></div>
        </form>
        {created && <div className="mcp-created" role="status">
          <div className="mcp-created-head"><CircleCheck size={17} aria-hidden="true" /><strong>“{created.name}” 的 Key 已创建</strong><button type="button" className="icon-btn" aria-label="关闭并清除明文显示" onClick={() => setCreated(null)}><X size={16} aria-hidden="true" /></button></div>
          <code className="mcp-secret">{created.key}</code>
          <div className="mcp-created-foot"><span>此明文不会再次显示。关闭后只保留名称和最近使用时间。</span><button type="button" className="btn secondary compact" onClick={() => copy(created.key, 'secret')}><Copy size={14} aria-hidden="true" /> {copied === 'secret' ? '已复制' : '复制 Key'}</button></div>
        </div>}
      </section>
    </div>

    <section className="panel mcp-keys-panel">
      <div className="panel-head"><h2><KeyRound size={18} aria-hidden="true" /> 已有的 Key</h2><span>只保存哈希，不写入备份和日志</span></div>
      {!keys ? <div className="loading-line">正在读取 MCP Key…</div> : keys.length === 0 ? <div className="empty small"><p>还没有 MCP Key。先创建一个，再把完整 Key 配置到 Agent。</p></div> : <div className="mcp-key-list">
        {keys.map(key => <div className={`mcp-key-row ${key.revokedAt ? 'revoked' : ''}`} key={key.id}>
          <div className="mcp-key-avatar"><KeyRound size={16} aria-hidden="true" /></div>
          <div className="mcp-key-main"><strong>{key.name}</strong><span>创建 {mcpDate(key.createdAt)} · 最近使用 {mcpDate(key.lastUsedAt)}</span></div>
          <span className={key.revokedAt ? 'state revoked' : 'state active'}>{key.revokedAt ? '已撤销' : '生效中'}</span>
          {!key.revokedAt && <button type="button" className="btn danger-soft compact" onClick={() => setRevokeTarget(key)}><Trash2 size={14} aria-hidden="true" /> 撤销</button>}
        </div>)}
      </div>}
    </section>

    <section className="panel mcp-tools-panel">
      <div className="panel-head"><h2><ListFilter size={18} aria-hidden="true" /> Agent 可用的维护工具</h2><span>项目级维护权限 · 不含删除、备份与 Key 管理</span></div>
      <p className="panel-lead">共 {mcpToolGroups.flatMap(group => group[1]).length} 个工具。所有写入（更新、版本恢复、移动分类、分配标签、归档与取消归档）都要求带上读取时的 <code>expectedRevision</code>；<code>update_skill</code> 与版本恢复还要求 <code>expectedVersion</code>。过期会返回冲突，不会静默覆盖。</p>
      <div className="mcp-tool-grid">
        {mcpToolGroups.map(([group, tools]) => <div className="mcp-tool-group" key={group}><h3>{group}</h3><div className="mcp-tool-tags">{tools.map(tool => <code key={tool}>{tool}</code>)}</div></div>)}
      </div>
      <div className="mcp-excluded"><ShieldCheck size={15} aria-hidden="true" /><span>不会通过 MCP 提供：永久删除、密码/部署设置、会话、MCP Key 管理、整库备份恢复与升级操作。</span></div>
    </section>

    <section className="panel mcp-example-panel">
      <div className="panel-head"><h2><FileText size={18} aria-hidden="true" /> 客户端配置示例</h2><button type="button" className="btn secondary compact" onClick={() => setShowExample(v => !v)}>{showExample ? '收起示例' : '展开示例'}</button></div>
      {showExample && <div className="mcp-example"><p className="panel-lead">将 <code>&lt;YOUR_MCP_KEY&gt;</code> 替换成刚创建的一次性 Key。支持 Streamable HTTP 的 MCP 客户端可直接使用：</p><pre>{exampleConfig}</pre><p className="panel-lead">Agent 可先调用 <code>tools/list</code> 发现全部维护工具，再通过 <code>tools/call</code> 使用。</p></div>}
    </section>
    {revokeTarget && <ConfirmDialog
      title={`撤销 MCP Key「${revokeTarget.name}」？`}
      message="使用该 Key 的 Agent 会立即失去访问权限，此操作无法撤销。"
      confirmLabel={revoking ? '撤销中…' : '确认撤销'}
      busy={revoking}
      onConfirm={confirmRevoke}
      onCancel={() => setRevokeTarget(null)}
    />}
  </div>
}

createRoot(document.getElementById('root')).render(<App />)
