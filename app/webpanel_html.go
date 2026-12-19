package main

const panelBodyHTML = `<body>
<div class="popover-stage">
  <main class="popover-shell" id="trayPopoverShell">
    <header class="popover-header">
      <div class="brand-row">
        <span class="brand-dot" id="headerOnlineDot"></span>
        <span class="brand-title">成蹊电脑管家</span>
      </div>
      <span class="brand-ver" id="helperVersionPill">Cairn Helper</span>
    </header>

    <nav class="popover-tabs" id="popoverTabNav" role="tablist" aria-label="控制面板导航">
      <button type="button" class="tab-btn" id="btnTabConnect" data-tab="connect" role="tab" aria-controls="paneConnect" aria-selected="true">连接</button>
      <button type="button" class="tab-btn" id="btnTabDevices" data-tab="devices" role="tab" aria-controls="paneDevices" aria-selected="false"><span>设备与引擎</span><span class="tab-badge hidden" id="tabDevicesBadge">0</span></button>
      <button type="button" class="tab-btn" id="btnTabSettings" data-tab="settings" role="tab" aria-controls="paneSettings" aria-selected="false">设置</button>
    </nav>

    <div class="popover-body">
      <!-- Tab 1: 连接（异地组网 + 当前路由器与配对 + 异地漫游与统一接入码） -->
      <div class="tab-pane" id="paneConnect" data-pane="connect" role="tabpanel" aria-labelledby="btnTabConnect">
      <!-- 0. 异地组网（多路由单点切换 + 流量模式 + 快捷直达） -->
      <section class="section-card" id="popoverRemoteLanCard">
        <div class="section-head">
          <span class="section-title">异地组网</span>
          <span class="pill" id="rlStatusPill">未绑定</span>
        </div>

        <div class="compact-list" id="rlRoutersList">
          <div class="router-sub">点击下方「+ 绑定新路由器」输入 6 位配对码即可接入</div>
        </div>

        <div class="rl-mode-bar" id="rlTrafficRow">
          <span class="rl-mode-label">流量模式</span>
          <div class="seg-group" role="group" aria-label="流量模式">
            <button type="button" class="seg-btn active" id="btnRlModeLan" data-rl-mode="lan">仅连内网</button>
            <button type="button" class="seg-btn" id="btnRlModeExit" data-rl-mode="exit">走该路由出口</button>
          </div>
        </div>

        <div class="rl-quick-wrap hidden" id="rlQuickServicesSection">
          <div class="rl-quick-title" id="rlQuickServicesTitle">快捷直达</div>
          <div class="rl-quick-grid" id="rlQuickServicesList"></div>
        </div>

        <div class="rl-foot-row">
          <button type="button" class="btn btn-xs" id="btnToggleRlPair">+ 绑定新路由器</button>
          <span class="rl-meta" id="rlComputeBadge">算力共享：检测中</span>
        </div>

        <div class="pair-box hidden" id="rlPairDrawer">
          <div class="input-row">
            <input type="text" id="rlPairRouterUrlInput" placeholder="路由器地址（如 http://192.168.101.1）" value="http://192.168.101.1">
          </div>
          <div class="input-row">
            <input type="text" id="rlPairCodeInput" maxlength="8" placeholder="输入 6 位组网配对码">
            <button type="button" class="btn btn-primary" id="btnRlPairSubmit">绑定</button>
          </div>
        </div>
        <div class="msg-hint" id="rlHintText"></div>
      </section>

      <!-- 1. 当前路由器与配对状态 -->
      <section class="section-card" id="popoverRouterCard">
        <div class="section-head">
          <span class="section-title">当前路由器与配对</span>
          <span class="pill" id="routerOnlinePill">检测中</span>
        </div>
        <div class="router-line">
          <div style="min-width:0">
            <div class="router-name" id="routerDisplayName">成蹊路由器</div>
            <div class="router-sub" id="routerStatusSub">正在检测连接状态...</div>
          </div>
          <button type="button" class="btn btn-sm" id="btnTogglePairBox">+ 添加路由器</button>
        </div>

        <div class="compact-list hidden" id="savedRoutersList"></div>

        <div class="pair-box hidden" id="pairDrawerCard">
          <div class="input-row">
            <input type="text" id="pairRouterIpInput" placeholder="路由器地址（如 192.168.101.1）">
            <button type="button" class="btn btn-primary" id="btnPairStart">一键请求连接</button>
          </div>
          <div class="input-row">
            <input type="text" id="pairCodeInput" maxlength="9" placeholder="输入 8 位配对码，如 ABCD-EFGH" autocomplete="off" spellcheck="false">
            <button type="button" class="btn" id="btnPairCodeClaim">配对码绑定</button>
          </div>
          <div class="msg-hint" id="pairHintText"></div>
        </div>
      </section>

      <!-- 2. 异地漫游与统一接入码 -->
      <section class="section-card" id="popoverRoamingCard">
        <div class="section-head">
          <span class="section-title">异地漫游与接入码</span>
          <div class="section-head-actions">
            <span class="pill" id="roamingStatePill">待命</span>
            <button type="button" class="btn btn-xs" id="btnToggleUcDrawer">+ 粘贴接入码</button>
          </div>
        </div>
        <div class="toggle-row">
          <div style="min-width:0">
            <div class="toggle-label">离家自动回家漫游</div>
            <div class="toggle-desc" id="roamingServiceSub">CairnRoamingSvc 系统服务待命</div>
          </div>
          <label class="switch" title="开启或关闭离家自动回家漫游">
            <input type="checkbox" id="chkRoamingAuto">
            <span class="slider"></span>
          </label>
        </div>
        <div class="repair-bar hidden" id="roamingRepairBar">
          <span class="repair-bar-text" id="roamingRepairText">后台漫游服务未就绪，点击可自动拉起并恢复原 IP 透传</span>
          <button type="button" class="btn btn-xs btn-warn" id="btnRepairRoamingSvc">一键启动/修复服务</button>
        </div>
        <div class="pair-box hidden" id="ucCodeDrawer">
          <div class="input-row">
            <input type="text" id="ucCodeInput" placeholder="粘贴 cairn-roam:// 或 cairn-assist:// 接入码">
            <button type="button" class="btn btn-primary" id="btnApplyUniversalCode">快速连入</button>
          </div>
        </div>
        <div class="msg-hint" id="ucHintText"></div>
      </section>
      </div>

      <!-- Tab 2: 设备与引擎（在线设备 + 本机 AI 引擎） -->
      <div class="tab-pane" id="paneDevices" data-pane="devices" role="tabpanel" aria-labelledby="btnTabDevices">
      <!-- 2.5 在线设备（统一节点 + 按能力渲染操作） -->
      <section class="section-card" id="popoverLanDevicesCard">
        <div class="section-head">
          <span class="section-title">在线设备</span>
          <div class="section-head-actions">
            <span class="pill" id="lanDevicesCountPill">0 台</span>
            <button type="button" class="btn btn-xs" id="btnRefreshLanDevices">刷新</button>
          </div>
        </div>
        <div class="compact-list" id="lanDevicesList">
          <div class="router-sub">连接路由器后将展示可交互的在线设备</div>
        </div>
        <button type="button" class="collapse-toggle hidden" id="otherDevicesToggle">
          <span id="otherDevicesToggleText">其他局域网终端 (0) ▾</span>
        </button>
        <div class="compact-list hidden" id="otherDevicesList"></div>
        <div class="msg-hint" id="lanDevicesHint"></div>
      </section>

      <!-- 2.8 本机官方 AI CLI 引擎一键引导 -->
      <section class="section-card" id="popoverComputeEnginesCard">
        <div class="section-head">
          <span class="section-title">本机 AI 引擎</span>
          <div class="section-head-actions">
            <span class="pill" id="computeEnginesReadyPill">检测中</span>
            <button type="button" class="btn btn-xs" id="btnRefreshComputeEngines">刷新</button>
          </div>
        </div>
        <div class="compact-list" id="computeEnginesList">
          <div class="router-sub">正在检测本机官方 AI CLI（Claude Code / Codex / Gemini / CodeBuddy）...</div>
        </div>
        <div class="msg-hint" id="computeEnginesHint"></div>
      </section>
      </div>

      <!-- Tab 3: 设置（本机桥接与偏好 + 身份信息与检查更新） -->
      <div class="tab-pane" id="paneSettings" data-pane="settings" role="tabpanel" aria-labelledby="btnTabSettings">
      <!-- 3. 本机桥接状态与极简偏好 -->
      <section class="section-card" id="popoverPrefsCard">
        <div class="section-head">
          <span class="section-title">本机桥接与偏好</span>
          <span class="pill" id="busStatePill">离线</span>
        </div>
        <div class="router-sub" id="busDetailText" style="margin-bottom:8px">工具总线就绪后，可在路由器后台直接遥控本机 AI 接入、算力共享、环境对齐与浏览器工作舱。</div>
        <div class="toggle-row">
          <div>
            <div class="toggle-label">开机自动启动</div>
            <div class="toggle-desc">登录 Windows 后静默驻留系统托盘</div>
          </div>
          <label class="switch">
            <input type="checkbox" id="chkAutoStart">
            <span class="slider"></span>
          </label>
        </div>
        <div class="toggle-row">
          <div>
            <div class="toggle-label">开机自动连接上次路由器</div>
            <div class="toggle-desc">启动电脑助手后自动恢复上次异地组网连接</div>
          </div>
          <label class="switch">
            <input type="checkbox" id="chkRemoteLanAutoConnect">
            <span class="slider"></span>
          </label>
        </div>
        <div class="toggle-row">
          <div>
            <div class="toggle-label">免打扰通知</div>
            <div class="toggle-desc">静音非紧急气泡，点击系统通知直达路由器后台</div>
          </div>
          <label class="switch">
            <input type="checkbox" id="chkMuteNotif">
            <span class="slider"></span>
          </label>
        </div>
      </section>

      <div class="footer-meta">
        <span id="hostIdentityText">本机静默桥接</span>
        <div>
          <button type="button" class="footer-link" id="btnCheckUpdate">检查更新</button>
        </div>
      </div>
      </div>
    </div>

    <!-- 常驻吸底主按钮：打开路由器管理后台 -->
    <footer class="popover-sticky-footer" id="popoverStickyFooter">
      <button type="button" class="btn btn-cta" id="btnOpenRouterAdmin">打开路由器管理后台 ↗</button>
    </footer>
  </main>
</div>
`
