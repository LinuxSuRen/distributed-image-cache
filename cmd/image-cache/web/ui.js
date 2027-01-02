(() => {
  const REFRESH_INTERVAL = 5000
  const REQUEST_TIMEOUT = 8000
  const refreshButton = document.querySelector('#refreshButton')
  const saveConfigButton = document.querySelector('#saveConfigButton')
  const connectionState = document.querySelector('#connectionState')
  const healthMessage = document.querySelector('#healthMessage')
  const sectionState = { overview: 'idle', blobs: 'idle', nodes: 'idle', peers: 'idle', config: 'idle' }
  let refreshTimer = null
  let activeRound = null
  let stopped = false
  let saveController = null
  let configDirty = false

  const api = async (path, signal, options = {}) => {
    try {
      const response = await fetch(path, { ...options, signal, headers: { Accept: 'application/json', ...(options.headers || {}) } })
      const body = await response.json().catch(() => ({}))
      if (!response.ok) throw new Error(body.error?.message || `请求失败（HTTP ${response.status}）`)
      return body.data ?? body
    } catch (error) {
      if (error.name === 'AbortError') throw error
      if (error instanceof TypeError) throw new Error('无法连接后端服务，请确认服务已启动')
      throw error
    }
  }

  const formatBytes = (value) => {
    if (!Number.isFinite(value)) return '--'
    const units = ['B', 'KB', 'MB', 'GB', 'TB']
    let index = 0
    let amount = value
    while (amount >= 1024 && index < units.length - 1) { amount /= 1024; index += 1 }
    return `${amount.toFixed(amount >= 10 || index === 0 ? 0 : 1)} ${units[index]}`
  }

  const text = (selector, value) => { document.querySelector(selector).textContent = value || '--' }
  const setConnection = (label, modifier) => {
    connectionState.textContent = label
    connectionState.className = `status-dot ${modifier}`
  }
  const setTableMessage = (selector, message, tone) => {
    const row = document.createElement('tr')
    const cell = document.createElement('td')
    cell.colSpan = 3
    cell.className = tone === 'error' ? 'empty state-cell state-error' : 'empty state-cell'
    cell.textContent = message
    row.appendChild(cell)
    document.querySelector(selector).replaceChildren(row)
  }
  const renderConfig = (data) => {
    if (configDirty) return
    const upstream = document.querySelector('#configUpstream')
    if (document.activeElement !== upstream) upstream.value = data?.upstream || ''
    const textarea = document.querySelector('#configUpstreams')
    if (document.activeElement !== textarea) textarea.value = Object.entries(data?.upstreams || {}).sort(([a], [b]) => a.localeCompare(b)).map(([domain, endpoint]) => `${domain}=${endpoint}`).join('\n')
    text('#configMessage', data?.admin_operations_enabled ? '已启用管理员配置' : '请先启用 enable_admin_operations')
  }
  const saveConfig = async () => {
    const lines = document.querySelector('#configUpstreams').value.split('\n').map((line) => line.trim()).filter(Boolean)
    const upstreams = {}
    for (const line of lines) {
      const separator = line.indexOf('=')
      if (separator <= 0) { text('#configMessage', '域名映射格式应为 域名=URL'); return }
      const domain = line.slice(0, separator).trim(); const endpoint = line.slice(separator + 1).trim()
      if (!domain || !/^https?:\/\//i.test(endpoint)) { text('#configMessage', '域名和 URL 格式无效'); return }
      upstreams[domain] = endpoint
    }
    if (saveController) saveController.abort()
    saveController = new AbortController()
    const timeout = setTimeout(() => saveController.abort(), REQUEST_TIMEOUT)
    saveConfigButton.disabled = true; text('#configMessage', '保存中')
    try {
      const data = await api('/api/config', saveController.signal, { method: 'PUT', headers: { Authorization: `Bearer ${document.querySelector('#configAdminToken').value}` }, body: JSON.stringify({ upstream: document.querySelector('#configUpstream').value.trim(), upstreams }) })
      configDirty = false
      renderConfig(data); text('#configMessage', '已保存并立即生效')
    } catch (error) { text('#configMessage', error.name === 'AbortError' ? '保存超时，请重试' : error.message) } finally { clearTimeout(timeout); saveConfigButton.disabled = false; saveController = null }
  }
  const renderBlobs = (data) => {
    const rows = document.querySelector('#blobRows')
    const items = Array.isArray(data?.items) ? data.items : []
    if (!items.length) { rows.innerHTML = '<tr><td colspan="3" class="empty">暂无缓存 Blob</td></tr>'; return }
    rows.innerHTML = items.map((item) => {
      const date = item.accessed ? new Date(item.accessed / 1000000).toLocaleString('zh-CN') : '--'
      return `<tr><td title="${item.digest}">${item.digest}</td><td>${formatBytes(Number(item.size))}</td><td>${date}</td></tr>`
    }).join('')
  }

  const renderNodes = (data) => {
    const rows = document.querySelector('#nodeRows')
    const items = Array.isArray(data?.items) ? data.items : []
    if (!items.length) { rows.innerHTML = '<tr><td colspan="3" class="empty">暂无集群节点</td></tr>'; return }
    rows.innerHTML = items.map((item) => `<tr><td>${item.id}${item.local ? '（本机）' : ''}</td><td>${item.address || '--'}</td><td>${item.leader ? 'Leader' : (item.voter ? 'Voter' : 'Observer')}</td></tr>`).join('')
  }

  const renderPeers = (data) => {
    const rows = document.querySelector('#peerRows'); const items = Array.isArray(data?.items) ? data.items : []
    if (!items.length) { rows.innerHTML = '<tr><td colspan="3" class="empty">未配置 peer</td></tr>'; return }
    rows.innerHTML = items.map((item) => `<tr><td>${item.url}</td><td>${item.healthy ? '正常' : '不可用'}</td><td>${item.latency_ms ?? '--'} ms</td></tr>`).join('')
  }

  const update = (data) => {
    const state = data.state || 'unknown'
    const isLeader = state === 'Leader'
    const used = Number(data.cache?.bytes || 0)
    const capacity = Number(data.cache?.max_bytes || 0)
    const percent = capacity > 0 ? Math.min(100, Math.round(used / capacity * 100)) : 0
    text('#serviceState', '在线')
    text('#nodeIdentity', data.node_id)
    text('#cacheSize', formatBytes(used))
    text('#cacheCapacity', capacity ? `上限 ${formatBytes(capacity)}` : '未设置上限')
    text('#blobCount', String(data.cache?.blob_count ?? 0))
    text('#cacheHitRate', `命中率 ${Math.round(Number(data.cache?.hit_rate || 0) * 100)}%`)
    text('#clusterRole', isLeader ? 'Leader' : state)
    text('#leaderIdentity', data.leader || '尚未选出 Leader')
    text('#nodeId', data.node_id)
    text('#clusterId', data.cluster_id)
    text('#raftState', state)
    text('#raftLeader', data.leader || '尚未选出')
    text('#upstream', data.upstream)
    const routes = Object.entries(data.upstreams || {}).sort(([left], [right]) => left.localeCompare(right))
    text('#upstreamRoutes', routes.length ? routes.map(([domain, endpoint]) => `${domain} → ${endpoint}`).join('，') : '未配置')
    text('#storagePath', data.storage_path)
    text('#clusterBadge', data.cluster_id || '单节点模式')
    text('#usagePercent', `${percent}%`)
    text('#usageDescription', `${formatBytes(used)} / ${formatBytes(capacity)} · ${data.cache?.blob_count ?? 0} 个 blob`)
    document.querySelector('#usageBar').style.width = `${percent}%`
    healthMessage.textContent = '服务响应正常'
    setConnection('已连接', 'status-dot--ok')
    text('#updatedAt', new Date().toLocaleTimeString('zh-CN', { hour: '2-digit', minute: '2-digit', second: '2-digit' }))
  }
  const showError = (error) => {
    text('#serviceState', '不可用')
    healthMessage.textContent = error.message
    setConnection('连接失败', 'status-dot--error')
  }

  // Each section owns its request, timeout, and rendering. A slow section only
  // updates its own block, while other sections keep their fresh data.
  const sections = [
    { name: 'overview', label: '概览', path: '/api/overview', onSuccess: update, onError: showError },
    { name: 'blobs', label: '缓存 Blob', path: '/api/cache/blobs?limit=20', onSuccess: renderBlobs, onError: (error) => setTableMessage('#blobRows', error.message, 'error') },
    { name: 'nodes', label: '集群节点', path: '/api/nodes', onSuccess: renderNodes, onError: (error) => setTableMessage('#nodeRows', error.message, 'error') },
    { name: 'peers', label: 'Peer 状态', path: '/api/peers', onSuccess: renderPeers, onError: (error) => setTableMessage('#peerRows', error.message, 'error') },
    { name: 'config', label: '配置', path: '/api/config', onSuccess: renderConfig, onError: (error) => text('#configMessage', error.message) },
  ]

  const markInitialLoading = () => {
    if (sectionState.overview === 'idle') {
      healthMessage.textContent = '检查中'
      setConnection('连接中', 'status-dot--loading')
    }
    if (sectionState.blobs === 'idle') setTableMessage('#blobRows', '正在加载缓存 Blob…')
    if (sectionState.nodes === 'idle') setTableMessage('#nodeRows', '正在加载集群节点…')
    if (sectionState.peers === 'idle') setTableMessage('#peerRows', '正在加载 Peer 状态…')
    if (sectionState.config === 'idle') text('#configMessage', '正在加载配置…')
    for (const name of Object.keys(sectionState)) {
      if (sectionState[name] === 'idle') sectionState[name] = 'loading'
    }
  }

  const requestSection = async (round, section) => {
    const controller = new AbortController()
    round.controllers.add(controller)
    let timedOut = false
    const timeout = setTimeout(() => { timedOut = true; controller.abort() }, REQUEST_TIMEOUT)
    try {
      let data
      try {
        data = await api(section.path, controller.signal)
      } catch (error) {
        if (round.cancelled) return
        if (error.name === 'AbortError') {
          if (!timedOut) return
          sectionState[section.name] = 'error'
          section.onError(new Error(`${section.label}请求超时（${REQUEST_TIMEOUT / 1000} 秒），请稍后重试`))
          return
        }
        sectionState[section.name] = 'error'
        section.onError(new Error(`${section.label}加载失败：${error.message}`))
        return
      }
      if (round.cancelled) return
      sectionState[section.name] = 'ok'
      section.onSuccess(data)
    } finally {
      clearTimeout(timeout)
      round.controllers.delete(controller)
    }
  }

  const clearRefreshTimer = () => {
    if (refreshTimer === null) return
    clearTimeout(refreshTimer)
    refreshTimer = null
  }
  const cancelRound = (round) => {
    round.cancelled = true
    for (const controller of round.controllers) controller.abort()
    round.controllers.clear()
  }
  const scheduleRefresh = () => {
    if (stopped || activeRound) return
    clearRefreshTimer()
    refreshTimer = setTimeout(() => { refreshTimer = null; load() }, REFRESH_INTERVAL)
  }
  const load = async () => {
    if (stopped) return
    clearRefreshTimer()
    // A manual refresh supersedes the in-flight round; each request's own
    // timeout stays the only source of a timeout error.
    if (activeRound) cancelRound(activeRound)
    const round = { cancelled: false, controllers: new Set() }
    activeRound = round
    markInitialLoading()
    await Promise.allSettled(sections.map((section) => requestSection(round, section)))
    if (activeRound !== round) return
    activeRound = null
    scheduleRefresh()
  }
  const stop = () => {
    stopped = true
    clearRefreshTimer()
    if (activeRound) { cancelRound(activeRound); activeRound = null }
    if (saveController) saveController.abort()
  }

  refreshButton.addEventListener('click', load)
  saveConfigButton.addEventListener('click', saveConfig)
  document.querySelector('#configUpstream').addEventListener('input', () => { configDirty = true })
  document.querySelector('#configUpstreams').addEventListener('input', () => { configDirty = true })
  window.addEventListener('beforeunload', stop, { once: true })
  load()
})()
