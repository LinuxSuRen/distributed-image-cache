(() => {
  const refreshButton = document.querySelector('#refreshButton')
  const saveConfigButton = document.querySelector('#saveConfigButton')
  let timer
  let controller
  let saveController
  let configDirty = false

  const api = async (path, signal, options = {}) => {
    try {
      const response = await fetch(path, { ...options, signal, headers: { Accept: 'application/json', ...(options.headers || {}) } })
      const body = await response.json().catch(() => ({}))
      if (!response.ok) throw new Error(body.error?.message || `请求失败（HTTP ${response.status}）`)
      return body.data ?? body
    } catch (error) {
      if (error.name === 'AbortError') throw error
      if (error instanceof TypeError) throw new Error(`${path}：无法连接后端服务，请确认服务已启动`)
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
    const timeout = setTimeout(() => saveController.abort(), 8000)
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
    document.querySelector('#healthMessage').textContent = '服务响应正常'
    document.querySelector('#connectionState').textContent = '已连接'
    document.querySelector('#connectionState').className = 'status-dot status-dot--ok'
    text('#updatedAt', new Date().toLocaleTimeString('zh-CN', { hour: '2-digit', minute: '2-digit', second: '2-digit' }))
  }
  const showError = (error) => {
    text('#serviceState', '不可用')
    text('#healthMessage', error.message)
    document.querySelector('#connectionState').textContent = '连接失败'
    document.querySelector('#connectionState').className = 'status-dot status-dot--error'
  }
  const load = async () => {
    if (controller) controller.abort()
    const currentController = new AbortController()
    controller = currentController
    let timedOut = false
    const timeout = setTimeout(() => { timedOut = true; currentController.abort() }, 8000)
    try {
      // Share one signal for this refresh round. Each API request keeps its own
      // fetch promise, so Promise.all does not cancel sibling requests.
      const [overview, blobs, nodes, peers, configResult] = await Promise.all([
        api('/api/overview', currentController.signal),
        api('/api/cache/blobs?limit=20', currentController.signal),
        api('/api/nodes', currentController.signal),
        api('/api/peers', currentController.signal),
        api('/api/config', currentController.signal).then((data) => ({ data })).catch((error) => ({ error })),
      ])
      update(overview); if (configResult.error) text('#configMessage', '配置接口不可用，请检查管理员配置')
      else renderConfig(configResult.data)
      renderBlobs(blobs); renderNodes(nodes); renderPeers(peers)
    } catch (error) {
      // A newer refresh or page navigation intentionally cancels this round.
      if (error.name === 'AbortError' && !timedOut) return
      showError(error.name === 'AbortError' ? new Error('请求超时，请检查服务状态后重试') : error)
    } finally {
      clearTimeout(timeout)
      if (controller === currentController) controller = null
    }
  }
  const start = () => { load(); timer = setInterval(load, 5000) }
  const stop = () => { clearInterval(timer); if (controller) controller.abort(); if (saveController) saveController.abort() }
  refreshButton.addEventListener('click', load)
  saveConfigButton.addEventListener('click', saveConfig)
  document.querySelector('#configUpstream').addEventListener('input', () => { configDirty = true })
  document.querySelector('#configUpstreams').addEventListener('input', () => { configDirty = true })
  window.addEventListener('beforeunload', stop, { once: true })
  start()
})()
