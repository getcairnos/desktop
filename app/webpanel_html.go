package main

const panelBodyHTML = `<body>
<div class="popover-stage">
  <main class="popover-shell" id="trayPopoverShell">
    <header class="popover-header popover-topbar" id="popoverTopbar">
      <button type="button" class="icon-btn topbar-back-btn" id="btnTopbarBack" title="返回上一页 (Alt+←)" aria-label="返回上一页" disabled>←</button>
      <span class="topbar-status-btn" id="headerConnPill" title="正在检测路由器连接状态" aria-label="路由器连接状态">
        <span class="brand-dot" id="headerOnlineDot"></span>
      </span>
      <nav class="popover-tabs" id="popoverTabNav" role="tablist" aria-label="控制面板导航">
        <button type="button" class="tab-btn" id="btnTabOverview" data-tab="overview" role="tab" aria-controls="paneOverview" aria-selected="true">概览</button>
        <button type="button" class="tab-btn" id="btnTabRoaming" data-tab="roaming" role="tab" aria-controls="paneRoaming" aria-selected="false">护航</button>
        <button type="button" class="tab-btn" id="btnTabAI" data-tab="ai" role="tab" aria-controls="paneAI" aria-selected="false">AI</button>
        <button type="button" class="tab-btn" id="btnTabDevices" data-tab="devices" role="tab" aria-controls="paneDevices" aria-selected="false"><span>设备</span><span class="tab-badge hidden" id="tabDevicesBadge">0</span></button>
        <button type="button" class="tab-btn" id="btnTabSettings" data-tab="settings" role="tab" aria-controls="paneSettings" aria-selected="false"><span>设置</span><span class="tab-dot hidden" id="tabSettingsUpdateDot" title="发现路由器新版本" aria-label="发现路由器新版本"></span></button>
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

    <!-- v1.12.0 新手 3 步极简向导模式（未完成 3 步引导时默认呈现，可随时切换高级面板） -->
    <section class="beginner-wizard-view hidden" id="beginnerWizardView" aria-label="新手 3 步极简向导">
      <div class="bw-topbar">
        <div class="bw-brand">
          <span class="brand-dot" id="bwConnDot"></span>
          <span class="bw-title">新手 3 步引导</span>
        </div>
        <button type="button" class="footer-link bw-exit-link" id="btnExitBeginnerWizard" title="切换到完整 5 页签高级控制面板">进入高级面板 →</button>
      </div>
      <div class="bw-stepper" role="tablist" aria-label="3 步引导进度">
        <button type="button" class="bw-step active" id="bwStepper1" data-bw-step="1" role="tab" aria-selected="true">
          <span class="bw-step-num" id="bwStepNum1">1</span>
          <span class="bw-step-lbl">连接路由</span>
        </button>
        <span class="bw-step-arrow" aria-hidden="true">→</span>
        <button type="button" class="bw-step" id="bwStepper2" data-bw-step="2" role="tab" aria-selected="false">
          <span class="bw-step-num" id="bwStepNum2">2</span>
          <span class="bw-step-lbl">接入云主机</span>
        </button>
        <span class="bw-step-arrow" aria-hidden="true">→</span>
        <button type="button" class="bw-step" id="bwStepper3" data-bw-step="3" role="tab" aria-selected="false">
          <span class="bw-step-num" id="bwStepNum3">3</span>
          <span class="bw-step-lbl">开启安全舱</span>
        </button>
      </div>
      <div class="bw-body">
        <!-- Step 1: 连接路由器 -->
        <div class="bw-pane" id="bwStep1Pane" data-bw-pane="1">
          <div class="bw-card">
            <div class="bw-card-head">
              <div class="bw-card-title">第 1 步 · 连接路由器</div>
              <span class="pill" id="bwStep1Pill">检测中</span>
            </div>
            <div class="bw-card-desc">自动发现局域网内的 AI 路由器，一键完成安全配对，无需手动打开网页。</div>
            <div class="bw-status-box" id="bwRouterDiscoveryBox">
              <div class="bw-status-main" id="bwRouterDiscoveryTitle">正在扫描局域网路由器…</div>
              <div class="bw-status-sub" id="bwRouterDiscoverySub">请确认电脑已通过网线或 Wi-Fi 连接到路由器</div>
            </div>
            <div class="bw-field hidden" id="bwCudyPassWrap">
              <label class="bw-label" for="bwCudyPasswordInput">原厂路由器管理密码</label>
              <input type="password" class="vps-input" id="bwCudyPasswordInput" placeholder="输入 Cudy 原厂管理密码（8~64位）" autocomplete="off">
            </div>
            <div class="vps-progress-box hidden" id="bwFlashProgressBox">
              <div class="vps-progress-head">
                <span class="vps-progress-step" id="bwFlashProgressStep">准备刷机…</span>
                <span class="vps-progress-pct" id="bwFlashProgressPct">0%</span>
              </div>
              <div class="vps-progress-track"><div class="vps-progress-fill" id="bwFlashProgressFill" style="width:0%"></div></div>
              <div class="vps-progress-msg" id="bwFlashProgressMsg"></div>
            </div>
            <div class="bw-pass-pair-box hidden" id="bwStep1PassPairBox">
              <div class="bw-pass-pair-title">或直接输入路由器管理密码 1 秒完成配对（仅内存验证，零落盘）</div>
              <div class="bw-inline-row">
                <div class="pw-input-wrap">
                  <input type="password" class="vps-input" id="bwStep1RouterPassInput" placeholder="输入路由器管理密码" autocomplete="off" spellcheck="false" aria-label="路由器管理密码">
                  <button type="button" class="pw-eye-btn" id="btnToggleBwStep1RouterPass" aria-label="显示或隐藏密码" aria-pressed="false" title="显示/隐藏密码">👁</button>
                </div>
                <button type="button" class="btn btn-xs btn-primary" id="btnWizStep1PassPair">1 秒配对</button>
              </div>
            </div>
            <div class="bw-day0-row" id="bwDay0ActionRow" aria-label="新机开箱与救砖快捷入口">
              <button type="button" class="btn btn-xs bw-day0-btn" id="btnWizOpenOnboardQuickStart" title="展开新路由全自动刷机向导">新路由一键开箱刷机</button>
              <button type="button" class="btn btn-xs bw-day0-btn" id="btnWizOpenTFTPRecovery" title="救砖或刷回原厂固件（内置本地刷机服务，免装额外工具）">刷回原厂 / 救砖恢复</button>
            </div>
            <details class="bw-fold" id="bwManualConnectFold">
              <summary class="bw-fold-summary">手动输入路由器地址或连接码 ▾</summary>
              <div class="bw-fold-body">
                <div class="bw-inline-row">
                  <input type="text" class="vps-input" id="bwManualRouterInput" placeholder="如 192.168.123.1 或 6 位连接码" autocomplete="off" spellcheck="false">
                  <button type="button" class="btn btn-xs" id="btnWizManualConnect">连接</button>
                </div>
              </div>
            </details>
            <div class="msg-hint" id="bwStep1Hint"></div>
            <div class="bw-sticky-footer">
              <button type="button" class="btn btn-primary bw-primary-btn" id="btnWizStep1Primary">一键连接路由器</button>
            </div>
          </div>

          <!-- Wi-Fi 随机 MAC 自动检测与一键关闭提示卡（仅检测到随机 MAC 时展示） -->
          <div class="bw-amber-card hidden" id="wizWifiRandomMacCard" role="status" aria-live="polite">
            <div class="bw-amber-head">
              <span class="brand-dot warn" aria-hidden="true"></span>
              <span class="bw-amber-title">检测到 Wi-Fi 随机硬件地址</span>
            </div>
            <div class="bw-amber-desc" id="wizWifiRandomMacDesc">当前 Wi-Fi 开启了随机 MAC，重连后可能变更设备标识并导致专属云出口绑定失效。</div>
            <button type="button" class="btn btn-xs btn-primary" id="btnWizDisableRandomMac">一键关闭随机 Wi-Fi 地址</button>
            <div class="msg-hint" id="wizWifiRandomMacHint"></div>
          </div>
        </div>

        <!-- Step 2: 接入云服务器 -->
        <div class="bw-pane hidden" id="bwStep2Pane" data-bw-pane="2">
          <div class="bw-card">
            <div class="bw-card-head">
              <div class="bw-card-title">第 2 步 · 接入云服务器</div>
              <span class="pill" id="bwStep2Pill">待接入</span>
            </div>
            <div class="bw-card-desc">为本机独占锁定 1 条固定云出口，全程在助手内完成，无需跳转路由器后台。</div>

            <!-- 智能已有线路自动重绑区 -->
            <div class="bw-existing-box hidden" id="wizExistingLineBox">
              <div class="bw-existing-badge">检测到路由器已有可用云出口</div>
              <div class="bw-existing-title" id="wizExistingLineTitle">云出口-01</div>
              <div class="bw-existing-meta" id="wizExistingLineMeta">出口状态良好 · 支持本机一键独占锁定</div>
              <button type="button" class="btn btn-primary bw-primary-btn" id="btnWizRebindExisting">将本机直接锁定到已有云出口</button>
              <button type="button" class="footer-link bw-subtle-toggle" id="btnWizToggleNewVps">改用新云服务器接入 ▾</button>
            </div>
            <div class="msg-hint" id="bwStep2Hint"></div>

            <!-- 极简 2 字段新服务器表单（IP 与 SSH 端口紧凑并排 7:3 露出） -->
            <div class="bw-new-vps-box" id="wizNewVpsBox">
              <div class="vps-host-port-row">
                <div class="bw-field">
                  <div class="bw-field-label-row">
                    <label class="bw-label" for="wizVpsHostInput">服务器公网 IP</label>
                    <button type="button" class="vps-mini-action" id="btnWizVpsPasteParse" title="从剪贴板整段粘贴云厂商发来的 IP、端口、用户名和密码，本地自动拆分填入">整段粘贴识别</button>
                  </div>
                  <input type="text" class="vps-input" id="wizVpsHostInput" placeholder="如 198.51.100.10（支持整段粘贴）" autocomplete="off" spellcheck="false">
                </div>
                <div class="bw-field">
                  <div class="bw-field-label-row">
                    <label class="bw-label" for="wizVpsPortInput">SSH 端口</label>
                  </div>
                  <input type="text" class="vps-input" id="wizVpsPortInput" value="22" placeholder="22" inputmode="numeric" autocomplete="off" spellcheck="false">
                </div>
              </div>
              <div class="bw-field">
                <label class="bw-label" for="wizVpsPasswordInput">服务器登录密码</label>
                <div class="pw-input-wrap">
                  <input type="password" class="vps-input" id="wizVpsPasswordInput" placeholder="输入服务器 root 登录密码（仅内存使用）" autocomplete="off">
                  <button type="button" class="pw-eye-btn" id="btnToggleWizVpsPassword" aria-label="显示或隐藏密码" aria-pressed="false" title="显示/隐藏密码">👁</button>
                </div>
              </div>
              <details class="bw-fold" id="wizVpsAdvFold">
                <summary class="bw-fold-summary">高级选项（传输模式 / 用户名 / 备注）▾</summary>
                <div class="bw-fold-body">
                  <div class="bw-field">
                    <span class="bw-label">传输模式</span>
                    <div class="vps-auth-seg vps-deploy-mode-seg" role="group" aria-label="云服务器传输模式">
                      <button type="button" class="vps-auth-btn active" id="btnWizVpsModeTunnel" data-wiz-vps-mode="tunnel" aria-pressed="true">加密直连隧道（推荐）</button>
                      <button type="button" class="vps-auth-btn" id="btnWizVpsModeEgress" data-wiz-vps-mode="egress" aria-pressed="false">HTTPS 固定出口</button>
                    </div>
                  </div>
                  <div class="bw-adv-grid">
                    <div class="bw-field">
                      <label class="bw-label" for="wizVpsUserInput">用户名</label>
                      <input type="text" class="vps-input" id="wizVpsUserInput" value="root" placeholder="root" autocomplete="off" spellcheck="false">
                    </div>
                    <div class="bw-field">
                      <label class="bw-label" for="wizVpsSlotLabelInput">出口备注名（可选）</label>
                      <input type="text" class="vps-input" id="wizVpsSlotLabelInput" placeholder="如 云主机-01" autocomplete="off">
                    </div>
                  </div>
                </div>
              </details>
              <div class="vps-progress-box hidden" id="wizVpsProgressBox">
                <div class="vps-progress-head">
                  <span class="vps-progress-step" id="wizVpsProgressStep">步骤 1/4 · 校验路由器连通性</span>
                  <span class="vps-progress-pct" id="wizVpsProgressPct">0%</span>
                </div>
                <div class="vps-progress-track"><div class="vps-progress-fill" id="wizVpsProgressFill" style="width:0%"></div></div>
                <div class="vps-progress-msg" id="wizVpsProgressMsg"></div>
              </div>
              <div class="vps-error-box hidden" id="wizVpsErrorBox" role="alert">
                <div class="vps-error-msg" id="wizVpsErrorMsg"></div>
                <div class="vps-error-actions hidden" id="wizVpsErrorActionRow">
                  <button type="button" class="btn btn-xs btn-primary hidden" id="btnWizVpsForceReinstall">检测到该服务器已部署过出口服务，覆盖重接</button>
                </div>
              </div>
              <div class="bw-footer-note">
                <button type="button" class="footer-link" id="btnWizOpenVpsRecommend">还没买服务器？查看主流云厂商选购指引</button>
              </div>
              <div class="bw-sticky-footer">
                <button type="button" class="btn btn-primary bw-primary-btn" id="btnWizVpsStart">一键部署并绑定云出口</button>
              </div>
            </div>
          </div>
        </div>

        <!-- Step 3: 4 合 1 一键开启 AI 安全舱 -->
        <div class="bw-pane hidden" id="bwStep3Pane" data-bw-pane="3">
          <div class="bw-card">
            <div class="bw-card-head">
              <div class="bw-card-title">第 3 步 · 开启 AI 安全舱</div>
              <span class="pill" id="bwStep3Pill">待开启</span>
            </div>
            <div class="bw-card-desc">一键自动完成时区服务、浏览器插件、隔离安全舱与桌面图标配置，并直接启动安全舱。</div>
            <div class="bw-exit-strip" id="bwStep3ExitSummary">正在读取已锁定的专属云出口画像…</div>
            <div class="vps-cli-tip" id="bwStep3CliTip">
              <div class="vps-cli-tip-main">现在打开电脑上的 Claude Code / Codex / Gemini CLI / 安全舱，已自动走这台云主机的固定出口。</div>
              <details class="vps-cli-tip-more">
                <summary class="vps-cli-tip-summary">
                  <span class="vps-cli-tip-badge">进阶推荐</span>
                  <span class="vps-cli-tip-summary-text">在云主机安装 AI CLI（Claude Code / Codex / Gemini CLI）</span>
                  <span class="vps-cli-tip-chevron" aria-hidden="true">▾</span>
                </summary>
                <div class="vps-cli-tip-sub">1G 内存即可稳跑（脚本自动开启 2G Swap 保护）；3 人以上多并发建议 2G+。无需手动折腾环境，点击下方即可一键升级为自带防封护栏的 24h 远程算力节点。</div>
                <div class="vps-cli-tip-actions">
                  <button type="button" class="btn btn-xs btn-primary vps-cli-tip-upgrade-btn" id="btnBwStep3UpgradeComputeNode" data-upgrade-compute-source="wizard">一键把这台云主机升级为 24h 算力节点 →</button>
                  <button type="button" class="btn btn-xs vps-cli-tip-jump-btn" id="btnBwStep3OpenComputeNode" data-open-router-hash="#aiservice/models">前往路由器后台「远程算力节点」↗</button>
                </div>
              </details>
            </div>
            <ul class="bw-checklist" id="bwStep3Checklist" aria-label="安全舱 4 项自动准备进度">
              <li class="bw-check-item" id="wizSubstepTz">
                <span class="bw-check-icon" id="wizSubstepTzIcon">○</span>
                <span class="bw-check-text">1. 注册轻量时区后台服务</span>
                <span class="bw-check-state" id="wizSubstepTzState">待检查</span>
              </li>
              <li class="bw-check-item" id="wizSubstepExt">
                <span class="bw-check-icon" id="wizSubstepExtIcon">○</span>
                <span class="bw-check-text">2. 准备并校验 AI 浏览器插件</span>
                <span class="bw-check-state" id="wizSubstepExtState">待检查</span>
              </li>
              <li class="bw-check-item" id="wizSubstepVault">
                <span class="bw-check-icon" id="wizSubstepVaultIcon">○</span>
                <span class="bw-check-text">3. 创建隔离 AI 安全舱与桌面图标</span>
                <span class="bw-check-state" id="wizSubstepVaultState">待检查</span>
              </li>
              <li class="bw-check-item" id="wizSubstepLaunch">
                <span class="bw-check-icon" id="wizSubstepLaunchIcon">○</span>
                <span class="bw-check-text">4. 启动隔离 AI 安全舱浏览器</span>
                <span class="bw-check-state" id="wizSubstepLaunchState">待启动</span>
              </li>
            </ul>
            <div class="msg-hint" id="bwStep3Hint"></div>
            <div class="bw-sticky-footer">
              <button type="button" class="btn btn-primary bw-primary-btn" id="btnWizStep3Launch">一键配置并打开 AI 安全舱</button>
            </div>
          </div>
        </div>
      </div>
    </section>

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
          <div class="intent-result-title hidden" id="intentResultTitle"></div>
          <div class="intent-result-answer" id="intentResultAnswer"></div>
          <div class="intent-result-actions hidden" id="intentResultActions"></div>
          <div class="intent-result-suggestions hidden" id="intentResultSuggestions"></div>
          <div class="intent-result-meta hidden" id="intentResultMeta"></div>
          <div class="intent-result-feedback hidden" id="intentResultFeedback">
            <span class="intent-feedback-label">这个解答有帮助吗？</span>
            <div class="intent-feedback-btns">
              <button type="button" class="btn btn-xs" id="btnIntentFeedbackResolved" data-outcome="resolved">已解决 👍</button>
              <button type="button" class="btn btn-xs" id="btnIntentFeedbackUnresolved" data-outcome="unresolved">没解决</button>
            </div>
          </div>
          <div class="msg-hint" id="intentResultHint"></div>
        </div>
      </section>

      <!-- 0.005 已配对但路由器 0 线路时置顶露出「一键接入云主机」主引导卡（唯一真源：复用新手第 2 步接入面板，默认 hidden 零占位） -->
      <section class="section-card zero-lines-cloud-card hidden" id="overviewZeroLinesCloudCard" role="region" aria-label="一键接入云主机引导">
        <div class="zero-lines-cloud-head">
          <div class="section-head-title">
            <span class="section-title">尚未接入云主机</span>
            <span class="pill warn" id="overviewZeroLinesPill">0 条线路</span>
          </div>
          <button type="button" class="btn btn-xs btn-primary" id="btnOverviewConnectCloudHost">一键接入固定云出口</button>
        </div>
        <div class="zero-lines-cloud-desc">路由器当前暂无可用固定云出口，点击即可一键接入或锁定专属云主机出口。</div>
      </section>

      <!-- 0.01 WorkBuddy 副驾实时操作提醒条（由 onboard_notify_user 推送，默认 hidden 零占位） -->
      <div class="onboard-copilot-banner hidden" id="onboardCopilotNoticeBanner" role="status" aria-live="polite">
        <div class="onboard-copilot-banner-head">
          <div class="onboard-copilot-head-left">
            <span class="pill primary" id="onboardCopilotStagePill">装机提醒</span>
            <span class="onboard-copilot-title" id="onboardCopilotTitle">请完成当前操作</span>
          </div>
          <button type="button" class="btn btn-xs" id="btnDismissOnboardNotice">知道了</button>
        </div>
        <div class="onboard-copilot-msg" id="onboardCopilotMsg"></div>
      </div>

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

      <!-- 1.0 未配对首屏单英雄：一键全自动装机（原生 6 步向导置顶，已配对自动 hidden 零占位） -->
      <section class="section-card onboard-quickstart-card hidden" id="onboardQuickStartCard" data-wizard-view="idle" role="region" aria-label="一键全自动装机">
        <div class="section-head">
          <div class="section-head-title">
            <span class="section-title">一键全自动装机</span>
            <span class="pill primary" id="onboardWizardPill">待开始</span>
          </div>
          <div class="section-head-actions">
            <button type="button" class="btn btn-xs hidden" id="btnOnboardReturnBeginnerWizard" title="返回新手 3 步引导">← 返回引导</button>
            <button type="button" class="btn btn-xs wizard-rescue-toggle-btn" id="btnWizardRescueTools" aria-expanded="false" aria-controls="wizardRescueToolsDrawer" title="展开离线急救与刷回原厂工具">救砖工具 ▾</button>
            <button type="button" class="btn btn-xs hidden" id="btnWizardCancel" title="取消当前自动装机任务">取消</button>
            <button type="button" class="btn btn-xs hidden" id="btnOnboardQuickStartCollapse" title="收起装机与救砖面板，返回已连接视图">收起</button>
          </div>
        </div>
        <div class="wizard-subtitle" id="wizardSubtitle">免装外部 AI 工具 · 约 3 分钟完成原厂刷机与初始化</div>

        <!-- 6 步精简进度条与实时状态（空闲/完成态自动收敛隐藏，运行/配合/异常态聚焦呈现） -->
        <div class="wizard-progress-box hidden" id="wizardProgressBox" aria-label="6 步自动装机进度">
          <div class="wizard-progress-head">
            <span class="wizard-step-title" id="wizardStepTitle">准备就绪 · 连接路由器 LAN 口后点击开始</span>
            <span class="wizard-progress-pct" id="wizardProgressPct">0%</span>
          </div>
          <div class="wizard-bar-track" role="progressbar" aria-valuemin="0" aria-valuemax="100" aria-valuenow="0" id="wizardProgressTrack">
            <div class="wizard-bar-fill" id="wizardProgressFill" style="width:0%"></div>
          </div>
          <div class="onboard-step-dots" id="wizardStepDots">
            <span class="onboard-step-chip" data-wstep="1">1.探测</span>
            <span class="onboard-step-chip" data-wstep="2">2.下载</span>
            <span class="onboard-step-chip" data-wstep="3">3.过渡</span>
            <span class="onboard-step-chip" data-wstep="4">4.等待</span>
            <span class="onboard-step-chip" data-wstep="5">5.系统</span>
            <span class="onboard-step-chip" data-wstep="6">6.配对</span>
          </div>
          <div class="wizard-status-msg" id="wizardStatusMsg" role="status" aria-live="polite">用网线直连电脑网口与路由器 LAN 口，点击下方按钮即可全自动完成刷机与配对。</div>
          <div class="wizard-error-detail hidden" id="wizardErrorDetail"></div>
          <div class="wizard-risk-note hidden" id="wizardRiskNote">提示：当前为单有线联网，刷机重启期间会有约 1~2 分钟短暂断网，属正常现象。</div>
        </div>

        <!-- 原位交互引导区（需要人工介入时直接在主卡片高亮展开，不藏进折叠栏） -->
        <div class="wizard-action-box hidden" id="wizardFirstBootPanel" role="alert">
          <div class="wizard-action-title">检测到原厂新机尚未创建密码</div>
          <div class="wizard-action-desc">请先点击打开 <code id="wizardFirstBootURL">http://192.168.10.1</code> 创建原厂管理员密码（建议填 <code>12345678</code>），完成后点右侧按钮继续自动刷机。</div>
          <div class="wizard-action-btns">
            <a class="btn btn-xs" id="btnWizardOpenFirstBoot" href="http://192.168.10.1/" target="_blank" rel="noopener noreferrer">打开原厂页</a>
            <button type="button" class="btn btn-xs btn-primary" id="btnWizardResumeFirstBoot">我已创建，继续刷机</button>
          </div>
        </div>

        <div class="wizard-action-box hidden" id="wizardManualFallbackPanel" role="alert">
          <div class="wizard-action-title">手动上传过渡固件兜底引导</div>
          <div class="wizard-action-desc">如原厂页自动上传被拦截，可点击下方按钮打开原厂管理页并定位已下载好的 <code>.bin</code> 过渡固件手动上传，刷完后点击「一键开始自动装机」即可续跑。</div>
          <div class="wizard-action-btns">
            <a class="btn btn-xs" id="btnWizardOpenFallbackAdmin" href="http://192.168.10.1/" target="_blank" rel="noopener noreferrer">打开原厂页</a>
            <button type="button" class="btn btn-xs btn-primary" id="btnWizardRevealFirmware">定位过渡固件</button>
          </div>
          <div class="msg-hint" id="wizardFallbackHint"></div>
        </div>

        <div class="wizard-action-box is-success hidden" id="wizardWiFiInfoPanel" role="status" aria-live="polite">
          <div class="wizard-action-title">已成功刷入成蹊 CairnOS · 默认无线网络</div>
          <div class="wizard-action-desc" id="wizardWiFiInfoText">已成功刷入成蹊 CairnOS，默认 Wi-Fi：OpenWrt / OpenWrt-5G（12345678）</div>
          <div class="passcode-saved-box hidden" id="wizardPasscodeSavedBox">
            <div class="passcode-saved-head">
              <span class="passcode-saved-title">已自动保存路由器管理密码</span>
              <div class="passcode-saved-btns">
                <button type="button" class="btn btn-xs" id="btnWizardTogglePasscode">查看</button>
                <button type="button" class="btn btn-xs" id="btnWizardCopyPasscode">一键复制</button>
              </div>
            </div>
            <div class="passcode-saved-val hidden" id="wizardPasscodeSavedVal">•••••••••••••••</div>
            <div class="passcode-saved-path" id="wizardPasscodeSavedPath"></div>
          </div>
          <div class="wizard-action-btns" id="wizardDoneNextActions">
            <button type="button" class="btn btn-sm btn-primary wizard-done-cta" id="btnWizardDoneConnectVPS">去接入云主机</button>
            <button type="button" class="btn btn-xs" id="btnWizardDoneEnterMain">进入主面板</button>
          </div>
        </div>

        <div class="wizard-action-box hidden" id="wizardCudyPwPanel" role="alert">
          <div class="wizard-action-title">请输入 Cudy 原厂管理密码</div>
          <div class="wizard-action-desc">默认密码不匹配（已严格单次即停防锁定）。密码仅内存暂存、零落盘、不打日志：</div>
          <div class="wizard-pw-row">
            <input type="password" id="wizardCudyPwInput" placeholder="输入原厂管理密码（8~64 位）" autocomplete="off" spellcheck="false" aria-label="Cudy 原厂管理密码">
            <button type="button" class="btn btn-xs btn-primary" id="btnWizardSubmitCudyPw">提交并继续刷机</button>
          </div>
          <div class="msg-hint" id="wizardCudyPwHint"></div>
        </div>

        <div class="wizard-action-box hidden" id="wizardRouterSetupPanel" role="status" aria-live="polite">
          <div class="wizard-action-title" id="wizardRouterSetupTitle">路由器已上线，设置管理员密码即可完成配对</div>
          <div class="wizard-action-desc" id="wizardRouterSetupDesc">直接在下方设置成蹊 CairnOS 管理员密码（仅局域网直连提交，零落盘、不打日志），设置后自动完成配对，无需跳转浏览器。</div>
          <div class="wizard-inline-setup-form" id="wizardInlineSetupForm">
            <input type="password" id="wizardRouterPwInput" placeholder="设置路由器管理密码（8~64 位可见字符）" autocomplete="new-password" spellcheck="false" aria-label="设置路由器管理密码">
            <input type="password" id="wizardRouterPwConfirmInput" placeholder="再次输入确认密码" autocomplete="new-password" spellcheck="false" aria-label="确认路由器管理密码">
            <label class="wizard-eula-label">
              <input type="checkbox" id="chkWizardRouterEula" checked>
              <span>我已阅读并同意<button type="button" class="wizard-eula-link" id="btnOpenComplianceNoticeSetup">《成蹊 CairnOS 使用须知与合规协议》</button></span>
            </label>
            <button type="button" class="btn btn-primary wizard-setup-submit-btn" id="btnWizardSetupRouterPw">设置密码并完成配对</button>
          </div>
          <div class="wizard-action-btns">
            <a class="btn btn-xs" id="btnWizardOpenRouterSetup" href="http://192.168.123.1/" target="_blank" rel="noopener noreferrer">打开路由器设密页</a>
            <button type="button" class="btn btn-xs" id="btnWizardResumeRouterSetup">我已设密，继续配对</button>
          </div>
          <div class="wizard-pw-row hidden" id="wizardPairCodeRow">
            <input type="text" id="wizardPairCodeInput" placeholder="输入 8 位配对码（如 ABCD-EFGH）" autocomplete="off" spellcheck="false" aria-label="8 位配对码">
            <button type="button" class="btn btn-xs btn-primary" id="btnWizardSubmitPairCode">提交配对码</button>
          </div>
          <div class="msg-hint" id="wizardRouterSetupHint"></div>
        </div>

        <!-- 协议前移 + 自动强密码说明 + 核心主按钮 -->
        <div class="wizard-pre-eula-box" id="wizardPreEulaBox">
          <label class="wizard-eula-label">
            <input type="checkbox" id="chkWizardPreEula">
            <span>我已阅读并同意<button type="button" class="wizard-eula-link" id="btnOpenComplianceNotice">《成蹊 CairnOS 使用须知与合规协议》</button></span>
          </label>
          <div class="wizard-pre-eula-desc">装机完成后将自动为路由器生成专属强密码并安全保存在电脑本地，日常由助手免密托管。</div>
        </div>
        <div class="wizard-main-actions">
          <button type="button" class="btn btn-primary wizard-primary-btn" id="btnWizardPrimary">一键开始自动装机</button>
        </div>
        <div class="firewall-gentle-tip" id="wizardFirewallTip">提示：如系统弹出 Windows 防火墙提示，请同时勾选「专用网络」和「公用网络」并点击「允许访问」，以确保局域网正常通信。</div>

        <!-- 可折叠实时日志（默认收起 1 行当前动作，不撑爆 436x640 窗口） -->
        <details class="wizard-log-fold hidden" id="wizardLogDetails">
          <summary class="wizard-log-summary">
            <span class="wizard-log-line" id="wizardLogSummaryLine">查看实时装机日志</span>
            <span class="wizard-log-count" id="wizardLogCount">0 条</span>
          </summary>
          <pre class="wizard-log-pre" id="wizardLogPre"></pre>
        </details>

        <!-- 救砖与急救工具收纳区（默认折叠不占首屏，顶部「救砖工具 ▾」及全部快捷入口/L0 直达可一键展开） -->
        <div class="wizard-rescue-drawer hidden" id="wizardRescueToolsDrawer">
        <!-- 断网期离线一键急救 & 原厂 Cudy 密码安全输入（默认折叠，零噪音；全本地离线可用） -->
        <details class="onboard-fold" id="onboardOfflineRescueDetails">
          <summary class="onboard-fold-summary">
            <span>离线急救 / 原厂 Cudy 密码安全输入</span>
            <span class="pill" id="offlineRescueBadge">离线可用</span>
          </summary>
          <div class="onboard-fold-body">
            <div class="onboard-cudy-pw-box" id="offlineCudyPwBox">
              <div class="onboard-cudy-pw-label">已有密码的原厂 Cudy（仅暂存内存零落盘）：</div>
              <div class="onboard-cudy-pw-row">
                <input type="password" id="offlineCudyPwInput" placeholder="输入 Cudy 原厂管理密码（8~64 位）" autocomplete="off" spellcheck="false" aria-label="Cudy 原厂管理密码">
                <button type="button" class="btn btn-xs btn-primary" id="btnOfflineCudyCachePw" title="仅暂存本机内存（15 分钟自动失效）">暂存内存</button>
                <button type="button" class="btn btn-xs" id="btnOfflineCudyFlashNow" title="直接用此密码向路由器刷入 TR3600 过渡包（192.168.10.1）">直接刷机</button>
              </div>
              <div class="msg-hint" id="offlineCudyPwHint"></div>
            </div>
            <div class="onboard-rescue-row">
              <button type="button" class="btn btn-xs btn-primary" id="btnOfflineProbe">一键探测网线与路由器</button>
              <span class="onboard-backup-chip hidden" id="offlineBackupChip"></span>
            </div>
            <div class="onboard-probe-box hidden" id="offlineProbeBox" role="status" aria-live="polite">
              <div class="onboard-probe-headline" id="offlineProbeHeadline"></div>
              <div class="onboard-probe-detail" id="offlineProbeDetail"></div>
              <div class="onboard-probe-routers hidden" id="offlineProbeRouters"></div>
            </div>
            <div class="onboard-static-box" id="offlineStaticBox">
              <div class="onboard-static-grid">
                <select id="offlineEthSelect" aria-label="选择物理有线以太网网卡">
                  <option value="">请先点击「一键探测」识别有线网卡</option>
                </select>
                <select id="offlineStaticPreset" aria-label="选择静态 IP 档位">
                  <option value="uboot_1_2">192.168.1.2/24（刷机/OpenWrt）</option>
                  <option value="cudy_10_2">192.168.10.2/24（Cudy 原厂）</option>
                  <option value="custom">自定义私网 IPv4</option>
                </select>
              </div>
              <div class="onboard-static-custom hidden" id="offlineCustomRow">
                <input type="text" id="offlineCustomIP" placeholder="静态 IP（如 192.168.0.2）" autocomplete="off" spellcheck="false" aria-label="自定义静态 IP">
                <input type="text" id="offlineCustomMask" value="255.255.255.0" placeholder="掩码" autocomplete="off" spellcheck="false" aria-label="子网掩码">
                <input type="text" id="offlineCustomGW" placeholder="网关（可选）" autocomplete="off" spellcheck="false" aria-label="默认网关">
              </div>
              <div class="onboard-rescue-actions">
                <button type="button" class="btn btn-xs" id="btnOfflineSetStatic">备份并设静态 IP</button>
                <button type="button" class="btn btn-xs btn-primary" id="btnOfflineRestoreDHCP">一键恢复自动获取（DHCP）</button>
              </div>
            </div>
            <div class="msg-hint" id="offlineRescueHint"></div>
          </div>
        </details>

        <!-- 内置纯 Go 一键刷回原厂 / 救砖恢复向导（免装额外工具，默认折叠零噪音） -->
        <details class="onboard-fold" id="onboardTFTPRecoveryDetails">
          <summary class="onboard-fold-summary">
            <span>一键刷回原厂 / 救砖恢复</span>
            <span class="pill" id="tftpRecoveryPill">免装额外工具</span>
          </summary>
          <div class="onboard-fold-body">
            <div class="tftp-oneclick-bar">
              <select id="tftpEthSelect" aria-label="选择有线以太网网卡">
                <option value="">自动检测有线网卡...</option>
              </select>
              <button type="button" class="btn btn-primary tftp-oneclick-btn" id="btnTFTPOneClick">一键启动刷回原厂</button>
            </div>
            <div class="tftp-tips-box" id="tftpTipsBox">
              <div class="tftp-tips-step"><span class="tftp-tips-num">1</span><div class="tftp-tips-text"><strong>点击「一键启动刷回原厂」</strong>，自动完成固件校验、配置网卡 <code>192.168.1.88</code> 与启动本地刷机服务。</div></div>
              <div class="tftp-tips-step"><span class="tftp-tips-num">2</span><div class="tftp-tips-text">就绪后，<strong>路由器断电 → 按住 Reset 键插电 5~8 秒待指示灯快闪后松手</strong>；传满 100% 后助手将自动停止本地刷机服务、恢复 DHCP 并检测原厂上线（约 45~90 秒）。</div></div>
              <div class="tftp-tips-step"><span class="tftp-tips-num">3</span><div class="tftp-tips-text">若刚才借用主路由/交换机 LAN 口保链，<strong>红灯常亮后立即拔下连接主路由的网线，改用电脑直连路由器 LAN 口</strong>（防 DHCP 冲突，WAN 口接宽带）。</div></div>
            </div>
            <div class="tftp-progress-box hidden" id="tftpProgressBox" role="status" aria-live="polite">
              <div class="tftp-action-hero hidden" id="tftpActionHero" role="status" aria-live="polite"></div>
              <div class="wizard-progress-head">
                <span class="wizard-step-title" id="tftpProgressLabel">等待路由器 192.168.1.112 拉取 recovery.bin...</span>
                <span class="wizard-progress-pct" id="tftpProgressPct">0%</span>
              </div>
              <div class="wizard-bar-track" role="progressbar" aria-valuemin="0" aria-valuemax="100" aria-valuenow="0" id="tftpProgressTrack">
                <div class="wizard-bar-fill" id="tftpProgressFill" style="width:0%"></div>
              </div>
              <div class="tftp-countdown-banner hidden" id="tftpCountdownBanner"></div>
            </div>
            <div class="tftp-manual-box hidden" id="tftpManualFallbackBox"></div>
            <div class="msg-hint" id="tftpRecoveryHint"></div>
            <details class="tftp-manual-fold" id="tftpManualStepsDetails">
              <summary class="tftp-manual-fold-summary">手动单步（排障兜底）▾</summary>
              <div class="tftp-manual-fold-body">
                <div class="tftp-step-row">
                  <button type="button" class="btn btn-xs btn-primary" id="btnTFTPPrepare">1. 准备原厂固件</button>
                  <button type="button" class="btn btn-xs" id="btnTFTPNetPrep" title="备份原配置，设为 192.168.1.88/24（网关留空不伤 Wi-Fi）并放行 UDP 69">2. 配网卡 (192.168.1.88)</button>
                </div>
                <div class="tftp-step-row">
                  <button type="button" class="btn btn-xs" id="btnTFTPStart">3. 启动本地刷机服务</button>
                  <button type="button" class="btn btn-xs hidden" id="btnTFTPStop">停止刷机服务</button>
                  <button type="button" class="btn btn-xs" id="btnTFTPNetRestore" title="恢复有线网卡 DHCP、清理防火墙规则并探测 192.168.10.1">4. 恢复网络并验证原厂</button>
                </div>
              </div>
            </details>
          </div>
        </details>
        </div>
      </section>

      <!-- 1. 当前连接（已连接安稳态 & 未配对单英雄态均默认单行紧凑折叠，主动展开或异常时呈现完整引导） -->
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
          <div class="firewall-gentle-tip" id="pairFirewallTip">提示：如系统弹出 Windows 防火墙提示，请同时勾选「专用网络」和「公用网络」并点击「允许访问」，以确保局域网正常通信。</div>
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
            <span class="pair-qr-tip">支持 Ctrl+V 粘贴</span>
          </div>
          <div class="input-row">
            <input type="text" id="pairRouterIpInput" placeholder="路由器地址（如 192.168.123.1，跨城漫游留空即可）">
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
        <div class="local-guide-tip hidden" id="localStatusGuide">正在检测本机网络环境...</div>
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
        <div class="repair-bar hidden" id="dualNicDnsBanner" role="status" aria-live="polite">
          <span class="repair-bar-text" id="dualNicDnsBannerText"></span>
          <div class="pill-action-btns" id="dualNicDnsBannerBtns"></div>
        </div>
        <div class="overview-exit-cta hidden" id="overviewExitCtaBar" role="status" aria-live="polite">
          <span class="overview-exit-cta-text" id="overviewExitCtaText">尚未接入专属云服务器，接入后即可点亮稳定出口</span>
          <button type="button" class="btn btn-xs btn-primary" id="btnOverviewJumpVPS">去一键接入云服务器 →</button>
        </div>
        <details class="onboard-fold overview-ops-fold" id="overviewOpsToolbox">
          <summary class="onboard-fold-summary">
            <span>排障工具箱</span>
            <span class="pill">按需展开</span>
          </summary>
          <div class="onboard-fold-body">
            <div class="quick-actions-row">
              <button type="button" class="btn" id="btnRunDoctor">一键本机体检</button>
              <button type="button" class="btn" id="btnQuickFlushDns">刷新 DNS</button>
              <button type="button" class="btn btn-primary" id="btnOpenAIDrawer">AI 诊断</button>
            </div>
            <div class="joint-diag-export-row">
              <button type="button" class="btn btn-xs btn-joint-export" id="btnCopyDiagSummary" title="复制 ≤12 行脱敏诊断摘要（不含公网 IP 与凭据），可直接发给客服排查">复制脱敏诊断摘要</button>
              <button type="button" class="btn btn-xs btn-joint-export" id="btnExportJointDiag" title="导出已脱敏的电脑+路由器联合排障包，可直接发给客服排查">导出联合排障包</button>
            </div>
            <div class="joint-diag-export-row">
              <button type="button" class="btn btn-xs btn-joint-export" id="btnOpenBeginnerWizardOverview" title="随时重新打开新手 3 步极简向导">重新打开新手 3 步向导</button>
            </div>
          </div>
        </details>
        <!-- 阶段 6：本机 AI 客户端环境一键体检与清理（默认折叠，零噪音） -->
        <details class="onboard-fold ai-env-audit-fold" id="aiEnvAuditDetails">
          <summary class="onboard-fold-summary">
            <span>本机 AI 环境一键体检与清理</span>
            <span class="pill" id="aiEnvAuditPill">点击扫描</span>
          </summary>
          <div class="onboard-fold-body">
            <div class="onboard-rescue-row">
              <button type="button" class="btn btn-xs btn-primary" id="btnRunAIEnvAudit">扫描本机 AI 环境</button>
              <span class="onboard-progress-mini hidden" id="aiEnvProgressMini"></span>
            </div>
            <div class="ai-env-audit-summary hidden" id="aiEnvAuditSummary"></div>
            <div class="ai-env-audit-list" id="aiEnvAuditList"></div>
            <div class="ai-env-clean-box hidden" id="aiEnvAuditCleanBox">
              <div class="ai-env-clean-note">仅清理用户级代理环境变量与冲突系统代理（自动备份可还原），绝不删系统关键变量，绝不强杀第三方进程。</div>
              <label class="ai-env-confirm-label">
                <input type="checkbox" id="chkAIEnvCleanConfirm">
                <span>我已核对以上发现项，确认执行安全清理</span>
              </label>
              <div class="onboard-rescue-actions">
                <button type="button" class="btn btn-xs btn-primary" id="btnConfirmAIEnvClean" disabled>确认清理残留代理</button>
                <button type="button" class="btn btn-xs hidden" id="btnRestoreAIEnvBackup">恢复上次备份</button>
              </div>
            </div>
            <div class="msg-hint" id="aiEnvAuditHint"></div>
          </div>
        </details>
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

      <!-- 2.15 AI 安全舱（独立原版 Chrome Profile + Fail-Closed 强体检 + 原生时区联动，ADR-061） -->
      <section class="section-card" id="popoverAIVaultCard">
        <div class="section-head">
          <div class="section-head-title">
            <span class="section-title">AI 安全舱</span>
            <span class="pill" id="aiVaultStatePill">待检测</span>
          </div>
          <div class="section-head-actions">
            <button type="button" class="btn btn-xs btn-primary" id="btnCreateAIVault" title="创建独立隔离的原版 Chrome 安全舱并生成桌面快捷方式">一键创建</button>
            <button type="button" class="btn btn-xs" id="btnRefreshAIVault" title="刷新出口画像与安全舱状态">刷新</button>
          </div>
        </div>
        <div class="vault-profile-line" id="aiVaultExitProfileLine" title="由路由器动态下发的固定出口画像与原生 IANA 时区">正在读取路由器出口画像...</div>
        <div class="vault-tz-line" id="aiVaultTZStateLine">时区状态：常规模式 · 检测中...</div>
        <div class="vault-radar-bar hidden" id="aiVaultRadarAlertBar" role="status" aria-live="polite"></div>
        <div class="vault-dualnic-bar hidden" id="aiVaultDualNicWarn" role="status" aria-live="polite"></div>

        <div class="vault-svc-bar hidden" id="aiVaultExtBar">
          <span class="vault-svc-tip" id="aiVaultExtTip">安全舱未检测到 AI 浏览器插件，一键备好后 10 秒加载</span>
          <button type="button" class="btn btn-xs btn-primary" id="btnVaultPrepareExt" title="从官方纯白源下载并校验 SHA-256 解压到本地目录，自动高亮目录并复制 chrome://extensions">一键准备浏览器插件</button>
        </div>

        <div class="vault-svc-bar hidden" id="aiVaultSvcBar">
          <span class="vault-svc-tip" id="aiVaultSvcTip">需注册轻量后台服务，实现 0 弹窗原生时区联动</span>
          <button type="button" class="btn btn-xs btn-primary" id="btnVaultInstallSvc" title="仅首次弹 1 次管理员授权，以后启停安全舱永久 0 弹窗">一键注册服务</button>
        </div>

        <div class="compact-list" id="aiVaultList">
          <div class="router-sub">尚未创建安全舱，点击右上角「一键创建」生成桌面专属图标</div>
        </div>

        <div class="vault-preflight-box hidden" id="aiVaultPreflightBox" role="alert" aria-live="polite">
          <div class="vault-preflight-head">
            <span class="vault-preflight-title" id="aiVaultPreflightTitle">启动前强体检未通过</span>
            <button type="button" class="icon-btn intent-close-btn" id="btnVaultPreflightClose" title="关闭提示" aria-label="关闭提示">×</button>
          </div>
          <div class="vault-preflight-list" id="aiVaultPreflightList"></div>
        </div>

        <details class="vps-onboard-details" id="vpsOnboardDetails">
          <summary class="vps-onboard-summary" id="vpsOnboardSummary">
            <span class="vps-onboard-summary-title">一键接入云服务器（VPS）</span>
            <span class="pill" id="vpsOnboardPill">待开始</span>
          </summary>
          <div class="vps-onboard-body">
            <div class="vps-mode-tabs" role="tablist" aria-label="云服务器向导模式">
              <button type="button" class="vps-mode-tab" id="btnVPSModeRecommend" role="tab" aria-selected="false">云主机适配（输入服务商）</button>
              <button type="button" class="vps-mode-tab active" id="btnVPSModeConnect" role="tab" aria-selected="true">一键接入（已有主机）</button>
            </div>

            <div class="vps-recommend-pane hidden" id="vpsRecommendPane">
              <div class="vps-rec-toolbar">
                <button type="button" class="btn btn-xs vps-detect-isp-btn" id="btnVPSDetectISP">3 秒测我家宽带</button>
                <select class="vps-select" id="vpsISPSelect" aria-label="选择宽带运营商">
                  <option value="auto">自动识别宽带</option>
                  <option value="china_telecom">中国电信</option>
                  <option value="china_unicom">中国联通</option>
                  <option value="china_mobile">中国移动</option>
                  <option value="overseas">海外 / 企业专线</option>
                </select>
              </div>
              <div class="vps-rec-scene-row">
                <span class="vps-label">使用场景</span>
                <div class="vps-auth-seg vps-scene-seg" role="group" aria-label="线路场景切换">
                  <button type="button" class="vps-auth-btn active" id="btnVPSLineDirect" data-vps-line="direct">单人直连</button>
                  <button type="button" class="vps-auth-btn" id="btnVPSLineTransit" data-vps-line="hk_transit">配香港中转</button>
                </div>
              </div>
              <div class="vps-isp-summary" id="vpsISPSummaryBox">
                <div class="vps-isp-summary-head">
                  <span class="vps-isp-summary-title" id="vpsISPSummaryTitle">点击上方按钮自动识别宽带运营商</span>
                  <span class="pill" id="vpsISPSourcePill">云端适配库</span>
                </div>
                <div class="vps-isp-advice" id="vpsISPLineAdvice">识别后将按电信 CN2 GIA / 联通 AS9929 / 移动 CMIN2 或香港中转给出客观线路参考。</div>
              </div>
              <div class="vps-query-row">
                <input type="text" class="vps-input vps-query-input" id="vpsProviderQueryInput" placeholder="输入云服务商网址或名称，如 aliyun.com / cloud.tencent.com" autocomplete="off" spellcheck="false">
                <button type="button" class="btn btn-xs btn-primary vps-query-btn" id="btnVPSMatchProvider">识别适配方案</button>
              </div>
              <div class="vps-quick-nav hidden" id="vpsQuickNavBox"></div>
              <div class="vps-rec-list" id="vpsRecommendList"></div>
              <div class="vps-rec-footer">
                <button type="button" class="vps-link-btn" id="btnVPSJumpToConnect">已有主机？切到 60 秒一键接入 →</button>
              </div>
            </div>

            <div class="vps-connect-pane" id="vpsConnectPane">
              <div class="vps-collapse-bar hidden" id="vpsCollapseBar">
                <button type="button" class="footer-link vps-reopen-link" id="btnVPSExpandForm">接入另一台云服务器 ▾</button>
              </div>
              <div id="vpsFormCollapsible">
              <div class="vps-host-port-row">
                <div class="vps-field">
                  <div class="vps-label-row">
                    <label class="vps-label" for="vpsHostInput">服务器公网 IP</label>
                    <button type="button" class="vps-mini-action" id="btnVPSPasteParse" title="读取剪贴板中的云主机开通信息，纯本地正则自动提取 IP / 端口 / 用户名 / 密码（零上传）">整段粘贴识别</button>
                  </div>
                  <input type="text" class="vps-input" id="vpsHostInput" placeholder="如 198.51.100.10（可直接粘贴整段开通信息）" autocomplete="off" spellcheck="false">
                </div>
                <div class="vps-field">
                  <div class="vps-label-row">
                    <label class="vps-label" for="vpsPortInput">SSH 端口</label>
                  </div>
                  <input type="text" class="vps-input" id="vpsPortInput" value="22" placeholder="22" inputmode="numeric" autocomplete="off" spellcheck="false">
                </div>
              </div>
              <div class="vps-field" id="vpsPasswordWrap">
                <label class="vps-label" for="vpsPasswordInput">服务器登录密码（root 密码）</label>
                <div class="pw-input-wrap">
                  <input type="password" class="vps-input" id="vpsPasswordInput" placeholder="输入服务器 root 登录密码" autocomplete="new-password">
                  <button type="button" class="pw-eye-btn" id="btnToggleVpsPassword" aria-label="显示或隐藏密码" aria-pressed="false" title="显示/隐藏密码">👁</button>
                </div>
                <div class="vps-field-help">购买时设置的登录密码；忘了可在云控制台点「重置密码」</div>
              </div>
              <div class="vps-field hidden" id="vpsPrivateKeyWrap">
                <label class="vps-label" for="vpsPrivateKeyInput">SSH 私钥（PEM）</label>
                <textarea class="vps-textarea" id="vpsPrivateKeyInput" rows="3" placeholder="-----BEGIN OPENSSH PRIVATE KEY-----" autocomplete="off" spellcheck="false"></textarea>
              </div>
              <details class="vps-adv-details" id="vpsAdvancedDetails">
                <summary class="vps-adv-summary">高级选项（传输模式 / 用户名 / 私钥 / 备注）</summary>
                <div class="vps-adv-body">
                  <div class="vps-field">
                    <span class="vps-label">传输模式</span>
                    <div class="vps-auth-seg vps-deploy-mode-seg" role="group" aria-label="云服务器传输模式">
                      <button type="button" class="vps-auth-btn active" id="btnVPSDeployModeTunnel" data-vps-deploy-mode="tunnel" aria-pressed="true">加密直连隧道（推荐）</button>
                      <button type="button" class="vps-auth-btn" id="btnVPSDeployModeEgress" data-vps-deploy-mode="egress" aria-pressed="false">HTTPS 固定出口</button>
                    </div>
                  </div>
                  <div class="vps-form-grid">
                    <div class="vps-field vps-field-user">
                      <label class="vps-label" for="vpsUserInput">用户名</label>
                      <input type="text" class="vps-input" id="vpsUserInput" value="root" placeholder="root" autocomplete="off" spellcheck="false">
                    </div>
                    <div class="vps-field vps-field-auth">
                      <span class="vps-label">认证方式</span>
                      <div class="vps-auth-seg" role="group" aria-label="SSH 认证方式">
                        <button type="button" class="vps-auth-btn active" id="btnVPSAuthPassword" data-vps-auth="password">密码</button>
                        <button type="button" class="vps-auth-btn" id="btnVPSAuthKey" data-vps-auth="key">私钥</button>
                      </div>
                    </div>
                  </div>
                  <div class="vps-field vps-field-host">
                    <label class="vps-label" for="vpsSlotLabelInput">备注名（选填）</label>
                    <input type="text" class="vps-input" id="vpsSlotLabelInput" placeholder="如 云主机-01" maxlength="40" autocomplete="off">
                  </div>
                  <label class="vps-check-wrap" title="接入完成后自动将本机独占绑定到该专属云服务器出口">
                    <input type="checkbox" id="vpsBindDeviceCheck" checked>
                    <span>接入后自动绑定本机</span>
                  </label>
                </div>
              </details>
              <div class="vps-privacy-note">凭据仅内存使用，不落盘、不上传大模型</div>
              <div class="vps-action-row vps-action-stack">
                <button type="button" class="btn btn-sm btn-primary vps-start-btn" id="btnVPSOnboardStart">一键接入云服务器</button>
              </div>
              </div>

              <div class="vps-progress-box hidden" id="vpsProgressBox">
                <div class="vps-progress-head">
                  <span class="vps-progress-step" id="vpsProgressStep">步骤 1/4 · 只读验货</span>
                  <span class="vps-progress-pct" id="vpsProgressPct">0%</span>
                </div>
                <div class="vps-progress-track">
                  <div class="vps-progress-fill" id="vpsProgressFill" style="width:0%"></div>
                </div>
                <div class="vps-progress-msg" id="vpsProgressMsg"></div>
              </div>

              <div class="vps-error-box hidden" id="vpsErrorBox" role="alert">
                <div class="vps-error-msg" id="vpsErrorMsg"></div>
                <div class="vps-error-actions hidden" id="vpsErrorActionRow">
                  <button type="button" class="btn btn-xs btn-primary hidden" id="btnVPSForceReinstall">检测到该服务器已部署过出口服务，覆盖重接</button>
                </div>
                <div class="vps-diag-row hidden" id="vpsDiagRow">
                  <span class="vps-diag-badge" id="vpsDiagCode"></span>
                  <button type="button" class="btn btn-xs" id="btnCopyVPSDiag">复制诊断码</button>
                </div>
              </div>

              <div class="vps-success-box hidden" id="vpsSuccessBox" role="status">
                <div class="vps-success-msg" id="vpsSuccessMsg"></div>
                <div class="vps-cli-tip" id="vpsSuccessCliTip">
                  <div class="vps-cli-tip-main">现在打开电脑上的 Claude Code / Codex / Gemini CLI / 安全舱，已自动走这台云主机的固定出口。</div>
                  <details class="vps-cli-tip-more">
                    <summary class="vps-cli-tip-summary">
                      <span class="vps-cli-tip-badge">进阶推荐</span>
                      <span class="vps-cli-tip-summary-text">在云主机安装 AI CLI（Claude Code / Codex / Gemini CLI）</span>
                      <span class="vps-cli-tip-chevron" aria-hidden="true">▾</span>
                    </summary>
                    <div class="vps-cli-tip-sub">1G 内存即可稳跑（脚本自动开启 2G Swap 保护）；3 人以上多并发建议 2G+。无需手动折腾环境，点击下方即可一键升级为自带防封护栏的 24h 远程算力节点。</div>
                    <div class="vps-cli-tip-actions">
                      <button type="button" class="btn btn-xs btn-primary vps-cli-tip-upgrade-btn" id="btnVpsSuccessUpgradeComputeNode" data-upgrade-compute-source="vps">一键把这台云主机升级为 24h 算力节点 →</button>
                      <button type="button" class="btn btn-xs vps-cli-tip-jump-btn" id="btnVpsSuccessOpenComputeNode" data-open-router-hash="#aiservice/models">前往路由器后台「远程算力节点」↗</button>
                    </div>
                  </details>
                </div>
                <button type="button" class="btn btn-sm btn-primary vps-success-cta" id="btnCreateAndOpenVaultAfterVPS">立即创建并打开 AI 安全舱 →</button>
              </div>

              <details class="vps-logs-details hidden" id="vpsLogsDetails">
                <summary class="vps-logs-summary">查看进度日志（已脱敏）</summary>
                <pre class="vps-logs-pre" id="vpsLogsPre"></pre>
              </details>

              <div class="msg-hint" id="vpsOnboardHint"></div>
            </div>
          </div>
        </details>

        <div class="msg-hint" id="aiVaultHint"></div>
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

      <!-- Tab 3: AI（一键接入本机 AI 工具 + AI 共享中枢 + 本机 AI 引擎 + 共享护栏与端侧脱敏盾唯一真源） -->
      <div class="tab-pane" id="paneAI" data-pane="ai" role="tabpanel" aria-labelledby="btnTabAI">
      <!-- 3.0 一键接入本机 AI 工具（本机固定唯一入口 + Claude Code 双档开关 + WorkBuddy 一键接入与还原） -->
      <section class="section-card" id="aiToolConnectCard">
        <div class="section-head">
          <div class="section-head-title">
            <span class="section-title">一键接入本机 AI 工具</span>
            <span class="pill" id="aiFacadeModePill">检测中</span>
          </div>
          <button type="button" class="btn btn-xs" id="btnProbeAIFacade">探测链路</button>
        </div>

        <div class="ai-facade-bar">
          <div class="ai-facade-url-row">
            <span class="ai-facade-lbl">本机固定入口</span>
            <code class="ai-facade-url" id="aiFacadeBaseURL" title="http://127.0.0.1:18621">http://127.0.0.1:18621</code>
            <button type="button" class="btn btn-xs" id="btnCopyAIFacadeURL">复制</button>
          </div>
          <div class="ai-facade-meta" id="aiFacadeTargetMeta" title="">在家直连与出差加密直连共享同一本机地址</div>
        </div>

        <div class="ai-tool-card" id="claudeSwitchCard">
          <div class="ai-tool-head">
            <div class="ai-tool-title-wrap">
              <span class="ai-tool-name">Claude Code</span>
              <span class="pill" id="claudeModePill">官方原配置</span>
            </div>
            <button type="button" class="btn btn-xs" id="btnClaudeRestore">一键还原</button>
          </div>
          <div class="ai-tool-path" id="claudeConfigPath" title="~/.claude/settings.json">~/.claude/settings.json</div>
          <div class="seg-group ai-tool-seg" role="group" aria-label="Claude Code 接入档位">
            <button type="button" class="seg-btn active" id="btnClaudeModeOfficial" data-claude-mode="official">官方原配置</button>
            <button type="button" class="seg-btn" id="btnClaudeModeBus" data-claude-mode="cairn_bus">路由器总线 / 家里算力</button>
          </div>
          <div class="ai-tool-probe hidden" id="claudeProbeLine"></div>
          <div class="ai-tool-receipt hidden" id="claudeReceiptBox"></div>
        </div>

        <div class="ai-tool-card" id="workbuddySwitchCard">
          <div class="ai-tool-head">
            <div class="ai-tool-title-wrap">
              <span class="ai-tool-name">WorkBuddy</span>
              <span class="pill" id="wbMcpPill">MCP 未接入</span>
              <span class="pill" id="wbModelsPill">模型未接入</span>
            </div>
          </div>
          <div class="ai-tool-path" id="wbConfigPath" title="~/.workbuddy/models.json">~/.workbuddy/mcp.json · models.json</div>
          <div class="ai-tool-actions">
            <button type="button" class="btn btn-xs btn-primary" id="btnWorkBuddyConnect">一键接入</button>
            <button type="button" class="btn btn-xs" id="btnWorkBuddyRestore">一键还原</button>
          </div>
          <div class="ai-tool-probe hidden" id="wbProbeLine"></div>
          <div class="ai-tool-receipt hidden" id="wbReceiptBox"></div>
        </div>

        <div class="msg-hint" id="aiToolConnectHint"></div>
      </section>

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

      <!-- 3.4 按需折叠：把云主机升级为 24h 远程算力节点 -->
      <section class="section-card compute-vps-card" id="aiComputeVPSCard">
        <details class="vps-onboard-details compute-vps-details" id="computeVPSDetails">
          <summary class="vps-onboard-summary" id="computeVPSSummary">
            <span class="vps-onboard-summary-title">把云主机升级为 24h 远程算力节点</span>
            <span class="pill" id="computeVPSPill">按需进阶</span>
          </summary>
          <div class="vps-onboard-body compute-vps-body">
            <div class="compute-vps-desc">无需手敲 SSH 命令，自动将已有云主机接入路由器 AI 共享总线。1G 内存即可稳跑（脚本自动开启 2G Swap 保护）；3 人以上多并发建议 2G+。</div>

            <div class="vps-host-port-row">
              <div class="vps-field">
                <div class="vps-label-row">
                  <label class="vps-label" for="computeVPSHostInput">服务器公网 IP</label>
                </div>
                <input type="text" class="vps-input" id="computeVPSHostInput" placeholder="如 198.51.100.10" autocomplete="off" spellcheck="false">
              </div>
              <div class="vps-field">
                <div class="vps-label-row">
                  <label class="vps-label" for="computeVPSPortInput">SSH 端口</label>
                </div>
                <input type="text" class="vps-input" id="computeVPSPortInput" value="22" placeholder="22" inputmode="numeric" autocomplete="off" spellcheck="false">
              </div>
            </div>

            <div class="vps-field">
              <label class="vps-label" for="computeVPSPasswordInput">服务器登录密码</label>
              <div class="pw-input-wrap">
                <input type="password" class="vps-input" id="computeVPSPasswordInput" placeholder="输入 SSH 登录密码（仅内存建连，零落盘）" autocomplete="new-password">
                <button type="button" class="pw-eye-btn" id="btnToggleComputeVPSPassword" aria-label="显示或隐藏密码" aria-pressed="false" title="显示/隐藏密码">👁</button>
              </div>
              <div class="compute-vps-cached-cred-note hidden" id="computeVPSCachedCredNote">已复用本次会话临时内存凭据（零落盘，留空可直接部署）</div>
            </div>

            <details class="vps-adv-details" id="computeVPSAdvDetails">
              <summary class="vps-adv-summary">高级选项（用户名 / 节点备注名）</summary>
              <div class="vps-adv-body">
                <div class="compute-vps-adv-row">
                  <div class="vps-field">
                    <label class="vps-label" for="computeVPSUserInput">SSH 用户名</label>
                    <input type="text" class="vps-input" id="computeVPSUserInput" value="root" placeholder="root" autocomplete="off" spellcheck="false">
                  </div>
                  <div class="vps-field">
                    <label class="vps-label" for="computeVPSNodeNameInput">节点备注名（可选）</label>
                    <input type="text" class="vps-input" id="computeVPSNodeNameInput" placeholder="如 US-Compute-01" autocomplete="off" spellcheck="false">
                  </div>
                </div>
              </div>
            </details>

            <div class="compute-vps-cli-group" id="computeVPSCLIGroup" role="group" aria-label="可选同时安装 AI CLI 工具">
              <div class="compute-vps-cli-group-title">可选：同时安装 AI CLI 工具（按需勾选，默认不强装）</div>
              <div class="compute-vps-cli-options">
                <label class="compute-vps-cli-opt"><input type="checkbox" id="chkComputeCLIClaude" name="compute_install_cli" value="claude"><span>同时安装 Claude Code CLI</span></label>
                <label class="compute-vps-cli-opt"><input type="checkbox" id="chkComputeCLICodex" name="compute_install_cli" value="codex"><span>同时安装 Codex CLI</span></label>
                <label class="compute-vps-cli-opt"><input type="checkbox" id="chkComputeCLIGemini" name="compute_install_cli" value="gemini"><span>同时安装 Gemini CLI</span></label>
              </div>
            </div>

            <div class="compute-vps-actions">
              <button type="button" class="btn btn-sm btn-primary compute-vps-start-btn" id="btnComputeVPSStart">一键部署远程算力节点</button>
              <button type="button" class="btn btn-sm hidden" id="btnComputeVPSCancel">取消</button>
            </div>

            <div class="vps-progress-box hidden" id="computeVPSProgressBox" role="status" aria-live="polite">
              <div class="vps-progress-head">
                <span class="vps-progress-step" id="computeVPSStepText">步骤 1/4 · 校验路由器与申请接入凭证</span>
                <span class="vps-progress-pct" id="computeVPSPctText">0%</span>
              </div>
              <div class="vps-progress-track">
                <div class="vps-progress-fill" id="computeVPSProgressFill" style="width:0%"></div>
              </div>
              <div class="vps-progress-msg" id="computeVPSProgressMsg"></div>
            </div>

            <div class="vps-error-box hidden" id="computeVPSErrorBox" role="alert">
              <div class="vps-error-msg" id="computeVPSErrorMsg"></div>
            </div>

            <div class="vps-success-box hidden" id="computeVPSSuccessBox" role="status">
              <div class="vps-success-msg" id="computeVPSSuccessMsg"></div>
              <div class="compute-vps-installed-clis hidden" id="computeVPSInstalledCLIsNote"></div>
              <div class="compute-vps-lowmem-note hidden" id="computeVPSLowMemNote"></div>
              <div class="compute-vps-auth-box" id="computeVPSAuthBox">
                <div class="compute-vps-auth-head">
                  <span class="compute-vps-auth-title">第 2 步 · 一键在安全舱授权 AI CLI</span>
                  <span class="compute-vps-auth-sub">授权一次，全端免登复用</span>
                </div>
                <div class="compute-vps-auth-buttons" id="computeVPSAuthButtons"></div>
                <div class="compute-vps-auth-req-note" id="computeVPSAuthReqNote">Claude Code 需 Pro/Max 会员 · Codex 需实体海外手机验证+Plus/Pro · Gemini 需美区等支持地区 Google 账号</div>
                <div class="compute-vps-auth-live hidden" id="computeVPSAuthLiveBox" role="status" aria-live="polite">
                  <div class="compute-vps-auth-status-msg" id="computeVPSAuthStatusMsg"></div>
                  <div class="compute-vps-auth-device-code hidden" id="computeVPSAuthDeviceCode"></div>
                  <div class="compute-vps-auth-code-row hidden" id="computeVPSAuthCodeRow">
                    <input type="text" class="vps-input compute-vps-auth-code-input" id="computeVPSAuthCodeInput" placeholder="粘贴授权码或回调链接" autocomplete="off" spellcheck="false">
                    <button type="button" class="btn btn-xs btn-primary" id="btnComputeVPSAuthSubmitCode">提交</button>
                  </div>
                  <div class="compute-vps-auth-live-actions" id="computeVPSAuthLiveActions">
                    <button type="button" class="btn btn-xs btn-primary hidden" id="btnComputeVPSAuthCopyURL">复制原始授权链接</button>
                    <button type="button" class="btn btn-xs hidden" id="btnComputeVPSAuthReopen">重新在安全舱打开授权页</button>
                    <button type="button" class="btn btn-xs hidden" id="btnComputeVPSAuthCancel">取消</button>
                  </div>
                  <div class="compute-vps-auth-copy-note hidden" id="computeVPSAuthCopyNote">若账号已登录在常用浏览器，可复制链接去常用浏览器完成授权，无需在安全舱重登</div>
                </div>
                <div class="msg-hint" id="computeVPSAuthHint"></div>
                <details class="vps-logs-details hidden" id="computeVPSAuthLogsDetails">
                  <summary class="vps-logs-summary">查看授权日志（已脱敏）</summary>
                  <pre class="vps-logs-pre" id="computeVPSAuthLogsPre"></pre>
                </details>
              </div>
              <div class="compute-vps-success-actions">
                <button type="button" class="btn btn-xs" id="btnComputeVPSOpenRouter" data-open-router-hash="#aiservice/models">前往路由器后台「远程算力节点」↗</button>
              </div>
            </div>

            <details class="vps-logs-details hidden" id="computeVPSLogsDetails">
              <summary class="vps-logs-summary">查看部署日志（已脱敏）</summary>
              <pre class="vps-logs-pre" id="computeVPSLogsPre"></pre>
            </details>

            <div class="msg-hint" id="computeVPSHint"></div>
          </div>
        </details>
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

      <!-- Tab 5: 设置（路由器授权与更新 + 常规设置 + 已信任的虚拟网卡 + 安全工作区 + 智能协同与漫游 + 默认折叠的高级设置与系统服务） -->
      <div class="tab-pane" id="paneSettings" data-pane="settings" role="tabpanel" aria-labelledby="btnTabSettings">
      <section class="section-card hidden" id="routerManageCard" role="region" aria-label="路由器授权与系统更新">
        <div class="section-head">
          <div class="section-head-title">
            <span class="section-title">路由器授权与系统更新</span>
            <span class="pill" id="routerManageModelPill">成蹊 CairnOS</span>
          </div>
          <button type="button" class="btn btn-xs" id="btnRefreshRouterManage" title="实时从路由器拉取最新授权与版本状态">刷新</button>
        </div>

        <div class="router-manage-row">
          <div class="router-manage-info">
            <div class="router-manage-label">
              <span>设备授权</span>
              <span class="pill" id="routerLicStatePill">读取中</span>
            </div>
            <div class="toggle-desc" id="routerLicSummary">状态直接读取自路由器，本机零缓存</div>
          </div>
          <div class="router-manage-actions">
            <button type="button" class="btn btn-xs btn-primary" id="btnRouterClaimTrial">免费领取 7 天体验</button>
            <button type="button" class="btn btn-xs" id="btnToggleRouterLicInput">输入授权码</button>
          </div>
        </div>
        <div class="router-manage-inline-row hidden" id="routerLicActivateRow">
          <input type="text" id="routerLicCodeInput" placeholder="输入正式授权码（如 CRNL-...）" autocomplete="off" spellcheck="false" aria-label="路由器正式授权码">
          <button type="button" class="btn btn-xs btn-primary" id="btnRouterActivateLicense">激活授权</button>
        </div>

        <div class="router-manage-row">
          <div class="router-manage-info">
            <div class="router-manage-label">
              <span>路由器系统版本</span>
              <span class="pill" id="routerFwVerPill">--</span>
            </div>
            <div class="toggle-desc" id="routerFwSummary">在线检测官方签名固件更新</div>
          </div>
          <div class="router-manage-actions">
            <button type="button" class="btn btn-xs" id="btnRouterCheckUpdate">检查路由器更新</button>
            <button type="button" class="btn btn-xs btn-primary hidden" id="btnRouterApplyUpdate">一键升级</button>
          </div>
        </div>

        <div class="router-manage-row router-manage-maint-row" id="routerManageMaintRow">
          <div class="router-manage-info">
            <div class="router-manage-label">
              <span>新路由刷机与救砖</span>
            </div>
            <div class="toggle-desc">给第二台新路由一键刷机，或将路由器刷回原厂（内置本地刷机服务，免装额外工具）</div>
          </div>
          <div class="router-manage-actions">
            <button type="button" class="btn btn-xs" id="btnSettingsOpenOnboardQuickStart" title="切回概览并展开一键全自动装机向导，为新路由刷入成蹊 CairnOS">新路由一键刷机</button>
            <button type="button" class="btn btn-xs" id="btnSettingsOpenTFTPRecovery" title="切回概览并展开一键刷回原厂与救砖恢复向导（免装额外工具）">刷回原厂 / 救砖恢复</button>
          </div>
        </div>

        <div class="router-manage-auth-row hidden" id="routerManageAuthRow">
          <label class="router-manage-auth-label" for="routerManagePassInput">路由器管理密码（旧版固件验证，仅内存使用、零落盘）</label>
          <div class="router-manage-inline-row">
            <div class="router-manage-pass-wrap">
              <input type="password" id="routerManagePassInput" placeholder="输入路由器管理密码" autocomplete="off" spellcheck="false" aria-label="路由器管理密码">
              <button type="button" class="router-manage-eye-btn" id="btnToggleRouterManagePass" aria-label="显示或隐藏密码" aria-pressed="false" title="显示/隐藏密码">👁</button>
            </div>
            <button type="button" class="btn btn-xs btn-primary" id="btnRouterManageAuthConfirm">验证密码</button>
          </div>
        </div>
        <div class="msg-hint" id="routerManageHint"></div>
      </section>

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
        <div class="passcode-saved-box hidden" id="settingsPasscodeSavedBox">
          <div class="passcode-saved-head">
            <span class="passcode-saved-title">已自动保存路由器管理密码</span>
            <div class="passcode-saved-btns">
              <button type="button" class="btn btn-xs" id="btnSettingsTogglePasscode">查看</button>
              <button type="button" class="btn btn-xs" id="btnSettingsCopyPasscode">一键复制</button>
            </div>
          </div>
          <div class="passcode-saved-val hidden" id="settingsPasscodeSavedVal">•••••••••••••••</div>
          <div class="passcode-saved-path" id="settingsPasscodeSavedPath"></div>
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

      <!-- 合规避坑雷达 & 风控黑匣子（匿名默认开启，可随时关闭，零 PII、不向用户展示原始 JSON） -->
      <section class="section-card collapsible-card is-collapsed" id="telemetryFlywheelCard">
        <button type="button" class="collapsible-head" data-collapse-card="telemetryFlywheelCard" aria-expanded="false" aria-controls="telemetryFlywheelBody">
          <span class="section-head-title">
            <span class="section-title">合规避坑雷达 &amp; 风控黑匣子</span>
            <span class="pill ok" id="telemetryOptInPill">已开启 · 零隐私</span>
          </span>
          <span class="collapsible-chevron" aria-hidden="true">▸</span>
        </button>
        <div class="collapsible-body" id="telemetryFlywheelBody">
          <div class="toggle-row guard-toggle-row">
            <div style="min-width:0;flex:1">
              <div class="toggle-label">匿名参与全网避坑共建</div>
              <div class="toggle-desc">仅同步匿名网络路况与故障特征，绝不采集任何上网记录与账号信息，可随时关闭</div>
            </div>
            <label class="switch">
              <input type="checkbox" id="chkTelemetryOptIn" checked>
              <span class="slider"></span>
            </label>
          </div>

          <div class="guard-subhead">
            <span>AI CLI 与安全舱出口一致性体检</span>
            <span class="pill" id="telemetryCLIAuditPill">检测中</span>
          </div>
          <div class="telemetry-audit-box" id="telemetryCLIAuditBox">
            <div class="router-sub" id="telemetryCLIAuditDesc">正在检测本机 Claude / Codex / Gemini CLI 与安全舱固定出口是否一致...</div>
            <div class="telemetry-audit-actions">
              <button type="button" class="btn btn-xs" id="btnTelemetryRefreshCLI">重新体检</button>
              <button type="button" class="btn btn-xs btn-primary hidden" id="btnTelemetryFixCLIProxy">一键清理终端代理环境变量</button>
            </div>
          </div>

          <div class="guard-subhead">
            <span>遇到风控/封号？一键匿名上报帮全网避坑</span>
          </div>
          <div class="telemetry-blackbox-row">
            <select class="vps-input telemetry-select" id="selBlackboxService" aria-label="AI 服务类别">
              <option value="claude">Claude</option>
              <option value="chatgpt">ChatGPT</option>
              <option value="gemini">Gemini</option>
              <option value="grok">Grok</option>
              <option value="other">其他 AI</option>
            </select>
            <select class="vps-input telemetry-select" id="selBlackboxEvent" aria-label="风控事件类型">
              <option value="captcha">频繁验证码</option>
              <option value="phone_verify">手机二次验证</option>
              <option value="temp_limit">临时限流</option>
              <option value="account_ban">账号封禁</option>
              <option value="region_block">地区拒止</option>
            </select>
          </div>
          <button type="button" class="btn btn-xs btn-primary telemetry-preview-trigger" id="btnBlackboxDirectSubmit">匿名上报本次风控特征</button>
          <div class="msg-hint" id="telemetryFlywheelHint"></div>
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
          <button type="button" class="btn btn-xs" id="btnOpenBeginnerWizardSettings" title="打开新手 3 步极简引导模式">新手 3 步引导</button>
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
        <button type="button" class="footer-link footer-copy-pw hidden" id="btnFooterCopyRouterPass" title="复制本机安全存档的路由器管理密码">复制密码</button>
      </div>
      <div class="footer-right">
        <span class="brand-ver" id="helperVersionPill" title="成蹊 CairnOS 配套桌面端">v1.14.9 · CairnOS</span>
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

    <!-- 成蹊 CairnOS 使用须知与合规协议完整弹窗 -->
    <dialog class="cairn-modal" id="complianceNoticeModal" aria-labelledby="complianceNoticeTitle" aria-modal="true">
      <div class="cairn-modal-box">
        <div class="cairn-modal-head">
          <div class="cairn-modal-title-row">
            <span class="cairn-modal-title" id="complianceNoticeTitle">成蹊 CairnOS 使用须知与合规协议</span>
            <span class="pill">v2026-12</span>
          </div>
          <button type="button" class="icon-btn" id="btnCloseComplianceModal" title="关闭（Esc）" aria-label="关闭使用须知与合规协议弹窗">×</button>
        </div>
        <div class="cairn-modal-body">
          <div class="compliance-highlights" aria-label="核心要点">
            <div class="compliance-highlight-item"><strong>1. 合法合规使用：</strong>本产品仅限用于家庭及企业局域网设备管理、企业内网互联、网络运维与合法合规的网络管理场景；使用者须遵守所在国家或地区适用法律法规并自行承担合规责任。</div>
            <div class="compliance-highlight-item"><strong>2. 本地配置与隐私边界：</strong>成蹊 CairnOS 仅提供本地网络管理与安全固件软件，不提供、转售或推荐任何网络通道；云端不经手、不存储用户浏览记录、业务流量、对话数据或账号凭据。</div>
            <div class="compliance-highlight-item"><strong>3. 固件刷写责任与第四条说明：</strong>一键装机将向您自有硬件写入兼容开源固件，刷机期间请勿断电或拔插网线，硬件操作风险由使用者知悉并承担；匿名体验改进计划（第四条）仅汇总脱敏性能与错误码指标，可随时在“系统与安全”设置中关闭。</div>
          </div>
          <div class="compliance-full-text">
            <div class="compliance-clause"><strong>第一条 · 产品能力说明</strong>：本产品提供局域网设备管理、多出口路由管理、网络诊断、安全守护与开放插件扩展等本地网络管理能力。成蹊 CairnOS 仅提供本地网络管理与安全固件软件，不提供、转售或推荐任何网络通道，相关网络接入与上行资源由使用者自行配置与维护。</div>
            <div class="compliance-clause"><strong>第二条 · 合法合规使用</strong>：本产品仅限用于家庭及企业局域网的设备管理、企业内网互联、网络运维与安全防护等合法合规场景；使用者应遵守所在国家或地区适用法律法规，合法合规使用网络资源，因违规使用产生的责任由使用者自行承担。</div>
            <div class="compliance-clause"><strong>第三条 · 授权与隐私保护</strong>：联网核验体验授权或正式授权时，仅同步设备识别码、硬件型号与固件版本等基础设备信息，不采集用户个人上网流量及隐私数据；管理密码与本地凭据仅保留在您的本机与路由器本地存储。</div>
            <div class="compliance-clause"><strong>第四条 · 匿名体验改进计划</strong>：为持续提升网络稳定性与故障定位能力，系统默认开启匿名网络质量与排障体验改进计划，仅汇总脱敏后的网络性能指标、硬件/固件兼容性与错误码特征，绝不采集任何浏览记录、对话提示词、账号凭据或个人 IP 地址；您可随时在“系统与安全”设置中自由关闭。</div>
            <div class="compliance-clause"><strong>第五条 · 硬件固件刷写须知</strong>：自动装机将向您自有路由器硬件写入兼容固件并重置原厂系统配置。请确认硬件型号匹配且电源与网线连接稳定；如遇异常，可使用内置离线救砖/刷回原厂功能恢复。勾选同意并继续即表示您已充分阅读并知悉上述条款。</div>
          </div>
        </div>
        <div class="cairn-modal-foot">
          <button type="button" class="btn btn-xs" id="btnComplianceModalCancel">关闭</button>
          <button type="button" class="btn btn-xs btn-primary" id="btnComplianceModalAgree">我已阅读并同意</button>
        </div>
      </div>
    </dialog>
  </main>
</div>
`
