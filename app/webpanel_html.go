package main

const panelBodyHTML = `<body>
<div class="popover-stage">
  <main class="popover-shell" id="trayPopoverShell">
    <header class="popover-header">
      <div class="brand-row">
        <svg class="brand-logo" xmlns="http://www.w3.org/2000/svg" viewBox="0 0 512 512" width="22" height="22" fill="none" aria-hidden="true">
          <rect width="512" height="512" rx="112" fill="#0A0E1C"/>
          <defs>
            <linearGradient id="tb-fg" gradientUnits="userSpaceOnUse" x1="64.4" y1="0" x2="447.6" y2="0">
              <stop offset="0" stop-color="#35E3D6"/>
              <stop offset="1" stop-color="#3B82FF"/>
            </linearGradient>
          </defs>
          <g stroke="url(#tb-fg)">
            <path d="M 225.7 71.6 A 60.7 60.7 0 0 1 286.3 71.6 L 400.5 137.6 A 60.7 60.7 0 0 1 430.8 190.1 L 430.8 321.9 A 60.7 60.7 0 0 1 400.5 374.4 L 286.3 440.4 A 60.7 60.7 0 0 1 225.7 440.4 L 111.5 374.4 A 60.7 60.7 0 0 1 81.2 321.9 L 81.2 190.1 A 60.7 60.7 0 0 1 111.5 137.5 Z" fill="none" stroke-width="35.0" stroke-linejoin="round"/>
            <path d="M 167.4 155.1 L 228.2 181.8 L 228.2 268.4 L 167.4 295.1 Z" fill="url(#tb-fg)" stroke="none"/>
            <path d="M 344.6 155.1 L 283.8 181.8 L 283.8 268.4 L 344.6 295.1 Z" fill="url(#tb-fg)" stroke="none"/>
          </g>
          <g>
            <circle cx="256.0" cy="243.6" r="19.6" fill="url(#tb-fg)"/>
            <circle cx="256.0" cy="361.8" r="18.5" fill="url(#tb-fg)"/>
            <circle cx="199.3" cy="342.4" r="18.5" fill="url(#tb-fg)"/>
            <circle cx="312.7" cy="342.4" r="18.5" fill="url(#tb-fg)"/>
          </g>
        </svg>
        <span class="brand-title">成蹊电脑助手</span>
      </div>
      <div class="header-right">
        <span class="pill conn-pill" id="headerConnPill" title="正在检测路由器连接状态">
          <span class="brand-dot" id="headerOnlineDot"></span>
          <span id="headerConnText">检测中</span>
        </span>
        <span class="pill role-pill" id="headerRolePill" title="当前设备配对权限">待配对</span>
        <button type="button" class="icon-btn" id="btnQuickTheme" title="切换外观主题（当前：跟随系统）" aria-label="切换外观主题">
          <svg id="quickThemeIcon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
            <circle cx="12" cy="12" r="4"></circle>
            <path d="M12 2v2"></path><path d="M12 20v2"></path>
            <path d="m4.93 4.93 1.41 1.41"></path><path d="m17.66 17.66 1.41 1.41"></path>
            <path d="M2 12h2"></path><path d="M20 12h2"></path>
            <path d="m6.34 17.66-1.41 1.41"></path><path d="m19.07 4.93-1.41 1.41"></path>
          </svg>
        </button>
      </div>
    </header>

    <nav class="popover-tabs" id="popoverTabNav" role="tablist" aria-label="控制面板导航">
      <button type="button" class="tab-btn" id="btnTabConnect" data-tab="connect" role="tab" aria-controls="paneConnect" aria-selected="true">连接</button>
      <button type="button" class="tab-btn" id="btnTabDevices" data-tab="devices" role="tab" aria-controls="paneDevices" aria-selected="false"><span>设备与引擎</span><span class="tab-badge hidden" id="tabDevicesBadge">0</span></button>
      <button type="button" class="tab-btn" id="btnTabSettings" data-tab="settings" role="tab" aria-controls="paneSettings" aria-selected="false">设置</button>
    </nav>

    <div class="popover-body">
      <!-- Tab 1: 连接（防风控告警 + 核心本机状态 + 异地组网 + 当前路由器与配对 + 异地漫游） -->
      <div class="tab-pane" id="paneConnect" data-pane="connect" role="tabpanel" aria-labelledby="btnTabConnect">
      <!-- 0. 可交互防风控告警卡（无告警时默认 hidden 零占位） -->
      <section class="section-card anti-risk-card hidden" id="popoverAntiRiskCard" aria-live="polite">
        <div class="section-head">
          <span class="section-title">防风控安全提醒</span>
          <span class="pill err" id="antiRiskCountPill">0 项</span>
        </div>
        <div class="anti-risk-list" id="antiRiskList"></div>
        <div class="msg-hint" id="antiRiskHint"></div>
      </section>

      <!-- 1. 核心本机状态卡（5 枚等高 22px 语义胶囊 + 点击展开紧凑处置条 + 34px 快捷操作栏） -->
      <section class="section-card" id="popoverLocalStatusCard">
        <div class="section-head">
          <span class="section-title">本机运行状态</span>
          <span class="pill" id="localOverallPill">检测中</span>
        </div>
        <div class="status-pills-grid" id="localStatusPills" role="group" aria-label="本机五项核心状态">
          <button type="button" class="pill status-pill" id="pillLocalRouter" data-status-key="router" title="点击查看路由器连通与内网指纹校验详情">
            <span class="status-dot"></span><span>路由连通</span>
          </button>
          <button type="button" class="pill status-pill" id="pillLocalDns" data-status-key="dns" title="点击查看本机 DNS 与 hosts 检测详情">
            <span class="status-dot"></span><span>本机 DNS</span>
          </button>
          <button type="button" class="pill status-pill" id="pillLocalProxy" data-status-key="proxy" title="点击查看系统代理与终端环境变量代理详情">
            <span class="status-dot"></span><span>系统代理</span>
          </button>
          <button type="button" class="pill status-pill" id="pillLocalVpn" data-status-key="vpn" title="点击查看第三方 VPN / TUN 冲突网卡详情">
            <span class="status-dot"></span><span>VPN 冲突</span>
          </button>
          <button type="button" class="pill status-pill" id="pillLocalExit" data-status-key="exit" title="点击查看当前只读固定出口状态">
            <span class="status-dot"></span><span>固定出口</span>
          </button>
        </div>
        <div class="pill-action-bar hidden" id="localPillActionBar">
          <div class="pill-action-text" id="localPillActionText"></div>
          <div class="pill-action-btns" id="localPillActionBtns"></div>
        </div>
        <div class="quick-actions-row">
          <button type="button" class="btn" id="btnRunDoctor">一键本机体检</button>
          <button type="button" class="btn" id="btnQuickFlushDns">刷新 DNS</button>
          <button type="button" class="btn btn-primary" id="btnOpenAIDrawer">AI 诊断</button>
        </div>
        <div class="doctor-result-box hidden" id="doctorResultBox"></div>
        <div class="msg-hint" id="localStatusHint"></div>
      </section>

      <!-- 2. 异地组网（多路由单点切换 + 流量模式 + 快捷直达） -->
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

      <!-- 3. 当前路由器与配对状态 -->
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

      <!-- 4. 异地漫游与统一接入码 -->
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
            <div class="toggle-desc" id="roamingServiceSub">出差护航服务待命</div>
          </div>
          <label class="switch" title="开启或关闭离家自动回家漫游">
            <input type="checkbox" id="chkRoamingAuto">
            <span class="slider"></span>
          </label>
        </div>
        <div class="toggle-row">
          <div style="min-width:0">
            <div class="toggle-label" id="roamingSplitLabel">分流策略：AI 专注护航</div>
            <div class="toggle-desc" id="roamingSplitDesc">默认仅 AI 客户端与高风控生态回连自家路由，国内与普通流量直连省家宽；开启可切全海外回连</div>
          </div>
          <label class="switch" title="切换 AI 专注护航（默认）或全海外回连">
            <input type="checkbox" id="chkRoamingAllOverseas">
            <span class="slider"></span>
          </label>
        </div>
        <div class="roaming-svc-box" id="roamingServiceActionRow" title="Windows 后台护航服务：CairnRoamingSvc">
          <div class="roaming-svc-head">
            <span class="row-dot" id="roamingSvcStatusDot"></span>
            <span class="roaming-svc-title">出差防抢跑护航服务</span>
            <span class="pill" id="roamingSvcStatusBadge">未开启</span>
          </div>
          <div class="toggle-desc" id="roamingSvcActionDesc">无需输入任何命令，点一下并在系统弹窗点「是」即可自动开启</div>
          <div class="roaming-svc-actions">
            <button type="button" class="btn btn-sm btn-primary" id="btnInstallRoamingSvc">开启护航服务（点一下并允许授权）</button>
            <button type="button" class="btn btn-sm btn-ghost-danger hidden" id="btnUninstallRoamingSvc">停用并清理护航服务</button>
          </div>
        </div>
        <div class="repair-bar hidden" id="roamingGuardAlert">
          <span class="repair-bar-text" id="roamingGuardAlertText"></span>
        </div>
        <div class="repair-bar hidden" id="roamingRepairBar">
          <span class="repair-bar-text" id="roamingRepairText">护航服务待恢复，点一下即可自动拉起</span>
          <button type="button" class="btn btn-xs btn-warn" id="btnRepairRoamingSvc">一键启动/修复服务</button>
        </div>
        <div class="pair-box hidden" id="ucCodeDrawer">
          <div class="input-row">
            <input type="text" id="ucCodeInput" placeholder="粘贴 cairn-roam:// 回家漫游接入码">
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

      <!-- Tab 3: 设置（外观主题 + 本机桥接与偏好 + 角色与可逆修复备份 + 检查更新） -->
      <div class="tab-pane" id="paneSettings" data-pane="settings" role="tabpanel" aria-labelledby="btnTabSettings">
      <section class="section-card" id="popoverPrefsCard">
        <div class="section-head">
          <span class="section-title">偏好与本机桥接</span>
          <span class="pill" id="busStatePill">离线</span>
        </div>
        <div class="router-sub" id="busDetailText" style="margin-bottom:6px">工具总线就绪后，可在路由器后台统一操控本机协同能力。</div>

        <div class="toggle-row">
          <div>
            <div class="toggle-label">外观主题</div>
            <div class="toggle-desc">默认跟随系统明暗，可手动切换</div>
          </div>
          <div class="seg-group" id="themeSegGroup" role="group" aria-label="外观主题">
            <button type="button" class="seg-btn" id="btnThemeSystem" data-theme-choice="system">跟随系统</button>
            <button type="button" class="seg-btn" id="btnThemeLight" data-theme-choice="light">浅色</button>
            <button type="button" class="seg-btn" id="btnThemeDark" data-theme-choice="dark">深色</button>
          </div>
        </div>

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
        <div class="toggle-row" id="repairBackupRow">
          <div style="min-width:0">
            <div class="toggle-label" id="settingsRoleText">当前权限：待配对</div>
            <div class="toggle-desc" id="repairBackupSummary">暂无代理修复备份</div>
          </div>
          <button type="button" class="btn btn-xs hidden" id="btnSettingsRestoreBackup">还原代理备份</button>
        </div>
        <div class="msg-hint" id="settingsHint"></div>
      </section>

      <div class="footer-meta">
        <span id="hostIdentityText">本机静默桥接</span>
        <div class="footer-right">
          <span class="brand-ver" id="helperVersionPill">v1.0.0</span>
          <button type="button" class="footer-link" id="btnCheckUpdate">检查更新</button>
        </div>
      </div>
      </div>
    </div>

    <!-- 常驻吸底主按钮：打开路由器管理后台 -->
    <footer class="popover-sticky-footer" id="popoverStickyFooter">
      <button type="button" class="btn btn-cta" id="btnOpenRouterAdmin">打开路由器管理后台 ↗</button>
    </footer>

    <!-- P1-2: 成蹊 AI 助手多模态流式诊断抽屉（默认 hidden，不撑爆主屏） -->
    <section class="ai-drawer hidden" id="aiDiagDrawer" aria-label="成蹊 AI 诊断助手">
      <header class="ai-drawer-head">
        <div class="ai-drawer-title-row">
          <span class="section-title">成蹊 AI 诊断</span>
          <span class="pill" id="aiRoleBadge">检测中</span>
        </div>
        <div class="section-head-actions">
          <button type="button" class="btn btn-xs" id="btnAIClearChat">清空</button>
          <button type="button" class="btn btn-xs" id="btnCloseAIDrawer">返回</button>
        </div>
      </header>
      <div class="ai-stage-bar hidden" id="aiStageBar">
        <span class="brand-dot warn"></span>
        <span id="aiStageText">正在分析...</span>
      </div>
      <div class="ai-messages" id="aiMessagesList" aria-live="polite">
        <div class="ai-empty" id="aiEmptyState">
          <div class="ai-empty-title">联动路由器成蹊 AI 助手</div>
          <div class="router-sub">支持文字提问、一键桌面截屏、Ctrl+V 粘贴截图或拖入短录屏（端侧自动抽帧，零落盘）。</div>
        </div>
      </div>
      <div class="ai-attach-strip hidden" id="aiAttachStrip"></div>
      <div class="ai-composer" id="aiComposerBox">
        <div class="ai-composer-tools">
          <div class="section-head-actions">
            <button type="button" class="btn btn-xs" id="btnAICaptureScreen" title="一键截取当前桌面画面（内存态不落盘）">截屏</button>
            <button type="button" class="btn btn-xs" id="btnAIPickMedia" title="选择图片或短录屏（自动抽取 4~6 帧关键画面）">图片/录屏</button>
            <input type="file" id="aiMediaInput" accept="image/*,video/*" multiple class="hidden">
          </div>
          <span class="rl-meta" id="aiAttachMeta">0/6 帧 · 内存态</span>
        </div>
        <div class="ai-input-row">
          <textarea id="aiPromptInput" class="ai-textarea" rows="2" placeholder="输入排查问题，或 Ctrl+V 粘贴截图 / 拖入短录屏..."></textarea>
          <button type="button" class="btn btn-primary ai-send-btn" id="btnAISend">发送</button>
        </div>
        <div class="msg-hint" id="aiDrawerHint"></div>
      </div>
    </section>
  </main>
</div>
`
