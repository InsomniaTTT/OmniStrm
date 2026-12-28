(() => {
  const $ = id => document.getElementById(id);

  const SOURCE_LABEL = {
    openlist: 'OpenList',
    tree_115: '115 目录树',
    local_fs: '本地 NAS',
  };

  const MODE_LABEL = {
    alist_url: 'OpenList 直链',
    alist_path: 'OpenList 路径',
    http_url: 'HTTP 链接',
    raw_path: '原始路径',
    path_replace: '前缀替换',
  };

  const THEME_MODES = ['auto', 'light', 'dark'];
  const THEME_TEXT = {
    auto: '主题：自动',
    light: '主题：浅色',
    dark: '主题：深色',
  };

  let authStatus = null;
  let config = null;
  let tasks = [];
  let editingId = null;
  let editingSourceType = 'openlist';
  let trUrlEncodeTouched = false;
  let fsUrlEncodeTouched = false;
  let copySrc = null;
  let currentView = 'tasks';
  let sourceFilter = 'all';
  let searchQuery = '';
  let currentPage = 1;
  let toastTimer = null;
  let pollFastTimer = null;
  let pollSlowTimer = null;
  let activeLogTaskId = null;
  let activeLogFilter = 'all';
  let activeLogEvents = [];
  let logPollTimer = null;
  let wishTargets = [];
  let wishSearchData = null;
  let wishSourceFilter = 'all';
  let wishHistory = [];
  let wishTargetTouched = false;
  let wishPollTimer = null;
  let tvboxState = null;
  let tvboxSearchResults = [];
  const PAGE_SIZE = 10;

  const EVENT_BADGE = {
    info: { label: '信息', cls: 'gray' },
    dir_scan: { label: '变动目录', cls: 'src-openlist' },
    dir_skip: { label: '未变跳过', cls: 'gray' },
    created: { label: '新增 STRM', cls: 'green' },
    downloaded: { label: '伴生下载', cls: 'src-openlist' },
    sub_fetched: { label: '在线中字', cls: 'green' },
    sub_miss: { label: '未命中字幕', cls: 'gray' },
    filtered: { label: '已过滤', cls: 'amber' },
    deleted: { label: '同步删除', cls: 'red' },
    error: { label: '异常', cls: 'red' },
  };

  function fmtShortTime(iso) {
    if (!iso) return '—';
    return new Date(iso).toLocaleTimeString('zh-CN', { hour12: false });
  }

  function esc(s) {
    return String(s ?? '').replace(/[&<>"']/g, c => (
      { '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]
    ));
  }

  function toast(msg, isErr = false) {
    const el = $('toast');
    el.textContent = msg;
    el.className = 'toast show' + (isErr ? ' err' : '');
    clearTimeout(toastTimer);
    toastTimer = setTimeout(() => { el.className = 'toast'; }, 2800);
  }

  function fmtTime(iso) {
    if (!iso) return '—';
    return new Date(iso).toLocaleString('zh-CN', { hour12: false });
  }

  // --- 主题管理 ---
  function getTheme() {
    const saved = localStorage.getItem('strm_gen_theme');
    return THEME_MODES.includes(saved) ? saved : 'auto';
  }

  function applyTheme(mode) {
    if (mode === 'auto') {
      document.documentElement.removeAttribute('data-theme');
    } else {
      document.documentElement.setAttribute('data-theme', mode);
    }
    localStorage.setItem('strm_gen_theme', mode);
    document.querySelectorAll('.theme-toggle-btn').forEach(btn => {
      btn.textContent = btn.id === 'btn-theme-auth' ? (mode === 'dark' ? '☾' : mode === 'light' ? '☀' : '◐') : THEME_TEXT[mode];
    });
  }

  function cycleTheme() {
    const cur = getTheme();
    const next = THEME_MODES[(THEME_MODES.indexOf(cur) + 1) % THEME_MODES.length];
    applyTheme(next);
  }

  // --- 请求封装 ---
  async function api(path, opts = {}) {
    const { skipAuthRedirect, headers, ...fetchOpts } = opts;
    const res = await fetch(path, {
      headers: { 'Content-Type': 'application/json', ...(headers || {}) },
      ...fetchOpts,
    });
    const data = await res.json().catch(() => ({}));
    const bypass = skipAuthRedirect || path === '/api/auth/login' || path === '/api/auth/setup';
    if (res.status === 401 && !bypass) {
      stopPolling();
      await bootstrapAuth();
      throw new Error(data.error || '登录状态已失效，请重新登录');
    }
    if (!res.ok) {
      throw new Error(data.error || ('HTTP ' + res.status));
    }
    return data;
  }

  // --- 认证视图与主视图切换 ---
  function showAuthAlert(msg) {
    const el = $('auth-alert');
    if (!msg) {
      el.classList.add('hidden');
      el.textContent = '';
      return;
    }
    el.textContent = msg;
    el.className = 'alert err';
  }

  function showAuthScreen(status) {
    $('app-shell').classList.add('hidden');
    $('auth-screen').classList.remove('hidden');
    showAuthAlert('');

    if (status.setup_required) {
      $('auth-title').textContent = '初始化 strm-gen';
      $('auth-subtitle').textContent = '首次使用请创建管理员账号，或显式关闭认证';
      $('setup-form').classList.remove('hidden');
      $('login-form').classList.add('hidden');
      $('setup-token').value = '';
      $('setup-username').value = status.username || 'admin';
      $('setup-password').value = '';
      $('setup-password-confirm').value = '';
      $('btn-setup-skip').classList.toggle('hidden', !status.allow_skip_setup);
      $('btn-setup-submit').disabled = !status.setup_token_configured;
      $('btn-setup-skip').disabled = !status.setup_token_configured;
      if (!status.setup_token_configured) {
        showAuthAlert(status.setup_token_too_short
          ? 'STRM_GEN_SETUP_TOKEN 长度至少为 16 位，请更换更长令牌后重启服务。'
          : '请在服务端设置 STRM_GEN_SETUP_TOKEN 环境变量并重启服务。');
      }
    } else {
      $('auth-title').textContent = '登录 strm-gen';
      $('auth-subtitle').textContent = '多数据源媒体 STRM 生成台';
      $('setup-form').classList.add('hidden');
      $('login-form').classList.remove('hidden');
      $('login-username').value = '';
      $('login-password').value = '';
    }
  }

  function showMainShell(status) {
    $('auth-screen').classList.add('hidden');
    $('app-shell').classList.remove('hidden');

    const authed = !!status.enabled;
    $('account-username').textContent = authed ? `管理员 · ${status.username || 'admin'}` : '免认证模式（内网）';
    $('btn-logout').classList.toggle('hidden', !authed);
  }

  function switchView(view) {
    currentView = view;
    ['tasks', 'wish', 'tvbox', 'sources', 'security'].forEach(v => {
      $(`view-${v}`).classList.toggle('hidden', v !== view);
      $(`view-${v}`).classList.toggle('active', v === view);
    });
    document.querySelectorAll('.nav-item').forEach(btn => {
      btn.classList.toggle('active', btn.dataset.view === view);
    });
    if (view === 'wish') {
      loadWishMetaAndHistory().catch(() => {});
    } else if (view === 'tvbox') {
      loadTVBoxState().catch(() => {});
    } else if (view === 'sources') {
      loadQuarkStatusCard().catch(() => {});
    }
  }

  // --- 数据加载与渲染 ---
  function fillGlobalForms() {
    if (!config) return;
    $('alist-url').value = config.alist?.base_url || '';
    $('alist-token').value = config.alist?.token || '';
    $('alist-ua').value = config.alist?.user_agent || '';
    $('alist-wait').value = config.alist?.wait_time ?? 0;

    $('sub-assrt-token').value = config.subtitle?.assrt_token || '';
    $('sub-wait-ms').value = config.subtitle?.wait_ms || 1500;

    $('wish-pansou-url').value = config.wishlist?.pansou_url || '';
    $('wish-cookie115').value = config.wishlist?.cookie_115 || '';
    $('wish-quark-cookie').value = config.wishlist?.quark_cookie || '';
    $('wish-torznab-url').value = config.wishlist?.torznab_url || '';
    $('wish-torznab-key').value = config.wishlist?.torznab_key || '';
    $('emby-url').value = config.emby?.url || '';
    $('emby-key').value = config.emby?.api_key || '';

    $('server-listen').value = config.server?.listen || ':8080';
  }

  function fillSecurityForm() {
    if (!authStatus || !config) return;
    const enabled = !!authStatus.enabled;
    const badge = $('sec-status-badge');
    badge.textContent = enabled ? '已开启登录认证' : '免认证运行';
    badge.className = 'badge ' + (enabled ? 'green' : 'amber');
    $('sec-enabled').checked = enabled;
    $('sec-enabled').disabled = !!authStatus.env_auth_managed;
    $('sec-session-hours').value = authStatus.session_hours || 168;
    $('sec-api-key').value = config.server?.auth?.api_key || '';
    // 免认证模式下后端要求请求头 X-Setup-Token 才允许修改凭据/API Key，WebUI 不携带该头故统一锁定
    const disabledMode = !!authStatus.disabled_mode;
    $('sec-api-key').disabled = !!(authStatus.env_api_key || disabledMode);
    $('btn-gen-apikey').disabled = !!(authStatus.env_api_key || disabledMode);
    $('btn-save-auth-settings').disabled = disabledMode;
    const secEnvBanner = $('sec-env-banner');
    secEnvBanner.classList.toggle('hidden', !(authStatus.env_managed || disabledMode));
    if (disabledMode) {
      secEnvBanner.innerHTML = authStatus.setup_token_required
        ? '当前为免认证模式：管理员凭据、API Key 与认证策略已锁定，如需变更请通过 API 在请求头携带 <code>X-Setup-Token</code>（值同 <code>STRM_GEN_SETUP_TOKEN</code>）。'
        : '当前为免认证模式：未配置可用的 <code>STRM_GEN_SETUP_TOKEN</code>（至少 16 位），管理员凭据、API Key 与认证策略已锁定；如需变更请编辑 <code>config.yaml</code> 并重启服务，或设置环境变量后重启。';
    } else {
      secEnvBanner.innerHTML = '当前部分认证配置由环境变量（<code>STRM_GEN_AUTH_*</code> / <code>STRM_GEN_API_KEY</code>）托管，WebUI 对应项仅作只读展示。';
    }
    $('sec-username').value = authStatus.username || 'admin';
    $('sec-cur-pass-wrap').classList.toggle('hidden', !authStatus.has_password);
    $('sec-cur-pass').value = '';
    $('sec-new-pass').value = '';
    $('sec-new-pass2').value = '';
    ['sec-cur-pass', 'sec-new-pass', 'sec-new-pass2', 'btn-update-password'].forEach(id => {
      $(id).disabled = !!(authStatus.env_auth_managed || disabledMode);
    });
    $('sec-username').disabled = !!(authStatus.env_auth_managed || authStatus.env_username || disabledMode);
    $('sec-status-desc').textContent = disabledMode
      ? '当前未开启认证；管理员凭据、API Key 与认证策略已锁定，需通过 API 携带 X-Setup-Token 或编辑 config.yaml 重启后变更'
      : (enabled
        ? '所有配置读写与任务控制均受登录会话或 API Key 保护'
        : '当前未开启认证，建议仅在内网受信任环境中运行');
  }

  async function loadAllData() {
    const [cfg, taskList, status] = await Promise.all([
      api('/api/config'),
      api('/api/tasks'),
      fetch('/api/auth/status').then(r => r.json()),
    ]);
    config = cfg;
    tasks = taskList;
    authStatus = status;
    fillGlobalForms();
    fillSecurityForm();
    renderTasks();
  }

  async function refreshTasks() {
    tasks = await api('/api/tasks');
    renderTasks();
  }

  async function updateConfig(updater) {
    const latest = await api('/api/config');
    const next = JSON.parse(JSON.stringify(latest));
    if (updater(next) === false) return false;
    await api('/api/config', { method: 'PUT', body: JSON.stringify(next) });
    await loadAllData();
    return true;
  }

  function renderKPIs() {
    let openCount = 0, treeCount = 0, localCount = 0;
    let runningCount = 0, enabledCount = 0, cronCount = 0, failedCount = 0;
    for (const t of tasks) {
      const st = t.source_type || 'openlist';
      if (st === 'tree_115') treeCount++;
      else if (st === 'local_fs') localCount++;
      else openCount++;

      if (t.running) runningCount++;
      if (t.enabled !== false) enabledCount++;
      if (t.cron) cronCount++;
      if (t.last_error || (t.stats && t.stats.failed > 0)) failedCount++;
    }
    $('kpi-total').textContent = tasks.length;
    $('kpi-dist').textContent = `OpenList ${openCount} · 115 ${treeCount} · NAS ${localCount}`;
    $('kpi-running').textContent = runningCount;
    $('kpi-enabled').textContent = enabledCount;
    $('kpi-cron').textContent = `${cronCount} 个已设置定时`;
    $('kpi-failed').textContent = failedCount;
  }

  function renderTasks() {
    renderKPIs();
    const box = $('task-list');
    const pager = $('task-pager');
    const q = searchQuery.trim().toLowerCase();

    const filtered = tasks.filter(t => {
      const st = t.source_type || 'openlist';
      if (sourceFilter !== 'all' && st !== sourceFilter) return false;
      if (!q) return true;
      return [t.id, t.name, t.source_dir, t.target_dir, t.tree_file]
        .some(v => String(v || '').toLowerCase().includes(q));
    });

    const total = filtered.length;
    const totalPages = Math.max(1, Math.ceil(total / PAGE_SIZE));
    if (currentPage > totalPages) currentPage = totalPages;
    if (currentPage < 1) currentPage = 1;
    const pageTasks = filtered.slice((currentPage - 1) * PAGE_SIZE, currentPage * PAGE_SIZE);

    if (!total) {
      if (tasks.length) {
        box.innerHTML = '<div class="empty">没有匹配当前筛选条件的任务</div>';
      } else {
        box.replaceChildren($('empty-tasks').content.cloneNode(true));
        box.querySelector('[data-create]').onclick = () => openTaskModal(null);
      }
      pager.classList.add('hidden');
      return;
    }

    box.innerHTML = pageTasks.map(t => {
      const srcType = t.source_type || 'openlist';
      const s = t.stats || {};
      let statusHTML = '<span class="status-line">尚未运行</span>';
      if (t.running) {
        const modeText = t.sub_backfill
          ? '存量中文字幕补全中…'
          : (t.full_scan ? '强制全量重扫中…' : (t.dir_diff ? '目录对比增量扫描中…' : '正在扫描并生成…'));
        statusHTML = `<span class="status-line is-running">
          <span class="spinner"></span>
          <strong>${esc(modeText)}</strong>
          ${s.dirs_scanned ? `<span class="stat-pill">已检目录 ${s.dirs_scanned}</span>` : ''}
          ${s.dirs_skipped ? `<span class="stat-pill ok">未变跳过 ${s.dirs_skipped}</span>` : ''}
          <span class="stat-pill">视频 ${s.scanned ?? 0}</span>
          ${!t.sub_backfill ? `<span class="stat-pill ${s.created ? 'ok' : ''}">新增 ${s.created ?? 0}</span>` : ''}
          ${s.downloaded ? `<span class="stat-pill">伴生 ${s.downloaded}</span>` : ''}
          ${(s.sub_downloaded || t.sub_backfill) ? `<span class="stat-pill ${s.sub_downloaded ? 'ok' : ''}">在线中字 ${s.sub_downloaded ?? 0}</span>` : ''}
          ${s.filtered ? `<span class="stat-pill warn">过滤 ${s.filtered}</span>` : ''}
          ${s.failed ? `<span class="stat-pill err">失败 ${s.failed}</span>` : ''}
        </span>`;
      } else if (t.last_error) {
        statusHTML = `<span class="status-line err">上次失败：${esc(t.last_error)}</span>`;
      } else if (t.last_end) {
        statusHTML = `<span class="status-line">
          <span>上次 ${esc(fmtTime(t.last_end))}</span>
          ${s.dirs_skipped ? `<span class="stat-pill ok">跳过未变目录 ${s.dirs_skipped}</span>` : ''}
          <span class="stat-pill">扫描 ${s.scanned ?? 0}</span>
          <span class="stat-pill ${s.created ? 'ok' : ''}">新增 ${s.created ?? 0}</span>
          <span class="stat-pill">跳过 ${s.skipped ?? 0}</span>
          ${s.sub_downloaded ? `<span class="stat-pill ok">在线中字 ${s.sub_downloaded}</span>` : ''}
          ${s.filtered ? `<span class="stat-pill warn">过滤 ${s.filtered}</span>` : ''}
          ${s.deleted ? `<span class="stat-pill">删除 ${s.deleted}</span>` : ''}
          ${s.downloaded ? `<span class="stat-pill">伴生 ${s.downloaded}</span>` : ''}
          ${s.baseline_skipped ? `<span class="stat-pill">基线跳过 ${s.baseline_skipped}</span>` : ''}
          ${s.failed ? `<span class="stat-pill err">失败 ${s.failed}</span>` : ''}
        </span>`;
      }

      let liveActivityHTML = '';
      const recents = Array.isArray(t.recent_events) ? t.recent_events : [];
      if (t.running || recents.length > 0) {
        const curLine = t.running && t.current_dir
          ? `<div class="live-cur-dir">正在检查：<code>${esc(t.current_dir)}</code></div>`
          : '';
        const itemsHTML = recents.slice(-5).map(ev => {
          const b = EVENT_BADGE[ev.kind] || EVENT_BADGE.info;
          return `<div class="live-ev-row">
            <span class="live-ev-time">${esc(fmtShortTime(ev.time))}</span>
            <span class="badge ${b.cls}">${esc(b.label)}</span>
            <code class="live-ev-path">${esc(ev.path || '—')}</code>
            ${ev.detail ? `<span class="live-ev-detail">${esc(ev.detail)}</span>` : ''}
          </div>`;
        }).join('');
        if (curLine || itemsHTML) {
          liveActivityHTML = `<div class="task-live-box">
            ${curLine}
            ${itemsHTML ? `<div class="live-ev-list">${itemsHTML}</div>` : ''}
          </div>`;
        }
      }

      const extraMeta = [];
      if (srcType === 'tree_115') {
        extraMeta.push(`目录树：<code>${esc(t.tree_file)}</code>`);
        if (t.mode === 'http_url' && t.public_url) extraMeta.push(`HTTP 前缀：<code>${esc(t.public_url)}</code>`);
        if (t.mode === 'path_replace') extraMeta.push(`前缀替换：<code>${esc(t.url_prefix || t.source_dir)} → ${esc(t.prefix_to || '（去除）')}</code>`);
      } else if (srcType === 'local_fs') {
        if (t.mode === 'http_url' && t.public_url) extraMeta.push(`HTTP 前缀：<code>${esc(t.public_url)}</code>`);
        if (t.mode === 'path_replace') extraMeta.push(`前缀替换：<code>${esc(t.url_prefix || t.source_dir)} → ${esc(t.prefix_to || '（去除）')}</code>`);
        if (t.sentinel_file) extraMeta.push(`哨兵：<code>${esc(t.sentinel_file)}</code>`);
      } else {
        if (t.mode === 'path_replace') extraMeta.push(`前缀替换：<code>${esc(t.url_prefix)} → ${esc(t.prefix_to || '（去除）')}</code>`);
        if (t.mode === 'alist_url' && t.public_url) extraMeta.push(`公网地址：<code>${esc(t.public_url)}</code>`);
      }
      if (t.exclude_patterns?.length) extraMeta.push(`排除规则：<code>${esc(t.exclude_patterns.join(', '))}</code>`);
      if (t.next_run) extraMeta.push(`下次定时：${esc(fmtTime(t.next_run))}`);

      const runBtnLabel = (srcType === 'openlist' && t.dir_diff) ? '增量运行' : '运行';
      const fullRunBtn = (srcType === 'openlist' && t.dir_diff)
        ? `<button type="button" class="btn ghost sm" data-run-full="${esc(t.id)}" title="忽略目录时间快照，强制全量扫描并刷新快照" ${t.running || t.enabled === false ? 'disabled' : ''}>全量重扫</button>`
        : '';

      return `<article class="task ${t.enabled === false ? 'is-disabled' : ''}">
        <div class="task-head">
          <span class="name">${esc(t.name || t.id)}</span>
          ${t.name && t.name !== t.id ? `<span class="task-id">${esc(t.id)}</span>` : ''}
          <span class="badge src-${esc(srcType)}">${esc(SOURCE_LABEL[srcType] || srcType)}</span>
          <span class="badge">${esc(MODE_LABEL[t.mode] || t.mode)}</span>
          ${t.enabled === false ? '<span class="badge red">已禁用</span>' : ''}
          ${t.cron ? `<span class="badge amber">定时 ${esc(t.cron)}</span>` : '<span class="badge gray">仅手动</span>'}
          ${srcType === 'openlist' && t.dir_diff ? `<span class="badge green">目录对比增量 L${esc(t.dir_diff_depth || 1)}</span>` : ''}
          ${t.min_video_size_mb > 0 ? `<span class="badge gray">≥ ${esc(t.min_video_size_mb)} MB</span>` : ''}
          ${t.only_new ? '<span class="badge gray">仅新增</span>' : ''}
          ${t.sync_delete ? '<span class="badge gray">同步删除</span>' : ''}
          ${t.overwrite ? '<span class="badge gray">覆盖</span>' : ''}
          ${t.download?.enable ? '<span class="badge gray">伴生本地化</span>' : ''}
          ${t.auto_subtitle?.enable ? `<span class="badge green">自动中字${t.auto_subtitle.backfill ? '+存量补全' : ''}</span>` : ''}
        </div>
        <div class="task-paths">
          <div>源目录：<code>${esc(t.source_dir)}</code></div>
          <div>输出到：<code>${esc(t.target_dir)}</code></div>
        </div>
        ${extraMeta.length ? `<div class="task-meta">${extraMeta.map(x => `<span>${x}</span>`).join('')}</div>` : ''}
        ${liveActivityHTML}
        <div class="task-foot">
          ${statusHTML}
          <div class="task-actions">
            <button type="button" class="btn ghost sm" data-run="${esc(t.id)}" ${t.running || t.enabled === false ? 'disabled' : ''}>${runBtnLabel}</button>
            ${fullRunBtn}
            <button type="button" class="btn ghost sm" data-subfill="${esc(t.id)}" title="盘点本地无字幕 STRM 并在线匹配中文字幕（按住 Shift 点击可忽略冷却缓存强制重试）" ${t.running || t.enabled === false ? 'disabled' : ''}>补全字幕</button>
            <button type="button" class="btn ghost sm" data-logs="${esc(t.id)}">更新明细</button>
            <button type="button" class="btn ghost sm" data-toggle="${esc(t.id)}">${t.enabled === false ? '启用' : '禁用'}</button>
            <button type="button" class="btn ghost sm" data-edit="${esc(t.id)}">编辑</button>
            <button type="button" class="btn ghost sm" data-copy="${esc(t.id)}">复制</button>
            <button type="button" class="btn danger sm" data-del="${esc(t.id)}">删除</button>
          </div>
        </div>
      </article>`;
    }).join('');

    if (totalPages > 1) {
      pager.classList.remove('hidden');
      pager.innerHTML = `
        <button type="button" class="btn ghost sm" id="pager-prev" ${currentPage === 1 ? 'disabled' : ''}>上一页</button>
        <span>第 ${currentPage} / ${totalPages} 页（共 ${total} 条）</span>
        <button type="button" class="btn ghost sm" id="pager-next" ${currentPage === totalPages ? 'disabled' : ''}>下一页</button>
      `;
      $('pager-prev').onclick = () => { if (currentPage > 1) { currentPage--; renderTasks(); } };
      $('pager-next').onclick = () => { if (currentPage < totalPages) { currentPage++; renderTasks(); } };
    } else {
      pager.classList.add('hidden');
    }
  }

  // --- 多源任务弹窗 ---
  function setModalSourceType(srcType) {
    editingSourceType = srcType;
    $('t-tree-checksum-hint').classList.toggle('hidden', srcType !== 'tree_115');
    document.querySelectorAll('#t-source-tabs .source-tab').forEach(btn => {
      btn.classList.toggle('active', btn.dataset.source === srcType);
    });
    ['openlist', 'tree_115', 'local_fs'].forEach(s => {
      $(`panel-${s}`).classList.toggle('hidden', s !== srcType);
    });
    $('task-source-test-msg').textContent = '';
    $('task-source-test-msg').className = 'muted';
    syncModeFields();
  }

  function syncModeFields() {
    if (editingSourceType === 'openlist') {
      const m = $('t-ol-mode').value;
      $('ol-public-wrap').classList.toggle('hidden', m !== 'alist_url');
      $('ol-replace-wrap').classList.toggle('hidden', m !== 'path_replace');
    } else if (editingSourceType === 'tree_115') {
      const m = $('t-tr-mode').value;
      $('tr-public-wrap').classList.toggle('hidden', m !== 'http_url');
      $('tr-replace-wrap').classList.toggle('hidden', m !== 'path_replace');
      $('tr-urlencode-wrap').classList.toggle('hidden', m === 'raw_path');
    } else if (editingSourceType === 'local_fs') {
      const m = $('t-fs-mode').value;
      $('fs-public-wrap').classList.toggle('hidden', m !== 'http_url');
      $('fs-replace-wrap').classList.toggle('hidden', m !== 'path_replace');
      $('fs-urlencode-wrap').classList.toggle('hidden', m === 'raw_path');
    }
  }

  function isHTTPPrefix(s) {
    return /^https?:\/\//i.test(String(s || '').trim());
  }

  function openTaskModal(task) {
    editingId = task ? task.id : null;
    $('modal-title').textContent = task ? '编辑任务' : '新建任务';
    $('t-id').value = task?.id || '';
    $('t-id').disabled = !!task;
    $('t-name').value = task?.name || '';
    $('t-cron').value = task?.cron || '';
    $('t-target').value = task?.target_dir || '';
    $('t-concurrency').value = task?.concurrency || 50;
    $('t-min-size').value = task?.min_video_size_mb > 0 ? task.min_video_size_mb : '';
    $('t-exts').value = (task?.video_exts || []).join(', ');
    $('t-excludes').value = (task?.exclude_patterns || []).join(', ');
    $('t-enabled').checked = task?.enabled !== false;
    $('t-clean-ad-names').checked = task?.clean_ad_names !== false;
    $('t-overwrite').checked = !!task?.overwrite;
    $('t-only-new').checked = !!task?.only_new;
    $('t-sync').checked = !!task?.sync_delete;
    $('t-min-videos').value = task?.min_videos_for_delete || 1;
    $('t-min-videos-wrap').classList.toggle('hidden', !task?.sync_delete);

    const dl = task?.download || {};
    $('t-dl-enable').checked = !!dl.enable;
    $('dl-field').classList.toggle('hidden', !dl.enable);
    $('t-dl-subtitle').checked = !!dl.subtitle;
    $('t-dl-image').checked = !!dl.image;
    $('t-dl-nfo').checked = !!dl.nfo;
    $('t-dl-other').value = (dl.other_ext || []).join(', ');
    $('t-dl-concurrency').value = dl.concurrency || 5;

    const asub = task?.auto_subtitle || {};
    $('t-autosub-enable').checked = !!asub.enable;
    $('autosub-field').classList.toggle('hidden', !asub.enable);
    $('t-autosub-backfill').checked = !!asub.backfill;
    $('t-autosub-prefer').value = asub.prefer || 'bilingual';
    $('t-autosub-retrydays').value = asub.retry_days || 7;

    const srcType = task?.source_type || 'openlist';
    // 填充各数据源表单值（未激活页给友好默认值）
    $('t-ol-source').value = srcType === 'openlist' ? (task?.source_dir || '') : '';
    $('t-ol-mode').value = srcType === 'openlist' ? (task?.mode || 'alist_url') : 'alist_url';
    $('t-ol-public').value = srcType === 'openlist' ? (task?.public_url || '') : '';
    $('t-ol-prefix').value = srcType === 'openlist' ? (task?.url_prefix || '') : '';
    $('t-ol-prefix-to').value = srcType === 'openlist' ? (task?.prefix_to || '') : '';
    $('t-ol-urlencode').checked = srcType === 'openlist' ? (task?.url_encode !== false) : true;
    $('t-ol-withsign').checked = srcType === 'openlist' ? !!task?.with_sign : false;
    $('t-ol-dirdiff').checked = srcType === 'openlist' ? !!task?.dir_diff : true;
    $('t-ol-dirdiff-depth').value = String(srcType === 'openlist' ? (task?.dir_diff_depth || 1) : 1);
    $('ol-dirdiff-depth-wrap').classList.toggle('hidden', !$('t-ol-dirdiff').checked);

    const trMode = srcType === 'tree_115' ? (task?.mode || 'http_url') : 'http_url';
    $('t-tr-file').value = srcType === 'tree_115' ? (task?.tree_file || '') : '';
    $('t-tr-source').value = srcType === 'tree_115' ? (task?.source_dir || '') : '';
    $('t-tr-mode').value = trMode;
    $('t-tr-public').value = srcType === 'tree_115' ? (task?.public_url || '') : '';
    $('t-tr-prefix').value = srcType === 'tree_115' ? (task?.url_prefix || '') : '';
    $('t-tr-prefix-to').value = srcType === 'tree_115' ? (task?.prefix_to || '') : '';
    const trDefaultEnc = trMode === 'path_replace' ? isHTTPPrefix(task?.prefix_to) : true;
    $('t-tr-urlencode').checked = srcType === 'tree_115'
      ? (task?.url_encode === undefined ? trDefaultEnc : !!task.url_encode)
      : true;
    const httpAuth = srcType === 'tree_115' ? (task?.http_auth || {}) : {};
    $('t-tr-auth-user').value = httpAuth.username || '';
    $('t-tr-auth-pass').value = httpAuth.password || '';
    $('t-tr-auth-header').value = httpAuth.header || '';
    $('tr-http-auth-details').open = !!(httpAuth.username || httpAuth.password || httpAuth.header);

    const fsMode = srcType === 'local_fs' ? (task?.mode || 'http_url') : 'http_url';
    $('t-fs-source').value = srcType === 'local_fs' ? (task?.source_dir || '') : '';
    $('t-fs-mode').value = fsMode;
    $('t-fs-public').value = srcType === 'local_fs' ? (task?.public_url || '') : '';
    $('t-fs-prefix').value = srcType === 'local_fs' ? (task?.url_prefix || '') : '';
    $('t-fs-prefix-to').value = srcType === 'local_fs' ? (task?.prefix_to || '') : '';
    const fsDefaultEnc = fsMode === 'path_replace' ? isHTTPPrefix(task?.prefix_to) : true;
    $('t-fs-urlencode').checked = srcType === 'local_fs'
      ? (task?.url_encode === undefined ? fsDefaultEnc : !!task.url_encode)
      : true;
    $('t-fs-sentinel').value = srcType === 'local_fs' ? (task?.sentinel_file || '') : '';
    $('t-fs-skipsym').checked = srcType === 'local_fs' ? (task?.skip_symlinks !== false) : true;

    trUrlEncodeTouched = srcType === 'tree_115' && task?.url_encode !== undefined && !!task.url_encode !== trDefaultEnc;
    fsUrlEncodeTouched = srcType === 'local_fs' && task?.url_encode !== undefined && !!task.url_encode !== fsDefaultEnc;
    setModalSourceType(srcType);
    $('modal-mask').classList.add('show');
  }

  function readTreeHTTPAuth() {
    const username = $('t-tr-auth-user').value.trim();
    const password = $('t-tr-auth-pass').value;
    const header = $('t-tr-auth-header').value.trim();
    if (!username && !password && !header) return undefined;
    return { username, password, header };
  }

  function buildTaskFromModal() {
    const base = {
      id: $('t-id').value.trim(),
      name: $('t-name').value.trim(),
      enabled: $('t-enabled').checked,
      source_type: editingSourceType,
      cron: $('t-cron').value.trim(),
      target_dir: $('t-target').value.trim(),
      overwrite: $('t-overwrite').checked,
      sync_delete: $('t-sync').checked,
      min_videos_for_delete: $('t-sync').checked ? (parseInt($('t-min-videos').value, 10) || 1) : 0,
      only_new: $('t-only-new').checked,
      concurrency: parseInt($('t-concurrency').value, 10) || 50,
      min_video_size_mb: Math.max(0, parseInt($('t-min-size').value, 10) || 0),
      video_exts: $('t-exts').value.split(',').map(s => s.trim()).filter(Boolean),
      exclude_patterns: $('t-excludes').value.split(',').map(s => s.trim()).filter(Boolean),
      clean_ad_names: $('t-clean-ad-names').checked,
      download: {
        enable: $('t-dl-enable').checked,
        subtitle: $('t-dl-subtitle').checked,
        image: $('t-dl-image').checked,
        nfo: $('t-dl-nfo').checked,
        other_ext: $('t-dl-other').value.split(',').map(s => s.trim()).filter(Boolean),
        concurrency: parseInt($('t-dl-concurrency').value, 10) || 5,
      },
      auto_subtitle: {
        enable: $('t-autosub-enable').checked,
        backfill: $('t-autosub-enable').checked ? $('t-autosub-backfill').checked : false,
        prefer: $('t-autosub-prefer').value || 'bilingual',
        retry_days: Math.max(1, parseInt($('t-autosub-retrydays').value, 10) || 7),
      },
    };

    if (editingSourceType === 'openlist') {
      const mode = $('t-ol-mode').value;
      const dirDiff = $('t-ol-dirdiff').checked;
      return {
        ...base,
        source_dir: $('t-ol-source').value.trim(),
        mode,
        public_url: mode === 'alist_url' ? $('t-ol-public').value.trim() : '',
        url_prefix: mode === 'path_replace' ? $('t-ol-prefix').value.trim() : '',
        prefix_to: mode === 'path_replace' ? $('t-ol-prefix-to').value.trim() : '',
        url_encode: mode === 'path_replace' ? $('t-ol-urlencode').checked : true,
        with_sign: mode === 'path_replace' ? $('t-ol-withsign').checked : false,
        dir_diff: dirDiff,
        dir_diff_depth: dirDiff ? (parseInt($('t-ol-dirdiff-depth').value, 10) || 1) : 0,
      };
    }

    if (editingSourceType === 'tree_115') {
      const mode = $('t-tr-mode').value;
      const out = {
        ...base,
        tree_file: $('t-tr-file').value.trim(),
        source_dir: $('t-tr-source').value.trim(),
        mode,
        public_url: mode === 'http_url' ? $('t-tr-public').value.trim() : '',
        url_prefix: mode === 'path_replace' ? $('t-tr-prefix').value.trim() : '',
        prefix_to: mode === 'path_replace' ? $('t-tr-prefix-to').value.trim() : '',
        url_encode: mode === 'raw_path' ? undefined : $('t-tr-urlencode').checked,
      };
      const httpAuth = readTreeHTTPAuth();
      if (httpAuth) out.http_auth = httpAuth;
      return out;
    }

    const fsMode = $('t-fs-mode').value;
    return {
      ...base,
      source_dir: $('t-fs-source').value.trim(),
      mode: fsMode,
      public_url: fsMode === 'http_url' ? $('t-fs-public').value.trim() : '',
      url_prefix: fsMode === 'path_replace' ? $('t-fs-prefix').value.trim() : '',
      prefix_to: fsMode === 'path_replace' ? $('t-fs-prefix-to').value.trim() : '',
      url_encode: fsMode === 'raw_path' ? undefined : $('t-fs-urlencode').checked,
      sentinel_file: $('t-fs-sentinel').value.trim(),
      skip_symlinks: $('t-fs-skipsym').checked,
    };
  }

  function openCopyDialog(src) {
    copySrc = src;
    const existing = config?.tasks || tasks;
    let newId = `${src.id}-copy`;
    let n = 2;
    while (existing.some(t => t.id === newId)) newId = `${src.id}-copy-${n++}`;
    $('copy-id').value = newId;
    $('btn-copy-confirm').disabled = false;
    $('copy-mask').classList.add('show');
    $('copy-id').focus();
    $('copy-id').select();
  }

  // --- 轮询控制 ---
  function startPolling() {
    stopPolling();
    pollFastTimer = setInterval(() => {
      if (tasks.some(t => t.running)) refreshTasks().catch(() => {});
    }, 1000);
    pollSlowTimer = setInterval(() => {
      refreshTasks().catch(() => {});
    }, 12000);
    wishPollTimer = setInterval(() => {
      const hasActive = wishHistory.some(w => w.status === 'downloading' || w.status === 'scanning' || w.status === 'refreshing');
      if (currentView === 'wish' && hasActive) {
        refreshWishList().catch(() => {});
      }
    }, 4000);
  }

  function stopPolling() {
    clearInterval(pollFastTimer);
    clearInterval(pollSlowTimer);
    clearInterval(wishPollTimer);
    pollFastTimer = null;
    pollSlowTimer = null;
    wishPollTimer = null;
    stopLogPolling();
  }

  // --- 许愿中心 ---
  const WISH_STATUS_BADGE = {
    downloading: { label: '115 离线中', cls: 'src-openlist' },
    scanning: { label: '扫描 STRM & 补中字', cls: 'amber' },
    refreshing: { label: '刷新 Emby 中', cls: 'amber' },
    done: { label: '已入库 Emby', cls: 'green' },
    failed: { label: '失败', cls: 'red' },
  };

  function populateTargetSelects() {
    const html = wishTargets.map((t, i) =>
      `<option value="${i}">${esc(t.label)}</option>`
    ).join('');
    $('wish-target').innerHTML = html || '<option value="">请先配置 115 任务</option>';
    $('paste-target').innerHTML = html || '<option value="">请先配置 115 任务</option>';
  }

  function autoPickWishTarget(mediaType) {
    if (wishTargetTouched || !wishTargets.length) return;
    let idx = -1;
    if (mediaType === 'tv') {
      idx = wishTargets.findIndex(t => /tv|剧/i.test(t.task_id + ' ' + t.label));
    } else if (mediaType === 'movie') {
      idx = wishTargets.findIndex(t => /movie|电影/i.test(t.task_id + ' ' + t.label));
    }
    if (idx >= 0) $('wish-target').value = String(idx);
  }

  async function loadWishMetaAndHistory() {
    const [tData, list] = await Promise.all([
      api('/api/wish/targets'),
      api('/api/wish/list'),
    ]);
    wishTargets = Array.isArray(tData.targets) ? tData.targets : [];
    populateTargetSelects();

    const pills = [];
    if (tData.quota?.size) {
      pills.push(`<span class="badge green">115 剩余 ${esc(tData.quota.size)}</span>`);
    } else if (tData.quota_error) {
      pills.push(`<span class="badge red" title="${esc(tData.quota_error)}">115 未就绪</span>`);
    }
    if (tData.quark_tv?.healthy) {
      pills.push(`<button type="button" class="badge green badge-btn" data-open-quark-qr title="点击可重新扫码刷新夸克 302 登录">夸克 302 已就绪</button>`);
    } else {
      pills.push(`<button type="button" class="badge amber badge-btn" data-open-quark-qr title="点击扫码登录夸克 QuarkTV 302">⚠ 夸克 302 未登录（点此扫码）</button>`);
    }
    if (tData.quark_cookie_set) {
      pills.push(`<button type="button" class="badge green badge-btn" data-open-quark-webqr title="已开启 12 小时自动续期；点击可重新扫码刷新网页 Cookie">夸克一键秒存已就绪</button>`);
    } else {
      pills.push(`<button type="button" class="badge amber badge-btn" data-open-quark-webqr title="点击扫码自动获取网页 Cookie 并开启自动续期">📱 扫码开启夸克秒存</button>`);
    }
    pills.push(tData.pansou_configured
      ? '<span class="badge src-openlist">PanSou 中文聚合已接通</span>'
      : '<span class="badge gray">PanSou 未配置</span>');
    pills.push(tData.emby_configured
      ? '<span class="badge green">Emby 自动刷新已启用</span>'
      : '<span class="badge gray">Emby 未配置</span>');
    $('wish-status-pills').innerHTML = pills.join('');

    wishHistory = Array.isArray(list) ? list : [];
    renderWishHistory();
  }

  async function refreshWishList() {
    const list = await api('/api/wish/list');
    wishHistory = Array.isArray(list) ? list : [];
    renderWishHistory();
  }

  function renderWishSearchResults() {
    if (!wishSearchData) return;
    const { meta, results = [], source_counts = {}, warnings = [], elapsed_ms = 0 } = wishSearchData;

    const metaEl = $('wish-meta-box');
    const titleLine = [meta?.title, meta?.original_title && meta.original_title !== meta.title ? `(${meta.original_title})` : '', meta?.year ? `[${meta.year}]` : ''].filter(Boolean).join(' ');
    const existHTML = meta?.existing_local?.length
      ? `<div class="wish-dup-alert">⚠️ 本地媒体库疑似已有同名资源：${meta.existing_local.map(x => `<code>${esc(x)}</code>`).join(' ')}</div>`
      : '<div class="muted" style="font-size:12px">本地媒体库查重：暂未发现同名条目，可放心下载。</div>';
    const warnHTML = warnings.length
      ? `<div class="muted" style="font-size:11.5px;margin-top:4px">部分源提示：${esc(warnings.join(' · '))}</div>`
      : '';

    metaEl.innerHTML = `
      <div class="wish-meta-top">
        <strong>${esc(titleLine || meta?.query || '')}</strong>
        ${meta?.imdb_id ? `<span class="badge src-openlist">${esc(meta.imdb_id)}</span>` : ''}
        ${meta?.media_type ? `<span class="badge gray">${meta.media_type === 'tv' ? '剧集' : '电影'}</span>` : ''}
        <span class="muted" style="font-size:12px;margin-left:auto">耗时 ${(elapsed_ms / 1000).toFixed(1)}s · 共 ${results.length} 条去重结果</span>
      </div>
      ${existHTML}
      ${warnHTML}
    `;
    metaEl.classList.remove('hidden');

    // 更新筛选计数
    document.querySelectorAll('#wish-source-filters .pill').forEach(p => {
      const k = p.dataset.wsrc;
      const baseLabels = { all: '全部', pan115: '115 秒存', quark: '夸克 4K 秒存', cn_magnet: '中文磁力', tpb: '海盗湾', eztv: 'EZTV 美剧', mikan: '蜜柑动漫' };
      const cnt = k === 'all' ? results.length : (source_counts[k] || 0);
      p.textContent = `${baseLabels[k] || k} (${cnt})`;
      p.classList.toggle('active', k === wishSourceFilter);
    });

    const visible = wishSourceFilter === 'all' ? results : results.filter(r => r.source_group === wishSourceFilter);
    $('wish-result-summary').textContent = `当前显示 ${visible.length} 条（已自动过滤枪版并按画质/秒存/热度排序）`;
    $('wish-results-wrap').classList.remove('hidden');

    const box = $('wish-results-list');
    if (!visible.length) {
      box.innerHTML = '<div class="logs-empty">该分类下暂无结果，可切换「全部」或点击上方「去 SkrBT 网页搜」后通过「直贴磁力 / 115链」推送。</div>';
      return;
    }

    box.innerHTML = visible.map(r => {
      const is115 = r.kind === '115';
      const isQuark = r.kind === 'quark';
      const isInstant = is115 || isQuark;
      const actionLabel = isQuark ? '一键秒存夸克' : (is115 ? '一键秒存 115' : '推送 115 离线');
      return `<div class="wish-res-item ${isInstant ? 'is-115' : ''}">
        <div class="wish-res-main">
          <div class="wish-res-title">${esc(r.title)}</div>
          <div class="wish-res-meta">
            <span class="badge ${isQuark ? 'src-tree' : (is115 ? 'green' : 'src-openlist')}">${esc(r.source)}</span>
            ${r.quality ? `<span class="badge amber">${esc(r.quality)}</span>` : ''}
            ${r.size_text ? `<span class="stat-pill">${esc(r.size_text)}</span>` : ''}
            ${r.seeders > 0 ? `<span class="stat-pill ok">做种 ${r.seeders}</span>` : ''}
            ${(r.tags || []).map(tg => `<span class="badge gray">${esc(tg)}</span>`).join('')}
            ${r.publish_time ? `<span class="muted" style="font-size:11.5px">${esc(r.publish_time)}</span>` : ''}
          </div>
        </div>
        <div class="wish-res-actions">
          <button type="button" class="btn ${isInstant ? 'primary' : 'ghost'} sm" data-wish-pick="${esc(r.id)}">${actionLabel}</button>
          <button type="button" class="btn ghost sm" data-wish-copy="${esc(r.id)}" title="复制链接">复制</button>
        </div>
      </div>`;
    }).join('');
  }

  function renderWishHistory() {
    const box = $('wish-history-list');
    if (!wishHistory.length) {
      box.innerHTML = '<div class="logs-empty">暂无许愿记录，在上方输入片名搜索或直贴链接即可开始。</div>';
      return;
    }
    box.innerHTML = wishHistory.map(w => {
      const b = WISH_STATUS_BADGE[w.status] || { label: w.status, cls: 'gray' };
      const pct = Math.min(100, Math.max(0, Number(w.progress || 0)));
      const showBar = w.status === 'downloading' || w.status === 'scanning' || w.status === 'refreshing';
      const kindLabel = w.kind === 'quark' ? '夸克4K秒存' : (w.kind === '115' ? '115秒存' : '磁力离线');
      const followBadge = w.kind === 'quark'
        ? `<span class="badge ${w.auto_follow ? 'green' : 'gray'}">${w.auto_follow ? '自动追更中（每2h）' : '已暂停追更'}</span>`
        : '';
      return `<div class="wish-hist-row">
        <div class="wish-hist-main">
          <div class="wish-hist-head">
            <span class="badge ${b.cls}">${esc(b.label)}</span>
            <span class="badge ${w.kind === 'quark' ? 'src-tree' : 'gray'}">${kindLabel}</span>
            ${followBadge}
            ${w.follow_new_count > 0 ? `<span class="stat-pill ok">累计追更 +${w.follow_new_count}</span>` : ''}
            <strong>${esc(w.title)}</strong>
          </div>
          <div class="wish-hist-sub">
            <span>存放到：<code>${esc(w.target_path)}</code></span>
            ${w.size_text ? `<span>大小：${esc(w.size_text)}</span>` : ''}
            <span>时间：${esc(fmtTime(w.created_at))}</span>
            ${w.last_follow_at ? `<span>上次追更：${esc(fmtTime(w.last_follow_at))}</span>` : ''}
          </div>
          ${showBar ? `<div class="wish-prog-wrap"><div class="wish-prog-bar" style="width:${pct}%"></div></div>` : ''}
          ${w.message ? `<div class="wish-hist-msg">${esc(w.message)}</div>` : ''}
        </div>
        <div class="wish-hist-actions">
          ${w.kind === 'quark' ? `<button type="button" class="btn ghost sm" data-wish-follow="${esc(w.id)}" data-next-follow="${w.auto_follow ? '0' : '1'}">${w.auto_follow ? '暂停追更' : '开启追更'}</button>` : ''}
          ${w.target_task_id && w.status !== 'downloading' ? `<button type="button" class="btn ghost sm" data-wish-retry="${esc(w.id)}" title="重新刷新目录、扫描 STRM 并刷新 Emby">重扫入库</button>` : ''}
          <button type="button" class="btn danger sm" data-wish-del="${esc(w.id)}">移除</button>
        </div>
      </div>`;
    }).join('');
  }

  // --- reality TV (TVBox 追剧) ---
  async function loadTVBoxState() {
    tvboxState = await api('/api/tvbox/state');
    $('tvbox-autosync-enable').checked = !!tvboxState.auto_sync?.enable;
    $('tvbox-autosync-cats').value = (tvboxState.auto_sync?.categories || ['综艺', '真人秀']).join(', ');
    $('tvbox-autosync-limit').value = tvboxState.auto_sync?.limit || 30;
    $('tvbox-target-dir').value = tvboxState.target_dir || '/data/strm/reality TV';
    $('tvbox-proxy-mode').value = tvboxState.proxy_mode || 'proxy';
    $('tvbox-proxy-base').value = tvboxState.proxy_base_url || 'http://192.168.2.1:15000';
    renderTVBoxSites();
    renderTVBoxTracked();
  }

  function renderTVBoxSites() {
    const sites = tvboxState?.sites || [];
    const box = $('tvbox-sites-list');
    box.innerHTML = sites.map((s, idx) => `<div class="tvbox-site-row">
      <label class="checkbox-inline" style="min-width:120px">
        <input type="checkbox" data-tvsite-toggle="${idx}" ${s.enabled ? 'checked' : ''}>
        <strong>${esc(s.name)}</strong>
      </label>
      <code class="tvbox-site-api">${esc(s.api)}</code>
      <button type="button" class="btn ghost sm" data-tvsite-test="${idx}">测试</button>
    </div>`).join('');
  }

  function renderTVBoxTracked() {
    const list = tvboxState?.tracked || [];
    $('tvbox-tracked-count').textContent = list.length;
    const box = $('tvbox-tracked-list');
    if (!list.length) {
      box.innerHTML = '<div class="logs-empty">暂无已入库节目，点击右上角「立即追更 &amp; 同步最新综艺」或在上方搜索加入。</div>';
      return;
    }
    box.innerHTML = list.map(s => `<div class="wish-hist-row">
      ${s.pic ? `<img class="tvbox-thumb" src="${esc(s.pic)}" alt="" loading="lazy">` : ''}
      <div class="wish-hist-main">
        <div class="wish-hist-head">
          <span class="badge ${s.auto_follow ? 'green' : 'gray'}">${s.auto_follow ? '自动追更中' : '已暂停追更'}</span>
          ${s.type_name ? `<span class="badge src-openlist">${esc(s.type_name)}</span>` : ''}
          <strong>${esc(s.title)}</strong>
          ${s.year ? `<span class="muted" style="font-size:12px">(${esc(s.year)})</span>` : ''}
        </div>
        <div class="wish-hist-sub">
          <span>已入库 <strong>${s.episode_count}</strong> 集/期</span>
          ${s.remarks ? `<span>${esc(s.remarks)}</span>` : ''}
          <span>来源：${esc(s.site_name)}</span>
          <span>目录：<code>${esc(s.folder_name)}</code></span>
          <span>同步：${esc(fmtTime(s.last_sync_at))}</span>
        </div>
      </div>
      <div class="wish-hist-actions">
        <button type="button" class="btn ghost sm" data-tvshow-follow="${esc(s.key)}" data-next-follow="${s.auto_follow ? '0' : '1'}">${s.auto_follow ? '暂停追更' : '开启追更'}</button>
        <button type="button" class="btn danger sm" data-tvshow-del="${esc(s.key)}" data-tvshow-title="${esc(s.title)}">移除并删目录</button>
      </div>
    </div>`).join('');
  }

  function renderTVBoxSearchResults() {
    const box = $('tvbox-results-list');
    box.classList.remove('hidden');
    if (!tvboxSearchResults.length) {
      box.innerHTML = '<div class="logs-empty" style="grid-column:1/-1">未在当前采集源搜到该节目，可尝试缩短关键词或在下方启用更多备用源。</div>';
      return;
    }
    const trackedKeys = new Set((tvboxState?.tracked || []).map(x => x.key));
    box.innerHTML = tvboxSearchResults.slice(0, 40).map((it, idx) => {
      const k = `${it.site_key.toLowerCase()}:${it.vod_id}`;
      const added = trackedKeys.has(k);
      return `<div class="tvbox-card">
        ${it.pic ? `<img class="tvbox-poster" src="${esc(it.pic)}" alt="" loading="lazy">` : '<div class="tvbox-poster tvbox-poster-empty">无封面</div>'}
        <div class="tvbox-card-body">
          <div class="tvbox-card-title">${esc(it.title)}</div>
          <div class="wish-res-meta">
            <span class="badge src-openlist">${esc(it.site_name)}</span>
            ${it.type_name ? `<span class="badge gray">${esc(it.type_name)}</span>` : ''}
            ${it.year ? `<span class="badge gray">${esc(it.year)}</span>` : ''}
            <span class="stat-pill ok">${it.ep_count} 集/期</span>
          </div>
          ${it.remarks ? `<div class="muted" style="font-size:12px">${esc(it.remarks)}</div>` : ''}
          <div class="tvbox-card-foot">
            <button type="button" class="btn ghost sm" data-tvpreview-idx="${idx}">▶ 试播测试</button>
            <button type="button" class="btn ${added ? 'ghost' : 'primary'} sm" data-tvadd-idx="${idx}">${added ? '更新集数 ✓' : '加入 reality TV'}</button>
          </div>
        </div>
      </div>`;
    }).join('');
  }

  // --- 实时扫描与更新明细弹窗 ---
  function stopLogPolling() {
    clearInterval(logPollTimer);
    logPollTimer = null;
  }

  function matchLogFilter(ev) {
    if (activeLogFilter === 'all') return true;
    if (activeLogFilter === 'changes') {
      return ev.kind === 'created' || ev.kind === 'downloaded' || ev.kind === 'sub_fetched' || ev.kind === 'deleted';
    }
    if (activeLogFilter === 'subtitles') {
      return ev.kind === 'sub_fetched' || ev.kind === 'sub_miss';
    }
    return ev.kind === activeLogFilter;
  }

  function renderLogEvents(data) {
    const badge = $('logs-status-badge');
    if (data.running) {
      badge.textContent = data.sub_backfill
        ? '正在补全存量中文字幕'
        : (data.full_scan ? '正在强制全量重扫' : '正在增量扫描');
      badge.className = 'badge green';
    } else if (data.last_error) {
      badge.textContent = '上次运行异常';
      badge.className = 'badge red';
    } else if (data.last_end) {
      badge.textContent = '已完成 · ' + fmtTime(data.last_end);
      badge.className = 'badge gray';
    } else {
      badge.textContent = '尚未运行';
      badge.className = 'badge gray';
    }

    const curBar = $('logs-current-bar');
    if (data.running && data.current_dir) {
      curBar.classList.remove('hidden');
      $('logs-current-dir').textContent = data.current_dir;
    } else {
      curBar.classList.add('hidden');
    }

    const s = data.stats || {};
    $('logs-stats-bar').innerHTML = `
      <span class="stat-pill">检查目录 ${s.dirs_scanned ?? 0}</span>
      <span class="stat-pill ok">跳过未变目录 ${s.dirs_skipped ?? 0}</span>
      <span class="stat-pill">有效视频 ${s.scanned ?? 0}</span>
      <span class="stat-pill ok">新增 STRM ${s.created ?? 0}</span>
      <span class="stat-pill">跳过已有 ${s.skipped ?? 0}</span>
      <span class="stat-pill">伴生下载 ${s.downloaded ?? 0}</span>
      <span class="stat-pill ${s.sub_downloaded ? 'ok' : ''}">在线中字 ${s.sub_downloaded ?? 0}</span>
      <span class="stat-pill warn">过滤广告/小片 ${s.filtered ?? 0}</span>
      ${s.deleted ? `<span class="stat-pill err">同步删除 ${s.deleted}</span>` : ''}
      ${s.failed ? `<span class="stat-pill err">失败 ${s.failed}</span>` : ''}
    `;

    const listEl = $('logs-list');
    const visible = activeLogEvents.filter(matchLogFilter);
    if (!visible.length) {
      listEl.innerHTML = `<div class="logs-empty">${
        activeLogEvents.length
          ? '当前筛选分类下暂无记录（可切换上方「全部」查看）'
          : '暂无运行记录，点击「增量运行」后将实时展示目录对比与文件更新条目'
      }</div>`;
      return;
    }

    listEl.innerHTML = visible.map(ev => {
      const b = EVENT_BADGE[ev.kind] || EVENT_BADGE.info;
      return `<div class="log-row kind-${esc(ev.kind)}">
        <span class="log-time">${esc(fmtShortTime(ev.time))}</span>
        <span class="badge ${b.cls}">${esc(b.label)}</span>
        <span class="log-main">
          ${ev.path ? `<code class="log-path">${esc(ev.path)}</code>` : ''}
          ${ev.detail ? `<span class="log-detail">${esc(ev.detail)}</span>` : ''}
        </span>
      </div>`;
    }).join('');

    if ($('logs-autoscroll').checked) {
      listEl.scrollTop = listEl.scrollHeight;
    }
  }

  async function fetchActiveLogs() {
    if (!activeLogTaskId) return;
    const data = await api(`/api/tasks/${encodeURIComponent(activeLogTaskId)}/logs`);
    activeLogEvents = Array.isArray(data.events) ? data.events : [];
    renderLogEvents(data);
    if (!data.running && logPollTimer) {
      stopLogPolling();
      refreshTasks().catch(() => {});
    }
  }

  async function openLogsModal(taskId) {
    activeLogTaskId = taskId;
    activeLogEvents = [];
    const t = tasks.find(x => x.id === taskId);
    $('logs-title').textContent = `扫描与更新明细 · ${t?.name || taskId}`;
    $('logs-mask').classList.add('show');
    try {
      await fetchActiveLogs();
    } catch (err) {
      toast(err.message, true);
    }
    stopLogPolling();
    logPollTimer = setInterval(() => {
      if ($('logs-mask').classList.contains('show') && activeLogTaskId) {
        fetchActiveLogs().catch(() => {});
      }
    }, 1000);
  }

  function closeLogsModal() {
    $('logs-mask').classList.remove('show');
    activeLogTaskId = null;
    stopLogPolling();
  }

  async function bootstrapAuth() {
    try {
      const status = await fetch('/api/auth/status').then(r => r.json());
      authStatus = status;
      if (status.setup_required || (status.enabled && !status.authenticated)) {
        stopPolling();
        showAuthScreen(status);
        return;
      }
      showMainShell(status);
      await loadAllData();
      startPolling();
    } catch (e) {
      toast('初始化失败: ' + e.message, true);
    }
  }

  // --- 事件绑定 ---
  document.querySelectorAll('.theme-toggle-btn').forEach(btn => {
    btn.onclick = cycleTheme;
  });

  document.querySelectorAll('.toggle-vis').forEach(btn => {
    btn.onclick = () => {
      const input = $(btn.dataset.target);
      if (!input) return;
      const show = input.type === 'password';
      input.type = show ? 'text' : 'password';
      btn.textContent = show ? '隐藏' : '显示';
    };
  });

  document.querySelectorAll('.nav-item').forEach(btn => {
    btn.onclick = () => switchView(btn.dataset.view);
  });

  // 认证提交
  $('setup-form').onsubmit = async e => {
    e.preventDefault();
    showAuthAlert('');
    const setup_token = $('setup-token').value.trim();
    if (!setup_token) {
      showAuthAlert('请输入初始化令牌');
      return;
    }
    const username = $('setup-username').value.trim() || 'admin';
    const password = $('setup-password').value;
    const confirm = $('setup-password-confirm').value;
    if (password.length < 6) {
      showAuthAlert('密码长度至少为 6 位');
      return;
    }
    if (password !== confirm) {
      showAuthAlert('两次输入的密码不一致');
      return;
    }
    const btn = $('btn-setup-submit');
    btn.disabled = true;
    try {
      await api('/api/auth/setup', {
        method: 'POST',
        body: JSON.stringify({ username, password, setup_token }),
      });
      $('setup-form').reset();
      toast('管理员账号创建成功');
      await bootstrapAuth();
    } catch (err) {
      showAuthAlert(err.message);
    } finally {
      btn.disabled = false;
    }
  };

  $('btn-setup-skip').onclick = async () => {
    showAuthAlert('');
    const setup_token = $('setup-token').value.trim();
    if (!setup_token) {
      showAuthAlert('请输入初始化令牌');
      return;
    }
    const btn = $('btn-setup-skip');
    btn.disabled = true;
    try {
      await api('/api/auth/setup', {
        method: 'POST',
        body: JSON.stringify({ disable: true, setup_token }),
      });
      $('setup-form').reset();
      toast('已切换为免认证模式');
      await bootstrapAuth();
    } catch (err) {
      showAuthAlert(err.message);
    } finally {
      btn.disabled = false;
    }
  };

  $('login-form').onsubmit = async e => {
    e.preventDefault();
    showAuthAlert('');
    const btn = $('btn-login-submit');
    btn.disabled = true;
    try {
      await api('/api/auth/login', {
        method: 'POST',
        body: JSON.stringify({
          username: $('login-username').value.trim(),
          password: $('login-password').value,
          remember: $('login-remember').checked,
        }),
      });
      toast('登录成功');
      await bootstrapAuth();
    } catch (err) {
      showAuthAlert(err.message);
    } finally {
      btn.disabled = false;
    }
  };

  async function doLogout() {
    try {
      await api('/api/auth/logout', { method: 'POST' });
    } catch (_) {}
    stopPolling();
    toast('已退出登录');
    await bootstrapAuth();
  }
  $('btn-logout').onclick = doLogout;

  // 筛选与搜索
  $('source-filters').onclick = e => {
    const pill = e.target.closest('.pill');
    if (!pill) return;
    sourceFilter = pill.dataset.filter;
    currentPage = 1;
    document.querySelectorAll('#source-filters .pill').forEach(p => {
      p.classList.toggle('active', p === pill);
    });
    renderTasks();
  };
  $('task-search').oninput = e => {
    searchQuery = e.target.value || '';
    currentPage = 1;
    renderTasks();
  };

  // 全局数据源连接测试与保存
  function showInlineResult(el, ok, text) {
    el.classList.remove('hidden');
    el.className = 'inline-result ' + (ok ? 'ok' : 'err');
    el.textContent = (ok ? '✓ ' : '✗ ') + text;
  }

  $('btn-test-alist').onclick = async () => {
    const el = $('alist-test-result');
    el.classList.remove('hidden');
    el.className = 'inline-result';
    el.textContent = '正在测试 OpenList 连接…';
    try {
      const res = await api('/api/sources/test', {
        method: 'POST',
        body: JSON.stringify({
          source_type: 'openlist',
          base_url: $('alist-url').value.trim(),
          token: $('alist-token').value.trim(),
          user_agent: $('alist-ua').value.trim(),
        }),
      });
      showInlineResult(el, true, `${res.message}${res.details?.base_path ? `（base_path: ${res.details.base_path}）` : ''}`);
    } catch (e) {
      showInlineResult(el, false, e.message);
    }
  };

  $('btn-save-global').onclick = async () => {
    try {
      await updateConfig(next => {
        next.server = { ...(next.server || {}), listen: $('server-listen').value.trim() || ':8080' };
        next.alist = {
          base_url: $('alist-url').value.trim(),
          token: $('alist-token').value.trim(),
          user_agent: $('alist-ua').value.trim(),
          wait_time: parseInt($('alist-wait').value, 10) || 0,
        };
        next.subtitle = {
          assrt_token: $('sub-assrt-token').value.trim(),
          wait_ms: Math.max(0, parseInt($('sub-wait-ms').value, 10) || 1500),
        };
        next.emby = {
          url: $('emby-url').value.trim(),
          api_key: $('emby-key').value.trim(),
        };
        next.wishlist = {
          pansou_url: $('wish-pansou-url').value.trim(),
          cookie_115: $('wish-cookie115').value.trim(),
          quark_cookie: $('wish-quark-cookie').value.trim(),
          torznab_url: $('wish-torznab-url').value.trim(),
          torznab_key: $('wish-torznab-key').value.trim(),
        };
      });
      toast('全局配置已保存并热加载');
    } catch (e) {
      toast(e.message, true);
    }
  };

  $('btn-test-emby').onclick = async () => {
    const el = $('emby-test-result');
    el.classList.remove('hidden');
    el.className = 'inline-result';
    el.textContent = '正在测试 Emby 连接…';
    try {
      const res = await api('/api/emby/test', {
        method: 'POST',
        body: JSON.stringify({
          url: $('emby-url').value.trim(),
          api_key: $('emby-key').value.trim(),
        }),
      });
      showInlineResult(el, true, res.message || 'Emby 连接成功');
    } catch (e) {
      showInlineResult(el, false, e.message);
    }
  };

  // 许愿中心交互
  $('wish-target').onchange = () => { wishTargetTouched = true; };
  $('wish-query').oninput = e => {
    const q = e.target.value.trim();
    $('wish-skrbt-link').href = q ? `https://skrbtwo.cc/search?keyword=${encodeURIComponent(q)}` : 'https://skrbtwo.cc/';
  };

  $('wish-search-form').onsubmit = async e => {
    e.preventDefault();
    const query = $('wish-query').value.trim();
    if (!query) {
      toast('请输入要许愿的片名或剧名', true);
      return;
    }
    const btn = $('btn-wish-search');
    btn.disabled = true;
    btn.textContent = '并发搜种中…';
    wishSourceFilter = 'all';
    try {
      wishSearchData = await api('/api/wish/search', {
        method: 'POST',
        body: JSON.stringify({ query, category: $('wish-cat').value }),
      });
      autoPickWishTarget(wishSearchData.meta?.media_type);
      renderWishSearchResults();
      if (!wishSearchData.results?.length) {
        toast('未搜到结果，可尝试更换关键词或点「去 SkrBT 网页搜」直贴磁力链');
      }
    } catch (err) {
      toast('搜索失败: ' + err.message, true);
    } finally {
      btn.disabled = false;
      btn.textContent = '搜索资源';
    }
  };

  $('wish-source-filters').onclick = e => {
    const pill = e.target.closest('.pill');
    if (!pill) return;
    wishSourceFilter = pill.dataset.wsrc;
    renderWishSearchResults();
  };

  $('wish-results-list').onclick = async e => {
    const btn = e.target.closest('button');
    if (!btn || !wishSearchData) return;
    const { wishPick, wishCopy } = btn.dataset;
    const item = (wishSearchData.results || []).find(r => r.id === (wishPick || wishCopy));
    if (!item) return;

    if (wishCopy) {
      try {
        await navigator.clipboard.writeText(item.url);
        toast('已复制资源链接');
      } catch {
        toast('复制失败，请手动复制', true);
      }
      return;
    }
    if (wishPick) {
      let target = wishTargets[parseInt($('wish-target').value, 10)];
      if (item.kind === 'quark' && (!target || target.cloud !== 'quark')) {
        const qTarget = wishTargets.find(t => t.cloud === 'quark');
        if (qTarget) target = qTarget;
      } else if (item.kind !== 'quark' && target && target.cloud === 'quark') {
        const c115Target = wishTargets.find(t => t.cloud !== 'quark');
        if (c115Target) target = c115Target;
      }
      if (!target) {
        toast('请先选择存放位置', true);
        return;
      }
      btn.disabled = true;
      const oldText = btn.textContent;
      btn.textContent = (item.kind === '115' || item.kind === 'quark') ? '正在秒存…' : '提交中…';
      try {
        await api('/api/wish/submit', {
          method: 'POST',
          body: JSON.stringify({
            title: item.title,
            kind: item.kind,
            source: item.source,
            url: item.url,
            password: item.password || '',
            size_text: item.size_text || '',
            target_path: target.source_path,
            target_task_id: target.task_id || '',
            target_label: target.label,
          }),
        });
        toast((item.kind === '115' || item.kind === 'quark')
          ? `已 0 秒秒存到 ${target.source_path}，正在自动入库并刷新 Emby！`
          : `已推送 115 离线（目标 ${target.source_path}），完成后自动扫库刷新 Emby`);
        await refreshWishList();
        btn.textContent = '已提交 ✓';
      } catch (err) {
        toast(err.message, true);
        btn.disabled = false;
        btn.textContent = oldText;
      }
    }
  };

  $('btn-wish-refresh-list').onclick = () => refreshWishList().then(() => toast('已刷新许愿进度')).catch(err => toast(err.message, true));

  $('btn-wish-follow-now').onclick = async () => {
    const btn = $('btn-wish-follow-now');
    btn.disabled = true;
    btn.textContent = '正在检查新期数…';
    try {
      const sum = await api('/api/wish/follow-now', { method: 'POST' });
      const msg = sum.new_files > 0
        ? `夸克追更完成：检查 ${sum.checked} 部，发现 ${sum.updated} 部更新（+${sum.new_files} 个新文件，已自动入库并刷新 Emby）`
        : `夸克追更检查完成：已检查 ${sum.checked} 部，暂无新更新`;
      toast(msg);
      await refreshWishList();
    } catch (err) {
      toast('检查追更失败：' + err.message, true);
    } finally {
      btn.disabled = false;
      btn.textContent = '🔄 立即检查夸克追更';
    }
  };

  // --- 夸克网盘 QuarkTV 302 扫码登录管理 ---
  async function loadQuarkStatusCard() {
    const el = $('quark-status-line');
    if (!el) return;
    el.classList.remove('hidden');
    el.className = 'inline-result';
    el.textContent = '正在检测 Alist QuarkTV 302 挂载状态…';
    try {
      const res = await api('/api/quark/status');
      const tv = res.tv || {};
      const parts = [];
      if (tv.healthy) {
        parts.push(`QuarkTV 302 直链正常（${tv.mount_path || '/quark'}）`);
      } else {
        parts.push(`QuarkTV 302 未就绪：${tv.message || '请重新扫码登录'}`);
      }
      if (res.quota?.total_text) {
        parts.push(`网页秒存已就绪（${res.quota.member_type || '会员'} · 剩余 ${res.quota.free_text} / 总 ${res.quota.total_text}）`);
      } else if (res.quota_error) {
        parts.push(`网页 Cookie 异常：${res.quota_error}`);
      } else if (!res.cookie_set) {
        parts.push('未填网页 Cookie（仅影响一键秒存，不影响 302 播放）');
      }
      showInlineResult(el, !!tv.healthy, parts.join(' ｜ '));
    } catch (err) {
      showInlineResult(el, false, err.message);
    }
  }

  function setQuarkQRStatus(msg, tone) {
    const el = $('quark-qr-status');
    el.textContent = msg;
    el.className = 'tvbox-preview-status' + (tone ? ' ' + tone : '');
  }

  let quarkQRMode = 'tv'; // 'tv' | 'web'
  let quarkWebToken = '';
  let quarkWebPollTimer = null;

  function stopQuarkWebPoll() {
    clearInterval(quarkWebPollTimer);
    quarkWebPollTimer = null;
    quarkWebToken = '';
  }

  function closeQuarkQRModal() {
    stopQuarkWebPoll();
    $('quark-qr-mask').classList.remove('show');
  }

  async function requestQuarkQRCode() {
    stopQuarkWebPoll();
    const img = $('quark-qr-img');
    img.classList.add('hidden');
    if (quarkQRMode === 'web') {
      $('quark-qr-title').textContent = '夸克网页 Cookie 扫码获取（自动续期）';
      $('quark-qr-desc').innerHTML = '请使用手机 <strong>夸克 App</strong> 扫描下方二维码并点确认；扫码成功后将<strong>自动写入 Cookie 并开启每 12 小时保活与滑动续期</strong>，无需 F12。';
      $('btn-quark-qr-confirm').classList.add('hidden');
      setQuarkQRStatus('正在向夸克申请网页扫码二维码…');
      try {
        const res = await api('/api/quark/webqr/start', { method: 'POST' });
        quarkWebToken = res.token || '';
        img.src = res.qr_data_url;
        img.classList.remove('hidden');
        setQuarkQRStatus('请用手机「夸克 App」扫码并点击确认，系统正在自动检测…', 'warn');
        quarkWebPollTimer = setInterval(async () => {
          if (!quarkWebToken) return;
          try {
            const pr = await api('/api/quark/webqr/poll', {
              method: 'POST',
              body: JSON.stringify({ token: quarkWebToken }),
            });
            if (pr.status === 'ok') {
              stopQuarkWebPoll();
              setQuarkQRStatus('✅ ' + (pr.message || '网页 Cookie 已自动保存并开启续期！'), 'ok');
              toast(pr.message || '夸克网页 Cookie 已自动保存');
              await loadAllData().catch(() => {});
              loadQuarkStatusCard().catch(() => {});
              if (currentView === 'wish') loadWishMetaAndHistory().catch(() => {});
              setTimeout(closeQuarkQRModal, 1100);
            } else if (pr.status === 'expired') {
              stopQuarkWebPoll();
              setQuarkQRStatus('⚠ 二维码已过期，请点左下角「刷新二维码」重新生成', 'err');
            } else if (pr.status === 'scanned') {
              setQuarkQRStatus('📱 ' + pr.message, 'warn');
            }
          } catch (e) {
            stopQuarkWebPoll();
            setQuarkQRStatus('❌ 检测失败：' + e.message, 'err');
          }
        }, 2000);
      } catch (err) {
        setQuarkQRStatus('❌ 获取二维码失败：' + err.message, 'err');
      }
      return;
    }

    $('quark-qr-title').textContent = '夸克网盘 QuarkTV（302）扫码登录';
    $('quark-qr-desc').innerHTML = '请使用手机 <strong>夸克 App</strong>（已登录 88VIP 账号）扫描下方二维码并点击确认授权；授权完成后点下方「我已扫码，确认激活」即可恢复 302 真直链。';
    $('btn-quark-qr-confirm').classList.remove('hidden');
    setQuarkQRStatus('正在向 Alist 申请最新夸克 TV 登录二维码…');
    try {
      const st = await api('/api/quark/qr/start', { method: 'POST' });
      if (st.qr_data_url) {
        img.src = st.qr_data_url;
        img.classList.remove('hidden');
        setQuarkQRStatus('请用手机「夸克 App」扫码并在手机端点击确认授权，然后点下方「我已扫码，确认激活」', 'warn');
      } else if (st.healthy) {
        setQuarkQRStatus('✅ QuarkTV 302 已处于登录可用状态', 'ok');
      } else {
        setQuarkQRStatus('未能获取二维码：' + (st.message || '请稍后重试'), 'err');
      }
    } catch (err) {
      setQuarkQRStatus('❌ 获取二维码失败：' + err.message, 'err');
    }
  }

  function openQuarkQRModal(mode) {
    quarkQRMode = mode === 'web' ? 'web' : 'tv';
    $('quark-qr-mask').classList.add('show');
    requestQuarkQRCode();
  }

  $('btn-quark-check').onclick = () => loadQuarkStatusCard();
  $('btn-quark-qr-open').onclick = () => openQuarkQRModal('tv');
  $('btn-quark-webqr-open').onclick = () => openQuarkQRModal('web');
  $('wish-status-pills').onclick = e => {
    if (e.target.closest('[data-open-quark-webqr]')) {
      openQuarkQRModal('web');
    } else if (e.target.closest('[data-open-quark-qr]')) {
      openQuarkQRModal('tv');
    }
  };
  $('btn-quark-qr-refresh').onclick = requestQuarkQRCode;
  $('btn-quark-qr-close').onclick = closeQuarkQRModal;
  $('btn-quark-qr-cancel').onclick = closeQuarkQRModal;
  $('quark-qr-mask').onclick = e => { if (e.target === $('quark-qr-mask')) closeQuarkQRModal(); };
  $('btn-quark-qr-confirm').onclick = async () => {
    const btn = $('btn-quark-qr-confirm');
    btn.disabled = true;
    btn.textContent = '正在激活验证…';
    try {
      const st = await api('/api/quark/qr/confirm', { method: 'POST' });
      if (st.healthy) {
        setQuarkQRStatus('✅ 夸克 QuarkTV 302 直链登录成功并已生效！', 'ok');
        toast('夸克 QuarkTV 302 直链已激活');
        setTimeout(closeQuarkQRModal, 900);
        loadQuarkStatusCard().catch(() => {});
        if (currentView === 'wish') loadWishMetaAndHistory().catch(() => {});
      } else {
        setQuarkQRStatus('⚠ ' + (st.message || '尚未确认扫码，请确认手机端已点同意后再试'), 'warn');
      }
    } catch (err) {
      setQuarkQRStatus('❌ 激活失败：' + err.message, 'err');
    } finally {
      btn.disabled = false;
      btn.textContent = '✅ 我已扫码，确认激活';
    }
  };

  $('wish-history-list').onclick = async e => {
    const btn = e.target.closest('button');
    if (!btn) return;
    const { wishRetry, wishDel, wishFollow, nextFollow } = btn.dataset;
    if (wishFollow) {
      btn.disabled = true;
      try {
        await api(`/api/wish/${encodeURIComponent(wishFollow)}/follow`, {
          method: 'PUT',
          body: JSON.stringify({ auto_follow: nextFollow === '1' }),
        });
        toast(nextFollow === '1' ? '已开启每 2 小时自动增量追更' : '已暂停自动追更');
        await refreshWishList();
      } catch (err) {
        toast(err.message, true);
        btn.disabled = false;
      }
      return;
    }
    if (wishRetry) {
      btn.disabled = true;
      try {
        await api(`/api/wish/${encodeURIComponent(wishRetry)}/retry`, { method: 'POST' });
        toast('已重新触发增量扫描与 Emby 刷新');
        await refreshWishList();
      } catch (err) {
        toast(err.message, true);
        btn.disabled = false;
      }
    } else if (wishDel) {
      btn.disabled = true;
      try {
        await api(`/api/wish/${encodeURIComponent(wishDel)}`, { method: 'DELETE' });
        await refreshWishList();
      } catch (err) {
        toast(err.message, true);
        btn.disabled = false;
      }
    }
  };

  // 直贴磁力 / 115 分享链弹窗
  $('btn-wish-paste').onclick = () => {
    $('paste-url').value = '';
    $('paste-pwd').value = '';
    $('paste-title').value = $('wish-query').value.trim();
    $('paste-target').value = $('wish-target').value;
    $('paste-mask').classList.add('show');
    $('paste-url').focus();
  };
  $('btn-paste-close').onclick = () => $('paste-mask').classList.remove('show');
  $('btn-paste-cancel').onclick = () => $('paste-mask').classList.remove('show');
  $('paste-mask').onclick = e => { if (e.target === $('paste-mask')) $('paste-mask').classList.remove('show'); };
  $('btn-paste-submit').onclick = async () => {
    const url = $('paste-url').value.trim();
    if (!url) {
      toast('请粘贴磁力链接或 115 分享链接', true);
      return;
    }
    const target = wishTargets[parseInt($('paste-target').value, 10)];
    if (!target) {
      toast('请选择存放位置', true);
      return;
    }
    const btn = $('btn-paste-submit');
    btn.disabled = true;
    try {
      await api('/api/wish/submit', {
        method: 'POST',
        body: JSON.stringify({
          title: $('paste-title').value.trim(),
          url,
          password: $('paste-pwd').value.trim(),
          source: '手动直贴',
          target_path: target.source_path,
          target_task_id: target.task_id || '',
          target_label: target.label,
        }),
      });
      $('paste-mask').classList.remove('show');
      toast(`已推送到 115（目标 ${target.source_path}），完成后自动入库并刷新 Emby`);
      await refreshWishList();
    } catch (err) {
      toast(err.message, true);
    } finally {
      btn.disabled = false;
    }
  };

  // reality TV (TVBox) 交互
  $('tvbox-search-form').onsubmit = async e => {
    e.preventDefault();
    const query = $('tvbox-query').value.trim();
    if (!query) {
      toast('请输入综艺或剧集名称', true);
      return;
    }
    const btn = $('btn-tvbox-search');
    btn.disabled = true;
    btn.textContent = '搜索中…';
    try {
      const res = await api('/api/tvbox/search', { method: 'POST', body: JSON.stringify({ query }) });
      tvboxSearchResults = Array.isArray(res.results) ? res.results : [];
      const warnEl = $('tvbox-search-warn');
      if (res.warnings?.length) {
        warnEl.textContent = '部分源提示：' + res.warnings.join(' · ');
        warnEl.classList.remove('hidden');
      } else {
        warnEl.classList.add('hidden');
      }
      renderTVBoxSearchResults();
    } catch (err) {
      toast(err.message, true);
    } finally {
      btn.disabled = false;
      btn.textContent = '搜索在线源';
    }
  };

  let tvboxPreviewItem = null;
  let tvboxPreviewHls = null;
  let hlsJsPromise = null;

  function ensureHlsJs() {
    if (window.Hls) return Promise.resolve(window.Hls);
    if (hlsJsPromise) return hlsJsPromise;
    const urls = [
      'https://cdn.staticfile.net/hls.js/1.5.15/hls.min.js',
      'https://cdn.jsdelivr.net/npm/hls.js@1.5.15/dist/hls.min.js',
      'https://unpkg.com/hls.js@1.5.15/dist/hls.min.js',
    ];
    hlsJsPromise = new Promise((resolve, reject) => {
      let i = 0;
      const tryNext = () => {
        if (i >= urls.length) {
          hlsJsPromise = null;
          reject(new Error('无法加载 hls.js 播放组件，请改用 Safari 试播'));
          return;
        }
        const sc = document.createElement('script');
        sc.src = urls[i++];
        sc.onload = () => (window.Hls ? resolve(window.Hls) : tryNext());
        sc.onerror = () => { sc.remove(); tryNext(); };
        document.head.appendChild(sc);
      };
      tryNext();
    });
    return hlsJsPromise;
  }

  function setPreviewStatus(msg, tone) {
    const el = $('tvbox-preview-status');
    el.textContent = msg;
    el.className = 'tvbox-preview-status' + (tone ? ' ' + tone : '');
  }

  function stopTVBoxPreviewMedia() {
    if (tvboxPreviewHls) {
      try { tvboxPreviewHls.destroy(); } catch {}
      tvboxPreviewHls = null;
    }
    const video = $('tvbox-preview-video');
    if (video) {
      video.onplaying = null;
      video.onloadedmetadata = null;
      video.onerror = null;
      try { video.pause(); } catch {}
      video.removeAttribute('src');
      try { video.load(); } catch {}
    }
  }

  function closeTVBoxPreview() {
    stopTVBoxPreviewMedia();
    tvboxPreviewItem = null;
    $('tvbox-preview-mask').classList.remove('show');
  }

  async function loadTVBoxPreviewEpisode(item, epIdx) {
    stopTVBoxPreviewMedia();
    setPreviewStatus('正在解析去广告 M3U8 并预热线路…');
    $('tvbox-preview-badges').innerHTML = '';

    try {
      const res = await api('/api/tvbox/preview', {
        method: 'POST',
        body: JSON.stringify({ site_key: item.site_key, vod_id: item.vod_id, ep: epIdx || 1 }),
      });
      if (!tvboxPreviewItem || tvboxPreviewItem.vod_id !== item.vod_id || tvboxPreviewItem.site_key !== item.site_key) {
        return; // 用户已关闭或切换
      }

      // 渲染分集下拉
      const sel = $('tvbox-preview-ep');
      sel.innerHTML = (res.episodes || []).map(ep =>
        `<option value="${ep.index}" ${ep.index === res.episode_index ? 'selected' : ''}>第${ep.index}集 · ${esc(ep.name)}</option>`
      ).join('');

      // 渲染流诊断标签
      const badges = [];
      badges.push(`<span class="stat-pill ok">已去广告 ${res.ads_stripped} 片</span>`);
      badges.push(`<span class="stat-pill ${res.encrypted ? 'warn' : 'ok'}">${res.encrypted ? '🔒 AES-128 加密' : '🔓 无加密标准流'}</span>`);
      if (res.ts_host) badges.push(`<span class="stat-pill">CDN: ${esc(res.ts_host)}</span>`);
      badges.push(`<span class="stat-pill">${res.segments} 个分片</span>`);
      $('tvbox-preview-badges').innerHTML = badges.join('');

      if (res.warning) {
        setPreviewStatus('⚠ ' + res.warning + '，正在尝试加载画面…', 'warn');
      } else {
        setPreviewStatus('M3U8 已就绪，正在缓冲首帧视频…');
      }

      const video = $('tvbox-preview-video');
      const onReady = () => {
        setPreviewStatus(`✅ 试播成功（${res.episode_name}，画面已加载，可放心点右下角加入 reality TV）`, 'ok');
      };
      video.onloadedmetadata = onReady;
      video.onplaying = onReady;
      video.onerror = () => {
        const code = video.error ? `code=${video.error.code}` : '';
        setPreviewStatus(`❌ 当前浏览器无法播放该源（${code || '视频流加载失败'}），建议换「魔都资源」或「最大资源」再试`, 'err');
      };

      const canNativeHls = !!video.canPlayType('application/vnd.apple.mpegurl');
      if (canNativeHls) {
        video.src = res.play_url;
        video.play().catch(() => {
          setPreviewStatus('已就绪，请点击播放器中间的 ▶ 按钮开始试播（移动端需手动触发）', 'warn');
        });
      } else {
        const Hls = await ensureHlsJs();
        if (!Hls.isSupported()) {
          setPreviewStatus('❌ 当前浏览器不支持 HLS 播放，请用 Safari / Chrome 测试', 'err');
          return;
        }
        const hls = new Hls({ maxBufferLength: 15, enableWorker: true });
        tvboxPreviewHls = hls;
        hls.on(Hls.Events.MANIFEST_PARSED, () => {
          video.play().catch(() => {
            setPreviewStatus('已解析清单，请点击播放器 ▶ 按钮开始试播', 'warn');
          });
        });
        hls.on(Hls.Events.ERROR, (_, data) => {
          if (data?.fatal) {
            setPreviewStatus(`❌ 试播失败（${data.type}: ${data.details}），建议换「魔都资源」或「最大资源」`, 'err');
            try { hls.destroy(); } catch {}
            tvboxPreviewHls = null;
          }
        });
        hls.loadSource(res.play_url);
        hls.attachMedia(video);
      }
    } catch (err) {
      setPreviewStatus('❌ 解析流失败：' + err.message, 'err');
    }
  }

  function openTVBoxPreview(item) {
    tvboxPreviewItem = item;
    $('tvbox-preview-title').textContent = `试播测试 · ${item.title}`;
    $('tvbox-preview-sub').textContent = `${item.site_name} · ${item.type_name || '在线源'} · 共 ${item.ep_count} 集/期${item.remarks ? ' · ' + item.remarks : ''}`;
    const addBtn = $('btn-tvbox-preview-add');
    addBtn.disabled = false;
    addBtn.textContent = '确认加入 reality TV';
    $('tvbox-preview-mask').classList.add('show');
    loadTVBoxPreviewEpisode(item, 1);
  }

  $('tvbox-preview-ep').onchange = e => {
    if (!tvboxPreviewItem) return;
    const ep = parseInt(e.target.value, 10) || 1;
    loadTVBoxPreviewEpisode(tvboxPreviewItem, ep);
  };
  $('btn-tvbox-preview-close').onclick = closeTVBoxPreview;
  $('btn-tvbox-preview-cancel').onclick = closeTVBoxPreview;
  $('tvbox-preview-mask').onclick = e => { if (e.target === $('tvbox-preview-mask')) closeTVBoxPreview(); };
  $('btn-tvbox-preview-add').onclick = async () => {
    if (!tvboxPreviewItem) return;
    const item = tvboxPreviewItem;
    const btn = $('btn-tvbox-preview-add');
    btn.disabled = true;
    btn.textContent = '正在入库…';
    try {
      const res = await api('/api/tvbox/add', {
        method: 'POST',
        body: JSON.stringify({ site_key: item.site_key, vod_id: item.vod_id, auto_follow: true }),
      });
      toast(`已加入 reality TV（${res.show?.title || item.title}，新增 ${res.new_episodes} 集并已通知 Emby 刷新）`);
      closeTVBoxPreview();
      await loadTVBoxState();
      renderTVBoxSearchResults();
    } catch (err) {
      toast(err.message, true);
      btn.disabled = false;
      btn.textContent = '确认加入 reality TV';
    }
  };

  $('tvbox-results-list').onclick = async e => {
    const prevBtn = e.target.closest('button[data-tvpreview-idx]');
    if (prevBtn) {
      const item = tvboxSearchResults[parseInt(prevBtn.dataset.tvpreviewIdx, 10)];
      if (item) openTVBoxPreview(item);
      return;
    }
    const btn = e.target.closest('button[data-tvadd-idx]');
    if (!btn) return;
    const item = tvboxSearchResults[parseInt(btn.dataset.tvaddIdx, 10)];
    if (!item) return;
    btn.disabled = true;
    btn.textContent = '正在入库…';
    try {
      const res = await api('/api/tvbox/add', {
        method: 'POST',
        body: JSON.stringify({ site_key: item.site_key, vod_id: item.vod_id, auto_follow: true }),
      });
      toast(`已加入 reality TV（${res.show?.title || item.title}，新增 ${res.new_episodes} 集并已通知 Emby 刷新）`);
      await loadTVBoxState();
      renderTVBoxSearchResults();
    } catch (err) {
      toast(err.message, true);
      btn.disabled = false;
      btn.textContent = '加入 reality TV';
    }
  };

  $('btn-tvbox-sync').onclick = async () => {
    const btn = $('btn-tvbox-sync');
    btn.disabled = true;
    btn.textContent = '正在同步最新综艺与追更…';
    try {
      const sum = await api('/api/tvbox/sync', { method: 'POST' });
      toast(`同步完成：检查追更 ${sum.checked_shows} 部，新入库 ${sum.added_shows} 部，新增 ${sum.new_episodes} 集/期`);
      await loadTVBoxState();
    } catch (err) {
      toast(err.message, true);
    } finally {
      btn.disabled = false;
      btn.textContent = '立即追更 & 同步最新综艺';
    }
  };

  $('btn-tvbox-reload').onclick = () => loadTVBoxState().then(() => toast('已刷新列表')).catch(err => toast(err.message, true));

  $('tvbox-tracked-list').onclick = async e => {
    const btn = e.target.closest('button');
    if (!btn) return;
    const { tvshowFollow, nextFollow, tvshowDel, tvshowTitle } = btn.dataset;
    if (tvshowFollow) {
      btn.disabled = true;
      try {
        await api(`/api/tvbox/shows/${encodeURIComponent(tvshowFollow)}/follow`, {
          method: 'PUT',
          body: JSON.stringify({ auto_follow: nextFollow === '1' }),
        });
        await loadTVBoxState();
      } catch (err) {
        toast(err.message, true);
        btn.disabled = false;
      }
    } else if (tvshowDel) {
      if (!confirm(`确定手动移除「${tvshowTitle}」并删除其在 reality TV 下的本地 STRM 目录？`)) return;
      btn.disabled = true;
      try {
        await api(`/api/tvbox/shows/${encodeURIComponent(tvshowDel)}?delete_files=1`, { method: 'DELETE' });
        toast('已移除并通知 Emby 刷新');
        await loadTVBoxState();
      } catch (err) {
        toast(err.message, true);
        btn.disabled = false;
      }
    }
  };

  $('tvbox-sites-list').onclick = async e => {
    const testBtn = e.target.closest('button[data-tvsite-test]');
    if (testBtn && tvboxState?.sites) {
      const s = tvboxState.sites[parseInt(testBtn.dataset.tvsiteTest, 10)];
      if (!s) return;
      testBtn.disabled = true;
      testBtn.textContent = '测速中…';
      try {
        const res = await api('/api/tvbox/test', { method: 'POST', body: JSON.stringify(s) });
        toast(`${s.name}：${res.message}`);
      } catch (err) {
        toast(`${s.name} 不可用：${err.message}`, true);
      } finally {
        testBtn.disabled = false;
        testBtn.textContent = '测试';
      }
    }
  };

  $('tvbox-sites-list').onchange = e => {
    const cb = e.target.closest('input[data-tvsite-toggle]');
    if (!cb || !tvboxState?.sites) return;
    const idx = parseInt(cb.dataset.tvsiteToggle, 10);
    if (tvboxState.sites[idx]) tvboxState.sites[idx].enabled = cb.checked;
  };

  $('btn-tvbox-import').onclick = async () => {
    const url = $('tvbox-import-url').value.trim();
    if (!url) {
      toast('请输入开源 TVBox JSON 配置链接', true);
      return;
    }
    const btn = $('btn-tvbox-import');
    btn.disabled = true;
    try {
      const res = await api('/api/tvbox/import', { method: 'POST', body: JSON.stringify({ url }) });
      const existing = tvboxState?.sites || [];
      const seen = new Set(existing.map(x => x.api.toLowerCase().replace(/\/+$/, '')));
      let added = 0;
      for (const s of (res.sites || [])) {
        const norm = s.api.toLowerCase().replace(/\/+$/, '');
        if (!seen.has(norm)) {
          existing.push(s);
          seen.add(norm);
          added++;
        }
      }
      tvboxState.sites = existing;
      renderTVBoxSites();
      toast(`已解析 ${res.count} 个 CMS 源（新增 ${added} 个），请点「保存 TVBox 设置」生效`);
    } catch (err) {
      toast(err.message, true);
    } finally {
      btn.disabled = false;
    }
  };

  $('btn-tvbox-save-cfg').onclick = async () => {
    try {
      const cats = $('tvbox-autosync-cats').value.split(',').map(s => s.trim()).filter(Boolean);
      await updateConfig(next => {
        next.tvbox = {
          ...(next.tvbox || {}),
          target_dir: $('tvbox-target-dir').value.trim() || '/data/strm/reality TV',
          proxy_mode: $('tvbox-proxy-mode').value || 'proxy',
          proxy_base_url: $('tvbox-proxy-base').value.trim(),
          auto_sync: {
            enable: $('tvbox-autosync-enable').checked,
            categories: cats.length ? cats : ['综艺', '真人秀'],
            limit: Math.max(1, parseInt($('tvbox-autosync-limit').value, 10) || 30),
            recent_hours: 168,
          },
          sites: tvboxState?.sites || [],
        };
      });
      await loadTVBoxState();
      toast('TVBox 设置已保存并热加载');
    } catch (err) {
      toast(err.message, true);
    }
  };

  // 安全设置与密码修改
  $('btn-gen-apikey').onclick = () => {
    const bytes = new Uint8Array(24);
    crypto.getRandomValues(bytes);
    const hex = Array.from(bytes, b => b.toString(16).padStart(2, '0')).join('');
    $('sec-api-key').value = 'sgk_' + hex;
    toast('已生成新 API Key，请点击「保存安全策略」生效');
  };

  $('btn-copy-apikey').onclick = async () => {
    const val = $('sec-api-key').value.trim();
    if (!val) {
      toast('当前没有可复制的 API Key', true);
      return;
    }
    try {
      await navigator.clipboard.writeText(val);
      toast('已复制 API Key');
    } catch {
      $('sec-api-key').select();
      toast('请手动复制输入框内容');
    }
  };

  $('btn-save-auth-settings').onclick = async () => {
    try {
      const payload = {
        session_hours: parseInt($('sec-session-hours').value, 10) || 168,
      };
      if (!authStatus?.env_auth_managed) {
        payload.enabled = $('sec-enabled').checked;
      }
      if (!authStatus?.env_api_key) {
        payload.api_key = $('sec-api-key').value.trim();
      }
      await api('/api/auth/settings', { method: 'PUT', body: JSON.stringify(payload) });
      toast('安全策略已保存');
      await bootstrapAuth();
    } catch (e) {
      toast(e.message, true);
    }
  };

  $('password-form').onsubmit = async e => {
    e.preventDefault();
    const p1 = $('sec-new-pass').value;
    const p2 = $('sec-new-pass2').value;
    if (p1 !== p2) {
      toast('两次输入的新密码不一致', true);
      return;
    }
    try {
      await api('/api/auth/password', {
        method: 'POST',
        body: JSON.stringify({
          current_password: $('sec-cur-pass').value,
          username: $('sec-username').value.trim(),
          new_password: p1,
        }),
      });
      toast('账号密码已更新');
      await bootstrapAuth();
      switchView('security');
    } catch (err) {
      toast(err.message, true);
    }
  };

  // 任务弹窗交互
  $('btn-new-task').onclick = () => openTaskModal(null);
  $('btn-cancel-task').onclick = () => $('modal-mask').classList.remove('show');
  $('btn-close-task').onclick = () => $('modal-mask').classList.remove('show');
  $('modal-mask').onclick = e => { if (e.target === $('modal-mask')) $('modal-mask').classList.remove('show'); };

  $('t-source-tabs').onclick = e => {
    const tab = e.target.closest('.source-tab');
    if (!tab) return;
    setModalSourceType(tab.dataset.source);
  };
  $('t-ol-mode').onchange = syncModeFields;
  $('t-ol-dirdiff').onchange = () => {
    $('ol-dirdiff-depth-wrap').classList.toggle('hidden', !$('t-ol-dirdiff').checked);
  };
  $('btn-preset-excludes').onclick = () => {
    const presets = ['更多无水印', 'www.4ksj.net_发布', '/sample/'];
    const cur = $('t-excludes').value.split(',').map(s => s.trim()).filter(Boolean);
    const merged = [...cur];
    for (const p of presets) {
      if (!merged.some(x => x.toLowerCase() === p.toLowerCase())) merged.push(p);
    }
    $('t-excludes').value = merged.join(', ');
  };
  $('t-tr-urlencode').onchange = () => { trUrlEncodeTouched = true; };
  $('t-fs-urlencode').onchange = () => { fsUrlEncodeTouched = true; };
  $('t-tr-mode').onchange = () => {
    trUrlEncodeTouched = false;
    const m = $('t-tr-mode').value;
    if (m === 'http_url') $('t-tr-urlencode').checked = true;
    if (m === 'path_replace') $('t-tr-urlencode').checked = isHTTPPrefix($('t-tr-prefix-to').value);
    syncModeFields();
  };
  $('t-tr-prefix-to').oninput = () => {
    if ($('t-tr-mode').value === 'path_replace' && !trUrlEncodeTouched) {
      $('t-tr-urlencode').checked = isHTTPPrefix($('t-tr-prefix-to').value);
    }
  };
  $('t-fs-mode').onchange = () => {
    fsUrlEncodeTouched = false;
    const m = $('t-fs-mode').value;
    if (m === 'http_url') $('t-fs-urlencode').checked = true;
    if (m === 'path_replace') $('t-fs-urlencode').checked = isHTTPPrefix($('t-fs-prefix-to').value);
    syncModeFields();
  };
  $('t-fs-prefix-to').oninput = () => {
    if ($('t-fs-mode').value === 'path_replace' && !fsUrlEncodeTouched) {
      $('t-fs-urlencode').checked = isHTTPPrefix($('t-fs-prefix-to').value);
    }
  };

  document.querySelectorAll('.cron-chips .chip').forEach(btn => {
    btn.onclick = () => { $('t-cron').value = btn.dataset.cron || ''; };
  });
  $('t-sync').onchange = () => {
    $('t-min-videos-wrap').classList.toggle('hidden', !$('t-sync').checked);
  };
  $('t-dl-enable').onchange = () => {
    $('dl-field').classList.toggle('hidden', !$('t-dl-enable').checked);
  };
  $('t-autosub-enable').onchange = () => {
    $('autosub-field').classList.toggle('hidden', !$('t-autosub-enable').checked);
  };

  $('btn-test-task-source').onclick = async () => {
    const msg = $('task-source-test-msg');
    msg.textContent = '正在探测数据源…';
    msg.className = 'muted';
    try {
      let body = { use_saved: true, source_type: editingSourceType };
      if (editingSourceType === 'openlist') {
        body = { ...body, source_dir: $('t-ol-source').value.trim() };
      } else if (editingSourceType === 'tree_115') {
        const mode = $('t-tr-mode').value;
        body = {
          ...body,
          mode,
          tree_file: $('t-tr-file').value.trim(),
          source_dir: $('t-tr-source').value.trim(),
          public_url: mode === 'http_url' ? $('t-tr-public').value.trim() : '',
        };
        const httpAuth = readTreeHTTPAuth();
        if (httpAuth) body.http_auth = httpAuth;
      } else {
        body = {
          ...body,
          source_dir: $('t-fs-source').value.trim(),
          sentinel_file: $('t-fs-sentinel').value.trim(),
        };
      }
      const res = await api('/api/sources/test', { method: 'POST', body: JSON.stringify(body) });
      msg.textContent = '✓ ' + res.message;
      msg.className = 'test-ok';
    } catch (e) {
      msg.textContent = '✗ ' + e.message;
      msg.className = 'test-err';
    }
  };

  $('btn-save-task').onclick = async () => {
    const task = buildTaskFromModal();
    if (!task.id || !task.source_dir || !task.target_dir) {
      toast('任务 ID、源目录、输出目录为必填项', true);
      return;
    }
    try {
      await updateConfig(next => {
        const list = next.tasks || [];
        if (editingId === null) {
          if (list.some(t => t.id === task.id)) throw new Error('任务 ID 已存在');
          next.tasks = [...list, task];
        } else {
          if (!list.some(t => t.id === editingId)) throw new Error('任务已被删除，无法保存');
          next.tasks = list.map(t => (t.id === editingId ? task : t));
        }
      });
      $('modal-mask').classList.remove('show');
      toast('任务已保存并热加载');
    } catch (e) {
      toast(e.message, true);
    }
  };

  // 复制弹窗
  $('btn-copy-cancel').onclick = () => $('copy-mask').classList.remove('show');
  $('btn-copy-close').onclick = () => $('copy-mask').classList.remove('show');
  $('copy-mask').onclick = e => { if (e.target === $('copy-mask')) $('copy-mask').classList.remove('show'); };
  $('btn-copy-confirm').onclick = async () => {
    const btn = $('btn-copy-confirm');
    const newId = $('copy-id').value.trim();
    if (!newId) {
      toast('任务 ID 不能为空', true);
      return;
    }
    btn.disabled = true;
    try {
      let createdTask = null;
      await updateConfig(next => {
        const list = next.tasks || [];
        if (list.some(t => t.id === newId)) throw new Error('任务 ID 已存在');
        const srcTask = list.find(t => t.id === copySrc.id);
        if (!srcTask) throw new Error('原任务已不存在');
        const dup = JSON.parse(JSON.stringify(srcTask));
        dup.id = newId;
        dup.name = `${srcTask.name || srcTask.id} 副本`;
        dup.enabled = false;
        dup.sync_delete = false;
        dup.cron = '';
        next.tasks = [...list, dup];
        createdTask = dup;
      });
      $('copy-mask').classList.remove('show');
      toast('任务已复制');
      if (createdTask) openTaskModal(createdTask);
    } catch (err) {
      toast(err.message, true);
      btn.disabled = false;
    }
  };

  // 日志弹窗事件
  $('btn-logs-close').onclick = closeLogsModal;
  $('logs-mask').onclick = e => { if (e.target === $('logs-mask')) closeLogsModal(); };
  $('btn-logs-refresh').onclick = () => fetchActiveLogs().catch(err => toast(err.message, true));
  $('logs-kind-filters').onclick = e => {
    const pill = e.target.closest('.pill');
    if (!pill) return;
    activeLogFilter = pill.dataset.lkind;
    document.querySelectorAll('#logs-kind-filters .pill').forEach(p => {
      p.classList.toggle('active', p === pill);
    });
    fetchActiveLogs().catch(() => {});
  };

  // 任务列表按钮委托
  $('task-list').onclick = async e => {
    const btn = e.target.closest('button');
    if (!btn) return;
    const { run, runFull, subfill, logs, edit, del, toggle, copy } = btn.dataset;
    if (run || runFull) {
      const targetId = run || runFull;
      const isFull = !!runFull;
      if (isFull && !confirm(`确定对任务「${targetId}」执行强制全量重扫？\n（将忽略历史目录快照遍历全部子目录，并重新刷新目录时间快照）`)) {
        return;
      }
      btn.disabled = true;
      try {
        const url = `/api/tasks/${encodeURIComponent(targetId)}/run${isFull ? '?full=1' : ''}`;
        await api(url, { method: 'POST' });
        toast(isFull ? '已启动强制全量重扫' : '任务已启动，正在打开实时明细…');
        await refreshTasks();
        openLogsModal(targetId);
      } catch (err) {
        toast(err.message, true);
        btn.disabled = false;
      }
    } else if (subfill) {
      const force = !!e.shiftKey;
      if (force && !confirm(`确定对任务「${subfill}」忽略冷却缓存，强制重试全部无字幕存量资源？`)) {
        return;
      }
      btn.disabled = true;
      try {
        const url = `/api/tasks/${encodeURIComponent(subfill)}/subtitles${force ? '?force=1' : ''}`;
        await api(url, { method: 'POST' });
        toast(force ? '已启动强制全量字幕重试…' : '已启动存量中文字幕补全，正在打开实时明细…');
        await refreshTasks();
        openLogsModal(subfill);
      } catch (err) {
        toast(err.message, true);
        btn.disabled = false;
      }
    } else if (logs) {
      openLogsModal(logs);
    } else if (toggle) {
      btn.disabled = true;
      try {
        let enabledAfter = false;
        await updateConfig(next => {
          const list = next.tasks || [];
          const target = list.find(t => t.id === toggle);
          if (!target) throw new Error('任务不存在');
          enabledAfter = target.enabled === false;
          next.tasks = list.map(t => (t.id === toggle ? { ...t, enabled: enabledAfter } : t));
        });
        toast(enabledAfter ? '任务已启用' : '任务已禁用');
      } catch (err) {
        toast(err.message, true);
        btn.disabled = false;
      }
    } else if (copy) {
      const src = (config?.tasks || tasks).find(t => t.id === copy);
      if (src) openCopyDialog(src);
    } else if (edit) {
      const t = (config?.tasks || []).find(item => item.id === edit) || tasks.find(item => item.id === edit);
      if (t) openTaskModal(t);
    } else if (del) {
      if (!confirm(`确定删除任务「${del}」？（不会删除已生成的本地 .strm 文件）`)) return;
      btn.disabled = true;
      try {
        await updateConfig(next => {
          next.tasks = (next.tasks || []).filter(t => t.id !== del);
        });
        toast('任务已删除');
      } catch (err) {
        toast(err.message, true);
        btn.disabled = false;
      }
    }
  };

  // --- 启动入口 ---
  (async () => {
    applyTheme(getTheme());
    try {
      const ver = await fetch('/api/version').then(r => r.json());
      $('app-version').textContent = 'v' + (ver.version || 'dev');
    } catch (_) {}
    await bootstrapAuth();
  })();
})();
