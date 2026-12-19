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
    otherDevices: [],
    otherDevicesExpanded: false,
    lanDevicesHintText: '',
    lastLanFetchMs: 0,
    lastComputeFetchMs: 0,
    updatePhase: 'idle',
    updateLatestVer: '',
    rlPairExpanded: false,
    rlSnap: null,
    ucDrawerExpanded: false,
    activeTab: 'connect',
    lanDeviceCount: 0,
    readyEngineCount: 0
  };

  function updateDevicesTabBadge() {
    var badge = $('tabDevicesBadge');
    if (!badge) return;
    var cnt = state.lanDeviceCount > 0 ? state.lanDeviceCount : state.readyEngineCount;
    if (cnt > 0) {
      badge.textContent = String(cnt);
      badge.classList.remove('hidden');
      badge.title = '在线设备 ' + state.lanDeviceCount + ' 台 · 本机就绪引擎 ' + state.readyEngineCount + ' 个';
    } else {
      badge.textContent = '0';
      badge.classList.add('hidden');
    }
  }

  function setActiveTab(tab, persist) {
    var valid = { connect: 1, devices: 1, settings: 1 };
    if (!valid[tab]) tab = 'connect';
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
    if (tab === 'devices') {
      refreshLanDevices(false);
      refreshComputeEngines(false);
    }
  }

  function $(id) { return document.getElementById(id); }

  function escHTML(s) {
    return String(s || '').replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;');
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
    if (!resp.ok && data && !data.error) {
      data.error = 'HTTP ' + resp.status;
    }
    return { ok: resp.ok && data.ok !== false, status: resp.status, data: data };
  }

  function renderSavedRouters(routers) {
    var box = $('savedRoutersList');
    if (!box) return;
    if (!Array.isArray(routers) || routers.length === 0) {
      box.className = 'compact-list hidden';
      box.innerHTML = '';
      return;
    }
    // Show compact switcher list when multiple routers exist or to expose quick status.
    if (routers.length <= 1) {
      box.className = 'compact-list hidden';
      box.innerHTML = '';
      return;
    }
    box.className = 'compact-list';
    box.innerHTML = routers.map(function (r) {
      var id = escHTML(r.id);
      var name = escHTML(r.name || ('成蹊路由器 (' + r.router_ip + ')'));
      var ip = escHTML(r.router_ip + (r.router_port && r.router_port !== 80 ? ':' + r.router_port : ''));
      var actions = r.active
        ? '<span class="pill ok">当前</span>'
        : '<button type="button" class="btn btn-xs" data-router-switch="' + id + '">切换</button>'
          + '<button type="button" class="btn btn-xs btn-ghost-danger" data-router-del="' + id + '">删除</button>';
      return '<div class="compact-row' + (r.active ? ' active' : '') + '">'
        + '<span class="row-dot' + (r.active ? ' on' : '') + '"></span>'
        + '<span class="row-name" title="' + name + '">' + name + '</span>'
        + '<span class="row-ip" title="路由器地址">' + ip + '</span>'
        + actions
        + '</div>';
    }).join('');
  }

  function renderStatus(snap) {
    if (!snap) return;
    var verEl = $('helperVersionPill');
    if (verEl) verEl.textContent = snap.version_display || snap.version || 'Cairn Helper';

    var hostEl = $('hostIdentityText');
    if (hostEl) hostEl.textContent = (snap.client_name || '本机') + ' · 静默桥接';

    var ipInput = $('pairRouterIpInput');
    if (ipInput && !ipInput.value && snap.router_ip) {
      ipInput.value = snap.router_ip;
    }

    state.routerUrl = snap.router_url || (snap.router_ip ? ('http://' + snap.router_ip + (snap.router_port && snap.router_port !== 80 ? ':' + snap.router_port : '')) : '');
    state.paired = !!(snap.paired || snap.has_creds);

    var dot = $('headerOnlineDot');
    var busSt = String(snap.bus_state || 'disconnected');
    if (busSt === 'connected') {
      dot.className = 'brand-dot online';
      setPill($('routerOnlinePill'), '已连接', 'ok');
      setPill($('busStatePill'), '工具总线在线', 'ok');
      // Auto-clear stale pairing error once connected.
      setHint($('pairHintText'), '', '');
    } else if (busSt === 'connecting' || snap.pairing) {
      dot.className = 'brand-dot warn';
      setPill($('routerOnlinePill'), snap.pairing ? '配对中' : '连接中', 'warn');
      setPill($('busStatePill'), '重连中', 'warn');
    } else if (busSt === 'auth_expired') {
      dot.className = 'brand-dot warn';
      setPill($('routerOnlinePill'), '需重新配对', 'err');
      setPill($('busStatePill'), '凭证失效', 'err');
    } else {
      dot.className = 'brand-dot';
      setPill($('routerOnlinePill'), state.paired ? '离线' : '未配对', state.paired ? 'warn' : '');
      setPill($('busStatePill'), '离线', '');
    }

    $('routerDisplayName').textContent = snap.router_ip ? ('成蹊路由器 (' + snap.router_ip + ')') : '成蹊路由器';
    var subText = '';
    if (busSt === 'connected') {
      subText = snap.bus_detail || '已安全连接至成蹊路由器';
    } else {
      subText = snap.pair_message || snap.bus_detail || (state.paired ? '已配对，等待链路就绪' : '请先与路由器完成配对');
    }
    $('routerStatusSub').textContent = subText;

    var busDetail = $('busDetailText');
    if (busDetail) {
      if (snap.last_tool_call) {
        busDetail.textContent = '最近远程协同：' + snap.last_tool_call;
      } else if (busSt === 'connected') {
        busDetail.textContent = '已就绪 · 路由器后台可直接遥控本机 AI 接入、算力共享、环境对齐与独立工作舱。';
      } else {
        busDetail.textContent = '工具总线在线后，所有本机协同能力均在路由器后台统一操控。';
      }
    }

    renderSavedRouters(snap.saved_routers || []);

    var pairBox = $('pairDrawerCard');
    var showPair = !state.paired || busSt === 'auth_expired' || state.pairExpandedManual;
    if (pairBox) {
      pairBox.className = showPair ? 'pair-box' : 'pair-box hidden';
    }
    var toggleBtn = $('btnTogglePairBox');
    if (toggleBtn) {
      toggleBtn.textContent = showPair ? '收起' : '+ 添加路由器';
    }

    var chkAuto = $('chkAutoStart');
    if (chkAuto) chkAuto.checked = !!snap.auto_start;
    var chkMute = $('chkMuteNotif');
    if (chkMute) chkMute.checked = !!snap.mute_notifications;
  }

  function renderRoaming(st) {
    if (!st) return;
    if (st.local_entry_url || st.unified_entry_url) {
      state.optimalAdminUrl = st.local_entry_url || st.unified_entry_url;
    } else {
      state.optimalAdminUrl = '';
    }
    var chk = $('chkRoamingAuto');
    if (chk) chk.checked = !!(st.tun_mode_enabled || st.auto_tunnel_enabled);

    var pill = $('roamingStatePill');
    var sub = $('roamingServiceSub');
    var isFullTun = !!(st.tun_active || st.mode === 'easytier_tun');
    var isDegradedNoTun = !isFullTun && !!(st.tun_degraded || st.mode === 'tunnel' || (st.tunnel_connected && !st.tun_active) || (st.tunnel_running && !st.tun_active && st.mode !== 'connecting'));
    var isConnecting = st.mode === 'connecting';
    var isHomeLan = !!(st.in_home_lan || st.mode === 'direct_lan' || st.roaming_state === 'at_home_lan');
    var prevDegraded = state.tunDegraded;
    state.tunDegraded = isDegradedNoTun;

    if (isFullTun && (st.tunnel_connected || st.tun_active)) {
      setPill(pill, '漫游隧道已通', 'ok');
      var vipPrefix = st.tun_virtual_ip ? ('虚拟网卡 ' + st.tun_virtual_ip + ' · ') : '';
      sub.textContent = vipPrefix + '异地安全通道运行中 · 支持原 IP / 远程桌面';
    } else if (isDegradedNoTun) {
      setPill(pill, '仅后台隧道已通', 'warn');
      sub.textContent = st.tun_fallback_error
        ? ('原 IP 透传 / 远程桌面暂不可用（' + st.tun_fallback_error + '）')
        : '原 IP 透传 / 远程桌面暂不可用，正在等待服务恢复或可重开开关恢复';
    } else if (isConnecting) {
      setPill(pill, '连接中', 'warn');
      sub.textContent = st.service_status_text || '正在建立异地安全隧道...';
    } else if (isHomeLan) {
      setPill(pill, '局域网直连', 'ok');
      sub.textContent = '当前位于家里局域网，离家后自动接管';
    } else if (st.service_installed) {
      setPill(pill, st.tun_mode_enabled ? '待命' : '已关闭', '');
      sub.textContent = st.service_status_text || st.status_text || 'CairnRoamingSvc 服务已安装';
    } else {
      setPill(pill, '未启用', '');
      sub.textContent = '开启后离家自动建立加密通道连回家中路由器';
    }

    var repairBar = $('roamingRepairBar');
    var repairText = $('roamingRepairText');
    var showRepair = !isFullTun && (isDegradedNoTun || !!st.service_needs_repair || (!!st.service_installed && !st.service_running && st.service_scm_state !== 'start_pending'));
    if (repairBar) {
      repairBar.className = showRepair ? 'repair-bar' : 'repair-bar hidden';
      if (repairText && showRepair) {
        if (st.service_path_mismatch) {
          repairText.textContent = '后台服务路径已变更，点击一键修复并恢复原 IP 透传';
        } else if (st.service_scm_state === 'stopped') {
          repairText.textContent = '后台漫游服务已停止，点击一键启动并恢复原 IP 透传';
        } else {
          repairText.textContent = '当前仅后台隧道已通，点击可一键启动/修复服务';
        }
      }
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
    if (!listEl) return;
    if (errMsg) {
      setPill(cntPill, '未获取', '');
      listEl.innerHTML = '<div class="router-sub">' + escHTML(errMsg) + '</div>';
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
    } else {
      var rdpDisabledAttr = state.tunDegraded
        ? ' disabled title="当前仅后台隧道已通，请先点击上方「一键启动/修复服务」恢复原 IP 透传"'
        : ' title="使用系统远程桌面 (mstsc) 连接该设备"';
      listEl.innerHTML = arr.map(function (d) {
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
          actionHtml = '<span class="pill">成蹊节点</span>';
        }
        return '<div class="compact-row' + (d.is_self ? ' active' : '') + '">'
          + '<span class="row-dot' + (d.online ? ' on' : '') + '"></span>'
          + '<span class="row-name" title="' + name + '">' + name + '</span>'
          + (ip ? '<span class="row-ip" data-copy-ip="' + ip + '" title="点击复制 IP">' + ip + '</span>' : '')
          + actionHtml
          + '</div>';
      }).join('');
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
    var cliEngines = engines.filter(function (e) { return e && e.kind === 'cli'; });
    if (cliEngines.length === 0) {
      setPill(pillEl, '未检测到', '');
      listEl.innerHTML = '<div class="router-sub">暂未检测到官方 AI CLI 引擎</div>';
      return;
    }
    var readyCnt = 0;
    listEl.innerHTML = cliEngines.map(function (e) {
      var id = String(e.id || '');
      var fb = CLI_ONBOARDING_FALLBACK[id] || { name: e.label || id, install: '', login: '' };
      var displayName = fb.name || e.label || id;
      var installCmd = e.install_cmd || fb.install || '';
      var loginCmd = e.login_cmd || fb.login || '';
      var detail = escHTML(e.detail || '');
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
        return '<div class="compact-row" title="' + detail + '">'
          + '<span class="row-dot warn"></span>'
          + '<span class="row-name">' + escHTML(displayName) + '</span>'
          + '<span class="row-status warn">未登录</span>'
          + '<button type="button" class="btn btn-xs btn-warn" data-cli-login="' + escHTML(id) + '" data-cli-name="' + escHTML(displayName) + '" title="打开终端运行 ' + escHTML(loginCmd) + ' 完成登录">打开登录终端</button>'
          + '</div>';
      }
      return '<div class="compact-row" title="' + detail + '">'
        + '<span class="row-dot"></span>'
        + '<span class="row-name">' + escHTML(displayName) + '</span>'
        + '<span class="row-status">未安装</span>'
        + '<button type="button" class="btn btn-xs" data-cli-install="' + escHTML(installCmd) + '" data-cli-name="' + escHTML(displayName) + '" title="' + escHTML(installCmd) + '">复制安装命令</button>'
        + '</div>';
    }).join('');
    state.readyEngineCount = readyCnt;
    updateDevicesTabBadge();
    setPill(pillEl, readyCnt + '/' + cliEngines.length + ' 就绪', readyCnt > 0 ? 'ok' : '');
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
    var routers = Array.isArray(snap.routers) ? snap.routers : [];
    var active = snap.active_router || null;
    var pill = $('rlStatusPill');

    if (active) {
      var modeLabel = active.link_mode === 'relay' ? '中继' : 'P2P';
      var msLabel = active.latency_ms ? (active.latency_ms + 'ms ') : '';
      setPill(pill, '已连接 · ' + msLabel + modeLabel, 'ok');
    } else if (routers.length > 0) {
      setPill(pill, routers.length + ' 台已绑定', '');
    } else {
      setPill(pill, '未绑定', '');
    }

    var listEl = $('rlRoutersList');
    if (listEl) {
      if (routers.length === 0) {
        listEl.innerHTML = '<div class="router-sub">点击下方「+ 绑定新路由器」输入 6 位配对码即可接入</div>';
      } else {
        listEl.innerHTML = routers.map(function (r) {
          var id = escHTML(r.router_id);
          var name = escHTML(r.router_name || r.router_url || r.router_id);
          var dotCls = 'row-dot';
          var metaText = '未连接';
          var metaCls = 'rl-meta';
          var actionBtn = '';
          if (r.active || r.status === 'connected') {
            dotCls = 'row-dot on';
            metaText = (r.latency_ms ? (r.latency_ms + 'ms ') : '') + (r.link_mode === 'relay' ? '中继' : 'P2P');
            metaCls = 'rl-meta ok';
            actionBtn = '<button type="button" class="btn btn-xs btn-primary" data-rl-disconnect="' + id + '" title="点击断开">已连接</button>';
          } else if (r.status === 'revoked') {
            dotCls = 'row-dot err';
            metaText = '已移除';
            metaCls = 'rl-meta err';
            actionBtn = '<button type="button" class="btn btn-xs" disabled title="已被路由器移除，请重新配对">已移除</button>';
          } else if (r.status === 'disabled') {
            dotCls = 'row-dot warn';
            metaText = '已暂停';
            metaCls = 'rl-meta warn';
            actionBtn = '<button type="button" class="btn btn-xs" data-rl-connect="' + id + '" title="已被路由器暂停接入，恢复后可重连">重试</button>';
          } else {
            actionBtn = '<button type="button" class="btn btn-xs" data-rl-connect="' + id + '">连接</button>';
          }
          var tip = escHTML((r.router_name || '') + ' · ' + (r.virtual_ip || r.router_url || '') + (r.status_message ? (' (' + r.status_message + ')') : ''));
          return '<div class="compact-row' + (r.active ? ' active' : '') + '" title="' + tip + '">'
            + '<span class="' + dotCls + '"></span>'
            + '<span class="row-name">' + name + '</span>'
            + '<span class="' + metaCls + '">' + escHTML(metaText) + '</span>'
            + actionBtn
            + '<button type="button" class="btn-icon-del" data-rl-unbind="' + id + '" title="解绑该路由器">×</button>'
            + '</div>';
        }).join('');
      }
    }

    var lanBtn = $('btnRlModeLan');
    var exitBtn = $('btnRlModeExit');
    var curMode = snap.traffic_mode === 'exit' ? 'exit' : 'lan';
    var exitAllowed = active ? !!active.allow_exit_node : false;
    if (lanBtn) {
      lanBtn.className = 'seg-btn' + (curMode === 'lan' ? ' active' : '');
    }
    if (exitBtn) {
      exitBtn.className = 'seg-btn' + (curMode === 'exit' && exitAllowed ? ' active' : '');
      exitBtn.disabled = !active || !exitAllowed;
      exitBtn.title = !active
        ? '请先连接一台路由器'
        : (exitAllowed ? '本机流量借用该路由器出口上网' : '路由器未开启出口权限，仅支持仅连内网');
    }

    var qWrap = $('rlQuickServicesSection');
    var qTitle = $('rlQuickServicesTitle');
    var qList = $('rlQuickServicesList');
    var svcs = Array.isArray(snap.quick_services) ? snap.quick_services : [];
    if (qWrap && qList) {
      if (active && svcs.length > 0) {
        qWrap.className = 'rl-quick-wrap';
        if (qTitle) qTitle.textContent = '快捷直达（' + (active.router_name || '当前路由') + '）';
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
        qWrap.className = 'rl-quick-wrap hidden';
        qList.innerHTML = '';
      }
    }

    var chkAutoConn = $('chkRemoteLanAutoConnect');
    if (chkAutoConn) chkAutoConn.checked = !!snap.auto_connect_last;

    var urlInput = $('rlPairRouterUrlInput');
    if (urlInput && !urlInput.value) {
      urlInput.value = state.routerUrl || 'http://192.168.101.1';
    }

    if (snap.notice) {
      setHint($('rlHintText'), snap.notice, snap.noticeLevel || snap.notice_level || '');
    }
  }

  function renderComputeBadge(st) {
    var el = $('rlComputeBadge');
    if (!el || !st) return;
    if (st.authorized || st.running) {
      el.textContent = '算力共享：已就绪';
      el.className = 'rl-meta ok';
    } else {
      el.textContent = '算力共享：待开启';
      el.className = 'rl-meta';
    }
  }

  async function refreshAll() {
    try {
      var res = await apiJSON('/api/status');
      renderStatus(res.data);
    } catch (_) {}
    try {
      var rl = await apiJSON('/api/remote-lan/status');
      renderRemoteLan(rl.data);
    } catch (_) {}
    try {
      var cg = await apiJSON('/api/compute/status');
      renderComputeBadge(cg.data);
    } catch (_) {}
    try {
      var r = await apiJSON('/api/roaming-service/status');
      renderRoaming(r.data);
    } catch (_) {}
    refreshLanDevices(false);
    refreshComputeEngines(false);
  }

  $('btnToggleRlPair').addEventListener('click', function () {
    state.rlPairExpanded = !state.rlPairExpanded;
    var box = $('rlPairDrawer');
    if (box) box.className = state.rlPairExpanded ? 'pair-box' : 'pair-box hidden';
    this.textContent = state.rlPairExpanded ? '收起绑定' : '+ 绑定新路由器';
    var urlIn = $('rlPairRouterUrlInput');
    if (state.rlPairExpanded && urlIn && !urlIn.value) {
      urlIn.value = state.routerUrl || 'http://192.168.101.1';
    }
  });

  $('btnRlPairSubmit').addEventListener('click', async function () {
    var btn = this;
    var rUrl = ($('rlPairRouterUrlInput').value || '').trim() || 'http://192.168.101.1';
    var code = ($('rlPairCodeInput').value || '').trim();
    if (!code) {
      setHint($('rlHintText'), '请输入路由器生成的 6 位配对码', 'err');
      return;
    }
    btn.disabled = true;
    setHint($('rlHintText'), '正在配对并同步组网配置...', '');
    try {
      var res = await apiJSON('/api/remote-lan/pair', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ router_url: rUrl, pair_code: code })
      });
      if (res.data && res.data.status) renderRemoteLan(res.data.status);
      if (res.ok) {
        $('rlPairCodeInput').value = '';
        state.rlPairExpanded = false;
        $('rlPairDrawer').className = 'pair-box hidden';
        $('btnToggleRlPair').textContent = '+ 绑定新路由器';
        setHint($('rlHintText'), '绑定成功，已自动连接并同步快捷直达服务！', 'ok');
      } else {
        setHint($('rlHintText'), (res.data && res.data.error) || '配对失败', 'err');
      }
    } catch (e) {
      setHint($('rlHintText'), '配对失败：' + e.message, 'err');
    } finally {
      btn.disabled = false;
    }
  });

  $('rlRoutersList').addEventListener('click', async function (ev) {
    var connBtn = ev.target.closest('[data-rl-connect]');
    if (connBtn) {
      var rid = connBtn.getAttribute('data-rl-connect');
      connBtn.disabled = true;
      connBtn.textContent = '连接中';
      try {
        var res = await apiJSON('/api/remote-lan/connect', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ router_id: rid })
        });
        if (res.data && res.data.status) renderRemoteLan(res.data.status);
        if (!res.ok) {
          setHint($('rlHintText'), (res.data && res.data.error) || '连接失败', 'err');
        }
      } catch (e) {
        setHint($('rlHintText'), '连接失败：' + e.message, 'err');
      }
      return;
    }
    var discBtn = ev.target.closest('[data-rl-disconnect]');
    if (discBtn) {
      discBtn.disabled = true;
      try {
        var dres = await apiJSON('/api/remote-lan/disconnect', { method: 'POST' });
        if (dres.data && dres.data.status) renderRemoteLan(dres.data.status);
      } catch (_) {}
      return;
    }
    var unbindBtn = ev.target.closest('[data-rl-unbind]');
    if (unbindBtn) {
      var uid = unbindBtn.getAttribute('data-rl-unbind');
      unbindBtn.disabled = true;
      try {
        var ures = await apiJSON('/api/remote-lan/unbind', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ router_id: uid })
        });
        if (ures.data && ures.data.status) renderRemoteLan(ures.data.status);
      } catch (_) {}
    }
  });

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
        setHint($('rlHintText'), (res.data && res.data.error) || '切换流量模式失败', 'err');
      }
    } catch (e) {
      setHint($('rlHintText'), '切换失败：' + e.message, 'err');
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
        setHint($('rlHintText'), (res.data && res.data.message) || '已打开快捷服务', 'ok');
      } else {
        setHint($('rlHintText'), (res.data && res.data.error) || '打开失败', 'err');
      }
    } catch (e) {
      setHint($('rlHintText'), '打开失败：' + e.message, 'err');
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

  $('btnTogglePairBox').addEventListener('click', function () {
    state.pairExpandedManual = !state.pairExpandedManual;
    var box = $('pairDrawerCard');
    var hidden = box.classList.contains('hidden');
    box.className = hidden ? 'pair-box' : 'pair-box hidden';
    this.textContent = hidden ? '收起' : '+ 添加路由器';
  });

  $('savedRoutersList').addEventListener('click', async function (ev) {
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
    setHint($('pairHintText'), '已向路由器发送配对请求，请在路由器后台确认...', '');
    try {
      var res = await apiJSON('/api/pair/start', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ router_ip: ip })
      });
      if (res.ok) {
        setHint($('pairHintText'), '配对请求已发起，请前往路由器「异地组网 → 设备配对」批准。', 'ok');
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

  $('btnPairCodeClaim').addEventListener('click', async function () {
    var btn = this;
    var ip = ($('pairRouterIpInput').value || '').trim();
    var code = ($('pairCodeInput').value || '').trim();
    if (!code) {
      setHint($('pairHintText'), '请输入路由器后台显示的 8 位配对码（如 ABCD-EFGH）', 'err');
      return;
    }
    btn.disabled = true;
    setHint($('pairHintText'), '正在验证配对码...', '');
    try {
      var res = await apiJSON('/api/pair/code', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ router_ip: ip, code: code })
      });
      if (res.ok) {
        state.pairExpandedManual = false;
        $('pairCodeInput').value = '';
        setHint($('pairHintText'), '配对成功，工具总线正在接入！', 'ok');
        if (res.data.status) renderStatus(res.data.status);
        refreshLanDevices(true);
      } else {
        setHint($('pairHintText'), res.data.error || '配对码无效或已过期', 'err');
      }
    } catch (e) {
      setHint($('pairHintText'), '配对失败：' + e.message, 'err');
    } finally {
      btn.disabled = false;
    }
  });

  $('chkRoamingAuto').addEventListener('change', async function () {
    var enabled = !!this.checked;
    try {
      var res = await apiJSON('/api/roaming-service/toggle', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ enabled: enabled })
      });
      if (res.data && res.data.status) {
        renderRoaming(res.data.status);
      }
      if (!res.ok) {
        setHint($('ucHintText'), res.data.error || '切换漫游服务失败', 'err');
      } else {
        setHint($('ucHintText'), enabled ? '已开启离家自动回家漫游' : '已关闭自动漫游', 'ok');
      }
    } catch (e) {
      setHint($('ucHintText'), '切换失败：' + e.message, 'err');
    }
  });

  $('btnRepairRoamingSvc').addEventListener('click', async function () {
    var btn = this;
    btn.disabled = true;
    btn.textContent = '正在启动/修复...';
    setHint($('ucHintText'), '正在请求管理员权限启动/修复 CairnRoamingSvc 服务...', '');
    try {
      var res = await apiJSON('/api/roaming-service/install', { method: 'POST' });
      if (res.data && res.data.status) {
        renderRoaming(res.data.status);
      }
      if (res.ok) {
        setHint($('ucHintText'), (res.data && res.data.message) || '服务已启动，正在自动切回原 IP 透传模式！', 'ok');
        setTimeout(refreshAll, 1200);
      } else {
        setHint($('ucHintText'), (res.data && res.data.error) || '启动/修复服务失败', 'err');
      }
    } catch (e) {
      setHint($('ucHintText'), '启动/修复失败：' + e.message, 'err');
    } finally {
      btn.disabled = false;
      btn.textContent = '一键启动/修复服务';
    }
  });

  $('btnApplyUniversalCode').addEventListener('click', async function () {
    var btn = this;
    var code = ($('ucCodeInput').value || '').trim();
    if (!code) {
      setHint($('ucHintText'), '请粘贴 cairn-roam:// 或 cairn-assist:// 接入码', 'err');
      return;
    }
    btn.disabled = true;
    setHint($('ucHintText'), '正在解析并建立加密连接...', '');
    try {
      var res = await apiJSON('/api/universal-code/apply', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ code: code })
      });
      if (res.ok) {
        $('ucCodeInput').value = '';
        setHint($('ucHintText'), res.data.message || '接入成功！', 'ok');
        refreshAll();
      } else {
        setHint($('ucHintText'), res.data.error || '接入码无效或连接失败', 'err');
      }
    } catch (e) {
      setHint($('ucHintText'), '接入失败：' + e.message, 'err');
    } finally {
      btn.disabled = false;
    }
  });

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

  $('otherDevicesToggle').addEventListener('click', function () {
    state.otherDevicesExpanded = !state.otherDevicesExpanded;
    renderOtherDevices(state.otherDevices);
  });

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

  $('btnCheckUpdate').addEventListener('click', async function () {
    var btn = this;
    if (state.updatePhase === 'checking' || state.updatePhase === 'applying') {
      return;
    }
    if (state.updatePhase === 'ready') {
      state.updatePhase = 'applying';
      btn.disabled = true;
      btn.textContent = '正在下载并更新，请稍候...';
      try {
        var applyRes = await apiJSON('/api/update/apply', { method: 'POST' });
        if (applyRes.ok) {
          btn.textContent = '更新完成，正在自动重启...';
          setTimeout(function () { window.location.reload(); }, 3500);
        } else {
          var errMsg = (applyRes.data && applyRes.data.error) ? applyRes.data.error : ('HTTP ' + applyRes.status);
          state.updatePhase = 'ready';
          btn.disabled = false;
          btn.textContent = '更新失败（' + errMsg + '），点此重试';
        }
      } catch (_) {
        // Process may already be restarting after atomic replace.
        btn.textContent = '正在重启新版，请稍候...';
        setTimeout(function () { window.location.reload(); }, 3500);
      }
      return;
    }

    state.updatePhase = 'checking';
    btn.disabled = true;
    btn.textContent = '检查中...';
    try {
      var res = await apiJSON('/api/update/check', { method: 'POST' });
      var upd = (res.data && res.data.status) ? res.data.status : (res.data || {});
      var hasUpdate = !!(upd.update_available || (res.data && res.data.has_update));
      var latestVer = upd.remote_version || (res.data && res.data.latest_version) || '';
      if (!res.ok) {
        var checkErr = (res.data && res.data.error) ? res.data.error : '检查失败';
        state.updatePhase = 'idle';
        btn.disabled = false;
        btn.textContent = '检查失败：' + checkErr;
        setTimeout(function () {
          if (state.updatePhase === 'idle') btn.textContent = '检查更新';
        }, 4000);
      } else if (hasUpdate) {
        state.updatePhase = 'ready';
        state.updateLatestVer = latestVer;
        var shortVer = (latestVer.split(' ')[0] || '新版').trim();
        btn.disabled = false;
        btn.textContent = '点此升级 ' + shortVer;
        btn.title = '发现新版本 ' + latestVer + '，点击立即原地更新并重启';
      } else {
        state.updatePhase = 'idle';
        btn.disabled = false;
        btn.textContent = '已是最新版本';
        setTimeout(function () {
          if (state.updatePhase === 'idle') btn.textContent = '检查更新';
        }, 3000);
      }
    } catch (_) {
      state.updatePhase = 'idle';
      btn.disabled = false;
      btn.textContent = '检查失败，请重试';
      setTimeout(function () {
        if (state.updatePhase === 'idle') btn.textContent = '检查更新';
      }, 3000);
    }
  });

  var tabNav = $('popoverTabNav');
  if (tabNav) {
    tabNav.addEventListener('click', function (ev) {
      var btn = ev.target.closest('.tab-btn[data-tab]');
      if (!btn) return;
      setActiveTab(btn.getAttribute('data-tab'), true);
    });
  }
  setActiveTab(document.documentElement.getAttribute('data-active-tab') || 'connect', false);

  var ucToggleBtn = $('btnToggleUcDrawer');
  if (ucToggleBtn) {
    ucToggleBtn.addEventListener('click', function () {
      state.ucDrawerExpanded = !state.ucDrawerExpanded;
      var drawer = $('ucCodeDrawer');
      if (drawer) {
        drawer.className = state.ucDrawerExpanded ? 'pair-box' : 'pair-box hidden';
      }
      ucToggleBtn.textContent = state.ucDrawerExpanded ? '收起接入码' : '+ 粘贴接入码';
      if (state.ucDrawerExpanded) {
        var inp = $('ucCodeInput');
        if (inp) inp.focus();
      }
    });
  }

  refreshAll();
  setInterval(refreshAll, 5000);
})();
</script>
</body>
</html>
`
