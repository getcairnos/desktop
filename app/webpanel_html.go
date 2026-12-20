package main

const panelBodyHTML = `<body>
<div class="popover-stage">
  <main class="popover-shell" id="trayPopoverShell">
    <header class="popover-header">
      <div class="brand-row">
        <img class="brand-logo" id="brandLogoImg" src="/favicon.png?v=cairn2" alt="成蹊" width="22" height="22">
        <span class="brand-title">成蹊电脑助手</span>
      </div>
      <div class="header-right">
        <div class="header-status-pills">
          <span class="pill conn-pill" id="headerConnPill" title="正在检测路由器连接状态">
            <span class="brand-dot" id="headerOnlineDot"></span>
            <span id="headerConnText">检测中</span>
          </span>
          <span class="pill role-pill" id="headerRolePill" title="当前设备配对权限">待配对</span>
          <span class="pill expires-pill hidden" id="headerExpiresPill" title="临时授权剩余有效期"></span>
        </div>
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
      <!-- Tab 1: 连接（防风控按需告警 + 当前连接 + 随身 AI 护航，默认 2 卡一屏全览免下拉） -->
      <div class="tab-pane" id="paneConnect" data-pane="connect" role="tabpanel" aria-labelledby="btnTabConnect">
      <!-- 0. 单行紧凑防风控告警条（无告警时默认 hidden 零占位，点击查看处理弹出壳内抽屉） -->
      <div class="anti-risk-banner hidden" id="popoverAntiRiskCard" role="status" aria-live="polite">
        <div class="anti-risk-banner-left">
          <span class="brand-dot err" id="antiRiskBannerDot"></span>
          <span class="anti-risk-banner-text" id="antiRiskBannerText">防风控提醒 · 0 项</span>
        </div>
        <button type="button" class="btn btn-xs anti-risk-banner-btn" id="btnOpenRiskDrawer">查看处理</button>
      </div>

      <!-- 0.25 高风控桌面应用交互式守护卡片（仅在活跃高风控 App 与本机/出口风险同时存在且未暂缓时显示） -->
      <section class="antiban-guard-card hidden" id="antiBanGuardCard" role="alert" aria-live="polite">
        <div class="antiban-guard-head">
          <div class="antiban-guard-title-wrap">
            <span class="brand-dot err" id="antiBanGuardDot" aria-hidden="true"></span>
            <span class="antiban-guard-title" id="antiBanGuardTitle">高风控应用运行守护</span>
          </div>
          <span class="pill err" id="antiBanGuardPill">高风险</span>
        </div>
        <div class="antiban-guard-apps" id="antiBanGuardApps"></div>
        <div class="antiban-guard-reasons" id="antiBanGuardReasons"></div>
        <div class="antiban-guard-guidance" id="antiBanGuardGuidance"></div>
        <div class="antiban-guard-actions">
          <button type="button" class="btn btn-xs btn-primary" id="btnAntiBanInspect">查看冲突与修复</button>
          <button type="button" class="btn btn-xs" id="btnAntiBanJointDiag">导出联合排障包</button>
          <button type="button" class="btn btn-xs" id="btnAntiBanSnooze">暂缓 30 分钟</button>
        </div>
        <div class="msg-hint" id="antiBanGuardHint"></div>
      </section>

      <!-- 0.5 离网 + 海外 AI 情境感知按需引导卡（温和蓝/琥珀样式，绝不用报错红，默认 hidden） -->
      <section class="away-ai-card hidden" id="awayAIPromptCard" role="region" aria-live="polite">
        <div class="away-ai-head">
          <span class="brand-dot warn" aria-hidden="true"></span>
          <div class="away-ai-title" id="awayAIPromptTitle">检测到你已离开路由器网络，正在使用 AI 工具</div>
        </div>
        <div class="away-ai-desc" id="awayAIPromptDesc">为避免出口 IP 变化触发账号风控，是否开启「随身 AI 护航」经我的路由器安全访问？</div>
        <div class="away-ai-actions">
          <button type="button" class="btn btn-xs btn-primary" id="btnAwayAIEnable">一键开启安全回连</button>
          <button type="button" class="btn btn-xs" id="btnAwayAIDismiss">暂不需要</button>
        </div>
      </section>

      <!-- 0.6 普通成员路由器线路波动温和提示条（无恐慌报错码、无后台链接，默认 hidden） -->
      <div class="member-route-notice hidden" id="memberRouteNoticeBar" role="status" aria-live="polite">
        <span class="brand-dot warn" aria-hidden="true"></span>
        <span class="member-route-notice-text" id="memberRouteNoticeText">路由器线路波动，已自动通知管理员处理</span>
      </div>

      <!-- 1. 当前连接（极简安心状态 + 一键连接） -->
      <section class="section-card" id="popoverRouterCard">
        <div class="section-head">
          <div class="section-head-title">
            <span class="section-title">当前连接</span>
            <span class="pill" id="routerOnlinePill">检测中</span>
          </div>
          <button type="button" class="btn btn-xs" id="btnTogglePairBox">切换/接入</button>
        </div>
        <div class="router-line">
          <div style="min-width:0;flex:1">
            <div class="router-name" id="routerDisplayName">成蹊路由器</div>
            <div class="router-sub" id="routerStatusSub">正在检测连接状态...</div>
            <div class="guardian-summary-row hidden" id="guardianSummaryRow">
              <span class="guardian-summary-text" id="guardianSummaryText"></span>
              <span class="pill ok hidden" id="routerAiDlpPill" title="路由器已启用 AI 敏感信息脱敏防护">AI 脱敏</span>
            </div>
          </div>
        </div>

        <div class="connect-cta-row hidden" id="routerConnectCtaRow">
          <button type="button" class="btn btn-primary connect-cta-btn" id="btnQuickConnectRouter">一键申请接入（无需输码）</button>
          <button type="button" class="footer-link connect-fallback-link" id="btnTogglePairFallback">使用配对码 / 二维码接入 ▾</button>
        </div>

        <div class="compact-list hidden" id="savedRoutersList"></div>

        <div class="pair-box hidden" id="pairDrawerCard">
          <div class="discover-row hidden" id="pairDiscoverRow"></div>
          <div class="pair-qr-bar" id="pairQrBar">
            <div class="pair-qr-actions">
              <button type="button" class="btn btn-xs" id="btnPairCaptureQR" title="内存态截取当前屏幕并自动识别配对二维码（零落盘）">截屏识码</button>
              <button type="button" class="btn btn-xs" id="btnPairPickQR" title="从本地选择二维码截图进行识别">选图识码</button>
              <input type="file" id="pairQRFileInput" accept="image/*" class="hidden">
            </div>
            <span class="pair-qr-tip">支持 Ctrl+V 粘贴二维码截图</span>
          </div>
          <div class="input-row">
            <input type="text" id="pairRouterIpInput" placeholder="路由器地址（如 192.168.101.1 或粘贴完整配对串）">
            <button type="button" class="btn btn-primary" id="btnPairStart">请求连接</button>
          </div>
          <div class="input-row">
            <input type="text" id="pairCodeInput" placeholder="输入或粘贴配对码（如 ABCD-EFGH）" autocomplete="off" spellcheck="false">
            <button type="button" class="btn" id="btnPairCodeClaim">配对码绑定</button>
          </div>
          <div class="msg-hint" id="pairHintText"></div>
        </div>
      </section>

      <!-- 1.5 在路由器局域网内默认折叠随身 AI 护航大卡片时的轻量底部入口 -->
      <button type="button" class="roaming-collapse-link hidden" id="roamingCollapseToggle" aria-expanded="false" aria-controls="popoverRoamingCard">
        <span id="roamingCollapseToggleText">需要出差 / 离家连回本网络？ ▸</span>
      </button>

      <!-- 2. 随身 AI 护航与异地回连（统一收口异地组网与漫游接入码；在路由器局域网且未开启漫游时默认折叠） -->
      <section class="section-card hidden" id="popoverRoamingCard">
        <div class="section-head">
          <div class="section-head-title">
            <span class="section-title">随身 AI 护航</span>
            <span class="pill" id="roamingStatePill">待命</span>
          </div>
          <button type="button" class="btn btn-xs" id="btnToggleUcDrawer" title="向管理员获取接入码或 6 位配对码即可接入，无需路由器后台权限">+ 粘贴接入码</button>
        </div>
        <div class="roaming-card-tip" title="向管理员获取接入码或 6 位配对码即可接入，无需路由器后台权限">向管理员获取接入码或配对码即可接入，无需后台权限</div>

        <!-- 已绑定异地组网节点时才紧凑展示，未绑定时隐藏不占屏 -->
        <div class="rl-bound-wrap hidden" id="popoverRemoteLanCard">
          <div class="compact-list" id="rlRoutersList"></div>
          <div class="rl-mode-bar" id="rlTrafficRow">
            <span class="rl-mode-label">流量模式</span>
            <div class="seg-group" role="group" aria-label="流量模式">
              <button type="button" class="seg-btn active" id="btnRlModeLan" data-rl-mode="lan">仅连内网</button>
              <button type="button" class="seg-btn" id="btnRlModeExit" data-rl-mode="exit">走该路由出口</button>
            </div>
          </div>
          <div class="rl-quick-wrap hidden" id="rlQuickServicesSection">
            <div class="rl-quick-head">
              <div class="rl-quick-head-left">
                <span class="rl-quick-title" id="rlQuickServicesTitle">快捷直达</span>
                <span class="pill rl-allow-pill hidden" id="rlAllowedServicesPill"></span>
              </div>
              <button type="button" class="footer-link rl-allow-admin-link hidden" id="btnRlAllowedAdminLink" title="在路由器管理后台调整团队内网服务白名单">前往路由器配置 ↗</button>
            </div>
            <div class="rl-quick-grid" id="rlQuickServicesList"></div>
          </div>
        </div>

        <div class="toggle-row">
          <div style="min-width:0;flex:1">
            <div class="toggle-label">无感自动漫游</div>
            <div class="toggle-desc" id="roamingServiceSub" title="离网自动开启 AI 专注护航，回网自动释放直连">随身护航服务待命</div>
          </div>
          <div class="section-head-actions">
            <span class="pill" id="roamingAutoStatusPill">未开启</span>
            <button type="button" class="footer-link" id="btnJumpSettingsRoamingAuto" title="前往「设置」页开启或关闭无感自动漫游">前往设置 ↗</button>
          </div>
        </div>
        <div class="toggle-row">
          <div style="min-width:0;flex:1">
            <div class="toggle-label" id="roamingSplitLabel">分流策略：AI 专注护航</div>
            <div class="toggle-desc" id="roamingSplitDesc" title="默认仅 AI 客户端与高风控生态回连自家路由，国内与普通流量直连省家宽；开启可切全海外回连">仅 AI 与高风控生态回连自家路由，国内直连省家宽</div>
          </div>
          <label class="switch" title="切换 AI 专注护航（默认）或全海外回连">
            <input type="checkbox" id="chkRoamingAllOverseas">
            <span class="slider"></span>
          </label>
        </div>

        <div class="roaming-whitebox-bar" id="roamingWhiteboxStatus">
          <div class="roaming-wb-row">
            <span class="roaming-wb-key">护航三态</span>
            <span class="pill" id="roamingGuardStatePill" title="局域网安心直连 / 出差安全护航 / 断链熔断保护">局域网守护</span>
          </div>
          <div class="roaming-wb-row" id="roamingWfpStatusRow">
            <span class="roaming-wb-key">防抢跑断网保护</span>
            <span class="roaming-wb-val" id="roamingWfpStatusText" title="动态会话与规则状态">未激活（零规则）</span>
            <span class="pill" id="roamingWfpHealthPill">正常</span>
          </div>
        </div>

        <div class="roaming-block-logs hidden" id="roamingBlockLogsWrap">
          <div class="roaming-wb-row">
            <span class="roaming-wb-key">近期熔断拦截日志</span>
            <span class="pill err" id="roamingBlockLogsCount">0 条</span>
          </div>
          <div class="roaming-block-list" id="roamingBlockLogsList"></div>
        </div>

        <div class="repair-bar hidden" id="roamingGuardAlert">
          <span class="repair-bar-text" id="roamingGuardAlertText"></span>
        </div>
        <div class="pair-box hidden" id="ucCodeDrawer">
          <div class="input-row">
            <input type="text" id="ucCodeInput" placeholder="粘贴 cairn-roam:// 回家漫游接入码">
            <button type="button" class="btn btn-primary" id="btnApplyUniversalCode">快速连入</button>
          </div>
          <div class="rl-pair-toggle-row">
            <span class="pill hidden" id="rlStatusPill">未绑定</span>
            <button type="button" class="footer-link" id="btnToggleRlPair">或使用 6 位组网配对码绑定 ▾</button>
          </div>
          <div class="pair-box hidden" id="rlPairDrawer">
            <div class="discover-row hidden" id="rlDiscoverRow"></div>
            <div class="input-row">
              <input type="text" id="rlPairRouterUrlInput" placeholder="路由器地址（如 http://192.168.101.1）" value="http://192.168.101.1">
            </div>
            <div class="input-row">
              <input type="text" id="rlPairCodeInput" placeholder="输入或粘贴 6 位配对码 / 配对串">
              <button type="button" class="btn btn-primary" id="btnRlPairSubmit">绑定</button>
            </div>
          </div>
        </div>
        <div class="msg-hint" id="ucHintText"></div>
        <div class="msg-hint" id="rlHintText"></div>
      </section>

      <!-- 2.5 局域网效率工具（折叠收纳，连接态按需展开：远程桌面 / NAS / 快传，管理员含远程开机） -->
      <button type="button" class="roaming-collapse-link hidden" id="lanToolsCollapseToggle" aria-expanded="false" aria-controls="popoverLanToolsCard">
        <span id="lanToolsCollapseToggleText">局域网效率工具（桌面 / NAS / 快传） ▸</span>
      </button>

      <section class="section-card hidden" id="popoverLanToolsCard">
        <div class="section-head">
          <div class="section-head-title">
            <span class="section-title">局域网效率工具</span>
            <span class="pill" id="lanToolsSummaryPill">待加载</span>
          </div>
          <button type="button" class="btn btn-xs" id="btnRefreshLanTools">刷新</button>
        </div>
        <div class="lan-tools-subhead" id="lanToolsDevicesSubhead">局域网电脑（远程桌面）</div>
        <div class="compact-list" id="lanToolsDevicesList">
          <div class="router-sub">正在加载局域网设备...</div>
        </div>
        <div class="lan-tools-subhead">内网服务 / NAS 一键直达</div>
        <div class="lan-svc-grid" id="lanToolsServicesList">
          <div class="router-sub">暂无快捷服务</div>
        </div>
        <div class="lan-tools-subhead">跨设备快传 &amp; 剪贴板</div>
        <div class="compact-list" id="lanToolsSynergyList"></div>
        <div class="msg-hint" id="lanToolsHint"></div>
      </section>
      </div>

      <!-- Tab 2: 设备与引擎（本机运行状态 + 在线设备 + 本机 AI 引擎） -->
      <div class="tab-pane" id="paneDevices" data-pane="devices" role="tabpanel" aria-labelledby="btnTabDevices">
      <!-- 2.0 核心本机状态卡（5 枚等高 22px 语义胶囊 + 点击展开紧凑处置条 + 34px 快捷操作栏） -->
      <section class="section-card" id="popoverLocalStatusCard">
        <div class="section-head">
          <span class="section-title">本机运行状态</span>
          <span class="pill" id="localOverallPill">检测中</span>
        </div>
        <div class="local-guide-tip" id="localStatusGuide">正在检测本机网络环境...</div>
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
          <button type="button" class="pill status-pill" id="pillLocalVpn" data-status-key="vpn" title="点击查看第三方代理软件冲突详情">
            <span class="status-dot"></span><span>软件冲突</span>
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
        <div class="joint-diag-export-row">
          <button type="button" class="btn btn-xs btn-joint-export" id="btnExportJointDiag" title="导出已脱敏的电脑+路由器联合排障包，可直接发给客服排查">导出联合排障包（电脑+路由器）</button>
        </div>
        <div class="doctor-result-box hidden" id="doctorResultBox"></div>
        <div class="msg-hint" id="localStatusHint"></div>
      </section>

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
        <button type="button" class="collapse-toggle hidden" id="lanDevicesExpandToggle" aria-expanded="false">
          <span id="lanDevicesExpandText">展开全部 (0) ▾</span>
        </button>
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

      <!-- 2.9 多账号 / 指纹浏览器隔离启动器（无端口池时默认 hidden 零占位） -->
      <section class="section-card hidden" id="popoverIsolationCard">
        <div class="section-head">
          <span class="section-title">多账号隔离启动器</span>
          <div class="section-head-actions">
            <span class="pill" id="isolationPortsCountPill">0 个端口</span>
            <button type="button" class="btn btn-xs" id="btnRefreshIsolationPorts">刷新</button>
          </div>
        </div>
        <div class="compact-list" id="isolationPortsList"></div>
        <div class="msg-hint" id="isolationPortsHint"></div>
      </section>

      <!-- 2.10 路由器实用插件按需协同（未安装对应运行中插件时默认 hidden 零占位） -->
      <section class="section-card hidden" id="popoverPluginSynergyCard">
        <div class="section-head">
          <span class="section-title">路由器插件协同</span>
          <div class="section-head-actions">
            <span class="pill" id="synergyPluginsCountPill">0 项</span>
            <button type="button" class="btn btn-xs" id="btnRefreshSynergyPlugins">刷新</button>
          </div>
        </div>
        <div class="compact-list" id="synergyPluginsList"></div>
        <input type="file" id="synergyQuickDropInput" class="hidden">
        <div class="msg-hint" id="synergyPluginsHint"></div>
      </section>
      </div>

      <!-- Tab 3: 设置（面向新手小白：常规设置 3 项 + 默认折叠的高级设置与系统服务） -->
      <div class="tab-pane" id="paneSettings" data-pane="settings" role="tabpanel" aria-labelledby="btnTabSettings">
      <section class="section-card" id="popoverPrefsCard">
        <div class="section-head">
          <span class="section-title">常规设置</span>
        </div>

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
          <div style="min-width:0;flex:1">
            <div class="toggle-label">无感自动漫游</div>
            <div class="toggle-desc">离网自动开启 AI 专注护航，回网自动释放直连</div>
          </div>
          <label class="switch" title="开启后离开路由器网络自动切入 AI 专注护航，回到内网自动恢复直连">
            <input type="checkbox" id="chkSettingsRoamingAuto">
            <span class="slider"></span>
          </label>
        </div>

        <div class="toggle-row">
          <div>
            <div class="toggle-label">开机自动启动</div>
            <div class="toggle-desc">开机后在右下角静默运行，随时保护网络</div>
          </div>
          <label class="switch">
            <input type="checkbox" id="chkAutoStart">
            <span class="slider"></span>
          </label>
        </div>
        <div class="toggle-row">
          <div>
            <div class="toggle-label">免打扰模式</div>
            <div class="toggle-desc">关闭常规气泡提醒，仅保留重要异常通知</div>
          </div>
          <label class="switch">
            <input type="checkbox" id="chkMuteNotif">
            <span class="slider"></span>
          </label>
        </div>
        <div class="msg-hint" id="settingsHint"></div>
      </section>

      <button type="button" class="roaming-collapse-link" id="settingsAdvancedToggle" aria-expanded="false" aria-controls="popoverAdvancedSettingsCard">
        <span id="settingsAdvancedToggleText">高级设置与系统服务 ▸</span>
      </button>

      <section class="section-card hidden" id="popoverAdvancedSettingsCard">
        <div class="section-head">
          <span class="section-title">高级设置与系统服务</span>
        </div>
        <div class="toggle-row">
          <div style="min-width:0;flex:1">
            <div class="toggle-label">路由器协同状态</div>
            <div class="toggle-desc" id="busDetailText">连接路由器后，可在路由器后台统一管理本机协同能力</div>
          </div>
          <span class="pill" id="busStatePill">未连接</span>
        </div>
        <div class="toggle-row roaming-svc-block" id="roamingServiceActionRow" title="Windows 后台防抢跑护航服务（CairnRoamingSvc）：在路由器同一局域网内无需开启，仅外出离网使用时需要">
          <div class="roaming-svc-head">
            <div class="toggle-label">出差防抢跑系统服务</div>
            <span class="pill" id="roamingSvcStatusBadge">未开启</span>
          </div>
          <div class="toggle-desc roaming-svc-desc" id="roamingSvcSettingsDesc">在路由器同一局域网内无需开启，仅外出离网使用时需要</div>
          <div class="roaming-svc-actions">
            <button type="button" class="btn btn-xs" id="btnInstallRoamingSvc" title="点击后在系统管理员授权弹窗中点「是」即可开启">按需开启</button>
            <button type="button" class="btn btn-xs btn-subtle-danger hidden" id="btnUninstallRoamingSvc" title="停用并彻底清理 CairnRoamingSvc 系统服务与防火墙规则">卸载服务</button>
          </div>
        </div>
        <div class="toggle-row">
          <div style="min-width:0;flex:1">
            <div class="toggle-label">启动后自动恢复上次异地连接</div>
            <div class="toggle-desc">打开电脑助手时自动重连上次保存的异地网络</div>
          </div>
          <label class="switch">
            <input type="checkbox" id="chkRemoteLanAutoConnect">
            <span class="slider"></span>
          </label>
        </div>
        <div class="toggle-row plugin-push-block hidden" id="adminPluginPushRow" title="仅管理员可用：通过路由器官方预校验接口安装离线插件包">
          <div class="roaming-svc-head">
            <div class="toggle-label">推送离线插件包</div>
            <span class="pill">仅管理员</span>
          </div>
          <div class="toggle-desc roaming-svc-desc">点击选择或拖入 .tar.gz / .tgz 插件包，经本地校验后推送至路由器官方预检接口</div>
          <div class="plugin-push-dropzone" id="pluginPushDropzone">
            <button type="button" class="btn btn-xs" id="btnPickPluginPkg">选择 .tar.gz 包</button>
            <span class="plugin-push-file" id="pluginPushFileName">支持点击选择或拖入（上限 64 MiB）</span>
            <input type="file" id="pluginPkgFileInput" accept=".tar.gz,.tgz,application/gzip" class="hidden">
          </div>
          <div class="msg-hint" id="pluginPushHint"></div>
        </div>
        <div class="toggle-row" id="repairBackupRow">
          <div style="min-width:0;flex:1">
            <div class="toggle-label" id="settingsRoleText">当前权限：待配对</div>
            <div class="toggle-desc hidden" id="repairBackupSummary"></div>
          </div>
          <button type="button" class="btn btn-xs hidden" id="btnSettingsRestoreBackup">还原配置备份</button>
        </div>
      </section>
      </div>
    </div>
    <div class="global-update-bar hidden" id="globalUpdateBar" role="status" aria-live="polite">
      <div class="global-update-left">
        <span class="brand-dot" id="globalUpdateDot"></span>
        <span class="global-update-text" id="globalUpdateText">正在检查更新...</span>
      </div>
      <div class="global-update-actions">
        <button type="button" class="btn btn-xs btn-primary hidden" id="btnGlobalUpdateAction">立即更新</button>
        <button type="button" class="icon-btn global-update-close" id="btnGlobalUpdateClose" title="关闭提示" aria-label="关闭更新提示">×</button>
      </div>
    </div>
    <footer class="popover-footer" id="popoverFooter">
      <div class="footer-left">
        <button type="button" class="footer-link" id="btnOpenRouterAdmin" title="供拥有路由器管理权限的管理员按需使用">打开路由器管理后台 ↗</button>
      </div>
      <div class="footer-right">
        <span class="brand-ver" id="helperVersionPill">v1.5.4</span>
        <span class="status-sep">·</span>
        <button type="button" class="footer-link" id="btnCheckUpdate">检查更新</button>
      </div>
    </footer>
    <!-- 防风控安全提醒处理抽屉（壳内覆盖层，默认 hidden，点击顶部单行告警条“查看处理”展开） -->
    <section class="ai-drawer risk-drawer hidden" id="riskAlertDrawer" role="dialog" aria-modal="true" aria-labelledby="riskDrawerTitle">
      <header class="ai-drawer-head">
        <div class="ai-drawer-title-row">
          <span class="section-title" id="riskDrawerTitle">防风控安全提醒（0 项）</span>
          <span class="pill err" id="antiRiskCountPill">0 项</span>
        </div>
        <div class="section-head-actions">
          <button type="button" class="icon-btn" id="btnCloseRiskDrawer" title="关闭（Esc）" aria-label="关闭防风控安全提醒">×</button>
        </div>
      </header>
      <div class="risk-drawer-body">
        <div class="anti-risk-list" id="antiRiskList"></div>
        <div class="msg-hint" id="antiRiskHint"></div>
      </div>
    </section>
    <!-- P1-2: AI 助手多模态流式诊断抽屉（默认 hidden，不撑爆主屏） -->
    <section class="ai-drawer hidden" id="aiDiagDrawer" aria-label="AI 诊断助手">
      <header class="ai-drawer-head">
        <div class="ai-drawer-title-row">
          <span class="section-title">AI 诊断</span>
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
          <div class="ai-empty-title">联动路由器 AI 助手</div>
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
