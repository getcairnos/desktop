package main

const panelScriptHTML = `<script>
(function () {
  var state = {
    routerUrl: '',
    optimalAdminUrl: '',
    paired: false,
    pairExpandedManual: false,
    tunDegraded: false,
    lanDevices: [],
    lanDevicesExpanded: false,
    otherDevices: [],
    otherDevicesExpanded: false,
    settingsAdvancedExpanded: false,
    lanDevicesHintText: '',
    lastLanFetchMs: 0,
    lastComputeFetchMs: 0,
    updatePhase: 'idle',
    updateLatestVer: '',
    updateDismissedVer: '',
    rlPairExpanded: false,
    rlSnap: null,
    ucDrawerExpanded: false,
    activeTab: 'connect',
    lanDeviceCount: 0,
    readyEngineCount: 0,
    themePref: 'system',
    statusSnap: null,
    repairSnap: null,
    antiRiskSnap: null,
    riskDrawerOpen: false,
    feedSnap: null,
    selectedStatusPill: '',
    lastDoctorLatencyMs: 0,
    canWrite: true,
    role: '',
    lastFullDiagReport: null,
    aiOpen: false,
    aiSending: false,
    aiAttachments: [],
    aiMessages: [],
    roamingSvcBusy: false,
    roamingSvcInstalled: false,
    roamingSvcRunning: false,
    onCairnLan: false,
    roamingAuto: false,
    roamingConnected: false,
    awayAIPrompt: null,
    antiBanGuard: null,
    routerProbeMap: {},
    routerProbeRecommendedID: '',
    routerProbing: false,
    pluginPushing: false,
    discoveredRouterIP: '',
    unpairedDiscoverDone: false,
    lanToolsLoaded: false,
    lanToolsData: null,
    lanToolsExpanded: false,
    pinnedLanDevices: [],
    customApiFormExpanded: false,
    cardUserToggled: {},
    memberNotifySentAt: 0,
    autoFixBusy: false,
    aiHubLastFetchMs: 0,
    aiPoolSnap: null,
    autopilotSnap: null,
    autopilotBusy: false,
    autopilotUserTriggered: false,
    autopilotLastRecActions: []
  };

  var desktopGuardState = {
    snap: null,
    lastFetchMs: 0,
    busy: false,
    dirty: false
  };

  function isRouterReachable() {
    return !!(state.statusSnap && state.statusSnap.bus_state === 'connected') || !!state.roamingConnected;
  }

  var THEME_ICONS = {
    system: '<circle cx="12" cy="12" r="9"></circle><path d="M12 3v18"></path><path d="M12 8l5-3"></path><path d="M12 12l6-3"></path><path d="M12 16l5-2"></path>',
    light: '<circle cx="12" cy="12" r="4"></circle><path d="M12 2v2"></path><path d="M12 20v2"></path><path d="m4.93 4.93 1.41 1.41"></path><path d="m17.66 17.66 1.41 1.41"></path><path d="M2 12h2"></path><path d="M20 12h2"></path><path d="m6.34 17.66-1.41 1.41"></path><path d="m19.07 4.93-1.41 1.41"></path>',
    dark: '<path d="M21 12.79A9 9 0 1 1 11.21 3 7 7 0 0 0 21 12.79z"></path>'
  };

  var THEME_LABELS = { system: '跟随系统', light: '浅色', dark: '深色' };

  function applyThemePref(pref, persist) {
    if (pref !== 'light' && pref !== 'dark' && pref !== 'system') pref = 'system';
    state.themePref = pref;
    document.documentElement.setAttribute('data-theme-pref', pref);
    if (pref === 'light' || pref === 'dark') {
      document.documentElement.setAttribute('data-theme', pref);
    } else {
      document.documentElement.removeAttribute('data-theme');
    }
    if (persist !== false) {
      try { window.localStorage.setItem('cairn_helper_theme', pref); } catch (_) {}
    }
    var quickBtn = $('btnQuickTheme');
    var quickIcon = $('quickThemeIcon');
    if (quickBtn) {
      quickBtn.title = '切换外观主题（当前：' + (THEME_LABELS[pref] || '跟随系统') + '）';
    }
    if (quickIcon && THEME_ICONS[pref]) {
      quickIcon.innerHTML = THEME_ICONS[pref];
    }
  }

  function updateDevicesTabBadge() {
    var badge = $('tabDevicesBadge');
    if (!badge) return;
    var cnt = state.lanDeviceCount > 0 ? state.lanDeviceCount : 0;
    if (cnt > 0) {
      badge.textContent = String(cnt);
      badge.classList.remove('hidden');
      badge.title = '在线设备 ' + state.lanDeviceCount + ' 台';
    } else {
      badge.textContent = '0';
      badge.classList.add('hidden');
    }
  }

  function normalizeTabName(tab) {
    var raw = String(tab || '').trim().toLowerCase();
    if (raw === 'connect') return 'overview';
    var valid = { overview: 1, roaming: 1, ai: 1, devices: 1, settings: 1 };
    return valid[raw] ? raw : 'overview';
  }

  function setActiveTab(tab, persist) {
    tab = normalizeTabName(tab);
    state.activeTab = tab;
    document.documentElement.setAttribute('data-active-tab', tab);
    var bodyEl = document.querySelector('.popover-body');
    if (bodyEl) bodyEl.scrollTop = 0;
    var nav = $('popoverTabNav');
    if (nav) {
      var btns = nav.querySelectorAll('.tab-btn[data-tab]');
      for (var i = 0; i < btns.length; i++) {
        btns[i].setAttribute('aria-selected', btns[i].getAttribute('data-tab') === tab ? 'true' : 'false');
      }
    }
    if (persist !== false) {
      try { window.localStorage.setItem('cairn_helper_tab', tab); } catch (_) {}
      try {
        if (window.history && window.history.replaceState) {
          window.history.replaceState(null, '', '#' + tab);
        }
      } catch (_) {}
    }
    if (tab === 'roaming') {
      updateLanToolsVisibility();
      if (isRouterReachable() && !state.lanToolsLoaded) {
        refreshLanTools();
      }
    } else if (tab === 'ai') {
      refreshAIShareHub(false);
      refreshComputeEngines(false);
      refreshDesktopGuardStatus(false);
    } else if (tab === 'devices') {
      refreshLanDevices(false);
    } else if (tab === 'settings') {
      refreshDesktopGuardStatus(false);
    }
  }

  function $(id) { return document.getElementById(id); }

  function escHTML(s) {
    return String(s || '').replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;').replace(/'/g, '&#39;');
  }

  function resolveTabForAnchor(anchorId) {
    if (!anchorId) return 'overview';
    if (anchorId === 'popoverRoamingCard' || anchorId === 'popoverLanToolsCard' || anchorId === 'popoverRemoteLanCard') {
      return 'roaming';
    }
    if (anchorId === 'popoverAIShareHubCard' || anchorId === 'popoverComputeEnginesCard' || anchorId === 'aiShareGuardCard') {
      return 'ai';
    }
    if (anchorId === 'popoverLanDevicesCard' || anchorId === 'popoverIsolationCard' || anchorId === 'popoverPluginSynergyCard') {
      return 'devices';
    }
    if (anchorId === 'popoverPrefsCard' || anchorId === 'trustedAdaptersCard' || anchorId === 'desktopSafetyGuardCard' || anchorId === 'stage3SettingsCard' || anchorId === 'popoverAdvancedSettingsCard') {
      return 'settings';
    }
    return 'overview';
  }

  function setCardCollapsed(cardId, collapsed, isUser) {
    var card = $(cardId);
    if (!card || !card.classList.contains('collapsible-card')) return;
    if (isUser) {
      state.cardUserToggled[cardId] = true;
    } else if (state.cardUserToggled[cardId]) {
      return;
    }
    card.classList.toggle('is-collapsed', !!collapsed);
    var head = card.querySelector('.collapsible-head');
    if (head) head.setAttribute('aria-expanded', collapsed ? 'false' : 'true');
  }

  function setCustomApiFormExpanded(expanded) {
    state.customApiFormExpanded = !!expanded;
    var form = $('aiHubCustomForm');
    var btn = $('btnToggleCustomApiForm');
    var txt = $('customApiToggleText');
    if (form) form.classList.toggle('hidden', !state.customApiFormExpanded);
    if (btn) btn.setAttribute('aria-expanded', state.customApiFormExpanded ? 'true' : 'false');
    if (txt) txt.textContent = state.customApiFormExpanded ? '收起自定义 API 表单 ▾' : '添加自定义本地 API ▸';
  }

  function isValidIPv4(s) {
    var parts = s.split('.');
    if (parts.length !== 4) return false;
    for (var i = 0; i < 4; i++) {
      if (!/^\d{1,3}$/.test(parts[i])) return false;
      var n = parseInt(parts[i], 10);
      if (n < 0 || n > 255) return false;
    }
    return true;
  }

  function normalizeLanPinKey(raw) {
    var s = String(raw || '').trim();
    if (!s || s.length > 64) return '';
    if (/^[0-9a-fA-F]{2}([:-][0-9a-fA-F]{2}){5}$/.test(s)) {
      return s.replace(/-/g, ':').toLowerCase();
    }
    if (isValidIPv4(s)) {
      return s;
    }
    if (s.indexOf(':') >= 0 && /^[0-9a-fA-F:.]+$/.test(s)) {
      return s.toLowerCase();
    }
    return '';
  }

  function lanDevicePinKey(dev) {
    if (!dev) return '';
    var mac = normalizeLanPinKey(dev.mac);
    if (mac) return mac;
    return normalizeLanPinKey(dev.ip);
  }

  function loadPinnedLanDevicesLocal() {
    try {
      var raw = window.localStorage.getItem('cairn_pinned_lan_devices');
      if (!raw) return [];
      var arr = JSON.parse(raw);
      if (!Array.isArray(arr)) return [];
      var seen = {};
      var out = [];
      for (var i = 0; i < arr.length; i++) {
        var k = normalizeLanPinKey(arr[i]);
        if (k && !seen[k]) {
          seen[k] = true;
          out.push(k);
        }
      }
      return out;
    } catch (_) {
      return [];
    }
  }

  function savePinnedLanDevicesLocal(list) {
    try {
      window.localStorage.setItem('cairn_pinned_lan_devices', JSON.stringify(Array.isArray(list) ? list : []));
    } catch (_) {}
  }

  state.pinnedLanDevices = loadPinnedLanDevicesLocal();

  function handleSafeJump(url) {
    if (!url) return;
    if (url.charAt(0) === '#') {
      if (state.riskDrawerOpen) closeRiskDrawer();
      if (state.aiOpen) closeAIDrawer();
      var anchorId = url.slice(1);
      setActiveTab(resolveTabForAnchor(anchorId), true);
      if (url === '#pairDrawerCard') {
        state.pairExpandedManual = true;
        if (state.statusSnap) renderStatus(state.statusSnap);
        var pBox = $('pairDrawerCard');
        if (pBox) pBox.className = 'pair-box';
        var pToggle = $('btnTogglePairBox');
        if (pToggle) pToggle.textContent = '收起';
        discoverLanRoutersInto($('pairDiscoverRow'), $('pairRouterIpInput'), false);
      }
      var target = document.getElementById(anchorId);
      if (target && target.classList && target.classList.contains('collapsible-card')) {
        setCardCollapsed(anchorId, false, true);
      }
      if (target && target.scrollIntoView) {
        target.scrollIntoView({ behavior: 'smooth', block: 'center' });
      }
      return;
    }
    if (/^https?:\/\//i.test(url)) {
      window.open(url, '_blank', 'noopener');
    }
  }

  function setHint(el, text, cls) {
    if (!el) return;
    el.textContent = text || '';
    el.className = 'msg-hint' + (cls ? ' ' + cls : '');
  }

  function setPill(el, text, cls) {
    if (!el) return;
    el.textContent = text || '';
    el.className = 'pill' + (cls ? ' ' + cls : '');
  }

  async function apiJSON(url, opts) {
    var resp = await fetch(url, opts || { cache: 'no-store' });
    var data = {};
    try { data = await resp.json(); } catch (_) {}
    if (resp.status === 403) {
      if (!data || !data.error) {
        data = data || {};
        data.error = '当前为普通成员（只读）模式，无权修改路由器配置，如需修改请联系管理员';
      }
    } else if (!resp.ok && data && !data.error) {
      data.error = 'HTTP ' + resp.status;
    }
    return { ok: resp.ok && data.ok !== false, status: resp.status, data: data };
  }

  function renderSavedRouters(routers) {
    var box = $('savedRoutersList');
    if (!box) return;
    if (!Array.isArray(routers) || routers.length <= 1) {
      box.className = 'compact-list hidden';
      box.innerHTML = '';
      return;
    }
    var probeMap = state.routerProbeMap || {};
    var recID = state.routerProbeRecommendedID || '';
    var hasFasterNonActive = false;
    var sorted = routers.slice();
    var hasProbe = Object.keys(probeMap).length > 0;
    if (hasProbe) {
      sorted.sort(function (a, b) {
        var pa = probeMap[a.id];
        var pb = probeMap[b.id];
        var ra = pa && pa.reachable ? 1 : 0;
        var rb = pb && pb.reachable ? 1 : 0;
        if (ra !== rb) return rb - ra;
        if (ra && rb && pa.latency_ms !== pb.latency_ms) return pa.latency_ms - pb.latency_ms;
        return 0;
      });
    }
    sorted.forEach(function (r) {
      if (recID && r.id === recID && !r.active) hasFasterNonActive = true;
    });

    box.className = 'compact-list';
    var headHTML = '<div class="saved-routers-head">'
      + '<span class="saved-routers-label">已保存路由器 (' + routers.length + ')</span>'
      + '<div class="saved-routers-actions">'
      + (hasFasterNonActive ? '<button type="button" class="btn btn-xs btn-primary" data-router-select-best="1"' + (state.routerProbing ? ' disabled' : '') + '>一键切最优</button>' : '')
      + '<button type="button" class="btn btn-xs" id="btnProbeRouters" data-router-probe="1"' + (state.routerProbing ? ' disabled' : '') + '>' + (state.routerProbing ? '测速中...' : '测速优选') + '</button>'
      + '</div>'
      + '</div>';

    var rowsHTML = sorted.map(function (r) {
      var id = escHTML(r.id);
      var name = escHTML(r.name || ('成蹊 CairnOS (' + r.router_ip + ')'));
      var ip = escHTML(r.router_ip + (r.router_port && r.router_port !== 80 ? ':' + r.router_port : ''));
      var p = probeMap[r.id];
      var probeBadge = '';
      if (p) {
        if (p.reachable) {
          var isRec = !!(p.recommended || (recID && r.id === recID));
          probeBadge = '<span class="pill ' + (isRec ? 'ok' : '') + ' router-probe-pill" title="探测延迟 ' + p.latency_ms + 'ms">' + p.latency_ms + 'ms' + (isRec ? ' · 推荐' : '') + '</span>';
        } else {
          probeBadge = '<span class="pill err router-probe-pill" title="' + escHTML(p.error || '不可达') + '">离线</span>';
        }
      }
      var actions = r.active
        ? '<span class="pill ok">当前</span>'
        : '<button type="button" class="btn btn-xs" data-router-switch="' + id + '">切换</button>'
          + '<button type="button" class="btn btn-xs" data-router-del="' + id + '">移除</button>';
      return '<div class="compact-row' + (r.active ? ' active' : '') + '">'
        + '<span class="row-dot' + (r.active ? ' on' : '') + '"></span>'
        + '<span class="row-name" title="' + name + '">' + name + '</span>'
        + '<span class="row-ip" title="路由器地址">' + ip + '</span>'
        + probeBadge
        + actions
        + '</div>';
    }).join('');
    box.innerHTML = headHTML + rowsHTML;
  }

  function getRoleDisplay(snap) {
    if (!snap || !(snap.paired || snap.has_creds)) {
      return { label: '待配对', cls: 'pill role-pill', tip: '完成路由器配对后显示设备权限角色' };
    }
    var r = String(snap.role || '').toLowerCase();
    if (r === 'member' || snap.can_write === false) {
      return { label: '普通成员', cls: 'pill role-pill', tip: '当前以普通成员身份配对（路由器配置仅只读）' };
    }
    return { label: '管理员', cls: 'pill role-pill primary', tip: '当前以管理员身份配对' };
  }

  function updateHeaderConnTooltip() {
    var pill = $('headerConnPill');
    var snap = state.statusSnap;
    if (!pill || !snap) return;
    var parts = [];
    var busSt = String(snap.bus_state || 'disconnected');
    var tunnelReadyUnpaired = Boolean(snap.tunnel_ready_unpaired) && !state.paired;
    if (busSt === 'connected') {
      parts.push('已连接');
    } else if (tunnelReadyUnpaired) {
      parts.push('隧道已通 · 待配对');
    } else if (busSt === 'connecting' || snap.pairing) {
      parts.push(snap.pairing ? '配对中' : '连接中');
    } else if (busSt === 'auth_expired') {
      parts.push('需重连');
    } else {
      parts.push('未连接');
    }
    var roleInfo = getRoleDisplay(snap);
    if (roleInfo && roleInfo.label && !tunnelReadyUnpaired) {
      parts.push(roleInfo.label);
    }
    parts.push('路由器：' + (snap.router_ip || '未配置'));
    var ms = 0;
    if (state.rlSnap && state.rlSnap.active_router && state.rlSnap.active_router.latency_ms) {
      ms = state.rlSnap.active_router.latency_ms;
    } else if (state.lastDoctorLatencyMs > 0) {
      ms = state.lastDoctorLatencyMs;
    }
    if (ms > 0) parts.push('延迟：' + ms + 'ms');
    if (snap.tunnel_ready_unpaired && !(snap.paired || snap.has_creds)) {
      if (snap.tunnel_proxy_url) parts.push('本地通道：' + snap.tunnel_proxy_url);
    } else if (snap.paired || snap.has_creds) {
      if (snap.lan_verified) {
        parts.push('内网指纹：已校验');
      } else if (snap.lan_mismatch_reason) {
        parts.push('内网指纹异常：' + snap.lan_mismatch_reason);
      } else {
        parts.push('内网指纹：待校验');
      }
    }
    pill.title = parts.join(' · ');
  }

  function formatRemainingExpiry(isoStr) {
    var raw = String(isoStr || '').trim();
    if (!raw) return '';
    var ts = Date.parse(raw);
    if (!isFinite(ts)) return '';
    var diffSec = Math.floor((ts - Date.now()) / 1000);
    if (diffSec <= 0) return '已到期';
    var hrs = Math.floor(diffSec / 3600);
    var mins = Math.floor((diffSec % 3600) / 60);
    if (hrs >= 24) {
      var days = Math.floor(hrs / 24);
      var remH = hrs % 24;
      return '余 ' + days + '天' + (remH > 0 ? (remH + 'h') : '');
    }
    if (hrs > 0) return '余 ' + hrs + 'h' + (mins > 0 ? (mins + 'm') : '');
    return '余 ' + Math.max(1, mins) + 'm';
  }

  function updateLanToolsVisibility() {
    var card = $('popoverLanToolsCard');
    var devHead = $('lanToolsDevicesSubhead');
    var pill = $('lanToolsSummaryPill');
    var devList = $('lanToolsDevicesList');
    if (!card) return;
    if (devHead) {
      devHead.textContent = state.canWrite
        ? '局域网电脑（远程开机 / 远程桌面）'
        : '局域网电脑（远程桌面）';
    }
    var reachable = state.paired && isRouterReachable();
    if (!reachable) {
      if (pill) setPill(pill, state.paired ? '离线' : '未连接', '');
      if (devList && !state.lanToolsLoaded) {
        devList.innerHTML = '<div class="router-sub">连上路由器后可用（远程开机 / 桌面 / NAS / 快传）</div>';
      }
      return;
    }
    if (state.activeTab === 'roaming' && !state.lanToolsLoaded) {
      refreshLanTools();
    }
  }

  function updateMemberRouteNotice(snap) {
    var bar = $('memberRouteNoticeBar');
    var txt = $('memberRouteNoticeText');
    if (!bar || !txt || !snap) return;
    var isMember = state.paired && !state.canWrite;
    var busSt = String(snap.bus_state || '');
    var routerUnhealthy = isMember && (busSt === 'disconnected' || busSt === 'auth_expired');
    if (!routerUnhealthy) {
      bar.classList.add('hidden');
      return;
    }
    txt.textContent = '路由器线路波动，已自动通知管理员处理';
    bar.classList.remove('hidden');
    var now = Date.now();
    if (now - state.memberNotifySentAt > 5 * 60 * 1000) {
      state.memberNotifySentAt = now;
      apiJSON('/api/diag/notify-admin', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          summary: '成员端检测到路由器连接或线路波动，请管理员协助检查',
          category: 'route_fluctuation'
        })
      }).catch(function () {});
    }
  }

  function renderStatus(snap) {
    if (!snap) return;
    state.statusSnap = snap;
    var verEl = $('helperVersionPill');
    if (verEl) verEl.textContent = snap.version_display || snap.version || 'v1.0.0';

    var ipInput = $('pairRouterIpInput');
    if (ipInput && !ipInput.value && snap.router_ip) {
      ipInput.value = snap.router_ip;
    }

    state.routerUrl = snap.router_url || (snap.router_ip ? ('http://' + snap.router_ip + (snap.router_port && snap.router_port !== 80 ? ':' + snap.router_port : '')) : '');
    state.paired = !!(snap.paired || snap.has_creds);

    var dot = $('headerOnlineDot');
    var connPill = $('headerConnPill');
    var busSt = String(snap.bus_state || 'disconnected');
    var tunnelReadyUnpaired = Boolean(snap.tunnel_ready_unpaired) && !state.paired;
    if (busSt === 'connected') {
      if (dot) dot.className = 'brand-dot online';
      if (connPill) connPill.className = 'topbar-status-btn ok';
      setPill($('routerOnlinePill'), '已连接', 'ok');
      setPill($('busStatePill'), '已就绪', 'ok');
      setHint($('pairHintText'), '', '');
    } else if (tunnelReadyUnpaired) {
      if (dot) dot.className = 'brand-dot warn';
      if (connPill) connPill.className = 'topbar-status-btn warn';
      setPill($('routerOnlinePill'), '隧道已通 · 待配对', 'warn');
      setPill($('busStatePill'), snap.pairing ? '配对中' : '待配对', 'warn');
    } else if (busSt === 'connecting' || snap.pairing) {
      if (dot) dot.className = 'brand-dot warn';
      if (connPill) connPill.className = 'topbar-status-btn warn';
      setPill($('routerOnlinePill'), snap.pairing ? '配对中' : '连接中', 'warn');
      setPill($('busStatePill'), '连接中', 'warn');
    } else if (busSt === 'auth_expired') {
      if (dot) dot.className = 'brand-dot err';
      if (connPill) connPill.className = 'topbar-status-btn err';
      setPill($('routerOnlinePill'), '需重新配对', 'err');
      setPill($('busStatePill'), '需重连', 'err');
    } else {
      if (dot) dot.className = 'brand-dot';
      if (connPill) connPill.className = 'topbar-status-btn';
      setPill($('routerOnlinePill'), state.paired ? '离线' : '未配对', state.paired ? 'warn' : '');
      setPill($('busStatePill'), '未连接', '');
    }

    var roleInfo = getRoleDisplay(snap);
    state.role = String(snap.role || '').toLowerCase();
    state.canWrite = !state.paired ? false : (snap.can_write !== false && state.role !== 'member');
    updateHeaderConnTooltip();
    var rolePill = $('headerRolePill');
    var cardRolePill = $('routerCardRolePill');
    if (rolePill) {
      rolePill.textContent = roleInfo.label;
      rolePill.className = tunnelReadyUnpaired ? (roleInfo.cls + ' hidden') : roleInfo.cls;
      rolePill.title = roleInfo.tip;
    }
    if (cardRolePill) {
      cardRolePill.textContent = roleInfo.label;
      cardRolePill.className = tunnelReadyUnpaired ? (roleInfo.cls + ' hidden') : roleInfo.cls;
      cardRolePill.title = roleInfo.tip;
    }
    var expPill = $('headerExpiresPill');
    var cardExpPill = $('routerCardExpiresPill');
    var expText = state.paired ? formatRemainingExpiry(snap.expires_at) : '';
    [expPill, cardExpPill].forEach(function (el) {
      if (!el) return;
      if (expText) {
        el.textContent = expText;
        el.title = '限时授权到期时间：' + snap.expires_at;
        el.classList.remove('hidden');
      } else {
        el.textContent = '';
        el.classList.add('hidden');
      }
    });
    var settingsRole = $('settingsRoleText');
    if (settingsRole) {
      settingsRole.textContent = '当前权限：' + roleInfo.label;
    }
    var pluginPushRow = $('adminPluginPushRow');
    if (pluginPushRow) {
      pluginPushRow.classList.toggle('hidden', !(state.paired && state.canWrite));
    }
    var rlAdminLink = $('btnRlAllowedAdminLink');
    if (rlAdminLink && state.rlSnap) {
      var rlAllowed = Array.isArray(state.rlSnap.allowed_services) ? state.rlSnap.allowed_services.filter(Boolean) : [];
      rlAdminLink.classList.toggle('hidden', !(rlAllowed.length > 0 && state.canWrite));
    }
    updateAIRoleBadge();

    var routerLabel = snap.router_ip ? ('成蹊 CairnOS (' + snap.router_ip + ')') : '成蹊 CairnOS';
    $('routerDisplayName').textContent = routerLabel;
    if ($('routerCalmName')) {
      $('routerCalmName').textContent = routerLabel;
    }
    var subText = '';
    var subIsErr = false;
    var snapPairMsg = String(snap.pair_message || '').trim();
    var pairMsgIsErr = /失败|无效|截断|不完整|拒绝|超时|过期|错误/.test(snapPairMsg);
    if (busSt === 'connected') {
      subText = '已就绪，正常上网即可（关闭窗口会在右下角安静运行）';
      if (!snap.pairing && snapPairMsg && snapPairMsg.indexOf('导入连接失败') === 0) {
        if (state.lastShownImportErrMsg !== snapPairMsg) {
          state.lastShownImportErrMsg = snapPairMsg;
          setPairHintWithCairnFallback(snapPairMsg, 'err', true);
          state.pairExpandedManual = true;
        }
      } else {
        state.lastShownImportErrMsg = '';
      }
    } else if (tunnelReadyUnpaired) {
      if (snap.pairing) {
        subText = snapPairMsg || '已连通目标路由器，正在完成最后一步配对';
      } else {
        subText = '已连通目标路由器，输入 8 位配对码即可完成最后一步';
      }
      subIsErr = false;
    } else if (busSt === 'connecting' || snap.pairing) {
      subText = snapPairMsg || '正在连接路由器，请稍候...';
    } else if (busSt === 'auth_expired') {
      subText = snapPairMsg || '连接凭证已失效，请重新连接路由器';
      subIsErr = true;
    } else if (snapPairMsg) {
      subText = snapPairMsg;
      subIsErr = pairMsgIsErr;
    } else {
      subText = state.paired
        ? '暂未连上路由器，请确认已接入路由器网络或点击下方重连'
        : '尚未连接路由器，可一键申请或直接导入 .cairn 文件';
    }
    $('routerStatusSub').textContent = subText;
    $('routerStatusSub').title = subText;
    $('routerStatusSub').classList.toggle('is-err', subIsErr);

    var guardRow = $('guardianSummaryRow');
    var guardText = $('guardianSummaryText');
    var dlpPill = $('routerAiDlpPill');
    if (guardRow && guardText) {
      var gs = snap.guardian_stats || {};
      var hs = snap.router_handshake || {};
      var hsFeat = hs.features || {};
      var sseSt = snap.sse_status || {};
      var summaryStr = '';
      if (gs.available) {
        if (gs.summary_text) {
          summaryStr = gs.summary_text;
        } else {
          var gParts = [];
          if (gs.streak_days > 0) gParts.push('连续护航 ' + gs.streak_days + ' 天');
          if (gs.blocked_count > 0) gParts.push('累计拦截 ' + gs.blocked_count + ' 次');
          summaryStr = gParts.length > 0 ? gParts.join(' · ') : '安全守护运行中';
        }
      }
      var showDlp = Boolean(hs.supported && hsFeat.ai_dlp_status);
      if (dlpPill) {
        dlpPill.classList.toggle('hidden', !showDlp);
      }
      if (summaryStr || showDlp) {
        guardText.textContent = summaryStr || '已启用实时安全能力协同';
        var tipParts = [];
        if (summaryStr) tipParts.push(summaryStr);
        if (sseSt.connected) tipParts.push('实时事件流已连接');
        if (hs.license && hs.license.tier) tipParts.push('授权等级：' + hs.license.tier);
        guardText.title = tipParts.join(' · ');
        guardRow.classList.remove('hidden');
      } else {
        guardText.textContent = '';
        guardRow.classList.add('hidden');
      }
    }

    var busDetail = $('busDetailText');
    if (busDetail) {
      if (snap.last_tool_call) {
        busDetail.textContent = '最近协同操作：' + snap.last_tool_call;
      } else if (busSt === 'connected') {
        busDetail.textContent = '已就绪 · 可在路由器后台统一管理本机 AI 协同能力';
      } else {
        busDetail.textContent = '连接路由器后，可在路由器后台统一管理本机协同能力';
      }
    }

    renderSavedRouters(snap.saved_routers || []);

    var needConnectCta = (!state.paired || busSt === 'disconnected' || busSt === 'auth_expired') && !snap.pairing && busSt !== 'connecting';
    var pairBox = $('pairDrawerCard');
    var showPair = state.pairExpandedManual || busSt === 'auth_expired';
    if (pairBox) {
      var wasHidden = pairBox.classList.contains('hidden');
      pairBox.className = showPair ? 'pair-box' : 'pair-box hidden';
      if (showPair && wasHidden) {
        discoverLanRoutersInto($('pairDiscoverRow'), $('pairRouterIpInput'), false);
      }
    }
    var ctaRow = $('routerConnectCtaRow');
    var quickBtn = $('btnQuickConnectRouter');
    var fallbackBtn = $('btnTogglePairFallback');
    if (quickBtn && !quickBtn.disabled) {
      if (state.paired && busSt !== 'auth_expired') {
        quickBtn.textContent = '立即重连';
        quickBtn.setAttribute('data-cta-mode', 'reconnect');
      } else {
        quickBtn.textContent = state.discoveredRouterIP
          ? ('一键申请接入（' + state.discoveredRouterIP + ' · 无需输码）')
          : '一键申请接入（无需输码）';
        quickBtn.setAttribute('data-cta-mode', 'pair');
      }
    }
    if (fallbackBtn) {
      fallbackBtn.textContent = state.paired ? '切换路由器 / 输码 ▾' : '配对码 / 扫码接入 ▾';
    }
    var tunnelPairBox = $('tunnelQuickPairBox');
    var showTunnelQuickPair = tunnelReadyUnpaired && (!snap.pairing || state.tunnelQuickPairSubmitting) && !showPair;
    if (tunnelPairBox) {
      tunnelPairBox.className = showTunnelQuickPair ? 'tunnel-pair-box' : 'tunnel-pair-box hidden';
      if (showTunnelQuickPair && !state.tunnelQuickPairSubmitting && snapPairMsg && state.lastTunnelPairMsg !== snapPairMsg) {
        state.lastTunnelPairMsg = snapPairMsg;
        setHint($('tunnelPairHint'), snapPairMsg, pairMsgIsErr ? 'err' : '');
      } else if (!tunnelReadyUnpaired) {
        state.lastTunnelPairMsg = '';
        setHint($('tunnelPairHint'), '', '');
      }
    }
    if (ctaRow) {
      ctaRow.className = (needConnectCta && !showPair && !showTunnelQuickPair) ? 'connect-cta-row' : 'connect-cta-row hidden';
    }
    if (!state.paired && !state.unpairedDiscoverDone) {
      state.unpairedDiscoverDone = true;
      autoDiscoverUnpairedRouter();
    }
    updateLanToolsVisibility();
    if (state.rlSnap) {
      renderRemoteLan(state.rlSnap);
    }
    updateMemberRouteNotice(snap);
    var toggleBtn = $('btnTogglePairBox');
    if (toggleBtn) {
      toggleBtn.textContent = showPair ? '收起' : '切换/接入';
      toggleBtn.classList.toggle('hidden', busSt === 'auth_expired');
    }
    var lanMismatch = Boolean(snap.paired && snap.lan_verified === false && snap.lan_mismatch_reason);
    var isCalmConnected = (busSt === 'connected') && !tunnelReadyUnpaired && !snap.pairing && !subIsErr && !showPair && !state.pairExpandedManual && !lanMismatch;
    var routerCardEl = $('popoverRouterCard');
    if (routerCardEl) {
      routerCardEl.classList.toggle('is-calm-compact', isCalmConnected);
    }
    var calmTipParts = ['已就绪，正常上网即可（关闭窗口会在右下角安静运行）'];
    if ($('guardianSummaryText') && $('guardianSummaryText').textContent) {
      calmTipParts.push($('guardianSummaryText').textContent);
    }
    var calmFullTip = calmTipParts.join(' · ');
    if ($('routerCalmLeft')) $('routerCalmLeft').title = calmFullTip;
    if ($('routerCalmPill')) $('routerCalmPill').title = calmFullTip;
    var pairStartBtn = $('btnPairStart');
    if (pairStartBtn && !pairStartBtn.disabled) {
      pairStartBtn.textContent = snap.pairing ? '等待批准中...' : '请求连接';
    }

    if (typeof snap.on_cairn_lan === 'boolean') {
      state.onCairnLan = snap.on_cairn_lan;
    }
    if (typeof snap.roaming_auto === 'boolean') {
      state.roamingAuto = snap.roaming_auto;
    }
    renderAwayAIPrompt(snap.away_ai_prompt || null);
    renderAntiBanGuard(snap.antiban_guard || null);
    updateRoamingCardVisibility();
    updateRoamingSyncBtnVisibility();

    var chkAuto = $('chkAutoStart');
    if (chkAuto) chkAuto.checked = !!snap.auto_start;
    var chkMute = $('chkMuteNotif');
    if (chkMute) chkMute.checked = !!snap.mute_notifications;
    renderTrustedAdapters(Array.isArray(snap.trusted_virtual_adapters) ? snap.trusted_virtual_adapters : []);
    if (Array.isArray(snap.pinned_lan_devices)) {
      var nextPinned = snap.pinned_lan_devices.map(normalizeLanPinKey).filter(Boolean);
      var prevJson = JSON.stringify(state.pinnedLanDevices || []);
      var nextJson = JSON.stringify(nextPinned);
      if (prevJson !== nextJson) {
        state.pinnedLanDevices = nextPinned;
        savePinnedLanDevicesLocal(nextPinned);
        if (state.lanToolsLoaded && state.lanToolsData) {
          renderLanToolsDevices();
        }
      }
    }

    var adminBtn = $('btnOpenRouterAdmin');
    var curRole = String(snap.role || snap.user_role || '').toLowerCase();
    var hideAdmin = curRole === 'member';
    if (adminBtn) adminBtn.className = hideAdmin ? 'footer-link hidden' : 'footer-link';

    renderLocalStatusPills();
  }

  function openRiskDrawer() {
    var drawer = $('riskAlertDrawer');
    if (!drawer) return;
    var alerts = (state.antiRiskSnap && Array.isArray(state.antiRiskSnap.alerts)) ? state.antiRiskSnap.alerts : [];
    if (alerts.length === 0) return;
    state.riskDrawerOpen = true;
    setHint($('antiRiskHint'), '', '');
    drawer.className = 'ai-drawer risk-drawer';
    var closeBtn = $('btnCloseRiskDrawer');
    if (closeBtn) closeBtn.focus();
  }

  function closeRiskDrawer() {
    var drawer = $('riskAlertDrawer');
    if (!drawer) return;
    state.riskDrawerOpen = false;
    drawer.className = 'ai-drawer risk-drawer hidden';
  }

  function renderTrustedAdapters(list) {
    var listEl = $('trustedAdaptersList');
    var countPill = $('trustedAdaptersCountPill');
    var items = Array.isArray(list) ? list : [];
    state.trustedVirtualAdapters = items;
    if (countPill) {
      setPill(countPill, items.length > 0 ? (items.length + ' 项') : '暂无', items.length > 0 ? 'ok' : '');
    }
    setCardCollapsed('trustedAdaptersCard', items.length === 0, false);
    if (!listEl) return;
    if (items.length === 0) {
      listEl.innerHTML = '<div class="router-sub">暂无已信任的虚拟网卡</div>';
      return;
    }
    listEl.innerHTML = items.map(function (name) {
      var safeName = escHTML(String(name || ''));
      return '<div class="compact-row">'
        + '<span class="row-dot on"></span>'
        + '<span class="row-name" title="' + safeName + '">' + safeName + '</span>'
        + '<button type="button" class="btn btn-xs" data-untrust-adapter="' + safeName + '">恢复检测</button>'
        + '</div>';
    }).join('');
  }

  function renderAntiRiskAlerts(resp) {
    var banner = $('popoverAntiRiskCard');
    var bannerDot = $('antiRiskBannerDot');
    var bannerText = $('antiRiskBannerText');
    var drawerTitle = $('riskDrawerTitle');
    var listEl = $('antiRiskList');
    var cntPill = $('antiRiskCountPill');
    if (!banner || !listEl) return;
    state.antiRiskSnap = resp || null;
    var alerts = (resp && Array.isArray(resp.alerts)) ? resp.alerts : [];
    if (alerts.length === 0) {
      banner.className = 'anti-risk-banner hidden';
      if (bannerText) {
        bannerText.textContent = '防风控提醒 · 0 项';
        bannerText.title = '';
      }
      if (drawerTitle) drawerTitle.textContent = '防风控安全提醒（0 项）';
      listEl.innerHTML = '';
      if (cntPill) setPill(cntPill, '0 项', '');
      setHint($('antiRiskHint'), '', '');
      if (state.riskDrawerOpen) closeRiskDrawer();
      return;
    }
    var hasCritical = alerts.some(function (a) { return a && a.severity === 'critical'; });
    banner.className = 'anti-risk-banner' + (hasCritical ? '' : ' sev-warn');
    if (bannerDot) bannerDot.className = 'brand-dot ' + (hasCritical ? 'err' : 'warn');
    var firstTitle = (alerts[0] && alerts[0].title) ? String(alerts[0].title) : '检测到安全风控风险';
    var summaryText = '防风控提醒 · ' + alerts.length + ' 项（' + firstTitle + '）';
    if (bannerText) {
      bannerText.textContent = summaryText;
      bannerText.title = summaryText;
    }
    if (drawerTitle) drawerTitle.textContent = '防风控安全提醒（' + alerts.length + ' 项）';
    if (cntPill) setPill(cntPill, hasCritical ? '严重' : '提醒', hasCritical ? 'err' : 'warn');

    listEl.innerHTML = alerts.map(function (a) {
      if (!a) return '';
      var id = escHTML(a.id);
      var sev = String(a.severity || 'warn');
      var sevLabel = sev === 'critical' ? '严重' : (sev === 'info' ? '提示' : '提醒');
      var sevCls = sev === 'critical' ? 'err' : (sev === 'info' ? '' : 'warn');
      var apps = Array.isArray(a.active_risk_apps) ? a.active_risk_apps : [];
      var appsHtml = apps.length > 0
        ? '<div class="anti-risk-apps"><span>受影响应用：</span>' + apps.map(function (app) { return '<span class="pill">' + escHTML(app) + '</span>'; }).join('') + '</div>'
        : '';
      var btns = [];
      var actions = Array.isArray(a.actions) ? a.actions : [];
      for (var i = 0; i < actions.length; i++) {
        var act = actions[i];
        if (!act) continue;
        var actId = escHTML(act.id || '');
        var isSoft = act.style === 'soft';
        if (act.kind === 'recheck' || act.id === 'recheck_alerts') {
          var rcCls = act.style === 'primary' ? 'btn btn-xs btn-primary' : 'btn btn-xs';
          btns.push('<button type="button" class="' + rcCls + '" data-ar-recheck="1" data-ar-action-id="' + (actId || 'recheck_alerts') + '" data-ar-alert-id="' + id + '">' + escHTML(act.label || '重新检测') + '</button>');
        } else if (act.kind === 'rebind_home') {
          var rbCls = isSoft ? 'btn btn-xs' : 'btn btn-xs btn-primary';
          btns.push('<button type="button" class="' + rbCls + '" data-ar-rebind-home="' + escHTML(act.endpoint || '/api/roaming/rebind-home') + '" data-ar-action-id="' + actId + '" data-ar-alert-id="' + id + '">' + escHTML(act.label || '确认是我的路由器并重新绑定') + '</button>');
        } else if (act.kind === 'enable_roaming') {
          var erCls = isSoft ? 'btn btn-xs' : 'btn btn-xs btn-primary';
          btns.push('<button type="button" class="' + erCls + '" data-ar-enable-roaming="1" data-ar-action-id="' + actId + '" data-ar-alert-id="' + id + '">' + escHTML(act.label || '立即开启随身 AI 护航') + '</button>');
        } else if (act.kind === 'trust_adapter') {
          var taCls = isSoft ? 'btn btn-xs' : 'btn btn-xs btn-primary';
          var taList = Array.isArray(act.adapters) ? act.adapters : [];
          btns.push('<button type="button" class="' + taCls + '" data-ar-trust-adapter="1" data-ar-adapters="' + escHTML(JSON.stringify(taList)) + '" data-ar-action-id="' + (actId || 'trust_adapter') + '" data-ar-alert-id="' + id + '">' + escHTML(act.label || '信任此网卡') + '</button>');
        } else if (act.kind === 'repair' && act.endpoint) {
          var repCls = isSoft ? 'btn btn-xs' : 'btn btn-xs btn-primary';
          btns.push('<button type="button" class="' + repCls + '" data-ar-repair="' + escHTML(act.endpoint) + '" data-ar-action-id="' + actId + '" data-ar-alert-id="' + id + '">' + escHTML(act.label || '一键修复') + '</button>');
        } else if (act.kind === 'jump' && act.jump_url) {
          btns.push('<button type="button" class="btn btn-xs" data-ar-jump="' + escHTML(act.jump_url) + '">' + escHTML(act.label || '前往路由器查看') + ' ↗</button>');
        }
      }
      btns.push('<button type="button" class="btn btn-xs" data-ar-snooze="' + id + '">暂缓 30 分钟</button>');

      return '<div class="anti-risk-item">'
        + '<div class="anti-risk-item-head">'
        + '<div class="anti-risk-item-title-wrap">'
        + '<span class="pill ' + sevCls + '">' + sevLabel + '</span>'
        + '<span class="anti-risk-item-title" title="' + escHTML(a.title) + '">' + escHTML(a.title) + '</span>'
        + '</div>'
        + '<button type="button" class="btn-icon-del" data-ar-dismiss="' + id + '" title="忽略此提醒">×</button>'
        + '</div>'
        + appsHtml
        + (a.risk_explanation ? '<div class="anti-risk-desc">' + escHTML(a.risk_explanation) + '</div>' : '')
        + (a.guidance ? '<div class="anti-risk-guidance">' + escHTML(a.guidance) + '</div>' : '')
        + '<div class="anti-risk-actions">' + btns.join('') + '</div>'
        + '</div>';
    }).join('');
  }

  function renderRepairBackupSettings(rep) {
    var sumEl = $('repairBackupSummary');
    var btnEl = $('btnSettingsRestoreBackup');
    if (!sumEl || !btnEl) return;
    if (rep && rep.has_backup) {
      var text = rep.backup_summary || '已保存修复前配置备份';
      if (rep.backup_at) text += '（可一键还原）';
      sumEl.textContent = text;
      sumEl.classList.remove('hidden');
      btnEl.classList.remove('hidden');
    } else {
      sumEl.textContent = '';
      sumEl.classList.add('hidden');
      btnEl.classList.add('hidden');
    }
  }

  function setStatusPillState(id, cls, title) {
    var el = $(id);
    if (!el) return;
    var key = el.getAttribute('data-status-key');
    var sel = state.selectedStatusPill && state.selectedStatusPill === key ? ' selected' : '';
    el.className = 'pill status-pill' + (cls ? ' ' + cls : '') + sel;
    if (title) el.title = title;
  }

  function renderLocalStatusPills() {
    var snap = state.statusSnap;
    var rep = state.repairSnap;
    var feed = state.feedSnap;
    var conflicts = (rep && rep.conflicts) ? rep.conflicts : null;
    var issues = 0;
    var critical = 0;

    // 1. 路由连通
    var busSt = snap ? String(snap.bus_state || 'disconnected') : 'disconnected';
    if (busSt === 'connected') {
      if (snap && snap.paired && snap.lan_verified === false && snap.lan_mismatch_reason) {
        setStatusPillState('pillLocalRouter', 'warn', '路由器已连接，但内网指纹告警：' + snap.lan_mismatch_reason);
        issues++;
      } else {
        setStatusPillState('pillLocalRouter', 'ok', '路由器已连通（' + (snap.router_ip || '') + '）');
      }
    } else if (busSt === 'connecting' || (snap && snap.pairing)) {
      setStatusPillState('pillLocalRouter', 'warn', '正在连接路由器...');
      issues++;
    } else {
      setStatusPillState('pillLocalRouter', '', '路由器未连接，点击查看配对状态');
    }

    // 2. 本机 DNS
    if (conflicts) {
      var dnsBad = !!(conflicts.dns_bypass || (conflicts.hosts_file && conflicts.hosts_file.has_ai_override));
      if (dnsBad) {
        setStatusPillState('pillLocalDns', 'warn', '检测到 DNS 未指向路由器或 hosts 存在 AI 域名覆盖，点击处理');
        issues++;
      } else {
        setStatusPillState('pillLocalDns', 'ok', '本机 DNS 与 hosts 正常');
      }
    } else {
      setStatusPillState('pillLocalDns', '', '本机 DNS 检测中');
    }

    // 3. 系统代理（含终端 git/npm/pip 死代理检测）
    var devProxySnap = state.devProxySnap || null;
    var devProxyBad = !!(devProxySnap && devProxySnap.has_conflict);
    if (conflicts || devProxySnap) {
      var sysProxyBad = !!(conflicts && conflicts.system_proxy && conflicts.system_proxy.has_conflict);
      var winHttpBad = !!(conflicts && conflicts.winhttp_proxy && conflicts.winhttp_proxy.enabled);
      var envProxyBad = !!(conflicts && conflicts.env_proxy && conflicts.env_proxy.has_conflict);
      if (sysProxyBad || winHttpBad || envProxyBad || devProxyBad) {
        var proxyTip = devProxyBad
          ? '检测到系统代理或终端开发工具（git/npm/pip）代理残留，点击一键备份并清理'
          : '检测到系统代理或终端环境变量代理残留，点击一键安全清理';
        setStatusPillState('pillLocalProxy', 'warn', proxyTip);
        issues++;
      } else {
        setStatusPillState('pillLocalProxy', 'ok', '系统代理与终端开发工具代理干净');
      }
    } else {
      setStatusPillState('pillLocalProxy', '', '系统代理检测中');
    }

    // 4. VPN 冲突
    if (conflicts) {
      var vpnList = Array.isArray(conflicts.conflicting_adapters) ? conflicts.conflicting_adapters : [];
      if (vpnList.length > 0) {
        setStatusPillState('pillLocalVpn', 'err', '检测到第三方代理软件冲突（' + vpnList.length + ' 项），点击查看处理指引');
        issues++;
        critical++;
      } else {
        setStatusPillState('pillLocalVpn', 'ok', '未检测到第三方代理软件冲突');
      }
    } else {
      setStatusPillState('pillLocalVpn', '', '第三方软件冲突检测中');
    }

    // 5. 固定出口（只读状态 + 前往路由器配置，遵循 ADR-008 / ADR-011）
    var geo = feed && feed.caller_env_geo ? feed.caller_env_geo : null;
    var hasResRisk = !!(state.antiRiskSnap && Array.isArray(state.antiRiskSnap.alerts) && state.antiRiskSnap.alerts.some(function (a) { return a && a.category === 'residential_risk'; }));
    if (hasResRisk) {
      setStatusPillState('pillLocalExit', 'err', '路由器上报固定出口风控异常，点击前往路由器查看');
      issues++;
      critical++;
    } else if (geo && geo.detected) {
      var exitTip = '固定出口（只读）：' + (geo.slot_name || geo.country_name || '已分配') + (geo.exit_ip ? (' · ' + geo.exit_ip) : '');
      setStatusPillState('pillLocalExit', 'ok', exitTip);
    } else if (busSt === 'connected') {
      setStatusPillState('pillLocalExit', '', '路由器已连通，点击查看固定出口只读信息');
    } else {
      setStatusPillState('pillLocalExit', '', '连接路由器后显示本机固定出口只读状态');
    }

    var overall = $('localOverallPill');
    if (overall) {
      if (critical > 0) {
        setPill(overall, '需处理 ' + issues + ' 项', 'err');
      } else if (issues > 0) {
        setPill(overall, '待处理 ' + issues + ' 项', 'warn');
      } else if (conflicts) {
        setPill(overall, '运行正常', 'ok');
      } else {
        setPill(overall, '检测中', '');
      }
    }

    var guideEl = $('localStatusGuide');
    if (guideEl) {
      if (critical > 0) {
        guideEl.textContent = '发现 ' + issues + ' 项环境异常，请点下方异常胶囊或「一键本机体检」自动修复';
        guideEl.className = 'local-guide-tip err';
      } else if (issues > 0) {
        guideEl.textContent = '发现 ' + issues + ' 项待关注提醒，可点对应胶囊查看或点下方「AI 诊断」协助排查';
        guideEl.className = 'local-guide-tip warn';
      } else if (conflicts) {
        guideEl.textContent = '本机网络环境正常，遇到 AI 网页打不开可点下方「一键本机体检」或「AI 诊断」自动排查';
        guideEl.className = 'local-guide-tip';
      } else {
        guideEl.textContent = '正在检测本机网络环境...';
        guideEl.className = 'local-guide-tip';
      }
    }

    renderLocalPillActionBar();
  }

  function renderLocalPillActionBar() {
    var bar = $('localPillActionBar');
    var textEl = $('localPillActionText');
    var btnsEl = $('localPillActionBtns');
    if (!bar || !textEl || !btnsEl) return;
    var key = state.selectedStatusPill;
    if (!key) {
      bar.className = 'pill-action-bar hidden';
      return;
    }
    var snap = state.statusSnap || {};
    var rep = state.repairSnap || {};
    var conflicts = rep.conflicts || {};
    var feed = state.feedSnap || {};
    var adminTarget = state.optimalAdminUrl || state.routerUrl || 'http://192.168.101.1';
    var msg = '';
    var btns = [];

    if (key === 'router') {
      if (snap.bus_state === 'connected') {
        msg = '已连接至 ' + (snap.router_ip || '成蹊 CairnOS') + (snap.lan_verified ? '（内网指纹已校验）' : (snap.lan_mismatch_reason ? (' · ' + snap.lan_mismatch_reason) : ''));
      } else {
        msg = snap.bus_detail || '当前未连接到路由器，请在下方完成配对或连接。';
      }
      if (snap.paired && snap.lan_verified === false && snap.lan_mismatch_reason) {
        btns.push('<button type="button" class="btn btn-xs btn-primary" data-local-recheck="1" data-local-action="recheck_alerts" data-local-alert-id="local:lan_mismatch">重新检测</button>');
      }
      btns.push('<button type="button" class="btn btn-xs" data-local-jump="' + escHTML(adminTarget) + '">前往路由器配置 ↗</button>');
    } else if (key === 'dns') {
      var servers = Array.isArray(conflicts.dns_servers) ? conflicts.dns_servers.join(', ') : '';
      var hasHostsOverride = !!(conflicts.hosts_file && conflicts.hosts_file.has_ai_override);
      if (hasHostsOverride && !conflicts.dns_bypass) {
        msg = '检测到本机 hosts 覆盖 AI 域名，可一键备份并注释冲突条目，或打开 hosts 目录手动核查。';
        btns.push('<button type="button" class="btn btn-xs btn-primary" data-local-repair="/api/anti-risk/clean-hosts" data-local-action="clean_hosts_conflicts" data-local-alert-id="local:dns_hosts">清理冲突 hosts（需授权）</button>');
        btns.push('<button type="button" class="btn btn-xs" data-local-repair="/api/repair/open-hosts-dir" data-local-action="open_hosts_dir" data-local-alert-id="local:dns_hosts">打开 hosts 目录</button>');
        btns.push('<button type="button" class="btn btn-xs" data-local-recheck="1" data-local-action="recheck_alerts" data-local-alert-id="local:dns_hosts">重新检测</button>');
      } else if (conflicts.dns_bypass) {
        msg = '检测到本机 DNS（' + (servers || '非路由') + '）未指向路由器' + (hasHostsOverride ? '，且 hosts 存在 AI 域名覆盖' : '') + '。';
        if (hasHostsOverride) {
          btns.push('<button type="button" class="btn btn-xs btn-primary" data-local-repair="/api/anti-risk/clean-hosts" data-local-action="clean_hosts_conflicts" data-local-alert-id="local:dns_hosts">清理冲突 hosts（需授权）</button>');
        }
        btns.push('<button type="button" class="btn btn-xs' + (hasHostsOverride ? '' : ' btn-primary') + '" data-local-repair="/api/repair/open-net-panel" data-local-action="open_net_panel" data-local-alert-id="local:dns_hosts">打开网络连接面板</button>');
        btns.push('<button type="button" class="btn btn-xs" data-local-repair="/api/flush-dns" data-local-action="flush_dns" data-local-alert-id="local:dns_hosts">刷新本机 DNS 缓存</button>');
        if (hasHostsOverride) {
          btns.push('<button type="button" class="btn btn-xs" data-local-repair="/api/repair/open-hosts-dir" data-local-action="open_hosts_dir" data-local-alert-id="local:dns_hosts">打开 hosts 目录</button>');
        }
        btns.push('<button type="button" class="btn btn-xs" data-local-recheck="1" data-local-action="recheck_alerts" data-local-alert-id="local:dns_hosts">重新检测</button>');
      } else {
        msg = '本机 DNS 与 hosts 正常' + (servers ? ('（' + servers + '）') : '') + '。';
        btns.push('<button type="button" class="btn btn-xs" data-local-repair="/api/flush-dns" data-local-action="flush_dns">刷新本机 DNS 缓存</button>');
        btns.push('<button type="button" class="btn btn-xs" data-local-recheck="1" data-local-action="recheck_alerts">重新检测</button>');
      }
    } else if (key === 'proxy') {
      var sp = conflicts.system_proxy || {};
      var ep = conflicts.env_proxy || {};
      var wh = conflicts.winhttp_proxy || {};
      var dp = state.devProxySnap || {};
      var parts = [];
      if (sp.has_conflict) parts.push('Windows 系统代理已开启（' + (sp.proxy_server || sp.auto_config_url || '已启用') + '）');
      if (wh.enabled) parts.push('WinHTTP 代理已开启（' + (wh.proxy_server || '已启用') + '）');
      if (ep.has_conflict) parts.push('终端环境变量代理残留');
      if (dp.has_conflict) {
        var dpEntries = Array.isArray(dp.entries) ? dp.entries : [];
        var dpSummary = dpEntries.map(function (e) { return (e.tool || '') + ':' + (e.key || 'proxy'); }).slice(0, 4).join('、');
        parts.push('终端开发工具死代理残留（' + (dpSummary || (dpEntries.length + ' 处')) + '）');
      }
      msg = parts.length > 0 ? ('检测到代理冲突：' + parts.join('；') + '。清理前会自动备份，可随时还原。') : '本机系统代理、环境变量与终端开发工具（git/npm/pip）代理均干净。';
      if (sp.has_conflict) {
        btns.push('<button type="button" class="btn btn-xs btn-primary" data-local-repair="/api/repair/proxy" data-local-action="repair_proxy" data-local-alert-id="local:system_proxy">一键清理系统代理（可还原）</button>');
      }
      if (ep.has_conflict) {
        btns.push('<button type="button" class="btn btn-xs btn-primary" data-local-repair="/api/repair/env-proxy" data-local-action="repair_env_proxy" data-local-alert-id="local:env_proxy">一键清理环境变量代理</button>');
      }
      if (dp.has_conflict) {
        btns.push('<button type="button" class="btn btn-xs btn-primary" data-local-repair="/api/dev-proxy/clean" data-local-action="clean_dev_proxy">一键清理并备份</button>');
      }
      if (dp.has_backup) {
        btns.push('<button type="button" class="btn btn-xs" data-local-repair="/api/dev-proxy/restore" data-local-action="restore_dev_proxy">还原终端代理备份</button>');
      }
      if (rep.has_backup) {
        btns.push('<button type="button" class="btn btn-xs" data-local-repair="/api/repair/restore" data-local-action="restore_backup">还原代理备份</button>');
      }
    } else if (key === 'vpn') {
      var ads = Array.isArray(conflicts.conflicting_adapters) ? conflicts.conflicting_adapters : [];
      var privAds = Array.isArray(conflicts.private_vpn_adapters) ? conflicts.private_vpn_adapters : [];
      var untrustedAds = ads.filter(function (ad) { return ad && !ad.trusted; });
      if (ads.length > 0) {
        var names = ads.map(function (ad) { return ad.name || ad.description || 'VPN'; }).join('、');
        if (untrustedAds.length === 0) {
          msg = '已信任的虚拟网卡（' + names + '）当前正在接管公网默认路由，可能绕过路由器固定出口 IP，请关闭其公网出口接管。';
        } else {
          msg = '检测到第三方代理软件冲突（' + names + '），请先在电脑右下角退出对应代理软件后再试（不会强杀第三方软件）。';
        }
      } else if (privAds.length > 0) {
        var pNames = privAds.map(function (ad) { return ad.name || ad.description || '私网虚拟网卡'; }).join('、');
        msg = '未检测到路由劫持冲突；已识别私网虚拟网卡（' + pNames + '，未劫持公网出口）。';
      } else {
        msg = '未检测到与路由器冲突的第三方代理软件。';
      }
      btns.push('<button type="button" class="btn btn-xs btn-primary" data-local-repair="/api/repair/open-net-panel" data-local-action="open_net_panel" data-local-alert-id="local:vpn_tun">打开网络连接面板</button>');
      if (untrustedAds.length > 0) {
        var uNames = untrustedAds.map(function (ad) { return ad.name || ad.description || ''; }).filter(Boolean);
        if (uNames.length > 0) {
          btns.push('<button type="button" class="btn btn-xs" data-local-trust-adapters="' + escHTML(JSON.stringify(uNames)) + '" data-local-alert-id="local:vpn_tun">信任此网卡</button>');
        }
      }
      btns.push('<button type="button" class="btn btn-xs" data-local-recheck="1" data-local-action="recheck_alerts" data-local-alert-id="local:vpn_tun">重新检测</button>');
    } else if (key === 'exit') {
      var geo = feed.caller_env_geo || {};
      if (geo.detected) {
        msg = '当前固定出口（只读）：' + (geo.slot_name || geo.country_name || '已分配')
          + (geo.exit_ip ? (' · IP ' + geo.exit_ip) : '')
          + (geo.iana_tz ? (' · 时区 ' + geo.iana_tz) : '')
          + '。所有分流与槽位配置均以路由器后台为唯一真源。';
      } else {
        msg = '暂未获取到本机固定出口信息，可前往路由器后台查看当前分流与槽位状态。';
      }
      btns.push('<button type="button" class="btn btn-xs" data-local-jump="' + escHTML(adminTarget) + '">前往路由器配置 ↗</button>');
    }

    bar.className = 'pill-action-bar';
    textEl.textContent = msg;
    btnsEl.innerHTML = btns.join('');
  }

  function renderAwayAIPrompt(prompt) {
    state.awayAIPrompt = prompt || null;
    var card = $('awayAIPromptCard');
    var titleEl = $('awayAIPromptTitle');
    var descEl = $('awayAIPromptDesc');
    if (!card) return;
    if (!prompt || !prompt.active) {
      card.className = 'away-ai-card hidden';
      return;
    }
    var appName = String(prompt.app_name || '海外 AI 工具');
    if (titleEl) {
      titleEl.textContent = '检测到你已离开路由器网络，正在使用 ' + appName;
    }
    if (descEl) {
      descEl.textContent = prompt.message || '为避免出口 IP 变化触发账号风控，是否开启「随身 AI 护航」经我的路由器安全访问？';
    }
    card.className = 'away-ai-card';
  }

  function renderAntiBanGuard(guard) {
    state.antiBanGuard = guard || null;
    var card = $('antiBanGuardCard');
    if (!card) return;
    if (!guard || !guard.active || guard.snoozed || guard.risk_level === 'ok') {
      card.className = 'antiban-guard-card hidden';
      setHint($('antiBanGuardHint'), '', '');
      return;
    }
    var isCritical = guard.risk_level === 'critical';
    card.className = 'antiban-guard-card' + (isCritical ? '' : ' sev-warn');
    var dot = $('antiBanGuardDot');
    if (dot) dot.className = 'brand-dot ' + (isCritical ? 'err' : 'warn');
    var pill = $('antiBanGuardPill');
    if (pill) setPill(pill, isCritical ? '高风险' : '需注意', isCritical ? 'err' : 'warn');
    var appsEl = $('antiBanGuardApps');
    if (appsEl) {
      var apps = Array.isArray(guard.active_apps) ? guard.active_apps : [];
      if (apps.length > 0) {
        appsEl.innerHTML = '<span>正在运行：</span>' + apps.map(function (a) {
          var name = escHTML((a && (a.display_name || a.process_name)) || '');
          var proc = escHTML((a && a.process_name) || '');
          return '<span class="pill" title="' + proc + '">' + name + '</span>';
        }).join('');
        appsEl.classList.remove('hidden');
      } else {
        appsEl.innerHTML = '';
        appsEl.classList.add('hidden');
      }
    }
    var reasonsEl = $('antiBanGuardReasons');
    if (reasonsEl) {
      var reasons = Array.isArray(guard.reasons) ? guard.reasons : [];
      reasonsEl.innerHTML = reasons.slice(0, 3).map(function (r) {
        return '<span class="antiban-guard-reason-line">• ' + escHTML(r) + '</span>';
      }).join('');
    }
    var guidanceEl = $('antiBanGuardGuidance');
    if (guidanceEl) {
      guidanceEl.textContent = guard.guidance || '为保护账号稳定，请勿更换固定落地出口；请先排查本机冲突代理/虚拟网卡。';
    }
  }

  function updateRoamingCardVisibility() {
    var card = $('popoverRoamingCard');
    if (!card) return;
    card.className = 'section-card';
  }

  function updateRoamingSyncBtnVisibility() {
    var btn = $('btnSyncRoamingFromRouter');
    if (!btn) return;
    var connected = !!(state.paired && state.statusSnap && state.statusSnap.bus_state === 'connected');
    var configured = !!(state.roamingSnap && state.roamingSnap.easytier_configured);
    var dataPlaneDown = !!(state.roamingSnap && state.roamingSnap.router_data_plane_down);
    var needSync = connected && (!configured || dataPlaneDown);
    btn.classList.toggle('hidden', !needSync);
    if (needSync) {
      btn.title = '从已连接的路由器同步随身护航配置，备好离网自动护航';
    }
  }

  function renderRoaming(st) {
    if (!st) return;
    state.roamingSnap = st;
    if (st.local_entry_url || st.unified_entry_url) {
      state.optimalAdminUrl = st.local_entry_url || st.unified_entry_url;
    } else {
      state.optimalAdminUrl = '';
    }
    var roamingAutoActive = !!st.auto_tunnel_enabled;
    var chkSetRoam = $('chkSettingsRoamingAuto');
    if (chkSetRoam) chkSetRoam.checked = roamingAutoActive;
    var autoPill = $('roamingAutoStatusPill');
    if (autoPill) {
      setPill(autoPill, roamingAutoActive ? '已开启' : '未开启', roamingAutoActive ? 'ok' : '');
    }
    state.roamingAuto = roamingAutoActive;
    state.roamingConnected = !!(st.tunnel_connected || st.tun_active || st.mode === 'external_tunnel');

    var pill = $('roamingStatePill');
    var sub = $('roamingServiceSub');
    var isFullTun = !!(st.tun_active || st.mode === 'easytier_tun');
    var isDegradedNoTun = !isFullTun && !!(st.tun_degraded || st.mode === 'tunnel' || (st.tunnel_connected && !st.tun_active) || (st.tunnel_running && !st.tun_active && st.mode !== 'connecting'));
    var isExternalTunnel = st.mode === 'external_tunnel';
    var isConnecting = st.mode === 'connecting';
    var isHomeLan = st.roaming_state === 'at_home_lan';
    if (isHomeLan) {
      state.onCairnLan = true;
    } else if (st.roaming_state === 'roaming_exposed' || st.roaming_state === 'roaming_tunnel_home') {
      state.onCairnLan = false;
    }
    var prevDegraded = state.tunDegraded;
    state.tunDegraded = isDegradedNoTun;

    var showDataPlaneDownHint = false;
    if (isFullTun && (st.tunnel_connected || st.tun_active)) {
      setPill(pill, '漫游隧道已通', 'ok');
      var vipPrefix = st.tun_virtual_ip ? ('安全加密通道 ' + st.tun_virtual_ip + ' · ') : '';
      sub.textContent = vipPrefix + '出差 AI 专注护航运行中 · 支持原 IP / 远程桌面';
    } else if (isDegradedNoTun) {
      setPill(pill, '仅后台隧道已通', 'warn');
      sub.textContent = st.diagnostic_hint
        ? st.diagnostic_hint
        : (st.tun_fallback_error
          ? ('安全通道回退轻量模式：' + st.tun_fallback_error)
          : '原 IP 透传 / 远程桌面暂不可用，可点修复恢复');
    } else if (isExternalTunnel) {
      setPill(pill, '外部隧道已通', 'ok');
      sub.textContent = st.last_error || '已通过外部组网隧道连回路由器，固定出口守护中';
    } else if (isConnecting) {
      var isTimeoutDiag = !!(st.diagnostic_hint && st.diagnostic_hint.indexOf('超时') >= 0);
      setPill(pill, isTimeoutDiag ? '连接超时重试中' : '连接中', 'warn');
      sub.textContent = st.diagnostic_hint || st.service_status_text || '正在建立异地安全隧道...';
    } else if (isHomeLan) {
      if (st.router_data_plane_down) {
        setPill(pill, '路由器内核未运行', 'warn');
        sub.textContent = '待路由器内核恢复后自动启用';
        showDataPlaneDownHint = true;
      } else {
        setPill(pill, '局域网直连', 'ok');
        sub.textContent = st.easytier_configured
          ? '局域网直连 · 外出自动接管'
          : '局域网直连 · 可点「一键同步配置」备好离网护航';
      }
    } else if (st.router_data_plane_down) {
      setPill(pill, '路由器内核未运行', 'warn');
      sub.textContent = '待路由器内核恢复后自动启用';
      showDataPlaneDownHint = true;
    } else if (st.mode === 'not_configured') {
      setPill(pill, '未配置护航', 'warn');
      sub.textContent = st.diagnostic_hint || st.last_error || '尚未同步路由器漫游配置，请先在局域网内连接一次自动同步';
    } else if (st.mode === 'missing_binary') {
      setPill(pill, '缺少漫游引擎', 'warn');
      sub.textContent = st.last_error || (st.packet_dll_missing
        ? '缺少 Packet.dll，请解压完整绿色包运行'
        : '缺少 easytier-core.exe，请解压完整绿色包或在局域网下载引擎');
    } else if (st.mode === 'unavailable') {
      setPill(pill, '暂不可用', 'warn');
      sub.textContent = st.last_error || '当前网络切换中或路由器暂不可达，稍后将自动重试';
    } else if (st.mode === 'disabled') {
      setPill(pill, '已关闭', '');
      sub.textContent = st.last_error || '无感自动漫游已关闭，离网后不会自动回连';
    } else if (st.service_installed) {
      setPill(pill, st.tun_mode_enabled ? '待命' : '已关闭', '');
      sub.textContent = st.service_status_text || st.status_text || '出差护航服务已安装待命';
    } else if (st.easytier_configured) {
      setPill(pill, '已同步待命', 'ok');
      sub.textContent = st.easytier_network_name
        ? ('已同步组网「' + st.easytier_network_name + '」，离网后自动建立加密通道')
        : '已同步路由器组网配置，离网后自动建立加密通道';
    } else {
      setPill(pill, '未配置接入码', '');
      sub.textContent = st.last_error || '开启后离家自动建立加密通道连回家中路由器';
    }
    if (sub) sub.title = sub.textContent;
    var upgradeBar = $('roamingUpgradeBar');
    var upgradeTip = $('roamingUpgradeTip');
    var upgradeBtn = $('btnUpgradeFullTunnel');
    var needFullTunnelUpgrade = !isFullTun && !isHomeLan && (
      isDegradedNoTun ||
      (st.tunnel_running && (!st.wintun_dll_found || !st.service_installed || !st.service_running)) ||
      (st.tun_fallback_error && st.tun_fallback_error.indexOf('wintun.dll') >= 0)
    );
    if (upgradeBar) {
      upgradeBar.classList.toggle('hidden', !needFullTunnelUpgrade);
    }
    if (upgradeTip && needFullTunnelUpgrade) {
      if (!st.wintun_dll_found) {
        upgradeTip.textContent = '缺少 wintun.dll，开启后支持远程桌面与内网 IP 直连';
      } else if (!st.service_installed || !st.service_running) {
        upgradeTip.textContent = '开启后台护航服务，支持远程桌面与内网 IP 直连';
      } else {
        upgradeTip.textContent = '当前为轻量模式，开启后支持远程桌面与内网 IP 直连';
      }
      upgradeTip.title = upgradeTip.textContent;
    }
    if (upgradeBtn && !state.roamingSvcBusy) {
      upgradeBtn.disabled = false;
      upgradeBtn.textContent = '一键开启完整通道';
    }
    var syncHintEl = $('roamingSyncHint');
    if (syncHintEl) {
      if (showDataPlaneDownHint) {
        var dpMsg = st.diagnostic_hint || '路由器异地组网配置已开启，但底层隧道内核未运行（可能缺少内核组件），请前往路由器插件页排查';
        setHint(syncHintEl, dpMsg, 'err');
        syncHintEl.setAttribute('data-source', 'router_data_plane_down');
      } else if (syncHintEl.getAttribute('data-source') === 'router_data_plane_down') {
        setHint(syncHintEl, '', '');
        syncHintEl.removeAttribute('data-source');
      }
    }
    updateRoamingSyncBtnVisibility();

    var svcRow = $('roamingServiceActionRow');
    var svcBadge = $('roamingSvcStatusBadge');
    var btnInstallSvc = $('btnInstallRoamingSvc');
    var btnUninstallSvc = $('btnUninstallRoamingSvc');
    var svcHealthy = !!(st.service_installed && st.service_running && !st.service_needs_repair);
    state.roamingSvcInstalled = !!st.service_installed;
    state.roamingSvcRunning = svcHealthy;
    if (svcBadge) {
      if (svcHealthy) {
        setPill(svcBadge, '运行中', 'ok');
        if (svcRow) svcRow.title = '出差防抢跑护航服务（CairnRoamingSvc）已在后台静默守护，离家连热点或休眠唤醒将自动保护 AI 账号';
      } else if (st.service_installed) {
        setPill(svcBadge, '待恢复', 'warn');
        var repairTip = st.service_path_mismatch
          ? '程序位置有变动，点击「重新启动」即可更新服务路径'
          : (st.service_scm_state === 'stopped'
            ? '护航服务已停止，点击「重新启动」即可恢复'
            : '护航服务已安装但尚未就绪，可点击「重新启动」或「卸载服务」');
        if (svcRow) svcRow.title = repairTip;
        if (btnInstallSvc) btnInstallSvc.title = repairTip;
      } else {
        setPill(svcBadge, '未开启', '');
        if (svcRow) svcRow.title = '在路由器同一局域网内无需开启，仅外出离网使用时需要';
        if (btnInstallSvc) btnInstallSvc.title = '点击后在系统管理员授权弹窗中点「是」即可开启';
      }
    }
    if (btnInstallSvc) {
      btnInstallSvc.className = svcHealthy ? 'btn btn-xs hidden' : 'btn btn-xs';
      if (!state.roamingSvcBusy) {
        btnInstallSvc.disabled = false;
        btnInstallSvc.textContent = st.service_installed ? '重新启动' : '按需开启';
      }
    }
    if (btnUninstallSvc) {
      btnUninstallSvc.className = st.service_installed ? 'btn btn-xs btn-subtle-danger' : 'btn btn-xs btn-subtle-danger hidden';
      if (!state.roamingSvcBusy) {
        btnUninstallSvc.disabled = false;
        btnUninstallSvc.textContent = '卸载服务';
      }
    }

    updateRoamingCardVisibility();
    updateLanToolsVisibility();
    if (state.rlSnap) {
      renderRemoteLan(state.rlSnap);
    }

    if (prevDegraded !== state.tunDegraded && (state.lanDevices.length > 0 || state.otherDevices.length > 0)) {
      renderLanDevices(state.lanDevices, state.otherDevices, '', state.lanDevicesHintText);
    }
  }

  function hasCap(d, cap) {
    return Array.isArray(d && d.capabilities) && d.capabilities.indexOf(cap) >= 0;
  }

  function renderOtherDevices(others) {
    var toggleBtn = $('otherDevicesToggle');
    var toggleText = $('otherDevicesToggleText');
    var listEl = $('otherDevicesList');
    if (!toggleBtn || !listEl) return;
    var arr = Array.isArray(others) ? others : [];
    if (arr.length === 0) {
      toggleBtn.className = 'collapse-toggle hidden';
      listEl.className = 'compact-list hidden';
      listEl.innerHTML = '';
      return;
    }
    toggleBtn.className = 'collapse-toggle';
    if (toggleText) {
      toggleText.textContent = '其他局域网终端 (' + arr.length + ') ' + (state.otherDevicesExpanded ? '▴' : '▾');
    }
    listEl.className = state.otherDevicesExpanded ? 'compact-list' : 'compact-list hidden';
    listEl.innerHTML = arr.map(function (d) {
      var ip = escHTML(d.ip);
      var name = escHTML(d.name || d.ip);
      return '<div class="compact-row">'
        + '<span class="row-dot on"></span>'
        + '<span class="row-name" title="' + name + '">' + name + '</span>'
        + (ip ? '<span class="row-ip" data-copy-ip="' + ip + '" title="点击复制 IP">' + ip + '</span>' : '')
        + '</div>';
    }).join('');
  }

  function renderLanDevices(devices, otherDevices, errMsg, hintMsg) {
    var listEl = $('lanDevicesList');
    var cntPill = $('lanDevicesCountPill');
    var expBtn = $('lanDevicesExpandToggle');
    var expTxt = $('lanDevicesExpandText');
    if (!listEl) return;
    if (errMsg) {
      setPill(cntPill, '未获取', '');
      listEl.innerHTML = '<div class="router-sub">' + escHTML(errMsg) + '</div>';
      if (expBtn) expBtn.classList.add('hidden');
      renderOtherDevices([]);
      return;
    }
    var arr = Array.isArray(devices) ? devices : [];
    var others = Array.isArray(otherDevices) ? otherDevices : [];
    state.lanDeviceCount = arr.length;
    updateDevicesTabBadge();
    setPill(cntPill, arr.length + ' 台', arr.length > 0 ? 'ok' : '');
    if (arr.length === 0) {
      listEl.innerHTML = '<div class="router-sub">' + escHTML(hintMsg || '暂未发现可交互的在线设备') + '</div>';
      if (expBtn) expBtn.classList.add('hidden');
    } else {
      var rdpDisabledAttr = state.tunDegraded
        ? ' disabled title="当前仅后台隧道已通，请先点击上方「一键启动/修复服务」恢复原 IP 透传"'
        : ' title="使用系统远程桌面 (mstsc) 连接该设备"';
      var maxDefault = 5;
      var visibleArr = (arr.length > maxDefault && !state.lanDevicesExpanded) ? arr.slice(0, maxDefault) : arr;
      listEl.innerHTML = visibleArr.map(function (d) {
        var ip = escHTML(d.ip);
        var name = escHTML(d.name || d.ip);
        var actionHtml = '';
        if (d.is_self) {
          actionHtml = '<span class="pill">本机</span>';
        } else if (hasCap(d, 'mobile_exit')) {
          actionHtml = '<span class="pill ok">可共享网络</span>';
        } else if (hasCap(d, 'rdp') && ip) {
          actionHtml = '<button type="button" class="btn btn-xs" data-rdp-ip="' + ip + '"' + rdpDisabledAttr + '>远程桌面</button>';
        } else if (d.is_cairn_node) {
          actionHtml = '<span class="pill">协同节点</span>';
        }
        return '<div class="compact-row' + (d.is_self ? ' active' : '') + '">'
          + '<span class="row-dot' + (d.online ? ' on' : '') + '"></span>'
          + '<span class="row-name" title="' + name + '">' + name + '</span>'
          + (ip ? '<span class="row-ip" data-copy-ip="' + ip + '" title="点击复制 IP">' + ip + '</span>' : '')
          + actionHtml
          + '</div>';
      }).join('');
      if (expBtn && expTxt) {
        if (arr.length > maxDefault) {
          expBtn.classList.remove('hidden');
          expBtn.setAttribute('aria-expanded', state.lanDevicesExpanded ? 'true' : 'false');
          var restCount = arr.length - maxDefault;
          expTxt.textContent = state.lanDevicesExpanded ? '收起 ▴' : ('展开其余 ' + restCount + ' 台设备 ▾');
        } else {
          expBtn.classList.add('hidden');
        }
      }
    }
    renderOtherDevices(others);
    if (hintMsg && arr.length > 0) {
      setHint($('lanDevicesHint'), hintMsg, '');
    }
  }

  async function refreshLanDevices(force) {
    if (!state.paired) {
      renderLanDevices([], [], '配对路由器后将展示在线设备', '');
      return;
    }
    var now = Date.now();
    if (!force && now - state.lastLanFetchMs < 15000 && (state.lanDevices.length > 0 || state.otherDevices.length > 0)) {
      return;
    }
    state.lastLanFetchMs = now;
    try {
      var res = await apiJSON('/api/lan/devices');
      if (res.ok && res.data && Array.isArray(res.data.devices)) {
        state.lanDevices = res.data.devices;
        state.otherDevices = Array.isArray(res.data.other_devices) ? res.data.other_devices : [];
        state.lanDevicesHintText = res.data.hint || '';
        renderLanDevices(state.lanDevices, state.otherDevices, '', state.lanDevicesHintText);
      } else {
        renderLanDevices([], [], (res.data && res.data.error) || '暂无法获取在线设备', '');
      }
    } catch (_) {
      renderLanDevices([], [], '获取在线设备失败', '');
    }
  }

  var CLI_ONBOARDING_FALLBACK = {
    'claude-cli': { name: 'Claude Code', install: 'irm https://claude.ai/install.ps1 | iex', login: 'claude' },
    'codex-cli': { name: 'OpenAI Codex', install: 'npm i -g @openai/codex', login: 'codex' },
    'gemini-cli': { name: 'Gemini CLI', install: 'npm i -g @google/gemini-cli', login: 'gemini' },
    'codebuddy-cli': { name: 'CodeBuddy', install: 'irm https://www.codebuddy.cn/cli/install.ps1 | iex', login: 'codebuddy' }
  };

  function renderComputeEngines(statusData) {
    var listEl = $('computeEnginesList');
    var pillEl = $('computeEnginesReadyPill');
    if (!listEl) return;
    var engines = (statusData && Array.isArray(statusData.engines)) ? statusData.engines : [];
    var cliEngines = engines.filter(function (e) {
      return e && e.kind === 'cli' && (e.installed || e.ready || e.cooling_down);
    });
    if (cliEngines.length === 0) {
      state.readyEngineCount = 0;
      updateDevicesTabBadge();
      setPill(pillEl, '未检测到', '');
      listEl.innerHTML = '<div class="router-sub">暂未检测到已安装的本机 AI 引擎</div>';
      return;
    }
    var readyCnt = 0;
    var coolingCnt = 0;
    var unauthCnt = 0;
    var errCnt = 0;
    listEl.innerHTML = cliEngines.map(function (e) {
      var id = String(e.id || '');
      var fb = CLI_ONBOARDING_FALLBACK[id] || { name: e.label || id, install: '', login: '' };
      var displayName = fb.name || e.label || id;
      var loginCmd = e.login_cmd || fb.login || '';
      var detail = escHTML(e.detail || '');
      if (e.cooling_down) {
        coolingCnt++;
        return '<div class="compact-row" title="' + detail + '">'
          + '<span class="row-dot warn"></span>'
          + '<span class="row-name">' + escHTML(displayName) + '</span>'
          + '<span class="pill warn">冷却 ' + (e.cooldown_sec || 60) + 's</span>'
          + '</div>';
      }
      if (e.ready) {
        readyCnt++;
        var modelBadge = (Array.isArray(e.models) && e.models.length > 0) ? (' · ' + e.models.length + ' 模型') : '';
        return '<div class="compact-row active" title="' + detail + '">'
          + '<span class="row-dot on"></span>'
          + '<span class="row-name">' + escHTML(displayName) + '</span>'
          + '<span class="pill ok">已就绪' + escHTML(modelBadge) + '</span>'
          + '</div>';
      }
      if (e.installed && !e.auth_ready) {
        unauthCnt++;
        return '<div class="compact-row" title="' + detail + '">'
          + '<span class="row-dot warn"></span>'
          + '<span class="row-name">' + escHTML(displayName) + '</span>'
          + '<span class="row-status warn">未登录</span>'
          + '<button type="button" class="btn btn-xs btn-warn" data-cli-login="' + escHTML(id) + '" data-cli-name="' + escHTML(displayName) + '" title="打开终端运行 ' + escHTML(loginCmd) + ' 完成登录">打开登录终端</button>'
          + '</div>';
      }
      errCnt++;
      return '<div class="compact-row" title="' + detail + '">'
        + '<span class="row-dot warn"></span>'
        + '<span class="row-name">' + escHTML(displayName) + '</span>'
        + '<span class="pill warn">异常</span>'
        + '</div>';
    }).join('');
    state.readyEngineCount = readyCnt;
    updateDevicesTabBadge();
    var pillParts = [];
    if (readyCnt > 0) pillParts.push(readyCnt + ' 就绪');
    if (coolingCnt > 0) pillParts.push(coolingCnt + ' 冷却');
    if (unauthCnt > 0) pillParts.push(unauthCnt + ' 待登录');
    if (errCnt > 0) pillParts.push(errCnt + ' 异常');
    if (readyCnt > 0 && coolingCnt === 0 && unauthCnt === 0 && errCnt === 0) {
      setPill(pillEl, readyCnt + ' 个就绪', 'ok');
    } else if (pillParts.length > 0) {
      var pillTone = (coolingCnt > 0 || errCnt > 0 || readyCnt === 0) ? 'warn' : 'ok';
      setPill(pillEl, pillParts.join(' · '), pillTone);
    } else {
      setPill(pillEl, '未检测到', '');
    }
  }

  async function refreshComputeEngines(forceRescan) {
    var now = Date.now();
    if (!forceRescan && state.lastComputeFetchMs && (now - state.lastComputeFetchMs) < 15000) {
      return;
    }
    state.lastComputeFetchMs = now;
    try {
      var res = await apiJSON('/api/compute/status' + (forceRescan ? '?rescan=1' : ''));
      if (res.data) {
        renderComputeEngines(res.data);
      }
    } catch (_) {}
  }

  function renderRemoteLan(snap) {
    if (!snap) return;
    state.rlSnap = snap;
    var active = snap.active_router || null;
    var liveReachable = isRouterReachable();
    var showTrafficBar = !!(liveReachable && active && active.status === 'connected');

    var rlCard = $('popoverRemoteLanCard');
    if (rlCard) {
      rlCard.className = showTrafficBar ? 'rl-bound-wrap' : 'rl-bound-wrap hidden';
    }

    var lanBtn = $('btnRlModeLan');
    var exitBtn = $('btnRlModeExit');
    var curMode = snap.traffic_mode === 'exit' ? 'exit' : 'lan';
    var exitAllowed = showTrafficBar ? !!active.allow_exit_node : false;
    if (lanBtn) {
      lanBtn.className = 'seg-btn' + (curMode === 'lan' ? ' active' : '');
    }
    if (exitBtn) {
      exitBtn.className = 'seg-btn' + (curMode === 'exit' && exitAllowed ? ' active' : '');
      exitBtn.disabled = !showTrafficBar || !exitAllowed;
      exitBtn.title = !showTrafficBar
        ? '连上路由器后可切换流量模式'
        : (exitAllowed ? '本机流量借用该路由器出口上网' : '路由器未开启出口权限，仅支持仅连内网');
    }

    var qWrap = $('rlQuickServicesSection');
    var qTitle = $('rlQuickServicesTitle');
    var qList = $('rlQuickServicesList');
    var allowPill = $('rlAllowedServicesPill');
    var allowAdminLink = $('btnRlAllowedAdminLink');
    var svcs = Array.isArray(snap.quick_services) ? snap.quick_services : [];
    var allowedList = Array.isArray(snap.allowed_services)
      ? snap.allowed_services.filter(Boolean)
      : (active && Array.isArray(active.allowed_services) ? active.allowed_services.filter(Boolean) : []);
    if (qWrap && qList) {
      if (showTrafficBar && (svcs.length > 0 || allowedList.length > 0)) {
        qWrap.className = 'rl-quick-wrap';
        if (qTitle) qTitle.textContent = '快捷直达（' + (active.router_name || '当前路由') + '）';
        if (allowPill) {
          if (allowedList.length > 0) {
            allowPill.textContent = '限 ' + allowedList.length + ' 项服务';
            allowPill.title = '团队白名单允许服务：' + allowedList.join('、');
            allowPill.classList.remove('hidden');
          } else {
            allowPill.classList.add('hidden');
          }
        }
        if (allowAdminLink) {
          allowAdminLink.classList.toggle('hidden', !(allowedList.length > 0 && state.canWrite));
        }
        if (svcs.length > 0) {
          qList.innerHTML = svcs.map(function (s) {
            var sid = escHTML(s.id);
            var proto = escHTML((s.protocol || 'http').toUpperCase());
            var label = escHTML(s.name || s.target);
            var tip = escHTML((s.protocol || 'http') + ' · ' + (s.target || ''));
            return '<button type="button" class="rl-quick-btn" data-rl-svc="' + sid + '" title="' + tip + '">'
              + '<span class="rl-quick-proto">' + proto + '</span>'
              + '<span>' + label + '</span>'
              + '</button>';
          }).join('');
        } else {
          qList.innerHTML = '<div class="router-sub">当前白名单下暂无可直达服务</div>';
        }
      } else {
        qWrap.className = 'rl-quick-wrap hidden';
        if (allowPill) allowPill.classList.add('hidden');
        if (allowAdminLink) allowAdminLink.classList.add('hidden');
        qList.innerHTML = '';
      }
    }

    var chkAutoConn = $('chkRemoteLanAutoConnect');
    if (chkAutoConn) chkAutoConn.checked = !!snap.auto_connect_last;

    updateHeaderConnTooltip();
    updateRoamingCardVisibility();
  }

  async function refreshSecurityAndRepair() {
    try {
      var rep = await apiJSON('/api/repair/status');
      if (rep.data) {
        state.repairSnap = rep.data;
        renderRepairBackupSettings(rep.data);
      }
    } catch (_) {}
    try {
      var dpRes = await apiJSON('/api/dev-proxy/status');
      if (dpRes.data) {
        state.devProxySnap = dpRes.data;
      }
    } catch (_) {}
    try {
      var ar = await apiJSON('/api/anti-risk/alerts');
      if (ar.data) {
        renderAntiRiskAlerts(ar.data);
      }
    } catch (_) {}
    renderLocalStatusPills();
  }

  async function refreshAll(skipUpdatePoll) {
    try {
      var res = await apiJSON('/api/status');
      renderStatus(res.data);
    } catch (_) {}
    try {
      var feed = await apiJSON('/api/desktop/feed');
      if (feed.data) state.feedSnap = feed.data;
    } catch (_) {}
    await refreshSecurityAndRepair();
    try {
      var rl = await apiJSON('/api/remote-lan/status');
      renderRemoteLan(rl.data);
    } catch (_) {}
    try {
      var r = await apiJSON('/api/roaming-service/status');
      renderRoaming(r.data);
    } catch (_) {}
    try {
      var rg = await apiJSON('/api/roaming/guard/status');
      renderRoamingGuard(rg.data);
    } catch (_) {}
    refreshLanDevices(false);
    refreshComputeEngines(false);
    refreshAutopilotStatus();
    refreshAIShareHub(false);
    refreshDesktopGuardStatus(false);
    refreshStage3Status(false);
    refreshIsolationPorts(false);
    refreshSynergyPlugins(false);
    if (!skipUpdatePoll) {
      pollSelfUpdateStatus(false);
    }
  }

  function isPrivateLanIPv4(ip) {
    var m = /^(\d{1,3})\.(\d{1,3})\.(\d{1,3})\.(\d{1,3})$/.exec(String(ip || '').trim());
    if (!m) return false;
    var a = parseInt(m[1], 10), b = parseInt(m[2], 10), c = parseInt(m[3], 10), d = parseInt(m[4], 10);
    if (a > 255 || b > 255 || c > 255 || d > 255) return false;
    return a === 10 || (a === 172 && b >= 16 && b <= 31) || (a === 192 && b === 168);
  }

  function normalizeSmartPairCode(raw) {
    var s = String(raw || '').trim();
    if (!s || !/^[A-Za-z0-9-]+$/.test(s)) return '';
    var clean = s.replace(/-/g, '').toUpperCase();
    if (clean.length === 6) return clean;
    if (clean.length === 8) return s.indexOf('-') >= 0 ? (clean.slice(0, 4) + '-' + clean.slice(4)) : clean;
    return '';
  }

  function isValidPortStr(p) {
    if (!/^\d{1,5}$/.test(String(p || ''))) return false;
    var n = parseInt(p, 10);
    return n >= 1 && n <= 65535;
  }

  function parseSmartPairInput(raw) {
    var s = String(raw || '').trim();
    if (!s) return null;
    var low = s.toLowerCase();
    if (low.indexOf('http://') === 0 || low.indexOf('https://') === 0 || low.indexOf('cairn-pair://') === 0) {
      try {
        var normUrl = low.indexOf('cairn-pair://') === 0 ? ('http://' + s.slice(13)) : s;
        var u = new URL(normUrl);
        if (!isPrivateLanIPv4(u.hostname)) return null;
        if (u.port && !isValidPortStr(u.port)) return null;
        var qCode = (u.searchParams.get('code') || u.searchParams.get('pair_code') || '').trim();
        if (!qCode) {
          var segs = u.pathname.replace(/^\/+|\/+$/g, '').split('/').filter(Boolean);
          if (segs.length > 0) qCode = segs[segs.length - 1];
        }
        var c1 = normalizeSmartPairCode(qCode);
        if (c1) return { ip: u.hostname, code: c1 };
      } catch (_) {}
      return null;
    }
    var parts = s.split(/\s+/);
    if (parts.length >= 2) {
      var hostTok = parts[0];
      var hostPart = hostTok;
      if (hostTok.indexOf(':') >= 0) {
        var hp = hostTok.split(':');
        if (hp.length !== 2 || !isValidPortStr(hp[1])) return null;
        hostPart = hp[0];
      }
      if (!isPrivateLanIPv4(hostPart)) return null;
      var c2 = normalizeSmartPairCode(parts[1]);
      if (c2) return { ip: hostPart, code: c2 };
    }
    if (s.indexOf('?code=') > 0 || s.indexOf('?pair_code=') > 0) {
      return parseSmartPairInput('http://' + s);
    }
    return null;
  }

  function bindSmartPairInputs(ipInput, codeInput, hintEl, useHttpPrefix) {
    function trySplit(raw) {
      var parsed = parseSmartPairInput(raw);
      if (!parsed) return false;
      if (ipInput) ipInput.value = useHttpPrefix ? ('http://' + parsed.ip) : parsed.ip;
      if (codeInput) codeInput.value = parsed.code;
      if (hintEl) setHint(hintEl, '已自动识别并填入路由器地址 (' + parsed.ip + ') 与配对码', 'ok');
      return true;
    }
    [ipInput, codeInput].forEach(function (el) {
      if (!el) return;
      el.addEventListener('paste', function (ev) {
        var text = (ev.clipboardData && ev.clipboardData.getData('text')) || '';
        if (trySplit(text)) {
          ev.preventDefault();
        }
      });
      el.addEventListener('input', function () {
        if ((el.value || '').length > 10) {
          trySplit(el.value);
        }
      });
    });
  }

  async function discoverLanRoutersInto(rowEl, targetInput, useHttpPrefix) {
    if (!rowEl) return;
    try {
      var res = await apiJSON('/api/routers/discover');
      var list = (res.ok && res.data && Array.isArray(res.data.routers)) ? res.data.routers : [];
      if (list.length === 0) {
        rowEl.className = 'discover-row hidden';
        rowEl.innerHTML = '';
        return;
      }
      var html = '<span class="discover-label">发现本网路由器：</span>';
      list.forEach(function (r) {
        var label = (r.model ? (r.model + ' · ') : '') + r.ip + ' · ' + (r.latency_ms || 1) + 'ms';
        html += '<button type="button" class="discover-pill" data-discover-ip="' + escHTML(r.ip) + '" title="点击一键填入路由器地址">' + escHTML(label) + '</button>';
      });
      rowEl.innerHTML = html;
      rowEl.className = 'discover-row';
      if (targetInput && !(targetInput.value || '').trim()) {
        targetInput.value = useHttpPrefix ? ('http://' + list[0].ip) : list[0].ip;
      }
      rowEl.onclick = function (ev) {
        var btn = ev.target.closest('[data-discover-ip]');
        if (!btn || !targetInput) return;
        var ip = btn.getAttribute('data-discover-ip') || '';
        if (ip) {
          targetInput.value = useHttpPrefix ? ('http://' + ip) : ip;
        }
      };
    } catch (_) {}
  }

  bindSmartPairInputs($('pairRouterIpInput'), $('pairCodeInput'), $('pairHintText'), false);

  $('rlTrafficRow').addEventListener('click', async function (ev) {
    var mBtn = ev.target.closest('[data-rl-mode]');
    if (!mBtn || mBtn.disabled) return;
    var mode = mBtn.getAttribute('data-rl-mode');
    try {
      var res = await apiJSON('/api/remote-lan/traffic-mode', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ traffic_mode: mode })
      });
      if (res.data && res.data.status) renderRemoteLan(res.data.status);
      if (!res.ok) {
        setHint($('roamingSyncHint'), (res.data && res.data.error) || '切换流量模式失败', 'err');
      }
    } catch (e) {
      setHint($('roamingSyncHint'), '切换失败：' + e.message, 'err');
    }
  });

  $('rlQuickServicesList').addEventListener('click', async function (ev) {
    var sBtn = ev.target.closest('[data-rl-svc]');
    if (!sBtn) return;
    var sid = sBtn.getAttribute('data-rl-svc');
    sBtn.disabled = true;
    try {
      var res = await apiJSON('/api/remote-lan/quick-service/launch', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ service_id: sid })
      });
      if (res.ok) {
        setHint($('roamingSyncHint'), (res.data && res.data.message) || '已打开快捷服务', 'ok');
      } else {
        setHint($('roamingSyncHint'), (res.data && res.data.error) || '打开失败', 'err');
      }
    } catch (e) {
      setHint($('roamingSyncHint'), '打开失败：' + e.message, 'err');
    } finally {
      sBtn.disabled = false;
    }
  });

  $('chkRemoteLanAutoConnect').addEventListener('change', async function () {
    var enabled = !!this.checked;
    try {
      var res = await apiJSON('/api/remote-lan/auto-connect', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ enabled: enabled })
      });
      if (res.data && res.data.status) renderRemoteLan(res.data.status);
    } catch (_) {}
  });

  function togglePairDrawerFromCard() {
    if (state.statusSnap && String(state.statusSnap.bus_state || '') === 'auth_expired') {
      return;
    }
    state.pairExpandedManual = !state.pairExpandedManual;
    var box = $('pairDrawerCard');
    var willShow = !!state.pairExpandedManual;
    if (box) box.className = willShow ? 'pair-box' : 'pair-box hidden';
    if ($('btnTogglePairBox')) $('btnTogglePairBox').textContent = willShow ? '收起' : '切换/接入';
    if (state.statusSnap) {
      renderStatus(state.statusSnap);
    } else {
      var routerCardEl = $('popoverRouterCard');
      if (routerCardEl) routerCardEl.classList.remove('is-calm-compact');
    }
    if (willShow) {
      discoverLanRoutersInto($('pairDiscoverRow'), $('pairRouterIpInput'), false);
    }
  }

  $('btnTogglePairBox').addEventListener('click', togglePairDrawerFromCard);
  if ($('btnCalmTogglePairBox')) {
    $('btnCalmTogglePairBox').addEventListener('click', function () {
      state.pairExpandedManual = false;
      togglePairDrawerFromCard();
    });
  }

  $('savedRoutersList').addEventListener('click', async function (ev) {
    var probeBtn = ev.target.closest('[data-router-probe]');
    if (probeBtn) {
      if (state.routerProbing) return;
      state.routerProbing = true;
      renderSavedRouters((state.statusSnap && state.statusSnap.saved_routers) || []);
      try {
        var pres = await apiJSON('/api/routers/probe');
        if (pres.ok && pres.data && Array.isArray(pres.data.routers)) {
          var nextMap = {};
          pres.data.routers.forEach(function (item) { nextMap[item.id] = item; });
          state.routerProbeMap = nextMap;
          state.routerProbeRecommendedID = pres.data.recommended_id || '';
          if (pres.data.recommended_id) {
            var best = nextMap[pres.data.recommended_id];
            setHint($('pairHintText'), '测速完成，推荐：' + (best ? (best.name + '（' + best.latency_ms + 'ms）') : pres.data.recommended_id), 'ok');
          } else {
            setHint($('pairHintText'), '测速完成，当前无可达的已保存路由器', 'warn');
          }
        } else {
          setHint($('pairHintText'), (pres.data && pres.data.error) || '多路由测速失败', 'err');
        }
      } catch (e) {
        setHint($('pairHintText'), '测速失败：' + e.message, 'err');
      } finally {
        state.routerProbing = false;
        renderSavedRouters((state.statusSnap && state.statusSnap.saved_routers) || []);
      }
      return;
    }
    var bestBtn = ev.target.closest('[data-router-select-best]');
    if (bestBtn) {
      if (state.routerProbing) return;
      state.routerProbing = true;
      renderSavedRouters((state.statusSnap && state.statusSnap.saved_routers) || []);
      try {
        var bres = await apiJSON('/api/routers/select-best', { method: 'POST' });
        if (bres.data && bres.data.probe && Array.isArray(bres.data.probe.routers)) {
          var bMap = {};
          bres.data.probe.routers.forEach(function (item) { bMap[item.id] = item; });
          state.routerProbeMap = bMap;
          state.routerProbeRecommendedID = bres.data.probe.recommended_id || '';
        }
        if (bres.ok) {
          setHint($('pairHintText'), (bres.data && bres.data.message) || '已切换至最优路由器', 'ok');
          if (bres.data && bres.data.status) renderStatus(bres.data.status);
          refreshLanDevices(true);
        } else {
          setHint($('pairHintText'), (bres.data && bres.data.error) || '切换最优路由失败', 'err');
        }
      } catch (e) {
        setHint($('pairHintText'), '切换最优路由失败：' + e.message, 'err');
      } finally {
        state.routerProbing = false;
        renderSavedRouters((state.statusSnap && state.statusSnap.saved_routers) || []);
      }
      return;
    }
    var swBtn = ev.target.closest('[data-router-switch]');
    if (swBtn) {
      var id = swBtn.getAttribute('data-router-switch');
      swBtn.disabled = true;
      try {
        var res = await apiJSON('/api/routers/switch', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ id: id })
        });
        if (res.ok) {
          state.pairExpandedManual = false;
          setHint($('pairHintText'), '已切换目标路由器，正在连接...', 'ok');
          if (res.data && res.data.status) renderStatus(res.data.status);
          refreshLanDevices(true);
        } else {
          setHint($('pairHintText'), (res.data && res.data.error) || '切换路由器失败', 'err');
        }
      } catch (e) {
        setHint($('pairHintText'), '切换失败：' + e.message, 'err');
      } finally {
        swBtn.disabled = false;
      }
      return;
    }
    var delBtn = ev.target.closest('[data-router-del]');
    if (delBtn) {
      var delId = delBtn.getAttribute('data-router-del');
      delBtn.disabled = true;
      try {
        var dres = await apiJSON('/api/routers/delete', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ id: delId })
        });
        if (dres.ok) {
          renderSavedRouters((dres.data && dres.data.routers) || []);
        } else {
          setHint($('pairHintText'), (dres.data && dres.data.error) || '删除失败', 'err');
        }
      } finally {
        delBtn.disabled = false;
      }
    }
  });

  $('btnPairStart').addEventListener('click', async function () {
    var btn = this;
    var ip = ($('pairRouterIpInput').value || '').trim();
    btn.disabled = true;
    setHint($('pairHintText'), '已向路由器发送连接请求，请联系管理员在路由器端确认...', '');
    try {
      var res = await apiJSON('/api/pair/start', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ router_ip: ip })
      });
      if (res.ok) {
        var pairMsg = (res.data && res.data.status && res.data.status.pair_message) || '连接请求已发起，请联系管理员在路由器端批准。';
        setHint($('pairHintText'), pairMsg, 'ok');
        if (res.data.status) renderStatus(res.data.status);
      } else {
        setHint($('pairHintText'), res.data.error || '发起配对失败', 'err');
      }
    } catch (e) {
      setHint($('pairHintText'), '请求失败：' + e.message, 'err');
    } finally {
      btn.disabled = false;
    }
  });

  function setPairHintWithCairnFallback(msg, kind, showCairnAction) {
    setHint($('pairHintText'), msg, kind);
    var cairnBtn = $('btnPairHintImportCairn');
    if (cairnBtn) {
      cairnBtn.classList.toggle('hidden', !showCairnAction);
    }
  }

  function ensurePairDrawerVisible() {
    state.pairExpandedManual = true;
    var pairBox = $('pairDrawerCard');
    if (pairBox && pairBox.classList.contains('hidden')) {
      pairBox.className = 'pair-box';
    }
    var ctaRow = $('routerConnectCtaRow');
    if (ctaRow) ctaRow.className = 'connect-cta-row hidden';
    var toggleBtn = $('btnTogglePairBox');
    if (toggleBtn) toggleBtn.textContent = '收起';
  }

  async function submitUnifiedConnectCode(rawOverride) {
    var btn = $('btnPairCodeClaim');
    var ip = ($('pairRouterIpInput') ? $('pairRouterIpInput').value : '').trim();
    var code = (typeof rawOverride === 'string' ? rawOverride : ($('pairCodeInput') ? $('pairCodeInput').value : '')).trim();
    if (!code) {
      setPairHintWithCairnFallback('请粘贴 8 位配对码、cairn-roam:// 接入码，或导入 .cairn 文件', 'err', true);
      return;
    }
    if (btn) btn.disabled = true;
    var isRoam = code.toLowerCase().indexOf('cairn-roam://') >= 0 || (code.charAt(0) === '{' && code.indexOf('"et"') >= 0);
    setPairHintWithCairnFallback(isRoam ? '已识别跨城漫游接入码，正在建立加密通道并自动绑定...' : '正在识别并连接路由器...', '', false);
    try {
      var res = await apiJSON('/api/universal-code/apply', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ router_ip: ip, code: code })
      });
      if (res.ok) {
        state.pairExpandedManual = false;
        if ($('pairCodeInput')) $('pairCodeInput').value = '';
        setPairHintWithCairnFallback((res.data && res.data.message) || '连接成功，已自动绑定路由器！', 'ok', false);
        if (res.data && res.data.status) renderStatus(res.data.status);
        refreshAll(true);
      } else {
        var errMsg = (res.data && res.data.error) || '接入码无效或连接失败';
        var suggestCairn = /截断|不完整|\.cairn|无法识别|格式/.test(errMsg);
        setPairHintWithCairnFallback(errMsg, 'err', suggestCairn);
      }
    } catch (e) {
      setPairHintWithCairnFallback('连接失败：' + e.message, 'err', false);
    } finally {
      if (btn) btn.disabled = false;
    }
  }

  $('btnPairCodeClaim').addEventListener('click', function () {
    submitUnifiedConnectCode();
  });

  if ($('pairCodeInput')) {
    $('pairCodeInput').addEventListener('input', function () {
      setPairHintWithCairnFallback('', '', false);
    });
    $('pairCodeInput').addEventListener('keydown', function (ev) {
      if (ev.key === 'Enter') {
        ev.preventDefault();
        submitUnifiedConnectCode();
      }
    });
  }

  async function submitTunnelQuickPairCode() {
    var input = $('tunnelPairCodeInput');
    var btn = $('btnTunnelPairClaim');
    var hint = $('tunnelPairHint');
    var code = (input ? input.value : '').trim();
    if (!code) {
      setHint(hint, '请输入管理员提供的 8 位配对码（如 ABCD-EFGH）', 'err');
      if (input) input.focus();
      return;
    }
    state.tunnelQuickPairSubmitting = true;
    if (btn) btn.disabled = true;
    if (input) input.disabled = true;
    setHint(hint, '正在通过已连通的异地隧道完成最后一步配对...', '');
    try {
      var res = await apiJSON('/api/universal-code/apply', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ router_ip: '', code: code })
      });
      if (res.ok) {
        if (input) input.value = '';
        state.lastTunnelPairMsg = '';
        state.tunnelQuickPairSubmitting = false;
        setHint(hint, (res.data && res.data.message) || '配对成功，已连接路由器！', 'ok');
        if (res.data && res.data.status) renderStatus(res.data.status);
        refreshAll(true);
      } else {
        state.tunnelQuickPairSubmitting = false;
        setHint(hint, (res.data && res.data.error) || '配对码无效或已过期，请确认后重试', 'err');
        if (res.data && res.data.status) renderStatus(res.data.status);
      }
    } catch (e) {
      state.tunnelQuickPairSubmitting = false;
      setHint(hint, '配对请求失败：' + e.message, 'err');
    } finally {
      state.tunnelQuickPairSubmitting = false;
      if (btn) btn.disabled = false;
      if (input) input.disabled = false;
    }
  }

  if ($('btnTunnelPairClaim')) {
    $('btnTunnelPairClaim').addEventListener('click', function () {
      submitTunnelQuickPairCode();
    });
  }
  if ($('tunnelPairCodeInput')) {
    $('tunnelPairCodeInput').addEventListener('input', function () {
      setHint($('tunnelPairHint'), '', '');
    });
    $('tunnelPairCodeInput').addEventListener('keydown', function (ev) {
      if (ev.key === 'Enter') {
        ev.preventDefault();
        submitTunnelQuickPairCode();
      }
    });
  }

  function renderRoamingGuard(g) {
    if (!g) return;
    var chkSplit = $('chkRoamingAllOverseas');
    var lbl = $('roamingSplitLabel');
    var desc = $('roamingSplitDesc');
    var isAll = g.split_mode === 'all_overseas';
    if (chkSplit) chkSplit.checked = isAll;
    if (lbl) lbl.textContent = '分流策略：' + (g.split_mode_label || (isAll ? '全海外回连' : 'AI 专注护航'));
    if (desc) {
      var wfpTag = g.wfp_status && g.wfp_status.armed ? (' · 防抢跑断网保护(' + g.wfp_status.rule_count + '条)') : '';
      var shortDesc = (isAll
        ? '全部海外流量经加密通道回连自家路由（国内直连）'
        : '仅 AI 与高风控生态回连自家路由，国内直连省家宽') + wfpTag;
      desc.textContent = shortDesc;
      desc.title = (isAll
        ? '全部海外流量经加密通道回连自家路由，国内流量直连'
        : '默认仅 AI 客户端与高风控生态回连自家路由，国内与普通流量直连省家宽；开启可切全海外回连') + wfpTag;
    }

    // White-box three-state guard badge
    var gsPill = $('roamingGuardStatePill');
    if (gsPill) {
      var gs = String(g.guard_state || 'UNPAIRED');
      var gsCls = '';
      if (gs === 'LAN_GUARD') gsCls = 'ok';
      else if (gs === 'ROAMING_CONNECTED') gsCls = 'primary';
      else if (gs === 'ROAMING_FAIL_CLOSED') gsCls = 'err';
      setPill(gsPill, g.guard_state_label || gs, gsCls);
      gsPill.title = '当前护航状态：' + (g.guard_state_label || '待命') + (g.slot_pin_tripped ? ' · 出口漂移已触发熔断保护' : '');
    }

    // White-box outbound protection status (dynamic session, rule count, health)
    var wfpText = $('roamingWfpStatusText');
    var wfpHealth = $('roamingWfpHealthPill');
    var ws = g.wfp_status || {};
    if (wfpText) {
      var sessTag = ws.dynamic_session ? '动态会话' : '待连接服务';
      if (ws.armed) {
        wfpText.textContent = sessTag + ' · 已挂锁 ' + (ws.rule_count || 0) + ' 条规则';
      } else {
        wfpText.textContent = sessTag + ' · 未挂锁（0 条规则）';
      }
      wfpText.title = '防抢跑断网保护状态' + (ws.last_error ? (' · ' + ws.last_error) : '');
    }
    if (wfpHealth) {
      if (ws.last_error) {
        setPill(wfpHealth, '异常', 'err');
        wfpHealth.title = ws.last_error;
      } else if (ws.armed) {
        setPill(wfpHealth, '护航中', 'ok');
        wfpHealth.title = '防抢跑断网保护运行正常';
      } else {
        setPill(wfpHealth, '零规则待命', '');
        wfpHealth.title = '局域网或未激活状态保持零阻断规则';
      }
    }

    // White-box recent Fail-Closed block audit log (time, app, domain, reason)
    var logsWrap = $('roamingBlockLogsWrap');
    var logsCount = $('roamingBlockLogsCount');
    var logsList = $('roamingBlockLogsList');
    var blocks = Array.isArray(g.recent_blocks) ? g.recent_blocks : [];
    if (logsWrap && logsList) {
      if (blocks.length > 0) {
        logsWrap.classList.remove('hidden');
        if (logsCount) setPill(logsCount, '累计 ' + (g.fail_closed_blocked_count || blocks.length) + ' 次', 'err');
        var recent = blocks.slice(-10).reverse();
        logsList.innerHTML = recent.map(function (ev) {
          var appLbl = ev.app_id || ev.process || '受保护进程';
          var domLbl = ev.domain || ev.dest_ip || '-';
          var fullTip = (ev.time || '') + ' | ' + appLbl + ' | ' + domLbl + ' | ' + (ev.reason || '');
          return '<div class="roaming-block-item" title="' + escHTML(fullTip) + '">'
            + '<span class="roaming-block-time">' + escHTML(ev.time || '--:--:--') + '</span>'
            + '<span class="roaming-block-target">' + escHTML(appLbl + ' → ' + domLbl) + '</span>'
            + '<span class="roaming-block-reason">' + escHTML(ev.reason || 'Fail-Closed 熔断') + '</span>'
            + '</div>';
        }).join('');
      } else {
        logsWrap.classList.add('hidden');
        logsList.innerHTML = '';
      }
    }

    var alertBar = $('roamingGuardAlert');
    var alertText = $('roamingGuardAlertText');
    if (alertBar && alertText) {
      if (g.alert_banner) {
        alertText.textContent = g.alert_banner;
        alertBar.className = 'repair-bar';
      } else {
        alertText.textContent = '';
        alertBar.className = 'repair-bar hidden';
      }
    }
  }

  async function toggleAutoRoamingPreference(enabled, hintEl) {
    try {
      var res = await apiJSON('/api/roaming/tunnel/config', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ auto_tunnel_enabled: !!enabled })
      });
      if (res.data && res.data.status) {
        renderRoaming(res.data.status);
      }
      if (res.data && res.data.guard) {
        renderRoamingGuard(res.data.guard);
      }
      if (!res.ok) {
        setHint(hintEl, (res.data && res.data.error) || '切换无感自动漫游失败', 'err');
      } else {
        setHint(hintEl, enabled ? '已开启无感自动漫游（离网自动护航，回网自动释放直连）' : '已关闭无感自动漫游', 'ok');
      }
    } catch (e) {
      setHint(hintEl, '切换失败：' + e.message, 'err');
    }
  }

  if ($('btnJumpSettingsRoamingAuto')) {
    $('btnJumpSettingsRoamingAuto').addEventListener('click', function () {
      setActiveTab('settings', true);
      var target = $('chkSettingsRoamingAuto');
      if (target) {
        var row = target.closest('.toggle-row');
        if (row && row.scrollIntoView) row.scrollIntoView({ behavior: 'smooth', block: 'center' });
        target.focus();
      }
    });
  }

  if ($('chkSettingsRoamingAuto')) {
    $('chkSettingsRoamingAuto').addEventListener('change', async function () {
      var enabled = !!this.checked;
      await toggleAutoRoamingPreference(enabled, $('settingsHint'));
    });
  }

  if ($('chkRoamingAllOverseas')) {
    $('chkRoamingAllOverseas').addEventListener('change', async function () {
      var mode = this.checked ? 'all_overseas' : 'ai_focus';
      try {
        var res = await apiJSON('/api/roaming/guard/config', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ split_mode: mode })
        });
        if (res.data && res.data.guard) {
          renderRoamingGuard(res.data.guard);
        }
        if (!res.ok) {
          setHint($('roamingSyncHint'), (res.data && res.data.error) || '切换漫游分流模式失败', 'err');
        } else {
          setHint($('roamingSyncHint'), mode === 'all_overseas' ? '已切换为「全海外回连」模式' : '已切换为「AI 专注护航」模式（保护家宽上行）', 'ok');
        }
      } catch (e) {
        setHint($('roamingSyncHint'), '切换失败：' + e.message, 'err');
      }
    });
  }

  async function runRoamingServiceAction(action, triggerBtn, busyLabel, restoreLabel, hintElOverride) {
    if (state.roamingSvcBusy) return false;
    state.roamingSvcBusy = true;
    var allBtns = [$('btnInstallRoamingSvc'), $('btnUninstallRoamingSvc'), $('chkSettingsRoamingAuto'), $('btnAwayAIEnable'), $('btnUpgradeFullTunnel')];
    for (var i = 0; i < allBtns.length; i++) {
      if (allBtns[i]) allBtns[i].disabled = true;
    }
    if (triggerBtn && busyLabel) triggerBtn.textContent = busyLabel;
    var endpoint = action === 'uninstall' ? '/api/roaming-service/uninstall' : '/api/roaming-service/install';
    var waitHint = action === 'uninstall'
      ? '请在系统管理员授权弹窗中点「是」，正在停用并卸载护航服务...'
      : '请在系统管理员授权弹窗中点「是」，正在自动开启护航服务...';
    var hintEl = hintElOverride || (state.activeTab === 'settings' ? $('settingsHint') : $('roamingSyncHint'));
    setHint(hintEl, waitHint, '');
    var scheduledRefresh = false;
    var succeeded = false;
    try {
      var res = await apiJSON(endpoint, { method: 'POST' });
      if (res.data && res.data.status) {
        renderRoaming(res.data.status);
      }
      if (res.data && res.data.guard) {
        renderRoamingGuard(res.data.guard);
      }
      if (res.ok) {
        succeeded = true;
        var okMsg = (res.data && res.data.message) || (action === 'uninstall' ? '已停用并卸载护航服务。' : '护航服务已开启！');
        setHint(hintEl, okMsg, 'ok');
        scheduledRefresh = true;
        setTimeout(refreshAll, 800);
      } else if (res.data && res.data.cancelled) {
        setHint(hintEl, res.data.error || '你取消了系统管理员授权，未做任何改动', '');
      } else {
        setHint(hintEl, (res.data && res.data.error) || '操作未完成，请重试', 'err');
      }
    } catch (e) {
      setHint(hintEl, '操作失败：' + e.message, 'err');
    } finally {
      state.roamingSvcBusy = false;
      for (var j = 0; j < allBtns.length; j++) {
        if (allBtns[j]) allBtns[j].disabled = false;
      }
      if (triggerBtn && restoreLabel) triggerBtn.textContent = restoreLabel;
      if (!scheduledRefresh) {
        refreshAll();
      }
    }
    return succeeded;
  }

  if ($('btnUpgradeFullTunnel')) {
    $('btnUpgradeFullTunnel').addEventListener('click', async function () {
      if (state.roamingSvcBusy) return;
      state.roamingSvcBusy = true;
      var btn = $('btnUpgradeFullTunnel');
      var allBtns = [$('btnInstallRoamingSvc'), $('btnUninstallRoamingSvc'), $('chkSettingsRoamingAuto'), $('btnAwayAIEnable'), btn];
      for (var i = 0; i < allBtns.length; i++) {
        if (allBtns[i]) allBtns[i].disabled = true;
      }
      if (btn) btn.textContent = '正在开启...';
      var hintEl = $('roamingSyncHint');
      setHint(hintEl, '正在自动补齐 wintun.dll 并开启护航服务，请在系统授权弹窗中点「是」...', '');
      var scheduledRefresh = false;
      try {
        var res = await apiJSON('/api/roaming/upgrade-full-tunnel', { method: 'POST' });
        if (res.data && res.data.status) {
          renderRoaming(res.data.status);
        }
        if (res.data && res.data.guard) {
          renderRoamingGuard(res.data.guard);
        }
        if (res.ok) {
          setHint(hintEl, (res.data && res.data.message) || '完整安全通道已开启！', 'ok');
          scheduledRefresh = true;
          setTimeout(refreshAll, 800);
        } else if (res.data && res.data.cancelled) {
          setHint(hintEl, res.data.error || '你取消了系统管理员授权，当前仍保持轻量隧道可用', '');
        } else {
          setHint(hintEl, (res.data && res.data.error) || '开启完整通道失败，请稍后重试', 'err');
        }
      } catch (e) {
        setHint(hintEl, '开启完整通道失败：' + e.message, 'err');
      } finally {
        state.roamingSvcBusy = false;
        for (var j = 0; j < allBtns.length; j++) {
          if (allBtns[j]) allBtns[j].disabled = false;
        }
        if (btn) btn.textContent = '一键开启完整通道';
        if (!scheduledRefresh) {
          refreshAll();
        }
      }
    });
  }

  if ($('btnInstallRoamingSvc')) {
    $('btnInstallRoamingSvc').addEventListener('click', function () {
      runRoamingServiceAction('install', this, '授权中...', state.roamingSvcInstalled ? '重新启动' : '按需开启');
    });
  }

  if ($('btnUninstallRoamingSvc')) {
    $('btnUninstallRoamingSvc').addEventListener('click', function () {
      runRoamingServiceAction('uninstall', this, '卸载中...', '卸载服务');
    });
  }

  async function autoDiscoverUnpairedRouter() {
    try {
      var res = await apiJSON('/api/routers/discover');
      var list = (res.data && Array.isArray(res.data.routers)) ? res.data.routers : [];
      if (list.length > 0 && list[0].ip) {
        state.discoveredRouterIP = String(list[0].ip).trim();
        var ipInput = $('pairRouterIpInput');
        if (ipInput && !ipInput.value) ipInput.value = state.discoveredRouterIP;
        var quickBtn = $('btnQuickConnectRouter');
        if (quickBtn && !state.paired) {
          quickBtn.textContent = '一键申请接入（' + state.discoveredRouterIP + ' · 无需输码）';
        }
      }
    } catch (_) {}
  }

  if ($('btnQuickConnectRouter')) {
    $('btnQuickConnectRouter').addEventListener('click', async function () {
      var btn = this;
      var ctaMode = btn.getAttribute('data-cta-mode') || (state.paired ? 'reconnect' : 'pair');
      btn.disabled = true;
      var prevLabel = btn.textContent;
      if (ctaMode === 'reconnect') {
        btn.textContent = '正在重连...';
        try {
          var rres = await apiJSON('/api/router/reconnect', { method: 'POST' });
          if (rres.data && rres.data.status) {
            renderStatus(rres.data.status);
          }
          await refreshAll(true);
        } catch (e) {
          setHint($('pairHintText'), '触发重连失败：' + e.message, 'err');
        } finally {
          btn.disabled = false;
          btn.textContent = (state.paired && (!state.statusSnap || state.statusSnap.bus_state !== 'auth_expired')) ? '立即重连' : prevLabel;
        }
        return;
      }
      var targetIP = state.discoveredRouterIP || ($('pairRouterIpInput') ? $('pairRouterIpInput').value.trim() : '') || (state.statusSnap && state.statusSnap.router_ip) || '';
      btn.textContent = '正在发送接入申请...';
      try {
        var res = await apiJSON('/api/pair/start', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ router_ip: targetIP })
        });
        if (res.data && res.data.status) {
          renderStatus(res.data.status);
        }
        if (res.ok) {
          setHint($('pairHintText'), '已发送接入申请，等待管理员批准…', 'ok');
        } else {
          state.pairExpandedManual = true;
          var pairBox = $('pairDrawerCard');
          if (pairBox) pairBox.className = 'pair-box';
          setHint($('pairHintText'), (res.data && res.data.error) || '自动申请未成功，可使用下方配对码或二维码接入', 'err');
        }
      } catch (e) {
        setHint($('pairHintText'), '发送申请失败：' + e.message, 'err');
      } finally {
        btn.disabled = false;
        btn.textContent = prevLabel;
      }
    });
  }

  if ($('btnTogglePairFallback')) {
    $('btnTogglePairFallback').addEventListener('click', function () {
      state.pairExpandedManual = true;
      var pairBox = $('pairDrawerCard');
      if (pairBox) pairBox.className = 'pair-box';
      var ctaRow = $('routerConnectCtaRow');
      if (ctaRow) ctaRow.className = 'connect-cta-row hidden';
      var toggleBtn = $('btnTogglePairBox');
      if (toggleBtn) toggleBtn.textContent = '收起';
      discoverLanRoutersInto($('pairDiscoverRow'), $('pairRouterIpInput'), false);
      var codeInput = $('pairCodeInput');
      if (codeInput) codeInput.focus();
    });
  }

  function renderLanToolsDevices() {
    var devBox = $('lanToolsDevicesList');
    var expBtn = $('lanToolsDevicesExpandToggle');
    var expTxt = $('lanToolsDevicesExpandText');
    if (!devBox) return;
    var d = state.lanToolsData || {};
    var devices = Array.isArray(d.devices) ? d.devices : [];
    var canWrite = !!(d.can_write && state.canWrite);
    if (devices.length === 0) {
      devBox.innerHTML = '<div class="router-sub">暂未发现可操作的局域网电脑</div>';
      if (expBtn) expBtn.classList.add('hidden');
      return;
    }
    var pinnedOrder = {};
    var pinnedList = Array.isArray(state.pinnedLanDevices) ? state.pinnedLanDevices : [];
    for (var i = 0; i < pinnedList.length; i++) {
      pinnedOrder[pinnedList[i]] = i;
    }
    var pinnedDevs = [];
    var normalDevs = [];
    for (var j = 0; j < devices.length; j++) {
      var item = devices[j];
      var key = lanDevicePinKey(item);
      if (key && Object.prototype.hasOwnProperty.call(pinnedOrder, key)) {
        pinnedDevs.push({ dev: item, key: key, order: pinnedOrder[key] });
      } else {
        normalDevs.push({ dev: item, key: key });
      }
    }
    pinnedDevs.sort(function (a, b) { return a.order - b.order; });
    normalDevs.sort(function (a, b) {
      var aOn = a.dev.online ? 1 : 0;
      var bOn = b.dev.online ? 1 : 0;
      if (aOn !== bOn) return bOn - aOn;
      var aName = String(a.dev.note || a.dev.hostname || a.dev.ip || '').toLowerCase();
      var bName = String(b.dev.note || b.dev.hostname || b.dev.ip || '').toLowerCase();
      return aName.localeCompare(bName);
    });
    var maxDefault = 5;
    var visibleNormalCount = Math.max(0, maxDefault - pinnedDevs.length);
    var hiddenCount = Math.max(0, normalDevs.length - visibleNormalCount);
    var visibleItems = pinnedDevs.concat(state.lanToolsExpanded ? normalDevs : normalDevs.slice(0, visibleNormalCount));

    devBox.innerHTML = visibleItems.map(function (entry) {
      var dev = entry.dev;
      var pinKey = entry.key;
      var isPinned = !!(pinKey && Object.prototype.hasOwnProperty.call(pinnedOrder, pinKey));
      var name = escHTML(dev.note || dev.hostname || dev.ip || '未知设备');
      var ip = escHTML(dev.ip || '');
      var mac = escHTML(dev.mac || '');
      var actBtn = '';
      if (dev.online && dev.ip) {
        actBtn = '<button type="button" class="btn btn-xs btn-primary" data-lan-tool-rdp="' + ip + '">远程桌面</button>';
      } else if (!dev.online && dev.wol_capable && dev.mac && canWrite) {
        actBtn = '<button type="button" class="btn btn-xs" data-lan-tool-wol="' + mac + '">远程开机</button>';
      } else if (!dev.online) {
        actBtn = '<span class="pill">离线</span>';
      }
      var pinBtn = pinKey
        ? '<button type="button" class="btn-pin-star' + (isPinned ? ' is-pinned' : '') + '" data-lan-pin-key="' + escHTML(pinKey) + '" title="' + (isPinned ? '取消收藏置顶' : '收藏置顶') + '" aria-label="' + (isPinned ? '取消收藏置顶' : '收藏置顶') + '">' + (isPinned ? '★' : '☆') + '</button>'
        : '';
      return '<div class="compact-row' + (isPinned ? ' active' : '') + '">'
        + pinBtn
        + '<span class="row-dot' + (dev.online ? ' on' : '') + '"></span>'
        + '<span class="row-name" title="' + name + '">' + name + '</span>'
        + '<span class="row-ip">' + (ip || mac) + '</span>'
        + actBtn
        + '</div>';
    }).join('');

    if (expBtn && expTxt) {
      if (hiddenCount > 0) {
        expBtn.classList.remove('hidden');
        expBtn.setAttribute('aria-expanded', state.lanToolsExpanded ? 'true' : 'false');
        expTxt.textContent = state.lanToolsExpanded ? '收起 ▴' : ('展开其余 ' + hiddenCount + ' 台设备 ▾');
      } else {
        expBtn.classList.add('hidden');
      }
    }
  }

  async function togglePinLanDevice(rawKey) {
    var key = normalizeLanPinKey(rawKey);
    if (!key) return;
    var prev = Array.isArray(state.pinnedLanDevices) ? state.pinnedLanDevices.slice() : [];
    var cur = prev.slice();
    var idx = cur.indexOf(key);
    if (idx >= 0) {
      cur.splice(idx, 1);
    } else {
      cur.unshift(key);
    }
    state.pinnedLanDevices = cur;
    savePinnedLanDevicesLocal(cur);
    renderLanToolsDevices();
    try {
      var res = await apiJSON('/api/settings/pinned-lan-devices', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ action: 'toggle', key: key })
      });
      if (res.ok && res.data && Array.isArray(res.data.pinned_lan_devices)) {
        state.pinnedLanDevices = res.data.pinned_lan_devices.map(normalizeLanPinKey).filter(Boolean);
        savePinnedLanDevicesLocal(state.pinnedLanDevices);
        renderLanToolsDevices();
        setHint($('lanToolsHint'), '', '');
      } else {
        state.pinnedLanDevices = prev;
        savePinnedLanDevicesLocal(prev);
        renderLanToolsDevices();
        setHint($('lanToolsHint'), (res.data && res.data.error) || '保存收藏置顶失败', 'err');
      }
    } catch (e) {
      state.pinnedLanDevices = prev;
      savePinnedLanDevicesLocal(prev);
      renderLanToolsDevices();
      setHint($('lanToolsHint'), '保存收藏置顶失败：' + e.message, 'err');
    }
  }

  async function refreshLanTools() {
    var pill = $('lanToolsSummaryPill');
    var devBox = $('lanToolsDevicesList');
    var svcSec = $('lanToolsServicesSection');
    var svcBox = $('lanToolsServicesList');
    var synSec = $('lanToolsSynergySection');
    var synBox = $('lanToolsSynergyList');
    var hintEl = $('lanToolsHint');
    if (!isRouterReachable()) {
      updateLanToolsVisibility();
      return;
    }
    if (pill) setPill(pill, '加载中...', '');
    try {
      var res = await apiJSON('/api/tools/lan');
      var d = res.data || {};
      state.lanToolsLoaded = true;
      state.lanToolsData = d;
      if (!res.ok || !d.ok) {
        if (pill) setPill(pill, '暂不可用', 'warn');
        var cleanErr = (d.error && String(d.error).indexOf('http://') < 0 && String(d.error).indexOf('dial tcp') < 0)
          ? d.error
          : '暂未连上路由器，连上路由器后可用';
        if (devBox) devBox.innerHTML = '<div class="router-sub">' + escHTML(cleanErr) + '</div>';
        var expBtnErr = $('lanToolsDevicesExpandToggle');
        if (expBtnErr) expBtnErr.classList.add('hidden');
        if (svcSec) svcSec.classList.add('hidden');
        if (synSec) synSec.classList.add('hidden');
        return;
      }
      var devices = Array.isArray(d.devices) ? d.devices : [];
      var services = Array.isArray(d.quick_services) ? d.quick_services : [];
      var installed = d.installed_tools || {};
      var synRows = [];
      if (installed.quick_drop && installed.quick_drop_url) {
        synRows.push('<div class="compact-row"><span class="row-dot on"></span><span class="row-name">跨设备局域网快传</span><button type="button" class="btn btn-xs btn-primary" data-lan-open-url="' + escHTML(installed.quick_drop_url) + '">一键打开</button></div>');
      }
      if (installed.clip_board && installed.clip_board_url) {
        synRows.push('<div class="compact-row"><span class="row-dot on"></span><span class="row-name">跨设备同步剪贴板</span><button type="button" class="btn btn-xs btn-primary" data-lan-open-url="' + escHTML(installed.clip_board_url) + '">一键打开</button></div>');
      }
      var totalSvc = services.length + synRows.length;
      if (pill) {
        setPill(pill, totalSvc > 0 ? (devices.length + ' 台 · ' + totalSvc + ' 服务') : (devices.length + ' 台'), 'ok');
      }

      renderLanToolsDevices();

      if (svcSec && svcBox) {
        if (services.length === 0) {
          svcSec.classList.add('hidden');
          svcBox.innerHTML = '';
        } else {
          svcSec.classList.remove('hidden');
          svcBox.innerHTML = services.map(function (svc) {
            var sName = escHTML(svc.name || svc.target || '内网服务');
            var sProto = escHTML(String(svc.protocol || 'http').toUpperCase());
            return '<button type="button" class="lan-svc-card" data-lan-svc-proto="' + escHTML(svc.protocol || 'http') + '" data-lan-svc-target="' + escHTML(svc.target || '') + '" title="' + escHTML((svc.protocol || 'http') + '://' + (svc.target || '')) + '">'
              + '<span class="lan-svc-name">' + sName + '</span>'
              + '<span class="lan-svc-proto">' + sProto + '</span>'
              + '</button>';
          }).join('');
        }
      }

      if (synSec && synBox) {
        if (synRows.length === 0) {
          synSec.classList.add('hidden');
          synBox.innerHTML = '';
        } else {
          synSec.classList.remove('hidden');
          synBox.innerHTML = synRows.join('');
        }
      }
      setHint(hintEl, '', '');
    } catch (e) {
      if (pill) setPill(pill, '加载失败', 'err');
      setHint(hintEl, '读取局域网工具失败：' + e.message, 'err');
    }
  }

  if ($('btnRefreshLanTools')) {
    $('btnRefreshLanTools').addEventListener('click', function () {
      refreshLanTools();
    });
  }

  if ($('lanToolsDevicesExpandToggle')) {
    $('lanToolsDevicesExpandToggle').addEventListener('click', function () {
      state.lanToolsExpanded = !state.lanToolsExpanded;
      renderLanToolsDevices();
    });
  }

  if ($('popoverLanToolsCard')) {
    $('popoverLanToolsCard').addEventListener('click', async function (ev) {
      var pinBtn = ev.target.closest('[data-lan-pin-key]');
      if (pinBtn) {
        togglePinLanDevice(pinBtn.getAttribute('data-lan-pin-key') || '');
        return;
      }
      var rdpBtn = ev.target.closest('[data-lan-tool-rdp]');
      if (rdpBtn) {
        var target = rdpBtn.getAttribute('data-lan-tool-rdp') || '';
        rdpBtn.disabled = true;
        try {
          var r = await apiJSON('/api/tools/rdp', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ target: target })
          });
          setHint($('lanToolsHint'), r.ok ? (r.data.message || '已打开远程桌面') : (r.data.error || '打开远程桌面失败'), r.ok ? 'ok' : 'err');
        } finally {
          rdpBtn.disabled = false;
        }
        return;
      }
      var wolBtn = ev.target.closest('[data-lan-tool-wol]');
      if (wolBtn) {
        var mac = wolBtn.getAttribute('data-lan-tool-wol') || '';
        wolBtn.disabled = true;
        try {
          var w = await apiJSON('/api/tools/wol', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ mac: mac })
          });
          setHint($('lanToolsHint'), w.ok ? (w.data.message || '已发送远程开机指令') : (w.data.error || '远程开机失败'), w.ok ? 'ok' : 'err');
        } finally {
          wolBtn.disabled = false;
        }
        return;
      }
      var svcBtn = ev.target.closest('[data-lan-svc-target]');
      if (svcBtn) {
        var proto = svcBtn.getAttribute('data-lan-svc-proto') || 'http';
        var svcTarget = svcBtn.getAttribute('data-lan-svc-target') || '';
        try {
          var s = await apiJSON('/api/tools/open-service', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ protocol: proto, target: svcTarget })
          });
          setHint($('lanToolsHint'), s.ok ? (s.data.message || '已打开内网服务') : (s.data.error || '打开服务失败'), s.ok ? 'ok' : 'err');
        } catch (e) {
          setHint($('lanToolsHint'), '打开服务失败：' + e.message, 'err');
        }
        return;
      }
      var urlBtn = ev.target.closest('[data-lan-open-url]');
      if (urlBtn) {
        handleSafeJump(urlBtn.getAttribute('data-lan-open-url') || '');
      }
    });
  }

  if ($('btnAwayAIEnable')) {
    $('btnAwayAIEnable').addEventListener('click', function () {
      runRoamingServiceAction('install', this, '开启中...', '一键开启安全回连');
    });
  }

  if ($('btnAwayAIDismiss')) {
    $('btnAwayAIDismiss').addEventListener('click', async function () {
      var btn = this;
      btn.disabled = true;
      try {
        var res = await apiJSON('/api/roaming/away-prompt/dismiss', { method: 'POST' });
        if (res.ok && res.data && res.data.status) {
          renderStatus(res.data.status);
        } else {
          renderAwayAIPrompt({ active: false });
        }
      } catch (_) {
        renderAwayAIPrompt({ active: false });
      } finally {
        btn.disabled = false;
      }
    });
  }

  $('btnRefreshLanDevices').addEventListener('click', async function () {
    var btn = this;
    btn.disabled = true;
    btn.textContent = '刷新中';
    try {
      await refreshLanDevices(true);
    } finally {
      btn.disabled = false;
      btn.textContent = '刷新';
    }
  });

  if ($('lanDevicesExpandToggle')) {
    $('lanDevicesExpandToggle').addEventListener('click', function () {
      state.lanDevicesExpanded = !state.lanDevicesExpanded;
      renderLanDevices(state.lanDevices, state.otherDevices, '', state.lanDevicesHintText);
    });
  }

  $('otherDevicesToggle').addEventListener('click', function () {
    state.otherDevicesExpanded = !state.otherDevicesExpanded;
    renderOtherDevices(state.otherDevices);
  });

  if ($('settingsAdvancedToggle')) {
    $('settingsAdvancedToggle').addEventListener('click', function () {
      state.settingsAdvancedExpanded = !state.settingsAdvancedExpanded;
      var card = $('popoverAdvancedSettingsCard');
      var btn = $('settingsAdvancedToggle');
      var txt = $('settingsAdvancedToggleText');
      if (card) card.classList.toggle('hidden', !state.settingsAdvancedExpanded);
      if (btn) btn.setAttribute('aria-expanded', state.settingsAdvancedExpanded ? 'true' : 'false');
      if (txt) txt.textContent = state.settingsAdvancedExpanded ? '收起高级设置与系统服务 ▾' : '高级设置与系统服务 ▸';
    });
  }

  function handleCopyIPClick(ev) {
    var copyEl = ev.target.closest('[data-copy-ip]');
    if (!copyEl) return false;
    var ip = copyEl.getAttribute('data-copy-ip');
    try {
      if (navigator.clipboard && navigator.clipboard.writeText) {
        navigator.clipboard.writeText(ip);
      }
      setHint($('lanDevicesHint'), '已复制 IP：' + ip, 'ok');
      setTimeout(function () { setHint($('lanDevicesHint'), '', ''); }, 2500);
    } catch (_) {}
    return true;
  }

  $('otherDevicesList').addEventListener('click', function (ev) {
    handleCopyIPClick(ev);
  });

  $('lanDevicesList').addEventListener('click', async function (ev) {
    if (handleCopyIPClick(ev)) {
      return;
    }
    var rdpBtn = ev.target.closest('[data-rdp-ip]');
    if (rdpBtn && !rdpBtn.disabled) {
      var targetIP = rdpBtn.getAttribute('data-rdp-ip');
      rdpBtn.disabled = true;
      try {
        var res = await apiJSON('/api/tools/launch-rdp', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ ip: targetIP })
        });
        if (res.ok) {
          setHint($('lanDevicesHint'), (res.data && res.data.message) || ('已拉起远程桌面 ' + targetIP), 'ok');
        } else {
          setHint($('lanDevicesHint'), (res.data && res.data.error) || '启动远程桌面失败', 'err');
        }
      } catch (e) {
        setHint($('lanDevicesHint'), '启动失败：' + e.message, 'err');
      } finally {
        rdpBtn.disabled = state.tunDegraded;
      }
    }
  });

  $('btnRefreshComputeEngines').addEventListener('click', async function () {
    var btn = this;
    btn.disabled = true;
    btn.textContent = '刷新中';
    try {
      await refreshComputeEngines(true);
      setHint($('computeEnginesHint'), '已重新扫描本机官方 AI CLI 状态', 'ok');
      setTimeout(function () { setHint($('computeEnginesHint'), '', ''); }, 2500);
    } finally {
      btn.disabled = false;
      btn.textContent = '刷新';
    }
  });

  $('computeEnginesList').addEventListener('click', async function (ev) {
    var installBtn = ev.target.closest('[data-cli-install]');
    if (installBtn) {
      var cmd = installBtn.getAttribute('data-cli-install') || '';
      var name = installBtn.getAttribute('data-cli-name') || 'CLI';
      if (!cmd) return;
      try {
        if (navigator.clipboard && navigator.clipboard.writeText) {
          await navigator.clipboard.writeText(cmd);
        }
        setHint($('computeEnginesHint'), '已复制 ' + name + ' 官方安装命令，请粘贴到 PowerShell 运行', 'ok');
        setTimeout(function () { setHint($('computeEnginesHint'), '', ''); }, 4000);
      } catch (_) {
        setHint($('computeEnginesHint'), '安装命令：' + cmd, '');
      }
      return;
    }
    var loginBtn = ev.target.closest('[data-cli-login]');
    if (loginBtn && !loginBtn.disabled) {
      var engId = loginBtn.getAttribute('data-cli-login') || '';
      var engName = loginBtn.getAttribute('data-cli-name') || 'CLI';
      loginBtn.disabled = true;
      setHint($('computeEnginesHint'), '正在打开 ' + engName + ' 登录终端...', '');
      try {
        var res = await apiJSON('/api/compute/launch-login', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ engine_id: engId })
        });
        if (res.ok) {
          setHint($('computeEnginesHint'), (res.data && res.data.message) || ('已打开 ' + engName + ' 登录终端，完成后点击刷新'), 'ok');
        } else {
          setHint($('computeEnginesHint'), (res.data && res.data.error) || '打开登录终端失败', 'err');
        }
      } catch (e) {
        setHint($('computeEnginesHint'), '打开失败：' + e.message, 'err');
      } finally {
        loginBtn.disabled = false;
      }
    }
  });

  $('chkAutoStart').addEventListener('change', async function () {
    var enabled = !!this.checked;
    try {
      await apiJSON('/api/autostart', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ enabled: enabled })
      });
    } catch (_) {}
  });

  $('chkMuteNotif').addEventListener('change', async function () {
    var muted = !!this.checked;
    try {
      await apiJSON('/api/desktop/dnd', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ muted: muted })
      });
    } catch (_) {}
  });

  $('btnOpenRouterAdmin').addEventListener('click', function () {
    var target = state.optimalAdminUrl || state.routerUrl || 'http://192.168.101.1';
    window.open(target, '_blank', 'noopener');
  });

  if ($('btnRlAllowedAdminLink')) {
    $('btnRlAllowedAdminLink').addEventListener('click', function () {
      var rlActive = state.rlSnap && state.rlSnap.active_router;
      var target = (rlActive && rlActive.webui_url) || state.optimalAdminUrl || state.routerUrl || 'http://192.168.101.1';
      window.open(target, '_blank', 'noopener');
    });
  }

  // P1-4: Local Offline QR Code Pairing (zero external CDN, in-memory BarcodeDetector + Win32 GDI capture)
  function applyDecodedPairQRText(rawText) {
    var txt = String(rawText || '').trim();
    var hintEl = $('pairHintText');
    if (!txt) {
      setHint(hintEl, '未在画面中识别到有效配对内容', 'warn');
      return false;
    }
    if (txt.toLowerCase().indexOf('cairn-roam://') >= 0) {
      if ($('pairCodeInput')) $('pairCodeInput').value = txt;
      setHint(hintEl, '已识别跨城漫游接入码，点击「一键连接」即可自动建立连接', 'ok');
      return true;
    }
    var parsed = parseSmartPairInput(txt);
    if (parsed) {
      if ($('pairRouterIpInput')) $('pairRouterIpInput').value = parsed.ip;
      if ($('pairCodeInput')) $('pairCodeInput').value = parsed.code;
      setHint(hintEl, '已识码并填入路由器 (' + parsed.ip + ') 与配对码，点击「一键连接」即可完成', 'ok');
      return true;
    }
    var bareCode = normalizeSmartPairCode(txt);
    if (bareCode) {
      if ($('pairCodeInput')) $('pairCodeInput').value = bareCode;
      setHint(hintEl, '已识码并填入配对码 (' + bareCode + ')，点击「一键连接」即可完成', 'ok');
      return true;
    }
    if (isPrivateLanIPv4(txt)) {
      if ($('pairRouterIpInput')) $('pairRouterIpInput').value = txt;
      setHint(hintEl, '已识码并填入路由器地址 (' + txt + ')', 'ok');
      return true;
    }
    setHint(hintEl, '已识别二维码内容，但非标准配对或漫游接入码：' + txt.slice(0, 60), 'warn');
    return false;
  }

  async function decodePairQRFromBlob(blob) {
    var hintEl = $('pairHintText');
    if (!blob) return;
    if (typeof window.BarcodeDetector !== 'function') {
      setHint(hintEl, '当前环境不支持自动识码，请直接粘贴配对串或 6 位配对码', 'warn');
      return;
    }
    try {
      if (typeof window.BarcodeDetector.getSupportedFormats === 'function') {
        var fmts = await window.BarcodeDetector.getSupportedFormats();
        if (Array.isArray(fmts) && fmts.indexOf('qr_code') < 0) {
          setHint(hintEl, '当前环境不支持自动识码，请直接粘贴配对串或 6 位配对码', 'warn');
          return;
        }
      }
      var detector = new window.BarcodeDetector({ formats: ['qr_code'] });
      var bitmap = null;
      try {
        if (typeof window.createImageBitmap === 'function') {
          bitmap = await window.createImageBitmap(blob);
          var codes = await detector.detect(bitmap);
          if (!codes || codes.length === 0) {
            setHint(hintEl, '未在画面中识别到配对二维码，请确认二维码清晰可见后重试', 'warn');
            return;
          }
          applyDecodedPairQRText(codes[0].rawValue || '');
        } else {
          setHint(hintEl, '当前环境不支持自动识码，请直接粘贴配对串或 6 位配对码', 'warn');
        }
      } finally {
        if (bitmap && typeof bitmap.close === 'function') bitmap.close();
      }
    } catch (e) {
      setHint(hintEl, '当前环境不支持自动识码，请直接粘贴配对串或 6 位配对码', 'warn');
    }
  }

  if ($('btnPairCaptureQR')) {
    $('btnPairCaptureQR').addEventListener('click', async function () {
      var btn = this;
      var hintEl = $('pairHintText');
      if (typeof window.BarcodeDetector !== 'function') {
        setHint(hintEl, '当前环境不支持自动识码，请直接粘贴配对串或 6 位配对码', 'warn');
        return;
      }
      btn.disabled = true;
      setHint(hintEl, '正在内存态截屏并识别配对二维码...', '');
      try {
        var res = await apiJSON('/api/ai/capture-screen', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ mode: 'full' })
        });
        if (!res.ok || !res.data || !res.data.data_url) {
          setHint(hintEl, (res.data && res.data.error) || '截屏失败，请改用 Ctrl+V 粘贴二维码截图', 'err');
          return;
        }
        var imgResp = await fetch(res.data.data_url);
        var blob = await imgResp.blob();
        await decodePairQRFromBlob(blob);
      } catch (e) {
        setHint(hintEl, '截屏识码失败：' + e.message, 'err');
      } finally {
        btn.disabled = false;
      }
    });
  }

  if ($('btnPairPickQR') && $('pairQRFileInput')) {
    $('btnPairPickQR').addEventListener('click', function () {
      $('pairQRFileInput').click();
    });
    $('pairQRFileInput').addEventListener('change', async function () {
      var f = this.files && this.files[0];
      this.value = '';
      if (!f) return;
      setHint($('pairHintText'), '正在本地识别二维码图片...', '');
      await decodePairQRFromBlob(f);
    });
  }

  async function handleCairnFileImport(f) {
    if (!f) return;
    ensurePairDrawerVisible();
    if (f.size > 65536) {
      setPairHintWithCairnFallback('所选文件过大（超过 64KB），请确认选择的是 1KB .cairn 连接文件', 'err', true);
      return;
    }
    try {
      var text = await f.text();
      var trimmed = String(text || '').trim();
      if (!trimmed) {
        setPairHintWithCairnFallback('所选 .cairn 文件为空', 'err', true);
        return;
      }
      if ($('pairCodeInput')) $('pairCodeInput').value = trimmed;
      await submitUnifiedConnectCode(trimmed);
    } catch (e) {
      setPairHintWithCairnFallback('读取 .cairn 文件失败：' + e.message, 'err', true);
    }
  }

  if ($('pairCairnFileInput')) {
    var openCairnFilePicker = function () {
      $('pairCairnFileInput').click();
    };
    if ($('btnPairImportCairnFile')) {
      $('btnPairImportCairnFile').addEventListener('click', openCairnFilePicker);
    }
    if ($('btnQuickImportCairnFile')) {
      $('btnQuickImportCairnFile').addEventListener('click', openCairnFilePicker);
    }
    if ($('btnPairHintImportCairn')) {
      $('btnPairHintImportCairn').addEventListener('click', openCairnFilePicker);
    }
    $('pairCairnFileInput').addEventListener('change', async function () {
      var f = this.files && this.files[0];
      this.value = '';
      await handleCairnFileImport(f);
    });
  }

  (function bindCairnDropZone() {
    var card = $('popoverRouterCard');
    var overlay = $('cairnDropOverlay');
    if (!card) return;
    var dragDepth = 0;
    var hasFiles = function (ev) {
      return ev.dataTransfer && ev.dataTransfer.types && Array.prototype.indexOf.call(ev.dataTransfer.types, 'Files') >= 0;
    };
    var setDropActive = function (on) {
      card.classList.toggle('cairn-drop-active', on);
      if (overlay) overlay.classList.toggle('hidden', !on);
    };
    card.addEventListener('dragenter', function (ev) {
      if (!hasFiles(ev)) return;
      ev.preventDefault();
      dragDepth += 1;
      setDropActive(true);
    });
    card.addEventListener('dragover', function (ev) {
      if (!hasFiles(ev)) return;
      ev.preventDefault();
      if (ev.dataTransfer) ev.dataTransfer.dropEffect = 'copy';
      setDropActive(true);
    });
    card.addEventListener('dragleave', function (ev) {
      if (!hasFiles(ev)) return;
      dragDepth = Math.max(0, dragDepth - 1);
      if (dragDepth === 0) setDropActive(false);
    });
    card.addEventListener('drop', async function (ev) {
      if (!hasFiles(ev)) return;
      ev.preventDefault();
      dragDepth = 0;
      setDropActive(false);
      var f = ev.dataTransfer && ev.dataTransfer.files && ev.dataTransfer.files[0];
      if (!f) return;
      if (f.type && f.type.indexOf('image/') === 0) {
        ensurePairDrawerVisible();
        setPairHintWithCairnFallback('已拖入二维码截图，正在本地识别...', '', false);
        await decodePairQRFromBlob(f);
        return;
      }
      await handleCairnFileImport(f);
    });
  })();

  document.addEventListener('paste', function (ev) {
    var pairBox = $('pairDrawerCard');
    if (!pairBox || pairBox.classList.contains('hidden')) return;
    if (state.aiOpen) return;
    if (!ev.clipboardData || !ev.clipboardData.items) return;
    for (var i = 0; i < ev.clipboardData.items.length; i++) {
      var item = ev.clipboardData.items[i];
      if (item && item.type && item.type.indexOf('image/') === 0) {
        var imgFile = item.getAsFile();
        if (imgFile) {
          ev.preventDefault();
          setHint($('pairHintText'), '已接收粘贴截图，正在本地识别二维码...', '');
          decodePairQRFromBlob(imgFile);
          return;
        }
      }
    }
  });

  // P2-2B: Admin-Only Offline .tar.gz Plugin Package Push
  function formatPluginBytes(n) {
    if (!n || n <= 0) return '0 B';
    if (n < 1024) return n + ' B';
    if (n < 1024 * 1024) return (n / 1024).toFixed(1) + ' KiB';
    return (n / (1024 * 1024)).toFixed(2) + ' MiB';
  }

  async function uploadOfflinePluginPackage(file) {
    var hintEl = $('pluginPushHint');
    var nameEl = $('pluginPushFileName');
    var pickBtn = $('btnPickPluginPkg');
    if (!file || state.pluginPushing) return;
    if (!state.paired || !state.canWrite) {
      setHint(hintEl, '仅管理员可推送离线插件包', 'err');
      return;
    }
    var fname = String(file.name || '').trim();
    var lowName = fname.toLowerCase();
    if (!lowName.endsWith('.tar.gz') && !lowName.endsWith('.tgz')) {
      setHint(hintEl, '仅支持 .tar.gz 或 .tgz 格式的离线插件包', 'err');
      return;
    }
    if (file.size > 64 * 1024 * 1024) {
      setHint(hintEl, '插件包体积超过 64 MiB 上限', 'err');
      return;
    }
    state.pluginPushing = true;
    if (pickBtn) pickBtn.disabled = true;
    if (nameEl) {
      nameEl.textContent = fname + ' (' + formatPluginBytes(file.size) + ')';
      nameEl.title = fname;
    }
    setHint(hintEl, '正在计算本地 SHA-256 并推送至路由器预校验接口...', '');
    try {
      var fd = new FormData();
      fd.append('file', file, fname);
      var resp = await fetch('/api/plugins/push-local', {
        method: 'POST',
        body: fd
      });
      var data = {};
      try { data = await resp.json(); } catch (_) {}
      if (resp.ok && data.ok !== false) {
        var shaShort = data.sha256 ? (' · SHA256 ' + String(data.sha256).slice(0, 12)) : '';
        setHint(hintEl, (data.message || '离线插件包已通过路由器预校验并安装完成') + shaShort, 'ok');
      } else {
        setHint(hintEl, (data && data.error) || ('推送失败 (HTTP ' + resp.status + ')'), 'err');
      }
    } catch (e) {
      setHint(hintEl, '推送离线插件包失败：' + e.message, 'err');
    } finally {
      state.pluginPushing = false;
      if (pickBtn) pickBtn.disabled = false;
    }
  }

  if ($('btnPickPluginPkg') && $('pluginPkgFileInput')) {
    $('btnPickPluginPkg').addEventListener('click', function () {
      $('pluginPkgFileInput').click();
    });
    $('pluginPkgFileInput').addEventListener('change', function () {
      var f = this.files && this.files[0];
      this.value = '';
      if (f) uploadOfflinePluginPackage(f);
    });
  }

  if ($('pluginPushDropzone')) {
    var dz = $('pluginPushDropzone');
    dz.addEventListener('dragover', function (ev) {
      ev.preventDefault();
      dz.classList.add('dragover');
    });
    dz.addEventListener('dragleave', function () {
      dz.classList.remove('dragover');
    });
    dz.addEventListener('drop', function (ev) {
      ev.preventDefault();
      dz.classList.remove('dragover');
      var f = ev.dataTransfer && ev.dataTransfer.files && ev.dataTransfer.files[0];
      if (f) uploadOfflinePluginPackage(f);
    });
  }

  var updateBarHideTimer = null;
  var updateReloadTimer = null;
  var updateReloadSeq = 0;

  function stopUpdateReloadPolling() {
    updateReloadSeq++;
    if (updateReloadTimer) {
      clearTimeout(updateReloadTimer);
      updateReloadTimer = null;
    }
  }

  function currentHelperVersionRaw() {
    if (state.statusSnap && state.statusSnap.version) {
      return String(state.statusSnap.version).trim();
    }
    var pill = $('helperVersionPill');
    if (pill && pill.textContent) {
      return String(pill.textContent).trim().split(/\s+/)[0].replace(/^v/i, '');
    }
    return '';
  }

  function waitForNewHelperAndReload(prevVersion, initialDisconnected) {
    stopUpdateReloadPolling();
    var mySeq = updateReloadSeq;
    var sawDisconnect = !!initialDisconnected;
    var startedAt = Date.now();
    var maxWaitMs = 20000;
    var pollIntervalMs = 400;
    var probeTimeoutMs = 1500;

    showGlobalUpdateBar({
      tone: 'is-ok',
      text: '更新已就绪，正在平滑重启到新版...',
      hideClose: true
    });

    async function probeOnce() {
      if (mySeq !== updateReloadSeq) return;
      var ctrl = (typeof AbortController === 'function') ? new AbortController() : null;
      var abortTimer = ctrl ? setTimeout(function () {
        try { ctrl.abort(); } catch (_) {}
      }, probeTimeoutMs) : null;
      try {
        var fetchOpts = { cache: 'no-store' };
        if (ctrl) fetchOpts.signal = ctrl.signal;
        var resp = await fetch('/api/status?t=' + Date.now(), fetchOpts);
        if (abortTimer) clearTimeout(abortTimer);
        if (mySeq !== updateReloadSeq) return;
        if (resp && resp.ok) {
          var data = null;
          try { data = await resp.json(); } catch (_) {}
          var nextVer = (data && data.version) ? String(data.version).trim() : '';
          var verChanged = !!(prevVersion && nextVer && nextVer !== prevVersion);
          if (sawDisconnect || verChanged) {
            stopUpdateReloadPolling();
            window.location.reload();
            return;
          }
        } else {
          sawDisconnect = true;
        }
      } catch (_) {
        if (abortTimer) clearTimeout(abortTimer);
        if (mySeq !== updateReloadSeq) return;
        sawDisconnect = true;
      }

      if (Date.now() - startedAt >= maxWaitMs) {
        stopUpdateReloadPolling();
        state.updatePhase = 'idle';
        var btn = $('btnCheckUpdate');
        if (btn) {
          btn.disabled = false;
          btn.textContent = '检查更新';
        }
        showGlobalUpdateBar({
          tone: 'is-available',
          text: '重启等待超时，请点击刷新页面或从托盘重新打开',
          actionLabel: '刷新页面',
          actionType: 'reload',
          actionPrimary: true
        });
        return;
      }

      updateReloadTimer = setTimeout(probeOnce, pollIntervalMs);
    }

    updateReloadTimer = setTimeout(probeOnce, pollIntervalMs);
  }

  function hideGlobalUpdateBar() {
    if (updateBarHideTimer) {
      clearTimeout(updateBarHideTimer);
      updateBarHideTimer = null;
    }
    var bar = $('globalUpdateBar');
    if (bar) bar.className = 'global-update-bar hidden';
  }

  function showGlobalUpdateBar(opts) {
    if (updateBarHideTimer) {
      clearTimeout(updateBarHideTimer);
      updateBarHideTimer = null;
    }
    var bar = $('globalUpdateBar');
    var dot = $('globalUpdateDot');
    var txt = $('globalUpdateText');
    var actBtn = $('btnGlobalUpdateAction');
    var closeBtn = $('btnGlobalUpdateClose');
    if (!bar || !txt) return;

    var tone = (opts && opts.tone) || '';
    bar.className = 'global-update-bar' + (tone ? (' ' + tone) : '');
    if (dot) {
      var dotCls = 'brand-dot';
      if (tone === 'is-ok') dotCls = 'brand-dot online';
      else if (tone === 'is-err') dotCls = 'brand-dot err';
      else if (tone === 'is-available') dotCls = 'brand-dot warn';
      dot.className = dotCls;
    }
    var text = (opts && opts.text) || '';
    txt.textContent = text;
    txt.title = (opts && opts.title) || text;

    if (actBtn) {
      if (opts && opts.actionLabel) {
        actBtn.textContent = opts.actionLabel;
        actBtn.disabled = !!opts.actionDisabled;
        actBtn.setAttribute('data-action', opts.actionType || 'apply');
        actBtn.className = opts.actionPrimary === false ? 'btn btn-xs' : 'btn btn-xs btn-primary';
      } else {
        actBtn.className = 'btn btn-xs btn-primary hidden';
        actBtn.disabled = false;
      }
    }
    if (closeBtn) {
      closeBtn.className = (opts && opts.hideClose) ? 'icon-btn global-update-close hidden' : 'icon-btn global-update-close';
    }
    if (opts && opts.autoHideMs > 0) {
      updateBarHideTimer = setTimeout(function () {
        if (state.updatePhase === 'idle') hideGlobalUpdateBar();
      }, opts.autoHideMs);
    }
  }

  async function triggerSelfUpdateApply() {
    var btn = $('btnCheckUpdate');
    if (state.updatePhase === 'checking' || state.updatePhase === 'applying') {
      return;
    }
    state.updatePhase = 'applying';
    if (btn) {
      btn.disabled = true;
      btn.textContent = '更新中...';
    }
    showGlobalUpdateBar({
      tone: 'is-available',
      text: '正在下载并校验更新，完成后自动重启...',
      hideClose: true
    });
    var prevVersion = currentHelperVersionRaw();
    try {
      var applyRes = await apiJSON('/api/update/apply', { method: 'POST' });
      if (applyRes.ok) {
        var updSt = (applyRes.data && applyRes.data.status) ? applyRes.data.status : null;
        if (!updSt || updSt.restart_scheduled !== false) {
          if (btn) btn.textContent = '正在平滑重启到新版...';
          waitForNewHelperAndReload(prevVersion, false);
        } else {
          state.updatePhase = 'idle';
          if (btn) {
            btn.disabled = false;
            btn.textContent = '检查更新';
          }
          showGlobalUpdateBar({
            tone: 'is-ok',
            text: '更新已就绪，请稍候或手动刷新页面',
            actionLabel: '刷新页面',
            actionType: 'reload',
            actionPrimary: true
          });
        }
      } else {
        var errMsg = (applyRes.data && applyRes.data.error) ? applyRes.data.error : ('HTTP ' + applyRes.status);
        state.updatePhase = 'ready';
        if (btn) {
          btn.disabled = false;
          btn.textContent = '点此重试升级';
        }
        showGlobalUpdateBar({
          tone: 'is-err',
          text: '更新失败：' + errMsg,
          title: '更新失败：' + errMsg,
          actionLabel: '重试',
          actionType: 'apply',
          actionPrimary: false
        });
      }
    } catch (_) {
      // Process may already be restarting after atomic replace.
      if (btn) btn.textContent = '正在平滑重启到新版...';
      waitForNewHelperAndReload(prevVersion, true);
    }
  }

  function formatUpdateShortVersion(latestVer) {
    var shortVer = (String(latestVer || '').split(' ')[0] || '新版').trim();
    if (shortVer && shortVer !== '新版' && shortVer.charAt(0) !== 'v' && shortVer.charAt(0) !== 'V') {
      shortVer = 'v' + shortVer;
    }
    return shortVer || '新版';
  }

  function renderAutoUpdateStatus(upd) {
    if (!upd || state.updatePhase === 'checking' || state.updatePhase === 'applying') {
      return;
    }
    var bar = $('globalUpdateBar');
    if (bar && bar.classList.contains('is-err') && !bar.classList.contains('hidden')) {
      return;
    }
    var btn = $('btnCheckUpdate');
    if (upd.update_available) {
      var latestVer = String(upd.remote_version || '').trim();
      var shortVer = formatUpdateShortVersion(latestVer);
      var dismissKey = latestVer || shortVer;
      state.updatePhase = 'ready';
      state.updateLatestVer = latestVer || shortVer;
      if (btn) {
        btn.disabled = false;
        btn.textContent = '点此升级 ' + shortVer;
        btn.title = '发现新版本 ' + (latestVer || shortVer) + '，点击立即原地更新并重启';
      }
      if (state.updateDismissedVer !== dismissKey) {
        showGlobalUpdateBar({
          tone: 'is-available',
          text: '发现新版本 ' + shortVer,
          title: '发现新版本 ' + (latestVer || shortVer) + '，点击右侧立即更新并重启',
          actionLabel: '立即更新',
          actionType: 'apply',
          actionPrimary: true
        });
      }
      return;
    }
    if (state.updatePhase === 'ready') {
      state.updatePhase = 'idle';
      state.updateLatestVer = '';
      if (btn) {
        btn.disabled = false;
        btn.textContent = '检查更新';
        btn.title = '';
      }
      if (bar && bar.classList.contains('is-available') && !bar.classList.contains('hidden')) {
        hideGlobalUpdateBar();
      }
    }
  }

  async function pollSelfUpdateStatus(triggerAuto) {
    if (state.updatePhase === 'checking' || state.updatePhase === 'applying') {
      return;
    }
    try {
      var url = triggerAuto ? '/api/update/status?auto=1' : '/api/update/status';
      var res = await apiJSON(url);
      if (!res.ok) return;
      var upd = (res.data && res.data.status) ? res.data.status : res.data;
      renderAutoUpdateStatus(upd);
    } catch (_) {}
  }

  async function triggerSelfUpdateCheck() {
    var btn = $('btnCheckUpdate');
    if (state.updatePhase === 'checking' || state.updatePhase === 'applying') {
      return;
    }
    state.updateDismissedVer = '';
    state.updatePhase = 'checking';
    if (btn) {
      btn.disabled = true;
      btn.textContent = '检查中...';
    }
    showGlobalUpdateBar({
      tone: '',
      text: '正在检查更新...',
      hideClose: true
    });
    try {
      var res = await apiJSON('/api/update/check', { method: 'POST' });
      var upd = (res.data && res.data.status) ? res.data.status : (res.data || {});
      var hasUpdate = !!(upd.update_available || (res.data && res.data.has_update));
      var latestVer = upd.remote_version || (res.data && res.data.latest_version) || '';
      var curVer = upd.current_version ? ('v' + upd.current_version.replace(/^v/i, '')) : ($('helperVersionPill') ? $('helperVersionPill').textContent.trim() : '');
      if (!res.ok) {
        var checkErr = (res.data && res.data.error) ? res.data.error : '检查失败';
        state.updatePhase = 'idle';
        if (btn) {
          btn.disabled = false;
          btn.textContent = '检查更新';
        }
        showGlobalUpdateBar({
          tone: 'is-err',
          text: '检查更新失败：' + checkErr,
          title: '检查更新失败：' + checkErr,
          actionLabel: '重试',
          actionType: 'check',
          actionPrimary: false
        });
      } else if (hasUpdate) {
        var shortVer = formatUpdateShortVersion(latestVer);
        state.updatePhase = 'ready';
        state.updateLatestVer = latestVer || shortVer;
        if (btn) {
          btn.disabled = false;
          btn.textContent = '点此升级 ' + shortVer;
          btn.title = '发现新版本 ' + latestVer + '，点击立即原地更新并重启';
        }
        showGlobalUpdateBar({
          tone: 'is-available',
          text: '发现新版本 ' + shortVer,
          title: '发现新版本 ' + latestVer + '，点击右侧立即更新并重启',
          actionLabel: '立即更新',
          actionType: 'apply',
          actionPrimary: true
        });
      } else {
        state.updatePhase = 'idle';
        if (btn) {
          btn.disabled = false;
          btn.textContent = '检查更新';
        }
        showGlobalUpdateBar({
          tone: 'is-ok',
          text: '当前已是最新版本' + (curVer ? (' (' + curVer + ')') : ''),
          autoHideMs: 3500
        });
      }
    } catch (_) {
      state.updatePhase = 'idle';
      if (btn) {
        btn.disabled = false;
        btn.textContent = '检查更新';
      }
      showGlobalUpdateBar({
        tone: 'is-err',
        text: '检查更新失败，请检查网络后重试',
        actionLabel: '重试',
        actionType: 'check',
        actionPrimary: false
      });
    }
  }

  $('btnCheckUpdate').addEventListener('click', async function () {
    if (state.updatePhase === 'checking' || state.updatePhase === 'applying') {
      return;
    }
    if (state.updatePhase === 'ready') {
      await triggerSelfUpdateApply();
      return;
    }
    await triggerSelfUpdateCheck();
  });

  if ($('btnGlobalUpdateAction')) {
    $('btnGlobalUpdateAction').addEventListener('click', async function () {
      var act = this.getAttribute('data-action') || 'apply';
      if (act === 'check') {
        await triggerSelfUpdateCheck();
      } else if (act === 'reload') {
        window.location.reload();
      } else {
        await triggerSelfUpdateApply();
      }
    });
  }

  if ($('btnGlobalUpdateClose')) {
    $('btnGlobalUpdateClose').addEventListener('click', function () {
      if (state.updatePhase === 'ready') {
        state.updateDismissedVer = state.updateLatestVer || '__dismissed__';
      }
      hideGlobalUpdateBar();
    });
  }

  var tabNav = $('popoverTabNav');
  if (tabNav) {
    tabNav.addEventListener('click', function (ev) {
      var btn = ev.target.closest('.tab-btn[data-tab]');
      if (!btn) return;
      setActiveTab(btn.getAttribute('data-tab'), true);
    });
  }
  setActiveTab(document.documentElement.getAttribute('data-active-tab') || 'overview', false);

  var syncRoamingBtn = $('btnSyncRoamingFromRouter');
  if (syncRoamingBtn) {
    syncRoamingBtn.addEventListener('click', async function () {
      var btn = this;
      var hintEl = $('roamingSyncHint');
      btn.disabled = true;
      var prevLabel = btn.textContent;
      btn.textContent = '同步中...';
      if (hintEl) hintEl.removeAttribute('data-source');
      setHint(hintEl, '正在从已连接的路由器同步随身 AI 护航配置...', '');
      try {
        var res = await apiJSON('/api/roaming/sync-from-router', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({})
        });
        if (res.data && res.data.tunnel_status) {
          renderRoaming(res.data.tunnel_status);
        }
        if (res.data && res.data.status) {
          renderStatus(res.data.status);
        }
        if (res.ok) {
          if (hintEl) hintEl.removeAttribute('data-source');
          setHint(hintEl, (res.data && res.data.message) || '已从路由器同步随身 AI 护航配置，无感自动漫游已就绪', 'ok');
        } else {
          var isDpDown = !!(res.data && res.data.tunnel_status && res.data.tunnel_status.router_data_plane_down);
          setHint(hintEl, (res.data && res.data.error) || '从路由器同步随身护航配置失败', 'err');
          if (hintEl) {
            if (isDpDown) hintEl.setAttribute('data-source', 'router_data_plane_down');
            else hintEl.removeAttribute('data-source');
          }
        }
      } catch (e) {
        if (hintEl) hintEl.removeAttribute('data-source');
        setHint(hintEl, '同步请求失败：' + e.message, 'err');
      } finally {
        btn.disabled = false;
        btn.textContent = prevLabel;
        updateRoamingSyncBtnVisibility();
      }
    });
  }

  var ucToggleBtn = $('btnToggleUcDrawer');
  if (ucToggleBtn) {
    ucToggleBtn.addEventListener('click', function () {
      state.ucDrawerExpanded = !state.ucDrawerExpanded;
      var drawer = $('roamingAdvancedDrawer');
      if (drawer) {
        drawer.className = state.ucDrawerExpanded ? 'roaming-adv-drawer' : 'roaming-adv-drawer hidden';
      }
      ucToggleBtn.setAttribute('aria-expanded', state.ucDrawerExpanded ? 'true' : 'false');
      ucToggleBtn.textContent = state.ucDrawerExpanded ? '收起 ▴' : '高级详情 ▾';
    });
  }

  // Theme switcher wiring (quick topbar cycle + Settings segmented control)
  var initTheme = document.documentElement.getAttribute('data-theme-pref') || 'system';
  applyThemePref(initTheme, false);

  var quickThemeBtn = $('btnQuickTheme');
  if (quickThemeBtn) {
    quickThemeBtn.addEventListener('click', function () {
      var order = { system: 'light', light: 'dark', dark: 'system' };
      applyThemePref(order[state.themePref] || 'light', true);
    });
  }

  var themeSeg = $('themeSegGroup');
  if (themeSeg) {
    themeSeg.addEventListener('click', function (ev) {
      var btn = ev.target.closest('[data-theme-choice]');
      if (!btn) return;
      applyThemePref(btn.getAttribute('data-theme-choice'), true);
    });
  }

  // Interactive Anti-Risk Banner + Drawer actions
  var riskBanner = $('popoverAntiRiskCard');
  if (riskBanner) {
    riskBanner.addEventListener('click', function () {
      openRiskDrawer();
    });
  }
  var openRiskBtn = $('btnOpenRiskDrawer');
  if (openRiskBtn) {
    openRiskBtn.addEventListener('click', function (ev) {
      ev.stopPropagation();
      openRiskDrawer();
    });
  }
  var closeRiskBtn = $('btnCloseRiskDrawer');
  if (closeRiskBtn) {
    closeRiskBtn.addEventListener('click', closeRiskDrawer);
  }
  document.addEventListener('keydown', function (ev) {
    if (ev.key === 'Escape') {
      if (state.riskDrawerOpen) {
        closeRiskDrawer();
      } else if (state.aiOpen) {
        closeAIDrawer();
      }
    }
  });

  var antiRiskList = $('antiRiskList');
  if (antiRiskList) {
    antiRiskList.addEventListener('click', async function (ev) {
      var jumpBtn = ev.target.closest('[data-ar-jump]');
      if (jumpBtn) {
        handleSafeJump(jumpBtn.getAttribute('data-ar-jump'));
        return;
      }
      var snoozeBtn = ev.target.closest('[data-ar-snooze]');
      if (snoozeBtn) {
        var sid = snoozeBtn.getAttribute('data-ar-snooze');
        snoozeBtn.disabled = true;
        try {
          var sres = await apiJSON('/api/anti-risk/snooze', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ id: sid, minutes: 30 })
          });
          if (sres.data && sres.data.alerts) renderAntiRiskAlerts(sres.data.alerts);
          setHint($('antiRiskHint'), '已暂缓提醒 30 分钟', 'ok');
          setTimeout(function () { setHint($('antiRiskHint'), '', ''); }, 2500);
        } catch (e) {
          setHint($('antiRiskHint'), '操作失败：' + e.message, 'err');
        } finally {
          snoozeBtn.disabled = false;
        }
        return;
      }
      var dismissBtn = ev.target.closest('[data-ar-dismiss]');
      if (dismissBtn) {
        var did = dismissBtn.getAttribute('data-ar-dismiss');
        dismissBtn.disabled = true;
        try {
          var dres = await apiJSON('/api/anti-risk/dismiss', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ id: did })
          });
          if (dres.data && dres.data.alerts) renderAntiRiskAlerts(dres.data.alerts);
        } finally {
          dismissBtn.disabled = false;
        }
        return;
      }
      var trustBtn = ev.target.closest('[data-ar-trust-adapter]');
      if (trustBtn) {
        var rawAdapters = trustBtn.getAttribute('data-ar-adapters') || '[]';
        var taList = [];
        try { taList = JSON.parse(rawAdapters); } catch (_) { taList = []; }
        if (!Array.isArray(taList) || taList.length === 0) return;
        var origTaLabel = trustBtn.textContent;
        trustBtn.disabled = true;
        trustBtn.textContent = '保存中...';
        try {
          var taRes = await apiJSON('/api/settings/trusted-adapters', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ action: 'add', adapters: taList })
          });
          if (taRes.ok) {
            if (taRes.data && taRes.data.status) renderStatus(taRes.data.status);
            if (taRes.data && taRes.data.alerts) renderAntiRiskAlerts(taRes.data.alerts);
            await refreshSecurityAndRepair();
            var taAlerts = (state.antiRiskSnap && Array.isArray(state.antiRiskSnap.alerts)) ? state.antiRiskSnap.alerts : [];
            var stillHasVpn = taAlerts.some(function (a) { return a && a.id === 'local:vpn_tun'; });
            if (stillHasVpn) {
              setHint($('antiRiskHint'), '已加入信任名单，但该网卡当前正在接管公网默认路由，安全护栏已保持提醒', 'warn');
            } else if (taAlerts.length === 0) {
              setHint($('localStatusHint'), '已信任该虚拟网卡，后续可在「设置 → 已信任的虚拟网卡」恢复检测', 'ok');
            } else {
              setHint($('antiRiskHint'), '已信任该虚拟网卡，可在「设置」页随时恢复检测', 'ok');
            }
          } else {
            setHint($('antiRiskHint'), (taRes.data && taRes.data.error) || '加入信任名单失败', 'err');
          }
        } catch (e) {
          setHint($('antiRiskHint'), '加入信任名单失败：' + e.message, 'err');
        } finally {
          trustBtn.textContent = origTaLabel;
          trustBtn.disabled = false;
        }
        return;
      }
      var recheckBtn = ev.target.closest('[data-ar-recheck]');
      if (recheckBtn) {
        var rcAlertId = recheckBtn.getAttribute('data-ar-alert-id') || '';
        var origRcLabel = recheckBtn.textContent;
        recheckBtn.disabled = true;
        recheckBtn.textContent = '检测中...';
        try {
          if (rcAlertId === 'local:lan_mismatch') {
            await apiJSON('/api/roaming/status?refresh=1');
            await refreshAll(true);
          } else {
            await refreshSecurityAndRepair();
          }
          var rcAlerts = (state.antiRiskSnap && Array.isArray(state.antiRiskSnap.alerts)) ? state.antiRiskSnap.alerts : [];
          var rcStillExists = rcAlertId && rcAlerts.some(function (a) { return a && a.id === rcAlertId; });
          if (!rcStillExists) {
            if (rcAlerts.length === 0) {
              setHint($('localStatusHint'), '已修复，复检通过', 'ok');
            } else {
              setHint($('antiRiskHint'), '已修复，复检通过', 'ok');
            }
          } else {
            setHint($('antiRiskHint'), '复检完成：该异常仍存在，请按指引处理', 'warn');
          }
        } catch (e) {
          setHint($('antiRiskHint'), '复检失败：' + e.message, 'err');
        } finally {
          recheckBtn.textContent = origRcLabel;
          recheckBtn.disabled = false;
        }
        return;
      }
      var rebindBtn = ev.target.closest('[data-ar-rebind-home]');
      if (rebindBtn) {
        var rbEp = rebindBtn.getAttribute('data-ar-rebind-home') || '/api/roaming/rebind-home';
        var rbAlertId = rebindBtn.getAttribute('data-ar-alert-id') || 'local:lan_mismatch';
        if (!window.confirm('确认当前连接的局域网网关是您的路由器吗？\n\n确认后将从当前路由器重新同步网关身份 ID 与 MAC 指纹，并立即重新核验以解除熔断保护。')) {
          return;
        }
        var origRbLabel = rebindBtn.textContent;
        rebindBtn.disabled = true;
        rebindBtn.textContent = '绑定中...';
        try {
          var rbRes = await apiJSON(rbEp, {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ confirm: true })
          });
          if (rbRes.ok) {
            if (rbRes.data && rbRes.data.alerts) renderAntiRiskAlerts(rbRes.data.alerts);
            if (rbRes.data && rbRes.data.status) renderStatus(rbRes.data.status);
            if (rbRes.data && rbRes.data.guard) renderRoamingGuard(rbRes.data.guard);
            await refreshAll(true);
            var rbAlerts = (state.antiRiskSnap && Array.isArray(state.antiRiskSnap.alerts)) ? state.antiRiskSnap.alerts : [];
            var rbStill = rbAlerts.some(function (a) { return a && a.id === rbAlertId; });
            var rbMsg = (rbRes.data && rbRes.data.message) || '已重新绑定当前路由器并完成内网核验';
            if (!rbStill && rbAlerts.length === 0) {
              setHint($('localStatusHint'), rbMsg, 'ok');
            } else {
              setHint($('antiRiskHint'), rbMsg, rbStill ? 'warn' : 'ok');
            }
          } else {
            setHint($('antiRiskHint'), (rbRes.data && rbRes.data.error) || '重新绑定失败', 'err');
          }
        } catch (e) {
          setHint($('antiRiskHint'), '重新绑定失败：' + e.message, 'err');
        } finally {
          rebindBtn.textContent = origRbLabel;
          rebindBtn.disabled = false;
        }
        return;
      }
      var enableRoamBtn = ev.target.closest('[data-ar-enable-roaming]');
      if (enableRoamBtn) {
        var origErLabel = enableRoamBtn.textContent;
        var rSnap = state.roamingSnap || null;
        if (rSnap && rSnap.service_installed) {
          enableRoamBtn.disabled = true;
          enableRoamBtn.textContent = '开启中...';
          try {
            if (!rSnap.tun_mode_enabled) {
              await apiJSON('/api/roaming-service/toggle', {
                method: 'POST',
                headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify({ enabled: true })
              });
            }
            var retryRes = await apiJSON('/api/roaming-service/retry', { method: 'POST' });
            await refreshAll(true);
            if (retryRes.ok) {
              setHint($('antiRiskHint'), (retryRes.data && retryRes.data.message) || '已触发随身 AI 护航连回家庭路由器', 'ok');
            } else {
              setHint($('antiRiskHint'), (retryRes.data && retryRes.data.error) || '开启随身 AI 护航失败', 'err');
            }
          } catch (e) {
            setHint($('antiRiskHint'), '开启随身 AI 护航失败：' + e.message, 'err');
          } finally {
            enableRoamBtn.textContent = origErLabel;
            enableRoamBtn.disabled = false;
          }
        } else if (rSnap && rSnap.easytier_configured) {
          await runRoamingServiceAction('install', enableRoamBtn, '开启中...', origErLabel, $('antiRiskHint'));
          await refreshAll(true);
        } else {
          handleSafeJump('#popoverRouterCard');
          state.pairExpandedManual = true;
          var pairBox = $('pairDrawerCard');
          if (pairBox) pairBox.className = 'pair-box';
          var pairInput = $('pairCodeInput');
          if (pairInput) pairInput.focus();
          setHint($('pairHintText'), '请粘贴管理员提供的 cairn-roam:// 接入码或导入 .cairn 文件以开启异地护航', '');
        }
        return;
      }
      var repBtn = ev.target.closest('[data-ar-repair]');
      if (repBtn) {
        var ep = repBtn.getAttribute('data-ar-repair');
        var actId = repBtn.getAttribute('data-ar-action-id') || '';
        var alertId = repBtn.getAttribute('data-ar-alert-id') || '';
        if (!ep) return;
        repBtn.disabled = true;
        try {
          var rres = await apiJSON(ep, { method: 'POST' });
          if (rres.ok) {
            await refreshSecurityAndRepair();
            var curAlerts = (state.antiRiskSnap && Array.isArray(state.antiRiskSnap.alerts)) ? state.antiRiskSnap.alerts : [];
            var stillExists = alertId ? curAlerts.some(function (a) { return a && a.id === alertId; }) : (curAlerts.length > 0);
            if (!stillExists) {
              if (curAlerts.length === 0) {
                setHint($('localStatusHint'), '已修复，复检通过', 'ok');
              } else {
                setHint($('antiRiskHint'), '已修复，复检通过', 'ok');
              }
            } else if (actId === 'open_hosts_dir' || actId === 'open_net_panel' || ep === '/api/repair/open-hosts-dir' || ep === '/api/repair/open-net-panel') {
              setHint($('antiRiskHint'), '已打开系统窗口，处理完成后请点击「重新检测」复核', 'ok');
            } else {
              setHint($('antiRiskHint'), '已执行操作，但复检仍存在该异常，请按上方指引排查', 'warn');
            }
          } else {
            var hintKind = (rres.data && rres.data.cancelled) ? 'warn' : 'err';
            setHint($('antiRiskHint'), (rres.data && rres.data.error) || '修复失败', hintKind);
          }
        } catch (e) {
          setHint($('antiRiskHint'), '修复失败：' + e.message, 'err');
        } finally {
          repBtn.disabled = false;
        }
      }
    });
  }

  // 5-Pill Local Status Matrix interactions
  var localPillsWrap = $('localStatusPills');
  if (localPillsWrap) {
    localPillsWrap.addEventListener('click', function (ev) {
      var pillBtn = ev.target.closest('[data-status-key]');
      if (!pillBtn) return;
      var key = pillBtn.getAttribute('data-status-key');
      state.selectedStatusPill = (state.selectedStatusPill === key) ? '' : key;
      renderLocalStatusPills();
    });
  }

  var trustedAdaptersList = $('trustedAdaptersList');
  if (trustedAdaptersList) {
    trustedAdaptersList.addEventListener('click', async function (ev) {
      var btn = ev.target.closest('[data-untrust-adapter]');
      if (!btn) return;
      var adapterName = btn.getAttribute('data-untrust-adapter') || '';
      if (!adapterName) return;
      btn.disabled = true;
      btn.textContent = '恢复中...';
      try {
        var res = await apiJSON('/api/settings/trusted-adapters', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ action: 'remove', adapter: adapterName })
        });
        if (res.ok) {
          if (res.data && res.data.status) renderStatus(res.data.status);
          if (res.data && res.data.alerts) renderAntiRiskAlerts(res.data.alerts);
          await refreshSecurityAndRepair();
          setHint($('trustedAdaptersHint'), '已恢复对「' + adapterName + '」的冲突检测', 'ok');
          setTimeout(function () { setHint($('trustedAdaptersHint'), '', ''); }, 3000);
        } else {
          setHint($('trustedAdaptersHint'), (res.data && res.data.error) || '恢复检测失败', 'err');
        }
      } catch (e) {
        setHint($('trustedAdaptersHint'), '恢复检测失败：' + e.message, 'err');
      } finally {
        btn.disabled = false;
        btn.textContent = '恢复检测';
      }
    });
  }

  var localActionBar = $('localPillActionBar');
  if (localActionBar) {
    localActionBar.addEventListener('click', async function (ev) {
      var jumpBtn = ev.target.closest('[data-local-jump]');
      if (jumpBtn) {
        handleSafeJump(jumpBtn.getAttribute('data-local-jump'));
        return;
      }
      var localTrustBtn = ev.target.closest('[data-local-trust-adapters]');
      if (localTrustBtn) {
        var rawLocalAdapters = localTrustBtn.getAttribute('data-local-trust-adapters') || '[]';
        var ltaList = [];
        try { ltaList = JSON.parse(rawLocalAdapters); } catch (_) { ltaList = []; }
        if (!Array.isArray(ltaList) || ltaList.length === 0) return;
        localTrustBtn.disabled = true;
        try {
          var ltaRes = await apiJSON('/api/settings/trusted-adapters', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ action: 'add', adapters: ltaList })
          });
          if (ltaRes.ok) {
            if (ltaRes.data && ltaRes.data.status) renderStatus(ltaRes.data.status);
            if (ltaRes.data && ltaRes.data.alerts) renderAntiRiskAlerts(ltaRes.data.alerts);
            await refreshSecurityAndRepair();
            var ltaAlerts = (state.antiRiskSnap && Array.isArray(state.antiRiskSnap.alerts)) ? state.antiRiskSnap.alerts : [];
            var ltaStillHasVpn = ltaAlerts.some(function (a) { return a && a.id === 'local:vpn_tun'; });
            if (ltaStillHasVpn) {
              setHint($('localStatusHint'), '已加入信任名单，但该网卡当前正在接管公网默认路由，安全护栏已保持提醒', 'warn');
            } else {
              setHint($('localStatusHint'), '已信任该虚拟网卡，可在「设置 → 已信任的虚拟网卡」随时恢复检测', 'ok');
            }
          } else {
            setHint($('localStatusHint'), (ltaRes.data && ltaRes.data.error) || '操作失败', 'err');
          }
        } catch (e) {
          setHint($('localStatusHint'), '操作失败：' + e.message, 'err');
        } finally {
          localTrustBtn.disabled = false;
        }
        return;
      }
      var localRecheckBtn = ev.target.closest('[data-local-recheck]');
      if (localRecheckBtn) {
        var lrcAlertId = localRecheckBtn.getAttribute('data-local-alert-id') || '';
        localRecheckBtn.disabled = true;
        try {
          if (lrcAlertId === 'local:lan_mismatch') {
            await apiJSON('/api/roaming/status?refresh=1');
            await refreshAll(true);
          } else {
            await refreshSecurityAndRepair();
          }
          var lrcAlerts = (state.antiRiskSnap && Array.isArray(state.antiRiskSnap.alerts)) ? state.antiRiskSnap.alerts : [];
          var lrcStill = lrcAlertId && lrcAlerts.some(function (a) { return a && a.id === lrcAlertId; });
          if (!lrcStill) {
            setHint($('localStatusHint'), '已修复，复检通过', 'ok');
          } else {
            setHint($('localStatusHint'), '复检完成：该异常仍存在，请按指引处理', 'warn');
          }
        } catch (e) {
          setHint($('localStatusHint'), '复检失败：' + e.message, 'err');
        } finally {
          localRecheckBtn.disabled = false;
        }
        return;
      }
      var repBtn = ev.target.closest('[data-local-repair]');
      if (repBtn) {
        var ep = repBtn.getAttribute('data-local-repair');
        var localActId = repBtn.getAttribute('data-local-action') || '';
        var localAlertId = repBtn.getAttribute('data-local-alert-id') || '';
        if (!ep) return;
        repBtn.disabled = true;
        try {
          var rres = await apiJSON(ep, { method: 'POST' });
          if (rres.ok) {
            await refreshSecurityAndRepair();
            var lAlerts = (state.antiRiskSnap && Array.isArray(state.antiRiskSnap.alerts)) ? state.antiRiskSnap.alerts : [];
            var lStill = localAlertId ? lAlerts.some(function (a) { return a && a.id === localAlertId; }) : false;
            if (localActId === 'open_hosts_dir' || localActId === 'open_net_panel' || ep === '/api/repair/open-hosts-dir' || ep === '/api/repair/open-net-panel') {
              setHint($('localStatusHint'), '已打开系统窗口，处理完成后请点击「重新检测」复核', 'ok');
            } else if (localAlertId && !lStill) {
              setHint($('localStatusHint'), '已修复，复检通过', 'ok');
            } else if (localAlertId && lStill) {
              setHint($('localStatusHint'), '已执行操作，但复检仍存在该异常，请按上方指引排查', 'warn');
            } else {
              setHint($('localStatusHint'), (rres.data && (rres.data.message || rres.data.output)) || '已修复，复检通过', 'ok');
            }
          } else {
            var localHintKind = (rres.data && rres.data.cancelled) ? 'warn' : 'err';
            setHint($('localStatusHint'), (rres.data && rres.data.error) || '操作失败', localHintKind);
          }
        } catch (e) {
          setHint($('localStatusHint'), '操作失败：' + e.message, 'err');
        } finally {
          repBtn.disabled = false;
        }
      }
    });
  }

  function updateAIRoleBadge() {
    var badge = $('aiRoleBadge');
    if (!badge) return;
    if (!state.paired) {
      setPill(badge, '待配对', '');
      badge.title = '配对路由器后可使用 AI 诊断';
      return;
    }
    if (!state.canWrite) {
      setPill(badge, '只读诊断', 'warn');
      badge.title = '普通成员模式：仅支持只读 AI 诊断，路由器写操作已自动隐藏';
      return;
    }
    setPill(badge, '管理员', 'ok');
    badge.title = '管理员模式：支持白盒变更确认与快照撤回';
  }

  // ADR-017: Cross-chunk placeholder state machine preventing partial {{TOKEN}} leakage
  function createPlaceholderStreamFilter() {
    var pending = '';
    return {
      push: function (chunk) {
        if (!chunk) return '';
        var s = pending + String(chunk);
        pending = '';
        var out = '';
        var i = 0;
        while (i < s.length) {
          var idx = s.indexOf('{{', i);
          if (idx < 0) {
            if (s.charAt(s.length - 1) === '{') {
              out += s.slice(i, s.length - 1);
              pending = '{';
            } else {
              out += s.slice(i);
            }
            return out;
          }
          out += s.slice(i, idx);
          var closeIdx = s.indexOf('}}', idx + 2);
          if (closeIdx < 0) {
            var rem = s.slice(idx);
            if (rem.length <= 64 && rem.indexOf('\n') < 0) {
              pending = rem;
              return out;
            }
            out += rem;
            return out;
          }
          var token = s.slice(idx + 2, closeIdx).trim();
          if (/^[A-Z0-9_:-]{2,48}$/.test(token)) {
            out += '[已脱敏:' + token + ']';
          } else {
            out += s.slice(idx, closeIdx + 2);
          }
          i = closeIdx + 2;
        }
        return out;
      },
      flush: function () {
        var rem = pending;
        pending = '';
        if (rem && rem.indexOf('{{') === 0) {
          return '';
        }
        return rem;
      }
    };
  }

  // ADR-017: Whitelist-only safe Markdown renderer (zero raw HTML, blocks javascript: URLs)
  function renderSafeMarkdown(rawText) {
    var text = String(rawText || '').replace(/\r\n/g, '\n');
    if (!text) return '';
    var codeBlocks = [];
    var fencedRe = new RegExp('\\x60\\x60\\x60(?:[a-zA-Z0-9_-]+)?\\n?([\\s\\S]*?)\\x60\\x60\\x60', 'g');
    text = text.replace(fencedRe, function (_, body) {
      var id = '@@CB' + codeBlocks.length + '@@';
      codeBlocks.push('<pre><code>' + escHTML(body.replace(/\n$/, '')) + '</code></pre>');
      return id;
    });
    var escaped = escHTML(text);
    var inlineCodeRe = new RegExp('\\x60([^\\x60\\n]+)\\x60', 'g');
    escaped = escaped.replace(inlineCodeRe, '<code>$1</code>');
    escaped = escaped.replace(/\*\*([^*]+)\*\*/g, '<strong>$1</strong>');
    escaped = escaped.replace(/\*([^*\n]+)\*/g, '<em>$1</em>');
    escaped = escaped.replace(/\[([^\]]+)\]\((https?:\/\/[^\s)]+)\)/g, function (_, label, href) {
      return '<a href="' + href + '" target="_blank" rel="noopener noreferrer">' + label + '</a>';
    });

    var lines = escaped.split('\n');
    var htmlParts = [];
    var inList = false;
    for (var i = 0; i < lines.length; i++) {
      var ln = lines[i];
      var m = ln.match(/^\s*[-*]\s+(.+)$/);
      if (m) {
        if (!inList) {
          htmlParts.push('<ul>');
          inList = true;
        }
        htmlParts.push('<li>' + m[1] + '</li>');
      } else {
        if (inList) {
          htmlParts.push('</ul>');
          inList = false;
        }
        if (ln.trim() === '') {
          continue;
        }
        if (/^@@CB\d+@@$/.test(ln.trim())) {
          htmlParts.push(ln.trim());
        } else {
          htmlParts.push('<p>' + ln + '</p>');
        }
      }
    }
    if (inList) htmlParts.push('</ul>');
    var out = htmlParts.join('');
    for (var k = 0; k < codeBlocks.length; k++) {
      (function (blockHTML) {
        out = out.replace('@@CB' + k + '@@', function () { return blockHTML; });
      })(codeBlocks[k]);
    }
    return out;
  }

  function setAIStage(visible, text) {
    var bar = $('aiStageBar');
    var txt = $('aiStageText');
    if (!bar || !txt) return;
    if (visible) {
      txt.textContent = text || '正在分析...';
      bar.className = 'ai-stage-bar';
    } else {
      bar.className = 'ai-stage-bar hidden';
    }
  }

  function renderAIAttachments() {
    var strip = $('aiAttachStrip');
    var meta = $('aiAttachMeta');
    if (meta) {
      meta.textContent = state.aiAttachments.length + '/6 帧 · 内存态';
    }
    if (!strip) return;
    if (state.aiAttachments.length === 0) {
      strip.className = 'ai-attach-strip hidden';
      strip.innerHTML = '';
      return;
    }
    strip.className = 'ai-attach-strip';
    strip.innerHTML = state.aiAttachments.map(function (a, idx) {
      var tag = a.kind === 'video_frame' ? ('帧' + (idx + 1)) : '图';
      return '<div class="ai-attach-item" title="' + escHTML(a.label || '截图附件') + '">'
        + '<img src="' + escHTML(a.dataUrl) + '" alt="附件预览">'
        + '<span class="ai-attach-tag">' + tag + '</span>'
        + '<button type="button" class="ai-attach-rm" data-ai-rm-att="' + idx + '" aria-label="移除附件">×</button>'
        + '</div>';
    }).join('');
  }

  function addAIAttachment(kind, dataUrl, label) {
    if (!dataUrl || dataUrl.indexOf('data:image/') !== 0) return false;
    if (state.aiAttachments.length >= 6) {
      setHint($('aiDrawerHint'), '最多支持 6 张图片或视频关键帧', 'err');
      return false;
    }
    state.aiAttachments.push({ kind: kind, dataUrl: dataUrl, label: label || '截图' });
    renderAIAttachments();
    return true;
  }

  function compressImageFileToJPEG(file, maxW, quality) {
    return new Promise(function (resolve, reject) {
      var reader = new FileReader();
      reader.onerror = function () { reject(new Error('读取图片失败')); };
      reader.onload = function () {
        var img = new Image();
        img.onerror = function () { reject(new Error('解析图片失败')); };
        img.onload = function () {
          var w = img.naturalWidth || img.width || 1;
          var h = img.naturalHeight || img.height || 1;
          var limit = maxW || 1280;
          if (w > limit) {
            h = Math.max(1, Math.round(h * limit / w));
            w = limit;
          }
          var cvs = document.createElement('canvas');
          cvs.width = w;
          cvs.height = h;
          var ctx = cvs.getContext('2d');
          ctx.drawImage(img, 0, 0, w, h);
          try {
            resolve(cvs.toDataURL('image/jpeg', quality || 0.75));
          } catch (e) {
            reject(e);
          }
        };
        img.src = String(reader.result || '');
      };
      reader.readAsDataURL(file);
    });
  }

  // ADR-017: Extract 4~6 keyframes from short screen recordings on client side; never upload raw video
  function extractVideoKeyframes(file, maxFrames) {
    return new Promise(function (resolve, reject) {
      var objUrl = URL.createObjectURL(file);
      var video = document.createElement('video');
      video.muted = true;
      video.playsInline = true;
      video.preload = 'auto';
      var cleanup = function () {
        try { URL.revokeObjectURL(objUrl); } catch (_) {}
      };
      video.onerror = function () {
        cleanup();
        reject(new Error('无法解析该视频文件，请确认是常见 MP4/WebM 录屏'));
      };
      video.onloadedmetadata = async function () {
        try {
          var dur = isFinite(video.duration) && video.duration > 0 ? video.duration : 1;
          var count = Math.min(Math.max(4, Math.min(6, Math.round(dur))), maxFrames || 6);
          if (count < 1) count = 1;
          var frames = [];
          var vw = video.videoWidth || 1280;
          var vh = video.videoHeight || 720;
          var tw = vw > 1024 ? 1024 : vw;
          var th = Math.max(1, Math.round(vh * tw / vw));
          var cvs = document.createElement('canvas');
          cvs.width = tw;
          cvs.height = th;
          var ctx = cvs.getContext('2d');
          for (var i = 0; i < count; i++) {
            var ts = count === 1 ? 0 : Math.min(Math.max(0.05, (dur * (i + 0.5)) / count), Math.max(0.05, dur - 0.05));
            await new Promise(function (resSeek) {
              var done = false;
              var finish = function () { if (!done) { done = true; resSeek(); } };
              video.onseeked = finish;
              setTimeout(finish, 1200);
              try { video.currentTime = ts; } catch (_) { finish(); }
            });
            ctx.drawImage(video, 0, 0, tw, th);
            frames.push(cvs.toDataURL('image/jpeg', 0.72));
          }
          cleanup();
          resolve(frames);
        } catch (err) {
          cleanup();
          reject(err);
        }
      };
      video.src = objUrl;
    });
  }

  async function handleIncomingMediaFiles(fileList) {
    if (!fileList || fileList.length === 0) return;
    setHint($('aiDrawerHint'), '正在内存中预处理图片/视频关键帧...', '');
    for (var i = 0; i < fileList.length; i++) {
      var f = fileList[i];
      if (!f) continue;
      var rem = 6 - state.aiAttachments.length;
      if (rem <= 0) {
        setHint($('aiDrawerHint'), '已达到 6 帧上限', 'err');
        break;
      }
      if (f.type && f.type.indexOf('video/') === 0) {
        try {
          var frames = await extractVideoKeyframes(f, Math.min(6, rem));
          for (var k = 0; k < frames.length; k++) {
            addAIAttachment('video_frame', frames[k], (f.name || '录屏') + ' 第' + (k + 1) + '帧');
          }
          setHint($('aiDrawerHint'), '已从录屏抽取 ' + frames.length + ' 帧关键画面（原视频未上传）', 'ok');
        } catch (e) {
          setHint($('aiDrawerHint'), '录屏抽帧失败：' + e.message, 'err');
        }
      } else if (f.type && f.type.indexOf('image/') === 0) {
        try {
          var dataUrl = await compressImageFileToJPEG(f, 1280, 0.75);
          addAIAttachment('image', dataUrl, f.name || '图片');
          setHint($('aiDrawerHint'), '图片已压缩并载入内存', 'ok');
        } catch (e) {
          setHint($('aiDrawerHint'), '图片处理失败：' + e.message, 'err');
        }
      } else {
        setHint($('aiDrawerHint'), '仅支持图片或短录屏视频文件', 'err');
      }
    }
  }

  function renderReceiptCardHTML(rec) {
    if (!rec || typeof rec !== 'object') return '';
    var menuPath = rec.menu_path || rec.menuPath || rec.title || '白盒配置变更';
    var beforeVal = rec.before_value != null ? String(rec.before_value) : (rec.before != null ? String(rec.before) : '');
    var afterVal = rec.after_value != null ? String(rec.after_value) : (rec.after != null ? String(rec.after) : '');
    var planID = rec.plan_id || rec.planId || '';
    var snapshotID = rec.snapshot_id || rec.snapshotId || '';
    var jumpUrl = rec.jump_url || rec.jumpUrl || '';
    if (!jumpUrl && state.routerUrl && rec.tab) {
      jumpUrl = state.routerUrl + '/#' + encodeURIComponent(rec.tab) + (rec.sub ? ('/' + encodeURIComponent(rec.sub)) : '');
    }
    var diffHTML = (beforeVal || afterVal)
      ? '<div class="ai-receipt-diff">' + escHTML(beforeVal || '(空)') + ' → ' + escHTML(afterVal || '(空)') + '</div>'
      : '';
    var actions = [];
    if (jumpUrl && /^https?:\/\//i.test(jumpUrl)) {
      actions.push('<button type="button" class="btn btn-xs" data-ai-jump="' + escHTML(jumpUrl) + '">前往查看该配置 ↗</button>');
    }
    if (state.canWrite) {
      if (planID && !rec._confirmed) {
        actions.push('<button type="button" class="btn btn-xs btn-primary" data-ai-confirm-plan="' + escHTML(planID) + '">确认执行</button>');
      }
      if (snapshotID && !rec._rolledBack) {
        actions.push('<button type="button" class="btn btn-xs btn-warn" data-ai-rollback="' + escHTML(snapshotID) + '">撤回本次修改</button>');
      }
    } else if (planID || snapshotID) {
      actions.push('<span class="rl-meta">普通成员只读模式：写操作已隐藏</span>');
    }
    return '<div class="ai-receipt-card">'
      + '<div class="ai-receipt-head">'
      + '<span class="ai-receipt-path">' + escHTML(menuPath) + '</span>'
      + '<span class="pill ' + (rec._rolledBack ? '' : (rec._confirmed || snapshotID ? 'ok' : 'warn')) + '">'
      + (rec._rolledBack ? '已撤回' : (rec._confirmed ? '已执行' : (planID ? '待确认' : '变更回执')))
      + '</span>'
      + '</div>'
      + diffHTML
      + (actions.length ? '<div class="ai-receipt-actions">' + actions.join('') + '</div>' : '')
      + '</div>';
  }

  function classifyAIErrorMeta(status, errData, errMsg, headerSource) {
    var msg = String(errMsg || '');
    var bodySrc = String((errData && (errData.source || errData.error_source)) || '').trim().toLowerCase();
    var hdrSrc = String(headerSource || '').trim().toLowerCase();
    var isLocalEngine = false;
    if (bodySrc === 'local_engine' || bodySrc === 'local_cli') {
      isLocalEngine = true;
    } else if (bodySrc === 'router_ai' || hdrSrc === 'router_ai') {
      isLocalEngine = false;
    } else if (hdrSrc === 'local_engine' || hdrSrc === 'local_cli') {
      isLocalEngine = true;
    } else {
      isLocalEngine = /本机算力|本机\s*ai\s*引擎|cli\s*引擎|local_engine|local_cli/i.test(msg);
    }
    var source = isLocalEngine ? 'local_engine' : 'router_ai';
    var sourceLabel = isLocalEngine ? '来源：本机算力引擎' : '来源：路由器 AI 服务';
    var isRateOrModelErr = status === 429
      || status === 503
      || status === 402
      || /429|限流|频率限制|速率限制|额度|配额|quota|rate[\s_-]?limit|模型不可用|model.*unavailable|overloaded|冷却/i.test(msg);
    return {
      source: source,
      sourceLabel: sourceLabel,
      status: status || 0,
      isRateOrModelErr: isRateOrModelErr
    };
  }

  function renderAIErrorMetaHTML(meta) {
    if (!meta || typeof meta !== 'object') return '';
    var srcLabel = meta.sourceLabel || '来源：路由器 AI 服务';
    var statusBadge = meta.status === 429 ? '<span class="pill warn">HTTP 429 限流</span>' : '';
    var actionHTML = '';
    if (meta.source === 'local_engine') {
      actionHTML = '<div class="ai-error-actions"><button type="button" class="btn btn-xs btn-primary" data-ai-open-local-engines="1">查看本机 AI 引擎状态</button></div>';
    } else if (meta.isRateOrModelErr) {
      var isAdmin = Boolean(state.paired && state.canWrite && state.role !== 'member');
      if (isAdmin) {
        actionHTML = '<div class="ai-error-actions"><button type="button" class="btn btn-xs btn-primary" data-ai-open-router-hash="#plugins/ai-service">前往路由器切换模型 / 查算力源 ↗</button></div>';
      } else {
        actionHTML = '<div class="ai-error-readonly-tip">请联系管理员在路由器后台切换备用模型</div>';
      }
    }
    return '<div class="ai-error-meta" data-ai-error-source="' + escHTML(meta.source || 'router_ai') + '">'
      + '<div class="ai-error-source-row">'
      + '<span class="pill warn">' + escHTML(srcLabel) + '</span>'
      + statusBadge
      + '</div>'
      + actionHTML
      + '</div>';
  }

  function renderAIMessages() {
    var list = $('aiMessagesList');
    if (!list) return;
    if (state.aiMessages.length === 0) {
      list.innerHTML = '<div class="ai-empty" id="aiEmptyState">'
        + '<div class="ai-empty-title">联动路由器 AI 助手</div>'
        + '<div class="router-sub">支持文字提问、一键桌面截屏、Ctrl+V 粘贴截图或拖入短录屏（端侧自动抽帧，零落盘）。</div>'
        + '</div>';
      return;
    }
    list.innerHTML = state.aiMessages.map(function (m) {
      var thumbs = '';
      if (Array.isArray(m.thumbs) && m.thumbs.length > 0) {
        thumbs = '<div class="ai-msg-thumbs">' + m.thumbs.map(function (src) {
          return '<img class="ai-msg-thumb" src="' + escHTML(src) + '" alt="附件">';
        }).join('') + '</div>';
      }
      var receiptsHTML = '';
      if (Array.isArray(m.receipts) && m.receipts.length > 0) {
        receiptsHTML = m.receipts.map(renderReceiptCardHTML).join('');
      }
      var errMetaHTML = m.errorMeta ? renderAIErrorMetaHTML(m.errorMeta) : '';
      var contentHTML = m.role === 'user'
        ? '<p>' + escHTML(m.content || '').replace(/\n/g, '<br>') + '</p>'
        : (m.content ? renderSafeMarkdown(m.content) : '<p class="router-sub">正在思考...</p>');
      return '<div class="ai-msg ' + escHTML(m.role) + '">'
        + '<div class="ai-bubble">' + contentHTML + thumbs + '</div>'
        + errMetaHTML
        + receiptsHTML
        + '</div>';
    }).join('');
    list.scrollTop = list.scrollHeight;
  }

  function openAIDrawer(prefillText) {
    var drawer = $('aiDiagDrawer');
    if (!drawer) return;
    state.aiOpen = true;
    drawer.className = 'ai-drawer';
    updateAIRoleBadge();
    renderAIAttachments();
    renderAIMessages();
    var input = $('aiPromptInput');
    if (input) {
      if (prefillText) {
        input.value = prefillText;
      }
      input.focus();
    }
  }

  function closeAIDrawer() {
    var drawer = $('aiDiagDrawer');
    if (!drawer) return;
    state.aiOpen = false;
    drawer.className = 'ai-drawer hidden';
  }

  async function sendAIChatMessage() {
    if (state.aiSending) return;
    var input = $('aiPromptInput');
    var prompt = input ? input.value.trim() : '';
    if (!prompt && state.aiAttachments.length === 0) {
      setHint($('aiDrawerHint'), '请输入问题或添加截图后再发送', 'err');
      return;
    }
    if (!state.paired) {
      setHint($('aiDrawerHint'), '请先配对路由器后再使用 AI 诊断', 'err');
      return;
    }

    var images = [];
    var videoFrames = [];
    var thumbs = [];
    for (var i = 0; i < state.aiAttachments.length; i++) {
      var att = state.aiAttachments[i];
      thumbs.push(att.dataUrl);
      if (att.kind === 'video_frame') {
        videoFrames.push(att.dataUrl);
      } else {
        images.push(att.dataUrl);
      }
    }

    state.aiMessages.push({
      role: 'user',
      content: prompt || '请帮我分析这张截图中的网络或配置问题',
      thumbs: thumbs
    });
    var assistantMsg = { role: 'assistant', content: '', receipts: [] };
    state.aiMessages.push(assistantMsg);

    if (input) input.value = '';
    state.aiAttachments = [];
    renderAIAttachments();
    renderAIMessages();

    state.aiSending = true;
    var sendBtn = $('btnAISend');
    if (sendBtn) {
      sendBtn.disabled = true;
      sendBtn.textContent = '诊断中...';
    }
    setHint($('aiDrawerHint'), '', '');
    setAIStage(true, '正在连接 AI 助手...');

    var payload = {
      message: prompt || '请帮我分析这张截图中的网络或配置问题',
      stream: true,
      read_only: !state.canWrite
    };
    if (images.length > 0) payload.images = images;
    if (videoFrames.length > 0) payload.video_frames = videoFrames;

    var filter = createPlaceholderStreamFilter();
    var attachReceipt = function (obj) {
      if (!obj || typeof obj !== 'object') return;
      if (Array.isArray(obj)) {
        for (var j = 0; j < obj.length; j++) attachReceipt(obj[j]);
        return;
      }
      assistantMsg.receipts.push(obj);
    };

    try {
      var resp = await fetch('/api/ai/chat', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(payload)
      });

      var ct = String(resp.headers.get('content-type') || '').toLowerCase();
      if (!resp.ok) {
        var errData = {};
        try { errData = await resp.json(); } catch (_) {}
        var errMsg = (errData && (errData.error || errData.message)) || (resp.status === 403 ? '当前为普通成员（只读）模式，无权执行该操作' : ('请求失败 HTTP ' + resp.status));
        var headerSrc = resp.headers && resp.headers.get ? resp.headers.get('X-Cairn-AI-Source') : '';
        assistantMsg.errorMeta = classifyAIErrorMeta(resp.status, errData, errMsg, headerSrc);
        assistantMsg.content = '诊断请求失败：' + errMsg;
        setHint($('aiDrawerHint'), assistantMsg.errorMeta.sourceLabel + ' · ' + errMsg, 'err');
      } else if (ct.indexOf('text/event-stream') >= 0 && resp.body && resp.body.getReader) {
        setAIStage(true, '正在分析...');
        var reader = resp.body.getReader();
        var decoder = new TextDecoder('utf-8');
        var sseBuf = '';
        var curEvent = '';

        var handleSSEData = function (evName, dataStr) {
          if (!dataStr || dataStr === '[DONE]') return;
          var parsed = null;
          try { parsed = JSON.parse(dataStr); } catch (_) {}
          if (!parsed) {
            assistantMsg.content += filter.push(dataStr);
            renderAIMessages();
            return;
          }
          var ev = String(evName || parsed.type || parsed.event || '').toLowerCase();
          if (ev === 'error' || (parsed.ok === false && (parsed.error || parsed.message))) {
            var sseErrMsg = parsed.error || parsed.message || 'AI 服务调用失败';
            assistantMsg.errorMeta = classifyAIErrorMeta(Number(parsed.status || parsed.http_status || 0), parsed, sseErrMsg, '');
            assistantMsg.content = '诊断请求失败：' + sseErrMsg;
            setHint($('aiDrawerHint'), assistantMsg.errorMeta.sourceLabel + ' · ' + sseErrMsg, 'err');
            renderAIMessages();
            return;
          }
          if (ev === 'stage' || ev === 'status' || ev === 'thinking') {
            setAIStage(true, parsed.message || parsed.stage || parsed.text || '正在分析...');
            return;
          }
          if (ev === 'plan' || ev === 'action_plan' || ev === 'receipt' || ev === 'whitebox_receipt') {
            attachReceipt(parsed.receipt || parsed.plan || parsed);
            renderAIMessages();
            return;
          }
          if (parsed.receipt) attachReceipt(parsed.receipt);
          if (parsed.receipts) attachReceipt(parsed.receipts);
          if (parsed.plan) attachReceipt(parsed.plan);
          var delta = parsed.delta || parsed.chunk || parsed.token || parsed.content || parsed.text || '';
          if (delta) {
            setAIStage(true, '生成回复...');
            assistantMsg.content += filter.push(delta);
            renderAIMessages();
          }
        };

        while (true) {
          var rd = await reader.read();
          if (rd.done) break;
          sseBuf += decoder.decode(rd.value, { stream: true });
          var lines = sseBuf.split('\n');
          sseBuf = lines.pop() || '';
          for (var li = 0; li < lines.length; li++) {
            var line = lines[li].replace(/\r$/, '');
            if (line === '') {
              curEvent = '';
            } else if (line.indexOf('event:') === 0) {
              curEvent = line.slice(6).trim();
            } else if (line.indexOf('data:') === 0) {
              handleSSEData(curEvent, line.slice(5).trim());
            }
          }
        }
        sseBuf += decoder.decode();
        if (sseBuf) {
          var remLines = sseBuf.split('\n');
          for (var ri = 0; ri < remLines.length; ri++) {
            var rLine = remLines[ri].replace(/\r$/, '');
            if (rLine === '') {
              curEvent = '';
            } else if (rLine.indexOf('event:') === 0) {
              curEvent = rLine.slice(6).trim();
            } else if (rLine.indexOf('data:') === 0) {
              handleSSEData(curEvent, rLine.slice(5).trim());
            }
          }
        }
        var tail = filter.flush();
        if (tail) assistantMsg.content += tail;
        if (!assistantMsg.content && assistantMsg.receipts.length === 0) {
          assistantMsg.content = 'AI 助手已返回空内容，请重试。';
        }
      } else {
        var jsonData = {};
        try { jsonData = await resp.json(); } catch (_) {}
        var replyText = jsonData.reply || jsonData.content || jsonData.answer || jsonData.message || '';
        assistantMsg.content = filter.push(replyText) + filter.flush();
        if (jsonData.receipt) attachReceipt(jsonData.receipt);
        if (jsonData.receipts) attachReceipt(jsonData.receipts);
        if (jsonData.plan) attachReceipt(jsonData.plan);
      }
      renderAIMessages();
    } catch (e) {
      assistantMsg.content = '请求异常：' + e.message;
      renderAIMessages();
      setHint($('aiDrawerHint'), 'AI 诊断连接中断：' + e.message, 'err');
    } finally {
      state.aiSending = false;
      setAIStage(false, '');
      if (sendBtn) {
        sendBtn.disabled = false;
        sendBtn.textContent = '发送';
      }
    }
  }

  function renderFullDiagResult(d) {
    var box = $('doctorResultBox');
    if (!box) return;
    state.lastFullDiagReport = d;
    if (d && d.router_latency_ms > 0) {
      state.lastDoctorLatencyMs = d.router_latency_ms;
      updateHeaderConnTooltip();
    } else if (d && d.router_network && d.router_network.router_latency_ms > 0) {
      state.lastDoctorLatencyMs = d.router_network.router_latency_ms;
      updateHeaderConnTooltip();
    }
    var issues = Array.isArray(d && d.issues) ? d.issues : [];
    var overall = String((d && d.overall_status) || (issues.length === 0 ? 'ok' : 'warn')).toLowerCase();
    var okStatus = overall === 'ok' || overall === 'healthy';
    var latency = (d && d.router_latency_ms) || (d && d.router_network && d.router_network.router_latency_ms) || 0;
    var latencyTxt = latency > 0 ? (' · 路由延迟 ' + latency + 'ms') : '';
    var diagCode = (d && d.router_diag_code) ? String(d.router_diag_code) : '';
    var isMember = state.paired && !state.canWrite;
    var summary = (d && d.summary) ? String(d.summary) : (okStatus ? '路由连通、本机 DNS、系统代理与第三方软件检测均正常。' : ('检出 ' + issues.length + ' 项待关注问题。'));

    var issueItemsHTML = '';
    if (issues.length > 0) {
      issueItemsHTML = '<ul class="doctor-issue-list">' + issues.map(function (it) {
        if (typeof it === 'string') return '<li>' + escHTML(it) + '</li>';
        return '<li><strong>' + escHTML(it.title || '') + '</strong>：' + escHTML(it.detail || '') + '</li>';
      }).join('') + '</ul>';
    }

    var memberRouterNoticeHTML = '';
    if (!okStatus && isMember) {
      memberRouterNoticeHTML = '<div class="member-route-notice" style="margin-top:6px"><span class="brand-dot warn"></span><span class="member-route-notice-text">路由器线路波动，已自动通知管理员处理</span></div>';
      var now = Date.now();
      if (now - state.memberNotifySentAt > 5 * 60 * 1000) {
        state.memberNotifySentAt = now;
        apiJSON('/api/diag/notify-admin', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ summary: summary, category: 'route_fluctuation' })
        }).catch(function () {});
      }
    }

    box.className = 'doctor-result-box';
    box.innerHTML = '<div class="doctor-result-head">'
      + '<span class="pill ' + (okStatus ? 'ok' : (overall === 'err' ? 'err' : 'warn')) + '">' + (okStatus ? '全链路体检通过' : ('发现 ' + issues.length + ' 项异常')) + '</span>'
      + (!isMember && diagCode ? '<span class="diag-code-badge" title="路由器脱敏诊断码">' + escHTML(diagCode) + '</span>' : '')
      + '<span class="rl-meta">刚刚检测' + escHTML(latencyTxt) + '</span>'
      + '</div>'
      + '<div class="router-sub" style="margin-top:4px">' + escHTML(summary) + '</div>'
      + issueItemsHTML
      + memberRouterNoticeHTML
      + '<div id="autoFixResultArea"></div>'
      + '<div class="doctor-actions-row">'
      + (!okStatus ? '<button type="button" class="btn btn-xs btn-primary" id="btnDiagAutoFix">一键自动修复并复测</button>' : '')
      + '<button type="button" class="btn btn-xs" id="btnCopyDiagReport">复制脱敏报告</button>'
      + '<button type="button" class="btn btn-xs' + (okStatus ? ' btn-primary' : '') + '" id="btnSendDiagToAI">发给 AI 诊断</button>'
      + '</div>';
  }

  var runDoctorBtn = $('btnRunDoctor');
  if (runDoctorBtn) {
    runDoctorBtn.addEventListener('click', async function () {
      var btn = this;
      btn.disabled = true;
      btn.textContent = '体检中...';
      setHint($('localStatusHint'), '正在执行 3 秒全链路体检（本机冲突 + 内网指纹 + 路由器摘要）...', '');
      try {
        var res = await apiJSON('/api/diag/full-report');
        var d = res.data || {};
        if (!res.ok || !d.overall_status) {
          var fallback = await apiJSON('/api/doctor');
          d = fallback.data || {};
        }
        renderFullDiagResult(d);
        var issues = Array.isArray(d.issues) ? d.issues : [];
        var okStatus = issues.length === 0 && (!d.overall_status || d.overall_status === 'ok' || d.overall_status === 'healthy');
        setHint($('localStatusHint'), okStatus ? '全链路体检通过' : ('体检发现 ' + issues.length + ' 项需关注问题'), okStatus ? 'ok' : '');
        await refreshSecurityAndRepair();
      } catch (e) {
        setHint($('localStatusHint'), '体检失败：' + e.message, 'err');
      } finally {
        btn.disabled = false;
        btn.textContent = '一键本机体检';
      }
    });
  }

  var doctorBox = $('doctorResultBox');
  if (doctorBox) {
    doctorBox.addEventListener('click', async function (ev) {
      var fixBtn = ev.target.closest('#btnDiagAutoFix');
      if (fixBtn && !state.autoFixBusy) {
        state.autoFixBusy = true;
        fixBtn.disabled = true;
        fixBtn.textContent = '正在修复并复测...';
        try {
          var fRes = await apiJSON('/api/diag/auto-fix', { method: 'POST' });
          var fd = fRes.data || {};
          var area = $('autoFixResultArea');
          if (area) {
            var guides = Array.isArray(fd.third_party_guides) ? fd.third_party_guides : [];
            var guidesHTML = guides.length > 0
              ? '<ul class="doctor-issue-list">' + guides.map(function (g) { return '<li>' + escHTML(g) + '</li>'; }).join('') + '</ul>'
              : '';
            area.innerHTML = '<div class="autofix-result-card">'
              + '<div><strong>' + escHTML(fd.message || '自动修复与复测已完成') + '</strong></div>'
              + '<div class="rl-meta" style="margin-top:3px">修复前异常 ' + ((fd.before && fd.before.total_issues) || 0) + ' 项 → 修复后剩余 ' + ((fd.after && fd.after.total_issues) || 0) + ' 项</div>'
              + guidesHTML
              + '</div>';
          }
          setHint($('localStatusHint'), fd.message || '已完成自动修复并复测', fd.remaining_count === 0 ? 'ok' : '');
          await refreshSecurityAndRepair();
        } catch (e) {
          setHint($('localStatusHint'), '自动修复失败：' + e.message, 'err');
        } finally {
          state.autoFixBusy = false;
          fixBtn.disabled = false;
          fixBtn.textContent = '一键自动修复并复测';
        }
        return;
      }
      if (ev.target.closest('#btnCopyDiagReport')) {
        var txt = (state.lastFullDiagReport && state.lastFullDiagReport.report_text) || '';
        if (!txt && state.lastFullDiagReport) {
          txt = JSON.stringify(state.lastFullDiagReport, null, 2);
        }
        if (!txt) return;
        try {
          await navigator.clipboard.writeText(txt);
          setHint($('localStatusHint'), '已复制脱敏诊断报告到剪贴板', 'ok');
        } catch (_) {
          setHint($('localStatusHint'), '剪贴板写入受限，请手动复制', 'err');
        }
        return;
      }
      if (ev.target.closest('#btnSendDiagToAI')) {
        var rep = (state.lastFullDiagReport && state.lastFullDiagReport.report_text) || '';
        var code = (state.lastFullDiagReport && state.lastFullDiagReport.router_diag_code) || '';
        var promptText = '请帮我分析这份全链路脱敏体检报告' + (code ? ('（诊断码 ' + code + '）') : '') + '并给出排查建议：\n' + rep.slice(0, 2200);
        openAIDrawer(promptText);
      }
    });
  }

  var openAIBtn = $('btnOpenAIDrawer');
  if (openAIBtn) {
    openAIBtn.addEventListener('click', function () { openAIDrawer(''); });
  }
  function formatJointDiagTimestamp(d) {
    function pad2(n) { return (n < 10 ? '0' : '') + n; }
    return d.getFullYear()
      + pad2(d.getMonth() + 1)
      + pad2(d.getDate())
      + '-'
      + pad2(d.getHours())
      + pad2(d.getMinutes())
      + pad2(d.getSeconds());
  }
  async function exportJointDiagBundle(btn, hintEl, idleLabel) {
    if (!btn) return;
    btn.disabled = true;
    btn.textContent = '正在导出联合排障包...';
    setHint(hintEl, '正在采集电脑与路由器脱敏诊断信息...', '');
    try {
      var resp = await fetch('/api/joint-diag', { cache: 'no-store' });
      var rawText = await resp.text();
      if (!resp.ok) {
        throw new Error('HTTP ' + resp.status);
      }
      var parsed = null;
      try { parsed = JSON.parse(rawText); } catch (_) { parsed = null; }
      if (!parsed || !parsed.format) {
        throw new Error('诊断包格式异常');
      }
      var fileName = 'cairn-joint-diag-' + formatJointDiagTimestamp(new Date()) + '.json';
      var blob = new Blob([rawText], { type: 'application/json;charset=utf-8' });
      var dlUrl = URL.createObjectURL(blob);
      var a = document.createElement('a');
      a.href = dlUrl;
      a.download = fileName;
      document.body.appendChild(a);
      a.click();
      document.body.removeChild(a);
      setTimeout(function () { URL.revokeObjectURL(dlUrl); }, 1000);
      if (parsed && parsed.router_error) {
        setHint(hintEl, '已导出本机排障包（路由器暂不可达，已脱敏，可直接发给客服排查）', 'ok');
      } else {
        setHint(hintEl, '已导出联合排障包（已脱敏，可直接发给客服排查）', 'ok');
      }
    } catch (e) {
      setHint(hintEl, '导出联合排障包失败：' + (e && e.message ? e.message : '未知错误'), 'err');
    } finally {
      btn.disabled = false;
      btn.textContent = idleLabel;
    }
  }
  var exportJointDiagBtn = $('btnExportJointDiag');
  if (exportJointDiagBtn) {
    exportJointDiagBtn.addEventListener('click', function () {
      exportJointDiagBundle(this, $('localStatusHint'), '导出联合排障包（电脑+路由器）');
    });
  }
  var antiBanInspectBtn = $('btnAntiBanInspect');
  if (antiBanInspectBtn) {
    antiBanInspectBtn.addEventListener('click', function () {
      var alerts = (state.antiRiskSnap && Array.isArray(state.antiRiskSnap.alerts)) ? state.antiRiskSnap.alerts : [];
      if (alerts.length > 0) {
        openRiskDrawer();
        return;
      }
      setActiveTab('overview', true);
      var statusCard = $('popoverLocalStatusCard');
      if (statusCard && statusCard.scrollIntoView) {
        statusCard.scrollIntoView({ behavior: 'smooth', block: 'start' });
      }
    });
  }
  var antiBanJointDiagBtn = $('btnAntiBanJointDiag');
  if (antiBanJointDiagBtn) {
    antiBanJointDiagBtn.addEventListener('click', function () {
      exportJointDiagBundle(this, $('antiBanGuardHint'), '导出联合排障包');
    });
  }
  var antiBanSnoozeBtn = $('btnAntiBanSnooze');
  if (antiBanSnoozeBtn) {
    antiBanSnoozeBtn.addEventListener('click', async function () {
      var btn = this;
      btn.disabled = true;
      setHint($('antiBanGuardHint'), '正在暂缓提醒 30 分钟...', '');
      try {
        var res = await apiJSON('/api/antiban/snooze', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ minutes: 30 })
        });
        if (!res.ok) {
          setHint($('antiBanGuardHint'), (res.data && res.data.error) || '暂缓失败，请重试', 'err');
          return;
        }
        renderAntiBanGuard((res.data && res.data.antiban_guard) || { active: false, snoozed: true, risk_level: 'ok' });
      } catch (e) {
        setHint($('antiBanGuardHint'), '暂缓失败：' + (e && e.message ? e.message : '网络异常'), 'err');
      } finally {
        btn.disabled = false;
      }
    });
  }
  var closeAIBtn = $('btnCloseAIDrawer');
  if (closeAIBtn) {
    closeAIBtn.addEventListener('click', closeAIDrawer);
  }
  var clearAIBtn = $('btnAIClearChat');
  if (clearAIBtn) {
    clearAIBtn.addEventListener('click', function () {
      state.aiMessages = [];
      state.aiAttachments = [];
      renderAIAttachments();
      renderAIMessages();
      setHint($('aiDrawerHint'), '', '');
    });
  }
  var sendAIBtn = $('btnAISend');
  if (sendAIBtn) {
    sendAIBtn.addEventListener('click', sendAIChatMessage);
  }
  var aiPromptInput = $('aiPromptInput');
  if (aiPromptInput) {
    aiPromptInput.addEventListener('keydown', function (ev) {
      if (ev.key === 'Enter' && !ev.shiftKey) {
        ev.preventDefault();
        sendAIChatMessage();
      }
    });
    aiPromptInput.addEventListener('paste', function (ev) {
      var items = ev.clipboardData && ev.clipboardData.items;
      if (!items) return;
      var files = [];
      for (var i = 0; i < items.length; i++) {
        if (items[i].kind === 'file') {
          var f = items[i].getAsFile();
          if (f) files.push(f);
        }
      }
      if (files.length > 0) {
        ev.preventDefault();
        handleIncomingMediaFiles(files);
      }
    });
  }
  var aiCapBtn = $('btnAICaptureScreen');
  if (aiCapBtn) {
    aiCapBtn.addEventListener('click', async function () {
      var btn = this;
      btn.disabled = true;
      btn.textContent = '截屏中...';
      try {
        var res = await apiJSON('/api/ai/capture-screen', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ mode: 'screen' })
        });
        if (res.ok && res.data && res.data.data_url) {
          addAIAttachment('image', res.data.data_url, '桌面截屏 (' + (res.data.width || '') + 'x' + (res.data.height || '') + ')');
          setHint($('aiDrawerHint'), '已截取当前桌面画面（纯内存态，未落盘）', 'ok');
        } else {
          setHint($('aiDrawerHint'), (res.data && res.data.error) || '桌面截屏失败', 'err');
        }
      } catch (e) {
        setHint($('aiDrawerHint'), '截屏失败：' + e.message, 'err');
      } finally {
        btn.disabled = false;
        btn.textContent = '截屏';
      }
    });
  }
  var aiPickBtn = $('btnAIPickMedia');
  var aiMediaInput = $('aiMediaInput');
  if (aiPickBtn && aiMediaInput) {
    aiPickBtn.addEventListener('click', function () { aiMediaInput.click(); });
    aiMediaInput.addEventListener('change', function () {
      if (this.files && this.files.length > 0) {
        handleIncomingMediaFiles(this.files);
        this.value = '';
      }
    });
  }
  var aiComposer = $('aiComposerBox');
  if (aiComposer) {
    aiComposer.addEventListener('dragover', function (ev) {
      ev.preventDefault();
      aiComposer.classList.add('dragover');
    });
    aiComposer.addEventListener('dragleave', function () {
      aiComposer.classList.remove('dragover');
    });
    aiComposer.addEventListener('drop', function (ev) {
      ev.preventDefault();
      aiComposer.classList.remove('dragover');
      if (ev.dataTransfer && ev.dataTransfer.files && ev.dataTransfer.files.length > 0) {
        handleIncomingMediaFiles(ev.dataTransfer.files);
      }
    });
  }
  var aiAttachStrip = $('aiAttachStrip');
  if (aiAttachStrip) {
    aiAttachStrip.addEventListener('click', function (ev) {
      var rm = ev.target.closest('[data-ai-rm-att]');
      if (!rm) return;
      var idx = parseInt(rm.getAttribute('data-ai-rm-att'), 10);
      if (!isNaN(idx) && idx >= 0 && idx < state.aiAttachments.length) {
        state.aiAttachments.splice(idx, 1);
        renderAIAttachments();
      }
    });
  }
  var aiMessagesList = $('aiMessagesList');
  if (aiMessagesList) {
    aiMessagesList.addEventListener('click', async function (ev) {
      var jumpBtn = ev.target.closest('[data-ai-jump]');
      if (jumpBtn) {
        handleSafeJump(jumpBtn.getAttribute('data-ai-jump'));
        return;
      }
      var openLocalEngBtn = ev.target.closest('[data-ai-open-local-engines]');
      if (openLocalEngBtn) {
        closeAIDrawer();
        setActiveTab('ai', true);
        var hubCard = $('popoverAIShareHubCard');
        if (hubCard && hubCard.scrollIntoView) {
          hubCard.scrollIntoView({ behavior: 'smooth', block: 'start' });
        }
        return;
      }
      var openRouterHashBtn = ev.target.closest('[data-ai-open-router-hash]');
      if (openRouterHashBtn) {
        var targetHash = openRouterHashBtn.getAttribute('data-ai-open-router-hash') || '#plugins/ai-service';
        openRouterHashBtn.disabled = true;
        try {
          var openRes = await apiJSON('/api/router/open-admin', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ hash: targetHash })
          });
          if (openRes.ok && openRes.data && openRes.data.ok) {
            setHint($('aiDrawerHint'), '已在浏览器中打开路由器 AI 服务配置页', 'ok');
          } else {
            setHint($('aiDrawerHint'), (openRes.data && openRes.data.error) || '无法打开路由器管理后台', 'err');
          }
        } catch (e) {
          setHint($('aiDrawerHint'), '打开路由器后台失败：' + e.message, 'err');
        } finally {
          openRouterHashBtn.disabled = false;
        }
        return;
      }
      var confirmBtn = ev.target.closest('[data-ai-confirm-plan]');
      if (confirmBtn) {
        var planID = confirmBtn.getAttribute('data-ai-confirm-plan');
        confirmBtn.disabled = true;
        try {
          var res = await apiJSON('/api/ai/plan/confirm', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ plan_id: planID })
          });
          if (res.ok) {
            setHint($('aiDrawerHint'), '白盒变更已确认执行', 'ok');
            for (var i = 0; i < state.aiMessages.length; i++) {
              var recs = state.aiMessages[i].receipts || [];
              for (var j = 0; j < recs.length; j++) {
                if ((recs[j].plan_id || recs[j].planId) === planID) {
                  recs[j]._confirmed = true;
                  if (res.data && res.data.snapshot_id) recs[j].snapshot_id = res.data.snapshot_id;
                }
              }
            }
            renderAIMessages();
          } else {
            setHint($('aiDrawerHint'), (res.data && res.data.error) || '确认执行失败', 'err');
            confirmBtn.disabled = false;
          }
        } catch (e) {
          setHint($('aiDrawerHint'), '确认执行失败：' + e.message, 'err');
          confirmBtn.disabled = false;
        }
        return;
      }
      var rbBtn = ev.target.closest('[data-ai-rollback]');
      if (rbBtn) {
        var snapID = rbBtn.getAttribute('data-ai-rollback');
        rbBtn.disabled = true;
        try {
          var rbRes = await apiJSON('/api/ai/rollback', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ snapshot_id: snapID })
          });
          if (rbRes.ok) {
            setHint($('aiDrawerHint'), '已撤回本次修改并恢复快照', 'ok');
            for (var m = 0; m < state.aiMessages.length; m++) {
              var rList = state.aiMessages[m].receipts || [];
              for (var n = 0; n < rList.length; n++) {
                if ((rList[n].snapshot_id || rList[n].snapshotId) === snapID) {
                  rList[n]._rolledBack = true;
                }
              }
            }
            renderAIMessages();
          } else {
            setHint($('aiDrawerHint'), (rbRes.data && rbRes.data.error) || '撤回失败', 'err');
            rbBtn.disabled = false;
          }
        } catch (e) {
          setHint($('aiDrawerHint'), '撤回失败：' + e.message, 'err');
          rbBtn.disabled = false;
        }
      }
    });
  }

  var quickFlushBtn = $('btnQuickFlushDns');
  if (quickFlushBtn) {
    quickFlushBtn.addEventListener('click', async function () {
      var btn = this;
      btn.disabled = true;
      btn.textContent = '刷新中...';
      try {
        var res = await apiJSON('/api/flush-dns', { method: 'POST' });
        if (res.ok) {
          setHint($('localStatusHint'), '已刷新本机 DNS 缓存', 'ok');
          setTimeout(function () { setHint($('localStatusHint'), '', ''); }, 3000);
        } else {
          setHint($('localStatusHint'), (res.data && res.data.error) || '刷新 DNS 失败', 'err');
        }
      } catch (e) {
        setHint($('localStatusHint'), '刷新 DNS 失败：' + e.message, 'err');
      } finally {
        btn.disabled = false;
        btn.textContent = '刷新 DNS 缓存';
      }
    });
  }

  var settingsRestoreBtn = $('btnSettingsRestoreBackup');
  if (settingsRestoreBtn) {
    settingsRestoreBtn.addEventListener('click', async function () {
      var btn = this;
      btn.disabled = true;
      try {
        var res = await apiJSON('/api/repair/restore', { method: 'POST' });
        if (res.ok) {
          setHint($('settingsHint'), (res.data && res.data.message) || '已还原代理备份', 'ok');
          await refreshSecurityAndRepair();
        } else {
          setHint($('settingsHint'), (res.data && res.data.error) || '还原失败', 'err');
        }
      } catch (e) {
        setHint($('settingsHint'), '还原失败：' + e.message, 'err');
      } finally {
        btn.disabled = false;
      }
    });
  }

  // --- v1.9.5: 多账号 / 指纹浏览器隔离启动器（无端口池时收起为紧凑 1 行折叠头，有数据时自动展开） ---
  function renderIsolationPorts(snap) {
    state.isolationSnap = snap || null;
    var card = $('popoverIsolationCard');
    var listEl = $('isolationPortsList');
    var countPill = $('isolationPortsCountPill');
    if (!card || !listEl) return;
    var ports = (snap && snap.enabled && Array.isArray(snap.ports)) ? snap.ports : [];
    if (ports.length === 0) {
      listEl.innerHTML = '<div class="router-sub">路由器暂未开启隔离端口池</div>';
      if (countPill) setPill(countPill, '暂无', '');
      setCardCollapsed('popoverIsolationCard', true, false);
      return;
    }
    if (countPill) setPill(countPill, ports.length + ' 个端口', 'ok');
    setCardCollapsed('popoverIsolationCard', false, false);
    listEl.innerHTML = ports.map(function (p) {
      var portNum = Number(p.port) || 0;
      var addrText = (p.router_ip || '') + ':' + portNum;
      var proxyUri = p.proxy_uri || ('socks5://' + addrText);
      var dotCls = p.healthy ? 'on' : 'err';
      var exitInfo = p.pinned_exit_ip ? ('固定出口 ' + p.pinned_exit_ip) : (p.geo_label || '固定出口');
      var titleTip = p.healthy ? (exitInfo + ' · ' + proxyUri) : (p.block_reason || '固定出口异常，已拦截启动');
      var launchDisabled = p.healthy ? '' : ' disabled';
      return '<div class="compact-row" title="' + escHTML(titleTip) + '">'
        + '<span class="row-dot ' + dotCls + '"></span>'
        + '<span class="row-name">' + escHTML(p.label || p.slot_id || ('端口 ' + portNum)) + '</span>'
        + '<span class="row-ip" data-iso-copy="' + escHTML(proxyUri) + '" title="点击复制代理地址：' + escHTML(proxyUri) + '">' + escHTML(addrText) + '</span>'
        + '<div class="row-actions">'
        + '<button type="button" class="btn btn-xs" data-iso-copy="' + escHTML(proxyUri) + '">复制代理</button>'
        + '<button type="button" class="btn btn-xs btn-primary" data-iso-launch="' + portNum + '" data-iso-id="' + escHTML(p.slot_id || ('port-' + portNum)) + '" data-iso-label="' + escHTML(p.label || '') + '"' + launchDisabled + '>隔离启动</button>'
        + '</div>'
        + '</div>';
    }).join('');
  }

  async function refreshIsolationPorts(showHint) {
    try {
      var res = await apiJSON('/api/isolation/ports');
      if (res.data) {
        renderIsolationPorts(res.data);
        if (showHint) {
          var cnt = (res.data.enabled && Array.isArray(res.data.ports)) ? res.data.ports.length : 0;
          setHint($('isolationPortsHint'), cnt > 0 ? ('已刷新 ' + cnt + ' 个隔离端口') : '路由器暂未开启隔离端口池', 'ok');
        }
      }
    } catch (e) {
      if (showHint) setHint($('isolationPortsHint'), '刷新隔离端口失败：' + e.message, 'err');
    }
  }

  var btnRefreshIso = $('btnRefreshIsolationPorts');
  if (btnRefreshIso) {
    btnRefreshIso.addEventListener('click', function () { refreshIsolationPorts(true); });
  }

  var isoListEl = $('isolationPortsList');
  if (isoListEl) {
    isoListEl.addEventListener('click', async function (ev) {
      var copyEl = ev.target.closest('[data-iso-copy]');
      if (copyEl) {
        var uri = copyEl.getAttribute('data-iso-copy') || '';
        if (uri) {
          try {
            if (navigator.clipboard && navigator.clipboard.writeText) {
              await navigator.clipboard.writeText(uri);
            }
            setHint($('isolationPortsHint'), '已复制代理地址：' + uri, 'ok');
          } catch (_) {
            setHint($('isolationPortsHint'), '代理地址：' + uri, 'ok');
          }
        }
        return;
      }
      var launchBtn = ev.target.closest('[data-iso-launch]');
      if (launchBtn && !launchBtn.disabled) {
        var portNum = parseInt(launchBtn.getAttribute('data-iso-launch') || '0', 10);
        var profId = launchBtn.getAttribute('data-iso-id') || '';
        var lbl = launchBtn.getAttribute('data-iso-label') || '';
        launchBtn.disabled = true;
        setHint($('isolationPortsHint'), '正在校验固定出口健康状态并启动隔离浏览器...', '');
        try {
          var res = await apiJSON('/api/isolation/launch', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ port: portNum, profile_id: profId, label: lbl })
          });
          if (res.ok && res.data && res.data.ok) {
            setHint($('isolationPortsHint'), res.data.message || '已启动隔离浏览器', 'ok');
          } else {
            setHint($('isolationPortsHint'), (res.data && res.data.error) || '启动失败', 'err');
          }
        } catch (e) {
          setHint($('isolationPortsHint'), '启动失败：' + e.message, 'err');
        } finally {
          launchBtn.disabled = false;
        }
      }
    });
  }

  // --- v1.9.5: 路由器实用插件按需协同（无协同插件时收起为紧凑 1 行折叠头，有数据时自动展开） ---
  function renderSynergyPlugins(snap) {
    state.synergySnap = snap || null;
    var card = $('popoverPluginSynergyCard');
    var listEl = $('synergyPluginsList');
    var countPill = $('synergyPluginsCountPill');
    if (!card || !listEl) return;
    var plugins = (snap && Array.isArray(snap.plugins)) ? snap.plugins : [];
    if (plugins.length === 0) {
      listEl.innerHTML = '<div class="router-sub">路由器暂未安装可协同实用插件</div>';
      if (countPill) setPill(countPill, '暂无', '');
      setCardCollapsed('popoverPluginSynergyCard', true, false);
      return;
    }
    if (countPill) setPill(countPill, plugins.length + ' 项可用', 'ok');
    setCardCollapsed('popoverPluginSynergyCard', false, false);
    var wolDevices = (snap && Array.isArray(snap.wol_devices)) ? snap.wol_devices : [];
    listEl.innerHTML = plugins.map(function (pl) {
      var pid = pl.id || '';
      var uiUrl = pl.ui_url || '';
      if (pid === 'native-clip-board') {
        return '<div class="compact-row">'
          + '<span class="row-dot on"></span>'
          + '<span class="row-name">' + escHTML(pl.name || '局域网剪贴板') + '</span>'
          + '<div class="row-actions">'
          + '<button type="button" class="btn btn-xs" data-syn-action="clip-push">推送</button>'
          + '<button type="button" class="btn btn-xs" data-syn-action="clip-pull">拉取</button>'
          + '</div>'
          + '</div>';
      }
      if (pid === 'native-quick-drop') {
        return '<div class="compact-row">'
          + '<span class="row-dot on"></span>'
          + '<span class="row-name">' + escHTML(pl.name || '局域网文件快传') + '</span>'
          + '<div class="row-actions">'
          + '<button type="button" class="btn btn-xs" data-syn-action="qd-pick">选择文件上传</button>'
          + (uiUrl ? '<button type="button" class="btn btn-xs" data-syn-open="' + escHTML(uiUrl) + '">打开 ↗</button>' : '')
          + '</div>'
          + '</div>';
      }
      if (pid === 'native-wol-hub') {
        var selHtml = '';
        if (wolDevices.length > 0) {
          selHtml = '<select class="synergy-select" id="synergyWolDeviceSelect">'
            + wolDevices.map(function (d) {
                return '<option value="' + escHTML(d.id || d.mac) + '" data-mac="' + escHTML(d.mac || '') + '">' + escHTML(d.name || d.mac) + '</option>';
              }).join('')
            + '</select>'
            + '<button type="button" class="btn btn-xs btn-primary" data-syn-action="wol-wake">唤醒</button>';
        }
        return '<div class="compact-row">'
          + '<span class="row-dot on"></span>'
          + '<span class="row-name">' + escHTML(pl.name || '局域网远程唤醒') + '</span>'
          + '<div class="row-actions">'
          + selHtml
          + (uiUrl ? '<button type="button" class="btn btn-xs" data-syn-open="' + escHTML(uiUrl) + '">打开 ↗</button>' : '')
          + '</div>'
          + '</div>';
      }
      return '';
    }).join('');
  }

  async function refreshSynergyPlugins(showHint) {
    try {
      var res = await apiJSON('/api/synergy/plugins');
      if (res.data) {
        renderSynergyPlugins(res.data);
        if (showHint) {
          var cnt = Array.isArray(res.data.plugins) ? res.data.plugins.length : 0;
          setHint($('synergyPluginsHint'), cnt > 0 ? ('已检测到 ' + cnt + ' 项可协同插件') : '路由器暂未安装可协同实用插件', 'ok');
        }
      }
    } catch (e) {
      if (showHint) setHint($('synergyPluginsHint'), '探测插件协同失败：' + e.message, 'err');
    }
  }

  var btnRefreshSyn = $('btnRefreshSynergyPlugins');
  if (btnRefreshSyn) {
    btnRefreshSyn.addEventListener('click', function () { refreshSynergyPlugins(true); });
  }

  var synListEl = $('synergyPluginsList');
  if (synListEl) {
    synListEl.addEventListener('click', async function (ev) {
      var openBtn = ev.target.closest('[data-syn-open]');
      if (openBtn) {
        handleSafeJump(openBtn.getAttribute('data-syn-open'));
        return;
      }
      var actBtn = ev.target.closest('[data-syn-action]');
      if (!actBtn || actBtn.disabled) return;
      var act = actBtn.getAttribute('data-syn-action');
      if (act === 'qd-pick') {
        var fileIn = $('synergyQuickDropInput');
        if (fileIn) {
          fileIn.value = '';
          fileIn.click();
        }
        return;
      }
      actBtn.disabled = true;
      try {
        if (act === 'clip-push') {
          var pRes = await apiJSON('/api/synergy/clipboard/push', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: '{}'
          });
          setHint($('synergyPluginsHint'), (pRes.ok && pRes.data && pRes.data.ok) ? (pRes.data.message || '已推送剪贴板') : ((pRes.data && pRes.data.error) || '推送失败'), (pRes.ok && pRes.data && pRes.data.ok) ? 'ok' : 'err');
        } else if (act === 'clip-pull') {
          var gRes = await apiJSON('/api/synergy/clipboard/pull', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: '{}'
          });
          setHint($('synergyPluginsHint'), (gRes.ok && gRes.data && gRes.data.ok) ? (gRes.data.message || '已拉取剪贴板') : ((gRes.data && gRes.data.error) || '拉取失败'), (gRes.ok && gRes.data && gRes.data.ok) ? 'ok' : 'err');
        } else if (act === 'wol-wake') {
          var sel = $('synergyWolDeviceSelect');
          var devId = sel ? sel.value : '';
          var opt = (sel && sel.selectedOptions && sel.selectedOptions[0]) ? sel.selectedOptions[0] : null;
          var devMac = opt ? (opt.getAttribute('data-mac') || '') : '';
          var wRes = await apiJSON('/api/synergy/wol/wake', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ id: devId, mac: devMac })
          });
          setHint($('synergyPluginsHint'), (wRes.ok && wRes.data && wRes.data.ok) ? (wRes.data.message || '已发送唤醒包') : ((wRes.data && wRes.data.error) || '唤醒失败'), (wRes.ok && wRes.data && wRes.data.ok) ? 'ok' : 'err');
        }
      } catch (e) {
        setHint($('synergyPluginsHint'), '操作失败：' + e.message, 'err');
      } finally {
        actBtn.disabled = false;
      }
    });
  }

  var qdInput = $('synergyQuickDropInput');
  if (qdInput) {
    qdInput.addEventListener('change', async function () {
      var file = qdInput.files && qdInput.files[0];
      if (!file) return;
      if (file.size > 64 * 1024 * 1024) {
        setHint($('synergyPluginsHint'), '文件超过 64 MiB 上限，已取消上传', 'err');
        return;
      }
      setHint($('synergyPluginsHint'), '正在流式上传「' + file.name + '」至路由器快传...', '');
      try {
        var fd = new FormData();
        fd.append('file', file, file.name);
        var resp = await fetch('/api/synergy/quickdrop/upload', { method: 'POST', body: fd });
        var data = await resp.json().catch(function () { return {}; });
        if (resp.ok && data.ok) {
          setHint($('synergyPluginsHint'), data.message || ('已上传 ' + file.name), 'ok');
        } else {
          setHint($('synergyPluginsHint'), data.error || ('上传失败 (HTTP ' + resp.status + ')'), 'err');
        }
      } catch (e) {
        setHint($('synergyPluginsHint'), '上传失败：' + e.message, 'err');
      }
    });
  }

  function renderAutopilotResult(res) {
    var box = $('autopilotResultBox');
    if (!box) return;
    if (!res) {
      box.className = 'autopilot-result-box hidden';
      box.innerHTML = '';
      return;
    }
    var html = '<div class="autopilot-result-diag">' + escHTML(res.diagnosis || res.receipt_message || '') + '</div>';
    if (res.root_cause && res.root_cause !== res.diagnosis) {
      html += '<div class="router-sub" style="margin-bottom:4px">原因：' + escHTML(res.root_cause) + '</div>';
    }
    var steps = (Array.isArray(res.executed_actions) && res.executed_actions.length > 0)
      ? res.executed_actions
      : (Array.isArray(res.recommended_actions) ? res.recommended_actions : []);
    if (steps.length > 0) {
      html += steps.map(function (st) {
        var badge = st.applied
          ? (st.ok ? '<span class="pill ok">已完成</span>' : '<span class="pill err">失败</span>')
          : '<span class="pill warn">建议修复</span>';
        var tip = escHTML(st.detail || st.reason || st.title || '');
        return '<div class="autopilot-step-row" title="' + tip + '">'
          + '<span class="autopilot-step-title">' + escHTML(st.title || st.key) + '</span>'
          + badge
          + '</div>';
      }).join('');
    }
    if (res.receipt_message && res.receipt_message !== res.diagnosis) {
      html += '<div class="msg-hint ok" style="margin-top:4px">' + escHTML(res.receipt_message) + '</div>';
    }
    box.className = 'autopilot-result-box';
    box.innerHTML = html;
  }

  function renderAutopilotStatus(snap) {
    if (!snap) return;
    state.autopilotSnap = snap;
    var card = $('popoverAutopilotCard');
    var pill = $('autopilotScenePill');
    var sumEl = $('autopilotSceneSummary');
    var fixBtn = $('btnAutopilotFix');
    var hasIssues = Number(snap.issue_count || 0) > 0;
    var hasRecActions = Boolean(state.autopilotLastRecActions && state.autopilotLastRecActions.length > 0);
    var shouldShowCard = Boolean(hasIssues || state.autopilotUserTriggered || hasRecActions);
    if (card) {
      card.classList.toggle('hidden', !shouldShowCard);
    }
    if (pill) {
      var cls = hasIssues ? 'warn' : (snap.scene === 'company_cairn_lan' || snap.scene === 'roaming_guard' ? 'ok' : '');
      setPill(pill, snap.scene_label || '本机网络', cls);
    }
    if (sumEl) {
      sumEl.textContent = snap.scene_summary || '本机网络环境运行中';
    }
    if (fixBtn) {
      if (hasIssues || hasRecActions) {
        fixBtn.classList.remove('hidden');
      } else {
        fixBtn.classList.add('hidden');
      }
    }
    var shouldExpandResult = !!(state.autopilotUserTriggered || (hasIssues && snap.last_result && Array.isArray(snap.last_result.recommended_actions) && snap.last_result.recommended_actions.length > 0));
    if (snap.last_result && shouldExpandResult) {
      if (Array.isArray(snap.last_result.recommended_actions)) {
        state.autopilotLastRecActions = snap.last_result.recommended_actions.map(function (a) { return a.key; });
      }
      renderAutopilotResult(snap.last_result);
    } else {
      renderAutopilotResult(null);
    }
  }

  async function refreshAutopilotStatus() {
    try {
      var res = await apiJSON('/api/autopilot/status');
      if (res.ok && res.data && res.data.autopilot) {
        renderAutopilotStatus(res.data.autopilot);
      }
    } catch (_) {}
  }

  function renderAIShareHub(pool) {
    if (!pool) return;
    state.aiPoolSnap = pool;
    var detailPill = $('aiHubDetailModePill');
    var pillCls = pool.mode === 'pc_cli_sharing' ? 'ok' : (pool.mode === 'draining_fallback' ? 'warn' : (pool.mode === 'local_ready' ? 'ok' : ''));
    var modeText = pool.mode_label || '检测中';
    if (detailPill) setPill(detailPill, modeText, pillCls);

    var reqsEl = $('aiHubTodayReqs');
    var savedEl = $('aiHubTodaySaved');
    var readyEl = $('aiHubReadyCnt');
    if (reqsEl) reqsEl.textContent = String(pool.today_requests || 0);
    if (savedEl) savedEl.textContent = '$' + Number(pool.today_saved_usd || 0).toFixed(2);
    if (readyEl) readyEl.textContent = String(pool.ready_engine_count || 0);

    var shareScope = pool.share_scope === 'team_shared' ? 'team_shared' : 'self_only';
    var btnSelf = $('btnShareScopeSelf');
    var btnTeam = $('btnShareScopeTeam');
    if (btnSelf) btnSelf.classList.toggle('active', shareScope === 'self_only');
    if (btnTeam) btnTeam.classList.toggle('active', shareScope === 'team_shared');

    var engBox = $('aiHubEnginesList');
    var cooldownNoteEl = $('aiHubCooldownNote');
    var coolingNotes = [];
    if (engBox) {
      var rawList = Array.isArray(pool.engines) ? pool.engines : [];
      var list = rawList.filter(function (e) {
        return e && (e.installed || e.ready || e.cooling_down);
      });
      if (list.length === 0) {
        engBox.innerHTML = '<div class="router-sub">暂未检测到已安装的本机 AI 引擎</div>';
      } else {
        engBox.innerHTML = list.map(function (e) {
          var tierTag = e.tier === 'strong' ? '强' : '快';
          var stPill = '<span class="pill">未就绪</span>';
          if (e.cooling_down) {
            var reason = e.cooldown_reason || '触发频率限制，正在冷却避让';
            coolingNotes.push((e.label || e.id) + '（' + reason + '，剩余 ' + (e.cooldown_sec || 60) + 's）');
            stPill = '<span class="pill warn" title="来源：本机算力引擎 · ' + escHTML(reason) + '">冷却 ' + (e.cooldown_sec || 60) + 's</span>';
          } else if (e.ready) {
            stPill = '<span class="pill ok">就绪</span>';
          } else if (e.installed) {
            stPill = '<span class="pill warn">待登录</span>';
          }
          return '<div class="compact-row" title="' + escHTML(e.detail || e.label) + '">'
            + '<span class="row-dot' + (e.ready && !e.cooling_down ? ' on' : '') + '"></span>'
            + '<span class="row-name">' + escHTML(e.label || e.id) + '</span>'
            + '<span class="pill" style="flex-shrink:0">' + tierTag + '</span>'
            + stPill
            + '</div>';
        }).join('');
      }
    }
    if (cooldownNoteEl) {
      if (coolingNotes.length > 0) {
        cooldownNoteEl.textContent = '来源：本机算力引擎 · ' + coolingNotes.join('；');
        cooldownNoteEl.classList.remove('hidden');
      } else {
        cooldownNoteEl.textContent = '';
        cooldownNoteEl.classList.add('hidden');
      }
    }

    var customBox = $('aiHubCustomList');
    if (customBox) {
      var eps = Array.isArray(pool.custom_endpoints) ? pool.custom_endpoints : [];
      if (eps.length === 0) {
        customBox.innerHTML = '';
        customBox.classList.add('hidden');
      } else {
        customBox.classList.remove('hidden');
        customBox.innerHTML = eps.map(function (ep) {
          var id = escHTML(ep.id);
          var tierLabel = ep.tier === 'strong' ? '强力' : '快速';
          var tip = escHTML((ep.base_url || '') + (ep.model ? (' · 模型 ' + ep.model) : ''));
          return '<div class="compact-row" title="' + tip + '">'
            + '<span class="row-dot on"></span>'
            + '<span class="row-name">' + escHTML(ep.name) + '</span>'
            + '<span class="row-ip">' + escHTML(ep.model || tierLabel) + '</span>'
            + '<button type="button" class="btn btn-xs" data-del-custom-api="' + id + '">删除</button>'
            + '</div>';
        }).join('');
      }
    }
  }

  async function refreshAIShareHub(forceRescan) {
    var now = Date.now();
    if (!forceRescan && state.aiPoolSnap && (now - state.aiHubLastFetchMs) < 15000) {
      return;
    }
    state.aiHubLastFetchMs = now;
    try {
      var res = await apiJSON('/api/ai-pool/status' + (forceRescan ? '?rescan=1' : ''));
      if (res.ok && res.data && res.data.pool) {
        renderAIShareHub(res.data.pool);
      }
    } catch (_) {}
  }

  var btnAutopilotDiag = $('btnAutopilotDiagnose');
  if (btnAutopilotDiag) {
    btnAutopilotDiag.addEventListener('click', async function () {
      if (state.autopilotBusy) return;
      state.autopilotBusy = true;
      state.autopilotUserTriggered = true;
      btnAutopilotDiag.disabled = true;
      btnAutopilotDiag.textContent = '诊断中...';
      setHint($('autopilotHint'), '正在采集脱敏环境快照并调用本机 AI 池分析...', '');
      try {
        var res = await apiJSON('/api/autopilot/diagnose', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ trigger: 'manual', auto_fix: false })
        });
        if (res.data && res.data.autopilot) {
          renderAutopilotStatus(res.data.autopilot);
        }
        if (res.data && res.data.result) {
          if (Array.isArray(res.data.result.recommended_actions)) {
            state.autopilotLastRecActions = res.data.result.recommended_actions.map(function (a) { return a.key; });
          }
          renderAutopilotResult(res.data.result);
          var fixBtn = $('btnAutopilotFix');
          if (fixBtn) fixBtn.classList.remove('hidden');
          setHint($('autopilotHint'), '诊断完成（耗时 ' + (res.data.result.duration_ms || 0) + 'ms）', 'ok');
        } else {
          setHint($('autopilotHint'), (res.data && res.data.error) || '诊断失败', 'err');
        }
      } catch (e) {
        setHint($('autopilotHint'), '诊断异常：' + e.message, 'err');
      } finally {
        state.autopilotBusy = false;
        btnAutopilotDiag.disabled = false;
        btnAutopilotDiag.textContent = 'AI 诊断';
      }
    });
  }

  var btnAutopilotFix = $('btnAutopilotFix');
  if (btnAutopilotFix) {
    btnAutopilotFix.addEventListener('click', async function () {
      if (state.autopilotBusy) return;
      state.autopilotBusy = true;
      state.autopilotUserTriggered = true;
      btnAutopilotFix.disabled = true;
      btnAutopilotFix.textContent = '修复中...';
      setHint($('autopilotHint'), '正在执行安全自动修复...', '');
      try {
        var res = await apiJSON('/api/autopilot/fix', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ actions: state.autopilotLastRecActions || [] })
        });
        if (res.data && res.data.autopilot) {
          renderAutopilotStatus(res.data.autopilot);
        }
        if (res.data && res.data.result) {
          renderAutopilotResult(res.data.result);
          setHint($('autopilotHint'), res.data.result.receipt_message || '修复完成', res.data.result.ok ? 'ok' : 'warn');
        } else {
          setHint($('autopilotHint'), (res.data && res.data.error) || '修复失败', 'err');
        }
      } catch (e) {
        setHint($('autopilotHint'), '修复异常：' + e.message, 'err');
      } finally {
        state.autopilotBusy = false;
        btnAutopilotFix.disabled = false;
        btnAutopilotFix.textContent = '一键修复';
      }
    });
  }

  var btnRefreshHub = $('btnRefreshAIShareHub');
  if (btnRefreshHub) {
    btnRefreshHub.addEventListener('click', async function () {
      btnRefreshHub.disabled = true;
      setHint($('aiHubHint'), '正在重新探测本机 AI 引擎...', '');
      try {
        await refreshAIShareHub(true);
        setHint($('aiHubHint'), '已更新本机 AI 池状态', 'ok');
      } finally {
        btnRefreshHub.disabled = false;
      }
    });
  }

  ['btnShareScopeSelf', 'btnShareScopeTeam'].forEach(function (btnId) {
    var btn = $(btnId);
    if (!btn) return;
    btn.addEventListener('click', async function () {
      var scope = btn.getAttribute('data-share-scope') || 'self_only';
      var bSelf = $('btnShareScopeSelf');
      var bTeam = $('btnShareScopeTeam');
      if (bSelf) bSelf.disabled = true;
      if (bTeam) bTeam.disabled = true;
      setHint($('aiHubHint'), '正在保存共享范围设置...', '');
      try {
        var res = await apiJSON('/api/compute/config', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ share_scope: scope })
        });
        if (res.ok && res.data && res.data.pool) {
          renderAIShareHub(res.data.pool);
          setHint($('aiHubHint'), scope === 'team_shared' ? '已切换为「团队共享」并同步至路由器' : '已切换为「仅自己使用」并同步至路由器', 'ok');
        } else {
          setHint($('aiHubHint'), (res.data && res.data.error) || '共享范围保存失败', 'err');
        }
      } catch (e) {
        setHint($('aiHubHint'), '共享范围保存失败：' + e.message, 'err');
      } finally {
        if (bSelf) bSelf.disabled = false;
        if (bTeam) bTeam.disabled = false;
      }
    });
  });

  var btnToggleCustomApi = $('btnToggleCustomApiForm');
  if (btnToggleCustomApi) {
    btnToggleCustomApi.addEventListener('click', function () {
      setCustomApiFormExpanded(!state.customApiFormExpanded);
    });
  }

  var btnAddCustomApi = $('btnAddCustomApi');
  if (btnAddCustomApi) {
    btnAddCustomApi.addEventListener('click', async function () {
      var nameEl = $('customApiNameInput');
      var urlEl = $('customApiUrlInput');
      var modelEl = $('customApiModelInput');
      var keyEl = $('customApiKeyInput');
      var tierEl = $('customApiTierSelect');
      var baseUrl = urlEl ? String(urlEl.value || '').trim() : '';
      if (!/^https?:\/\//i.test(baseUrl)) {
        setHint($('aiHubHint'), '请填写以 http:// 或 https:// 开头的本地接口地址', 'err');
        return;
      }
      btnAddCustomApi.disabled = true;
      setHint($('aiHubHint'), '正在保存并探测端点...', '');
      try {
        var res = await apiJSON('/api/ai-pool/custom-endpoints', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({
            action: 'upsert',
            endpoint: {
              name: nameEl ? String(nameEl.value || '').trim() : '',
              base_url: baseUrl,
              model: modelEl ? String(modelEl.value || '').trim() : '',
              api_key: keyEl ? String(keyEl.value || '').trim() : '',
              tier: tierEl ? String(tierEl.value || 'fast') : 'fast',
              enabled: true
            }
          })
        });
        if (res.ok && res.data && res.data.pool) {
          renderAIShareHub(res.data.pool);
          if (nameEl) nameEl.value = '';
          if (urlEl) urlEl.value = '';
          if (modelEl) modelEl.value = '';
          if (keyEl) keyEl.value = '';
          setCustomApiFormExpanded(false);
          setHint($('aiHubHint'), '已保存自定义本地 API 端点并同步至本机 AI 池', 'ok');
        } else {
          setHint($('aiHubHint'), (res.data && res.data.error) || '保存失败', 'err');
        }
      } catch (e) {
        setHint($('aiHubHint'), '保存失败：' + e.message, 'err');
      } finally {
        btnAddCustomApi.disabled = false;
      }
    });
  }

  var customListEl = $('aiHubCustomList');
  if (customListEl) {
    customListEl.addEventListener('click', async function (ev) {
      var btn = ev.target && ev.target.closest ? ev.target.closest('[data-del-custom-api]') : null;
      if (!btn) return;
      var id = btn.getAttribute('data-del-custom-api') || '';
      if (!id) return;
      btn.disabled = true;
      try {
        var res = await apiJSON('/api/ai-pool/custom-endpoints', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ action: 'delete', id: id })
        });
        if (res.ok && res.data && res.data.pool) {
          renderAIShareHub(res.data.pool);
          setHint($('aiHubHint'), '已删除自定义本地 API 端点', 'ok');
        } else {
          setHint($('aiHubHint'), (res.data && res.data.error) || '删除失败', 'err');
        }
      } catch (e) {
        setHint($('aiHubHint'), '删除失败：' + e.message, 'err');
      } finally {
        btn.disabled = false;
      }
    });
  }

  // --- Stage 2: Desktop Safety Guard, Workspaces, Approvals, Rollback & Quota/DLP ---

  function formatShortReceiptTime(ts) {
    if (!ts) return '';
    try {
      var d = new Date(ts);
      if (!isNaN(d.getTime())) {
        var hh = String(d.getHours()).padStart(2, '0');
        var mm = String(d.getMinutes()).padStart(2, '0');
        var ss = String(d.getSeconds()).padStart(2, '0');
        return hh + ':' + mm + ':' + ss;
      }
    } catch (_) {}
    return String(ts).slice(11, 19) || String(ts);
  }

  function riskBadgeHTML(level) {
    var lv = String(level || '').toLowerCase();
    if (lv === 'red') return '<span class="pill err">红档</span>';
    if (lv === 'yellow') return '<span class="pill warn">黄档</span>';
    return '<span class="pill ok">绿档</span>';
  }

  function renderDesktopGuardStatus(guard) {
    if (!guard) return;
    desktopGuardState.snap = guard;

    var workspaces = Array.isArray(guard.workspaces) ? guard.workspaces : [];
    var candidates = Array.isArray(guard.quick_candidates) ? guard.quick_candidates : [];
    var pending = Array.isArray(guard.pending_approvals) ? guard.pending_approvals : [];
    var receipts = Array.isArray(guard.recent_receipts) ? guard.recent_receipts : [];
    var redCount = Number(guard.pending_red_count || pending.length || 0);

    // 1. Connect-tab Red pending banner (Zero-CLS hidden when 0)
    var redBanner = $('desktopRedPendingBanner');
    var redText = $('desktopRedPendingText');
    if (redBanner) {
      redBanner.classList.toggle('hidden', redCount <= 0);
    }
    if (redCount > 0) {
      setCardCollapsed('desktopSafetyGuardCard', false, false);
    }
    if (redText && redCount > 0) {
      redText.textContent = '有 ' + redCount + ' 项高危操作待人工确认';
    }

    // 2. Summary pill
    var sumPill = $('desktopGuardSummaryPill');
    if (sumPill) {
      if (redCount > 0) {
        setPill(sumPill, '待确认 ' + redCount + ' 项', 'err');
      } else if (workspaces.length === 0) {
        setPill(sumPill, '零目录授权', '');
      } else {
        setPill(sumPill, '已授权 ' + workspaces.length + ' 个目录', 'ok');
      }
    }

    // 3. Quick workspace buttons
    var candByKey = {};
    candidates.forEach(function (c) {
      if (c && c.key) candByKey[c.key] = c;
    });
    var quickMap = [
      { id: 'btnQuickAddDesktop', key: 'desktop', baseLabel: '快捷添加桌面' },
      { id: 'btnQuickAddDocuments', key: 'documents', baseLabel: '快捷添加文档' }
    ];
    quickMap.forEach(function (item) {
      var btn = $(item.id);
      if (!btn) return;
      var c = candByKey[item.key];
      if (!c || !c.exists) {
        btn.classList.add('hidden');
        return;
      }
      btn.classList.remove('hidden');
      btn.setAttribute('data-quick-path', c.path || '');
      btn.title = c.path || '';
      if (c.added) {
        btn.disabled = true;
        btn.textContent = c.label + '已授权';
      } else {
        btn.disabled = false;
        btn.textContent = item.baseLabel;
      }
    });

    // 4. Authorized workspaces list
    var wsListEl = $('desktopWsList');
    if (wsListEl) {
      if (workspaces.length === 0) {
        wsListEl.innerHTML = '<div class="router-sub">未授权任何目录（默认零权限）</div>';
      } else {
        wsListEl.innerHTML = workspaces.map(function (p) {
          var escP = escHTML(p);
          return '<div class="compact-row" title="' + escP + '">'
            + '<span class="row-dot on"></span>'
            + '<span class="guard-ws-path">' + escP + '</span>'
            + '<button type="button" class="btn btn-xs" data-remove-desktop-ws="' + escP + '">移除</button>'
            + '</div>';
        }).join('');
      }
    }

    // 5. Pending Red approvals list
    var appCntPill = $('desktopApprovalsCountPill');
    if (appCntPill) {
      setPill(appCntPill, redCount + ' 项', redCount > 0 ? 'err' : '');
    }
    var appListEl = $('desktopApprovalsList');
    if (appListEl) {
      if (pending.length === 0) {
        appListEl.innerHTML = '<div class="router-sub">当前无待确认的高危操作</div>';
      } else {
        appListEl.innerHTML = pending.map(function (pa) {
          var id = escHTML(pa.id || '');
          var op = escHTML((pa.primitive || '') + '.' + (pa.action || ''));
          var summary = escHTML(pa.summary || op);
          var pathText = escHTML(pa.target_path || '');
          var scopeText = escHTML(pa.impact_scope || '');
          var meta = [pathText, scopeText].filter(Boolean).join(' · ');
          return '<div class="guard-approval-item">'
            + '<div class="guard-item-top">'
            + '<span class="guard-item-title" title="' + summary + '">' + summary + '</span>'
            + '<span class="pill err">' + op + '</span>'
            + '</div>'
            + (meta ? '<div class="guard-item-meta" title="' + meta + '">' + meta + '</div>' : '')
            + '<div class="guard-item-actions">'
            + '<button type="button" class="btn btn-xs" data-decide-approval="' + id + '" data-approve="0">拒绝</button>'
            + '<button type="button" class="btn btn-xs btn-primary" data-decide-approval="' + id + '" data-approve="1">批准执行</button>'
            + '</div>'
            + '</div>';
        }).join('');
      }
    }

    // 6. Recent receipts & one-click rollback
    var rcptCntPill = $('desktopReceiptsCountPill');
    if (rcptCntPill) {
      setPill(rcptCntPill, receipts.length + ' 条', '');
    }
    var rcptListEl = $('desktopReceiptsList');
    if (rcptListEl) {
      if (receipts.length === 0) {
        rcptListEl.innerHTML = '<div class="router-sub">暂无桌面操作记录</div>';
      } else {
        rcptListEl.innerHTML = receipts.slice(0, 10).map(function (r) {
          var summary = escHTML(r.summary || ((r.primitive || '') + '.' + (r.action || '')));
          var target = escHTML(r.target_path || '');
          var tm = escHTML(formatShortReceiptTime(r.timestamp));
          var snapId = escHTML(r.snapshot_id || '');
          var actionHTML = '';
          if (r.can_rollback && !r.rolled_back && snapId) {
            actionHTML = '<button type="button" class="btn btn-xs" data-rollback-snap="' + snapId + '">一键撤回</button>';
          } else if (r.rolled_back) {
            actionHTML = '<span class="pill">已撤回</span>';
          }
          var metaLine = [tm, target].filter(Boolean).join(' · ');
          return '<div class="guard-receipt-item">'
            + '<div class="guard-item-top">'
            + riskBadgeHTML(r.risk_level)
            + '<span class="guard-item-title" title="' + summary + '">' + summary + '</span>'
            + actionHTML
            + '</div>'
            + (metaLine ? '<div class="guard-item-meta" title="' + metaLine + '">' + metaLine + '</div>' : '')
            + '</div>';
        }).join('');
      }
    }

    // 7. Quota guard & local DLP controls + counters
    var quota = guard.quota || {};
    var dlp = guard.dlp || {};
    var metricsEl = $('desktopGuardMetricsText');
    if (metricsEl) {
      var sharedCnt = Number(quota.today_external_shares || 0);
      var dlpCnt = Number(dlp.intercepted_count || quota.dlp_intercepted_count || 0);
      metricsEl.textContent = '今日共享 ' + sharedCnt + ' 次 · 已拦截脱敏 ' + dlpCnt + ' 次';
    }
    var chkHostFirst = $('chkGuardHostFirst');
    if (chkHostFirst && !desktopGuardState.busy && !desktopGuardState.dirty) {
      chkHostFirst.checked = quota.host_first_enabled !== false;
    }
    var limitInput = $('inputGuardDailyLimit');
    if (limitInput && !desktopGuardState.busy && !desktopGuardState.dirty && document.activeElement !== limitInput) {
      var limVal = Number(quota.daily_share_soft_limit || 0);
      limitInput.value = String(limVal);
      syncGuardLimitPresetActive(limVal);
    }
    var chkDlp = $('chkGuardDLPEnabled');
    if (chkDlp && !desktopGuardState.busy && !desktopGuardState.dirty) {
      chkDlp.checked = dlp.enabled !== false;
    }
  }

  async function refreshDesktopGuardStatus(force) {
    var now = Date.now();
    if (!force && desktopGuardState.snap && (now - desktopGuardState.lastFetchMs) < 4000) {
      return;
    }
    desktopGuardState.lastFetchMs = now;
    try {
      var res = await apiJSON('/api/desktop/v1/guard/status');
      if (res.ok && res.data && res.data.guard) {
        renderDesktopGuardStatus(res.data.guard);
      }
    } catch (_) {}
  }

  var btnJumpApprovals = $('btnJumpDesktopApprovals');
  if (btnJumpApprovals) {
    btnJumpApprovals.addEventListener('click', function () {
      setActiveTab('settings', true);
      setCardCollapsed('desktopSafetyGuardCard', false, true);
      refreshDesktopGuardStatus(true);
      var card = $('desktopSafetyGuardCard');
      if (card && card.scrollIntoView) {
        card.scrollIntoView({ behavior: 'smooth', block: 'start' });
      }
    });
  }

  document.addEventListener('click', function (ev) {
    var head = ev.target && ev.target.closest ? ev.target.closest('[data-collapse-card]') : null;
    if (!head) return;
    var cardId = head.getAttribute('data-collapse-card') || '';
    var card = $(cardId);
    if (!card) return;
    setCardCollapsed(cardId, !card.classList.contains('is-collapsed'), true);
  });

  var btnRefreshGuard = $('btnRefreshDesktopGuard');
  if (btnRefreshGuard) {
    btnRefreshGuard.addEventListener('click', async function () {
      desktopGuardState.dirty = false;
      btnRefreshGuard.disabled = true;
      setHint($('desktopGuardHint'), '正在刷新安全护栏状态...', '');
      try {
        await refreshDesktopGuardStatus(true);
        setHint($('desktopGuardHint'), '已更新工作区、待确认任务与脱敏统计', 'ok');
      } finally {
        btnRefreshGuard.disabled = false;
      }
    });
  }

  async function addDesktopWorkspacePath(rawPath) {
    var p = String(rawPath || '').trim();
    if (!p) {
      setHint($('desktopGuardHint'), '请先填写要授权的本机文件夹绝对路径', 'err');
      return;
    }
    setHint($('desktopGuardHint'), '正在校验并添加授权目录...', '');
    try {
      var res = await apiJSON('/api/desktop/v1/workspaces', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ action: 'add', path: p })
      });
      if (res.ok && res.data && res.data.ok) {
        var inp = $('desktopWsPathInput');
        if (inp) inp.value = '';
        await refreshDesktopGuardStatus(true);
        setHint($('desktopGuardHint'), '已添加授权工作区并保存生效', 'ok');
      } else {
        setHint($('desktopGuardHint'), (res.data && res.data.error) || '添加失败，请确认目录存在且不在系统黑名单中', 'err');
      }
    } catch (e) {
      setHint($('desktopGuardHint'), '添加失败：' + e.message, 'err');
    }
  }

  var btnAddWs = $('btnAddDesktopWs');
  if (btnAddWs) {
    btnAddWs.addEventListener('click', async function () {
      var inp = $('desktopWsPathInput');
      btnAddWs.disabled = true;
      try {
        await addDesktopWorkspacePath(inp ? inp.value : '');
      } finally {
        btnAddWs.disabled = false;
      }
    });
  }

  var quickWsBox = $('desktopQuickWsBtns');
  if (quickWsBox) {
    quickWsBox.addEventListener('click', async function (ev) {
      var btn = ev.target && ev.target.closest ? ev.target.closest('[data-quick-ws]') : null;
      if (!btn || btn.disabled) return;
      var p = btn.getAttribute('data-quick-path') || '';
      btn.disabled = true;
      try {
        await addDesktopWorkspacePath(p);
      } finally {
        await refreshDesktopGuardStatus(true);
      }
    });
  }

  var wsListBox = $('desktopWsList');
  if (wsListBox) {
    wsListBox.addEventListener('click', async function (ev) {
      var btn = ev.target && ev.target.closest ? ev.target.closest('[data-remove-desktop-ws]') : null;
      if (!btn) return;
      var p = btn.getAttribute('data-remove-desktop-ws') || '';
      if (!p) return;
      btn.disabled = true;
      try {
        var res = await apiJSON('/api/desktop/v1/workspaces', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ action: 'remove', path: p })
        });
        await refreshDesktopGuardStatus(true);
        if (res.ok && res.data && res.data.ok) {
          setHint($('desktopGuardHint'), '已移除该授权目录并保存', 'ok');
        } else {
          setHint($('desktopGuardHint'), (res.data && res.data.error) || '移除失败', 'err');
        }
      } catch (e) {
        setHint($('desktopGuardHint'), '移除失败：' + e.message, 'err');
      } finally {
        btn.disabled = false;
      }
    });
  }

  var appListBox = $('desktopApprovalsList');
  if (appListBox) {
    appListBox.addEventListener('click', async function (ev) {
      var btn = ev.target && ev.target.closest ? ev.target.closest('[data-decide-approval]') : null;
      if (!btn) return;
      var id = btn.getAttribute('data-decide-approval') || '';
      var approve = btn.getAttribute('data-approve') === '1';
      if (!id) return;
      btn.disabled = true;
      setHint($('desktopGuardHint'), approve ? '正在批准并执行高危操作...' : '正在拒绝该高危操作...', '');
      try {
        var res = await apiJSON('/api/desktop/v1/approvals/decide', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ approval_id: id, approve: approve })
        });
        if (res.data && res.data.guard) {
          renderDesktopGuardStatus(res.data.guard);
        } else {
          await refreshDesktopGuardStatus(true);
        }
        if (res.ok && res.data && res.data.ok) {
          var msg = (res.data.receipt && res.data.receipt.summary) || (approve ? '已批准并完成执行' : '已拒绝该操作');
          setHint($('desktopGuardHint'), msg, 'ok');
        } else {
          setHint($('desktopGuardHint'), (res.data && res.data.error) || '处理失败', 'err');
        }
      } catch (e) {
        setHint($('desktopGuardHint'), '处理异常：' + e.message, 'err');
      } finally {
        btn.disabled = false;
      }
    });
  }

  var rcptListBox = $('desktopReceiptsList');
  if (rcptListBox) {
    rcptListBox.addEventListener('click', async function (ev) {
      var btn = ev.target && ev.target.closest ? ev.target.closest('[data-rollback-snap]') : null;
      if (!btn) return;
      var snapId = btn.getAttribute('data-rollback-snap') || '';
      if (!snapId) return;
      btn.disabled = true;
      setHint($('desktopGuardHint'), '正在从快照恢复修改前状态...', '');
      try {
        var res = await apiJSON('/api/desktop/v1/snapshots/rollback', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ snapshot_id: snapId })
        });
        if (res.data && res.data.guard) {
          renderDesktopGuardStatus(res.data.guard);
        } else {
          await refreshDesktopGuardStatus(true);
        }
        if (res.ok && res.data && res.data.ok) {
          var msg = (res.data.receipt && res.data.receipt.after_summary) || '已一键撤回至修改前状态';
          setHint($('desktopGuardHint'), msg, 'ok');
        } else {
          setHint($('desktopGuardHint'), (res.data && res.data.error) || '撤回失败', 'err');
        }
      } catch (e) {
        setHint($('desktopGuardHint'), '撤回异常：' + e.message, 'err');
      } finally {
        btn.disabled = false;
      }
    });
  }

  function syncGuardLimitPresetActive(val) {
    var box = $('guardLimitPresets');
    if (!box) return;
    var num = parseInt(String(val == null ? '' : val), 10);
    var btns = box.querySelectorAll('[data-limit-preset]');
    for (var i = 0; i < btns.length; i++) {
      var p = parseInt(btns[i].getAttribute('data-limit-preset') || '-1', 10);
      btns[i].classList.toggle('is-active', !isNaN(num) && p === num);
    }
  }

  function setGuardPresetsDisabled(disabled) {
    var box = $('guardLimitPresets');
    if (!box) return;
    var btns = box.querySelectorAll('[data-limit-preset]');
    for (var i = 0; i < btns.length; i++) {
      btns[i].disabled = !!disabled;
    }
  }

  async function saveDesktopGuardConfig() {
    if (desktopGuardState.busy) return;
    var btnSaveGuardCfg = $('btnSaveDesktopGuardCfg');
    var hintEl = $('aiGuardHint') || $('desktopGuardHint');
    var chkHost = $('chkGuardHostFirst');
    var limitInp = $('inputGuardDailyLimit');
    var chkDlp = $('chkGuardDLPEnabled');
    var rawLimit = limitInp ? String(limitInp.value || '').trim() : '0';
    if (!/^\d+$/.test(rawLimit)) {
      setHint(hintEl, '每日对外共享软上限必须为 0 至 99999 的整数', 'err');
      return;
    }
    var dailyLimit = Number(rawLimit);
    if (!isFinite(dailyLimit) || dailyLimit < 0 || dailyLimit > 99999) {
      setHint(hintEl, '每日对外共享软上限必须在 0 至 99999 之间', 'err');
      return;
    }
    syncGuardLimitPresetActive(dailyLimit);
    desktopGuardState.busy = true;
    if (btnSaveGuardCfg) btnSaveGuardCfg.disabled = true;
    setGuardPresetsDisabled(true);
    setHint(hintEl, '正在保存护栏配置...', '');
    try {
      var res = await apiJSON('/api/desktop/v1/guard/config', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          host_first_enabled: chkHost ? !!chkHost.checked : true,
          daily_share_soft_limit: dailyLimit,
          dlp_enabled: chkDlp ? !!chkDlp.checked : true
        })
      });
      if (res.ok && res.data && res.data.guard) {
        desktopGuardState.busy = false;
        desktopGuardState.dirty = false;
        renderDesktopGuardStatus(res.data.guard);
        setHint(hintEl, '护栏配置已保存并持久化生效', 'ok');
      } else {
        setHint(hintEl, (res.data && res.data.error) || '保存失败', 'err');
      }
    } catch (e) {
      setHint(hintEl, '保存失败：' + e.message, 'err');
    } finally {
      desktopGuardState.busy = false;
      if (btnSaveGuardCfg) btnSaveGuardCfg.disabled = false;
      setGuardPresetsDisabled(false);
    }
  }

  var btnSaveGuardCfg = $('btnSaveDesktopGuardCfg');
  if (btnSaveGuardCfg) {
    btnSaveGuardCfg.addEventListener('click', saveDesktopGuardConfig);
  }
  var chkHostFirstEl = $('chkGuardHostFirst');
  if (chkHostFirstEl) {
    chkHostFirstEl.addEventListener('change', function () {
      desktopGuardState.dirty = true;
    });
  }
  var chkDlpEl = $('chkGuardDLPEnabled');
  if (chkDlpEl) {
    chkDlpEl.addEventListener('change', function () {
      desktopGuardState.dirty = true;
    });
  }
  var limitInputEl = $('inputGuardDailyLimit');
  if (limitInputEl) {
    limitInputEl.addEventListener('input', function () {
      desktopGuardState.dirty = true;
      syncGuardLimitPresetActive(this.value);
    });
    limitInputEl.addEventListener('change', function () {
      desktopGuardState.dirty = true;
      syncGuardLimitPresetActive(this.value);
    });
  }
  var limitPresetsBox = $('guardLimitPresets');
  if (limitPresetsBox) {
    limitPresetsBox.addEventListener('click', function (ev) {
      var btn = ev.target && ev.target.closest ? ev.target.closest('[data-limit-preset]') : null;
      if (!btn || desktopGuardState.busy) return;
      var presetVal = btn.getAttribute('data-limit-preset') || '0';
      if ($('inputGuardDailyLimit')) {
        $('inputGuardDailyLimit').value = presetVal;
      }
      desktopGuardState.dirty = true;
      syncGuardLimitPresetActive(presetVal);
      saveDesktopGuardConfig();
    });
  }

  // ========================= Stage 3 (v1.8.0): Unified Intent, Onboarding, Ext Trust, Value Stats, Hotkey, CapSync & Roam =========================
  var stage3State = {
    lastIntentResult: null,
    lastIntentQuery: '',
    pendingOnboardingKey: '',
    pendingExtTrustId: '',
    hotkeyBusy: false,
    capSyncLoaded: false
  };

  function routeDisplayLabel(route) {
    switch (String(route || '').toLowerCase()) {
      case 'browser': return '浏览器协同';
      case 'router': return '路由器配置';
      case 'desktop': return '本机工作区';
      case 'local_agent_cli': return '本机智能体';
      default: return route || '自动分拣';
    }
  }

  function formatGuardMinutes(mins) {
    var n = parseInt(mins, 10) || 0;
    if (n <= 0) return '0m';
    if (n < 60) return n + 'm';
    var h = Math.floor(n / 60);
    var m = n % 60;
    return m > 0 ? (h + 'h ' + m + 'm') : (h + 'h');
  }

  function renderIntentResult(res) {
    var card = $('intentResultCard');
    var routePill = $('intentRoutePill');
    var statusPill = $('intentStatusPill');
    var ansEl = $('intentResultAnswer');
    var metaEl = $('intentResultMeta');
    var saveBtn = $('btnIntentSaveRecipe');
    if (!card) return;

    stage3State.lastIntentResult = res || null;
    card.classList.remove('hidden');

    var route = (res && (res.route || (res.plan && res.plan.route))) || '';
    if (routePill) {
      routePill.textContent = routeDisplayLabel(route);
      routePill.className = 'pill';
    }

    var st = (res && res.status) || (res && res.ok ? 'executed' : 'failed');
    if (statusPill) {
      if (st === 'executed') {
        statusPill.textContent = '已完成';
        statusPill.className = 'pill ok';
      } else if (st === 'dry_run') {
        statusPill.textContent = 'Dry-Run 预览';
        statusPill.className = 'pill warn';
      } else if (st === 'pending_approval') {
        statusPill.textContent = '待人工确认';
        statusPill.className = 'pill warn';
      } else {
        statusPill.textContent = '执行受阻';
        statusPill.className = 'pill err';
      }
    }

    var answerText = (res && (res.answer || res.error)) || '已完成处理';
    if (ansEl) ansEl.textContent = answerText;

    var metaParts = [];
    if (res && res.receipt && res.receipt.receipt_id) {
      metaParts.push('回执 ' + res.receipt.receipt_id);
    }
    if (res && res.receipt && res.receipt.snapshot_id) {
      metaParts.push('已留存快照（可撤回）');
    }
    if (res && res.pending_approval && res.pending_approval.id) {
      metaParts.push('红档审批 ' + res.pending_approval.id + '（请前往设置页确认）');
    }
    if (res && res.dlp_hits > 0) {
      metaParts.push('端侧脱敏 ' + res.dlp_hits + ' 处');
    }
    if (res && res.duration_ms > 0) {
      metaParts.push(res.duration_ms + 'ms');
    }
    if (metaEl) {
      if (metaParts.length > 0) {
        metaEl.textContent = metaParts.join(' · ');
        metaEl.title = metaEl.textContent;
        metaEl.classList.remove('hidden');
      } else {
        metaEl.textContent = '';
        metaEl.classList.add('hidden');
      }
    }
    if (saveBtn) {
      saveBtn.disabled = !(res && res.ok);
    }
    setHint($('intentResultHint'), '', '');
  }

  async function submitIntentQuery() {
    var inp = $('intentQueryInput');
    var btn = $('btnIntentSubmit');
    if (!inp || !btn) return;
    var q = String(inp.value || '').trim();
    if (!q) {
      inp.focus();
      return;
    }
    stage3State.lastIntentQuery = q;
    btn.disabled = true;
    btn.textContent = '处理中...';
    try {
      var res = await apiJSON('/api/intent/plan', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ query: q })
      });
      renderIntentResult(res.data || { ok: false, status: 'failed', error: '请求失败' });
      refreshDesktopGuardStatus(true);
    } catch (e) {
      renderIntentResult({ ok: false, status: 'failed', error: '执行失败：' + e.message });
    } finally {
      btn.disabled = false;
      btn.textContent = '执行';
    }
  }

  if ($('btnIntentSubmit')) {
    $('btnIntentSubmit').addEventListener('click', submitIntentQuery);
  }
  if ($('intentQueryInput')) {
    $('intentQueryInput').addEventListener('keydown', function (ev) {
      if (ev.key === 'Enter' && !ev.shiftKey) {
        ev.preventDefault();
        submitIntentQuery();
      }
    });
  }
  if ($('btnIntentResultClose')) {
    $('btnIntentResultClose').addEventListener('click', function () {
      var card = $('intentResultCard');
      if (card) card.classList.add('hidden');
    });
  }
  if ($('btnIntentSaveRecipe')) {
    $('btnIntentSaveRecipe').addEventListener('click', async function () {
      var btn = this;
      var last = stage3State.lastIntentResult;
      var q = stage3State.lastIntentQuery || ($('intentQueryInput') ? String($('intentQueryInput').value || '').trim() : '');
      if (!q && (!last || !last.recipe_json)) return;
      btn.disabled = true;
      try {
        var name = q ? q.slice(0, 24) : '快捷配方';
        var res = await apiJSON('/api/intent/quick-recipes', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({
            name: name,
            query: q,
            route: (last && last.route) || '',
            recipe_json: (last && last.recipe_json) || ''
          })
        });
        if (res.ok && res.data && res.data.ok) {
          setHint($('intentResultHint'), '已存为免 Token 快捷配方，下次可直接复用', 'ok');
        } else {
          setHint($('intentResultHint'), (res.data && res.data.error) || '保存快捷配方失败', 'err');
        }
      } catch (e) {
        setHint($('intentResultHint'), '保存失败：' + e.message, 'err');
      } finally {
        btn.disabled = false;
      }
    });
  }

  function renderToolOnboardingBanner(status) {
    var banner = $('toolOnboardingBanner');
    var txt = $('toolOnboardingBannerText');
    if (!banner || !txt) return;
    var items = (status && Array.isArray(status.new_tools)) ? status.new_tools.filter(function (t) { return t && !t.aligned; }) : [];
    if (items.length === 0) {
      stage3State.pendingOnboardingKey = '';
      banner.classList.add('hidden');
      return;
    }
    var first = items[0];
    stage3State.pendingOnboardingKey = first.key || '';
    var label = first.name || first.key || 'AI 工具';
    txt.textContent = items.length > 1
      ? ('检测到新装 ' + label + ' 等 ' + items.length + ' 个 AI 工具，可一键对齐')
      : ('检测到新装 ' + label + '，可一键对齐 MCP 与防风控基线');
    txt.title = txt.textContent;
    banner.classList.remove('hidden');
  }

  if ($('btnOnboardingAlign')) {
    $('btnOnboardingAlign').addEventListener('click', async function () {
      var key = stage3State.pendingOnboardingKey;
      if (!key) return;
      var btn = this;
      btn.disabled = true;
      try {
        var res = await apiJSON('/api/onboarding/align', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ key: key })
        });
        if (res.data && res.data.status) {
          renderToolOnboardingBanner(res.data.status);
        }
        refreshDesktopGuardStatus(true);
      } catch (_) {
      } finally {
        btn.disabled = false;
      }
    });
  }
  if ($('btnOnboardingDismiss')) {
    $('btnOnboardingDismiss').addEventListener('click', async function () {
      var key = stage3State.pendingOnboardingKey;
      if (!key) return;
      var btn = this;
      btn.disabled = true;
      try {
        var res = await apiJSON('/api/onboarding/dismiss', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ key: key })
        });
        if (res.data && res.data.status) {
          renderToolOnboardingBanner(res.data.status);
        }
      } catch (_) {
      } finally {
        btn.disabled = false;
      }
    });
  }

  function renderExtTrustPending(list) {
    var banner = $('extTrustPendingBanner');
    var txt = $('extTrustBannerText');
    if (!banner || !txt) return;
    if (!Array.isArray(list) || list.length === 0) {
      stage3State.pendingExtTrustId = '';
      banner.classList.add('hidden');
      return;
    }
    var first = list[0];
    stage3State.pendingExtTrustId = first.request_id || '';
    var src = first.source_label || '本机浏览器助手';
    txt.textContent = src + ' 请求免输码继承路由器凭证，是否允许？';
    txt.title = txt.textContent;
    banner.classList.remove('hidden');
  }

  async function decideExtTrust(approve) {
    var reqId = stage3State.pendingExtTrustId;
    if (!reqId) return;
    var b1 = $('btnExtTrustApprove');
    var b2 = $('btnExtTrustReject');
    if (b1) b1.disabled = true;
    if (b2) b2.disabled = true;
    try {
      await apiJSON('/api/ext/trust/decide', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ request_id: reqId, approve: !!approve })
      });
      var pend = await apiJSON('/api/ext/trust/pending');
      renderExtTrustPending(pend.data && pend.data.pending);
    } catch (_) {
    } finally {
      if (b1) b1.disabled = false;
      if (b2) b2.disabled = false;
    }
  }
  if ($('btnExtTrustApprove')) {
    $('btnExtTrustApprove').addEventListener('click', function () { decideExtTrust(true); });
  }
  if ($('btnExtTrustReject')) {
    $('btnExtTrustReject').addEventListener('click', function () { decideExtTrust(false); });
  }

  function renderWeeklyValueStats(stats) {
    if (!stats) return;
    if ($('weeklyValueWeekPill') && stats.week_key) {
      $('weeklyValueWeekPill').textContent = stats.week_key;
    }
    if ($('valStatGuardTime')) $('valStatGuardTime').textContent = formatGuardMinutes(stats.guard_minutes);
    if ($('valStatAutoHeals')) $('valStatAutoHeals').textContent = String(stats.auto_heals || 0);
    if ($('valStatSharedCalls')) $('valStatSharedCalls').textContent = String(stats.shared_cli_saved_calls || 0);
    if ($('valStatDlpHits')) $('valStatDlpHits').textContent = String(stats.dlp_interceptions || 0);
  }

  function renderHotkeyStatus(st) {
    if (!st) return;
    var pill = $('hotkeyStatusPill');
    var chk = $('chkHotkeyEnabled');
    var inp = $('inputHotkeyCombo');
    if (pill) {
      if (!st.enabled) {
        pill.textContent = '热键未启用';
        pill.className = 'pill';
      } else if (st.conflict) {
        pill.textContent = '热键冲突';
        pill.className = 'pill err';
      } else if (st.active) {
        pill.textContent = '热键已生效';
        pill.className = 'pill ok';
      } else {
        pill.textContent = '热键待命';
        pill.className = 'pill';
      }
      pill.title = st.message || '';
    }
    if (!stage3State.hotkeyBusy) {
      if (chk) chk.checked = !!st.enabled;
      if (inp && document.activeElement !== inp && st.combo) {
        inp.value = st.combo;
      }
    }
  }

  if ($('btnSaveHotkey')) {
    $('btnSaveHotkey').addEventListener('click', async function () {
      var btn = this;
      var chk = $('chkHotkeyEnabled');
      var inp = $('inputHotkeyCombo');
      var combo = inp ? String(inp.value || '').trim() : 'Alt+Shift+A';
      stage3State.hotkeyBusy = true;
      btn.disabled = true;
      setHint($('hotkeyHint'), '正在保存并应用全局热键...', '');
      try {
        var res = await apiJSON('/api/hotkey/config', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({
            enabled: chk ? !!chk.checked : true,
            combo: combo
          })
        });
        if (res.ok && res.data && res.data.ok) {
          stage3State.hotkeyBusy = false;
          renderHotkeyStatus(res.data.status);
          var msg = (res.data.status && res.data.status.message) || '全局热键已保存并持久化';
          setHint($('hotkeyHint'), msg, (res.data.status && res.data.status.conflict) ? 'warn' : 'ok');
        } else {
          setHint($('hotkeyHint'), (res.data && res.data.error) || '保存热键失败', 'err');
        }
      } catch (e) {
        setHint($('hotkeyHint'), '保存热键失败：' + e.message, 'err');
      } finally {
        stage3State.hotkeyBusy = false;
        btn.disabled = false;
      }
    });
  }

  function renderCapabilitySync(recipes, samples, offline) {
    var sumEl = $('capSyncSummary');
    var listEl = $('capSyncList');
    var teamList = Array.isArray(recipes) ? recipes : [];
    var sampleList = Array.isArray(samples) ? samples : [];
    if (sumEl) {
      sumEl.textContent = '团队配方 ' + teamList.length + ' 条 · 纯白内置样板 ' + sampleList.length + ' 条' + (offline ? '（离线缓存态）' : '（已同步）');
    }
    if (!listEl) return;
    var combined = teamList.length > 0 ? teamList.slice(0, 4) : sampleList.slice(0, 4);
    if (combined.length === 0) {
      listEl.innerHTML = '<div class="router-sub">暂无同步配方</div>';
      return;
    }
    listEl.innerHTML = combined.map(function (item) {
      var targetTag = routeDisplayLabel(item.target || 'desktop');
      var name = escHTML(item.name || item.id || '未命名配方');
      var desc = escHTML(item.description || '');
      return '<div class="compact-row" title="' + desc + '">' +
        '<span class="row-dot on"></span>' +
        '<span class="row-name">' + name + '</span>' +
        '<span class="pill">' + escHTML(targetTag) + '</span>' +
        '</div>';
    }).join('');
  }

  async function refreshCapabilitySync() {
    try {
      var r1 = await apiJSON('/api/capabilities/recipes');
      var r2 = await apiJSON('/api/capabilities/samples');
      var recipes = (r1.data && Array.isArray(r1.data.recipes)) ? r1.data.recipes : [];
      var samples = (r2.data && Array.isArray(r2.data.samples)) ? r2.data.samples : [];
      renderCapabilitySync(recipes, samples, !!(r1.data && r1.data.offline));
      stage3State.capSyncLoaded = true;
    } catch (_) {}
  }

  if ($('btnCapSyncRefresh')) {
    $('btnCapSyncRefresh').addEventListener('click', async function () {
      var btn = this;
      btn.disabled = true;
      try {
        await refreshCapabilitySync();
      } finally {
        btn.disabled = false;
      }
    });
  }

  if ($('btnRoamBackup')) {
    $('btnRoamBackup').addEventListener('click', async function () {
      var btn = this;
      btn.disabled = true;
      setHint($('roamProfileHint'), '正在打包纯白偏好并备份到路由器...', '');
      try {
        var res = await apiJSON('/api/profile/roam/backup', { method: 'POST' });
        if (res.ok && res.data && res.data.ok) {
          setHint($('roamProfileHint'), res.data.message || '已备份到路由器', 'ok');
        } else {
          setHint($('roamProfileHint'), (res.data && res.data.error) || '备份失败', 'err');
        }
      } catch (e) {
        setHint($('roamProfileHint'), '备份失败：' + e.message, 'err');
      } finally {
        btn.disabled = false;
      }
    });
  }
  if ($('btnRoamRestore')) {
    $('btnRoamRestore').addEventListener('click', async function () {
      var btn = this;
      btn.disabled = true;
      setHint($('roamProfileHint'), '正在从路由器拉取并校验纯白漫游配置...', '');
      try {
        var res = await apiJSON('/api/profile/roam/restore', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: '{}'
        });
        if (res.ok && res.data && res.data.ok) {
          setHint($('roamProfileHint'), res.data.message || '已从路由器恢复配置', 'ok');
          refreshStage3Status(true);
          refreshDesktopGuardStatus(true);
        } else {
          setHint($('roamProfileHint'), (res.data && res.data.error) || '恢复失败', 'err');
        }
      } catch (e) {
        setHint($('roamProfileHint'), '恢复失败：' + e.message, 'err');
      } finally {
        btn.disabled = false;
      }
    });
  }
  if ($('btnRoamExport')) {
    $('btnRoamExport').addEventListener('click', async function () {
      var btn = this;
      btn.disabled = true;
      setHint($('roamProfileHint'), '正在生成纯白漫游配置包...', '');
      try {
        var res = await apiJSON('/api/profile/roam/export');
        if (res.ok && res.data && res.data.json) {
          var blob = new Blob([res.data.json], { type: 'application/json;charset=utf-8' });
          var url = URL.createObjectURL(blob);
          var a = document.createElement('a');
          a.href = url;
          a.download = 'cairn-profile-roam.json';
          document.body.appendChild(a);
          a.click();
          document.body.removeChild(a);
          setTimeout(function () { URL.revokeObjectURL(url); }, 1000);
          setHint($('roamProfileHint'), '已导出纯白配置文件 cairn-profile-roam.json（零密钥、零路径）', 'ok');
        } else {
          setHint($('roamProfileHint'), (res.data && res.data.error) || '导出失败', 'err');
        }
      } catch (e) {
        setHint($('roamProfileHint'), '导出失败：' + e.message, 'err');
      } finally {
        btn.disabled = false;
      }
    });
  }

  async function refreshStage3Status(forceCapSync) {
    try {
      var vs = await apiJSON('/api/value-stats');
      if (vs.ok && vs.data && vs.data.stats) renderWeeklyValueStats(vs.data.stats);
    } catch (_) {}
    try {
      var ob = await apiJSON('/api/onboarding/status');
      if (ob.ok && ob.data && ob.data.status) renderToolOnboardingBanner(ob.data.status);
    } catch (_) {}
    try {
      var et = await apiJSON('/api/ext/trust/pending');
      if (et.ok && et.data) renderExtTrustPending(et.data.pending);
    } catch (_) {}
    try {
      var hk = await apiJSON('/api/hotkey/status');
      if (hk.ok && hk.data && hk.data.status) renderHotkeyStatus(hk.data.status);
    } catch (_) {}
    if (forceCapSync || !stage3State.capSyncLoaded) {
      refreshCapabilitySync();
    }
  }

  refreshAll(true);
  pollSelfUpdateStatus(true);
  setTimeout(function () { pollSelfUpdateStatus(false); }, 2500);
  setInterval(function () { refreshAll(false); }, 5000);

  try {
    var qs = new URLSearchParams(window.location.search || '');
    if (qs.get('open') === 'ai') {
      setActiveTab('overview', false);
      openAIDrawer('');
      if (window.history && window.history.replaceState) {
        window.history.replaceState(null, '', window.location.pathname || '/');
      }
    }
  } catch (_) {}
})();
</script>
</body>
</html>
`
