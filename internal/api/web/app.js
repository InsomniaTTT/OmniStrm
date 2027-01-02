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

  const THEME_MODES = ['light', 'gb', 'dark'];
  const THEME_TEXT = {
    light: '像素：明亮',
    gb: '像素：掌机绿',
    dark: '像素：暗夜',
  };

  let authStatus = null;
  let config = null;
  let tasks = [];
  let editingId = null;
  let editingSourceType = 'openlist';
  let trUrlEncodeTouched = false;
  let fsUrlEncodeTouched = false;
  let copySrc = null;
  let currentView = 'discover';
  let currentSettingsTab = 'media';
  let currentTVTab = 'series';
  let tvTrackerState = null;
  let tvTrackerLibrary = [];
  let editingTVShowId = null;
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
  let wishPollTimer = null;
  let recent4kData = null;
  let recent4kSourceFilter = 'all';
  let recent4kLoading = false;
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

  // --- 主题管理（默认 16-bit 像素明亮风格，告别暗黑默认） ---
  function getTheme() {
    const saved = localStorage.getItem('strm_gen_theme');
    return THEME_MODES.includes(saved) ? saved : 'light';
  }

  function applyTheme(mode) {
    if (!THEME_MODES.includes(mode)) mode = 'light';
    document.documentElement.setAttribute('data-theme', mode);
    localStorage.setItem('strm_gen_theme', mode);
    document.querySelectorAll('.theme-toggle-btn').forEach(btn => {
      btn.textContent = btn.id === 'btn-theme-auth'
        ? (mode === 'gb' ? 'GB' : mode === 'dark' ? '☾' : '☀')
        : THEME_TEXT[mode];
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
      $('auth-title').textContent = '初始化 OmniStrm';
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
      $('auth-title').textContent = '登录 OmniStrm';
      $('auth-subtitle').textContent = '全能影视发现、追更与 STRM 控制台';
      $('setup-form').classList.add('hidden');
      $('login-form').classList.remove('hidden');
      $('login-username').value = '';
      $('login-password').value = '';
    }
  }

  function showMainShell(status) {
    if (document.activeElement && typeof document.activeElement.blur === 'function') {
      document.activeElement.blur();
    }
    $('auth-screen').classList.add('hidden');
    $('app-shell').classList.remove('hidden');
    window.scrollTo(0, 0);

    const authed = !!status.enabled;
    $('account-username').textContent = authed ? `管理员 · ${status.username || 'admin'}` : '免认证模式（内网）';
    $('btn-logout').classList.toggle('hidden', !authed);
  }

  function switchSettingsTab(tab) {
    currentSettingsTab = tab || 'media';
    document.querySelectorAll('#settings-subtabs .pill').forEach(p => {
      p.classList.toggle('active', p.dataset.stab === currentSettingsTab);
    });
    document.querySelectorAll('.settings-pane').forEach(pane => {
      pane.classList.toggle('hidden', pane.dataset.spane !== currentSettingsTab);
    });
    $('btn-save-global')?.classList.toggle('hidden', currentSettingsTab === 'security');
    if (currentSettingsTab === 'media') {
      loadDeleteSyncState().catch(() => {});
    } else if (currentSettingsTab === 'cloud') {
      loadQuarkStatusCard().catch(() => {});
    } else if (currentSettingsTab === 'notify') {
      loadDaily4KState().catch(() => {});
    }
  }

  function switchTVTab(tab) {
    currentTVTab = tab === 'reality' ? 'reality' : 'series';
    document.querySelectorAll('#tv-subtabs .pill').forEach(p => {
      p.classList.toggle('active', p.dataset.tvtab === currentTVTab);
    });
    $('tv-pane-series')?.classList.toggle('hidden', currentTVTab !== 'series');
    $('tv-pane-reality')?.classList.toggle('hidden', currentTVTab !== 'reality');
    if (currentTVTab === 'series') {
      loadTVTrackerState().catch(() => {});
    } else {
      loadTVBoxState().catch(() => {});
    }
  }

  function showDiscoverMode(mode) {
    const isSearch = mode === 'search';
    $('discover-recent-panel')?.classList.toggle('hidden', isSearch);
    $('discover-search-panel')?.classList.toggle('hidden', !isSearch);
  }

  function switchView(view) {
    if (view === 'wish' || view === 'recent4k') view = 'discover';
    if (view === 'sources') { view = 'settings'; switchSettingsTab('media'); }
    if (view === 'security') { view = 'settings'; switchSettingsTab('security'); }
    currentView = view;
    ['discover', 'tvbox', 'tasks', 'settings'].forEach(v => {
      const el = $(`view-${v}`);
      if (!el) return;
      el.classList.toggle('hidden', v !== view);
      el.classList.toggle('active', v === view);
    });
    document.querySelectorAll('.nav-item').forEach(btn => {
      btn.classList.toggle('active', btn.dataset.view === view);
    });
    if (view === 'discover') {
      loadWishMetaAndHistory().catch(() => {});
      ensureRecent4KLoaded(false).catch(() => {});
    } else if (view === 'tvbox') {
      switchTVTab(currentTVTab);
    } else if (view === 'settings') {
      switchSettingsTab(currentSettingsTab);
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
    if ($('wish-adult-vod-dir')) $('wish-adult-vod-dir').value = config.wishlist?.adult_vod_dir || '';
    renderAdultVodSites();
    $('emby-url').value = config.emby?.url || '';
    $('emby-key').value = config.emby?.api_key || '';

    const ds = config.delete_sync || {};
    $('delsync-enable').checked = !!ds.enable;
    $('delsync-mode').value = ds.mode === 'auto' ? 'auto' : 'confirm';
    $('delsync-max-batch').value = ds.max_batch ?? 0;
    $('delsync-remove-empty').checked = ds.remove_empty_dir !== false;
    $('delsync-emby-prefix').value = ds.emby_path_prefix || '/media';
    $('delsync-local-prefix').value = ds.local_path_prefix || '/data/strm';
    $('delsync-token').value = ds.webhook_token || '';
    updateDeleteSyncWebhookURL();

    $('server-listen').value = config.server?.listen || ':8080';

    const n = config.notify || {};
    const d4 = n.daily_4k || {};
    $('notify-public-url').value = n.public_url || location.origin;
    $('notify-bark-url').value = n.bark_url || '';
    $('notify-serverchan-keys').value = n.serverchan_keys || '';
    $('notify-wecom-webhook').value = n.wecom_webhook || '';
    $('notify-pushplus-token').value = n.pushplus_token || '';
    $('notify-pushplus-topic').value = n.pushplus_topic || '';
    $('daily4k-enable').checked = d4.enable !== false;
    $('daily4k-time').value = d4.time || '09:00';
    $('daily4k-days').value = String(d4.days || 30);
    $('daily4k-year-scope').value = d4.year_scope || 'recent2y';
    $('daily4k-min-rating').value = String(d4.min_rating === undefined || d4.min_rating === 0 ? 6.0 : (d4.min_rating < 0 ? 0 : d4.min_rating));
    $('daily4k-hide-local').checked = d4.hide_local !== false;
    $('daily4k-send-empty').checked = !!d4.send_when_empty;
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
    if ($('kpi-cron')) $('kpi-cron').textContent = `${cronCount} 个已设置定时`;
    $('kpi-failed').textContent = failedCount;
    $('kpi-failed-wrap')?.classList.toggle('has-err', failedCount > 0);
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
          ? '补全中文字幕中…'
          : (t.full_scan ? '全量重扫中…' : (t.dir_diff ? '增量扫描中…' : '扫描中…'));
        const parts = [];
        if (s.scanned) parts.push(`视频 ${s.scanned}`);
        if (!t.sub_backfill && s.created) parts.push(`新增 ${s.created}`);
        if (s.sub_downloaded) parts.push(`中字 ${s.sub_downloaded}`);
        if (s.failed) parts.push(`失败 ${s.failed}`);
        statusHTML = `<span class="status-line is-running">
          <span class="spinner"></span>
          <strong>${esc(modeText)}</strong>
          ${parts.length ? `<span>${esc(parts.join(' · '))}</span>` : ''}
        </span>`;
      } else if (t.last_error) {
        statusHTML = `<span class="status-line err">上次失败：${esc(t.last_error)}</span>`;
      } else if (t.last_end) {
        const parts = [`上次 ${fmtTime(t.last_end)}`];
        if (s.created) parts.push(`新增 ${s.created}`);
        if (s.sub_downloaded) parts.push(`中字 ${s.sub_downloaded}`);
        if (s.skipped) parts.push(`跳过 ${s.skipped}`);
        if (s.failed) parts.push(`失败 ${s.failed}`);
        if (t.next_run) parts.push(`下次 ${fmtShortTime(t.next_run)}`);
        statusHTML = `<span class="status-line">${esc(parts.join(' · '))}</span>`;
      }

      // 空闲时收起实时日志预览，只在运行中展开，大幅减少视觉噪声
      let liveActivityHTML = '';
      const recents = Array.isArray(t.recent_events) ? t.recent_events : [];
      if (t.running) {
        const curLine = t.current_dir
          ? `<div class="live-cur-dir">正在检查：<code>${esc(t.current_dir)}</code></div>`
          : '';
        const itemsHTML = recents.slice(-4).map(ev => {
          const b = EVENT_BADGE[ev.kind] || EVENT_BADGE.info;
          return `<div class="live-ev-row">
            <span class="live-ev-time">${esc(fmtShortTime(ev.time))}</span>
            <span class="badge ${b.cls}">${esc(b.label)}</span>
            <code class="live-ev-path">${esc(ev.path || '—')}</code>
          </div>`;
        }).join('');
        if (curLine || itemsHTML) {
          liveActivityHTML = `<div class="task-live-box">${curLine}${itemsHTML ? `<div class="live-ev-list">${itemsHTML}</div>` : ''}</div>`;
        }
      }

      const runBtnLabel = (srcType === 'openlist' && t.dir_diff) ? '增量运行' : '运行';
      const isOff = t.enabled === false;
      const disabledAttr = (t.running || isOff) ? 'disabled' : '';
      const keyTags = [];
      if (isOff) {
        keyTags.push('<span class="badge red">已禁用</span>');
      } else {
        if (t.cron) keyTags.push(`<span class="badge gray" title="Cron: ${esc(t.cron)}">定时</span>`);
        if (srcType === 'openlist' && t.dir_diff) keyTags.push('<span class="badge green">增量</span>');
        if (t.auto_subtitle?.enable) keyTags.push('<span class="badge gray">自动中字</span>');
      }

      return `<article class="task ${isOff ? 'is-disabled' : ''}">
        <div class="task-head">
          <span class="name">${esc(t.name || t.id)}</span>
          <span class="badge src-${esc(srcType)}">${esc(SOURCE_LABEL[srcType] || srcType)}</span>
          ${keyTags.join('')}
        </div>
        <div class="task-path-line">
          <code>${esc(t.source_dir)}</code>
          <span>→</span>
          <code>${esc(t.target_dir)}</code>
        </div>
        ${liveActivityHTML}
        <div class="task-foot">
          ${statusHTML}
          <div class="task-actions">
            <button type="button" class="btn ghost sm" data-run="${esc(t.id)}" ${disabledAttr}>${runBtnLabel}</button>
            <button type="button" class="btn ghost sm" data-logs="${esc(t.id)}">日志</button>
            <div class="task-more-wrap">
              <button type="button" class="btn ghost sm" data-task-more title="更多操作" aria-label="更多操作">···</button>
              <div class="task-more-menu">
                ${(srcType === 'openlist' && t.dir_diff) ? `<button type="button" class="task-more-item" data-run-full="${esc(t.id)}" ${disabledAttr}>全量重扫</button>` : ''}
                <button type="button" class="task-more-item" data-subfill="${esc(t.id)}" ${disabledAttr}>补全中文字幕</button>
                <div class="task-more-sep"></div>
                <button type="button" class="task-more-item" data-edit="${esc(t.id)}">编辑任务</button>
                <button type="button" class="task-more-item" data-copy="${esc(t.id)}">复制任务</button>
                <button type="button" class="task-more-item" data-toggle="${esc(t.id)}">${isOff ? '启用任务' : '禁用任务'}</button>
                <div class="task-more-sep"></div>
                <button type="button" class="task-more-item danger" data-del="${esc(t.id)}">删除任务</button>
              </div>
            </div>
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
      refreshBroadcastDiff(false).catch(() => {});
    }, 12000);
    wishPollTimer = setInterval(() => {
      const hasActive = wishHistory.some(w => w.status === 'downloading' || w.status === 'scanning' || w.status === 'refreshing');
      if ((currentView === 'discover' || $('queue-mask')?.classList.contains('show')) && hasActive) {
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

  function shortTargetLabel(t) {
    const raw = String(t?.label || t?.source_path || '').trim();
    const stripped = raw.replace(/\s*\(\/[^)]*\)\s*$/, '').trim();
    if (stripped && stripped.length <= 18) return stripped;
    const seg = String(t?.source_path || '').split('/').filter(Boolean).pop();
    return seg || stripped || raw;
  }

  function pickDefaultTargetIdx(kind, mediaType) {
    if (!wishTargets.length) return -1;
    const isQuark = kind === 'quark';
    const pool = wishTargets
      .map((t, i) => ({ t, i }))
      .filter(({ t }) => (isQuark ? t.cloud === 'quark' : t.cloud !== 'quark'));
    if (!pool.length) return 0;
    if (!isQuark) {
      if (mediaType === 'adult') {
        const ad = pool.find(({ t }) => /xxx|adult|18\+|nsfw|私密/i.test((t.task_id || '') + ' ' + (t.label || '') + ' ' + (t.source_path || '')));
        if (ad) return ad.i;
      } else if (mediaType === 'tv') {
        const tv = pool.find(({ t }) => /tv|剧|综艺|动漫|anime/i.test((t.task_id || '') + ' ' + (t.label || '')));
        if (tv) return tv.i;
      } else if (mediaType === 'movie') {
        const mv = pool.find(({ t }) => /movie|电影/i.test((t.task_id || '') + ' ' + (t.label || '')));
        if (mv) return mv.i;
      }
    }
    return pool[0].i;
  }

  function buildItemTargetSelectHTML(kind, mediaType) {
    if (!wishTargets.length) {
      return '<select class="item-target-select" aria-label="存放位置" disabled><option value="">未配置目录</option></select>';
    }
    const isQuark = kind === 'quark';
    let pool = wishTargets
      .map((t, i) => ({ t, i }))
      .filter(({ t }) => (isQuark ? t.cloud === 'quark' : t.cloud !== 'quark'));
    if (!pool.length) pool = wishTargets.map((t, i) => ({ t, i }));
    const defIdx = pickDefaultTargetIdx(kind, mediaType);
    const opts = pool.map(({ t, i }) =>
      `<option value="${i}"${i === defIdx ? ' selected' : ''} title="${esc(t.label)}">${esc(shortTargetLabel(t))}</option>`
    ).join('');
    return `<select class="item-target-select" aria-label="存放位置" title="选择存放位置">${opts}</select>`;
  }

  function populateTargetSelects() {
    const html = wishTargets.map((t, i) =>
      `<option value="${i}">${esc(t.label)}</option>`
    ).join('');
    const pasteEl = $('paste-target');
    if (pasteEl) {
      const prev = pasteEl.value;
      pasteEl.innerHTML = html || '<option value="">请先配置 115 任务</option>';
      if (prev && wishTargets[parseInt(prev, 10)]) {
        pasteEl.value = prev;
      } else {
        const defIdx = pickDefaultTargetIdx('115', 'movie');
        if (defIdx >= 0) pasteEl.value = String(defIdx);
      }
    }
    if (recent4kData) renderRecent4K();
    if (wishSearchData) renderWishSearchResults();
  }

  async function loadWishMetaAndHistory() {
    const [tData, list] = await Promise.all([
      api('/api/wish/targets'),
      api('/api/wish/list'),
    ]);
    wishTargets = Array.isArray(tData.targets) ? tData.targets : [];
    populateTargetSelects();

    const parts = [];
    if (tData.quota?.size) {
      parts.push(`<span class="health-item ok">115 剩余 ${esc(tData.quota.size)}</span>`);
    } else if (tData.quota_error) {
      parts.push(`<span class="health-action" title="${esc(tData.quota_error)}">115 未就绪</span>`);
    }
    if (tData.quark_tv?.healthy) {
      parts.push(`<span class="health-item ok">夸克 302 正常</span>`);
    } else {
      parts.push(`<button type="button" class="health-action" data-open-quark-qr>夸克 302 未登录 · 扫码</button>`);
    }
    if (!tData.quark_cookie_set) {
      parts.push(`<button type="button" class="health-action" data-open-quark-webqr>扫码开启夸克秒存</button>`);
    }
    if (tData.emby_configured) {
      parts.push(`<span class="health-item ok">Emby 自动刷新</span>`);
    }
    $('wish-status-pills').innerHTML = parts.join('<span class="muted">·</span>');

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
    const terms = Array.isArray(meta?.search_terms) ? meta.search_terms.filter(Boolean) : [];
    const fuzzyHTML = terms.length && (terms.length > 1 || (meta?.query && terms[0].toLowerCase() !== meta.query.trim().toLowerCase()))
      ? `<div class="muted" style="font-size:11.5px;margin-top:3px">已智能联想检索词：${terms.map(t => `<code>${esc(t)}</code>`).join(' ')}</div>`
      : '';
    const existHTML = meta?.existing_local?.length
      ? `<div class="wish-dup-alert">本地媒体库疑似已有：${meta.existing_local.map(x => `<code>${esc(x)}</code>`).join(' ')}</div>`
      : '';
    const warnHTML = warnings.length
      ? `<div class="muted" style="font-size:11.5px;margin-top:2px">部分源提示：${esc(warnings.join(' · '))}</div>`
      : '';

    const isAdult = meta?.media_type === 'adult';
    const hasAdultVodSites = (config?.wishlist?.adult_vod_sites || []).some(s => s.enabled && s.api);
    const adultVodHintHTML = (isAdult && !hasAdultVodSites)
      ? `<div class="muted" style="font-size:11.5px;margin-top:3px">想直接浏览器内在线试播？<a href="#" id="link-goto-adult-vod-cfg" style="color:var(--accent)">点此前往「系统设置 → 搜种 &amp; 字幕」添加自定义私密在线源 →</a></div>`
      : '';

    metaEl.innerHTML = `
      <div class="wish-meta-top">
        <strong>${esc(titleLine || meta?.query || '')}</strong>
        ${meta?.imdb_id ? `<span class="badge src-openlist">${esc(meta.imdb_id)}</span>` : ''}
        <span class="muted" style="font-size:12px;margin-left:auto">${(elapsed_ms / 1000).toFixed(1)}s · ${results.length} 条</span>
      </div>
      ${fuzzyHTML}
      ${adultVodHintHTML}
      ${existHTML}
      ${warnHTML}
    `;
    metaEl.classList.remove('hidden');
    const gotoVodLink = $('link-goto-adult-vod-cfg');
    if (gotoVodLink) {
      gotoVodLink.onclick = ev => {
        ev.preventDefault();
        switchView('settings');
        switchSettingsTab('search');
        setTimeout(() => $('adult-vod-api')?.focus(), 120);
      };
    }

    document.querySelectorAll('#wish-source-filters .pill').forEach(p => {
      const k = p.dataset.wsrc;
      const baseLabels = { all: '全部', pan115: '115 秒存', quark: '夸克 4K', cn_magnet: '中文磁力', tpb: '海盗湾', eztv: 'EZTV', mikan: '蜜柑', adult_vod: '在线源', javdb: 'JavDB', knaben: 'Knaben', sukebei: 'Sukebei', dht: 'DHT 磁力' };
      const cnt = k === 'all' ? results.length : (source_counts[k] || 0);
      p.textContent = `${baseLabels[k] || k} (${cnt})`;
      p.classList.toggle('active', k === wishSourceFilter);
      p.classList.toggle('hidden', k !== 'all' && cnt === 0 && k !== wishSourceFilter);
    });

    const cnOnlyBtn = $('btn-wish-cn-only');
    if (cnOnlyBtn) {
      cnOnlyBtn.classList.toggle('hidden', !isAdult);
      cnOnlyBtn.classList.toggle('active', !!wishCNOnly);
    }

    let visible = wishSourceFilter === 'all' ? results : results.filter(r => r.source_group === wishSourceFilter);
    if (isAdult && wishCNOnly) {
      visible = visible.filter(r => hasCJK(r.title));
    }
    $('wish-results-wrap').classList.remove('hidden');

    const effectiveView = isAdult ? 'list' : wishViewMode;
    document.querySelectorAll('#wish-view-toggle .pill').forEach(p => {
      p.classList.toggle('active', p.dataset.wview === effectiveView);
    });

    const box = $('wish-results-list');
    if (!visible.length) {
      wishSearchGroups = [];
      box.className = 'r4k-grid';
      $('wish-result-summary').textContent = '当前分类下暂无结果';
      box.innerHTML = '<div class="logs-empty" style="grid-column:1/-1">该分类下暂无结果，可切换「全部」或通过「直贴链接」提交。</div>';
      return;
    }

    if (effectiveView === 'list') {
      wishSearchGroups = [];
      box.className = 'wish-results-list';
      $('wish-result-summary').textContent = `列表视图：显示 ${visible.length} 条原始资源（已过滤枪版，优先画质与秒存）`;
      const mediaHint = meta?.media_type || $('wish-cat')?.value || 'all';
      box.innerHTML = visible.map(r => {
        const isVod = r.kind === 'vod';
        const is115 = r.kind === '115';
        const isQuark = r.kind === 'quark';
        const isInstant = is115 || isQuark || isVod;
        const actionLabel = isQuark ? '秒存夸克' : (is115 ? '秒存 115' : '离线 115');
        const specBits = [];
        if (r.quality) specBits.push(r.quality);
        if (r.size_text) specBits.push(r.size_text);
        if (r.seeders > 0) specBits.push(`做种 ${r.seeders}`);
        for (const tg of (r.tags || [])) {
          if (tg === '115 0秒秒存' || tg === '夸克 302秒存') continue;
          specBits.push(tg);
          if (specBits.length >= 5) break;
        }
        if (r.publish_time) specBits.push(r.publish_time.slice(5));
        const actionsHTML = isVod
          ? `<button type="button" class="btn primary sm" data-wish-vod-play="${esc(r.id)}">▶ 预览播放</button>
             <button type="button" class="btn ghost sm" data-wish-vod-save="${esc(r.id)}" title="保存 .strm 到私密目录（不触发推送）">存 .strm</button>
             <button type="button" class="btn ghost sm" data-wish-copy="${esc(r.id)}" title="复制播放地址">复制</button>`
          : `${buildItemTargetSelectHTML(r.kind, mediaHint)}
             <button type="button" class="btn ${isInstant ? 'primary' : 'ghost'} sm" data-wish-pick="${esc(r.id)}">${actionLabel}</button>
             <button type="button" class="btn ghost sm" data-wish-copy="${esc(r.id)}" title="复制链接">复制</button>`;
        return `<div class="wish-res-item ${isInstant ? 'is-115' : ''}">
          <div class="wish-res-main">
            <div class="wish-res-title">${esc(r.title)}</div>
            <div class="r4k-spec-line">
              <span class="r4k-src-tag ${esc(r.source_group)}">${esc(r.source)}</span>
              ${specBits.length ? `<span>${esc(specBits.join(' · '))}</span>` : ''}
            </div>
          </div>
          <div class="wish-res-actions">
            ${actionsHTML}
          </div>
        </div>`;
      }).join('');
      return;
    }

    box.className = 'r4k-grid';
    const groups = groupMovieResources(visible);
    const wantYear = String(meta?.year || '').trim();
    groups.sort((a, b) => {
      // 1. 「其他相关资源」始终放最后
      const aOther = a.group_kind === 'other' ? 1 : 0;
      const bOther = b.group_kind === 'other' ? 1 : 0;
      if (aOther !== bOther) return aOther - bOther;
      // 2. 若用户带了年份（如 HarryPotter2026），精确匹配该年份的卡片置顶
      if (wantYear) {
        const aY = a.year === wantYear ? 1 : 0;
        const bY = b.year === wantYear ? 1 : 0;
        if (bY !== aY) return bY - aY;
      }
      // 3. 「系列合集」紧随主命中卡靠前显示
      const aCol = a.group_kind === 'collection' ? 1 : 0;
      const bCol = b.group_kind === 'collection' ? 1 : 0;
      if (bCol !== aCol) return bCol - aCol;
      // 4. 有豆瓣海报/评分的标准卡片优先于零散卡片
      const aDb = a.douban_id ? 1 : 0;
      const bDb = b.douban_id ? 1 : 0;
      if (bDb !== aDb) return bDb - aDb;
      // 5. 资源数多者靠前，其次最高综合分 / 豆瓣评分
      if (b.resources.length !== a.resources.length) return b.resources.length - a.resources.length;
      if (b.max_score !== a.max_score) return b.max_score - a.max_score;
      return b.douban_rating - a.douban_rating;
    });
    wishSearchGroups = groups;
    $('wish-result-summary').textContent = `共归类为 ${groups.length} 张卡片（含 ${visible.length} 个资源，点击海报或按钮选择具体版本入库）`;
    box.innerHTML = renderPosterWallCards(groups, 'data-wish-open');
  }

  function renderWishHistory() {
    const activeCnt = wishHistory.filter(w => w.status === 'downloading' || w.status === 'scanning' || w.status === 'refreshing').length;
    const badgeEl = $('queue-count-badge');
    if (badgeEl) {
      badgeEl.textContent = String(wishHistory.length);
      badgeEl.classList.toggle('active', activeCnt > 0);
    }
    $('queue-active-dot')?.classList.toggle('hidden', activeCnt === 0);

    const box = $('wish-history-list');
    if (!wishHistory.length) {
      box.innerHTML = '<div class="logs-empty">暂无入库记录，在「影视发现」中选片或直贴链接即可开始。</div>';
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

  // --- 近期 4K 电影发现 ---
  async function ensureRecent4KLoaded(forceRefresh = false) {
    if (recent4kLoading) return;
    if (!wishTargets.length) {
      try {
        const tData = await api('/api/wish/targets');
        wishTargets = Array.isArray(tData.targets) ? tData.targets : [];
        populateTargetSelects();
      } catch (_) {}
    }
    const days = parseInt($('r4k-days')?.value || '30', 10) || 30;
    if (!forceRefresh && recent4kData && recent4kData.days === days) {
      renderRecent4K();
      return;
    }
    recent4kLoading = true;
    const btn = $('btn-r4k-refresh');
    if (btn) {
      btn.disabled = true;
      btn.textContent = '刷新中…';
    }
    $('r4k-meta-bar').textContent = `正在拉取最近 ${days} 天三大源 4K 电影与豆瓣评分…`;
    if (!recent4kData) {
      $('r4k-list').innerHTML = `<div class="logs-empty" style="grid-column:1/-1"><span class="spinner" style="margin-right:8px"></span>正在聚合近 ${days} 天 4K 电影并匹配豆瓣评分…</div>`;
    }
    try {
      recent4kData = await api(`/api/wish/recent4k?days=${days}&refresh=${forceRefresh ? '1' : '0'}`);
      renderRecent4K();
      if (forceRefresh) {
        toast(`已刷新：共获取 ${recent4kData.items?.length || 0} 条 4K 电影`);
      }
    } catch (err) {
      $('r4k-meta-bar').textContent = '加载失败：' + err.message;
      toast('拉取 4K 电影失败：' + err.message, true);
    } finally {
      recent4kLoading = false;
      if (btn) {
        btn.disabled = false;
        btn.textContent = '↻ 刷新';
      }
    }
  }

  let recent4kGroups = [];
  let wishSearchGroups = [];
  let wishViewMode = 'poster';
  let wishCNOnly = false;
  let activeR4KGroup = null;

  const SHORT_SRC_LABEL = {
    pan115: '115秒存',
    quark: '夸克4K',
    cn_magnet: '中文磁力',
    tpb: '海盗湾',
    eztv: 'EZTV',
    mikan: '蜜柑',
    adult_vod: '在线源',
    javdb: 'JavDB',
    knaben: 'Knaben',
    sukebei: 'Sukebei',
    dht: 'DHT磁力',
    torznab: 'Torznab',
  };

  function normTitleStr(s, year) {
    const rawName = String(s || '').toLowerCase()
      .replace(/[\s·:：\-—_.,!！?？'"‘’“”()（）\[\]【】]/g, '');
    return rawName ? `${rawName}|${year || ''}` : '';
  }

  function hasCJK(s) {
    return /[\u4e00-\u9fff]/.test(String(s || ''));
  }

  function groupMovieResources(items) {
    const groups = [];
    const byExplicit = new Map();
    const byDouban = new Map();
    const byImdb = new Map();
    const byTitle = new Map();
    const byTitleNoYear = new Map();

    for (const it of items) {
      const explicitKey = String(it.group_key || '').trim();
      const dbId = String(it.douban_id || '').trim();
      const imdbId = String(it.imdb_id || '').trim().toLowerCase();
      const titleKey = normTitleStr(it.movie_title || it.title, it.year);
      const titleOnly = normTitleStr(it.movie_title || it.title, '');
      const origKey = it.original_title ? normTitleStr(it.original_title, it.year) : '';

      let g = null;
      if (explicitKey) {
        g = byExplicit.get(explicitKey) || null;
      } else {
        g = (dbId && byDouban.get(dbId))
          || (imdbId && byImdb.get(imdbId))
          || (titleKey && byTitle.get(titleKey))
          || (origKey && byTitle.get(origKey))
          || (!it.year && titleOnly && byTitleNoYear.get(titleOnly))
          || null;
      }

      if (!g) {
        g = {
          key: explicitKey || (dbId ? `db:${dbId}` : (imdbId ? `imdb:${imdbId}` : `t:${titleKey || it.id}`)),
          group_kind: it.group_kind || '',
          movie_title: it.movie_title || it.title,
          original_title: it.original_title || '',
          year: it.year || '',
          poster_url: it.poster_url || '',
          douban_id: dbId,
          douban_rating: Number(it.douban_rating || 0),
          douban_votes: Number(it.douban_votes || 0),
          douban_url: it.douban_url || '',
          imdb_id: imdbId,
          imdb_rating: Number(it.imdb_rating || 0),
          imdb_votes: Number(it.imdb_votes || 0),
          imdb_url: it.imdb_url || (imdbId ? `https://www.imdb.com/title/${imdbId}/` : ''),
          rt_score: Number(it.rt_score || 0),
          rt_percent: it.rt_percent || '',
          rt_url: it.rt_url || '',
          rt_certified: !!it.rt_certified,
          existing_local: [],
          source_groups: [],
          tags: [],
          has115: false,
          hasQuark: false,
          hasNonQuark: false,
          max_publish_unix: 0,
          latest_publish_time: '',
          max_seeders: 0,
          max_score: 0,
          resources: [],
        };
        groups.push(g);
      }

      if (explicitKey) {
        byExplicit.set(explicitKey, g);
      } else {
        if (dbId && !byDouban.has(dbId)) byDouban.set(dbId, g);
        if (imdbId && !byImdb.has(imdbId)) byImdb.set(imdbId, g);
        if (titleKey && !byTitle.has(titleKey)) byTitle.set(titleKey, g);
        if (origKey && !byTitle.has(origKey)) byTitle.set(origKey, g);
        if (titleOnly && !byTitleNoYear.has(titleOnly)) byTitleNoYear.set(titleOnly, g);
      }

      g.resources.push(it);
      if (!g.poster_url && it.poster_url) g.poster_url = it.poster_url;
      if (hasCJK(it.movie_title) && !hasCJK(g.movie_title)) g.movie_title = it.movie_title;
      if (!g.year && it.year) g.year = it.year;
      if (!g.douban_id && dbId) g.douban_id = dbId;
      if (!g.imdb_id && imdbId) g.imdb_id = imdbId;
      const r = Number(it.douban_rating || 0);
      if (r > g.douban_rating) {
        g.douban_rating = r;
        g.douban_votes = Number(it.douban_votes || 0);
        if (it.douban_url) g.douban_url = it.douban_url;
      } else if (!g.douban_url && it.douban_url) {
        g.douban_url = it.douban_url;
      }
      const ir = Number(it.imdb_rating || 0);
      if (ir > g.imdb_rating) {
        g.imdb_rating = ir;
        g.imdb_votes = Number(it.imdb_votes || 0);
      }
      if (!g.imdb_url && (it.imdb_url || imdbId)) {
        g.imdb_url = it.imdb_url || `https://www.imdb.com/title/${imdbId}/`;
      }
      if (!g.rt_percent && it.rt_percent) {
        g.rt_score = Number(it.rt_score || 0);
        g.rt_percent = it.rt_percent;
        g.rt_url = it.rt_url || '';
        g.rt_certified = !!it.rt_certified;
      }
      if (it.kind === '115') g.has115 = true;
      if (it.kind === 'quark') g.hasQuark = true;
      else g.hasNonQuark = true;
      if (it.source_group && !g.source_groups.includes(it.source_group)) {
        g.source_groups.push(it.source_group);
      }
      for (const loc of (it.existing_local || [])) {
        if (!g.existing_local.includes(loc)) g.existing_local.push(loc);
      }
      for (const tg of (it.tags || [])) {
        if (tg === '115 0秒秒存' || tg === '夸克 302秒存' || tg === 'VIP认证') continue;
        if (!g.tags.includes(tg)) g.tags.push(tg);
      }
      if ((it.publish_unix || 0) > g.max_publish_unix) {
        g.max_publish_unix = it.publish_unix || 0;
        if (it.publish_time) g.latest_publish_time = it.publish_time;
      } else if (!g.latest_publish_time && it.publish_time) {
        g.latest_publish_time = it.publish_time;
      }
      if ((it.seeders || 0) > g.max_seeders) g.max_seeders = it.seeders || 0;
      if ((it.score || 0) > g.max_score) g.max_score = it.score || 0;
    }

    for (const g of groups) {
      g.resources.sort((a, b) => {
        const aInst = (a.kind === '115' || a.kind === 'quark') ? 1 : 0;
        const bInst = (b.kind === '115' || b.kind === 'quark') ? 1 : 0;
        if (bInst !== aInst) return bInst - aInst;
        if ((b.score || 0) !== (a.score || 0)) return (b.score || 0) - (a.score || 0);
        if ((b.seeders || 0) !== (a.seeders || 0)) return (b.seeders || 0) - (a.seeders || 0);
        return (b.publish_unix || 0) - (a.publish_unix || 0);
      });
    }
    return groups;
  }

  const isMobileDevice = () => /iPhone|iPad|iPod|Android/i.test(navigator.userAgent || '');

  function extractDoubanIDFromGroup(g) {
    if (g.douban_id) return String(g.douban_id).trim();
    const m = String(g.douban_url || '').match(/subject\/(\d+)/);
    return m ? m[1] : '';
  }

  function buildDoubanEntryURL(g) {
    const dbID = extractDoubanIDFromGroup(g);
    const cleanName = String(g.movie_title || '').replace(/（剧版）$/g, '').trim();
    const webURL = g.douban_url
      || (dbID ? `https://movie.douban.com/subject/${encodeURIComponent(dbID)}/` : `https://search.douban.com/movie/subject_search?search_text=${encodeURIComponent(cleanName)}`);
    // 移动端优先用豆瓣 App URL Scheme 直达完整原生页面，避免浏览器内打开残缺精简页
    const appURL = dbID
      ? `douban://douban.com/movie/${encodeURIComponent(dbID)}`
      : `douban://douban.com/search?q=${encodeURIComponent(cleanName)}`;
    return { webURL, appURL };
  }

  function buildIMDbEntryURL(g) {
    if (g.imdb_url) return g.imdb_url;
    if (g.imdb_id) return `https://www.imdb.com/title/${encodeURIComponent(g.imdb_id)}/`;
    const q = String(g.original_title || g.movie_title || '').replace(/（剧版）$/g, '').trim();
    return `https://www.imdb.com/find/?q=${encodeURIComponent(q)}`;
  }

  function buildRTEntryURL(g) {
    if (g.rt_url) return g.rt_url;
    const q = String(g.original_title || g.movie_title || '').replace(/（剧版）$/g, '').trim();
    return `https://www.rottentomatoes.com/search?search=${encodeURIComponent(q)}`;
  }

  function buildRatingsChips(g) {
    if (g.group_kind === 'collection' || g.group_kind === 'other') return [];
    const chips = [];
    const { webURL: dbWeb, appURL: dbApp } = buildDoubanEntryURL(g);
    const useApp = isMobileDevice();
    const dbHref = useApp ? dbApp : dbWeb;
    const dbTarget = useApp ? '' : ' target="_blank" rel="noopener noreferrer"';
    const dbFallbackAttr = useApp ? ` data-douban-web="${esc(dbWeb)}"` : '';
    const dbR = Number(g.douban_rating || 0);
    if (dbR > 0) {
      const cls = dbR >= 7.5 ? 'db-high' : (dbR >= 6.0 ? 'db-mid' : 'db-low');
      const tip = g.douban_votes ? `豆瓣 ${dbR.toFixed(1)}（${g.douban_votes.toLocaleString()} 人评价）` : `豆瓣 ${dbR.toFixed(1)}`;
      chips.push(`<a class="r4k-rate-chip ${cls}" href="${esc(dbHref)}"${dbTarget}${dbFallbackAttr} title="${esc(tip)}" onclick="event.stopPropagation()">豆 ${dbR.toFixed(1)}</a>`);
    } else {
      chips.push(`<a class="r4k-rate-chip db-none" href="${esc(dbHref)}"${dbTarget}${dbFallbackAttr} title="点击打开豆瓣查看详情" onclick="event.stopPropagation()">豆瓣 ↗</a>`);
    }

    const imR = Number(g.imdb_rating || 0);
    const imURL = buildIMDbEntryURL(g);
    if (imR > 0) {
      const tip = g.imdb_votes ? `IMDb ${imR.toFixed(1)}（${g.imdb_votes.toLocaleString()} 人评分）` : `IMDb ${imR.toFixed(1)}`;
      chips.push(`<a class="r4k-rate-chip imdb" href="${esc(imURL)}" target="_blank" rel="noopener noreferrer" title="${esc(tip)}" onclick="event.stopPropagation()">IMDb ${imR.toFixed(1)}</a>`);
    } else {
      chips.push(`<a class="r4k-rate-chip imdb" href="${esc(imURL)}" target="_blank" rel="noopener noreferrer" title="点击打开 IMDb 查看详情" onclick="event.stopPropagation()">IMDb ↗</a>`);
    }

    const rtURL = buildRTEntryURL(g);
    if (g.rt_percent) {
      const rtCls = Number(g.rt_score || 0) >= 60 ? 'rt-fresh' : 'rt-rotten';
      const rtTip = `烂番茄新鲜度 ${g.rt_percent}${g.rt_certified ? '（新鲜认证）' : ''}`;
      chips.push(`<a class="r4k-rate-chip ${rtCls}" href="${esc(rtURL)}" target="_blank" rel="noopener noreferrer" title="${esc(rtTip)}" onclick="event.stopPropagation()">🍅 ${esc(g.rt_percent)}</a>`);
    } else {
      chips.push(`<a class="r4k-rate-chip rt-none" href="${esc(rtURL)}" target="_blank" rel="noopener noreferrer" title="点击打开烂番茄搜索" onclick="event.stopPropagation()">🍅 ↗</a>`);
    }
    return chips;
  }

  function buildRatingsBarHTML(g) {
    const chips = buildRatingsChips(g);
    return chips.length ? `<div class="r4k-ratings-bar">${chips.join('')}</div>` : '';
  }

  function renderPosterWallCards(groups, openAttr) {
    return groups.map((g, idx) => {
      const posterSrc = formatPosterProxyURL(g.poster_url);
      const posterHTML = posterSrc
        ? `<img class="r4k-poster" src="${esc(posterSrc)}" alt="" loading="lazy" referrerpolicy="no-referrer" onerror="this.style.display='none';this.nextElementSibling.style.display='flex'"><div class="r4k-poster-empty" style="display:none"><span>4K / HD</span><small>${esc(g.movie_title)}</small></div>`
        : `<div class="r4k-poster-empty"><span>4K / HD</span><small>${esc(g.movie_title)}</small></div>`;
      let cornerRatingsHTML = '';
      if (g.group_kind === 'collection') {
        cornerRatingsHTML = `<div class="r4k-corner-ratings"><span class="r4k-rating-pill high">📦 合集</span></div>`;
      } else if (g.group_kind === 'other') {
        cornerRatingsHTML = `<div class="r4k-corner-ratings"><span class="r4k-rating-pill low">其他</span></div>`;
      } else {
        cornerRatingsHTML = `<div class="r4k-corner-ratings">${buildRatingsChips(g).join('')}</div>`;
      }
      const hasInstant = g.has115 || g.hasQuark;
      const countText = g.resources.length > 1
        ? `${g.resources.length} 个源`
        : (g.has115 ? '115 秒存' : (g.hasQuark ? '夸克 4K' : (SHORT_SRC_LABEL[g.source_groups[0]] || '资源')));
      const countPill = `<span class="r4k-count-pill ${hasInstant ? 'has115' : ''}">${esc(countText)}</span>`;
      const localPill = g.existing_local.length
        ? `<span class="r4k-local-pill" title="本地疑似已有：${esc(g.existing_local.join('；'))}">已有</span>`
        : '';

      return `<article class="r4k-card">
        <div class="r4k-poster-wrap" ${openAttr}="${idx}" title="点击海报选择具体资源入库">
          ${posterHTML}
          ${cornerRatingsHTML}
          ${countPill}
          ${localPill}
          <div class="r4k-poster-caption">
            <div class="r4k-title-row">
              <span class="r4k-movie-name" title="${esc(g.movie_title)}">${esc(g.movie_title)}</span>
              ${g.year ? `<span class="r4k-year">${esc(g.year)}</span>` : ''}
            </div>
          </div>
        </div>
      </article>`;
    }).join('');
  }

  function formatPosterProxyURL(rawPoster) {
    if (!rawPoster) return '';
    return /doubanio\.com/i.test(rawPoster)
      ? `/api/wish/poster?u=${encodeURIComponent(rawPoster)}`
      : rawPoster;
  }

  function syncYearScopeLabels() {
    const curYear = new Date().getFullYear();
    const updateSelect = (id, withHint) => {
      const sel = $(id);
      if (!sel) return;
      for (const opt of sel.options) {
        if (opt.value === 'recent2y') opt.textContent = `近两年新片（${curYear - 1}–${curYear}）`;
        else if (opt.value === 'thisyear') opt.textContent = `仅今年新片（${curYear}）`;
        else if (opt.value === 'all' && withHint) opt.textContent = '全部年份（含经典 4K 洗版）';
      }
    };
    updateSelect('r4k-year-scope', true);
    updateSelect('daily4k-year-scope', false);
  }
  syncYearScopeLabels();

  function renderRecent4K() {
    if (!recent4kData) return;
    syncYearScopeLabels();
    const { items = [], warnings = [], generated_at, from_cache, elapsed_ms = 0, days = 30 } = recent4kData;

    const yearScope = $('r4k-year-scope')?.value || 'recent2y';
    const curYear = new Date().getFullYear();
    const matchYearScope = it => {
      if (yearScope === 'all') return true;
      const y = parseInt(it.year || '0', 10) || 0;
      if (yearScope === 'thisyear') return y >= curYear;
      return y >= curYear - 1 || (y === 0 && !!it.douban_id);
    };

    const minRating = parseFloat($('r4k-min-rating')?.value || '0') || 0;
    const sortBy = $('r4k-sort')?.value || 'date';
    const kw = ($('r4k-filter-q')?.value || '').trim().toLowerCase();
    const hideLocal = !!$('r4k-hide-local')?.checked;

    const yearScopedItems = items.filter(matchYearScope);
    const localFilteredItems = hideLocal
      ? yearScopedItems.filter(it => !it.existing_local?.length)
      : yearScopedItems;
    const hiddenLocalCnt = yearScopedItems.length - localFilteredItems.length;

    const scopedCounts = { pan115: 0, cn_magnet: 0, tpb: 0 };
    for (const it of localFilteredItems) {
      if (scopedCounts[it.source_group] !== undefined) scopedCounts[it.source_group]++;
    }

    const baseLabels = { all: '全部', pan115: '115 秒存', cn_magnet: '中文磁力', tpb: '海盗湾' };
    document.querySelectorAll('#r4k-source-filters .pill').forEach(p => {
      const k = p.dataset.r4kSrc;
      const cnt = k === 'all' ? localFilteredItems.length : (scopedCounts[k] || 0);
      p.textContent = `${baseLabels[k] || k} (${cnt})`;
      p.classList.toggle('active', k === recent4kSourceFilter);
    });

    const filtered = localFilteredItems.filter(it => {
      if (recent4kSourceFilter !== 'all' && it.source_group !== recent4kSourceFilter) return false;
      if (minRating > 0 && Number(it.douban_rating || 0) < minRating) return false;
      if (kw) {
        const hay = [it.movie_title, it.original_title, it.title, it.source, it.year, ...(it.tags || []), ...(it.douban_genres || [])]
          .join(' ')
          .toLowerCase();
        if (!hay.includes(kw)) return false;
      }
      return true;
    });

    const groups = groupMovieResources(filtered);
    groups.sort((a, b) => {
      if (sortBy === 'rating') {
        if (b.douban_rating !== a.douban_rating) return b.douban_rating - a.douban_rating;
        return b.max_publish_unix - a.max_publish_unix;
      }
      if (sortBy === 'score') {
        if (b.max_score !== a.max_score) return b.max_score - a.max_score;
        return b.douban_rating - a.douban_rating;
      }
      if (sortBy === 'seeders') {
        if (b.max_seeders !== a.max_seeders) return b.max_seeders - a.max_seeders;
        return b.max_publish_unix - a.max_publish_unix;
      }
      if (b.max_publish_unix !== a.max_publish_unix) return b.max_publish_unix - a.max_publish_unix;
      if (b.douban_rating !== a.douban_rating) return b.douban_rating - a.douban_rating;
      return (parseInt(b.year || '0', 10) || 0) - (parseInt(a.year || '0', 10) || 0);
    });
    recent4kGroups = groups;

    const ratedCnt = groups.filter(g => g.douban_rating > 0).length;
    const oldRemasterCnt = items.length - yearScopedItems.length;
    const yearLabel = yearScope === 'thisyear' ? `${curYear}新片` : (yearScope === 'recent2y' ? `${curYear - 1}–${curYear}新片` : '全部年份');
    const summaryParts = [`近 ${days} 天`, yearLabel, `${groups.length} 部电影（${filtered.length} 个源）`];
    if (ratedCnt > 0) summaryParts.push(`${ratedCnt} 部含豆瓣分`);
    if (hiddenLocalCnt > 0) summaryParts.push(`已隐藏 ${hiddenLocalCnt} 条已有`);
    if (oldRemasterCnt > 0) summaryParts.push(`另有 ${oldRemasterCnt} 条老片洗版`);
    const cacheText = from_cache
      ? `缓存 ${fmtShortTime(generated_at)}`
      : `${(elapsed_ms / 1000).toFixed(1)}s`;
    $('r4k-meta-bar').innerHTML = `<span>${esc(summaryParts.join(' · '))}</span><span>${esc(cacheText)}</span>`;

    const hasCustomFilter = days !== 30 || yearScope !== 'recent2y' || minRating > 0 || sortBy !== 'date' || !!kw || !hideLocal;
    $('btn-r4k-toggle-filters')?.classList.toggle('has-filter', hasCustomFilter);

    const warnEl = $('r4k-warnings');
    if (warnings.length) {
      warnEl.textContent = '部分源提示：' + warnings.join(' · ');
      warnEl.classList.remove('hidden');
    } else {
      warnEl.classList.add('hidden');
    }

    const box = $('r4k-list');
    if (!groups.length) {
      const hintBtn = yearScope === 'thisyear' && items.length > 0
        ? ` <button type="button" class="btn primary sm" data-r4k-switch-year="recent2y" style="margin-left:8px">切到 ${curYear - 1}–${curYear} 新片</button>`
        : '';
      box.innerHTML = `<div class="logs-empty" style="grid-column:1/-1">当前筛选下暂无 4K 电影，点「筛选 ▾」放宽条件或切「全部年份」查看。${hintBtn}</div>`;
      return;
    }

    box.innerHTML = renderPosterWallCards(groups, 'data-r4k-open');
  }

  function openMoviePickModal(g, mediaHint = 'movie') {
    if (!g) return;
    activeR4KGroup = g;

    const thumbBox = $('r4k-pick-poster');
    const posterSrc = formatPosterProxyURL(g.poster_url);
    thumbBox.innerHTML = posterSrc
      ? `<img src="${esc(posterSrc)}" alt="" referrerpolicy="no-referrer" onerror="this.remove()">`
      : '4K';

    $('r4k-pick-title').textContent = g.year ? `${g.movie_title} (${g.year})` : g.movie_title;
    const subBits = [`共 ${g.resources.length} 个资源可选`];
    if (g.existing_local.length) subBits.push(`本地疑似已有：${g.existing_local[0]}`);
    const modalRates = buildRatingsBarHTML(g);
    $('r4k-pick-sub').innerHTML = `<span>${esc(subBits.join(' · '))}</span>${modalRates ? `<div style="margin-top:5px">${modalRates}</div>` : ''}`;

    // 115 存放目录（有 115/磁力资源时显示）
    const wrap115 = $('r4k-pick-115-wrap');
    const sel115 = $('r4k-pick-target');
    const targets115 = wishTargets.map((t, idx) => ({ t, idx })).filter(x => x.t.cloud !== 'quark');
    if (wrap115) wrap115.classList.toggle('hidden', !g.hasNonQuark);
    if (targets115.length) {
      const defIdx = pickDefaultTargetIdx('115', mediaHint);
      sel115.innerHTML = targets115.map(({ t, idx }) =>
        `<option value="${idx}" ${idx === defIdx ? 'selected' : ''}>${esc(t.label)}</option>`
      ).join('');
    } else {
      sel115.innerHTML = '<option value="">请先在系统设置中配置 115 目录</option>';
    }

    // 夸克存放目录（有夸克 4K 秒存资源时显示）
    const wrapQuark = $('r4k-pick-quark-wrap');
    const selQuark = $('r4k-pick-quark-target');
    const targetsQuark = wishTargets.map((t, idx) => ({ t, idx })).filter(x => x.t.cloud === 'quark');
    if (wrapQuark) wrapQuark.classList.toggle('hidden', !g.hasQuark);
    if (selQuark) {
      if (targetsQuark.length) {
        const defQ = pickDefaultTargetIdx('quark', mediaHint);
        selQuark.innerHTML = targetsQuark.map(({ t, idx }) =>
          `<option value="${idx}" ${idx === defQ ? 'selected' : ''}>${esc(t.label)}</option>`
        ).join('');
      } else {
        selQuark.innerHTML = '<option value="">请先在系统设置中配置夸克目录</option>';
      }
    }

    $('r4k-pick-list').innerHTML = g.resources.map((it, rIdx) => {
      const is115 = it.kind === '115';
      const isQuark = it.kind === 'quark';
      const isInstant = is115 || isQuark;
      const actionLabel = isQuark ? '秒存夸克' : (is115 ? '秒存 115' : '离线 115');
      const metaBits = [];
      if (it.quality) metaBits.push(it.quality);
      for (const tg of (it.tags || [])) {
        if (tg === '115 0秒秒存' || tg === '夸克 302秒存' || tg === 'VIP认证') continue;
        metaBits.push(tg);
      }
      if (it.size_text) metaBits.push(it.size_text);
      if (it.seeders > 0) metaBits.push(`做种 ${it.seeders}`);
      if (it.publish_time) metaBits.push(it.publish_time);
      return `<div class="r4k-res-row">
        <div class="r4k-res-main">
          <div class="r4k-spec-line">
            <span class="r4k-src-tag ${esc(it.source_group)}">${esc(SHORT_SRC_LABEL[it.source_group] || it.source)}</span>
            ${metaBits.length ? `<span>${esc(metaBits.join(' · '))}</span>` : ''}
          </div>
          <div class="r4k-raw-title">${esc(it.title)}</div>
        </div>
        <div class="r4k-res-actions">
          <button type="button" class="btn ${isInstant ? 'primary' : 'ghost'} sm" data-r4k-submit-idx="${rIdx}">${actionLabel}</button>
          <button type="button" class="btn ghost sm" data-r4k-copy-idx="${rIdx}">复制</button>
        </div>
      </div>`;
    }).join('');

    $('r4k-pick-mask').classList.add('show');
  }

  function openR4KPickModal(groupIdx) {
    openMoviePickModal(recent4kGroups[groupIdx], 'movie');
  }

  // --- reality TV (TVBox 追剧) ---
  async function loadTVBoxState() {
    tvboxState = await api('/api/tvbox/state');
    $('tvbox-autosync-enable').checked = !!tvboxState.auto_sync?.enable;
    $('tvbox-autosync-cats').value = (tvboxState.auto_sync?.categories || ['综艺', '真人秀']).join(', ');
    $('tvbox-autosync-limit').value = tvboxState.auto_sync?.limit || 30;
    $('tvbox-target-dir').value = tvboxState.target_dir || '/data/strm/reality TV';
    $('tvbox-proxy-mode').value = tvboxState.proxy_mode || 'proxy';
    $('tvbox-proxy-base').value = tvboxState.proxy_base_url || location.origin;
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
      switchView(currentView);
      refreshBroadcastDiff(false).catch(() => {});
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
        next.delete_sync = {
          enable: $('delsync-enable').checked,
          mode: $('delsync-mode').value === 'auto' ? 'auto' : 'confirm',
          max_batch: Math.min(500, Math.max(0, parseInt($('delsync-max-batch').value, 10) || 0)),
          remove_empty_dir: $('delsync-remove-empty').checked,
          webhook_token: $('delsync-token').value.trim(),
          emby_path_prefix: $('delsync-emby-prefix').value.trim() || '/media',
          local_path_prefix: $('delsync-local-prefix').value.trim() || '/data/strm',
        };
        next.wishlist = {
          ...(next.wishlist || {}),
          pansou_url: $('wish-pansou-url').value.trim(),
          cookie_115: $('wish-cookie115').value.trim(),
          quark_cookie: $('wish-quark-cookie').value.trim(),
          torznab_url: $('wish-torznab-url').value.trim(),
          torznab_key: $('wish-torznab-key').value.trim(),
          adult_vod_dir: $('wish-adult-vod-dir') ? $('wish-adult-vod-dir').value.trim() : (next.wishlist?.adult_vod_dir || ''),
        };
        const minR = parseFloat($('daily4k-min-rating').value);
        next.notify = {
          public_url: $('notify-public-url').value.trim(),
          bark_url: $('notify-bark-url').value.trim(),
          notify_on_ingest: false,
          serverchan_keys: $('notify-serverchan-keys').value.trim(),
          wecom_webhook: $('notify-wecom-webhook').value.trim(),
          pushplus_token: $('notify-pushplus-token').value.trim(),
          pushplus_topic: $('notify-pushplus-topic').value.trim(),
          daily_4k: {
            enable: $('daily4k-enable').checked,
            time: $('daily4k-time').value.trim() || '09:00',
            days: parseInt($('daily4k-days').value, 10) || 30,
            year_scope: $('daily4k-year-scope').value || 'recent2y',
            min_rating: Number.isFinite(minR) ? (minR === 0 ? -1 : minR) : 6.0,
            hide_local: $('daily4k-hide-local').checked,
            send_when_empty: $('daily4k-send-empty').checked,
          },
        };
      });
      if (currentSettingsTab === 'media') loadDeleteSyncState().catch(() => {});
      if (currentSettingsTab === 'notify') loadDaily4KState().catch(() => {});
      toast('全局配置已保存并热加载');
    } catch (e) {
      toast(e.message, true);
    }
  };

  // --- Emby 删片同步 115（纯 Webhook 驱动） ---
  function updateDeleteSyncWebhookURL() {
    const tok = ($('delsync-token')?.value || '').trim();
    const el = $('delsync-webhook-url');
    if (!el) return;
    if (!tok) {
      el.value = '';
      return;
    }
    const base = (config?.notify?.public_url || location.origin).replace(/\/+$/, '');
    el.value = `${base}/api/emby/webhook?token=${encodeURIComponent(tok)}`;
  }

  function renderDeleteSyncState(st) {
    if (!st) return;
    const parts = [`已索引 ${st.indexed_count || 0} 条 115 STRM`];
    if (st.last_indexed_at) parts.push(`索引更新 ${fmtTime(st.last_indexed_at)}`);
    if (st.last_webhook_at) {
      parts.push(`最近回调 ${fmtTime(st.last_webhook_at)}（${st.last_webhook_info || '已接收'}）`);
    } else {
      parts.push('尚未收到 Webhook 回调');
    }
    const statusLine = $('delsync-status-line');
    if (statusLine) statusLine.textContent = parts.join(' · ');

    const pend = st.pending || [];
    const cntEl = $('delsync-pending-count');
    if (cntEl) {
      cntEl.textContent = String(pend.length);
      cntEl.className = 'badge ' + (pend.length > 0 ? 'amber' : 'gray');
    }
    $('btn-delsync-clear-pending')?.classList.toggle('hidden', pend.length === 0);

    const pBox = $('delsync-pending-list');
    if (pBox) {
      if (!pend.length) {
        pBox.innerHTML = '<div class="logs-empty">暂无待确认删除项</div>';
      } else {
        pBox.innerHTML = pend.map(it => `<div class="wish-hist-row">
          <div class="wish-hist-main">
            <div class="wish-hist-head">
              <span class="badge amber">待确认删 115</span>
              ${it.item_type ? `<span class="badge gray">${esc(it.item_type)}</span>` : ''}
              <strong>${esc(it.title)}</strong>
            </div>
            <div class="wish-hist-sub">
              <span>115：<code>${esc(it.remote_path)}</code></span>
              <span>${esc(fmtTime(it.created_at))}</span>
              ${it.reason ? `<span style="color:var(--warn)">${esc(it.reason)}</span>` : ''}
            </div>
          </div>
          <div class="wish-hist-actions">
            <button type="button" class="btn danger sm" data-ds-confirm="${esc(it.id)}" data-ds-title="${esc(it.title)}">确认删 115</button>
            <button type="button" class="btn ghost sm" data-ds-ignore="${esc(it.id)}">忽略</button>
          </div>
        </div>`).join('');
      }
    }

    const hist = st.history || [];
    const hBox = $('delsync-history-list');
    if (hBox) {
      if (!hist.length) {
        hBox.innerHTML = '<div class="logs-empty">暂无删片同步记录</div>';
      } else {
        hBox.innerHTML = hist.slice(0, 12).map(it => {
          const cls = it.status === 'deleted' ? 'green' : (it.status === 'error' ? 'red' : 'gray');
          const lbl = it.status === 'deleted' ? '已移入回收站' : (it.status === 'error' ? '失败' : '已忽略');
          return `<div class="wish-hist-row">
            <div class="wish-hist-main">
              <div class="wish-hist-head">
                <span class="badge ${cls}">${lbl}</span>
                <strong>${esc(it.title)}</strong>
              </div>
              <div class="wish-hist-sub">
                <span><code>${esc(it.remote_path)}</code></span>
                <span>${esc(it.detail || '')}</span>
                <span>${esc(fmtTime(it.at))}</span>
              </div>
            </div>
          </div>`;
        }).join('');
      }
    }
  }

  async function loadDeleteSyncState() {
    const st = await api('/api/delsync/state');
    renderDeleteSyncState(st);
  }

  $('delsync-token').oninput = updateDeleteSyncWebhookURL;
  $('btn-delsync-gen-token').onclick = async () => {
    try {
      const res = await api('/api/delsync/gen-token', { method: 'POST' });
      $('delsync-token').value = res.token || '';
      updateDeleteSyncWebhookURL();
      toast('已生成新 Webhook 令牌，请点击右上角「保存配置」生效');
    } catch (e) {
      toast(e.message, true);
    }
  };
  $('btn-delsync-copy-url').onclick = async () => {
    const val = $('delsync-webhook-url').value.trim();
    if (!val) { toast('请先生成 Webhook 令牌', true); return; }
    try {
      await navigator.clipboard.writeText(val);
      toast('Webhook 回调地址已复制');
    } catch {
      $('delsync-webhook-url').select();
      document.execCommand('copy');
      toast('Webhook 回调地址已复制');
    }
  };
  $('btn-delsync-rebuild').onclick = async () => {
    const btn = $('btn-delsync-rebuild');
    btn.disabled = true;
    try {
      const res = await api('/api/delsync/rebuild', { method: 'POST' });
      renderDeleteSyncState(res.state);
      toast(`路径映射索引已刷新（共 ${res.indexed_count} 条 .strm，未删除任何文件）`);
    } catch (e) {
      toast(e.message, true);
    } finally {
      btn.disabled = false;
    }
  };
  $('btn-delsync-refresh').onclick = () => loadDeleteSyncState().then(() => toast('已刷新待删队列')).catch(e => toast(e.message, true));
  $('btn-delsync-clear-pending').onclick = async () => {
    if (!confirm('确定忽略全部待删条目？（不会删除 115 任何文件）')) return;
    try {
      const res = await api('/api/delsync/pending/clear', { method: 'POST' });
      renderDeleteSyncState(res.state);
      toast(`已忽略 ${res.cleared} 条待删项`);
    } catch (e) {
      toast(e.message, true);
    }
  };
  $('delsync-pending-list').onclick = async e => {
    const confirmBtn = e.target.closest('button[data-ds-confirm]');
    if (confirmBtn) {
      const id = confirmBtn.dataset.dsConfirm;
      const title = confirmBtn.dataset.dsTitle || id;
      if (!confirm(`确定将《${title}》对应的 115 原视频移入回收站？（115 回收站保留 30 天可恢复）`)) return;
      confirmBtn.disabled = true;
      try {
        const res = await api(`/api/delsync/pending/${encodeURIComponent(id)}/confirm`, { method: 'POST' });
        renderDeleteSyncState(res.state);
        toast(`已将《${title}》移入 115 回收站`);
      } catch (err) {
        toast(err.message, true);
        confirmBtn.disabled = false;
      }
      return;
    }
    const ignoreBtn = e.target.closest('button[data-ds-ignore]');
    if (ignoreBtn) {
      const id = ignoreBtn.dataset.dsIgnore;
      ignoreBtn.disabled = true;
      try {
        const res = await api(`/api/delsync/pending/${encodeURIComponent(id)}/ignore`, { method: 'POST' });
        renderDeleteSyncState(res.state);
        toast('已忽略该条目（保留 115 文件）');
      } catch (err) {
        toast(err.message, true);
        ignoreBtn.disabled = false;
      }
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

  // 影视发现：统一搜索与近期 4K 切换
  $('wish-query').oninput = e => {
    const q = e.target.value.trim();
    $('wish-skrbt-link').href = q ? `https://skrbtwo.cc/search?keyword=${encodeURIComponent(q)}` : 'https://skrbtwo.cc/';
    if (!q && !$('discover-search-panel').classList.contains('hidden')) {
      showDiscoverMode('recent');
    }
  };
  $('btn-back-recent4k').onclick = () => {
    $('wish-query').value = '';
    showDiscoverMode('recent');
  };

  $('wish-search-form').onsubmit = async e => {
    e.preventDefault();
    const query = $('wish-query').value.trim();
    if (!query) {
      showDiscoverMode('recent');
      return;
    }
    showDiscoverMode('search');
    const btn = $('btn-wish-search');
    btn.disabled = true;
    btn.textContent = '搜种中…';
    wishSourceFilter = 'all';
    wishCNOnly = false;
    try {
      wishSearchData = await api('/api/wish/search', {
        method: 'POST',
        body: JSON.stringify({ query, category: $('wish-cat').value }),
      });
      renderWishSearchResults();
      if (!wishSearchData.results?.length) {
        toast('未搜到结果，可尝试更换关键词或点「直贴链接」');
      }
    } catch (err) {
      toast('搜索失败: ' + err.message, true);
    } finally {
      btn.disabled = false;
      btn.textContent = '搜索';
    }
  };

  // 入库队列弹窗
  $('btn-open-queue').onclick = () => {
    $('queue-mask').classList.add('show');
    refreshWishList().catch(() => {});
  };
  $('btn-queue-close').onclick = () => $('queue-mask').classList.remove('show');
  $('queue-mask').onclick = e => { if (e.target === $('queue-mask')) $('queue-mask').classList.remove('show'); };

  // 综艺采集源设置弹窗
  $('btn-open-tvbox-cfg').onclick = () => {
    $('tvbox-cfg-mask').classList.add('show');
    if (!tvboxState) loadTVBoxState().catch(() => {});
  };
  $('btn-tvbox-cfg-close').onclick = () => $('tvbox-cfg-mask').classList.remove('show');
  $('btn-tvbox-cfg-cancel').onclick = () => $('tvbox-cfg-mask').classList.remove('show');
  $('tvbox-cfg-mask').onclick = e => { if (e.target === $('tvbox-cfg-mask')) $('tvbox-cfg-mask').classList.remove('show'); };

  // 系统设置二级分组切换
  $('settings-subtabs').onclick = e => {
    const pill = e.target.closest('.pill');
    if (!pill) return;
    switchSettingsTab(pill.dataset.stab);
  };

  $('wish-source-filters').onclick = e => {
    const pill = e.target.closest('.pill');
    if (!pill) return;
    wishSourceFilter = pill.dataset.wsrc;
    renderWishSearchResults();
  };

  if ($('btn-wish-cn-only')) {
    $('btn-wish-cn-only').onclick = () => {
      wishCNOnly = !wishCNOnly;
      renderWishSearchResults();
    };
  }

  $('wish-view-toggle').onclick = e => {
    const pill = e.target.closest('.pill');
    if (!pill || !pill.dataset.wview) return;
    wishViewMode = pill.dataset.wview;
    renderWishSearchResults();
  };

  $('wish-results-list').onclick = async e => {
    const trigger = e.target.closest('[data-wish-open]');
    if (trigger) {
      const idx = parseInt(trigger.dataset.wishOpen, 10);
      if (Number.isFinite(idx) && wishSearchGroups[idx]) {
        const mediaHint = wishSearchData?.meta?.media_type || $('wish-cat')?.value || 'all';
        openMoviePickModal(wishSearchGroups[idx], mediaHint);
      }
      return;
    }
    const btn = e.target.closest('button');
    if (!btn || !wishSearchData) return;
    const { wishPick, wishCopy, wishVodPlay, wishVodSave } = btn.dataset;
    const item = (wishSearchData.results || []).find(r => r.id === (wishPick || wishCopy || wishVodPlay || wishVodSave));
    if (!item) return;

    if (wishVodPlay) {
      openAdultVodPreview(item);
      return;
    }
    if (wishVodSave) {
      btn.disabled = true;
      const oldTxt = btn.textContent;
      btn.textContent = '保存中…';
      try {
        const res = await api('/api/adult-vod/save-strm', {
          method: 'POST',
          body: JSON.stringify({ title: item.title, url: item.url }),
        });
        toast(`已保存 .strm 到私密目录：${res.path}`);
        btn.textContent = '已存 ✓';
      } catch (err) {
        toast('保存失败：' + err.message, true);
        btn.disabled = false;
        btn.textContent = oldTxt;
      }
      return;
    }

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
      const selEl = btn.closest('.wish-res-item')?.querySelector('.item-target-select');
      let target = selEl ? wishTargets[parseInt(selEl.value, 10)] : null;
      if (item.kind === 'quark' && (!target || target.cloud !== 'quark')) {
        target = wishTargets.find(t => t.cloud === 'quark');
      } else if (item.kind !== 'quark' && (!target || target.cloud === 'quark')) {
        target = wishTargets.find(t => t.cloud !== 'quark');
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
              if (currentView === 'discover') loadWishMetaAndHistory().catch(() => {});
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
        if (currentView === 'discover') loadWishMetaAndHistory().catch(() => {});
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
    const defIdx = pickDefaultTargetIdx('115', 'movie');
    if (defIdx >= 0 && !$('paste-target').value) $('paste-target').value = String(defIdx);
    $('paste-mask').classList.add('show');
    $('paste-url').focus();
  };
  $('btn-paste-close').onclick = () => $('paste-mask').classList.remove('show');
  $('btn-paste-cancel').onclick = () => $('paste-mask').classList.remove('show');

  // 近期 4K 电影发现交互（含可折叠筛选抽屉）
  const toggleR4KFilters = forceClose => {
    const drawer = $('r4k-filter-drawer');
    const btn = $('btn-r4k-toggle-filters');
    if (!drawer || !btn) return;
    const willHide = forceClose === true ? true : !drawer.classList.contains('hidden');
    drawer.classList.toggle('hidden', willHide);
    btn.setAttribute('aria-expanded', willHide ? 'false' : 'true');
    btn.textContent = willHide ? '筛选 ▾' : '筛选 ▴';
  };
  $('btn-r4k-toggle-filters').onclick = () => toggleR4KFilters();
  $('btn-r4k-close-filters').onclick = () => toggleR4KFilters(true);
  $('btn-r4k-refresh').onclick = () => ensureRecent4KLoaded(true);
  $('r4k-days').onchange = () => ensureRecent4KLoaded(false);
  $('r4k-year-scope').onchange = () => renderRecent4K();
  $('r4k-min-rating').onchange = () => renderRecent4K();
  $('r4k-sort').onchange = () => renderRecent4K();
  $('r4k-hide-local').onchange = () => renderRecent4K();
  $('r4k-filter-q').oninput = () => renderRecent4K();
  $('r4k-source-filters').onclick = e => {
    const pill = e.target.closest('.pill');
    if (!pill) return;
    recent4kSourceFilter = pill.dataset.r4kSrc;
    renderRecent4K();
  };
  $('r4k-list').onclick = e => {
    const sw = e.target.closest('[data-r4k-switch-year]');
    if (sw) {
      if ($('r4k-year-scope')) $('r4k-year-scope').value = sw.dataset.r4kSwitchYear;
      renderRecent4K();
      return;
    }
    const trigger = e.target.closest('[data-r4k-open]');
    if (!trigger) return;
    const idx = parseInt(trigger.dataset.r4kOpen, 10);
    if (Number.isFinite(idx)) openR4KPickModal(idx);
  };
  $('btn-r4k-pick-close').onclick = () => $('r4k-pick-mask').classList.remove('show');
  $('r4k-pick-mask').onclick = e => { if (e.target === $('r4k-pick-mask')) $('r4k-pick-mask').classList.remove('show'); };
  $('btn-r4k-pick-search').onclick = () => {
    if (!activeR4KGroup) return;
    const q = activeR4KGroup.movie_title || '';
    $('r4k-pick-mask').classList.remove('show');
    if (q) {
      $('wish-query').value = q;
      $('wish-cat').value = 'movie';
      $('wish-search-form').requestSubmit();
    }
  };
  $('r4k-pick-list').onclick = async e => {
    const btn = e.target.closest('button');
    if (!btn || !activeR4KGroup) return;
    const { r4kSubmitIdx, r4kCopyIdx } = btn.dataset;
    if (r4kCopyIdx !== undefined) {
      const item = activeR4KGroup.resources[parseInt(r4kCopyIdx, 10)];
      if (!item) return;
      try {
        await navigator.clipboard.writeText(item.url);
        toast('已复制资源链接');
      } catch {
        toast('复制失败，请手动复制', true);
      }
      return;
    }
    if (r4kSubmitIdx !== undefined) {
      const item = activeR4KGroup.resources[parseInt(r4kSubmitIdx, 10)];
      if (!item) return;
      const isQuark = item.kind === 'quark';
      const isInstant = item.kind === '115' || isQuark;
      let target = isQuark
        ? wishTargets[parseInt($('r4k-pick-quark-target')?.value, 10)]
        : wishTargets[parseInt($('r4k-pick-target')?.value, 10)];
      if (isQuark && (!target || target.cloud !== 'quark')) {
        target = wishTargets.find(t => t.cloud === 'quark');
      } else if (!isQuark && (!target || target.cloud === 'quark')) {
        target = wishTargets.find(t => t.cloud !== 'quark');
      }
      if (!target) {
        toast(isQuark ? '请先在系统设置中配置夸克存放目录' : '请先在系统设置中配置 115 存放目录', true);
        return;
      }
      btn.disabled = true;
      const oldText = btn.textContent;
      btn.textContent = isInstant ? '秒存中…' : '提交中…';
      try {
        await api('/api/wish/submit', {
          method: 'POST',
          body: JSON.stringify({
            title: item.movie_title ? `${item.movie_title}${item.year ? ` (${item.year})` : ''} · ${item.title}` : item.title,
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
        toast(isInstant
          ? `已秒存到 ${target.source_path}，可在「入库队列」查看进度`
          : `已推送 115 离线（目标 ${target.source_path}），可在「入库队列」查看进度`);
        await refreshWishList().catch(() => {});
        btn.textContent = '已提交 ✓';
      } catch (err) {
        toast(err.message, true);
        btn.disabled = false;
        btn.textContent = oldText;
      }
    }
  };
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

  // --- 顶栏右上角：一键汇总推送上新（Server酱 差量播报）---
  let broadcastDiffData = null;

  async function refreshBroadcastDiff(renderModal = false) {
    const data = await api('/api/notify/broadcast/diff');
    broadcastDiffData = data;
    const badge = $('broadcast-count-badge');
    const cnt = Number(data.count || 0);
    if (badge) {
      badge.textContent = String(cnt);
      badge.classList.toggle('hidden', cnt <= 0);
      badge.classList.toggle('active', cnt > 0);
    }
    if (renderModal) renderBroadcastModal();
  }

  function renderBroadcastModal() {
    const d = broadcastDiffData || { items: [], count: 0 };
    const sub = $('broadcast-sub');
    const lastText = d.last_push_at ? `上次推送：${fmtTime(d.last_push_at)}` : '尚未推送过（已以现有影库为基线）';
    sub.textContent = `${lastText} · 当前待播报 ${d.count || 0} 项（合并为 1 条微信消息，不含后台地址）`;

    const listEl = $('broadcast-list');
    const sendBtn = $('btn-broadcast-send');
    const items = Array.isArray(d.items) ? d.items : [];
    if (!items.length) {
      listEl.innerHTML = '<div class="logs-empty">自上次推送以来暂无新增影片或剧集更新。</div>';
      sendBtn.disabled = true;
      return;
    }
    sendBtn.disabled = false;
    listEl.innerHTML = items.map(it => {
      const kindBadge = it.kind === 'tv'
        ? '<span class="badge src-openlist">剧集/综艺</span>'
        : '<span class="badge green">电影</span>';
      return `<label class="wish-hist-row" style="cursor:pointer;align-items:center">
        <div style="display:flex;align-items:center;gap:10px;min-width:0;flex:1">
          <input type="checkbox" data-bc-key="${esc(it.key)}" checked style="width:16px;height:16px;flex-shrink:0;accent-color:var(--accent)">
          <div class="wish-hist-main">
            <div class="wish-hist-head">
              ${kindBadge}
              <strong>${esc(it.title)}</strong>
              ${it.detail ? `<span class="stat-pill">${esc(it.detail)}</span>` : ''}
            </div>
            <div class="wish-hist-sub"><span>分类：${esc(it.category || '媒体库')}</span></div>
          </div>
        </div>
      </label>`;
    }).join('');
  }

  $('btn-open-broadcast').onclick = () => {
    $('broadcast-list').innerHTML = '<div class="logs-empty">正在对比自上次推送以来的影库差异…</div>';
    $('broadcast-mask').classList.add('show');
    refreshBroadcastDiff(true).catch(err => {
      $('broadcast-list').innerHTML = `<div class="logs-empty">读取差异失败：${esc(err.message)}</div>`;
    });
  };
  $('btn-broadcast-close').onclick = () => $('broadcast-mask').classList.remove('show');
  $('broadcast-mask').onclick = e => { if (e.target === $('broadcast-mask')) $('broadcast-mask').classList.remove('show'); };
  $('btn-broadcast-refresh').onclick = () => refreshBroadcastDiff(true).then(() => toast('已刷新最新上新差异')).catch(err => toast(err.message, true));

  $('btn-broadcast-reset').onclick = async () => {
    if (!confirm('确定清空待推送清单并将当前影库设为新基线（不发送微信消息）？')) return;
    try {
      await api('/api/notify/broadcast/reset', { method: 'POST' });
      toast('已重置基线，待推送已归零');
      await refreshBroadcastDiff(true);
    } catch (err) {
      toast(err.message, true);
    }
  };

  $('btn-broadcast-send').onclick = async () => {
    const keys = Array.from($('broadcast-list').querySelectorAll('input[data-bc-key]:checked'))
      .map(el => el.dataset.bcKey)
      .filter(Boolean);
    if (!keys.length) {
      toast('请至少勾选一条要推送的影片或剧集', true);
      return;
    }
    const btn = $('btn-broadcast-send');
    btn.disabled = true;
    btn.textContent = '正在推送…';
    try {
      const res = await api('/api/notify/broadcast/push', {
        method: 'POST',
        body: JSON.stringify({ keys }),
      });
      toast(res.message || '推送成功');
      await refreshBroadcastDiff(true);
      $('broadcast-mask').classList.remove('show');
    } catch (err) {
      toast(err.message, true);
      btn.disabled = false;
    } finally {
      btn.textContent = '一键推送微信（1 条汇总）';
    }
  };

  // --- 推送状态与每日 4K 早报 ---
  async function loadDaily4KState() {
    const el = $('daily4k-status-line');
    if (!el) return;
    try {
      const data = await api('/api/notify/daily4k/state');
      const st = data.state || {};
      const parts = [];
      if (!data.has_channel) {
        parts.push('尚未配置推送渠道（填入上方 Bark 或微信群后保存即可自动启用）');
      } else if (data.next_run) {
        parts.push(`下次推送：${fmtTime(data.next_run)}`);
      } else {
        parts.push('定时推送已暂停');
      }
      if (st.last_run_at) {
        parts.push(`上次运行：${fmtShortTime(st.last_run_at)}（命中 ${st.last_matched || 0} / 新增 ${st.last_new_count || 0}）`);
      }
      if (st.notified_total > 0) {
        parts.push(`累计已去重记录 ${st.notified_total} 部`);
      }
      el.textContent = parts.join(' · ');
    } catch (_) {}
  }

  $('btn-notify-test').onclick = async () => {
    const el = $('notify-test-result');
    el.classList.remove('hidden');
    el.className = 'inline-result';
    el.textContent = '正在向所有已填写渠道发送测试消息…';
    try {
      const res = await api('/api/notify/test', {
        method: 'POST',
        body: JSON.stringify({
          public_url: $('notify-public-url').value.trim(),
          bark_url: $('notify-bark-url').value.trim(),
          serverchan_keys: $('notify-serverchan-keys').value.trim(),
          wecom_webhook: $('notify-wecom-webhook').value.trim(),
          pushplus_token: $('notify-pushplus-token').value.trim(),
          pushplus_topic: $('notify-pushplus-topic').value.trim(),
        }),
      });
      const detail = (res.channels || []).map(c => `${c.channel}:${c.ok ? '成功' : c.error}`).join(' ｜ ');
      showInlineResult(el, !!res.ok, `${res.message || '发送完成'}${detail ? '（' + detail + '）' : ''}`);
    } catch (err) {
      showInlineResult(el, false, err.message);
    }
  };

  $('btn-notify-test-ingest').onclick = async () => {
    const el = $('notify-test-result');
    el.classList.remove('hidden');
    el.className = 'inline-result';
    el.textContent = '正在向 Server酱 / 微信播报渠道发送真实格式的入库上新预览…';
    try {
      const res = await api('/api/notify/test-ingest', {
        method: 'POST',
        body: JSON.stringify({
          serverchan_keys: $('notify-serverchan-keys').value.trim(),
          wecom_webhook: $('notify-wecom-webhook').value.trim(),
          pushplus_token: $('notify-pushplus-token').value.trim(),
          pushplus_topic: $('notify-pushplus-topic').value.trim(),
        }),
      });
      const detail = (res.channels || []).map(c => `${c.channel}:${c.ok ? '成功' : c.error}`).join(' ｜ ');
      showInlineResult(el, !!res.ok, `${res.message || '发送完成'}${detail ? '（' + detail + '）' : ''}`);
    } catch (err) {
      showInlineResult(el, false, err.message);
    }
  };

  $('btn-daily4k-preview').onclick = async () => {
    const el = $('daily4k-run-result');
    el.classList.remove('hidden');
    el.className = 'inline-result';
    el.textContent = '正在按已保存条件拉取并预览命中片单…';
    try {
      const res = await api('/api/notify/daily4k/run', {
        method: 'POST',
        body: JSON.stringify({ dry_run: true, force: true }),
      });
      const names = (res.items || []).slice(0, 6).map(x => `${x.movie_title || x.title}(★${Number(x.douban_rating || 0).toFixed(1)})`).join('、');
      showInlineResult(el, true, `${res.message}${names ? '：' + names : ''}`);
    } catch (err) {
      showInlineResult(el, false, err.message);
    }
  };

  $('btn-daily4k-run').onclick = async () => {
    const btn = $('btn-daily4k-run');
    const el = $('daily4k-run-result');
    btn.disabled = true;
    el.classList.remove('hidden');
    el.className = 'inline-result';
    el.textContent = '正在拉取新片并推送到 Bark / 微信群…';
    try {
      const res = await api('/api/notify/daily4k/run', {
        method: 'POST',
        body: JSON.stringify({ dry_run: false, force: false }),
      });
      showInlineResult(el, true, res.message || '推送完成');
      loadDaily4KState().catch(() => {});
    } catch (err) {
      showInlineResult(el, false, err.message);
    } finally {
      btn.disabled = false;
    }
  };

  // --- 高清美剧 4K 追更（TV Series）---
  async function loadTVTrackerState() {
    tvTrackerState = await api('/api/tvtracker/state');
    renderTVTracker();
  }

  function renderTVTracker() {
    if (!tvTrackerState) return;
    const { config: tc = {}, shows = [], pending_count = 0, next_run, last_check_at, target_root_115 } = tvTrackerState;
    const chip = $('tvt-pending-chip');
    if (chip) {
      chip.textContent = String(pending_count);
      chip.classList.toggle('hidden', pending_count <= 0);
      chip.classList.toggle('active', pending_count > 0);
    }
    const modeText = tc.default_mode === 'auto' ? '默认自动入库 115' : '默认推送提醒（手动入库）';
    const interval = tc.interval_hours || 3;
    const sumBits = [`每 ${interval} 小时巡检海盗湾/EZTV/115`, modeText];
    if (next_run) sumBits.push(`下次 ${fmtShortTime(next_run)}`);
    if (last_check_at) sumBits.push(`上次 ${fmtShortTime(last_check_at)}`);
    $('tvt-summary-line').textContent = sumBits.join(' · ');

    const box = $('tvt-shows-list');
    if (!shows.length) {
      box.innerHTML = '<div class="logs-empty">暂无追更美剧，可点上方「从 TV Series 导入」或直接输入美剧名 / IMDB 号加入。</div>';
      return;
    }
    const defMode = tc.default_mode === 'auto' ? 'auto' : 'notify';
    box.innerHTML = shows.map(sh => {
      const effMode = sh.mode || defMode;
      const isAuto = effMode === 'auto';
      const pendingEps = (sh.pending || []).filter(p => p.status === 'pending');
      const submittedEps = (sh.pending || []).filter(p => p.status === 'submitted').slice(0, 5);
      const seasonBadge = sh.season > 0 ? `第 ${sh.season} 季` : '自动追最新季';
      const pendingHTML = pendingEps.length ? `<div class="tvt-pending-box">
        <div style="font-size:12px;font-weight:600;color:var(--accent)">发现 ${pendingEps.length} 集新资源（待手动入库）</div>
        ${pendingEps.map(pe => {
          const cands = Array.isArray(pe.candidates) && pe.candidates.length ? pe.candidates : [pe.best];
          const b = pe.best || cands[0] || {};
          const candSelect = cands.length > 1
            ? `<select class="item-target-select" data-tvt-cand aria-label="选择版本">${cands.map((c, idx) => {
                const lbl = `${c.quality || 'HD'} · ${c.source}${c.size_text ? ' · ' + c.size_text : ''}${c.seeders ? ' · 种' + c.seeders : ''}`;
                return `<option value="${idx}" title="${esc(c.title)}">${esc(lbl)}</option>`;
              }).join('')}</select>`
            : '';
          return `<div class="tvt-pending-row">
            <div class="tvt-pending-info">
              <div class="r4k-title-row">
                <strong style="font-size:13.5px">${esc(pe.ep_code)}</strong>
                ${b.quality ? `<span class="badge green">${esc(b.quality)}</span>` : ''}
                <span class="r4k-src-tag ${esc(b.source_group || 'tpb')}">${esc(b.source || '海盗湾')}</span>
                ${b.size_text ? `<span class="muted" style="font-size:12px">${esc(b.size_text)}</span>` : ''}
                ${b.seeders > 0 ? `<span class="muted" style="font-size:12px">做种 ${b.seeders}</span>` : ''}
              </div>
              <div class="r4k-raw-title" style="cursor:default" title="${esc(b.title || '')}">${esc(b.title || '')}</div>
            </div>
            <div class="tvt-pending-actions">
              ${candSelect}
              <button type="button" class="btn primary sm" data-tvt-submit="${esc(sh.id)}" data-tvt-ep="${esc(pe.ep_code)}">一键入库 115</button>
              <button type="button" class="btn ghost sm" data-tvt-ignore="${esc(sh.id)}" data-tvt-ep="${esc(pe.ep_code)}">忽略</button>
            </div>
          </div>`;
        }).join('')}
      </div>` : '';

      return `<div class="tvt-show-card ${sh.enabled ? '' : 'is-paused'}">
        <div class="tvt-show-top">
          <div class="wish-hist-main">
            <div class="wish-hist-head">
              <strong>${esc(sh.title)}</strong>
              ${sh.english_title && sh.english_title !== sh.title ? `<span class="muted" style="font-size:12.5px">${esc(sh.english_title)}</span>` : ''}
              ${sh.imdb_id ? `<span class="badge src-openlist">${esc(sh.imdb_id)}</span>` : ''}
              <span class="badge gray">${esc(seasonBadge)}</span>
              <span class="badge ${isAuto ? 'green' : 'amber'}">${isAuto ? '自动入库' : '仅提醒'}</span>
              ${sh.enabled ? '' : '<span class="badge red">已暂停</span>'}
            </div>
            <div class="wish-hist-sub">
              <span>存放：<code>${esc((target_root_115 || '/115/TVSeries') + '/' + sh.folder_name)}</code></span>
              <span>本地已有 <strong>${sh.local_count || 0}</strong> 集${sh.last_episode ? `（最新 ${esc(sh.last_episode)}）` : ''}</span>
              ${sh.last_check_at ? `<span>上次查新 ${esc(fmtShortTime(sh.last_check_at))}</span>` : ''}
              ${submittedEps.length ? `<span>已提交：${esc(submittedEps.map(x => x.ep_code).join(', '))}</span>` : ''}
            </div>
            ${sh.last_error ? `<div class="muted" style="font-size:11.5px;color:var(--amber)">提示：${esc(sh.last_error)}</div>` : ''}
          </div>
          <div class="wish-hist-actions">
            <button type="button" class="btn ghost sm" data-tvt-check="${esc(sh.id)}">查新</button>
            <button type="button" class="btn ghost sm" data-tvt-toggle-mode="${esc(sh.id)}" data-next-mode="${isAuto ? 'notify' : 'auto'}">${isAuto ? '切提醒' : '切自动'}</button>
            <button type="button" class="btn ghost sm" data-tvt-edit="${esc(sh.id)}">设置</button>
            <button type="button" class="btn danger sm" data-tvt-del="${esc(sh.id)}" data-tvt-title="${esc(sh.title)}">移除</button>
          </div>
        </div>
        ${pendingHTML}
      </div>`;
    }).join('');
  }

  function renderTVTrackerLibrary() {
    const q = ($('tvt-lib-search')?.value || '').trim().toLowerCase();
    const list = tvTrackerLibrary.filter(it => !q || (it.title + ' ' + it.folder_name).toLowerCase().includes(q));
    const box = $('tvt-lib-list');
    if (!list.length) {
      box.innerHTML = '<div class="logs-empty">未在本地 TV Series 目录找到匹配剧集。</div>';
      return;
    }
    box.innerHTML = list.map((it, idx) => `<div class="wish-hist-row">
      <div class="wish-hist-main">
        <div class="wish-hist-head">
          <strong>${esc(it.title)}</strong>
          ${it.season > 0 ? `<span class="badge gray">S${String(it.season).padStart(2, '0')}</span>` : ''}
          <span class="stat-pill">本地 ${it.local_count} 集${it.last_episode ? ` · 最新 ${esc(it.last_episode)}` : ''}</span>
        </div>
        <div class="wish-hist-sub"><code>${esc(it.folder_name)}</code></div>
      </div>
      <div class="wish-hist-actions">
        ${it.tracked
          ? '<button type="button" class="btn ghost sm" disabled>已追更 ✓</button>'
          : `<button type="button" class="btn primary sm" data-tvt-lib-add="${esc(it.folder_name)}" data-tvt-lib-title="${esc(it.title)}" data-tvt-lib-season="${it.season || 0}">加入追剧</button>`}
      </div>
    </div>`).join('');
  }

  $('tv-subtabs').onclick = e => {
    const pill = e.target.closest('.pill');
    if (!pill) return;
    switchTVTab(pill.dataset.tvtab);
  };

  $('tvt-add-form').onsubmit = async e => {
    e.preventDefault();
    const query = $('tvt-add-query').value.trim();
    if (!query) {
      toast('请输入美剧名或 IMDB 编号', true);
      return;
    }
    const season = parseInt($('tvt-add-season').value, 10) || 0;
    const btn = $('btn-tvt-add');
    btn.disabled = true;
    btn.textContent = '识别中…';
    try {
      const sh = await api('/api/tvtracker/shows', {
        method: 'POST',
        body: JSON.stringify({ query, season }),
      });
      $('tvt-add-query').value = '';
      $('tvt-add-season').value = '';
      toast(`已加入追剧：${sh.title}${sh.imdb_id ? ' (' + sh.imdb_id + ')' : ''}`);
      await loadTVTrackerState();
    } catch (err) {
      toast(err.message, true);
    } finally {
      btn.disabled = false;
      btn.textContent = '加入追剧';
    }
  };

  $('btn-tvt-check-all').onclick = async () => {
    const btn = $('btn-tvt-check-all');
    btn.disabled = true;
    btn.textContent = '巡检中…';
    try {
      const sum = await api('/api/tvtracker/check', { method: 'POST' });
      toast(sum.message || '巡检完成');
      await loadTVTrackerState();
    } catch (err) {
      toast('巡检失败：' + err.message, true);
    } finally {
      btn.disabled = false;
      btn.textContent = '立即巡检';
    }
  };

  $('btn-tvt-import-lib').onclick = async () => {
    $('tvt-lib-search').value = '';
    $('tvt-lib-list').innerHTML = '<div class="logs-empty">正在扫描本地 TV Series 目录…</div>';
    $('tvt-lib-mask').classList.add('show');
    try {
      const res = await api('/api/tvtracker/library');
      tvTrackerLibrary = Array.isArray(res.shows) ? res.shows : [];
      renderTVTrackerLibrary();
    } catch (err) {
      $('tvt-lib-list').innerHTML = `<div class="logs-empty">扫描失败：${esc(err.message)}</div>`;
    }
  };
  $('tvt-lib-search').oninput = () => renderTVTrackerLibrary();
  $('btn-tvt-lib-close').onclick = () => $('tvt-lib-mask').classList.remove('show');
  $('tvt-lib-mask').onclick = e => { if (e.target === $('tvt-lib-mask')) $('tvt-lib-mask').classList.remove('show'); };
  $('tvt-lib-list').onclick = async e => {
    const btn = e.target.closest('button[data-tvt-lib-add]');
    if (!btn) return;
    btn.disabled = true;
    btn.textContent = '导入中…';
    try {
      const folder = btn.dataset.tvtLibAdd;
      const title = btn.dataset.tvtLibTitle;
      const season = parseInt(btn.dataset.tvtLibSeason, 10) || 0;
      const sh = await api('/api/tvtracker/shows', {
        method: 'POST',
        body: JSON.stringify({ title, folder_name: folder, season }),
      });
      toast(`已导入追剧：${sh.title}${sh.imdb_id ? ' (' + sh.imdb_id + ')' : ''}`);
      const item = tvTrackerLibrary.find(x => x.folder_name === folder);
      if (item) item.tracked = true;
      renderTVTrackerLibrary();
      loadTVTrackerState().catch(() => {});
    } catch (err) {
      toast(err.message, true);
      btn.disabled = false;
      btn.textContent = '加入追剧';
    }
  };

  $('btn-tvt-open-cfg').onclick = () => {
    const tc = tvTrackerState?.config || config?.tv_tracker || {};
    $('tvt-cfg-enable').checked = tc.enable !== false;
    $('tvt-cfg-mode').value = tc.default_mode || 'notify';
    $('tvt-cfg-interval').value = tc.interval_hours || 3;
    $('tvt-cfg-quality').value = tc.prefer_quality || '2160p';
    $('tvt-cfg-seeds').value = tc.min_seeders || 3;
    $('tvt-cfg-root115').value = tc.target_root_115 || tvTrackerState?.target_root_115 || '/115/TVSeries';
    $('tvt-cfg-local').value = tc.local_strm_root || tvTrackerState?.local_strm_root || '/data/strm/TV_Series';
    $('tvt-cfg-mask').classList.add('show');
  };
  $('btn-tvt-cfg-close').onclick = () => $('tvt-cfg-mask').classList.remove('show');
  $('btn-tvt-cfg-cancel').onclick = () => $('tvt-cfg-mask').classList.remove('show');
  $('tvt-cfg-mask').onclick = e => { if (e.target === $('tvt-cfg-mask')) $('tvt-cfg-mask').classList.remove('show'); };
  $('btn-tvt-cfg-save').onclick = async () => {
    try {
      await updateConfig(next => {
        next.tv_tracker = {
          ...(next.tv_tracker || {}),
          enable: $('tvt-cfg-enable').checked,
          default_mode: $('tvt-cfg-mode').value || 'notify',
          interval_hours: Math.max(1, Math.min(24, parseInt($('tvt-cfg-interval').value, 10) || 3)),
          prefer_quality: $('tvt-cfg-quality').value || '2160p',
          min_seeders: Math.max(1, parseInt($('tvt-cfg-seeds').value, 10) || 3),
          target_root_115: $('tvt-cfg-root115').value.trim(),
          local_strm_root: $('tvt-cfg-local').value.trim(),
        };
      });
      $('tvt-cfg-mask').classList.remove('show');
      await loadTVTrackerState();
      toast('美剧追更策略已保存并热加载');
    } catch (err) {
      toast(err.message, true);
    }
  };

  $('btn-tvt-edit-close').onclick = () => $('tvt-edit-mask').classList.remove('show');
  $('btn-tvt-edit-cancel').onclick = () => $('tvt-edit-mask').classList.remove('show');
  $('tvt-edit-mask').onclick = e => { if (e.target === $('tvt-edit-mask')) $('tvt-edit-mask').classList.remove('show'); };
  $('btn-tvt-edit-save').onclick = async () => {
    if (!editingTVShowId) return;
    try {
      await api(`/api/tvtracker/shows/${encodeURIComponent(editingTVShowId)}`, {
        method: 'PUT',
        body: JSON.stringify({
          title: $('tvt-ed-title').value.trim(),
          english_title: $('tvt-ed-eng').value.trim(),
          imdb_id: $('tvt-ed-imdb').value.trim(),
          folder_name: $('tvt-ed-folder').value.trim(),
          season: Math.max(0, parseInt($('tvt-ed-season').value, 10) || 0),
          mode: $('tvt-ed-mode').value,
          quality: $('tvt-ed-quality').value,
          enabled: $('tvt-ed-enabled').checked,
        }),
      });
      $('tvt-edit-mask').classList.remove('show');
      toast('剧集追更设置已更新');
      await loadTVTrackerState();
    } catch (err) {
      toast(err.message, true);
    }
  };

  $('tvt-shows-list').onclick = async e => {
    const btn = e.target.closest('button');
    if (!btn) return;
    const { tvtCheck, tvtToggleMode, nextMode, tvtEdit, tvtDel, tvtTitle, tvtSubmit, tvtIgnore, tvtEp } = btn.dataset;
    if (tvtCheck) {
      btn.disabled = true;
      btn.textContent = '查新中…';
      try {
        const sum = await api(`/api/tvtracker/shows/${encodeURIComponent(tvtCheck)}/check`, { method: 'POST' });
        toast(sum.message || '查新完成');
        await loadTVTrackerState();
      } catch (err) {
        toast(err.message, true);
        btn.disabled = false;
        btn.textContent = '查新';
      }
      return;
    }
    if (tvtToggleMode) {
      btn.disabled = true;
      try {
        await api(`/api/tvtracker/shows/${encodeURIComponent(tvtToggleMode)}`, {
          method: 'PUT',
          body: JSON.stringify({ mode: nextMode }),
        });
        toast(nextMode === 'auto' ? '已切换为自动提交 115 入库' : '已切换为仅推送提醒（手动入库）');
        await loadTVTrackerState();
      } catch (err) {
        toast(err.message, true);
        btn.disabled = false;
      }
      return;
    }
    if (tvtEdit) {
      const sh = (tvTrackerState?.shows || []).find(x => x.id === tvtEdit);
      if (!sh) return;
      editingTVShowId = sh.id;
      $('tvt-ed-title').value = sh.title || '';
      $('tvt-ed-eng').value = sh.english_title || '';
      $('tvt-ed-imdb').value = sh.imdb_id || '';
      $('tvt-ed-folder').value = sh.folder_name || '';
      $('tvt-ed-season').value = String(sh.season || 0);
      $('tvt-ed-mode').value = sh.mode || '';
      $('tvt-ed-quality').value = sh.quality || '';
      $('tvt-ed-enabled').checked = sh.enabled !== false;
      $('tvt-edit-mask').classList.add('show');
      return;
    }
    if (tvtDel) {
      if (!confirm(`确定停止追更「${tvtTitle}」？（不会删除已有的本地 STRM 或网盘文件）`)) return;
      btn.disabled = true;
      try {
        await api(`/api/tvtracker/shows/${encodeURIComponent(tvtDel)}`, { method: 'DELETE' });
        toast('已移除追更');
        await loadTVTrackerState();
      } catch (err) {
        toast(err.message, true);
        btn.disabled = false;
      }
      return;
    }
    if (tvtSubmit && tvtEp) {
      const row = btn.closest('.tvt-pending-row');
      const sel = row?.querySelector('select[data-tvt-cand]');
      const candIdx = sel ? (parseInt(sel.value, 10) || 0) : 0;
      btn.disabled = true;
      btn.textContent = '提交中…';
      try {
        await api(`/api/tvtracker/shows/${encodeURIComponent(tvtSubmit)}/episodes/${encodeURIComponent(tvtEp)}/submit`, {
          method: 'POST',
          body: JSON.stringify({ candidate_idx: candIdx }),
        });
        toast(`已提交 ${tvtEp} 到 115 离线/秒存，完成后自动扫库刷新 Emby`);
        await loadTVTrackerState();
        refreshWishList().catch(() => {});
      } catch (err) {
        toast(err.message, true);
        btn.disabled = false;
        btn.textContent = '一键入库 115';
      }
      return;
    }
    if (tvtIgnore && tvtEp) {
      btn.disabled = true;
      try {
        await api(`/api/tvtracker/shows/${encodeURIComponent(tvtIgnore)}/episodes/${encodeURIComponent(tvtEp)}/ignore`, {
          method: 'POST',
        });
        toast(`已忽略 ${tvtEp}`);
        await loadTVTrackerState();
      } catch (err) {
        toast(err.message, true);
        btn.disabled = false;
      }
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

  function renderAdultVodSites() {
    const box = $('adult-vod-sites-list');
    if (!box) return;
    const sites = config?.wishlist?.adult_vod_sites || [];
    if (!sites.length) {
      box.innerHTML = '<div class="muted" style="font-size:12.5px">暂未添加私密在线源。可在上方自行填写标准苹果CMS JSON 接口或导入 TVBox JSON 链接。</div>';
      return;
    }
    box.innerHTML = sites.map((s, idx) => `<div class="tvbox-site-row">
      <label class="checkbox-inline" style="min-width:120px">
        <input type="checkbox" data-avod-toggle="${idx}" ${s.enabled ? 'checked' : ''}>
        <strong>${esc(s.name || s.key)}</strong>
      </label>
      <code class="tvbox-site-api">${esc(s.api)}</code>
      <button type="button" class="btn ghost sm" data-avod-test="${idx}">测试</button>
      <button type="button" class="btn danger sm" data-avod-del="${idx}">删除</button>
    </div>`).join('');
  }

  if ($('btn-adult-vod-add')) {
    $('btn-adult-vod-add').onclick = async () => {
      const apiURL = ($('adult-vod-api')?.value || '').trim();
      let name = ($('adult-vod-name')?.value || '').trim();
      if (!apiURL) {
        toast('请填写苹果CMS JSON 接口地址（如 https://.../api.php/provide/vod/）', true);
        return;
      }
      const btn = $('btn-adult-vod-add');
      btn.disabled = true;
      btn.textContent = '测试中…';
      try {
        const res = await api('/api/adult-vod/test', {
          method: 'POST',
          body: JSON.stringify({ key: 'avod', name: name || '自定义源', api: apiURL, enabled: true }),
        });
        if (!name) {
          try { name = new URL(apiURL).hostname; } catch { name = '自用在线源'; }
        }
        const key = 'avod_' + Date.now().toString(36);
        await updateConfig(next => {
          next.wishlist = { ...(next.wishlist || {}) };
          const cur = Array.isArray(next.wishlist.adult_vod_sites) ? [...next.wishlist.adult_vod_sites] : [];
          const norm = apiURL.replace(/\/+$/, '').toLowerCase();
          if (!cur.some(x => String(x.api || '').replace(/\/+$/, '').toLowerCase() === norm)) {
            cur.push({ key, name, api: apiURL, enabled: true });
          }
          next.wishlist.adult_vod_sites = cur;
        });
        $('adult-vod-name').value = '';
        $('adult-vod-api').value = '';
        renderAdultVodSites();
        toast(`添加成功：${res.message || '接口可用'}`);
      } catch (err) {
        toast('接口测试失败：' + err.message, true);
      } finally {
        btn.disabled = false;
        btn.textContent = '测试并添加';
      }
    };
  }

  if ($('btn-adult-vod-import')) {
    $('btn-adult-vod-import').onclick = async () => {
      const urlStr = ($('adult-vod-import-url')?.value || '').trim();
      if (!urlStr) {
        toast('请先粘贴 TVBox JSON 配置链接或单个接口地址', true);
        return;
      }
      const btn = $('btn-adult-vod-import');
      btn.disabled = true;
      btn.textContent = '解析中…';
      try {
        const res = await api('/api/adult-vod/import', {
          method: 'POST',
          body: JSON.stringify({ url: urlStr }),
        });
        const imported = Array.isArray(res.sites) ? res.sites : [];
        let added = 0;
        await updateConfig(next => {
          next.wishlist = { ...(next.wishlist || {}) };
          const cur = Array.isArray(next.wishlist.adult_vod_sites) ? [...next.wishlist.adult_vod_sites] : [];
          const seen = new Set(cur.map(x => String(x.api || '').replace(/\/+$/, '').toLowerCase()));
          for (const s of imported) {
            const norm = String(s.api || '').replace(/\/+$/, '').toLowerCase();
            if (!norm || seen.has(norm)) continue;
            seen.add(norm);
            cur.push({ key: s.key || ('avod_' + Math.random().toString(36).slice(2, 7)), name: s.name || s.key, api: s.api, enabled: true });
            added++;
          }
          next.wishlist.adult_vod_sites = cur;
        });
        $('adult-vod-import-url').value = '';
        renderAdultVodSites();
        toast(`已导入 ${added} 个私密在线源（共解析出 ${imported.length} 个标准接口）`);
      } catch (err) {
        toast('导入失败：' + err.message, true);
      } finally {
        btn.disabled = false;
        btn.textContent = '导入 JSON';
      }
    };
  }

  if ($('adult-vod-sites-list')) {
    $('adult-vod-sites-list').onchange = async e => {
      const cb = e.target.closest('input[data-avod-toggle]');
      if (!cb) return;
      const idx = parseInt(cb.dataset.avodToggle, 10);
      try {
        await updateConfig(next => {
          const cur = Array.isArray(next.wishlist?.adult_vod_sites) ? [...next.wishlist.adult_vod_sites] : [];
          if (cur[idx]) cur[idx] = { ...cur[idx], enabled: cb.checked };
          next.wishlist = { ...(next.wishlist || {}), adult_vod_sites: cur };
        });
        toast(cb.checked ? '已启用该在线源' : '已停用该在线源');
      } catch (err) {
        toast(err.message, true);
        renderAdultVodSites();
      }
    };
    $('adult-vod-sites-list').onclick = async e => {
      const testBtn = e.target.closest('button[data-avod-test]');
      if (testBtn) {
        const idx = parseInt(testBtn.dataset.avodTest, 10);
        const site = (config?.wishlist?.adult_vod_sites || [])[idx];
        if (!site) return;
        testBtn.disabled = true;
        testBtn.textContent = '测速…';
        try {
          const res = await api('/api/adult-vod/test', { method: 'POST', body: JSON.stringify(site) });
          toast(`${site.name}：${res.message}`);
        } catch (err) {
          toast(`${site.name} 失败：${err.message}`, true);
        } finally {
          testBtn.disabled = false;
          testBtn.textContent = '测试';
        }
        return;
      }
      const delBtn = e.target.closest('button[data-avod-del]');
      if (delBtn) {
        const idx = parseInt(delBtn.dataset.avodDel, 10);
        try {
          await updateConfig(next => {
            const cur = Array.isArray(next.wishlist?.adult_vod_sites) ? [...next.wishlist.adult_vod_sites] : [];
            cur.splice(idx, 1);
            next.wishlist = { ...(next.wishlist || {}), adult_vod_sites: cur };
          });
          renderAdultVodSites();
          toast('已删除该在线源');
        } catch (err) {
          toast(err.message, true);
        }
      }
    };
  }

  async function loadAdultVodPreviewEpisode(item, epIdx) {
    stopTVBoxPreviewMedia();
    const eps = (Array.isArray(item.episodes) && item.episodes.length)
      ? item.episodes
      : [{ index: 1, name: '正片', url: item.url }];
    const ep = eps.find(x => x.index === epIdx) || eps[0];
    if (!ep?.url) {
      setPreviewStatus('❌ 缺少有效播放地址', 'err');
      return;
    }
    const sel = $('tvbox-preview-ep');
    sel.innerHTML = eps.map(x =>
      `<option value="${x.index}" ${x.index === ep.index ? 'selected' : ''}>${esc(x.name || ('第' + x.index + '段'))}</option>`
    ).join('');
    setPreviewStatus('正在解析去广告 M3U8 清单…');
    $('tvbox-preview-badges').innerHTML = '';

    try {
      const res = await api('/api/adult-vod/preview', {
        method: 'POST',
        body: JSON.stringify({ url: ep.url }),
      });
      if (!tvboxPreviewItem || !tvboxPreviewItem._isAdultVod || tvboxPreviewItem.id !== item.id) {
        return;
      }
      tvboxPreviewItem._activeEp = ep;
      const badges = [];
      if (res.direct_mp4) {
        badges.push('<span class="stat-pill ok">MP4 直链</span>');
      } else {
        badges.push(`<span class="stat-pill ok">已去广告 ${res.ads_stripped || 0} 片</span>`);
        badges.push(`<span class="stat-pill ${res.encrypted ? 'warn' : 'ok'}">${res.encrypted ? '🔒 AES-128 加密' : '🔓 无加密标准流'}</span>`);
        badges.push(`<span class="stat-pill">${res.segments || 0} 个分片</span>`);
      }
      if (res.ts_host) badges.push(`<span class="stat-pill">CDN: ${esc(res.ts_host)}</span>`);
      $('tvbox-preview-badges').innerHTML = badges.join('');

      const video = $('tvbox-preview-video');
      const onReady = () => {
        setPreviewStatus(`✅ 在线预览就绪（${ep.name || '正片'} · 仅浏览器内播放，不会自动写库）`, 'ok');
      };
      video.onloadedmetadata = onReady;
      video.onplaying = onReady;
      video.onerror = () => {
        const code = video.error ? `code=${video.error.code}` : '';
        setPreviewStatus(`❌ 浏览器播放失败（${code || '视频流无法加载'}），可复制链接用外部播放器打开`, 'err');
      };

      const canNativeHls = res.direct_mp4 || !!video.canPlayType('application/vnd.apple.mpegurl');
      if (canNativeHls) {
        video.src = res.play_url;
        video.play().catch(() => {
          setPreviewStatus('已就绪，请点击播放器 ▶ 按钮开始播放', 'warn');
        });
      } else {
        const Hls = await ensureHlsJs();
        if (!Hls.isSupported()) {
          setPreviewStatus('❌ 当前浏览器不支持 HLS，请用 Safari / Chrome 播放', 'err');
          return;
        }
        const hls = new Hls({ maxBufferLength: 15, enableWorker: true });
        tvboxPreviewHls = hls;
        hls.on(Hls.Events.MANIFEST_PARSED, () => {
          video.play().catch(() => {
            setPreviewStatus('已解析清单，请点击播放器 ▶ 按钮开始播放', 'warn');
          });
        });
        hls.on(Hls.Events.ERROR, (_, data) => {
          if (data?.fatal) {
            setPreviewStatus(`❌ 在线播放失败（${data.type}: ${data.details}），可换源或复制链接`, 'err');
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

  function openAdultVodPreview(item) {
    tvboxPreviewItem = { ...item, _isAdultVod: true };
    const epCnt = (item.episodes && item.episodes.length) || 1;
    $('tvbox-preview-title').textContent = `在线预览 · ${item.title}`;
    $('tvbox-preview-sub').textContent = `${item.source || '私密在线源'} · 共 ${epCnt} 段 · 预览不入库，满意再按需保存 .strm`;
    const addBtn = $('btn-tvbox-preview-add');
    addBtn.disabled = false;
    addBtn.textContent = '保存 .strm 到私密目录';
    $('tvbox-preview-mask').classList.add('show');
    loadAdultVodPreviewEpisode(tvboxPreviewItem, 1);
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
    if (tvboxPreviewItem._isAdultVod) {
      loadAdultVodPreviewEpisode(tvboxPreviewItem, ep);
    } else {
      loadTVBoxPreviewEpisode(tvboxPreviewItem, ep);
    }
  };
  $('btn-tvbox-preview-close').onclick = closeTVBoxPreview;
  $('btn-tvbox-preview-cancel').onclick = closeTVBoxPreview;
  $('tvbox-preview-mask').onclick = e => { if (e.target === $('tvbox-preview-mask')) closeTVBoxPreview(); };
  $('btn-tvbox-preview-add').onclick = async () => {
    if (!tvboxPreviewItem) return;
    const item = tvboxPreviewItem;
    const btn = $('btn-tvbox-preview-add');
    btn.disabled = true;
    if (item._isAdultVod) {
      btn.textContent = '正在保存…';
      try {
        const ep = item._activeEp || (item.episodes && item.episodes[0]) || { name: '', url: item.url };
        const epSuffix = (item.episodes && item.episodes.length > 1 && ep.name) ? ` - ${ep.name}` : '';
        const res = await api('/api/adult-vod/save-strm', {
          method: 'POST',
          body: JSON.stringify({ title: item.title + epSuffix, url: ep.url || item.url }),
        });
        toast(`已保存 .strm 到私密目录（不触发推送）：${res.path}`);
        btn.textContent = '已保存 ✓';
      } catch (err) {
        toast('保存失败：' + err.message, true);
        btn.disabled = false;
        btn.textContent = '保存 .strm 到私密目录';
      }
      return;
    }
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
      btn.textContent = '立即追更';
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
      $('tvbox-cfg-mask').classList.remove('show');
      toast('采集源设置已保存并热加载');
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

  // 点击空白处关闭任务更多菜单
  document.addEventListener('click', e => {
    if (!e.target.closest('.task-more-wrap')) {
      document.querySelectorAll('.task-more-wrap.open').forEach(el => el.classList.remove('open'));
    }
  });

  // 任务列表按钮委托
  $('task-list').onclick = async e => {
    const moreBtn = e.target.closest('button[data-task-more]');
    if (moreBtn) {
      const wrap = moreBtn.closest('.task-more-wrap');
      const wasOpen = wrap.classList.contains('open');
      document.querySelectorAll('.task-more-wrap.open').forEach(el => el.classList.remove('open'));
      if (!wasOpen) wrap.classList.add('open');
      return;
    }
    const btn = e.target.closest('button');
    if (!btn) return;
    document.querySelectorAll('.task-more-wrap.open').forEach(el => el.classList.remove('open'));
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
