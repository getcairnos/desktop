package main

const panelBodyHTML = `<body>
<div class="popover-stage">
  <main class="popover-shell" id="trayPopoverShell">
    <header class="popover-header popover-topbar" id="popoverTopbar">
      <span class="topbar-status-btn" id="headerConnPill" title="正在检测路由器连接状态" aria-label="路由器连接状态">
        <span class="brand-dot" id="headerOnlineDot"></span>
      </span>
      <nav class="popover-tabs" id="popoverTabNav" role="tablist" aria-label="控制面板导航">
        <button type="button" class="tab-btn" id="btnTabOverview" data-tab="overview" role="tab" aria-controls="paneOverview" aria-selected="true">概览</button>
        <button type="button" class="tab-btn" id="btnTabRoaming" data-tab="roaming" role="tab" aria-controls="paneRoaming" aria-selected="false">护航</button>
        <button type="button" class="tab-btn" id="btnTabAI" data-tab="ai" role="tab" aria-controls="paneAI" aria-selected="false">AI</button>
        <button type="button" class="tab-btn" id="btnTabDevices" data-tab="devices" role="tab" aria-controls="paneDevices" aria-selected="false"><span>设备</span><span class="tab-badge hidden" id="tabDevicesBadge">0</span></button>
        <button type="button" class="tab-btn" id="btnTabSettings" data-tab="settings" role="tab" aria-controls="paneSettings" aria-selected="false">设置</button>
      </nav>
      <button type="button" class="icon-btn" id="btnQuickTheme" title="切换外观主题（当前：跟随系统）" aria-label="切换外观主题">
        <svg id="quickThemeIcon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
          <circle cx="12" cy="12" r="4"></circle>
          <path d="M12 2v2"></path><path d="M12 20v2"></path>
          <path d="m4.93 4.93 1.41 1.41"></path><path d="m17.66 17.66 1.41 1.41"></path>
          <path d="M2 12h2"></path><path d="M20 12h2"></path>
          <path d="m6.34 17.66-1.41 1.41"></path><path d="m19.07 4.93-1.41 1.41"></path>
        </svg>
      </button>
    </header>

    <div class="popover-body">
      <!-- Tab 1: 概览（统一问题入口 + 按需提醒 + 智能环境守护(有异常才显) + 当前连接(安稳态单行折叠) + 本机运行状态 + 本周护航价值） -->
      <div class="tab-pane" id="paneOverview" data-pane="overview" role="tabpanel" aria-labelledby="btnTabOverview">
      <!-- 0.0 统一问题入口（任意门：极简单行输入 + 白盒结果/回执卡，非聊天窗口） -->
      <section class="intent-quick-wrap" id="intentQuickBar">
        <div class="intent-input-row">
          <input type="text" id="intentQueryInput" placeholder="有什么需要帮忙的？" autocomplete="off" spellcheck="false" aria-label="统一问题入口">
          <button type="button" class="btn btn-primary btn-sm" id="btnIntentSubmit">执行</button>
        </div>
        <div class="intent-result-card hidden" id="intentResultCard" role="status" aria-live="polite">
          <div class="intent-result-head">
            <div class="intent-result-badges">
              <span class="pill" id="intentRoutePill">自动分拣</span>
              <span class="pill" id="intentStatusPill">已完成</span>
            </div>
            <div class="intent-result-head-actions">
              <button type="button" class="btn btn-xs" id="btnIntentSaveRecipe" title="将本次任务存为免 Token 快捷配方">存为快捷配方</button>
              <button type="button" class="icon-btn intent-close-btn" id="btnIntentResultClose" title="收起结果" aria-label="收起结果">×</button>
            </div>
          </div>
          <div class="intent-result-answer" id="intentResultAnswer"></div>
          <div class="intent-result-meta hidden" id="intentResultMeta"></div>
          <div class="msg-hint" id="intentResultHint"></div>
        </div>
      </section>

      <!-- 0.02 新装 AI 工具一键对齐轻量提示条（无新工具时默认 hidden 零占位） -->
      <div class="stage3-inline-banner hidden" id="toolOnboardingBanner" role="status" aria-live="polite">
        <div class="stage3-banner-left">
          <span class="brand-dot warn" aria-hidden="true"></span>
          <span class="stage3-banner-text" id="toolOnboardingBannerText">发现新装 AI 工具，可一键对齐配置</span>
        </div>
        <div class="stage3-banner-actions">
          <button type="button" class="btn btn-xs btn-primary" id="btnOnboardingAlign">一键对齐</button>
          <button type="button" class="btn btn-xs" id="btnOnboardingDismiss">忽略</button>
        </div>
      </div>

      <!-- 0.04 同机浏览器扩展互信待确认条（无请求时默认 hidden 零占位） -->
      <div class="stage3-inline-banner ext-trust-banner hidden" id="extTrustPendingBanner" role="alert" aria-live="polite">
        <div class="stage3-banner-left">
          <span class="brand-dot warn" aria-hidden="true"></span>
          <span class="stage3-banner-text" id="extTrustBannerText">浏览器助手请求免输码继承路由器凭证</span>
        </div>
        <div class="stage3-banner-actions">
          <button type="button" class="btn btn-xs btn-primary" id="btnExtTrustApprove">允许</button>
          <button type="button" class="btn btn-xs" id="btnExtTrustReject">拒绝</button>
        </div>
      </div>

      <!-- 0. 单行紧凑防风控告警条（无告警时默认 hidden 零占位，点击查看处理弹出壳内抽屉） -->
      <div class="anti-risk-banner hidden" id="popoverAntiRiskCard" role="status" aria-live="polite">
        <div class="anti-risk-banner-left">
          <span class="brand-dot err" id="antiRiskBannerDot"></span>
          <span class="anti-risk-banner-text" id="antiRiskBannerText">防风控提醒 · 0 项</span>
        </div>
        <button type="button" class="btn btn-xs anti-risk-banner-btn" id="btnOpenRiskDrawer">查看处理</button>
      </div>

      <!-- 0.1 待确认高危操作提醒条（无挂起红档操作时默认 hidden 零占位，点击一键跳转至设置页处理） -->
      <div class="anti-risk-banner desktop-red-banner hidden" id="desktopRedPendingBanner" role="alert" aria-live="polite">
        <div class="anti-risk-banner-left">
          <span class="brand-dot err" aria-hidden="true"></span>
          <span class="anti-risk-banner-text" id="desktopRedPendingText">有 0 项高危操作待人工确认</span>
        </div>
        <button type="button" class="btn btn-xs btn-primary" id="btnJumpDesktopApprovals">前往处理</button>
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

      <!-- 0.8 当前场景一句话结论 + 一键 AI 自动诊断修复（有异常或主动触发时显示，常态零占位） -->
      <section class="autopilot-card hidden" id="popoverAutopilotCard">
        <div class="section-head">
          <div class="section-head-title">
            <span class="section-title">智能环境守护</span>
            <span class="pill" id="autopilotScenePill">检测中</span>
          </div>
          <div class="autopilot-actions">
            <button type="button" class="btn btn-xs btn-primary" id="btnAutopilotDiagnose">AI 诊断</button>
            <button type="button" class="btn btn-xs hidden" id="btnAutopilotFix">一键修复</button>
          </div>
        </div>
        <div class="autopilot-summary-row">
          <div class="autopilot-summary-text" id="autopilotSceneSummary">正在感知当前网络场景与本机环境...</div>
        </div>
        <div class="autopilot-result-box hidden" id="autopilotResultBox"></div>
        <div class="msg-hint" id="autopilotHint"></div>
      </section>

      <!-- 1. 当前连接（已连接安稳态默认单行紧凑折叠，异常/未连接/主动展开时呈现完整引导） -->
      <section class="section-card" id="popoverRouterCard">
        <div class="cairn-drop-overlay hidden" id="cairnDropOverlay" aria-hidden="true">松开鼠标即可导入 .cairn 连接文件</div>
        <div class="router-calm-row" id="routerCalmRow">
          <div class="router-calm-left" id="routerCalmLeft" title="已就绪，正常上网即可（关闭窗口会在右下角安静运行）">
            <span class="router-calm-name" id="routerCalmName">成蹊 CairnOS</span>
            <span class="pill ok router-calm-pill" id="routerCalmPill" title="已就绪，正常上网即可（关闭窗口会在右下角安静运行）">守护中</span>
            <span class="pill role-pill" id="headerRolePill" title="当前设备配对权限">待配对</span>
            <span class="pill expires-pill hidden" id="headerExpiresPill" title="临时授权剩余有效期"></span>
          </div>
          <button type="button" class="btn btn-xs" id="btnCalmTogglePairBox">切换/接入</button>
        </div>
        <div class="section-head router-card-head">
          <div class="section-head-title">
            <span class="section-title">当前连接</span>
            <span class="pill" id="routerOnlinePill">检测中</span>
            <span class="pill role-pill hidden" id="routerCardRolePill" title="当前设备配对权限"></span>
            <span class="pill expires-pill hidden" id="routerCardExpiresPill" title="临时授权剩余有效期"></span>
          </div>
          <button type="button" class="btn btn-xs" id="btnTogglePairBox">切换/接入</button>
        </div>
        <div class="router-line">
          <div style="min-width:0;flex:1">
            <div class="router-name" id="routerDisplayName">成蹊 CairnOS</div>
            <div class="router-sub" id="routerStatusSub">正在检测连接状态...</div>
            <div class="guardian-summary-row hidden" id="guardianSummaryRow">
              <span class="guardian-summary-text" id="guardianSummaryText"></span>
              <span class="pill ok hidden" id="routerAiDlpPill" title="路由器已启用 AI 敏感信息脱敏防护">AI 脱敏</span>
            </div>
          </div>
        </div>

        <div class="connect-cta-row hidden" id="routerConnectCtaRow">
          <button type="button" class="btn btn-primary connect-cta-btn" id="btnQuickConnectRouter">一键申请接入（无需输码）</button>
          <div class="connect-cta-secondary-row">
            <button type="button" class="btn btn-sm connect-cairn-btn" id="btnQuickImportCairnFile" title="导入路由器导出的 1KB .cairn 连接文件，或直接拖入本卡片">导入 .cairn 文件</button>
            <button type="button" class="footer-link connect-fallback-link" id="btnTogglePairFallback">配对码 / 扫码接入 ▾</button>
          </div>
        </div>

        <div class="tunnel-pair-box hidden" id="tunnelQuickPairBox" role="region" aria-label="异地隧道补配对">
          <div class="tunnel-pair-tip" id="tunnelQuickPairTip">无需重连隧道或填写路由器地址，直接输入 8 位配对码即可完成最后一步</div>
          <div class="input-row">
            <input type="text" id="tunnelPairCodeInput" placeholder="输入 8 位配对码（如 ABCD-EFGH）" autocomplete="off" spellcheck="false" aria-label="8 位配对码">
            <button type="button" class="btn btn-primary" id="btnTunnelPairClaim">一键连接</button>
          </div>
          <div class="msg-hint" id="tunnelPairHint"></div>
        </div>

        <div class="compact-list hidden" id="savedRoutersList"></div>

        <div class="pair-box hidden" id="pairDrawerCard">
          <div class="discover-row hidden" id="pairDiscoverRow"></div>
          <div class="pair-qr-bar" id="pairQrBar">
            <div class="pair-qr-actions">
              <button type="button" class="btn btn-xs" id="btnPairCaptureQR" title="内存态截取当前屏幕并自动识别配对或漫游二维码（零落盘）">截屏识码</button>
              <button type="button" class="btn btn-xs" id="btnPairPickQR" title="从本地选择二维码截图进行识别">选图识码</button>
              <button type="button" class="btn btn-xs" id="btnPairImportCairnFile" title="导入路由器导出的 1KB .cairn 连接文件，一键自动连接">导入 .cairn 文件</button>
              <input type="file" id="pairQRFileInput" accept="image/*" class="hidden">
              <input type="file" id="pairCairnFileInput" accept=".cairn,.json,.txt" class="hidden">
            </div>
            <span class="pair-qr-tip">支持 Ctrl+V 粘贴二维码截图</span>
          </div>
          <div class="input-row">
            <input type="text" id="pairRouterIpInput" placeholder="路由器地址（如 192.168.101.1，跨城漫游留空即可）">
            <button type="button" class="btn" id="btnPairStart">请求连接</button>
          </div>
          <div class="input-row">
            <input type="text" id="pairCodeInput" placeholder="粘贴 8 位配对码、cairn-roam:// 接入码或导入 .cairn 文件" autocomplete="off" spellcheck="false">
            <button type="button" class="btn btn-primary" id="btnPairCodeClaim">一键连接</button>
          </div>
          <div class="pair-hint-row">
            <div class="msg-hint" id="pairHintText"></div>
            <button type="button" class="footer-link pair-hint-cairn-btn hidden" id="btnPairHintImportCairn">改选 .cairn 文件</button>
          </div>
        </div>
      </section>

      <!-- 1.5 本机运行状态（5 枚等高 22px 语义胶囊 + 点击展开紧凑处置条 + 34px 快捷操作栏） -->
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

      <!-- 1.8 极简本周价值卡（静音无弹窗，4 格紧凑指标） -->
      <section class="section-card value-stats-card" id="weeklyValueCard">
        <div class="section-head">
          <span class="section-title">本周护航价值</span>
          <span class="pill" id="weeklyValueWeekPill">本周</span>
        </div>
        <div class="value-stats-grid">
          <div class="value-stat-tile" title="本周稳定护航与漫游累计时长">
            <div class="value-stat-val" id="valStatGuardTime">0m</div>
            <div class="value-stat-lbl">本周护航</div>
          </div>
          <div class="value-stat-tile" title="本周自动自愈修复次数（含 0 Token 蒸馏秒修）">
            <div class="value-stat-val" id="valStatAutoHeals">0</div>
            <div class="value-stat-lbl">自动自愈</div>
          </div>
          <div class="value-stat-tile" title="本周本机算力共享节省云端 API 调用次数">
            <div class="value-stat-val" id="valStatSharedCalls">0</div>
            <div class="value-stat-lbl">共享省云端</div>
          </div>
          <div class="value-stat-tile" title="本周端侧脱敏盾拦截敏感信息次数">
            <div class="value-stat-val" id="valStatDlpHits">0</div>
            <div class="value-stat-lbl">DLP 脱敏拦截</div>
          </div>
        </div>
      </section>
      </div>

      <!-- Tab 2: 护航（随身 AI 护航直接呈现 + 局域网效率工具 WOL/NAS/快传，保持内网零红钮 ADR-027） -->
      <div class="tab-pane" id="paneRoaming" data-pane="roaming" role="tabpanel" aria-labelledby="btnTabRoaming">
      <!-- 2.1 随身 AI 护航与异地回连（直接呈现，低频工程详情默认收进高级详情折叠区） -->
      <section class="section-card" id="popoverRoamingCard">
        <div class="section-head">
          <div class="section-head-title">
            <span class="section-title">随身 AI 护航</span>
            <span class="pill" id="roamingStatePill">待命</span>
          </div>
          <div class="section-head-actions">
            <button type="button" class="btn btn-xs btn-primary hidden" id="btnSyncRoamingFromRouter" title="直接从已连接的路由器自动同步随身护航配置">一键同步配置</button>
            <button type="button" class="btn btn-xs" id="btnToggleUcDrawer" aria-expanded="false" aria-controls="roamingAdvancedDrawer" title="展开护航高级详情与内网快捷直达">高级详情 ▾</button>
          </div>
        </div>
        <div class="roaming-status-line" id="roamingServiceSub" title="离网自动开启 AI 专注护航，回网自动释放直连">随身护航待命</div>
        <div class="roaming-upgrade-bar hidden" id="roamingUpgradeBar">
          <span class="roaming-upgrade-tip" id="roamingUpgradeTip">支持 Windows 远程桌面与内网 IP 直连</span>
          <button type="button" class="btn btn-xs btn-primary" id="btnUpgradeFullTunnel" title="自动补齐 wintun.dll 并开启后台护航服务，支持 Windows 远程桌面与内网 IP 直连">一键开启完整通道</button>
        </div>
        <div class="msg-hint" id="roamingSyncHint"></div>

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

        <!-- 仅在真实连通且已绑定异地组网时紧凑呈现流量模式，严禁渲染假绿灯列表 -->
        <div class="rl-bound-wrap hidden" id="popoverRemoteLanCard">
          <div class="rl-mode-bar" id="rlTrafficRow">
            <span class="rl-mode-label">流量模式</span>
            <div class="seg-group" role="group" aria-label="流量模式">
              <button type="button" class="seg-btn active" id="btnRlModeLan" data-rl-mode="lan">仅连内网</button>
              <button type="button" class="seg-btn" id="btnRlModeExit" data-rl-mode="exit">走该路由出口</button>
            </div>
          </div>
        </div>

        <div class="repair-bar hidden" id="roamingGuardAlert">
          <span class="repair-bar-text" id="roamingGuardAlertText"></span>
        </div>

        <!-- 高级详情与手动接入折叠区（默认收起，专家与手动配对按需展开） -->
        <div class="roaming-adv-drawer hidden" id="roamingAdvancedDrawer">
          <div class="toggle-row roaming-adv-row">
            <div style="min-width:0;flex:1">
              <div class="toggle-label">无感自动漫游</div>
            </div>
            <div class="section-head-actions">
              <span class="pill" id="roamingAutoStatusPill">未开启</span>
              <button type="button" class="footer-link" id="btnJumpSettingsRoamingAuto" title="前往「设置」页开启或关闭无感自动漫游">前往设置 ↗</button>
            </div>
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
      </section>

      <!-- 2.2 局域网效率工具（远程桌面 / NAS / 快传，管理员含远程开机） -->
      <section class="section-card" id="popoverLanToolsCard">
        <div class="section-head">
          <div class="section-head-title">
            <span class="section-title">局域网效率工具</span>
            <span class="pill" id="lanToolsSummaryPill">待加载</span>
          </div>
          <button type="button" class="btn btn-xs" id="btnRefreshLanTools">刷新</button>
        </div>
        <div class="lan-tools-subhead" id="lanToolsDevicesSubhead">局域网电脑（远程桌面）</div>
        <div class="compact-list" id="lanToolsDevicesList">
          <div class="router-sub">连接路由器后可用（远程开机 / 桌面 / NAS / 快传）</div>
        </div>
        <button type="button" class="collapse-toggle hidden" id="lanToolsDevicesExpandToggle" aria-expanded="false">
          <span id="lanToolsDevicesExpandText">展开其余 0 台设备 ▾</span>
        </button>
        <div class="lan-tools-opt-section hidden" id="lanToolsServicesSection">
          <div class="lan-tools-subhead">内网服务 / NAS 一键直达</div>
          <div class="lan-svc-grid" id="lanToolsServicesList"></div>
        </div>
        <div class="lan-tools-opt-section hidden" id="lanToolsSynergySection">
          <div class="lan-tools-subhead">跨设备快传 &amp; 剪贴板</div>
          <div class="compact-list" id="lanToolsSynergyList"></div>
        </div>
        <div class="msg-hint" id="lanToolsHint"></div>
      </section>
      </div>

      <!-- Tab 3: AI（AI 共享中枢 + 本机 AI 引擎 + 共享护栏与端侧脱敏盾唯一真源） -->
      <div class="tab-pane" id="paneAI" data-pane="ai" role="tabpanel" aria-labelledby="btnTabAI">
      <!-- 3.1 AI 共享中枢 -->
      <section class="section-card" id="popoverAIShareHubCard">
        <div class="section-head">
          <div class="section-head-title">
            <span class="section-title">AI 共享中枢</span>
            <span class="pill" id="aiHubDetailModePill">检测中</span>
          </div>
          <button type="button" class="btn btn-xs" id="btnRefreshAIShareHub">刷新</button>
        </div>
        <div class="ai-hub-stats-grid">
          <div class="ai-hub-stat-box">
            <div class="ai-hub-stat-val" id="aiHubTodayReqs">0</div>
            <div class="ai-hub-stat-lbl">今日调用</div>
          </div>
          <div class="ai-hub-stat-box">
            <div class="ai-hub-stat-val" id="aiHubTodaySaved">$0.00</div>
            <div class="ai-hub-stat-lbl">估算省钱</div>
          </div>
          <div class="ai-hub-stat-box">
            <div class="ai-hub-stat-val" id="aiHubReadyCnt">0</div>
            <div class="ai-hub-stat-lbl">就绪引擎</div>
          </div>
        </div>
        <div class="rl-mode-bar" id="aiHubShareScopeRow">
          <span class="rl-mode-label">共享范围</span>
          <div class="seg-group" role="group" aria-label="算力共享范围">
            <button type="button" class="seg-btn active" id="btnShareScopeSelf" data-share-scope="self_only">仅自己使用</button>
            <button type="button" class="seg-btn" id="btnShareScopeTeam" data-share-scope="team_shared">团队共享</button>
          </div>
        </div>
        <div class="ai-hub-subhead">本机 AI 引擎健康与冷却态</div>
        <div class="compact-list" id="aiHubEnginesList">
          <div class="router-sub">正在扫描本机 AI 池...</div>
        </div>
        <div class="ai-engine-cooldown-note hidden" id="aiHubCooldownNote"></div>
        <div class="ai-hub-subhead">自定义本地 OpenAI 兼容 API</div>
        <div class="compact-list hidden" id="aiHubCustomList"></div>
        <button type="button" class="collapse-toggle custom-api-toggle" id="btnToggleCustomApiForm" aria-expanded="false" aria-controls="aiHubCustomForm">
          <span id="customApiToggleText">添加自定义本地 API ▸</span>
        </button>
        <div class="ai-hub-custom-form hidden" id="aiHubCustomForm">
          <div class="ai-hub-form-row">
            <input type="text" id="customApiNameInput" placeholder="名称（如 本地 vLLM）" autocomplete="off">
            <select id="customApiTierSelect" title="模型轻重档位">
              <option value="fast">快速档</option>
              <option value="strong">强力档</option>
            </select>
          </div>
          <div class="ai-hub-form-row">
            <input type="text" id="customApiUrlInput" placeholder="接口地址（如 http://127.0.0.1:8000/v1）" autocomplete="off" spellcheck="false">
          </div>
          <div class="ai-hub-form-row">
            <input type="text" id="customApiModelInput" placeholder="模型名（如 qwen2.5-7b）" autocomplete="off" spellcheck="false">
            <input type="password" id="customApiKeyInput" placeholder="API Key（可选）" autocomplete="off">
          </div>
          <div class="ai-hub-form-row">
            <button type="button" class="btn btn-xs btn-primary" id="btnAddCustomApi">添加并保存端点</button>
          </div>
        </div>
        <div class="msg-hint" id="aiHubHint"></div>
      </section>

      <!-- 3.2 本机官方 AI CLI 引擎一键引导 -->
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

      <!-- 3.3 共享护栏与端侧脱敏盾（唯一真源） -->
      <section class="section-card" id="aiShareGuardCard">
        <div class="section-head">
          <span class="section-title">共享护栏与端侧脱敏盾</span>
          <span class="guard-stat-inline" id="desktopGuardMetricsText">今日共享 0 次 · 已拦截脱敏 0 次</span>
        </div>
        <div class="guard-policy-box">
          <div class="toggle-row guard-toggle-row">
            <div style="min-width:0;flex:1">
              <div class="toggle-label">本机优先避让</div>
              <div class="toggle-desc">本机正在使用 AI 时自动让出对外算力共享</div>
            </div>
            <label class="switch">
              <input type="checkbox" id="chkGuardHostFirst" checked>
              <span class="slider"></span>
            </label>
          </div>
          <div class="toggle-row guard-toggle-row">
            <div style="min-width:0;flex:1">
              <div class="toggle-label">每日对外共享软上限（次/天）</div>
              <div class="toggle-desc">0 = 不限；自用建议 30–50 次，团队共享建议 100–200 次，超限自动保本机额度</div>
            </div>
            <div class="guard-limit-input-wrap">
              <input type="number" class="guard-num-input" id="inputGuardDailyLimit" min="0" max="99999" value="0" aria-label="每日对外共享软上限（次/天）">
              <span class="guard-unit-suffix">次/天</span>
            </div>
          </div>
          <div class="guard-preset-row" id="guardLimitPresets" role="group" aria-label="每日共享上限快捷档位">
            <span class="guard-preset-lbl">快捷档位</span>
            <div class="guard-preset-btns">
              <button type="button" class="btn btn-xs guard-preset-btn is-active" data-limit-preset="0">不限</button>
              <button type="button" class="btn btn-xs guard-preset-btn" data-limit-preset="50">50次</button>
              <button type="button" class="btn btn-xs guard-preset-btn" data-limit-preset="150">150次</button>
            </div>
          </div>
          <div class="toggle-row guard-toggle-row">
            <div style="min-width:0;flex:1">
              <div class="toggle-label">端侧敏感信息脱敏盾</div>
              <div class="toggle-desc">外发前在本地自动遮蔽密钥、邮箱、手机号与本机用户名</div>
            </div>
            <label class="switch">
              <input type="checkbox" id="chkGuardDLPEnabled" checked>
              <span class="slider"></span>
            </label>
          </div>
          <div class="guard-save-row">
            <button type="button" class="btn btn-xs btn-primary" id="btnSaveDesktopGuardCfg">保存护栏配置</button>
          </div>
        </div>
        <div class="msg-hint" id="aiGuardHint"></div>
      </section>
      </div>

      <!-- Tab 4: 设备（在线设备 + 多账号隔离启动器 + 路由器插件协同） -->
      <div class="tab-pane" id="paneDevices" data-pane="devices" role="tabpanel" aria-labelledby="btnTabDevices">
      <!-- 4.1 在线设备（统一节点 + 按能力渲染操作） -->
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
          <span id="lanDevicesExpandText">展开其余 0 台设备 ▾</span>
        </button>
        <button type="button" class="collapse-toggle hidden" id="otherDevicesToggle">
          <span id="otherDevicesToggleText">其他局域网终端 (0) ▾</span>
        </button>
        <div class="compact-list hidden" id="otherDevicesList"></div>
        <div class="msg-hint" id="lanDevicesHint"></div>
      </section>

      <!-- 4.2 多账号 / 指纹浏览器隔离启动器（无端口池时默认紧凑单行折叠头，有数据时自动展开） -->
      <section class="section-card collapsible-card is-collapsed" id="popoverIsolationCard">
        <button type="button" class="collapsible-head" data-collapse-card="popoverIsolationCard" aria-expanded="false" aria-controls="isolationCardBody">
          <span class="section-head-title">
            <span class="section-title">多账号隔离启动器</span>
            <span class="pill" id="isolationPortsCountPill">暂无</span>
          </span>
          <span class="collapsible-chevron" aria-hidden="true">▸</span>
        </button>
        <div class="collapsible-body" id="isolationCardBody">
          <div class="collapsible-toolbar">
            <button type="button" class="btn btn-xs" id="btnRefreshIsolationPorts">刷新</button>
          </div>
          <div class="compact-list" id="isolationPortsList">
            <div class="router-sub">路由器暂未开启隔离端口池</div>
          </div>
          <div class="msg-hint" id="isolationPortsHint"></div>
        </div>
      </section>

      <!-- 4.3 路由器实用插件按需协同（无协同插件时默认紧凑单行折叠头，有数据时自动展开） -->
      <section class="section-card collapsible-card is-collapsed" id="popoverPluginSynergyCard">
        <button type="button" class="collapsible-head" data-collapse-card="popoverPluginSynergyCard" aria-expanded="false" aria-controls="synergyCardBody">
          <span class="section-head-title">
            <span class="section-title">路由器插件协同</span>
            <span class="pill" id="synergyPluginsCountPill">暂无</span>
          </span>
          <span class="collapsible-chevron" aria-hidden="true">▸</span>
        </button>
        <div class="collapsible-body" id="synergyCardBody">
          <div class="collapsible-toolbar">
            <button type="button" class="btn btn-xs" id="btnRefreshSynergyPlugins">刷新</button>
          </div>
          <div class="compact-list" id="synergyPluginsList">
            <div class="router-sub">路由器暂未安装可协同实用插件</div>
          </div>
          <input type="file" id="synergyQuickDropInput" class="hidden">
          <div class="msg-hint" id="synergyPluginsHint"></div>
        </div>
      </section>
      </div>

      <!-- Tab 5: 设置（常规设置 + 已信任的虚拟网卡 + 安全工作区 + 智能协同与漫游 + 默认折叠的高级设置与系统服务） -->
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

      <!-- 已信任的虚拟网卡（唯一真源管理区：空态默认紧凑 1 行折叠，有记录时自动展开） -->
      <section class="section-card collapsible-card is-collapsed" id="trustedAdaptersCard">
        <button type="button" class="collapsible-head" data-collapse-card="trustedAdaptersCard" aria-expanded="false" aria-controls="trustedAdaptersBody">
          <span class="section-head-title">
            <span class="section-title">已信任的虚拟网卡</span>
            <span class="pill" id="trustedAdaptersCountPill">暂无</span>
          </span>
          <span class="collapsible-chevron" aria-hidden="true">▸</span>
        </button>
        <div class="collapsible-body" id="trustedAdaptersBody">
          <div class="toggle-desc" title="仅放行未接管公网默认路由的内网/NAS 虚拟网卡；若其开启公网出口接管，安全护栏仍会自动重新提醒。">仅放行未接管公网的虚拟网卡，开启公网接管自动重警</div>
          <div class="compact-list" id="trustedAdaptersList">
            <div class="router-sub">暂无已信任的虚拟网卡</div>
          </div>
          <div class="msg-hint" id="trustedAdaptersHint"></div>
        </div>
      </section>

      <!-- 安全工作区（默认紧凑折叠，保留状态胶囊；存在待确认红档操作时自动展开） -->
      <section class="section-card collapsible-card is-collapsed" id="desktopSafetyGuardCard">
        <button type="button" class="collapsible-head" data-collapse-card="desktopSafetyGuardCard" aria-expanded="false" aria-controls="desktopSafetyGuardBody">
          <span class="section-head-title">
            <span class="section-title">安全工作区</span>
            <span class="pill" id="desktopGuardSummaryPill">零目录授权</span>
          </span>
          <span class="collapsible-chevron" aria-hidden="true">▸</span>
        </button>
        <div class="collapsible-body" id="desktopSafetyGuardBody">
          <div class="collapsible-toolbar">
            <button type="button" class="btn btn-xs" id="btnRefreshDesktopGuard">刷新</button>
          </div>
          <!-- 子区 1：授权工作区目录 -->
          <div class="guard-subhead">
            <span>授权工作区目录</span>
            <div class="guard-quick-btns" id="desktopQuickWsBtns">
              <button type="button" class="btn btn-xs" id="btnQuickAddDesktop" data-quick-ws="desktop">快捷添加桌面</button>
              <button type="button" class="btn btn-xs" id="btnQuickAddDocuments" data-quick-ws="documents">快捷添加文档</button>
            </div>
          </div>
          <div class="input-row guard-ws-input-row">
            <input type="text" id="desktopWsPathInput" placeholder="输入本机文件夹绝对路径" autocomplete="off" spellcheck="false">
            <button type="button" class="btn btn-xs btn-primary" id="btnAddDesktopWs">添加</button>
          </div>
          <div class="compact-list" id="desktopWsList">
            <div class="router-sub">未授权任何目录（默认零权限）</div>
          </div>

          <!-- 子区 2：待确认任务清单（红档） -->
          <div class="guard-subhead">
            <span>待确认高危任务（红档）</span>
            <span class="pill" id="desktopApprovalsCountPill">0 项</span>
          </div>
          <div class="compact-list" id="desktopApprovalsList">
            <div class="router-sub">当前无待确认的高危操作</div>
          </div>

          <!-- 子区 3：最近操作快照与一键撤回（黄档） -->
          <div class="guard-subhead">
            <span>最近操作快照与一键撤回</span>
            <span class="pill" id="desktopReceiptsCountPill">0 条</span>
          </div>
          <div class="compact-list" id="desktopReceiptsList">
            <div class="router-sub">暂无桌面操作记录</div>
          </div>
          <div class="msg-hint" id="desktopGuardHint"></div>
        </div>
      </section>

      <!-- 智能协同与漫游（默认紧凑折叠，保留热键状态胶囊，点击标题行展开） -->
      <section class="section-card collapsible-card is-collapsed" id="stage3SettingsCard">
        <button type="button" class="collapsible-head" data-collapse-card="stage3SettingsCard" aria-expanded="false" aria-controls="stage3SettingsBody">
          <span class="section-head-title">
            <span class="section-title">智能协同与漫游</span>
            <span class="pill" id="hotkeyStatusPill">热键检测中</span>
          </span>
          <span class="collapsible-chevron" aria-hidden="true">▸</span>
        </button>
        <div class="collapsible-body" id="stage3SettingsBody">
          <div class="guard-subhead">
            <span>全局热键排障</span>
          </div>
          <div class="toggle-row guard-toggle-row">
            <div style="min-width:0;flex:1">
              <div class="toggle-label">启用全局呼出热键</div>
              <div class="toggle-desc">按下热键仅在当下采集脱敏剪贴板并唤起独立小窗</div>
            </div>
            <label class="switch">
              <input type="checkbox" id="chkHotkeyEnabled" checked>
              <span class="slider"></span>
            </label>
          </div>
          <div class="input-row hotkey-input-row">
            <input type="text" id="inputHotkeyCombo" value="Alt+Shift+A" placeholder="如 Alt+Shift+A" autocomplete="off" spellcheck="false" aria-label="全局热键组合">
            <button type="button" class="btn btn-xs btn-primary" id="btnSaveHotkey">保存</button>
          </div>
          <div class="msg-hint" id="hotkeyHint"></div>

          <div class="guard-subhead">
            <span>团队能力库同步</span>
            <button type="button" class="btn btn-xs" id="btnCapSyncRefresh">刷新同步</button>
          </div>
          <div class="router-sub" id="capSyncSummary">正在加载纯白能力样板与团队配方...</div>
          <div class="compact-list" id="capSyncList"></div>

          <div class="guard-subhead">
            <span>换机 30 秒满血漫游</span>
          </div>
          <div class="roam-actions-row">
            <button type="button" class="btn btn-xs btn-primary" id="btnRoamBackup">备份到路由器</button>
            <button type="button" class="btn btn-xs" id="btnRoamRestore">从路由器恢复</button>
            <button type="button" class="btn btn-xs" id="btnRoamExport">导出纯白配置</button>
          </div>
          <div class="msg-hint" id="roamProfileHint"></div>
        </div>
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
        <span class="brand-ver" id="helperVersionPill" title="成蹊 CairnOS 配套桌面端">v1.9.5 · CairnOS</span>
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
