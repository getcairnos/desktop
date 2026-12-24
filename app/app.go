package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
)

type AppController struct {
	mu               sync.RWMutex
	routerIP         string
	routerPort       int
	clientID         string
	clientName       string
	cachePath        string
	settingsPath     string
	targetRegion     string
	muteNotif        bool
	computeAuth             bool
	computeShareUserToggled bool
	computeShareScope       string
	preferredEngine         string
	computeGwEnabled       bool
	computeGwPort          int
	computeGwToken         string
	computeGwDisableTools  bool
	computeGwSessionCache  bool
	computeGwKeepAwake     bool
	computeGwMaxConcurrent int
	customAIEndpoints      []CustomLocalAIEndpoint
	preflightEnabled      bool
	procTelEnabled   bool
	autoPurityPatrol  bool
	roamingAutoTunnel bool
	roamingTunMode    bool
	roamingProxyPort  int
	aiFacadePort      int
	roamingSplitMode  string
	roamingFailClosed bool
	workspacesCfg          []WorkspaceProfile
	savedRouters           []SavedRouterProfile
	trustedVirtualAdapters []string
	pinnedLanDevices       []string
	creds            *PairingCache
	busState         BusState
	busDetail        string
	pairing            bool
	pairMessage        string
	pairCancel         context.CancelFunc
	pairGen            uint64
	pairPendingReqID   string
	pairPendingRouter  string
	pairPendingExpires time.Time
	silentPairCooldown map[string]time.Time
	lastSync           []McpClientSyncResult
	lastToolCall     string
	panelURL         string

	sentinel       *ToolBusSentinel
	feed           *DesktopFeedManager
	handshakeMgr   *HandshakeManager
	sseClient      *RouterSSEClient
	deviceEnv      *DeviceEnvReporter
	procCatalog    *ProcessCatalogManager
	repair         *RepairManager
	dualNICDNS     *DualNICDNSFixManager
	antiRisk       *AntiRiskGuardManager
	antiBan        *AntiBanGuardManager
	compute        *ComputeBridgeManager
	computeGateway *ComputeGatewayServer
	aiPool         *LocalAIPool
	autopilot      *EnvAutopilotManager
	dlpShield         *LocalDLPShield
	snapshotStore     *SnapshotStore
	safetyGuard       *SafetyGuard
	desktopPrimitives *DesktopPrimitivesEngine
	roamingSentinel   *RoamingSentinel
	keepAwake         *KeepAwakeGuard
	intentRouter      *IntentRouter
	assistantEngine   *AssistantEngine
	reactLoop         *LocalReActLoop
	sandboxOffloader  *RemoteSandboxOffloader
	sandboxRunner     *EphemeralSandboxRunner
	extTrustBridge    *ExtTrustBridge
	handoffReceiver   *HandoffReceiver
	capabilitySync    *CapabilitySyncManager
	fixDistiller      *FixDistiller
	hotkeyMgr         *GlobalHotkeyManager
	toolOnboarding    *ToolOnboardingManager
	valueStats        *ValueStatsTracker
	profileRoam       *ProfileRoamManager
	hotkeyEnabled     bool
	hotkeyCombo       string
	lastHotkeyPayload *HotkeyTriggerPayload
	preflight      *PreflightGuardManager
	workspaces *WorkspaceManager
	procTel    *ProcessTelemetryManager
	purity     *SlotPurityManager
	roaming       *RoamingGuardManager
	roamingTunnel *RoamingTunnelManager
	resumeHeal    *ResumeAutoHealCoordinator
	rdpBridge     *RDPSocks5BridgeManager
	aiGuard                *RoamingAIGuardEngine
	roamingIngress         *RoamingIngressClient
	roamingPolicy          *RoamingPolicySyncer
	wfpPushMu                  sync.Mutex
	customEndpointsMu          sync.Mutex
	roamingSvcOpBusy           atomic.Bool
	hostsCleanOpBusy           atomic.Bool
	awayAIPromptDismissedUntil time.Time
	awayAIPromptWasActive      bool
	awayAIPromptLastNotifiedAt time.Time
	awayAIDetectedAppOvr       string
	awayAINowFn                func() time.Time
	remoteLan                  *RemoteLanManager
	selfUpdate        *SelfUpdateManager
	selfUpdateHandoff atomic.Bool
	clientSync        *ClientConfigSyncManager
	aiFacade          *LocalAIFacadeServer
	aiToolSwitch      *AIToolSwitchManager
	tray              *TrayManager
	panel             *WebPanelServer
	vaultMgr          *VaultManager
	releaseSingle     func()

	// Optional test hooks for ApplyRoamingInviteCode / finishPairing / shutdown / pairing
	roamingInviteDirectClientOvr *RouterClient
	roamingInviteWaitTimeout     time.Duration
	roamingClaimRetryDelays      []time.Duration
	pairClientOvr                *RouterClient
	syncMcpClientsFn             func(mcpURL, token, serverName string) []McpClientSyncResult
	disarmRoamingSvcFn           func(ctx context.Context)

	// Lifecycle coordination for background async tasks so Shutdown() drains cleanly before TempDir cleanup
	bgCtx                   context.Context
	bgCancel                context.CancelFunc
	bgWG                    sync.WaitGroup
	shuttingDown            bool
	shutdownOnce            sync.Once
	closePanelWindowsFn     func() int
	shutdownPanelGraceDelay time.Duration
	tunnelExitTimerMu       sync.Mutex
	tunnelExitTimer         *time.Timer

	// Rate-limited zero-touch roaming config auto-sync on direct LAN connect
	roamingAutoSyncMu           sync.Mutex
	roamingAutoSyncInFlight     bool
	roamingAutoSyncPendingForce bool
	roamingAutoSyncLastAt       time.Time
	roamingAutoSyncLastRouter   string
	roamingAutoSyncCooldown     time.Duration

	// v1.14.5: Auto-migrate router_ip when paired router changes LAN subnet
	busConsecDisconnects  int
	routerMigrateMu       sync.Mutex
	routerMigrateInFlight bool
	routerMigrateLastAt   time.Time
	routerMigrateCooldown time.Duration
	routerDiscoverFn      func(ctx context.Context) []DiscoveredRouter
	routerVerifyTokenFn   func(ctx context.Context, routerIP string, routerPort int, token string) bool
}

func NewAppController(routerIP string, routerPort int) *AppController {
	if strings.TrimSpace(routerIP) == "" {
		routerIP = DefaultRouterIP
	}
	if routerPort <= 0 {
		routerPort = DefaultRouterPort
	}
	sPath := GetHelperSettingsPath()
	savedSettings := ReadHelperSettingsAt(sPath)
	tokenGenerated := false
	if strings.TrimSpace(savedSettings.ComputeGatewayToken) == "" {
		savedSettings.ComputeGatewayToken = GenerateComputeGatewayToken()
		tokenGenerated = true
	}
	a := &AppController{
		routerIP:              routerIP,
		routerPort:            routerPort,
		clientID:              DefaultClientID(),
		clientName:            HostDisplayName(),
		cachePath:             GetPairingCachePath(),
		settingsPath:          sPath,
		targetRegion:          savedSettings.TargetRegion,
		muteNotif:             savedSettings.MuteNotifications,
		computeAuth:             savedSettings.ComputeShareAuthorized,
		computeShareUserToggled: savedSettings.ComputeShareUserToggled,
		computeShareScope:       NormalizeComputeShareScope(savedSettings.ComputeShareScope, savedSettings.ComputeShareAuthorized),
		preferredEngine:         savedSettings.PreferredComputeEngine,
		computeGwEnabled:       savedSettings.ComputeGatewayEnabled,
		computeGwPort:          NormalizeComputeGatewayPort(savedSettings.ComputeGatewayPort),
		computeGwToken:         savedSettings.ComputeGatewayToken,
		computeGwDisableTools:  savedSettings.ComputeGatewayDisableTools,
		computeGwSessionCache:  savedSettings.ComputeGatewaySessionCache,
		computeGwKeepAwake:     savedSettings.ComputeGatewayKeepAwake,
		computeGwMaxConcurrent: NormalizeComputeGatewayMaxConcurrent(savedSettings.ComputeGatewayMaxConcurrent),
		customAIEndpoints:      NormalizeCustomLocalAIEndpoints(savedSettings.CustomAIEndpoints),
		preflightEnabled:      savedSettings.PreflightGuardEnabled,
		procTelEnabled:        savedSettings.ProcessTelemetryEnabled,
		autoPurityPatrol:      savedSettings.AutoPurityPatrolEnabled,
		roamingAutoTunnel:     savedSettings.RoamingAutoTunnelEnabled,
		roamingTunMode:        savedSettings.RoamingTunMode,
		roamingProxyPort:      NormalizeRoamingLocalProxyPort(savedSettings.RoamingLocalProxyPort),
		aiFacadePort:          NormalizeLocalAIFacadePort(savedSettings.LocalAIFacadePort),
		roamingSplitMode:      NormalizeRoamingSplitMode(savedSettings.RoamingSplitMode),
		roamingFailClosed:     savedSettings.RoamingFailClosedEnabled,
		workspacesCfg:          savedSettings.Workspaces,
		savedRouters:           savedSettings.SavedRouters,
		trustedVirtualAdapters: NormalizeTrustedVirtualAdapters(savedSettings.TrustedVirtualAdapters),
		pinnedLanDevices:       NormalizePinnedLanDevices(savedSettings.PinnedLanDevices),
		hotkeyEnabled:         boolOrDefault(savedSettings.HotkeyEnabled, true),
		hotkeyCombo:           firstNonEmptyStr(strings.TrimSpace(savedSettings.HotkeyCombo), DefaultGlobalHotkey),
		busState:              BusStateDisconnected,
		busDetail:             "未连接路由器",
	}
	if ts := strings.TrimSpace(savedSettings.AwayAIPromptDismissedUntil); ts != "" {
		if parsed, err := time.Parse(time.RFC3339, ts); err == nil {
			a.awayAIPromptDismissedUntil = parsed
		}
	}
	if tokenGenerated && strings.TrimSpace(sPath) != "" {
		_ = SaveHelperSettingsAt(sPath, a.currentSettingsLocked())
	}
	a.bgCtx, a.bgCancel = context.WithCancel(context.Background())
	a.sentinel = NewToolBusSentinel(a.clientID, a.clientName, a.onBusStateChanged, a.onBusInvocation)
	a.sentinel.SetDispatcher(a.dispatchBusTool)
	a.feed = NewDesktopFeedManager(a.IsNotificationsMuted, a.onFeedBalloon)
	a.sseClient = NewRouterSSEClient(RouterSSECallbacks{
		IsMuted:  a.IsNotificationsMuted,
		OnNotify: a.onFeedBalloon,
		OnEvent: func(ev RouterSSEEvent) {
			evType := strings.ToLower(strings.TrimSpace(ev.Event))
			if evType == "proxy.failover" || evType == "guard.alert" {
				if a.feed != nil {
					a.feed.TriggerRefresh()
				}
				a.requestTrayRefresh()
			}
		},
		OnHandshakeInvalidate: func() {
			if a.handshakeMgr != nil {
				a.handshakeMgr.TriggerRefresh()
			}
		},
	})
	a.handshakeMgr = NewHandshakeManager(func(hs ClientHandshakeSnapshot, _ GuardianStatsSnapshot) {
		a.mu.RLock()
		var creds PairingCache
		hasCreds := false
		if a.creds != nil {
			creds = *a.creds
			hasCreds = true
		}
		shuttingDown := a.shuttingDown
		a.mu.RUnlock()
		if shuttingDown || !hasCreds {
			return
		}
		if a.sseClient != nil {
			a.sseClient.Sync(creds, hs)
		}
		a.requestTrayRefresh()
	})
	a.antiBan = NewAntiBanGuardManager()
	a.compute = NewComputeBridgeManager(a.clientID, a.clientName, a.GetComputeConfig)
	a.compute.SetShareScopeProvider(a.GetComputeShareScope)
	a.compute.SetCustomEndpoints(a.customAIEndpoints)
	a.computeGateway = NewComputeGatewayServer(a.compute.EnginesSnapshot, a.compute.RecordExternalAudit)
	a.dlpShield = NewLocalDLPShield(LocalDLPConfig{
		Enabled:           boolOrDefault(savedSettings.LocalDLPEnabled, true),
		AlwaysMaskSecrets: boolOrDefault(savedSettings.LocalDLPAlwaysMaskSecrets, true),
		MaskPII:           boolOrDefault(savedSettings.LocalDLPMaskPII, true),
		MaskUserPaths:     boolOrDefault(savedSettings.LocalDLPMaskUserPaths, true),
	})
	a.aiPool = NewLocalAIPool(a.compute.EnginesSnapshot, a.resolveRouterEndpointForAI)
	a.aiPool.SetDLPShield(a.dlpShield)
	a.aiPool.SetQuotaConfig(LocalAIQuotaConfig{
		HostFirstEnabled:      boolOrDefault(savedSettings.AIPoolHostFirstEnabled, true),
		DailyShareSoftLimit:   savedSettings.AIPoolDailyShareSoftLimit,
		FastTierProtectStrong: boolOrDefault(savedSettings.AIPoolFastTierProtectStrong, true),
	})
	a.aiPool.SetOnUsage(a.computeGateway.recordClaudeUsageForModel)
	a.computeGateway.SetQuotaPool(a.aiPool)
	snapDir := ""
	if strings.TrimSpace(sPath) != "" {
		snapDir = filepath.Join(filepath.Dir(sPath), "desktop_snapshots")
	}
	a.snapshotStore = NewSnapshotStore(snapDir, defaultSnapshotMaxEntries, defaultSnapshotMaxTotalBytes)
	a.safetyGuard = NewSafetyGuard(savedSettings.DesktopWorkspaces)
	a.safetyGuard.SetOnRedPending(func(pa PendingApproval) {
		title := AppNameCN + " · 待确认高危操作"
		msg := strings.TrimSpace(pa.Summary)
		if msg == "" {
			msg = fmt.Sprintf("操作 %s.%s 需要人工确认", pa.Primitive, pa.Action)
		}
		a.onFeedBalloon(title, msg)
	})
	a.desktopPrimitives = NewDesktopPrimitivesEngine(a.safetyGuard, a.snapshotStore, a.dlpShield)
	a.desktopPrimitives.SetNotifyTrayFunc(func(title, message string) error {
		if strings.TrimSpace(title) == "" {
			title = AppNameCN
		}
		a.onFeedBalloon(title, message)
		return nil
	})
	a.autopilot = NewEnvAutopilotManager(a, a.aiPool)
	a.roamingSentinel = NewRoamingSentinel(func() error {
		enable := true
		_, err := a.SetRoamingTunnelConfig(&enable, nil, nil)
		return err
	})
	a.roamingSentinel.SetAutoGuardEnabled(a.roamingAutoTunnel)
	a.autopilot.SetRoamingSentinel(a.roamingSentinel)
	a.keepAwake = NewKeepAwakeGuard(nil)
	a.compute.SetGatewayInfoProvider(a.computeGateway.HeartbeatInfo)
	a.computeGateway.SetOnStatsUpdated(a.triggerComputeHeartbeatAsync)
	_ = a.computeGateway.ApplyConfig(a.buildComputeGatewayConfigLocked(false))
	a.workspaces = NewWorkspaceManager(
		a.getWorkspacesSnapshot,
		a.setWorkspacesAndPersist,
		a.getRouterConnSnapshot,
	)
	a.procTel = NewProcessTelemetryManager(
		a.clientID,
		a.clientName,
		a.IsProcessTelemetryEnabled,
		a.getRouterConnSnapshot,
	)
	a.purity = NewSlotPurityManager(
		a.clientID,
		a.IsAutoPurityPatrolEnabled,
		a.getRouterConnSnapshot,
		a.workspaces.FetchRouterSlots,
	)
	a.roaming = NewRoamingGuardManager(
		"",
		a.getRouterConnSnapshot,
		a.IsNotificationsMuted,
		a.onFeedBalloon,
	)
	a.roaming.SetHostID(a.clientID)
	a.roamingTunnel = NewRoamingTunnelManager(
		a.roamingAutoTunnel,
		a.roamingProxyPort,
		a.getRouterConnSnapshot,
	)
	a.rdpBridge = NewRDPSocks5BridgeManager()
	a.roamingTunnel.SetOnTunnelStopped(a.rdpBridge.CloseAll)
	a.aiGuard = NewRoamingAIGuardEngine(a.roamingSplitMode, a.roamingFailClosed)
	a.roamingIngress = NewRoamingIngressClient(RoamingIngressConfig{ClientID: a.clientID}, a.aiGuard)
	a.roamingIngress.SetCallbacks(func(reason string) {
		a.triggerPushWFPPolicyAsync()
		a.requestTrayRefresh()
		if a.deviceEnv != nil {
			a.deviceEnv.TriggerReport()
		}
		switch reason {
		case IngressReasonSlotPinTripped:
			a.onFeedBalloon(AppNameCN+" · 固定出口锁定熔断", "自家路由器固定落地槽位触发锁定（PinTripped），已自动阻断受保护 AI 客户端直连。")
		case IngressReasonAuthRevoked:
			a.onFeedBalloon(AppNameCN+" · 漫游凭证已吊销", "路由器已吊销本机漫游授权，已切入 Fail-Closed 熔断保护。")
		case IngressReasonHeartbeatTimeout:
			a.onFeedBalloon(AppNameCN+" · 漫游隧道断链熔断", "与家庭/办公路由器心跳连续超时，已切入 Fail-Closed 保护防止 IP 漂移。")
		}
	}, func() {
		a.triggerPushWFPPolicyAsync()
		a.requestTrayRefresh()
		if a.deviceEnv != nil {
			a.deviceEnv.TriggerReport()
		}
	})
	a.roamingPolicy = NewRoamingPolicySyncer("", a.aiGuard, a.roamingIngress)
	a.roamingTunnel.SetTunMode(a.roamingTunMode)
	a.roaming.preProbeStopTunnelFn = a.roamingTunnel.StopTunnelForHomeLAN
	a.roaming.onStateEvaluated = func(st RoamingStatus, profWithSecret *RoamingHomeProfile) {
		a.roamingTunnel.OnRoamingStateChanged(st, profWithSecret)
		if st.State == RoamingStateRoamingExposed && a.remoteLan != nil {
			q := a.roamingTunnel.QuickState()
			if !q.TunnelConnected && !q.TunActive {
				a.remoteLan.MarkOfflineIfUnreachable("已离开路由器局域网")
			}
		}
		a.syncAIGuardFromRoamingState(st)
		a.EvaluateAwayAIPrompt(nil)
	}
	a.roaming.onHomeLANEntered = func(st RoamingStatus) {
		if a.roamingIngress != nil {
			a.roamingIngress.StopHeartbeat()
			a.roamingIngress.ResetActiveProtectedConns()
		}
		a.requestTrayRefresh()
		if a.deviceEnv != nil {
			a.deviceEnv.TriggerReport()
		}
		a.reconnectOrRestartSentinel()
		if a.remoteLan != nil {
			a.remoteLan.ReconnectLastAsync()
		}
		if a.feed != nil {
			a.feed.TriggerRefresh()
		}
		if a.handshakeMgr != nil {
			a.handshakeMgr.TriggerRefresh()
		}
		if a.autopilot != nil {
			a.runAsync(func(_ context.Context) {
				a.autopilot.OnEnvironmentChanged("home_lan_entered")
			})
		}
		a.runAsync(func(ctx context.Context) {
			a.maybeAutoSyncRoamingConfigOnLAN(ctx, false)
		})
	}
	a.roaming.onNetChange = func() {
		a.reconnectOrRestartSentinel()
		if a.remoteLan != nil {
			a.remoteLan.ReconnectLastAsync()
		}
		if a.compute != nil {
			a.compute.TriggerHeartbeatNow()
		}
		if a.deviceEnv != nil {
			a.deviceEnv.TriggerReport()
		}
		if a.autopilot != nil {
			a.runAsync(func(_ context.Context) {
				a.autopilot.OnEnvironmentChanged("network_change")
			})
		}
		if a.resumeHeal != nil {
			a.resumeHeal.Notify("network_change")
		}
	}
	a.resumeHeal = NewResumeAutoHealCoordinator(DefaultResumeHealDebounce, DefaultResumeHealCooldown, a.executeResumeAutoHeal)
	a.resumeHeal.SetOnDone(func(ev ResumeHealEvent) {
		if ev.TunnelReconnected && a.valueStats != nil {
			a.valueStats.RecordAutoHeal(true)
		}
		a.requestTrayRefresh()
	})
	a.roaming.localTunnelCheckFn = a.roamingTunnel.TunnelReachability
	a.roamingTunnel.SetOnTunnelConnected(func(endpoint string, latencyMs int64) {
		a.roaming.NotifyZeroDriverTunnelConnected(endpoint, latencyMs)
		if a.aiGuard != nil {
			a.aiGuard.UpdateGuardState(GuardStateRoamingConnected)
			a.triggerPushWFPPolicyAsync()
		}
		a.startRoamingIngressAndPolicySync()
		a.requestTrayRefresh()
		a.reconnectOrRestartSentinel()
		if a.remoteLan != nil {
			a.remoteLan.ReconnectLastAsync()
		}
		if a.feed != nil {
			a.feed.TriggerRefresh()
		}
		if a.handshakeMgr != nil {
			a.handshakeMgr.TriggerRefresh()
		}
		if a.deviceEnv != nil {
			a.deviceEnv.TriggerReport()
		}
	})
	a.roamingTunnel.SetOnTunnelExited(func() {
		if a.aiGuard != nil && a.roaming != nil {
			if a.roaming.Status().State != RoamingStateAtHomeLAN {
				a.aiGuard.UpdateGuardState(GuardStateRoamingFailClosed)
				a.triggerPushWFPPolicyAsync()
			}
		}
		a.scheduleTunnelExitProbe(2 * time.Second)
	})
	a.roamingTunnel.SetOnStateChanged(a.requestTrayRefresh)
	a.feed.SetActiveEntryResolver(a.activeTunnelEntryForCurrentRouter)
	a.feed.SetForegroundProvider(a.IsPanelForeground)
	if a.handshakeMgr != nil {
		a.handshakeMgr.SetActiveEntryResolver(a.activeTunnelEntryForCurrentRouter)
	}
	if a.sseClient != nil {
		a.sseClient.SetActiveEntryResolver(a.activeTunnelEntryForCurrentRouter)
	}
	a.sentinel.SetBusBaseResolver(func() string {
		if entry := a.activeTunnelEntryForCurrentRouter(); entry != "" {
			return entry + "/api/ai-butler/bus"
		}
		return ""
	})
	a.procCatalog = NewProcessCatalogManager("")
	a.antiRisk = NewAntiRiskGuardManager()
	a.preflight = NewPreflightGuardManager(
		a.IsPreflightGuardEnabled,
		a.IsNotificationsMuted,
		a.getRouterConnSnapshot,
		a.GetEnvStatus,
		a.onFeedBalloon,
	)
	a.preflight.SetCatalogManager(a.procCatalog)
	a.preflight.SetOnMatchedApps(func(matched []MatchedAIProcess) {
		a.EvaluateAwayAIPrompt(matched)
	})
	a.preflight.roamingExposedFn = a.roaming.IsRoamingExposed
	a.deviceEnv = NewDeviceEnvReporter(
		func() (PairingCache, bool) {
			ip, port, c := a.getRouterConnSnapshot()
			if c == nil || strings.TrimSpace(c.McpToken) == "" {
				return PairingCache{}, false
			}
			cp := *c
			if cp.RouterIP == "" {
				cp.RouterIP = ip
			}
			if cp.RouterPort == 0 {
				cp.RouterPort = port
			}
			return cp, true
		},
		func() []string { return a.preflight.Status().RunningApps },
		a.isOwnRoamingActive,
	)
	a.deviceEnv.SetOnReportUpdated(func(snap DeviceEnvSnapshot, alerts []DeviceEnvAlertNotice) {
		a.requestTrayRefresh()
		if a.feed != nil && (snap.VPNTunConflict || len(snap.Conflicts) > 0 || len(alerts) > 0) {
			a.feed.TriggerRefresh()
		}
	})
	a.deviceEnv.SetTrustedAdaptersProvider(a.GetTrustedVirtualAdapters)
	a.deviceEnv.SetActiveEntryResolver(a.activeTunnelEntryForCurrentRouter)
	a.deviceEnv.SetPhase1Providers(
		func() string { return a.clientName },
		func() (string, *DeviceEnvRoamingInfo) {
			ownRoam := a.isOwnRoamingActive()
			var guardSt RoamingAIGuardStatus
			hasGuard := false
			if a.aiGuard != nil {
				guardSt = a.aiGuard.Status()
				hasGuard = true
			}
			var gs, mode string
			var lat int64
			if a.roaming == nil {
				gs = GuardStateLANGuard
				mode = "direct_lan"
				if ownRoam {
					gs = GuardStateRoamingConnected
					mode = "p2p"
				}
			} else {
				rst := a.roaming.Status()
				gs = MapRoamingStateToGuardState(rst.State, ownRoam)
				mode = rst.LinkMode
				if mode == "" {
					if gs == GuardStateLANGuard {
						mode = "direct_lan"
					} else if ownRoam {
						mode = "p2p"
					}
				}
				lat = rst.LinkLatencyMs
				if lat <= 0 {
					lat = rst.LatencyMs
				}
			}
			if hasGuard && guardSt.GuardState != "" && guardSt.GuardState != GuardStateUnpaired {
				gs = guardSt.GuardState
			}
			info := &DeviceEnvRoamingInfo{
				TunnelActive:  ownRoam,
				LinkMode:      mode,
				LinkLatencyMs: lat,
			}
			if hasGuard {
				info.SplitMode = guardSt.SplitMode
				info.WFPArmed = guardSt.WFPStatus.Armed
				info.WFPDynamicSession = guardSt.WFPStatus.DynamicSession
				info.WFPRuleCount = guardSt.WFPStatus.RuleCount
				info.SlotPinTripped = guardSt.SlotPinTripped
				info.FailClosedBlockedCount = int(guardSt.FailClosedBlockedCount)
				info.RecentBlocks = TruncateRecentFailClosedBlocks(guardSt.RecentBlocks)
			}
			return gs, info
		},
		func() []MatchedAIProcess {
			if a.procCatalog == nil {
				return nil
			}
			return a.procCatalog.LastMatched()
		},
	)
	a.roamingTunnel.SetRoamingForwardResolver(func() (string, int) {
		if a.remoteLan == nil {
			return "", 0
		}
		return a.remoteLan.ActiveRoamingForwardEndpoint()
	})
	a.repair = NewRepairManager("", func() {
		if a.deviceEnv != nil {
			a.deviceEnv.TriggerReport()
		}
	})
	a.repair.SetTrustedAdaptersProvider(a.GetTrustedVirtualAdapters)
	a.dualNICDNS = NewDualNICDNSFixManager("", func() {
		if a.deviceEnv != nil {
			a.deviceEnv.TriggerReport()
		}
	})
	a.selfUpdate = NewSelfUpdateManager(
		a.getRouterConnSnapshot,
		a.getRoamingProxyPort,
		a.onFeedBalloon,
	)
	a.selfUpdate.SetActiveEntryResolver(a.activeTunnelEntryForCurrentRouter)
	a.selfUpdate.SetLifecycleHooks(a.releaseSingleInstance, a.RequestSelfUpdateExit)
	a.selfUpdate.SetHandoffStateHook(a.SetSelfUpdateHandoff)
	a.clientSync = NewClientConfigSyncManager(
		a.getRouterConnSnapshot,
		a.getRoamingProxyPort,
	)
	a.aiFacade = NewLocalAIFacadeServer(a.aiFacadePort, LocalAIFacadeResolvers{
		GetLANBaseURL: func() string {
			ip, port, _ := a.getRouterConnSnapshot()
			if strings.TrimSpace(ip) == "" {
				ip = DefaultRouterIP
			}
			if port <= 0 {
				port = DefaultRouterPort
			}
			return RouterBaseURL(ip, port)
		},
		GetRoamingBaseURL: func() string {
			if a.roamingTunnel != nil {
				q := a.roamingTunnel.QuickState()
				if q.TunnelConnected && q.ProxyListening && q.LocalProxyPort > 0 {
					return fmt.Sprintf("http://127.0.0.1:%d", q.LocalProxyPort)
				}
			}
			if a.remoteLan != nil {
				if host, port := a.remoteLan.ActiveRoamingForwardEndpoint(); strings.TrimSpace(host) != "" && port > 0 {
					return RouterBaseURL(host, port)
				}
			}
			return ""
		},
		GetAuthToken: func() string {
			_, _, c := a.getRouterConnSnapshot()
			if c != nil {
				return strings.TrimSpace(c.McpToken)
			}
			return ""
		},
	})
	a.aiToolSwitch = NewAIToolSwitchManager(
		func() *LocalAIFacadeServer { return a.aiFacade },
		func() string {
			_, _, c := a.getRouterConnSnapshot()
			if c != nil {
				return strings.TrimSpace(c.McpToken)
			}
			return ""
		},
	)
	a.remoteLan = NewRemoteLanManager("", a.clientName, a.onFeedBalloon)
	a.initStage3Modules(sPath)
	return a
}

func (a *AppController) getWorkspacesSnapshot() []WorkspaceProfile {
	a.mu.RLock()
	defer a.mu.RUnlock()
	out := make([]WorkspaceProfile, len(a.workspacesCfg))
	copy(out, a.workspacesCfg)
	return out
}

func (a *AppController) setWorkspacesAndPersist(list []WorkspaceProfile) error {
	cp := make([]WorkspaceProfile, len(list))
	copy(cp, list)

	a.mu.Lock()
	a.workspacesCfg = cp
	sPath := a.settingsPath
	settings := a.currentSettingsLocked()
	a.mu.Unlock()

	if strings.TrimSpace(sPath) != "" {
		return SaveHelperSettingsAt(sPath, settings)
	}
	return nil
}

func (a *AppController) getRouterConnSnapshot() (string, int, *PairingCache) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	var cp *PairingCache
	if a.creds != nil {
		c := *a.creds
		cp = &c
	}
	return a.routerIP, a.routerPort, cp
}

func (a *AppController) currentSettingsLocked() HelperSettings {
	wsCopy := make([]WorkspaceProfile, len(a.workspacesCfg))
	copy(wsCopy, a.workspacesCfg)
	srCopy := make([]SavedRouterProfile, len(a.savedRouters))
	copy(srCopy, a.savedRouters)
	ceCopy := make([]CustomLocalAIEndpoint, len(a.customAIEndpoints))
	copy(ceCopy, a.customAIEndpoints)
	var desktopWorkspaces []string
	if a.safetyGuard != nil {
		desktopWorkspaces = a.safetyGuard.Workspaces()
	}
	quotaCfg := LocalAIQuotaConfig{
		HostFirstEnabled:      true,
		DailyShareSoftLimit:   0,
		FastTierProtectStrong: true,
	}
	if a.aiPool != nil {
		quotaCfg = a.aiPool.QuotaConfig()
	}
	dlpCfg := DefaultLocalDLPConfig()
	if a.dlpShield != nil {
		dlpCfg = a.dlpShield.Config()
	}
	tvaCopy := NormalizeTrustedVirtualAdapters(a.trustedVirtualAdapters)
	pinnedCopy := NormalizePinnedLanDevices(a.pinnedLanDevices)
	return HelperSettings{
		TargetRegion:               a.targetRegion,
		MuteNotifications:          a.muteNotif,
		ComputeShareAuthorized:     a.computeAuth,
		ComputeShareUserToggled:    a.computeShareUserToggled,
		ComputeShareScope:          NormalizeComputeShareScope(a.computeShareScope, a.computeAuth),
		PreferredComputeEngine:     a.preferredEngine,
		ComputeGatewayEnabled:       a.computeGwEnabled,
		ComputeGatewayPort:          NormalizeComputeGatewayPort(a.computeGwPort),
		ComputeGatewayToken:         a.computeGwToken,
		ComputeGatewayDisableTools:  a.computeGwDisableTools,
		ComputeGatewaySessionCache:  a.computeGwSessionCache,
		ComputeGatewayKeepAwake:     a.computeGwKeepAwake,
		ComputeGatewayMaxConcurrent: NormalizeComputeGatewayMaxConcurrent(a.computeGwMaxConcurrent),
		CustomAIEndpoints:           ceCopy,
		PreflightGuardEnabled:      a.preflightEnabled,
		ProcessTelemetryEnabled:    a.procTelEnabled,
		AutoPurityPatrolEnabled:    a.autoPurityPatrol,
		RoamingAutoTunnelEnabled:   a.roamingAutoTunnel,
		RoamingTunMode:             a.roamingTunMode,
		RoamingLocalProxyPort:      NormalizeRoamingLocalProxyPort(a.roamingProxyPort),
		LocalAIFacadePort:          NormalizeLocalAIFacadePort(a.aiFacadePort),
		RoamingSplitMode:           NormalizeRoamingSplitMode(a.roamingSplitMode),
		RoamingFailClosedEnabled:   a.roamingFailClosed,
		AwayAIPromptDismissedUntil: func() string {
			if a.awayAIPromptDismissedUntil.IsZero() {
				return ""
			}
			return a.awayAIPromptDismissedUntil.UTC().Format(time.RFC3339)
		}(),
		Workspaces:                  wsCopy,
		SavedRouters:                srCopy,
		DesktopWorkspaces:           desktopWorkspaces,
		AIPoolHostFirstEnabled:      boolPtrVal(quotaCfg.HostFirstEnabled),
		AIPoolDailyShareSoftLimit:   quotaCfg.DailyShareSoftLimit,
		AIPoolFastTierProtectStrong: boolPtrVal(quotaCfg.FastTierProtectStrong),
		LocalDLPEnabled:             boolPtrVal(dlpCfg.Enabled),
		LocalDLPAlwaysMaskSecrets:   boolPtrVal(dlpCfg.AlwaysMaskSecrets),
		LocalDLPMaskPII:             boolPtrVal(dlpCfg.MaskPII),
		LocalDLPMaskUserPaths:       boolPtrVal(dlpCfg.MaskUserPaths),
		HotkeyEnabled:               boolPtrVal(a.hotkeyEnabled),
		HotkeyCombo:                 firstNonEmptyStr(strings.TrimSpace(a.hotkeyCombo), DefaultGlobalHotkey),
		TrustedVirtualAdapters:      tvaCopy,
		PinnedLanDevices:            pinnedCopy,
	}
}

func (a *AppController) buildRouterTokensLocked() map[string]string {
	if len(a.savedRouters) == 0 {
		return nil
	}
	out := make(map[string]string, len(a.savedRouters))
	for _, r := range a.savedRouters {
		id := strings.TrimSpace(r.ID)
		tok := strings.TrimSpace(r.GatewayToken)
		if id != "" && tok != "" {
			out[id] = tok
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func (a *AppController) buildComputeGatewayConfigLocked(enabled bool) ComputeGatewayConfig {
	return ComputeGatewayConfig{
		Enabled:          enabled,
		Port:             NormalizeComputeGatewayPort(a.computeGwPort),
		Token:            a.computeGwToken,
		RouterTokens:     a.buildRouterTokensLocked(),
		DisableTools:     a.computeGwDisableTools,
		SessionCache:     a.computeGwSessionCache,
		MaxConcurrent:    NormalizeComputeGatewayMaxConcurrent(a.computeGwMaxConcurrent),
		QueueWaitTimeout: DefaultComputeGatewayQueueWaitTimeout,
	}
}

func (a *AppController) getRoamingProxyPort() int {
	a.mu.RLock()
	p := a.roamingProxyPort
	a.mu.RUnlock()
	return NormalizeRoamingLocalProxyPort(p)
}

func (a *AppController) SetSingleInstanceRelease(fn func()) {
	a.mu.Lock()
	a.releaseSingle = fn
	a.mu.Unlock()
}

func (a *AppController) releaseSingleInstance() {
	a.mu.RLock()
	fn := a.releaseSingle
	a.mu.RUnlock()
	if fn != nil {
		fn()
	}
}

func (a *AppController) RequestAppExit() {
	isHandoff := a.selfUpdateHandoff.Load()
	a.mu.Lock()
	tray := a.tray
	panel := a.panel
	a.panel = nil
	if !isHandoff {
		a.shuttingDown = true
	}
	graceDelay := a.shutdownPanelGraceDelay
	a.mu.Unlock()
	if panel != nil {
		if !isHandoff {
			panel.NotifyShuttingDown()
			if graceDelay <= 0 && !isRunningUnderGoTest() {
				graceDelay = 250 * time.Millisecond
			}
			if graceDelay > 0 {
				time.Sleep(graceDelay)
			}
		}
		panel.Close()
	}
	if tray != nil {
		tray.RequestQuit()
		return
	}
	a.Shutdown()
}

// SetSelfUpdateHandoff marks whether the next Shutdown() should preserve CairnRoamingSvc's
// active TUN tunnel and WFP guard rules for the newly launched helper binary.
func (a *AppController) SetSelfUpdateHandoff(active bool) {
	a.selfUpdateHandoff.Store(active)
}

// RequestSelfUpdateExit initiates graceful handoff exit after SelfUpdateManager has launched
// the newly updated CairnHelper binary. It releases 127.0.0.1:18618 and local handles while
// explicitly preserving CairnRoamingSvc's active TUN tunnel and WFP guard rules.
func (a *AppController) RequestSelfUpdateExit() {
	a.selfUpdateHandoff.Store(true)
	a.RequestAppExit()
}

func (a *AppController) SelfUpdateStatus() SelfUpdateStatus {
	if a.selfUpdate == nil {
		return SelfUpdateStatus{
			CurrentVersion:  AppVersion,
			CurrentBuildTag: AppBuildTag,
			VersionDisplay:  FormatAppVersionDisplay(),
		}
	}
	return a.selfUpdate.StatusSnapshot()
}

func (a *AppController) TriggerBackgroundSelfUpdateCheck(minInterval time.Duration) bool {
	if a.selfUpdate == nil {
		return false
	}
	return a.selfUpdate.MaybeTriggerBackgroundCheck(minInterval)
}

func (a *AppController) CheckSelfUpdate(ctx context.Context, manual bool) (SelfUpdateStatus, error) {
	if a.selfUpdate == nil {
		return SelfUpdateStatus{
			CurrentVersion:  AppVersion,
			CurrentBuildTag: AppBuildTag,
			VersionDisplay:  FormatAppVersionDisplay(),
		}, nil
	}
	return a.selfUpdate.CheckForUpdate(ctx, manual)
}

func (a *AppController) ApplySelfUpdate(ctx context.Context) error {
	if a.selfUpdate == nil {
		return fmt.Errorf("自更新模块未初始化")
	}
	return a.selfUpdate.ApplySelfUpdate(ctx)
}

func (a *AppController) GetClientSyncOverview(ctx context.Context) ClientSyncOverview {
	if a.clientSync == nil {
		return ClientSyncOverview{OK: false}
	}
	return a.clientSync.GetOverview(ctx)
}

func (a *AppController) ApplyClientSync(ctx context.Context, req ClientSyncApplyRequest) ClientSyncApplyResponse {
	if a.clientSync == nil {
		return ClientSyncApplyResponse{OK: false, Error: "客户端配置同步模块未初始化"}
	}
	return a.clientSync.ApplyConfig(ctx, req)
}

func (a *AppController) PollClientSyncPair(ctx context.Context, requestID string) (routerDevicePairPollResult, error) {
	if a.clientSync == nil {
		return routerDevicePairPollResult{}, fmt.Errorf("客户端配置同步模块未初始化")
	}
	return a.clientSync.PollDevicePair(ctx, requestID)
}

func (a *AppController) CompleteClientSyncPair(ctx context.Context, req ClientSyncPairCompleteRequest) ClientSyncApplyResponse {
	if a.clientSync == nil {
		return ClientSyncApplyResponse{OK: false, Error: "客户端配置同步模块未初始化"}
	}
	return a.clientSync.CompleteDevicePairAndApply(ctx, req)
}

func (a *AppController) SetTray(t *TrayManager) {
	a.mu.Lock()
	a.tray = t
	a.mu.Unlock()
}

func (a *AppController) SetPanel(p *WebPanelServer) {
	a.mu.Lock()
	a.panel = p
	if p != nil {
		a.panelURL = p.URL()
	}
	a.mu.Unlock()
}

func (a *AppController) runAsync(fn func(ctx context.Context)) bool {
	if fn == nil {
		return false
	}
	a.mu.Lock()
	if a.shuttingDown {
		a.mu.Unlock()
		return false
	}
	if a.bgCtx == nil {
		a.bgCtx, a.bgCancel = context.WithCancel(context.Background())
	}
	ctx := a.bgCtx
	a.bgWG.Add(1)
	a.mu.Unlock()

	go func() {
		defer a.bgWG.Done()
		fn(ctx)
	}()
	return true
}

func (a *AppController) scheduleTunnelExitProbe(delay time.Duration) {
	a.mu.RLock()
	shuttingDown := a.shuttingDown
	a.mu.RUnlock()
	if shuttingDown {
		return
	}
	a.tunnelExitTimerMu.Lock()
	if a.tunnelExitTimer != nil {
		a.tunnelExitTimer.Stop()
	}
	a.tunnelExitTimer = time.AfterFunc(delay, func() {
		a.mu.RLock()
		stopping := a.shuttingDown
		roaming := a.roaming
		a.mu.RUnlock()
		if !stopping && roaming != nil {
			roaming.ProbeNow()
		}
	})
	a.tunnelExitTimerMu.Unlock()
}

func (a *AppController) stopTunnelExitProbeTimer() {
	a.tunnelExitTimerMu.Lock()
	if a.tunnelExitTimer != nil {
		a.tunnelExitTimer.Stop()
		a.tunnelExitTimer = nil
	}
	a.tunnelExitTimerMu.Unlock()
}

func (a *AppController) LoadCacheAndConnect() bool {
	a.runAsync(func(ctx context.Context) {
		if ctx.Err() != nil {
			return
		}
		if exePath, err := os.Executable(); err == nil && strings.TrimSpace(exePath) != "" {
			CleanupStaleUpdateBackups(exePath)
		}
		healCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
		_ = a.VaultManager().SelfHealTimezoneOnStartup(healCtx)
		cancel()
	})
	if a.selfUpdate != nil {
		a.selfUpdate.Start()
	}
	a.preflight.Start()
	if a.deviceEnv != nil {
		a.deviceEnv.Start()
	}
	if a.roamingTunnel != nil {
		_ = a.roamingTunnel.Start()
	}
	if a.aiFacade != nil {
		_ = a.aiFacade.Start()
	}
	if a.remoteLan != nil {
		a.remoteLan.Start()
	}
	a.roaming.Start()
	a.procTel.Start()
	a.purity.Start()
	a.startStage3Services()

	a.mu.RLock()
	gwCfg := a.buildComputeGatewayConfigLocked(a.computeGwEnabled)
	a.mu.RUnlock()
	_ = a.applyComputeGatewayIfActive(gwCfg)
	a.syncKeepAwake()

	cached, err := ReadPairingCacheAt(a.cachePath)
	if err != nil || cached == nil || strings.TrimSpace(cached.McpToken) == "" {
		return false
	}
	a.mu.Lock()
	a.creds = cached
	if cached.RouterIP != "" {
		a.routerIP = cached.RouterIP
	}
	if cached.RouterPort > 0 {
		a.routerPort = cached.RouterPort
	}
	a.savedRouters = UpsertSavedRouter(a.savedRouters, SavedRouterProfile{
		RouterIP:   a.routerIP,
		RouterPort: a.routerPort,
		McpToken:   cached.McpToken,
		McpURL:     cached.McpURL,
		BusURL:     cached.BusURL,
		PairedAt:   cached.PairedAt,
		Role:       cached.Role,
		CanWrite:   cached.CanWrite,
	})
	sPath := a.settingsPath
	settings := a.currentSettingsLocked()
	routerTokens := a.buildRouterTokensLocked()
	a.mu.Unlock()
	if a.computeGateway != nil {
		a.computeGateway.SetRouterTokens(routerTokens)
	}
	if strings.TrimSpace(sPath) != "" {
		_ = SaveHelperSettingsAt(sPath, settings)
	}

	a.sentinel.Start(*cached, nil)
	a.feed.Start(*cached, nil)
	if a.handshakeMgr != nil {
		a.handshakeMgr.Start(*cached, nil)
	}
	a.runAsync(func(ctx context.Context) { a.syncProcessCatalogWithContext(ctx) })
	a.runAsync(func(ctx context.Context) { a.maybeAutoEnableComputeShareWithContext(ctx) })
	a.compute.Start(*cached, nil)
	a.runAsync(func(ctx context.Context) {
		if a.workspaces != nil {
			a.workspaces.FetchRouterSlots(ctx)
		}
	})
	return true
}

func (a *AppController) onFeedBalloon(title, body string) {
	a.mu.RLock()
	tray := a.tray
	mute := a.muteNotif
	a.mu.RUnlock()
	if tray != nil && !mute && (title != "" || body != "") {
		tray.RequestUpdate(title, body)
	}
}

func (a *AppController) onBusStateChanged(st BusState, detail string) {
	a.mu.Lock()
	prev := a.busState
	a.busState = st
	a.busDetail = detail
	// Clear any stale pairing failure text once the tool bus is connected.
	shouldAutoMigrate := false
	if st == BusStateConnected {
		a.busConsecDisconnects = 0
		if !a.pairing {
			a.pairMessage = ""
		}
	} else if st == BusStateDisconnected && a.creds != nil && strings.TrimSpace(a.creds.McpToken) != "" && !a.pairing && !a.shuttingDown {
		a.busConsecDisconnects++
		if a.busConsecDisconnects >= routerMigrateDisconnectTrigger {
			shouldAutoMigrate = true
		}
	}
	tray := a.tray
	roaming := a.roaming
	a.mu.Unlock()

	if shouldAutoMigrate {
		a.runAsync(func(ctx context.Context) {
			_, _, _ = a.TryAutoMigrateRouterIP(ctx, false)
		})
	}

	if st == BusStateConnected && prev != BusStateConnected && roaming != nil {
		roaming.ProbeNow()
	}

	if tray == nil {
		return
	}

	var bTitle, bBody string
	switch {
	case st == BusStateConnected && prev != BusStateConnected:
		bTitle = AppNameCN + " · 已上线"
		bBody = "三端协同绿灯已点亮，本机已与路由器安全连接。"
	case st == BusStateAuthExpired && prev != BusStateAuthExpired:
		bTitle = AppNameCN + " · 凭证已失效"
		bBody = "路由器凭证已更新（401），请右键托盘或打开面板点击「一键连接路由器」重新配对。"
	}
	tray.RequestUpdate(bTitle, bBody)
}

func (a *AppController) onBusInvocation(toolName string, ok bool) {
	a.mu.Lock()
	status := "成功"
	if !ok {
		status = "失败"
	}
	a.lastToolCall = fmt.Sprintf("%s %s (%s)", time.Now().Format("15:04:05"), toolName, status)
	a.mu.Unlock()
}

func (a *AppController) requestTrayRefresh() {
	a.mu.RLock()
	tray := a.tray
	a.mu.RUnlock()
	if tray != nil {
		tray.RequestUpdate("", "")
	}
}

func (a *AppController) VisualState() TrayVisualState {
	a.mu.RLock()
	st := a.busState
	pairing := a.pairing
	ip := a.routerIP
	pairMsg := a.pairMessage
	mute := a.muteNotif
	splitMode := NormalizeRoamingSplitMode(a.roamingSplitMode)
	a.mu.RUnlock()

	autoOn, _ := IsAutoStartEnabled()
	savedList := a.ListSavedRouters()
	trayRouters := make([]TrayRouterItem, 0, len(savedList))
	for _, r := range savedList {
		if len(trayRouters) >= maxTraySavedRouters {
			break
		}
		trayRouters = append(trayRouters, TrayRouterItem{
			ID:       r.ID,
			Name:     r.Name,
			RouterIP: r.RouterIP,
			Active:   r.Active,
		})
	}

	in := TrayVisualStateInput{
		BusState:          st,
		Pairing:           pairing,
		PairMessage:       pairMsg,
		RouterIP:          ip,
		AutoStart:         autoOn,
		MuteNotifications: mute,
		SavedRouters:      trayRouters,
		RoamingSplitMode:  splitMode,
	}
	if a.roamingTunnel != nil {
		q := a.roamingTunnel.QuickState()
		in.RoamingTunnelConnected = q.TunnelConnected
		in.RoamingTunnelMode = q.Mode
		in.RoamingTunActive = q.TunActive
	}
	if a.roaming != nil {
		in.RoamingGuardState = a.roaming.Status().State
	}
	if a.aiGuard != nil {
		gs := a.aiGuard.Status()
		in.RoamingFailClosed = gs.FailClosedEnabled && gs.GuardState == GuardStateRoamingFailClosed
	}
	if queryRoamingServiceSCMStatusFn != nil {
		scm := queryRoamingServiceSCMStatusFn()
		in.RoamingServiceInstalled = scm.Installed
		in.RoamingServiceRunning = scm.Installed && (scm.State == "running" || scm.State == "start_pending") && scm.BinaryMatches
	}
	if a.vaultMgr != nil {
		in.VaultTZLabel = a.vaultMgr.QuickTZSummary().DisplayLabel
	}

	return ComputeTrayVisualState(in)
}

type StatusSnapshot struct {
	Version           string                `json:"version"`
	VersionDisplay    string                `json:"version_display"`
	RouterIP          string                `json:"router_ip"`
	RouterPort        int                   `json:"router_port"`
	RouterURL         string                `json:"router_url"`
	ClientID          string                `json:"client_id"`
	ClientName        string                `json:"client_name"`
	BusState          BusState              `json:"bus_state"`
	BusDetail         string                `json:"bus_detail"`
	Pairing           bool                  `json:"pairing"`
	PairMessage       string                `json:"pair_message"`
	HasCreds          bool                  `json:"has_creds"`
	Paired            bool                  `json:"paired"`
	Role              string                `json:"role,omitempty"`
	CanWrite          bool                  `json:"can_write"`
	ExpiresAt         string                `json:"expires_at,omitempty"`
	SavedRouters      []SavedRouterSummary  `json:"saved_routers,omitempty"`
	MaskedToken       string                `json:"masked_token"`
	PairedAt          string                `json:"paired_at"`
	AutoStart              bool                  `json:"auto_start"`
	MuteNotifications      bool                  `json:"mute_notifications"`
	TrustedVirtualAdapters []string              `json:"trusted_virtual_adapters"`
	PinnedLanDevices       []string              `json:"pinned_lan_devices"`
	AlertCount        int                   `json:"alert_count"`
	ApprovalCount     int                   `json:"approval_count"`
	LANVerified       bool                  `json:"lan_verified"`
	LANMismatchReason string                `json:"lan_mismatch_reason,omitempty"`
	OnCairnLAN          bool                    `json:"on_cairn_lan"`
	RoamingAuto         bool                    `json:"roaming_auto"`
	TunnelReadyUnpaired bool                    `json:"tunnel_ready_unpaired"`
	ShuttingDown        bool                    `json:"shutting_down,omitempty"`
	TunnelProxyURL      string                  `json:"tunnel_proxy_url,omitempty"`
	RoamingPairingStage string                  `json:"roaming_pairing_stage,omitempty"`
	AwayAIPrompt        AwayAIPromptStatus      `json:"away_ai_prompt"`
	AntiBanGuard      AntiBanGuardStatus      `json:"antiban_guard"`
	RouterHandshake   ClientHandshakeSnapshot `json:"router_handshake,omitempty"`
	GuardianStats     GuardianStatsSnapshot   `json:"guardian_stats,omitempty"`
	SSEStatus         RouterSSEStatus         `json:"sse_status,omitempty"`
	ResumeHeal        *ResumeHealStatus       `json:"resume_heal,omitempty"`
	LastToolCall      string                  `json:"last_tool_call"`
	LastSync          []McpClientSyncResult `json:"last_sync"`
}

func (a *AppController) StatusSnapshot() StatusSnapshot {
	a.mu.RLock()
	ip := a.routerIP
	port := a.routerPort
	cid := a.clientID
	cname := a.clientName
	bst := a.busState
	bdet := a.busDetail
	pairing := a.pairing
	pmsg := a.pairMessage
	mute := a.muteNotif
	trustedAdapters := append([]string(nil), a.trustedVirtualAdapters...)
	if trustedAdapters == nil {
		trustedAdapters = []string{}
	}
	pinnedDevices := append([]string(nil), a.pinnedLanDevices...)
	if pinnedDevices == nil {
		pinnedDevices = []string{}
	}
	ltc := a.lastToolCall
	lsync := a.lastSync
	shuttingDown := a.shuttingDown && !a.selfUpdateHandoff.Load()
	var creds *PairingCache
	if a.creds != nil {
		cp := *a.creds
		creds = &cp
	}
	a.mu.RUnlock()

	autoOn, _ := IsAutoStartEnabled()
	feedSnap := a.feed.Snapshot()
	snap := StatusSnapshot{
		Version:           AppVersion,
		VersionDisplay:    FormatAppVersionDisplay(),
		ShuttingDown:      shuttingDown,
		RouterIP:          ip,
		RouterPort:        port,
		RouterURL:         RouterBaseURL(ip, port),
		ClientID:          cid,
		ClientName:        cname,
		BusState:          bst,
		BusDetail:         bdet,
		Pairing:           pairing,
		PairMessage:       pmsg,
		AutoStart:              autoOn,
		MuteNotifications:      mute,
		TrustedVirtualAdapters: trustedAdapters,
		PinnedLanDevices:       pinnedDevices,
		AlertCount:        len(feedSnap.Alerts),
		ApprovalCount:     len(feedSnap.PendingApprovals),
		LastToolCall:      ltc,
		LastSync:          lsync,
	}
	if a.roaming != nil {
		rst := a.roaming.Status()
		snap.LANVerified = rst.LANVerified
		snap.LANMismatchReason = rst.LANMismatchReason
	}
	if creds != nil && creds.McpToken != "" {
		snap.HasCreds = true
		snap.Paired = true
		snap.Role = creds.EffectiveRole()
		snap.CanWrite = creds.EffectiveCanWrite()
		snap.ExpiresAt = strings.TrimSpace(creds.ExpiresAt)
		snap.MaskedToken = FormatMaskedToken(creds.McpToken)
		snap.PairedAt = creds.PairedAt
	}
	snap.SavedRouters = a.ListSavedRouters()
	snap.OnCairnLAN = a.isOnCairnLAN()
	snap.RoamingAuto = a.isRoamingAutoEnabled()
	if a.roamingTunnel != nil {
		q := a.roamingTunnel.QuickState()
		tunnelConnected := a.roamingTunnel.IsRoamingTunnelConnected()
		tunnelEntry := a.roamingTunnel.ActiveUnifiedEntryURL()
		if tunnelEntry != "" {
			snap.TunnelProxyURL = tunnelEntry
		}
		if tunnelConnected && !snap.Paired {
			snap.TunnelReadyUnpaired = true
			if snap.Pairing {
				snap.RoamingPairingStage = "claiming"
			} else {
				snap.RoamingPairingStage = "awaiting_pair_code"
			}
		} else if snap.Paired && tunnelConnected {
			snap.RoamingPairingStage = "paired"
		} else if !snap.Paired && q.Mode == RoamingTunnelModeConnecting {
			snap.RoamingPairingStage = "tunnel_connecting"
		}
	}
	snap.AwayAIPrompt = a.computeAwayAIPromptSnapshot(nil)
	snap.AntiBanGuard = a.GetAntiBanGuardStatus()
	if a.handshakeMgr != nil {
		snap.RouterHandshake, snap.GuardianStats = a.handshakeMgr.Snapshot()
	}
	if a.sseClient != nil {
		snap.SSEStatus = a.sseClient.Status()
	}
	if a.resumeHeal != nil {
		rh := a.resumeHeal.Status()
		snap.ResumeHeal = &rh
	}
	return snap
}

func (a *AppController) ListSavedRouters() []SavedRouterSummary {
	a.mu.RLock()
	activeID := SavedRouterID(a.routerIP, a.routerPort)
	hasCreds := a.creds != nil && strings.TrimSpace(a.creds.McpToken) != ""
	routers := make([]SavedRouterProfile, len(a.savedRouters))
	copy(routers, a.savedRouters)
	a.mu.RUnlock()

	out := make([]SavedRouterSummary, 0, len(routers))
	for _, r := range routers {
		norm, ok := NormalizeSavedRouterProfile(r)
		if !ok {
			continue
		}
		pc := PairingCache{Role: norm.Role, CanWrite: norm.CanWrite}
		out = append(out, SavedRouterSummary{
			ID:         norm.ID,
			Name:       norm.Name,
			RouterIP:   norm.RouterIP,
			RouterPort: norm.RouterPort,
			RouterURL:  RouterBaseURL(norm.RouterIP, norm.RouterPort),
			PairedAt:   norm.PairedAt,
			LastUsedAt: norm.LastUsedAt,
			Role:       pc.EffectiveRole(),
			CanWrite:   pc.EffectiveCanWrite(),
			ExpiresAt:  norm.ExpiresAt,
			Active:     hasCreds && strings.EqualFold(norm.ID, activeID),
		})
	}
	return out
}

func (a *AppController) SwitchSavedRouter(id string) (StatusSnapshot, error) {
	targetID := strings.TrimSpace(id)
	if targetID == "" {
		return a.StatusSnapshot(), fmt.Errorf("请指定要切换的路由器 ID")
	}

	a.mu.Lock()
	var found *SavedRouterProfile
	for i := range a.savedRouters {
		if strings.EqualFold(a.savedRouters[i].ID, targetID) {
			cp := a.savedRouters[i]
			found = &cp
			break
		}
	}
	if found == nil {
		a.mu.Unlock()
		return a.StatusSnapshot(), fmt.Errorf("未找到已保存的路由器记录：%s", targetID)
	}
	found.LastUsedAt = time.Now().Format(time.RFC3339)
	a.savedRouters = UpsertSavedRouter(a.savedRouters, *found)
	creds := PairingCache{
		RouterIP:   found.RouterIP,
		RouterPort: found.RouterPort,
		McpToken:   found.McpToken,
		McpURL:     found.McpURL,
		BusURL:     found.BusURL,
		PairedAt:   found.PairedAt,
		Role:       found.Role,
		CanWrite:   found.CanWrite,
		ExpiresAt:  found.ExpiresAt,
	}
	a.creds = &creds
	a.routerIP = creds.RouterIP
	a.routerPort = creds.RouterPort
	a.pairing = false
	a.pairMessage = ""
	a.busState = BusStateConnecting
	a.busDetail = fmt.Sprintf("正在切换至 %s...", found.Name)
	sPath := a.settingsPath
	cPath := a.cachePath
	settings := a.currentSettingsLocked()
	a.mu.Unlock()

	if strings.TrimSpace(cPath) != "" {
		_ = SavePairingCacheAt(cPath, creds)
	}
	if strings.TrimSpace(sPath) != "" {
		_ = SaveHelperSettingsAt(sPath, settings)
	}

	a.reconcileRoamingProfileForRouterChange(creds.RouterIP)

	a.sentinel.Start(creds, nil)
	a.feed.Start(creds, nil)
	if a.handshakeMgr != nil {
		a.handshakeMgr.Start(creds, nil)
	}
	a.compute.Start(creds, nil)
	a.launchPostConnectSyncTasks()
	a.runAsync(func(ctx context.Context) {
		a.maybeAutoSyncRoamingConfigOnLAN(ctx, true)
	})
	if a.deviceEnv != nil {
		a.deviceEnv.TriggerReport()
	}
	a.requestTrayRefresh()
	return a.StatusSnapshot(), nil
}

func (a *AppController) DeleteSavedRouter(id string) ([]SavedRouterSummary, error) {
	targetID := strings.TrimSpace(id)
	if targetID == "" {
		return a.ListSavedRouters(), fmt.Errorf("请指定要删除的路由器 ID")
	}

	a.mu.Lock()
	activeID := SavedRouterID(a.routerIP, a.routerPort)
	hasCreds := a.creds != nil && strings.TrimSpace(a.creds.McpToken) != ""
	if hasCreds && strings.EqualFold(targetID, activeID) {
		a.mu.Unlock()
		return a.ListSavedRouters(), fmt.Errorf("无法删除当前正在连接的路由器，请先切换到其他路由器")
	}
	next := make([]SavedRouterProfile, 0, len(a.savedRouters))
	removed := false
	for _, r := range a.savedRouters {
		if strings.EqualFold(r.ID, targetID) {
			removed = true
			continue
		}
		next = append(next, r)
	}
	if !removed {
		a.mu.Unlock()
		return a.ListSavedRouters(), fmt.Errorf("未找到路由器记录：%s", targetID)
	}
	a.savedRouters = next
	sPath := a.settingsPath
	settings := a.currentSettingsLocked()
	a.mu.Unlock()

	if strings.TrimSpace(sPath) != "" {
		_ = SaveHelperSettingsAt(sPath, settings)
	}
	return a.ListSavedRouters(), nil
}

func (a *AppController) OpenPanel() {
	a.mu.RLock()
	u := strings.TrimSpace(a.panelURL)
	a.mu.RUnlock()
	if u != "" {
		OpenPanelWindow(strings.TrimRight(u, "/") + "/")
	}
}

func (a *AppController) OpenAIDrawer() {
	a.mu.RLock()
	u := strings.TrimSpace(a.panelURL)
	a.mu.RUnlock()
	if u != "" {
		OpenPanelWindow(strings.TrimRight(u, "/") + "/?open=ai")
	}
}

func (a *AppController) OpenPanelToTab(tab string) {
	a.mu.RLock()
	u := strings.TrimSpace(a.panelURL)
	a.mu.RUnlock()
	if u == "" {
		return
	}
	cleanTab := strings.TrimSpace(tab)
	if cleanTab == "" {
		OpenPanelWindow(strings.TrimRight(u, "/") + "/")
		return
	}
	OpenPanelWindow(strings.TrimRight(u, "/") + "/?tab=" + url.QueryEscape(cleanTab))
}

func (a *AppController) VaultManager() *VaultManager {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.vaultMgr == nil {
		a.vaultMgr = NewVaultManager(a)
	}
	return a.vaultMgr
}

// FormatQuickDiagBalloon produces a concise notification summary for tray quick-diag.
func FormatQuickDiagBalloon(rep FullDiagReport) string {
	statusLabel := "正常"
	switch strings.ToLower(strings.TrimSpace(rep.OverallStatus)) {
	case "err":
		statusLabel = "存在异常"
	case "warn":
		statusLabel = "存在提醒"
	}
	summary := strings.TrimSpace(rep.Summary)
	if summary == "" {
		summary = "全链路体检已完成"
	}
	msg := fmt.Sprintf("体检结论：%s · %s", statusLabel, summary)
	if code := strings.TrimSpace(rep.RouterDiagCode); code != "" {
		msg += " · 诊断码 " + code
	}
	return msg
}

var openRouterAdminURLFn = OpenURLInBrowser

var allowedRouterAdminHashes = map[string]bool{
	"":                    true,
	"#overview":           true,
	"#routes":             true,
	"#plugins":            true,
	"#network":            true,
	"#security":           true,
	"#ai":                 true,
	"#aiservice":          true,
	"#aiservice/overview": true,
	"#aiservice/routing":  true,
	"#aiservice/models":   true,
	"#aiservice/usage":    true,
	"#aiservice/clients":  true,
	"#aiservice/memory":   true,
	"#remote/mesh":        true,
	"#settings":           true,
	"#devices":            true,
}

// SanitizeRouterAdminHash enforces a strict internal allowlist for router WebUI hash deep-links
// so local APIs can never be abused for open redirects or arbitrary path/query injection.
func SanitizeRouterAdminHash(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", true
	}
	if !strings.HasPrefix(s, "#") {
		s = "#" + s
	}
	if strings.ContainsAny(s, " \t\r\n\\@?") || strings.Contains(s, "://") || strings.Contains(s, "//") || strings.Contains(s, "..") {
		return "", false
	}
	if !allowedRouterAdminHashes[s] {
		return "", false
	}
	return s, true
}

// ResolveRouterAdminURL builds a controlled router WebUI URL for admin-only deep-links (ADR-024).
// Returns statusCode 401 when unpaired, 403 when member/read-only, 400 when hash is not allowlisted.
func (a *AppController) ResolveRouterAdminURL(rawHash string) (string, int, error) {
	cleanHash, ok := SanitizeRouterAdminHash(rawHash)
	if !ok {
		return "", http.StatusBadRequest, fmt.Errorf("目标页面地址不在白名单内")
	}
	ip, port, c := a.getRouterConnSnapshot()
	if c == nil || strings.TrimSpace(c.McpToken) == "" {
		return "", http.StatusUnauthorized, fmt.Errorf("尚未配对路由器，请先完成配对")
	}
	if !c.EffectiveCanWrite() {
		return "", http.StatusForbidden, fmt.Errorf(readOnlyForbiddenMsg)
	}
	base := a.activeTunnelEntryForCurrentRouter()
	if base == "" {
		targetIP := strings.TrimSpace(c.RouterIP)
		if targetIP == "" {
			targetIP = ip
		}
		targetPort := c.RouterPort
		if targetPort <= 0 {
			targetPort = port
		}
		base = strings.TrimRight(RouterBaseURL(targetIP, targetPort), "/")
	}
	parsedBase, parseErr := url.Parse(base)
	if parseErr != nil || parsedBase == nil || (parsedBase.Scheme != "http" && parsedBase.Scheme != "https") ||
		parsedBase.User != nil || strings.TrimSpace(parsedBase.Host) == "" ||
		strings.ContainsAny(base, " \t\r\n\\") || parsedBase.RawQuery != "" || parsedBase.Fragment != "" {
		return "", http.StatusBadRequest, fmt.Errorf("路由器后台地址格式无效")
	}
	if cleanHash != "" {
		return base + "/" + cleanHash, http.StatusOK, nil
	}
	return base, http.StatusOK, nil
}

// ValidateExternalBrowserURL strictly validates an http/https URL before passing it to
// ShellExecuteW (OpenURLInBrowser), blocking protocol injection (file://, javascript:,
// ms-settings:, etc.), control characters, userinfo spoofing, and ADR-028 self-loop opens.
func ValidateExternalBrowserURL(rawURL string, selfPanelPort int) (string, error) {
	s := strings.TrimSpace(rawURL)
	if s == "" {
		return "", fmt.Errorf("目标链接不能为空")
	}
	if len(s) > 2048 {
		return "", fmt.Errorf("目标链接过长")
	}
	for _, r := range s {
		if unicode.IsControl(r) || unicode.IsSpace(r) || r == '\\' || r == '"' || r == '\'' {
			return "", fmt.Errorf("目标链接包含非法字符")
		}
	}
	u, err := url.Parse(s)
	if err != nil || u == nil {
		return "", fmt.Errorf("目标链接格式无效")
	}
	scheme := strings.ToLower(strings.TrimSpace(u.Scheme))
	if scheme != "http" && scheme != "https" {
		return "", fmt.Errorf("仅允许打开 http:// 或 https:// 链接")
	}
	if u.Opaque != "" || u.User != nil {
		return "", fmt.Errorf("目标链接格式不受支持")
	}
	host := strings.TrimSpace(u.Hostname())
	if host == "" {
		return "", fmt.Errorf("目标链接缺少有效主机名")
	}
	portNum := 80
	if scheme == "https" {
		portNum = 443
	}
	if p := u.Port(); p != "" {
		n, convErr := strconv.Atoi(p)
		if convErr != nil || n < 1 || n > 65535 {
			return "", fmt.Errorf("目标链接端口无效")
		}
		portNum = n
	}
	// ADR-028: Never reopen the local CairnHelper WebPanel itself in an external browser.
	normHost := strings.TrimSuffix(strings.ToLower(host), ".")
	isLoopbackHost := normHost == "localhost" || strings.HasSuffix(normHost, ".localhost")
	if !isLoopbackHost {
		if parsedIP := net.ParseIP(host); parsedIP != nil && parsedIP.IsLoopback() {
			isLoopbackHost = true
		}
	}
	if isLoopbackHost && ((selfPanelPort > 0 && portNum == selfPanelPort) || portNum == DefaultWebPanelPort) {
		return "", fmt.Errorf("不能通过外部浏览器重复打开本机控制面板")
	}
	return u.String(), nil
}

// ResolveRouterBaseURLForBrowser returns the validated base URL of the paired (or configured) router
// for resolving relative router hashes/paths such as "#overview" or "#routes".
func (a *AppController) ResolveRouterBaseURLForBrowser() (string, int, error) {
	base := a.activeTunnelEntryForCurrentRouter()
	if base == "" {
		ip, port, c := a.getRouterConnSnapshot()
		targetIP := ip
		targetPort := port
		if c != nil && strings.TrimSpace(c.McpToken) != "" {
			if strings.TrimSpace(c.RouterIP) != "" {
				targetIP = strings.TrimSpace(c.RouterIP)
			}
			if c.RouterPort > 0 {
				targetPort = c.RouterPort
			}
		}
		if strings.TrimSpace(targetIP) == "" {
			return "", http.StatusBadRequest, fmt.Errorf("尚未配置有效的路由器地址")
		}
		base = strings.TrimRight(RouterBaseURL(targetIP, targetPort), "/")
	}
	parsedBase, parseErr := url.Parse(base)
	if parseErr != nil || parsedBase == nil || (parsedBase.Scheme != "http" && parsedBase.Scheme != "https") ||
		parsedBase.User != nil || strings.TrimSpace(parsedBase.Host) == "" ||
		strings.ContainsAny(base, " \t\r\n\\") || parsedBase.RawQuery != "" || parsedBase.Fragment != "" {
		return "", http.StatusBadRequest, fmt.Errorf("路由器后台地址格式无效")
	}
	return base, http.StatusOK, nil
}

// ResolveExternalOrRouterURL validates a full http/https URL or resolves a relative router
// hash/path (e.g. "#overview", "#routes", "/#routes") against the current router base URL.
func (a *AppController) ResolveExternalOrRouterURL(rawURL string, selfPanelPort int) (string, int, error) {
	s := strings.TrimSpace(rawURL)
	if s == "" {
		return "", http.StatusBadRequest, fmt.Errorf("目标链接不能为空")
	}
	if len(s) > 2048 {
		return "", http.StatusBadRequest, fmt.Errorf("目标链接过长")
	}
	for _, r := range s {
		if unicode.IsControl(r) || unicode.IsSpace(r) || r == '\\' || r == '"' || r == '\'' {
			return "", http.StatusBadRequest, fmt.Errorf("目标链接包含非法字符")
		}
	}
	if strings.HasPrefix(s, "#") || strings.HasPrefix(s, "/") {
		if strings.HasPrefix(s, "//") || strings.Contains(s, "://") || strings.Contains(s, "..") || strings.Contains(s, "@") {
			return "", http.StatusBadRequest, fmt.Errorf("目标路由路径格式无效")
		}
		base, statusCode, err := a.ResolveRouterBaseURLForBrowser()
		if err != nil {
			return "", statusCode, err
		}
		joined := base + s
		if strings.HasPrefix(s, "#") {
			joined = base + "/" + s
		}
		cleanURL, valErr := ValidateExternalBrowserURL(joined, selfPanelPort)
		if valErr != nil {
			return "", http.StatusBadRequest, valErr
		}
		return cleanURL, http.StatusOK, nil
	}
	cleanURL, valErr := ValidateExternalBrowserURL(s, selfPanelPort)
	if valErr != nil {
		return "", http.StatusBadRequest, valErr
	}
	return cleanURL, http.StatusOK, nil
}

func (a *AppController) OpenRouterAdmin() {
	a.mu.RLock()
	u := RouterBaseURL(a.routerIP, a.routerPort)
	a.mu.RUnlock()
	openRouterAdminURLFn(u)
}

type SilentLanPairResult struct {
	OK              bool            `json:"ok"`
	SilentPaired    bool            `json:"silent_paired"`
	AlreadyPaired   bool            `json:"already_paired,omitempty"`
	NeedsOnboarding bool            `json:"needs_onboarding,omitempty"`
	NeedsApproval   bool            `json:"needs_approval,omitempty"`
	CooldownSkipped bool            `json:"cooldown_skipped,omitempty"`
	RequestID       string          `json:"request_id,omitempty"`
	RouterIP        string          `json:"router_ip,omitempty"`
	Message         string          `json:"message,omitempty"`
	Error           string          `json:"error,omitempty"`
	Status          *StatusSnapshot `json:"status,omitempty"`
}

const silentLanPairCooldownWindow = 5 * time.Minute

// TrySilentLanPair attempts zero-popup local pairing against a discovered RFC1918 LAN CairnOS
// router when the desktop is currently unpaired. It never lowers the router's security boundary:
// it only succeeds immediately if the router already granted local host pre-approval (e.g. after
// in-app password setup or local admin login). If the router requires admin approval or password,
// it smoothly degrades without showing popups and enforces a per-IP cooldown to avoid spamming.
func (a *AppController) TrySilentLanPair(ctx context.Context, targetIP string) SilentLanPairResult {
	cleanIP := strings.TrimSpace(targetIP)
	if !isPrivateLanIPv4(cleanIP) {
		return SilentLanPairResult{
			OK:       false,
			RouterIP: cleanIP,
			Error:    "仅允许对局域网私网地址尝试本地静默配对",
		}
	}

	a.mu.Lock()
	if a.creds != nil && strings.TrimSpace(a.creds.McpToken) != "" {
		a.mu.Unlock()
		snap := a.StatusSnapshot()
		return SilentLanPairResult{
			OK:            true,
			SilentPaired:  false,
			AlreadyPaired: true,
			RouterIP:      cleanIP,
			Status:        &snap,
		}
	}
	if a.silentPairCooldown != nil {
		if last, ok := a.silentPairCooldown[cleanIP]; ok && time.Since(last) < silentLanPairCooldownWindow {
			a.mu.Unlock()
			return SilentLanPairResult{
				OK:              true,
				SilentPaired:    false,
				CooldownSkipped: true,
				RouterIP:        cleanIP,
			}
		}
	}
	if a.silentPairCooldown == nil {
		a.silentPairCooldown = make(map[string]time.Time)
	}
	a.silentPairCooldown[cleanIP] = time.Now()
	port := a.routerPort
	if port <= 0 {
		port = DefaultRouterPort
	}
	cid := a.clientID
	cname := a.clientName
	pairOvr := a.pairClientOvr
	a.mu.Unlock()

	rc := pairOvr
	if rc == nil {
		rc = NewRouterClient(cleanIP, port)
	}

	// Probe /api/session first so uninitialized routers (needs_onboarding=true) are guided to
	// in-app password setup instead of creating a premature pairing request.
	sessURL := rc.baseURL() + "/api/session"
	if sessParsed, _, _, sessErr := rc.doJSON(ctx, http.MethodGet, sessURL, "", nil, 4*time.Second); sessErr == nil && sessParsed != nil {
		inner := nestedPayload(sessParsed)
		needsOnboard, _ := mapBool(inner, "needs_onboarding")
		if !needsOnboard {
			needsOnboard, _ = mapBool(sessParsed, "needs_onboarding")
		}
		if needsOnboard {
			return SilentLanPairResult{
				OK:              true,
				SilentPaired:    false,
				NeedsOnboarding: true,
				RouterIP:        cleanIP,
				Message:         "路由器尚未初始化设密，请先完成管理密码设置",
			}
		}
	}

	reqID, imm, err := rc.CreatePairRequest(ctx, cid, cname)
	if err != nil {
		return SilentLanPairResult{
			OK:           false,
			SilentPaired: false,
			RouterIP:     cleanIP,
			Error:        err.Error(),
		}
	}
	if imm != nil && strings.TrimSpace(imm.McpToken) != "" {
		a.mu.Lock()
		a.routerIP = cleanIP
		a.mu.Unlock()
		a.finishPairing(*imm)
		snap := a.StatusSnapshot()
		return SilentLanPairResult{
			OK:           true,
			SilentPaired: true,
			RouterIP:     cleanIP,
			Message:      "已自动静默完成路由器安全配对",
			Status:       &snap,
		}
	}

	return SilentLanPairResult{
		OK:            true,
		SilentPaired:  false,
		NeedsApproval: true,
		RequestID:     reqID,
		RouterIP:      cleanIP,
		Message:       "路由器需要管理员确认或 8 位配对码完成接入",
	}
}

func (a *AppController) StartWebApprovalPairing(targetIP string) error {
	a.mu.Lock()
	if strings.TrimSpace(targetIP) != "" {
		a.routerIP = strings.TrimSpace(targetIP)
	}
	ip := a.routerIP
	port := a.routerPort
	targetKey := fmt.Sprintf("%s:%d", strings.ToLower(strings.TrimSpace(ip)), port)
	// Reuse existing in-flight or pending pairing request for the same router instead of stacking duplicates.
	if a.pairing && a.pairPendingRouter == targetKey && (a.pairPendingReqID == "" || time.Now().Before(a.pairPendingExpires)) {
		if a.pairPendingReqID != "" {
			a.pairMessage = fmt.Sprintf("已有待审批的连接请求，正在等待管理员批准…（编号 %s）", a.pairPendingReqID)
		} else {
			a.pairMessage = "正在向路由器发起一键配对请求，请勿重复点击..."
		}
		a.mu.Unlock()
		return nil
	}
	if a.pairCancel != nil {
		a.pairCancel()
	}
	a.pairGen++
	myGen := a.pairGen
	a.pairPendingReqID = ""
	a.pairPendingRouter = targetKey
	a.pairPendingExpires = time.Time{}
	if a.bgCtx == nil {
		a.bgCtx, a.bgCancel = context.WithCancel(context.Background())
	}
	ctx, cancel := context.WithCancel(a.bgCtx)
	a.pairCancel = cancel
	a.pairing = true
	a.pairMessage = "正在向路由器发起一键配对请求..."
	cid := a.clientID
	cname := a.clientName
	tray := a.tray
	pairOvr := a.pairClientOvr
	a.mu.Unlock()

	rc := pairOvr
	if rc == nil {
		rc = NewRouterClient(ip, port)
		if a.roamingTunnel != nil {
			if entryURL := strings.TrimSpace(a.roamingTunnel.ActiveUnifiedEntryURL()); entryURL != "" {
				// Only route pairing via active roaming tunnel when targetIP is empty or matches the
				// home router served by that tunnel (never misroute an explicit different targetIP).
				useTunnel := strings.TrimSpace(targetIP) == ""
				if !useTunnel && a.roaming != nil {
					if prof := a.roaming.HomeProfileWithSecret(); prof != nil {
						tIP := strings.TrimSpace(targetIP)
						if strings.EqualFold(tIP, strings.TrimSpace(prof.HomeLANIP)) ||
							(prof.EasyTierRoaming != nil && strings.EqualFold(tIP, strings.TrimSpace(prof.EasyTierRoaming.RouterMeshIP))) {
							useTunnel = true
						}
					}
				}
				if useTunnel {
					rc.BaseURL = entryURL
				}
			}
		}
	}
	reqID, imm, err := rc.CreatePairRequest(ctx, cid, cname)
	if err != nil {
		cancel()
		var isCurrent bool
		a.mu.Lock()
		if a.pairGen == myGen {
			isCurrent = true
			a.pairing = false
			a.pairMessage = err.Error()
			a.pairPendingReqID = ""
			a.pairPendingRouter = ""
			a.pairPendingExpires = time.Time{}
		}
		a.mu.Unlock()
		if isCurrent && tray != nil {
			tray.RequestUpdate(AppNameCN+" · 发起配对失败", err.Error())
		}
		return err
	}
	if imm != nil {
		cancel()
		a.mu.RLock()
		stillCurrent := a.pairGen == myGen && ctx.Err() == nil
		a.mu.RUnlock()
		if stillCurrent {
			a.finishPairing(*imm)
		}
		return nil
	}

	a.mu.Lock()
	if a.pairGen != myGen || ctx.Err() != nil {
		a.mu.Unlock()
		cancel()
		return nil
	}
	a.pairPendingReqID = reqID
	a.pairPendingRouter = targetKey
	a.pairPendingExpires = time.Now().Add(time.Duration(DefaultPairSec) * time.Second)
	a.pairMessage = fmt.Sprintf("已发送接入申请，等待管理员批准…（编号 %s）", reqID)
	a.mu.Unlock()

	if tray != nil {
		tray.RequestUpdate(AppNameCN+" · 等待管理员批准", fmt.Sprintf("已向路由器 (%s) 发送接入申请，等待管理员批准。", RouterBaseURL(ip, port)))
	}

	if !a.runAsync(func(_ context.Context) {
		defer cancel()
		creds, waitErr := rc.WaitWebApproval(ctx, reqID, 2*time.Second, time.Duration(DefaultPairSec)*time.Second, func(id, st string) {
			var isCurrent bool
			a.mu.Lock()
			if a.pairGen == myGen && a.pairPendingReqID == reqID {
				isCurrent = true
				a.pairMessage = fmt.Sprintf("已发送接入申请，等待管理员批准…（编号 %s）", id)
			}
			a.mu.Unlock()
			if isCurrent && tray != nil {
				tray.RequestUpdate("", "")
			}
		})
		if waitErr != nil {
			var isCurrent bool
			a.mu.Lock()
			if a.pairGen == myGen && a.pairPendingReqID == reqID {
				isCurrent = true
				a.pairing = false
				a.pairMessage = waitErr.Error()
				a.pairPendingReqID = ""
				a.pairPendingRouter = ""
				a.pairPendingExpires = time.Time{}
			}
			a.mu.Unlock()
			if isCurrent && tray != nil {
				tray.RequestUpdate(AppNameCN+" · 配对未完成", waitErr.Error())
			}
			return
		}
		a.mu.RLock()
		stillCurrent := a.pairGen == myGen && ctx.Err() == nil
		a.mu.RUnlock()
		if !stillCurrent {
			return
		}
		a.finishPairing(creds)
	}) {
		cancel()
		a.mu.Lock()
		if a.pairGen == myGen && a.pairPendingReqID == reqID {
			a.pairing = false
			a.pairPendingReqID = ""
			a.pairPendingRouter = ""
			a.pairPendingExpires = time.Time{}
		}
		a.mu.Unlock()
	}

	return nil
}

// PairWithRouterPassword performs an instant 1-second LAN pairing by authenticating with the
// router's admin password in memory (never persisted or logged) and approving the pairing request.
func (a *AppController) PairWithRouterPassword(ctx context.Context, targetIP, passcode string) (StatusSnapshot, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if strings.TrimSpace(passcode) == "" {
		return a.StatusSnapshot(), errors.New("请输入路由器管理密码")
	}

	a.mu.RLock()
	ip := strings.TrimSpace(targetIP)
	if ip == "" {
		ip = strings.TrimSpace(a.routerIP)
	}
	port := a.routerPort
	if port <= 0 {
		port = DefaultRouterPort
	}
	pairOvr := a.pairClientOvr
	cid := a.clientID
	cname := a.clientName
	existingReqID := ""
	targetKey := fmt.Sprintf("%s:%d", strings.ToLower(ip), port)
	if a.pairing && a.pairPendingRouter == targetKey && a.pairPendingReqID != "" && time.Now().Before(a.pairPendingExpires) {
		existingReqID = a.pairPendingReqID
	}
	a.mu.RUnlock()

	cleanIP := ip
	if pairOvr == nil {
		var vErr error
		cleanIP, vErr = validateRFC1918IP(ip)
		if vErr != nil {
			return a.StatusSnapshot(), fmt.Errorf("路由器地址不合法（仅允许局域网私网 IP）: %v", vErr)
		}
	}

	rc := pairOvr
	if rc == nil {
		rc = NewRouterClient(cleanIP, port)
	}

	creds, err := rc.PairWithAdminPasscode(ctx, existingReqID, cid, cname, passcode)
	if err != nil {
		return a.StatusSnapshot(), err
	}

	a.mu.Lock()
	if a.pairCancel != nil {
		a.pairCancel()
		a.pairCancel = nil
	}
	a.pairGen++
	a.pairing = false
	a.pairPendingReqID = ""
	a.pairPendingRouter = ""
	a.pairPendingExpires = time.Time{}
	if cleanIP != "" {
		a.routerIP = cleanIP
	}
	a.mu.Unlock()

	a.finishPairing(creds)
	return a.StatusSnapshot(), nil
}

func (a *AppController) ClaimPairCode(targetIP, code string) (StatusSnapshot, error) {
	return a.ClaimPairCodeContext(context.Background(), targetIP, code)
}

func (a *AppController) ClaimPairCodeContext(ctx context.Context, targetIP, code string) (StatusSnapshot, error) {
	snap, _, err := a.claimPairCodeInternal(ctx, targetIP, code)
	return snap, err
}

func (a *AppController) claimPairCodeInternal(ctx context.Context, targetIP, code string) (StatusSnapshot, bool, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if _, err := NormalizePairCode(code); err != nil {
		return a.StatusSnapshot(), false, err
	}

	explicitTargetIP := strings.TrimSpace(targetIP)
	tunnelEntry := ""
	if a.roamingTunnel != nil {
		tunnelEntry = strings.TrimSpace(a.roamingTunnel.ActiveUnifiedEntryURL())
	}

	var roamingProf *RoamingHomeProfile
	if a.roaming != nil {
		roamingProf = a.roaming.HomeProfileWithSecret()
	}
	onCairnLAN := a.isOnCairnLAN()

	// Only allow reusing the active roaming tunnel when targetIP is empty or matches the
	// roaming profile's HomeLANIP. If the user explicitly targets a different router IP,
	// never silently fall back to the old router's tunnel.
	canUseTunnel := tunnelEntry != ""
	if explicitTargetIP != "" {
		if roamingProf == nil || strings.TrimSpace(roamingProf.HomeLANIP) == "" ||
			!strings.EqualFold(explicitTargetIP, strings.TrimSpace(roamingProf.HomeLANIP)) {
			canUseTunnel = false
		}
	}

	a.mu.Lock()
	if explicitTargetIP != "" {
		a.routerIP = explicitTargetIP
	} else if canUseTunnel && roamingProf != nil && strings.TrimSpace(roamingProf.HomeLANIP) != "" {
		a.routerIP = strings.TrimSpace(roamingProf.HomeLANIP)
		if roamingProf.HomeRouterPort > 0 && roamingProf.HomeRouterPort <= 65535 {
			a.routerPort = roamingProf.HomeRouterPort
		}
	}
	ip := a.routerIP
	port := a.routerPort
	cid := a.clientID
	cname := a.clientName
	pairOvr := a.pairClientOvr
	a.pairing = true
	if canUseTunnel && !onCairnLAN {
		a.pairMessage = "正在通过已连通的异地隧道校验 8 位配对码..."
	} else {
		a.pairMessage = "正在校验 8 位配对码..."
	}
	a.mu.Unlock()

	var (
		rc        *RouterClient
		viaTunnel bool
	)
	if pairOvr != nil {
		rc = pairOvr
	} else if canUseTunnel {
		// Preserve LAN-first priority when the host is on the Cairn LAN;
		// otherwise directly reuse the active local roaming proxy tunnel.
		if onCairnLAN {
			lanRC := NewRouterClient(ip, port)
			probeCtx, probeCancel := context.WithTimeout(ctx, 1500*time.Millisecond)
			probe := lanRC.ProbeSessionWithTimeout(probeCtx, 1500*time.Millisecond)
			probeCancel()
			if probe.Reachable {
				rc = lanRC
			}
		}
		if rc == nil {
			rc = NewRouterClient(ip, port)
			rc.BaseURL = tunnelEntry
			viaTunnel = true
		}
	} else {
		rc = NewRouterClient(ip, port)
	}

	creds, err := rc.ClaimPairCode(ctx, code, cid, cname)
	if err != nil {
		a.mu.Lock()
		a.pairing = false
		a.pairMessage = err.Error()
		a.mu.Unlock()
		return a.StatusSnapshot(), viaTunnel, err
	}
	if viaTunnel {
		creds.RouterIP = ip
		creds.RouterPort = port
		cleanEntry := strings.TrimRight(tunnelEntry, "/")
		creds.McpURL = cleanEntry + DefaultMcpPath
		creds.BusURL = cleanEntry + "/api/ai-butler/bus"
	}
	a.finishPairing(creds)
	return a.StatusSnapshot(), viaTunnel, nil
}

func (a *AppController) finishPairing(creds PairingCache) {
	_ = SavePairingCacheAt(a.cachePath, creds)
	a.mu.RLock()
	syncFn := a.syncMcpClientsFn
	a.mu.RUnlock()
	var syncResults []McpClientSyncResult
	if syncFn != nil {
		syncResults = syncFn(creds.McpURL, creds.McpToken, DefaultServerName)
	} else {
		syncResults = SyncAllDetectedClients(creds.McpURL, creds.McpToken, DefaultServerName)
	}

	a.mu.Lock()
	a.creds = &creds
	a.routerIP = creds.RouterIP
	a.routerPort = creds.RouterPort
	a.pairing = false
	a.pairMessage = ""
	a.pairPendingReqID = ""
	a.pairPendingRouter = ""
	a.pairPendingExpires = time.Time{}
	a.busState = BusStateConnecting
	a.busDetail = fmt.Sprintf("正在连接路由器 (%s)...", creds.RouterIP)
	a.lastSync = syncResults
	a.savedRouters = UpsertSavedRouter(a.savedRouters, SavedRouterProfile{
		RouterIP:   creds.RouterIP,
		RouterPort: creds.RouterPort,
		McpToken:   creds.McpToken,
		McpURL:     creds.McpURL,
		BusURL:     creds.BusURL,
		PairedAt:   creds.PairedAt,
		LastUsedAt: time.Now().Format(time.RFC3339),
		Role:       creds.Role,
		CanWrite:   creds.CanWrite,
		ExpiresAt:  creds.ExpiresAt,
	})
	sPath := a.settingsPath
	settings := a.currentSettingsLocked()
	tray := a.tray
	a.mu.Unlock()

	if strings.TrimSpace(sPath) != "" {
		_ = SaveHelperSettingsAt(sPath, settings)
	}

	_ = a.maybeAutoEnableComputeShareAfterPairing()

	a.reconcileRoamingProfileForRouterChange(creds.RouterIP)

	a.sentinel.Start(creds, nil)
	a.feed.Start(creds, nil)
	if a.handshakeMgr != nil {
		a.handshakeMgr.Start(creds, nil)
	}
	a.compute.Start(creds, nil)
	a.launchPostConnectSyncTasks()
	a.runAsync(func(ctx context.Context) {
		a.maybeAutoSyncRoamingConfigOnLAN(ctx, true)
	})

	if tray != nil {
		updatedCnt := 0
		for _, r := range syncResults {
			if r.Applied {
				updatedCnt++
			}
		}
		tray.RequestUpdate(
			AppNameCN+" · 连接成功",
			fmt.Sprintf("已配对路由器（%s），自动同步 %d 个本机 AI 客户端 MCP。", creds.RouterIP, updatedCnt),
		)
	}
}

func (a *AppController) SyncMcpNow() ([]McpClientSyncResult, error) {
	a.mu.RLock()
	creds := a.creds
	tray := a.tray
	a.mu.RUnlock()

	if creds == nil || strings.TrimSpace(creds.McpToken) == "" {
		return nil, fmt.Errorf("尚未配对路由器，请先点击「一键连接路由器」或输入 8 位配对码")
	}
	results := SyncAllDetectedClients(creds.McpURL, creds.McpToken, DefaultServerName)
	a.mu.Lock()
	a.lastSync = results
	a.mu.Unlock()

	updatedCnt := 0
	for _, r := range results {
		if r.Applied {
			updatedCnt++
		}
	}
	if tray != nil {
		tray.RequestUpdate(AppNameCN+" · MCP 同步完成", fmt.Sprintf("已安全同步 %d 个已安装的 AI 客户端（原有配置已自动备份）。", updatedCnt))
	}
	return results, nil
}

func (a *AppController) McpSnippet() (string, string, error) {
	a.mu.RLock()
	creds := a.creds
	a.mu.RUnlock()

	if creds == nil || strings.TrimSpace(creds.McpToken) == "" {
		return "", "", fmt.Errorf("尚未配对路由器，请先点击「一键连接路由器」或输入 8 位配对码")
	}
	fullURL := BuildMcpURLWithToken(creds.McpURL, creds.McpToken, false)
	snippetJSON := BuildStandardMcpJSON(DefaultServerName, creds.McpURL, creds.McpToken)
	return fullURL, snippetJSON, nil
}

func (a *AppController) ToggleAutoStart() (bool, error) {
	cur, err := IsAutoStartEnabled()
	if err != nil {
		return false, err
	}
	next := !cur
	if err := SetAutoStart(next); err != nil {
		return cur, err
	}
	a.mu.RLock()
	tray := a.tray
	a.mu.RUnlock()
	if tray != nil {
		msg := "已开启开机自动启动。"
		if !next {
			msg = "已关闭开机自动启动。"
		}
		tray.RequestUpdate(AppNameCN, msg)
	}
	return next, nil
}

func (a *AppController) GetTargetRegion() string {
	a.mu.RLock()
	r := a.targetRegion
	a.mu.RUnlock()
	if norm, err := NormalizeTargetRegion(r); err == nil {
		return norm
	}
	return DefaultTargetRegion
}

func (a *AppController) SetTargetRegion(raw string) (string, error) {
	norm, err := NormalizeTargetRegion(raw)
	if err != nil {
		return "", err
	}
	a.mu.Lock()
	a.targetRegion = norm
	sPath := a.settingsPath
	settings := a.currentSettingsLocked()
	a.mu.Unlock()

	if strings.TrimSpace(sPath) != "" {
		_ = SaveHelperSettingsAt(sPath, settings)
	}
	return norm, nil
}

func (a *AppController) IsNotificationsMuted() bool {
	a.mu.RLock()
	m := a.muteNotif
	a.mu.RUnlock()
	return m
}

func (a *AppController) SetNotificationsMuted(muted bool) bool {
	a.mu.Lock()
	a.muteNotif = muted
	sPath := a.settingsPath
	settings := a.currentSettingsLocked()
	tray := a.tray
	a.mu.Unlock()

	if strings.TrimSpace(sPath) != "" {
		_ = SaveHelperSettingsAt(sPath, settings)
	}
	if tray != nil {
		tray.RequestUpdate("", "")
	}
	return muted
}

func (a *AppController) GetComputeConfig() (bool, string) {
	a.mu.RLock()
	auth := a.computeAuth
	pref := a.preferredEngine
	a.mu.RUnlock()
	return auth, NormalizePreferredComputeEngine(pref)
}

func (a *AppController) GetComputeShareScope() string {
	a.mu.RLock()
	scope := a.computeShareScope
	auth := a.computeAuth
	a.mu.RUnlock()
	return NormalizeComputeShareScope(scope, auth)
}

func (a *AppController) SetComputeConfig(ctx context.Context, authorized *bool, preferredEngine *string) ComputeBridgeStatus {
	return a.SetComputeConfigWithScope(ctx, authorized, preferredEngine, nil)
}

func (a *AppController) SetComputeConfigWithScope(ctx context.Context, authorized *bool, preferredEngine *string, shareScope *string) ComputeBridgeStatus {
	a.mu.Lock()
	masterChanged := false
	if authorized != nil {
		a.computeAuth = *authorized
		a.computeGwEnabled = *authorized
		a.computeShareUserToggled = true
		masterChanged = true
		if *authorized && strings.TrimSpace(a.computeGwToken) == "" {
			a.computeGwToken = GenerateComputeGatewayToken()
		}
	}
	if preferredEngine != nil {
		a.preferredEngine = NormalizePreferredComputeEngine(*preferredEngine)
	}
	if shareScope != nil {
		a.computeShareScope = NormalizeComputeShareScope(*shareScope, a.computeAuth)
	}
	sPath := a.settingsPath
	settings := a.currentSettingsLocked()
	gwCfg := ComputeGatewayConfig{
		Enabled:      a.computeGwEnabled,
		Port:         a.computeGwPort,
		Token:        a.computeGwToken,
		DisableTools: a.computeGwDisableTools,
		SessionCache: a.computeGwSessionCache,
	}
	var creds *PairingCache
	if a.creds != nil {
		cp := *a.creds
		creds = &cp
	}
	a.mu.Unlock()

	if strings.TrimSpace(sPath) != "" {
		_ = SaveHelperSettingsAt(sPath, settings)
	}
	if masterChanged {
		_ = a.applyComputeGatewayIfActive(gwCfg)
		a.syncKeepAwake()
	}
	if creds != nil && strings.TrimSpace(creds.McpToken) != "" {
		_ = a.compute.SendHeartbeatOnce(ctx, *creds, nil)
	}
	a.compute.NotifyConfigChanged()
	return a.compute.Status(ctx, false)
}

func (a *AppController) GetComputeStatus(ctx context.Context, rescan bool) ComputeBridgeStatus {
	return a.compute.Status(ctx, rescan)
}

func (a *AppController) RunComputeSelfTest(ctx context.Context, engineOverride string) (ComputeJobResult, ComputeBridgeStatus) {
	return a.compute.RunSelfTest(ctx, engineOverride)
}

func (a *AppController) applyComputeGatewayIfActive(cfg ComputeGatewayConfig) error {
	if a.computeGateway == nil {
		return nil
	}
	a.mu.RLock()
	stopping := a.shuttingDown
	a.mu.RUnlock()
	if stopping {
		return nil
	}
	return a.computeGateway.ApplyConfig(cfg)
}

func (a *AppController) syncKeepAwake() {
	a.mu.RLock()
	shouldAwake := !a.shuttingDown && a.computeGwEnabled && a.computeGwKeepAwake
	guard := a.keepAwake
	a.mu.RUnlock()
	if guard != nil {
		_ = guard.SetActive(shouldAwake)
	}
}

func (a *AppController) GetComputeGatewayStatus(ctx context.Context) ComputeGatewayStatus {
	st := a.computeGateway.Status(ctx)
	a.mu.RLock()
	userToggled := a.computeShareUserToggled
	keepAwake := a.computeGwKeepAwake
	guard := a.keepAwake
	a.mu.RUnlock()
	st.AutoEnabled = st.Enabled && !userToggled
	st.KeepAwake = keepAwake
	if guard != nil {
		st.KeepAwakeActive = guard.Active()
	}
	return st
}

// maybeAutoEnableComputeShareAfterPairing automatically enables local AI compute sharing
// (router authorization + LAN/Mesh OpenAI gateway on default port 18787 in pure-chat mode
// with --resume session cache) after pairing succeeds, when:
//   - the user has never manually toggled the master switch (computeShareUserToggled == false),
//   - compute sharing is not already enabled, and
//   - at least one local AI engine is detected as Ready.
//
// It intentionally keeps computeShareUserToggled == false so the panel can display a white-box
// notice that sharing was auto-enabled after pairing and can be turned off anytime. Once the
// user manually toggles the switch off, computeShareUserToggled becomes true and future
// pairings/restarts will never re-enable it.
func (a *AppController) launchPostConnectSyncTasks() {
	a.runAsync(func(ctx context.Context) { a.syncProcessCatalogWithContext(ctx) })
	a.runAsync(func(ctx context.Context) {
		if a.workspaces != nil {
			a.workspaces.FetchRouterSlots(ctx)
		}
	})
	a.runAsync(func(ctx context.Context) {
		if a.procTel != nil {
			_ = a.procTel.SyncOnce(ctx, true)
		}
	})
	a.runAsync(func(ctx context.Context) {
		if a.roaming != nil {
			st := a.roaming.CheckOnce(ctx)
			if st.State == RoamingStateAtHomeLAN {
				a.maybeAutoSyncRoamingConfigOnLAN(ctx, false)
			}
		}
	})
}

const defaultRoamingAutoSyncCooldown = 10 * time.Minute

// maybeAutoSyncRoamingConfigOnLAN silently pulls EasyTier roaming parameters from the paired
// router over direct LAN so LAN -> cellular/off-LAN roaming works zero-touch without requiring
// the user to click "一键同步配置" first. Rate-limited per router (default 10m) unless force=true
// or the router changed, and never overwrites valid persisted config on empty/error responses.
func (a *AppController) maybeAutoSyncRoamingConfigOnLAN(ctx context.Context, force bool) bool {
	if a.roaming == nil {
		return false
	}
	a.mu.RLock()
	shuttingDown := a.shuttingDown
	a.mu.RUnlock()
	if shuttingDown {
		return false
	}
	ip, port, creds := a.getRouterConnSnapshot()
	if creds == nil || strings.TrimSpace(creds.McpToken) == "" {
		return false
	}
	routerKey := fmt.Sprintf("%s:%d", strings.ToLower(strings.TrimSpace(ip)), port)

	now := time.Now()
	a.roamingAutoSyncMu.Lock()
	if a.roamingAutoSyncInFlight {
		if force {
			a.roamingAutoSyncPendingForce = true
		}
		a.roamingAutoSyncMu.Unlock()
		return false
	}
	cooldown := a.roamingAutoSyncCooldown
	if cooldown <= 0 {
		cooldown = defaultRoamingAutoSyncCooldown
	}
	needSync := force || routerKey != a.roamingAutoSyncLastRouter ||
		a.roamingAutoSyncLastAt.IsZero() || now.Sub(a.roamingAutoSyncLastAt) >= cooldown
	if !needSync {
		a.roamingAutoSyncMu.Unlock()
		return false
	}
	a.roamingAutoSyncInFlight = true
	a.roamingAutoSyncMu.Unlock()

	if ctx == nil {
		ctx = context.Background()
	}

	succeeded := false
	for {
		syncCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
		_, err := a.roaming.SyncEasyTierConfigFromRouter(syncCtx)
		cancel()

		a.roamingAutoSyncMu.Lock()
		a.roamingAutoSyncLastAt = time.Now()
		a.roamingAutoSyncLastRouter = routerKey
		reRunForce := a.roamingAutoSyncPendingForce
		a.roamingAutoSyncPendingForce = false
		if !reRunForce {
			a.roamingAutoSyncInFlight = false
		}
		a.roamingAutoSyncMu.Unlock()

		if err == nil {
			succeeded = true
			a.mu.RLock()
			isShuttingDown := a.shuttingDown
			a.mu.RUnlock()
			if !isShuttingDown && ctx.Err() == nil {
				if a.roamingTunnel != nil {
					a.roamingTunnel.SetRouterDataPlaneDown("")
					st := a.roaming.Status()
					a.roamingTunnel.OnRoamingStateChanged(st, a.roaming.HomeProfileWithSecret())
				}
				a.requestTrayRefresh()
			}
		} else {
			var syncErr *RoamingSyncError
			if errors.As(err, &syncErr) {
				if syncErr.Code == "ROUTER_MESH_DAEMON_DOWN" {
					if a.roamingTunnel != nil {
						a.roamingTunnel.SetRouterDataPlaneDown(syncErr.Message)
					}
					a.requestTrayRefresh()
				} else if syncErr.Code == "ROUTER_MESH_NOT_ENABLED" {
					if a.roamingTunnel != nil {
						a.roamingTunnel.SetRouterDataPlaneDown("")
					}
					a.requestTrayRefresh()
				}
			}
		}

		if !reRunForce {
			break
		}
		a.mu.RLock()
		isShuttingDown := a.shuttingDown
		a.mu.RUnlock()
		if isShuttingDown || ctx.Err() != nil {
			a.roamingAutoSyncMu.Lock()
			a.roamingAutoSyncInFlight = false
			a.roamingAutoSyncMu.Unlock()
			break
		}
		ip, port, creds = a.getRouterConnSnapshot()
		if creds == nil || strings.TrimSpace(creds.McpToken) == "" {
			a.roamingAutoSyncMu.Lock()
			a.roamingAutoSyncInFlight = false
			a.roamingAutoSyncMu.Unlock()
			break
		}
		routerKey = fmt.Sprintf("%s:%d", strings.ToLower(strings.TrimSpace(ip)), port)
	}
	return succeeded
}

func (a *AppController) maybeAutoEnableComputeShareAfterPairing() bool {
	return a.maybeAutoEnableComputeShareWithContext(context.Background())
}

func (a *AppController) maybeAutoEnableComputeShareWithContext(parentCtx context.Context) bool {
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	a.mu.RLock()
	if a.shuttingDown || a.computeShareUserToggled || a.computeAuth || a.computeGwEnabled {
		a.mu.RUnlock()
		return false
	}
	a.mu.RUnlock()

	if parentCtx.Err() != nil {
		return false
	}
	scanCtx, cancel := context.WithTimeout(parentCtx, 6*time.Second)
	engines := a.compute.RefreshEngines(scanCtx)
	cancel()
	if parentCtx.Err() != nil {
		return false
	}

	hasReady := false
	for _, eng := range engines {
		if eng.Ready {
			hasReady = true
			break
		}
	}
	if !hasReady {
		return false
	}

	a.mu.Lock()
	if a.shuttingDown || a.computeShareUserToggled || a.computeAuth || a.computeGwEnabled {
		a.mu.Unlock()
		return false
	}
	a.computeAuth = true
	a.computeGwEnabled = true
	a.computeGwPort = NormalizeComputeGatewayPort(a.computeGwPort)
	if strings.TrimSpace(a.computeGwToken) == "" {
		a.computeGwToken = GenerateComputeGatewayToken()
	}
	sPath := a.settingsPath
	settings := a.currentSettingsLocked()
	gwCfg := ComputeGatewayConfig{
		Enabled:      a.computeGwEnabled,
		Port:         a.computeGwPort,
		Token:        a.computeGwToken,
		DisableTools: a.computeGwDisableTools,
		SessionCache: a.computeGwSessionCache,
	}
	var creds *PairingCache
	if a.creds != nil {
		cp := *a.creds
		creds = &cp
	}
	a.mu.Unlock()

	if strings.TrimSpace(sPath) != "" {
		_ = SaveHelperSettingsAt(sPath, settings)
	}
	_ = a.applyComputeGatewayIfActive(gwCfg)
	a.syncKeepAwake()
	if creds != nil && strings.TrimSpace(creds.McpToken) != "" {
		c := *creds
		a.runAsync(func(bgCtx context.Context) {
			hbCtx, hbCancel := context.WithTimeout(bgCtx, 6*time.Second)
			defer hbCancel()
			_ = a.compute.SendHeartbeatOnce(hbCtx, c, nil)
		})
	}
	a.compute.NotifyConfigChanged()
	return true
}

func (a *AppController) triggerComputeHeartbeatAsync() {
	a.mu.RLock()
	var creds *PairingCache
	if a.creds != nil {
		cp := *a.creds
		creds = &cp
	}
	a.mu.RUnlock()
	if creds == nil || strings.TrimSpace(creds.McpToken) == "" {
		return
	}
	hbCtx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	_ = a.compute.SendHeartbeatOnce(hbCtx, *creds, nil)
}

func (a *AppController) SetComputeGatewayConfig(ctx context.Context, enabled *bool, port *int, disableTools *bool, sessionCache *bool, keepAwake *bool) (ComputeGatewayStatus, error) {
	a.mu.Lock()
	if enabled != nil {
		a.computeGwEnabled = *enabled
		a.computeAuth = *enabled
		a.computeShareUserToggled = true
	}
	if port != nil {
		if *port < 1 || *port > 65535 {
			a.mu.Unlock()
			return a.computeGateway.Status(ctx), fmt.Errorf("端口必须在 1 ~ 65535 之间")
		}
		a.computeGwPort = *port
	}
	if disableTools != nil {
		a.computeGwDisableTools = *disableTools
	}
	if sessionCache != nil {
		a.computeGwSessionCache = *sessionCache
	}
	if keepAwake != nil {
		a.computeGwKeepAwake = *keepAwake
	}
	if strings.TrimSpace(a.computeGwToken) == "" {
		a.computeGwToken = GenerateComputeGatewayToken()
	}
	sPath := a.settingsPath
	settings := a.currentSettingsLocked()
	gwCfg := a.buildComputeGatewayConfigLocked(a.computeGwEnabled)
	var creds *PairingCache
	if a.creds != nil {
		cp := *a.creds
		creds = &cp
	}
	a.mu.Unlock()

	if strings.TrimSpace(sPath) != "" {
		_ = SaveHelperSettingsAt(sPath, settings)
	}
	applyErr := a.applyComputeGatewayIfActive(gwCfg)
	a.syncKeepAwake()
	if creds != nil && strings.TrimSpace(creds.McpToken) != "" {
		c := *creds
		a.runAsync(func(bgCtx context.Context) {
			hbCtx, cancel := context.WithTimeout(bgCtx, 6*time.Second)
			defer cancel()
			_ = a.compute.SendHeartbeatOnce(hbCtx, c, nil)
		})
	}
	a.compute.NotifyConfigChanged()
	return a.GetComputeGatewayStatus(ctx), applyErr
}

func (a *AppController) ResetComputeGatewayToken(ctx context.Context) (ComputeGatewayStatus, error) {
	a.mu.Lock()
	a.computeGwToken = GenerateComputeGatewayToken()
	sPath := a.settingsPath
	settings := a.currentSettingsLocked()
	gwCfg := a.buildComputeGatewayConfigLocked(a.computeGwEnabled)
	var creds *PairingCache
	if a.creds != nil {
		cp := *a.creds
		creds = &cp
	}
	a.mu.Unlock()

	if strings.TrimSpace(sPath) != "" {
		_ = SaveHelperSettingsAt(sPath, settings)
	}
	applyErr := a.applyComputeGatewayIfActive(gwCfg)
	if creds != nil && strings.TrimSpace(creds.McpToken) != "" {
		c := *creds
		a.runAsync(func(bgCtx context.Context) {
			hbCtx, cancel := context.WithTimeout(bgCtx, 6*time.Second)
			defer cancel()
			_ = a.compute.SendHeartbeatOnce(hbCtx, c, nil)
		})
	}
	return a.GetComputeGatewayStatus(ctx), applyErr
}

func (a *AppController) IsPreflightGuardEnabled() bool {
	a.mu.RLock()
	on := a.preflightEnabled
	a.mu.RUnlock()
	return on
}

func (a *AppController) SetPreflightGuardEnabled(enabled bool) PreflightGuardStatus {
	a.mu.Lock()
	a.preflightEnabled = enabled
	sPath := a.settingsPath
	settings := a.currentSettingsLocked()
	a.mu.Unlock()

	if strings.TrimSpace(sPath) != "" {
		_ = SaveHelperSettingsAt(sPath, settings)
	}
	return a.preflight.Status()
}

func (a *AppController) GetPreflightStatus() PreflightGuardStatus {
	return a.preflight.Status()
}

func (a *AppController) RunPreflightCheckNow(ctx context.Context, appName string) (PreflightCheckResult, PreflightGuardStatus) {
	res := a.preflight.RunCheck(ctx, appName, "manual")
	return res, a.preflight.Status()
}

func (a *AppController) DismissPreflightAlert() PreflightGuardStatus {
	a.preflight.DismissActiveAlert()
	return a.preflight.Status()
}

func (a *AppController) GetWorkspaceStatus(ctx context.Context, refreshSlots bool) WorkspaceManagerStatus {
	return a.workspaces.Status(ctx, refreshSlots)
}

func (a *AppController) SaveWorkspace(ctx context.Context, ws WorkspaceProfile) (WorkspaceProfile, WorkspaceManagerStatus, error) {
	saved, err := a.workspaces.UpsertWorkspace(ws)
	return saved, a.workspaces.Status(ctx, false), err
}

func (a *AppController) DeleteWorkspace(ctx context.Context, id string) (WorkspaceManagerStatus, error) {
	err := a.workspaces.DeleteWorkspace(id)
	return a.workspaces.Status(ctx, false), err
}

func (a *AppController) LaunchWorkspace(ctx context.Context, id string) (WorkspaceItemStatus, WorkspaceManagerStatus, error) {
	item, err := a.workspaces.LaunchWorkspace(id)
	return item, a.workspaces.Status(ctx, false), err
}

func (a *AppController) IsProcessTelemetryEnabled() bool {
	a.mu.RLock()
	on := a.procTelEnabled
	a.mu.RUnlock()
	return on
}

func (a *AppController) SetProcessTelemetryEnabled(ctx context.Context, enabled bool) ProcessTelemetryStatus {
	a.mu.Lock()
	a.procTelEnabled = enabled
	sPath := a.settingsPath
	settings := a.currentSettingsLocked()
	a.mu.Unlock()

	if strings.TrimSpace(sPath) != "" {
		_ = SaveHelperSettingsAt(sPath, settings)
	}
	if enabled {
		_ = a.procTel.SyncOnce(ctx, true)
	}
	return a.procTel.Status(ctx, false)
}

func (a *AppController) GetProcessTelemetryStatus(ctx context.Context, refresh bool) ProcessTelemetryStatus {
	return a.procTel.Status(ctx, refresh)
}

func (a *AppController) IsAutoPurityPatrolEnabled() bool {
	a.mu.RLock()
	on := a.autoPurityPatrol
	a.mu.RUnlock()
	return on
}

func (a *AppController) SetAutoPurityPatrolEnabled(enabled bool) SlotPurityStatus {
	a.mu.Lock()
	a.autoPurityPatrol = enabled
	sPath := a.settingsPath
	settings := a.currentSettingsLocked()
	a.mu.Unlock()

	if strings.TrimSpace(sPath) != "" {
		_ = SaveHelperSettingsAt(sPath, settings)
	}
	return a.purity.Status()
}

func (a *AppController) GetSlotPurityStatus() SlotPurityStatus {
	return a.purity.Status()
}

func (a *AppController) RunSlotPurityCheck(ctx context.Context) (SlotPurityStatus, error) {
	return a.purity.RunPurityCheck(ctx)
}

func (a *AppController) SubmitQuartetL7Signal(ctx context.Context, in QuartetL7SignalInput) (QuartetL7SignalRecord, error) {
	return a.purity.HandleQuartetL7Signal(ctx, in)
}

func (a *AppController) GetRoamingStatus(ctx context.Context, refresh bool) RoamingStatus {
	var st RoamingStatus
	if refresh {
		st = a.roaming.CheckOnce(ctx)
	} else {
		st = a.roaming.Status()
	}
	if st.State == RoamingStateAtHomeLAN {
		st.LinkMode = "direct_lan"
		st.LinkLatencyMs = st.LatencyMs
	} else if st.State == RoamingStateRoamingTunnelHome && a.roamingTunnel != nil {
		ts := a.roamingTunnel.Status()
		st.LinkMode = ts.LinkMode
		if ts.LinkLatencyMs > 0 {
			st.LinkLatencyMs = ts.LinkLatencyMs
		} else {
			st.LinkLatencyMs = st.LatencyMs
		}
	}
	return st
}

// RebindHomeRouter re-fetches /api/ai-butler/roaming-profile from the currently connected Cairn router,
// updates the bound home_profile (gateway_id / gateway_mac), and immediately runs a fresh LAN verification
// so ROAMING_FAIL_CLOSED clears right away.
func (a *AppController) RebindHomeRouter(ctx context.Context) (RoamingStatus, error) {
	if a.roaming == nil {
		return RoamingStatus{}, fmt.Errorf("随身 AI 护航模块未初始化")
	}
	if err := a.roaming.RebindHomeProfile(ctx); err != nil {
		return a.GetRoamingStatus(ctx, false), err
	}
	st := a.GetRoamingStatus(ctx, true)
	a.requestTrayRefresh()
	return st, nil
}

// SyncRoamingConfigFromRouter pulls EasyTier roaming configuration directly from the paired
// router's /api/ai-butler/roaming-profile endpoint, saves it securely (0600), enables
// RoamingAutoTunnelEnabled by default, and refreshes roaming/tunnel status.
func (a *AppController) SyncRoamingConfigFromRouter(ctx context.Context) (*SyncEasyTierConfigResult, RoamingStatus, RoamingTunnelStatus, error) {
	if a.roaming == nil {
		return nil, RoamingStatus{}, RoamingTunnelStatus{}, fmt.Errorf("随身 AI 护航模块未初始化")
	}
	res, err := a.roaming.SyncEasyTierConfigFromRouter(ctx)
	if err != nil {
		var syncErr *RoamingSyncError
		if errors.As(err, &syncErr) && a.roamingTunnel != nil {
			if syncErr.Code == "ROUTER_MESH_DAEMON_DOWN" {
				a.roamingTunnel.SetRouterDataPlaneDown(syncErr.Message)
			} else if syncErr.Code == "ROUTER_MESH_NOT_ENABLED" {
				a.roamingTunnel.SetRouterDataPlaneDown("")
			}
		}
		return nil, a.GetRoamingStatus(ctx, false), a.GetRoamingTunnelStatus(), err
	}
	if a.roamingTunnel != nil {
		a.roamingTunnel.SetRouterDataPlaneDown("")
	}

	a.mu.Lock()
	a.roamingAutoTunnel = true
	sPath := a.settingsPath
	settings := a.currentSettingsLocked()
	a.mu.Unlock()

	if strings.TrimSpace(sPath) != "" {
		_ = SaveHelperSettingsAt(sPath, settings)
	}
	if a.roamingTunnel != nil {
		_ = a.roamingTunnel.Start()
		autoOn := true
		_ = a.roamingTunnel.ApplyConfig(&autoOn, nil)
	}

	st := a.GetRoamingStatus(ctx, true)
	if a.roamingTunnel != nil {
		a.roamingTunnel.OnRoamingStateChanged(st, a.roaming.HomeProfileWithSecret())
	}
	a.requestTrayRefresh()
	return res, st, a.GetRoamingTunnelStatus(), nil
}

func (a *AppController) GetRoamingTunnelStatus() RoamingTunnelStatus {
	if a.roamingTunnel == nil {
		return RoamingTunnelStatus{}
	}
	return a.roamingTunnel.Status()
}

// isOwnRoamingActive reports whether CairnHelper's own roaming guard or tunnel is actively engaged
// (ROAMING_CONNECTED, ROAMING_FAIL_CLOSED, active TUN/tunnel, or legacy roaming_tunnel_home).
func (a *AppController) isOwnRoamingActive() bool {
	if a.aiGuard != nil {
		gs := a.aiGuard.Status().GuardState
		if gs == GuardStateRoamingConnected || gs == GuardStateRoamingFailClosed {
			return true
		}
	}
	if a.roamingTunnel != nil {
		ts := a.roamingTunnel.Status()
		if ts.TunActive || ts.TunnelConnected {
			return true
		}
	}
	return a.roaming != nil && a.roaming.Status().State == RoamingStateRoamingTunnelHome
}

func (a *AppController) GetRoamingGuardStatus() RoamingAIGuardStatus {
	if a.aiGuard == nil {
		return RoamingAIGuardStatus{
			GuardState:        GuardStateUnpaired,
			GuardStateLabel:   GuardStateLabel(GuardStateUnpaired),
			SplitMode:         RoamingSplitModeAIFocus,
			SplitModeLabel:    RoamingSplitModeLabel(RoamingSplitModeAIFocus),
			FailClosedEnabled: true,
			RecentBlocks:      []FailClosedBlockEvent{},
			GeoIPAttribution:  DBIPAttribution,
		}
	}
	return a.aiGuard.Status()
}

func (a *AppController) SetRoamingGuardConfig(splitMode *string, failClosedEnabled *bool) (RoamingAIGuardStatus, error) {
	a.mu.Lock()
	if splitMode != nil {
		a.roamingSplitMode = NormalizeRoamingSplitMode(*splitMode)
	}
	if failClosedEnabled != nil {
		a.roamingFailClosed = *failClosedEnabled
	}
	sPath := a.settingsPath
	settings := a.currentSettingsLocked()
	a.mu.Unlock()

	if strings.TrimSpace(sPath) != "" {
		_ = SaveHelperSettingsAt(sPath, settings)
	}
	if a.aiGuard != nil {
		a.aiGuard.SetConfig(splitMode, failClosedEnabled)
	}
	a.triggerPushWFPPolicyAsync()
	a.requestTrayRefresh()
	return a.GetRoamingGuardStatus(), nil
}

// OnPowerSuspend reacts to Windows WM_POWERBROADCAST(PBT_APMSUSPEND) or WM_QUERYENDSESSION
// at 0ms: arms Fail-Closed guard and immediately sends a draining/offline heartbeat to the
// paired router so it can fail over to its lightweight API without waiting for TTL expiry.
func (a *AppController) OnPowerSuspend(reason string) {
	if a.aiGuard != nil {
		a.aiGuard.OnPowerResume()
		a.triggerPushWFPPolicyAsync()
	}
	if a.roamingIngress != nil {
		a.roamingIngress.ResetActiveProtectedConns()
	}
	if a.compute != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 800*time.Millisecond)
		_ = a.compute.NotifyPowerDraining(ctx, reason)
		cancel()
	}
	a.requestTrayRefresh()
}

// OnPowerResume reacts to Windows WM_POWERBROADCAST resume at 0ms by forcing
// ROAMING_FAIL_CLOSED, restoring compute bridge online heartbeat, and triggering environment sensing.
func (a *AppController) OnPowerResume() {
	if a.aiGuard != nil {
		a.aiGuard.OnPowerResume()
		a.triggerPushWFPPolicyAsync()
	}
	if a.roamingIngress != nil {
		a.roamingIngress.ResetActiveProtectedConns()
	}
	if a.roaming != nil {
		a.roaming.OnPowerResume()
	}
	if a.compute != nil {
		a.compute.NotifyPowerResumed()
	}
	if a.deviceEnv != nil {
		a.deviceEnv.TriggerReport()
	}
	if a.autopilot != nil {
		a.runAsync(func(_ context.Context) {
			a.autopilot.OnEnvironmentChanged("power_resume")
		})
	}
	if a.resumeHeal != nil {
		a.resumeHeal.Notify("power_resume")
	}
	a.requestTrayRefresh()
}

// GetResumeHealStatus returns the latest sleep/wake and network-change auto-heal snapshot.
func (a *AppController) GetResumeHealStatus() ResumeHealStatus {
	if a == nil || a.resumeHeal == nil {
		return ResumeHealStatus{}
	}
	return a.resumeHeal.Status()
}

// executeResumeAutoHeal performs a silent, debounced post-wake / post-network-switch probe & heal:
// 1) Re-evaluate LAN vs away roaming state
// 2) If away roaming is active and EasyTier tunnel is stale/disconnected, silently restart & reconnect
// 3) Probe router connectivity and exit-profile readiness
// 4) Refresh frontend feeds & tray state
func (a *AppController) executeResumeAutoHeal(ctx context.Context, trigger string) ResumeHealEvent {
	ev := ResumeHealEvent{
		Trigger:     trigger,
		TriggeredAt: time.Now().UTC().Format(time.RFC3339),
	}
	var roamSt RoamingStatus
	var prof *RoamingHomeProfile
	if a.roaming != nil {
		roamSt = a.roaming.CheckOnce(ctx)
		prof = a.roaming.HomeProfileWithSecret()
	}

	tunnelReconnected := false
	tunnelNote := ""
	if a.roamingTunnel != nil && roamSt.State != RoamingStateAtHomeLAN {
		tunnelReconnected, tunnelNote = a.roamingTunnel.ForceReconnectAfterResume(ctx, roamSt, prof)
	}
	ev.TunnelReconnected = tunnelReconnected

	epRes := a.VaultManager().fetchExitProfileFn(ctx)
	routerReachable := epRes.OK || epRes.UpgradeRequired || (a.StatusSnapshot().BusState == BusStateConnected)
	exitReady := epRes.OK && epRes.Profile != nil && epRes.Profile.Online && !epRes.Profile.DriftDetected && epRes.Profile.Ready
	ev.RouterReachable = routerReachable
	ev.ExitProfileReady = exitReady

	if a.feed != nil {
		a.feed.TriggerRefresh()
	}
	if a.handshakeMgr != nil {
		a.handshakeMgr.TriggerRefresh()
	}
	if a.sentinel != nil {
		a.sentinel.TriggerReconnect()
	}

	switch {
	case tunnelReconnected:
		ev.Outcome = "reconnected"
		ev.ActionTaken = firstNonEmptyStr(tunnelNote, "已静默拉起随身护航隧道重连")
		ev.Summary = "唤醒/切网后已静默重连随身护航"
	case roamSt.State == RoamingStateAtHomeLAN && routerReachable:
		ev.Outcome = "skipped_lan"
		ev.ActionTaken = "当前在路由器局域网内，直连探活正常"
		ev.Summary = "局域网直连正常"
	case routerReachable && exitReady:
		ev.Outcome = "healthy"
		ev.ActionTaken = firstNonEmptyStr(tunnelNote, "路由器与固定出口探活正常")
		ev.Summary = "链路与固定出口探活正常"
	case routerReachable:
		ev.Outcome = "degraded"
		ev.ActionTaken = "路由器已连通，但固定出口尚未就绪"
		ev.Summary = "路由器已通，固定出口待恢复"
	default:
		ev.Outcome = "degraded"
		ev.ActionTaken = firstNonEmptyStr(tunnelNote, "暂未探测到路由器连通，待网络稳定后重试")
		ev.Summary = "暂未连上路由器，网络稳定后将自动重连"
	}
	ev.CompletedAt = time.Now().UTC().Format(time.RFC3339)
	return ev
}

// GetLocalAIPoolStatus returns the unified white-box status of the local AI pool,
// custom OpenAI-compatible endpoints, cooldown states, and today's usage/savings.
func (a *AppController) GetLocalAIPoolStatus(ctx context.Context, rescan bool) LocalAIPoolStatus {
	var bridgeSt ComputeBridgeStatus
	if a.compute != nil {
		bridgeSt = a.compute.Status(ctx, rescan)
	}
	a.mu.RLock()
	customCopy := make([]CustomLocalAIEndpoint, len(a.customAIEndpoints))
	copy(customCopy, a.customAIEndpoints)
	busState := a.busState
	a.mu.RUnlock()

	var gwSt ComputeGatewayStatus
	if a.computeGateway != nil {
		gwSt = a.computeGateway.Status(ctx)
	}

	views := make([]LocalAIPoolEngineView, 0, len(bridgeSt.Engines))
	readyCnt := 0
	activeCnt := 0
	for _, e := range bridgeSt.Engines {
		cooling := false
		coolSec := 0
		coolReason := ""
		if a.aiPool != nil {
			cooling, coolSec, coolReason = a.aiPool.EngineCooldownState(e.ID)
		}
		if !cooling && gwSt.EngineCooldowns != nil {
			if msg, ok := gwSt.EngineCooldowns[strings.ToLower(e.ID)]; ok && msg != "" {
				cooling = true
				coolReason = msg
			}
		}
		tier := e.Tier
		if tier == "" {
			if e.ID == "claude-cli" || e.ID == "codex-cli" {
				tier = LocalAITierStrong
			} else {
				tier = LocalAITierFast
			}
		}
		if e.Ready {
			readyCnt++
			if !cooling {
				activeCnt++
			}
		}
		views = append(views, LocalAIPoolEngineView{
			ID:             e.ID,
			Label:          e.Label,
			Kind:           e.Kind,
			Tier:           tier,
			Model:          e.Model,
			Models:         e.Models,
			Ready:          e.Ready,
			SupportsVision: e.SupportsVision || EngineSupportsVision(e.ID, e.Model),
			Installed:      e.Installed,
			AuthReady:      e.AuthReady,
			CoolingDown:    cooling,
			CooldownSec:    coolSec,
			CooldownReason: coolReason,
			Detail:         e.Detail,
			InstallCmd:     e.InstallCmd,
			LoginCmd:       e.LoginCmd,
		})
	}

	mode := "router_fallback"
	modeLabel := "回退路由器轻量 API"
	switch {
	case bridgeSt.Draining:
		mode = "draining_fallback"
		modeLabel = "休眠回退轻量 API"
	case bridgeSt.Authorized && bridgeSt.Connected && busState == BusStateConnected && gwSt.Running && activeCnt > 0:
		mode = "pc_cli_sharing"
		modeLabel = "PC 订阅 CLI 共享中"
	case activeCnt > 0:
		mode = "local_ready"
		if bridgeSt.Authorized && (busState != BusStateConnected || !bridgeSt.Connected) {
			modeLabel = fmt.Sprintf("本机就绪 · 已离网（%d 个引擎）", activeCnt)
		} else {
			modeLabel = fmt.Sprintf("本机 AI 池就绪（%d 个引擎）", activeCnt)
		}
	}

	return LocalAIPoolStatus{
		Mode:              mode,
		ModeLabel:         modeLabel,
		Draining:          bridgeSt.Draining,
		DrainingReason:    bridgeSt.DrainingReason,
		Authorized:        bridgeSt.Authorized,
		ShareScope:        a.GetComputeShareScope(),
		GatewayRunning:    gwSt.Running,
		ReadyEngineCount:  readyCnt,
		ActiveEngineCount: activeCnt,
		TodayRequests:     gwSt.TodayRequests,
		TodaySavedUSD:     gwSt.TodaySavedUSD,
		TodayCostUSD:      gwSt.TodayCostUSD,
		Engines:           views,
		CustomEndpoints:   SummarizeCustomLocalAIEndpoints(customCopy),
	}
}

func isSelfGatewayLoopbackEndpoint(baseURL string, gwPort int) bool {
	if gwPort <= 0 {
		return false
	}
	u, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil {
		return false
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	portStr := strings.TrimSpace(u.Port())
	if portStr == "" {
		return false
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port != gwPort {
		return false
	}
	if host == "localhost" {
		return true
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		return true
	}
	return false
}

func (a *AppController) commitCustomAIEndpointsLocked(ctx context.Context, list []CustomLocalAIEndpoint) (LocalAIPoolStatus, error) {
	norm := NormalizeCustomLocalAIEndpoints(list)

	a.mu.RLock()
	gwPort := NormalizeComputeGatewayPort(a.computeGwPort)
	sPath := a.settingsPath
	candidateSettings := a.currentSettingsLocked()
	a.mu.RUnlock()

	for _, ep := range norm {
		if isSelfGatewayLoopbackEndpoint(ep.BaseURL, gwPort) {
			return a.GetLocalAIPoolStatus(ctx, false), fmt.Errorf("接口地址不能指向本机 AI 共享网关自身端口 (%d)，否则会形成自环回", gwPort)
		}
	}

	candidateSettings.CustomAIEndpoints = norm
	if strings.TrimSpace(sPath) != "" {
		if err := SaveHelperSettingsAt(sPath, candidateSettings); err != nil {
			return a.GetLocalAIPoolStatus(ctx, false), err
		}
	}

	a.mu.Lock()
	a.customAIEndpoints = norm
	a.mu.Unlock()

	if a.compute != nil {
		a.compute.SetCustomEndpoints(norm)
		a.compute.RefreshEngines(ctx)
		a.compute.TriggerHeartbeatNow()
	}
	return a.GetLocalAIPoolStatus(ctx, false), nil
}

func (a *AppController) SaveCustomAIEndpoints(ctx context.Context, list []CustomLocalAIEndpoint) (LocalAIPoolStatus, error) {
	a.customEndpointsMu.Lock()
	defer a.customEndpointsMu.Unlock()
	return a.commitCustomAIEndpointsLocked(ctx, list)
}

func (a *AppController) UpsertCustomAIEndpoint(ctx context.Context, ep CustomLocalAIEndpoint) (LocalAIPoolStatus, error) {
	norm, ok := NormalizeCustomLocalAIEndpoint(ep)
	if !ok {
		return a.GetLocalAIPoolStatus(ctx, false), fmt.Errorf("请输入有效的本机或内网 http:// 或 https:// 接口地址")
	}
	a.customEndpointsMu.Lock()
	defer a.customEndpointsMu.Unlock()

	a.mu.RLock()
	existing := make([]CustomLocalAIEndpoint, 0, len(a.customAIEndpoints)+1)
	replaced := false
	for _, item := range a.customAIEndpoints {
		if strings.EqualFold(item.ID, norm.ID) {
			if norm.APIKey == "" && item.APIKey != "" {
				norm.APIKey = item.APIKey
			}
			existing = append(existing, norm)
			replaced = true
		} else {
			existing = append(existing, item)
		}
	}
	a.mu.RUnlock()
	if !replaced {
		existing = append(existing, norm)
	}
	return a.commitCustomAIEndpointsLocked(ctx, existing)
}

func (a *AppController) DeleteCustomAIEndpoint(ctx context.Context, id string) (LocalAIPoolStatus, error) {
	target := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(id), "custom-"))
	if target == "" {
		return a.GetLocalAIPoolStatus(ctx, false), fmt.Errorf("缺少端点 ID")
	}
	a.customEndpointsMu.Lock()
	defer a.customEndpointsMu.Unlock()

	a.mu.RLock()
	filtered := make([]CustomLocalAIEndpoint, 0, len(a.customAIEndpoints))
	for _, item := range a.customAIEndpoints {
		if !strings.EqualFold(item.ID, target) {
			filtered = append(filtered, item)
		}
	}
	a.mu.RUnlock()
	return a.commitCustomAIEndpointsLocked(ctx, filtered)
}

func (a *AppController) GetAutopilotStatus() AutopilotStatusSnapshot {
	if a.autopilot == nil {
		return AutopilotStatusSnapshot{
			Scene:        SceneDomesticNetwork,
			SceneLabel:   "本机网络",
			SceneSummary: "环境感知引擎初始化中",
		}
	}
	return a.autopilot.Status()
}

func (a *AppController) RunAutopilotDiagnosis(ctx context.Context, trigger string, autoFix bool) AutopilotDiagResult {
	return a.runAutopilotDiagnosisWithStage3(ctx, trigger, autoFix)
}

func (a *AppController) RunAutopilotFix(ctx context.Context, actions []string) AutopilotDiagResult {
	return a.runAutopilotFixWithStage3(ctx, actions)
}

func (a *AppController) syncAIGuardFromRoamingState(st RoamingStatus) {
	if a.aiGuard == nil {
		return
	}
	tunnelConn := false
	if a.roamingTunnel != nil {
		q := a.roamingTunnel.QuickState()
		tunnelConn = q.TunnelConnected || q.TunActive
	}
	cur := a.aiGuard.Status()
	next := MapLegacyRoamingState(st.State, tunnelConn, cur.SlotPinTripped)
	a.aiGuard.UpdateGuardState(next)
	if next == GuardStateLANGuard || next == GuardStateUnpaired {
		if a.roamingIngress != nil {
			a.roamingIngress.StopHeartbeat()
			a.roamingIngress.ResetActiveProtectedConns()
		}
	}
	a.triggerPushWFPPolicyAsync()
}

func (a *AppController) startRoamingIngressAndPolicySync() {
	if a.roamingIngress == nil {
		return
	}
	_, _, creds := a.getRouterConnSnapshot()
	token := ""
	if creds != nil {
		token = strings.TrimSpace(creds.McpToken)
	}
	entryURL := ""
	if a.roamingTunnel != nil {
		entryURL = strings.TrimSpace(a.roamingTunnel.ActiveUnifiedEntryURL())
	}
	if entryURL != "" {
		ingressHost := strings.TrimPrefix(strings.TrimPrefix(entryURL, "http://"), "https://")
		a.roamingIngress.UpdateConfig(RoamingIngressConfig{
			IngressAddr: ingressHost,
			ClientID:    a.clientID,
			Token:       token,
		})
		a.roamingIngress.StartHeartbeat()
		if a.roamingPolicy != nil && token != "" {
			base, tok := entryURL, token
			a.runAsync(func(bgCtx context.Context) {
				ctx, cancel := context.WithTimeout(bgCtx, 6*time.Second)
				defer cancel()
				_, _ = a.roamingPolicy.SyncOnce(ctx, base, tok)
			})
		}
	}
}

func (a *AppController) triggerPushWFPPolicyAsync() {
	a.runAsync(func(ctx context.Context) {
		a.pushWFPPolicyToServiceWithContext(ctx)
	})
}

func (a *AppController) pushWFPPolicyToService() {
	a.pushWFPPolicyToServiceWithContext(context.Background())
}

func (a *AppController) pushWFPPolicyToServiceWithContext(parentCtx context.Context) {
	if a.aiGuard == nil {
		return
	}
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	if parentCtx.Err() != nil {
		return
	}
	// Serialize IPC pushes so stale goroutines can never overwrite a newer ROAMING_FAIL_CLOSED state.
	a.wfpPushMu.Lock()
	defer a.wfpPushMu.Unlock()

	if parentCtx.Err() != nil {
		return
	}
	st := a.aiGuard.Status()
	client := NewRoamingServiceClient("", "")
	ctx, cancel := context.WithTimeout(parentCtx, 2*time.Second)
	defer cancel()

	homeIP, _, _ := a.getRouterConnSnapshot()
	protectedExes := DiscoverProtectedAIExePaths(os.Getenv("LOCALAPPDATA"), os.Getenv("ProgramFiles"))

	if st.GuardState == GuardStateUnpaired || !st.FailClosedEnabled {
		if resp, err := client.DisarmGuard(ctx); err == nil {
			a.aiGuard.UpdateWFPStatus(WFPGuardStatus{
				BackendName:    resp.WFPBackend,
				Armed:          resp.WFPArmed,
				DynamicSession: resp.WFPDynamicSession,
				GuardState:     resp.GuardState,
				SplitMode:      resp.SplitMode,
				RuleCount:      resp.WFPRuleCount,
				LastHealthOK:   resp.WFPHealthOK || resp.GuardLastError == "",
				LastError:      resp.GuardLastError,
			})
		}
		return
	}

	// For LAN_GUARD, ApplyGuard still disarms all WFP filters (0 rules) while priming
	// CairnRoamingSvc with ProtectedExePaths so 0ms sleep/wake Fail-Closed works immediately.
	pol := WFPGuardPolicy{
		GuardState:        st.GuardState,
		SplitMode:         st.SplitMode,
		FailClosedEnabled: st.FailClosedEnabled,
		ProtectedExePaths: protectedExes,
		TunInterfaceName:  easyTierTunDevName,
		HomeRouterIP:      homeIP,
	}
	if resp, err := client.ApplyGuard(ctx, pol); err == nil {
		a.aiGuard.UpdateWFPStatus(WFPGuardStatus{
			BackendName:    resp.WFPBackend,
			Armed:          resp.WFPArmed,
			DynamicSession: resp.WFPDynamicSession,
			GuardState:     resp.GuardState,
			SplitMode:      resp.SplitMode,
			RuleCount:      resp.WFPRuleCount,
			LastHealthOK:   resp.WFPHealthOK && resp.GuardLastError == "",
			LastError:      resp.GuardLastError,
		})
	}
}

func (a *AppController) SetRoamingTunnelConfig(autoEnabled *bool, tunMode *bool, proxyPort *int) (RoamingTunnelStatus, error) {
	if proxyPort != nil && (*proxyPort < 1 || *proxyPort > 65535) {
		return a.GetRoamingTunnelStatus(), fmt.Errorf("本地统一入口端口必须在 1 ~ 65535 之间")
	}

	a.mu.Lock()
	if autoEnabled != nil {
		a.roamingAutoTunnel = *autoEnabled
	}
	if tunMode != nil {
		a.roamingTunMode = *tunMode
	}
	if proxyPort != nil {
		a.roamingProxyPort = *proxyPort
	}
	sPath := a.settingsPath
	settings := a.currentSettingsLocked()
	a.mu.Unlock()

	if autoEnabled != nil && a.roamingSentinel != nil {
		a.roamingSentinel.SetAutoGuardEnabled(*autoEnabled)
	}
	if strings.TrimSpace(sPath) != "" {
		_ = SaveHelperSettingsAt(sPath, settings)
	}
	var err error
	if a.roamingTunnel != nil {
		err = a.roamingTunnel.ApplyConfigWithTun(autoEnabled, tunMode, proxyPort)
	}
	if tunMode != nil {
		a.probeRoamingLiveAndReevaluate()
	}
	return a.GetRoamingTunnelStatus(), err
}

// probeRoamingLiveAndReevaluate forces a live network location probe via RoamingGuardManager
// (refreshing current default gateways & home/roaming state instead of replaying stale cache),
// then re-evaluates the tunnel so TUN starts/stops immediately for the live state.
func (a *AppController) probeRoamingLiveAndReevaluate() {
	var liveState string
	if a.roaming != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		st := a.roaming.CheckOnce(ctx)
		cancel()
		liveState = st.State
	}
	if a.roamingTunnel != nil {
		if liveState == "" || liveState == RoamingStateRoamingExposed || liveState == RoamingStateRoamingTunnelHome {
			a.roamingTunnel.ReevaluateCurrentState()
		}
	}
}

func (a *AppController) nowTime() time.Time {
	a.mu.RLock()
	fn := a.awayAINowFn
	a.mu.RUnlock()
	if fn != nil {
		return fn()
	}
	return time.Now()
}

func (a *AppController) isOnCairnLAN() bool {
	a.mu.RLock()
	bst := a.busState
	a.mu.RUnlock()

	if a.roaming != nil {
		rst := a.roaming.Status()
		switch rst.State {
		case RoamingStateAtHomeLAN:
			return true
		case RoamingStateRoamingExposed, RoamingStateRoamingTunnelHome:
			return false
		}
	}
	if a.roamingTunnel != nil {
		q := a.roamingTunnel.QuickState()
		if q.TunnelConnected || q.TunActive {
			return false
		}
	}
	return bst == BusStateConnected
}

func (a *AppController) isRoamingAutoEnabled() bool {
	a.mu.RLock()
	autoOn := a.roamingAutoTunnel
	tunOn := a.roamingTunMode
	a.mu.RUnlock()

	svcInstalled := false
	if queryRoamingServiceSCMStatusFn != nil {
		svcInstalled = queryRoamingServiceSCMStatusFn().Installed
	}
	return svcInstalled && autoOn && tunOn
}

func (a *AppController) isRoamingConnected() bool {
	if a.roamingTunnel != nil {
		q := a.roamingTunnel.QuickState()
		if q.TunnelConnected || q.TunActive {
			return true
		}
	}
	if a.remoteLan != nil {
		if st := a.remoteLan.StatusSnapshot(); st.ActiveRouter != nil {
			return true
		}
	}
	return false
}

func (a *AppController) computeAwayAIPromptSnapshot(matchedOverride []MatchedAIProcess) AwayAIPromptStatus {
	a.mu.RLock()
	hasPaired := (a.creds != nil && strings.TrimSpace(a.creds.McpToken) != "") || len(a.savedRouters) > 0
	routerIP := a.routerIP
	dismissedUntil := a.awayAIPromptDismissedUntil
	appOvr := a.awayAIDetectedAppOvr
	a.mu.RUnlock()

	appName := strings.TrimSpace(appOvr)
	if appName == "" {
		matched := matchedOverride
		if matched == nil && a.preflight != nil {
			matched = a.preflight.Status().MatchedApps
		}
		appName = PickOverseasAIAppName(matched)
	}

	return ComputeAwayAIPrompt(AwayAIPromptInput{
		Now:                a.nowTime(),
		HasPairedRouter:    hasPaired,
		RouterIP:           routerIP,
		OnCairnLAN:         a.isOnCairnLAN(),
		RoamingConnected:   a.isRoamingConnected(),
		RoamingAutoEnabled: a.isRoamingAutoEnabled(),
		DetectedAIAppName:  appName,
		DismissedUntil:     dismissedUntil,
	})
}

// EvaluateAwayAIPrompt evaluates the away-from-LAN AI prompt state and emits a one-shot
// tray notification (with 24h anti-spam cooldown) on false -> true transitions.
func (a *AppController) EvaluateAwayAIPrompt(matched []MatchedAIProcess) AwayAIPromptStatus {
	st := a.computeAwayAIPromptSnapshot(matched)
	now := a.nowTime()

	shouldNotify := false
	a.mu.Lock()
	prevActive := a.awayAIPromptWasActive
	a.awayAIPromptWasActive = st.Active
	if st.Active && !prevActive {
		if a.awayAIPromptLastNotifiedAt.IsZero() || now.Sub(a.awayAIPromptLastNotifiedAt) >= AwayAIPromptDismissCooldown {
			a.awayAIPromptLastNotifiedAt = now
			shouldNotify = true
		}
	}
	muted := a.muteNotif
	tray := a.tray
	a.mu.Unlock()

	if shouldNotify && !muted && tray != nil {
		tray.RequestUpdate(
			fmt.Sprintf("检测到正在使用 %s", st.AppName),
			"已离开路由器网络，建议打开助手开启「随身 AI 护航」保护账号固定出口 IP。",
		)
	}
	return st
}

// DismissAwayAIPrompt suppresses the away-from-LAN AI prompt for 24 hours (memory + disk).
func (a *AppController) DismissAwayAIPrompt() (AwayAIPromptStatus, error) {
	until := a.nowTime().Add(AwayAIPromptDismissCooldown).UTC()
	a.mu.Lock()
	a.awayAIPromptDismissedUntil = until
	a.awayAIPromptWasActive = false
	sPath := a.settingsPath
	settings := a.currentSettingsLocked()
	a.mu.Unlock()

	var saveErr error
	if strings.TrimSpace(sPath) != "" {
		saveErr = SaveHelperSettingsAt(sPath, settings)
	}
	return a.computeAwayAIPromptSnapshot(nil), saveErr
}

func (a *AppController) InstallRoamingService() (RoamingTunnelStatus, error) {
	if !a.roamingSvcOpBusy.CompareAndSwap(false, true) {
		return a.GetRoamingTunnelStatus(), ErrRoamingServiceOpInProgress
	}
	defer a.roamingSvcOpBusy.Store(false)

	if err := installRoamingServiceElevatedFn(); err != nil {
		return a.GetRoamingTunnelStatus(), err
	}
	// Clicking "开启护航服务" ensures TUN mode and auto-tunnel are enabled immediately,
	// then triggers a live network probe so roaming/hotspot laptops launch TUN right away.
	enableTrue := true
	_, _ = a.SetRoamingTunnelConfig(&enableTrue, &enableTrue, nil)
	return a.GetRoamingTunnelStatus(), nil
}

func (a *AppController) SetRoamingTunMode(enabled bool) (RoamingTunnelStatus, error) {
	return a.SetRoamingTunnelConfig(nil, &enabled, nil)
}

func (a *AppController) ToggleRoamingServiceTun(enabled bool) (RoamingTunnelStatus, error) {
	return a.SetRoamingTunMode(enabled)
}

// RetryRoamingTun attempts to backfill missing wintun.dll (best-effort), runs a live network probe,
// and immediately retries bringing up the TUN virtual adapter.
func (a *AppController) RetryRoamingTun() (RoamingTunnelStatus, error) {
	if a.roamingTunnel != nil {
		st := a.roamingTunnel.Status()
		if st.BinaryFound && !st.WintunDLLFound {
			ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
			_, _ = a.roamingTunnel.EnsureWintunDLLFromRouter(ctx, filepath.Dir(st.BinaryPath))
			cancel()
		}
	}
	a.probeRoamingLiveAndReevaluate()
	return a.GetRoamingTunnelStatus(), nil
}

// RoamingUpgradeResult describes the outcome of one-click upgrading from zero-driver (--no-tun)
// mode to full CairnRoamingSvc TUN mode.
type RoamingUpgradeResult struct {
	OK               bool                 `json:"ok"`
	Stage            string               `json:"stage"`
	WintunBackfilled bool                 `json:"wintun_backfilled,omitempty"`
	ServiceInstalled bool                 `json:"service_installed"`
	TunActive        bool                 `json:"tun_active"`
	Cancelled        bool                 `json:"cancelled,omitempty"`
	Message          string               `json:"message,omitempty"`
	Error            string               `json:"error,omitempty"`
	Status           RoamingTunnelStatus  `json:"status"`
	Guard            RoamingAIGuardStatus `json:"guard"`
}

// UpgradeToFullTunnel executes the one-click full TUN upgrade pipeline:
//  1. Ensure easytier-core.exe is present (best-effort download if missing)
//  2. Ensure wintun.dll is present alongside easytier-core.exe (router -> bundle -> official mirrors)
//  3. Install/repair/start CairnRoamingSvc via one-shot UAC (syncs wintun.dll into %PROGRAMDATA%\Cairn\bin)
//  4. Enable TUN mode and re-evaluate/restart tunnel into full TUN mode.
// If the user cancels UAC, keeps zero-driver mode intact and returns Cancelled=true.
func (a *AppController) UpgradeToFullTunnel(ctx context.Context) (RoamingUpgradeResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	res := RoamingUpgradeResult{
		Stage: "init",
	}
	if a.roamingTunnel == nil {
		res.Error = "漫游隧道模块未初始化"
		res.Guard = a.GetRoamingGuardStatus()
		return res, errors.New(res.Error)
	}

	st := a.roamingTunnel.Status()
	// Step 1: Ensure easytier-core.exe exists
	if !st.BinaryFound {
		res.Stage = "download_engine"
		if _, err := a.roamingTunnel.DownloadEasyTierCoreFromRouter(ctx); err != nil {
			res.Status = a.GetRoamingTunnelStatus()
			res.Guard = a.GetRoamingGuardStatus()
			res.Error = fmt.Sprintf("未检测到漫游引擎且自动下载失败：%v", err)
			return res, errors.New(res.Error)
		}
		st = a.roamingTunnel.Status()
	}

	// Step 2: Ensure wintun.dll exists alongside easytier-core.exe
	if st.BinaryFound && !st.WintunDLLFound {
		res.Stage = "backfill_wintun"
		if _, err := a.roamingTunnel.EnsureWintunDLLFromRouter(ctx, filepath.Dir(st.BinaryPath)); err != nil {
			res.Status = a.GetRoamingTunnelStatus()
			res.Guard = a.GetRoamingGuardStatus()
			res.Error = fmt.Sprintf("自动补齐 wintun.dll 失败：%v（当前轻量隧道仍可正常使用）", err)
			return res, errors.New(res.Error)
		}
		res.WintunBackfilled = true
		st = a.roamingTunnel.Status()
	}

	// Step 3: Install or repair CairnRoamingSvc (also syncs wintun.dll into %PROGRAMDATA%\Cairn\bin)
	needSvcInstall := !st.ServiceInstalled || !st.ServiceRunning || st.ServicePathMismatch || st.ServiceNeedsRepair || res.WintunBackfilled
	if needSvcInstall {
		res.Stage = "install_service"
		if _, err := a.InstallRoamingService(); err != nil {
			res.Status = a.GetRoamingTunnelStatus()
			res.Guard = a.GetRoamingGuardStatus()
			res.ServiceInstalled = res.Status.ServiceInstalled
			if errors.Is(err, ErrRoamingServiceElevationCancelled) {
				res.Cancelled = true
				res.Error = "你取消了系统管理员授权，当前仍保持轻量隧道可用"
				return res, err
			}
			res.Error = err.Error()
			return res, err
		}
	}

	// Step 4: Ensure auto-tunnel & TUN mode are enabled and immediately switch into full TUN mode
	res.Stage = "activate_tun"
	enableTrue := true
	_, _ = a.SetRoamingTunnelConfig(&enableTrue, &enableTrue, nil)
	a.probeRoamingLiveAndReevaluate()

	// Wait briefly (bounded) for TUN activation to settle when away from home LAN.
	waitDeadline := time.Now().Add(2500 * time.Millisecond)
	for time.Now().Before(waitDeadline) {
		st = a.GetRoamingTunnelStatus()
		if st.TunActive || st.RoamingState == RoamingStateAtHomeLAN {
			break
		}
		select {
		case <-ctx.Done():
			break
		case <-time.After(200 * time.Millisecond):
		}
		if ctx.Err() != nil {
			break
		}
	}

	st = a.GetRoamingTunnelStatus()
	guard := a.GetRoamingGuardStatus()
	res.OK = true
	res.Stage = "done"
	res.Status = st
	res.Guard = guard
	res.ServiceInstalled = st.ServiceInstalled
	res.TunActive = st.TunActive
	switch {
	case st.TunActive:
		res.Message = "完整安全通道已开启，现在可直接通过内网 IP 访问资源与 Windows 远程桌面。"
	case st.RoamingState == RoamingStateAtHomeLAN:
		res.Message = "完整通道组件与护航服务已就绪；当前位于局域网，外出连热点后将自动启用。"
	case st.ServiceRunning:
		res.Message = "已补齐组件并启动护航服务，正在切换至完整安全通道..."
	default:
		res.Message = "已完成组件补齐与服务配置，请稍候刷新查看完整通道状态。"
	}
	return res, nil
}

// LaunchRDPSmart launches Windows Remote Desktop (mstsc.exe) for raw target.
// When currently connected in zero-driver (--no-tun) roaming mode with local loopback SOCKS5
// available, it automatically creates a controlled 127.0.0.1 ephemeral TCP-over-SOCKS5 bridge
// for strict RFC1918 IPv4 targets and launches mstsc with a low-bandwidth .rdp profile.
// In full TUN roaming mode it connects directly to the target with the low-bandwidth .rdp profile;
// on direct LAN it launches mstsc natively via /v:<target>.
func (a *AppController) LaunchRDPSmart(raw string) (target string, bridged bool, localAddr string, err error) {
	if a != nil && a.roamingTunnel != nil && a.rdpBridge != nil {
		if socks5Addr := a.roamingTunnel.ActiveNoTunSocks5Addr(); socks5Addr != "" {
			displayTarget, hostPort, valErr := ValidateStrictRFC1918RDPTarget(raw)
			if valErr != nil {
				return "", false, "", valErr
			}
			bridgeAddr, bErr := a.rdpBridge.EnsureBridge(socks5Addr, hostPort)
			if bErr != nil {
				return displayTarget, false, "", bErr
			}
			if launchErr := launchRoamingRDPCmdFn(bridgeAddr); launchErr != nil {
				return displayTarget, true, bridgeAddr, launchErr
			}
			return displayTarget, true, bridgeAddr, nil
		}
	}
	if a != nil && a.roamingTunnel != nil && a.roamingTunnel.IsRoamingTunnelConnected() {
		validTarget, valErr := ValidateSafeRDPTarget(raw)
		if valErr != nil {
			return "", false, "", valErr
		}
		if launchErr := launchRoamingRDPCmdFn(validTarget); launchErr != nil {
			return validTarget, false, "", launchErr
		}
		return validTarget, false, "", nil
	}
	nativeTarget, nativeErr := LaunchSafeRDPTarget(raw)
	return nativeTarget, false, "", nativeErr
}

func (a *AppController) UninstallRoamingService() (RoamingTunnelStatus, error) {
	if !a.roamingSvcOpBusy.CompareAndSwap(false, true) {
		return a.GetRoamingTunnelStatus(), ErrRoamingServiceOpInProgress
	}
	defer a.roamingSvcOpBusy.Store(false)

	if a.roamingTunnel != nil {
		a.roamingTunnel.ensureServiceTunStoppedIfActive()
	}
	if err := uninstallRoamingServiceElevatedFn(); err != nil {
		return a.GetRoamingTunnelStatus(), err
	}
	if a.roamingTunnel != nil {
		a.roamingTunnel.ReevaluateCurrentState()
	}
	return a.GetRoamingTunnelStatus(), nil
}

// DiagnoseRDP runs a 4-step white-box RDP checkup (location -> CairnRoamingSvc/TUN -> link -> live TCP probe).
func (a *AppController) DiagnoseRDP(ctx context.Context, targetIP string, port int) (RDPDiagnoseResult, error) {
	var roamingSt RoamingStatus
	if a.roaming != nil {
		roamingSt = a.roaming.Status()
	}
	var tunnelSt RoamingTunnelStatus
	if a.roamingTunnel != nil {
		tunnelSt = a.roamingTunnel.Status()
	}
	return DiagnoseRDPWithDeps(ctx, targetIP, port, roamingSt, tunnelSt, nil)
}

func (a *AppController) DownloadEasyTierCoreFromRouter(ctx context.Context) (string, RoamingTunnelStatus, error) {
	if a.roamingTunnel == nil {
		return "", RoamingTunnelStatus{}, fmt.Errorf("漫游隧道模块未初始化")
	}
	path, err := a.roamingTunnel.DownloadEasyTierCoreFromRouter(ctx)
	return path, a.roamingTunnel.Status(), err
}

func (a *AppController) ToggleNotificationsMuted() bool {
	next := !a.IsNotificationsMuted()
	a.SetNotificationsMuted(next)
	a.mu.RLock()
	tray := a.tray
	a.mu.RUnlock()
	if tray != nil && !next {
		tray.RequestUpdate(AppNameCN, "已恢复桌面告警气泡通知。")
	}
	return next
}

func (a *AppController) InjectMcpClient(clientKey string) (McpClientSyncResult, error) {
	a.mu.RLock()
	var creds *PairingCache
	if a.creds != nil {
		cp := *a.creds
		creds = &cp
	}
	a.mu.RUnlock()

	if creds == nil || strings.TrimSpace(creds.McpToken) == "" {
		return McpClientSyncResult{}, fmt.Errorf("尚未配对路由器，请先点击「一键连接路由器」或输入 8 位配对码")
	}
	return InjectSingleClientWithEnv(DefaultPathsEnv(), clientKey, creds.McpURL, creds.McpToken, DefaultServerName, "")
}

func (a *AppController) RemoveMcpClient(clientKey string) (McpClientSyncResult, error) {
	return RemoveSingleClientWithEnv(DefaultPathsEnv(), clientKey, DefaultServerName)
}

func (a *AppController) GetDesktopFeed(ctx context.Context, refresh bool) DesktopFeedSnapshot {
	a.mu.RLock()
	var creds *PairingCache
	if a.creds != nil {
		cp := *a.creds
		creds = &cp
	}
	a.mu.RUnlock()

	if refresh && creds != nil && strings.TrimSpace(creds.McpToken) != "" {
		snap, _ := a.feed.FetchOnce(ctx, *creds, nil, false)
		return snap
	}
	return a.feed.Snapshot()
}

func (a *AppController) ExecuteDesktopAction(ctx context.Context, action string, params map[string]any) DesktopActionResponse {
	a.mu.RLock()
	var creds *PairingCache
	if a.creds != nil {
		cp := *a.creds
		creds = &cp
	}
	a.mu.RUnlock()

	res := a.feed.ExecuteAction(ctx, creds, nil, action, params)
	if res.OK && (strings.EqualFold(action, "bind_app_slot") || strings.EqualFold(action, "undo_snapshot")) {
		_ = a.procTel.SyncOnce(ctx, true)
	}
	return res
}

func (a *AppController) GetEnvStatus(ctx context.Context) EnvSyncStatus {
	return a.GetEnvStatusWithRegion(ctx, "")
}

func (a *AppController) GetEnvStatusWithRegion(ctx context.Context, regionOverride string) EnvSyncStatus {
	a.mu.RLock()
	ip := a.routerIP
	port := a.routerPort
	curRegion := a.targetRegion
	var creds *PairingCache
	if a.creds != nil {
		cp := *a.creds
		creds = &cp
	}
	a.mu.RUnlock()

	useRegion := curRegion
	if strings.TrimSpace(regionOverride) != "" {
		if norm, err := NormalizeTargetRegion(regionOverride); err == nil {
			useRegion = norm
		}
	}
	return GetEnvSyncStatusWithOptions(ctx, ip, port, creds, useRegion, a.isOnCairnLAN())
}

func (a *AppController) IsPanelForeground() bool {
	a.mu.RLock()
	p := a.panel
	a.mu.RUnlock()
	if p == nil {
		return false
	}
	return p.IsRecentlyActive(45 * time.Second)
}

func (a *AppController) syncProcessCatalogAsync() {
	a.syncProcessCatalogWithContext(context.Background())
}

func (a *AppController) syncProcessCatalogWithContext(parentCtx context.Context) {
	if a.procCatalog == nil {
		return
	}
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	if parentCtx.Err() != nil {
		return
	}
	ip, port, creds := a.getRouterConnSnapshot()
	if creds == nil || strings.TrimSpace(creds.McpToken) == "" {
		return
	}
	cp := *creds
	if cp.RouterIP == "" {
		cp.RouterIP = ip
	}
	if cp.RouterPort == 0 {
		cp.RouterPort = port
	}
	rc := NewRouterClientForCreds(cp)
	ctx, cancel := context.WithTimeout(parentCtx, 6*time.Second)
	defer cancel()
	if updated, _ := a.procCatalog.SyncFromRouter(ctx, rc, cp.McpToken); updated && ctx.Err() == nil && a.preflight != nil {
		a.preflight.SetCatalogManager(a.procCatalog)
	}
}

func (a *AppController) isVerifiedCairnLANForDNSFix() (string, bool, string) {
	ip, _, creds := a.getRouterConnSnapshot()
	connected := creds != nil && strings.TrimSpace(creds.McpToken) != ""
	if !connected || strings.TrimSpace(ip) == "" {
		return ip, false, "当前尚未配对 AI 路由器，为防止误操作已禁止自动断开网卡。"
	}
	if a.roaming != nil {
		rst := a.roaming.Status()
		if !rst.LANVerified && strings.TrimSpace(rst.LANMismatchReason) != "" {
			return ip, false, "当前局域网设备与已配对的 AI 路由器指纹不匹配（可能处于异地同名网段），为防止误断当前上网网卡已禁止自动修复。"
		}
	}
	return ip, true, ""
}

func (a *AppController) GetRepairStatus() RepairStatusResponse {
	if a.repair == nil {
		return RepairStatusResponse{CheckedAt: time.Now().Format(time.RFC3339)}
	}
	ip, _, creds := a.getRouterConnSnapshot()
	connected := creds != nil && strings.TrimSpace(creds.McpToken) != ""
	resp := a.repair.Status(ip, connected, a.isOwnRoamingActive())
	if a.dualNICDNS != nil {
		hasSnap, savedAt, sum := a.dualNICDNS.HasSnapshot()
		_, verifiedLAN, _ := a.isVerifiedCairnLANForDNSFix()
		shouldInspect := verifiedLAN && (resp.Conflicts.DNSBypass || len(resp.Conflicts.DNSServers) > 1 || len(resp.Conflicts.DefaultGateways) > 1 || hasSnap)
		if shouldInspect && (a.dualNICDNS.HasCustomOps() || !isRunningUnderGoTest()) {
			ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
			dnsSt := a.dualNICDNS.Inspect(ctx, ip)
			cancel()
			resp.Conflicts.DualNICDNS = &dnsSt
			if dnsSt.HasConflict {
				resp.Conflicts.DNSBypass = true
				resp.Conflicts.AnyConflict = true
			}
		} else if hasSnap {
			resp.Conflicts.DualNICDNS = &DualNICDNSStatus{
				CheckedAt:       time.Now().Format(time.RFC3339),
				RouterIP:        ip,
				HasSnapshot:     true,
				SnapshotSavedAt: savedAt,
				SnapshotSummary: sum,
			}
		}
	}
	return resp
}

func (a *AppController) GetDualNICDNSStatus(ctx context.Context) DualNICDNSStatus {
	if a.dualNICDNS == nil {
		return DualNICDNSStatus{CheckedAt: time.Now().Format(time.RFC3339)}
	}
	ip, ok, reason := a.isVerifiedCairnLANForDNSFix()
	hasSnap, savedAt, sum := a.dualNICDNS.HasSnapshot()
	if !ok {
		return DualNICDNSStatus{
			CheckedAt:       time.Now().Format(time.RFC3339),
			RouterIP:        ip,
			CanAutoFix:      false,
			SafetyBlocked:   true,
			SafetyReason:    reason,
			Summary:         reason,
			HasSnapshot:     hasSnap,
			SnapshotSavedAt: savedAt,
			SnapshotSummary: sum,
		}
	}
	return a.dualNICDNS.Inspect(ctx, ip)
}

func (a *AppController) FixDualNICDNSConflict(ctx context.Context) (DualNICDNSFixResult, error) {
	if a.dualNICDNS == nil {
		return DualNICDNSFixResult{OK: false, Action: "fix_dns_conflict", Message: "DNS 冲突修复模块未初始化"}, fmt.Errorf("DNS 冲突修复模块未初始化")
	}
	ip, ok, reason := a.isVerifiedCairnLANForDNSFix()
	if !ok {
		hasSnap, savedAt, sum := a.dualNICDNS.HasSnapshot()
		return DualNICDNSFixResult{
			OK:              false,
			Action:          "fix_dns_conflict",
			Message:         reason,
			SafetyBlocked:   true,
			HasSnapshot:     hasSnap,
			SnapshotSavedAt: savedAt,
			SnapshotSummary: sum,
		}, fmt.Errorf("%s", reason)
	}
	return a.dualNICDNS.Fix(ctx, ip)
}

func (a *AppController) RestoreDualNICDNSSnapshot(ctx context.Context) (DualNICDNSFixResult, error) {
	if a.dualNICDNS == nil {
		return DualNICDNSFixResult{OK: false, Action: "restore_dns_conflict", Message: "DNS 冲突修复模块未初始化"}, fmt.Errorf("DNS 冲突修复模块未初始化")
	}
	return a.dualNICDNS.Restore(ctx)
}

func (a *AppController) RepairSystemProxy() (RepairActionResult, error) {
	if a.repair == nil {
		return RepairActionResult{OK: false, Action: "repair_proxy"}, fmt.Errorf("修复模块未初始化")
	}
	return a.repair.RepairSystemProxy()
}

func (a *AppController) RepairEnvProxy() (RepairActionResult, error) {
	if a.repair == nil {
		return RepairActionResult{OK: false, Action: "repair_env_proxy"}, fmt.Errorf("修复模块未初始化")
	}
	return a.repair.RepairEnvProxy()
}

func (a *AppController) RepairDNSAuto() (RepairActionResult, error) {
	if a.repair == nil {
		return RepairActionResult{OK: false, Action: "repair_dns"}, fmt.Errorf("修复模块未初始化")
	}
	return a.repair.RepairDNSAuto()
}

func (a *AppController) RestoreRepairBackup() (RepairActionResult, error) {
	if a.repair == nil {
		return RepairActionResult{OK: false, Action: "restore"}, fmt.Errorf("修复模块未初始化")
	}
	return a.repair.RestoreBackup()
}

func (a *AppController) OpenNetworkConnectionsPanel() error {
	if a.repair == nil {
		return fmt.Errorf("修复模块未初始化")
	}
	return a.repair.OpenNetPanel()
}

func (a *AppController) OpenHostsDirectory() error {
	if a.repair == nil {
		return fmt.Errorf("修复模块未初始化")
	}
	return a.repair.OpenHostsDirectory()
}

func (a *AppController) GetAntiRiskAlerts() AntiRiskAlertsResponse {
	if a.antiRisk == nil {
		return AntiRiskAlertsResponse{CheckedAt: time.Now().Format(time.RFC3339), Alerts: []AntiRiskAlertCard{}}
	}
	ip, port, _ := a.getRouterConnSnapshot()

	repSt := a.GetRepairStatus()
	pfSt := a.preflight.Status()
	var routerEnvAlerts []DeviceEnvAlertNotice
	if a.deviceEnv != nil {
		routerEnvAlerts = a.deviceEnv.LastAlerts()
	}
	var feedAlerts []DesktopAlertItem
	if a.feed != nil {
		feedAlerts = a.feed.Snapshot().Alerts
	}
	lanVerified := false
	lanMismatch := ""
	if a.roaming != nil {
		rst := a.roaming.Status()
		lanVerified = rst.LANVerified
		lanMismatch = rst.LANMismatchReason
	}
	wifiCtx, wifiCancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	wifiRandMAC := detectWiFiRandomMAC(wifiCtx)
	wifiCancel()
	return a.antiRisk.EvaluateAlerts(AntiRiskEvalInput{
		RouterBaseURL:     RouterBaseURL(ip, port),
		LocalConflicts:    repSt.Conflicts,
		RouterEnvAlerts:   routerEnvAlerts,
		FeedAlerts:        feedAlerts,
		MatchedProcesses:  pfSt.MatchedApps,
		ActiveRiskApps:    pfSt.RunningApps,
		LANVerified:       lanVerified,
		LANMismatchReason: lanMismatch,
		HasRepairBackup:   repSt.HasBackup,
		WiFiRandomMAC:     wifiRandMAC,
	})
}

func (a *AppController) SnoozeAntiRiskAlert(id string, minutes int) time.Time {
	if a.antiRisk == nil {
		return time.Time{}
	}
	dur := DefaultAntiRiskSnoozeDuration
	if minutes > 0 {
		dur = time.Duration(minutes) * time.Minute
	}
	return a.antiRisk.Snooze(id, dur)
}

func (a *AppController) DismissAntiRiskAlert(id string) {
	if a.antiRisk == nil {
		return
	}
	a.antiRisk.Dismiss(id)
}

func (a *AppController) GetTrustedVirtualAdapters() []string {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if len(a.trustedVirtualAdapters) == 0 {
		return []string{}
	}
	out := make([]string, len(a.trustedVirtualAdapters))
	copy(out, a.trustedVirtualAdapters)
	return out
}

func (a *AppController) UpdateTrustedVirtualAdapters(action string, adapters []string) ([]string, error) {
	act := strings.ToLower(strings.TrimSpace(action))
	if act != "add" && act != "remove" {
		return nil, fmt.Errorf("不支持的操作类型：%s（仅支持 add 或 remove）", action)
	}
	cleaned := NormalizeTrustedVirtualAdapters(adapters)
	if len(cleaned) == 0 {
		return nil, fmt.Errorf("请指定至少一个虚拟网卡名称")
	}

	a.mu.Lock()
	next := append([]string(nil), a.trustedVirtualAdapters...)
	switch act {
	case "add":
		next = NormalizeTrustedVirtualAdapters(append(next, cleaned...))
	case "remove":
		removeSet := make(map[string]struct{}, len(cleaned))
		for _, item := range cleaned {
			removeSet[strings.ToLower(item)] = struct{}{}
		}
		kept := make([]string, 0, len(next))
		for _, item := range next {
			if _, drop := removeSet[strings.ToLower(strings.TrimSpace(item))]; !drop {
				kept = append(kept, item)
			}
		}
		next = NormalizeTrustedVirtualAdapters(kept)
	}
	sPath := a.settingsPath
	candidateSettings := a.currentSettingsLocked()
	candidateSettings.TrustedVirtualAdapters = NormalizeTrustedVirtualAdapters(next)
	if strings.TrimSpace(sPath) != "" {
		if err := SaveHelperSettingsAt(sPath, candidateSettings); err != nil {
			a.mu.Unlock()
			return nil, fmt.Errorf("保存已信任虚拟网卡配置失败: %w", err)
		}
	}
	a.trustedVirtualAdapters = candidateSettings.TrustedVirtualAdapters
	next = a.trustedVirtualAdapters
	a.mu.Unlock()

	if a.deviceEnv != nil {
		a.deviceEnv.TriggerReport()
	}
	a.requestTrayRefresh()

	if next == nil {
		return []string{}, nil
	}
	out := make([]string, len(next))
	copy(out, next)
	return out, nil
}

func (a *AppController) GetPinnedLanDevices() []string {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if len(a.pinnedLanDevices) == 0 {
		return []string{}
	}
	out := make([]string, len(a.pinnedLanDevices))
	copy(out, a.pinnedLanDevices)
	return out
}

func (a *AppController) UpdatePinnedLanDevices(action string, key string, keys []string) ([]string, error) {
	act := strings.ToLower(strings.TrimSpace(action))
	if act != "pin" && act != "unpin" && act != "toggle" && act != "replace" {
		return nil, fmt.Errorf("不支持的操作类型：%s（仅支持 pin / unpin / toggle / replace）", action)
	}
	normKey := NormalizePinnedLanDeviceKey(key)
	if act != "replace" && normKey == "" {
		return nil, fmt.Errorf("无效的设备标识（需为合法 MAC 或 IP 地址）")
	}

	a.mu.Lock()
	next := append([]string(nil), a.pinnedLanDevices...)
	switch act {
	case "pin":
		next = NormalizePinnedLanDevices(append([]string{normKey}, next...))
	case "unpin":
		kept := make([]string, 0, len(next))
		for _, item := range next {
			if item != normKey {
				kept = append(kept, item)
			}
		}
		next = NormalizePinnedLanDevices(kept)
	case "toggle":
		found := false
		kept := make([]string, 0, len(next))
		for _, item := range next {
			if item == normKey {
				found = true
				continue
			}
			kept = append(kept, item)
		}
		if found {
			next = NormalizePinnedLanDevices(kept)
		} else {
			next = NormalizePinnedLanDevices(append([]string{normKey}, kept...))
		}
	case "replace":
		next = NormalizePinnedLanDevices(keys)
	}

	sPath := a.settingsPath
	candidateSettings := a.currentSettingsLocked()
	candidateSettings.PinnedLanDevices = NormalizePinnedLanDevices(next)
	if strings.TrimSpace(sPath) != "" {
		if err := SaveHelperSettingsAt(sPath, candidateSettings); err != nil {
			a.mu.Unlock()
			return nil, fmt.Errorf("保存收藏置顶设备失败: %w", err)
		}
	}
	a.pinnedLanDevices = candidateSettings.PinnedLanDevices
	next = a.pinnedLanDevices
	a.mu.Unlock()

	if next == nil {
		return []string{}, nil
	}
	out := make([]string, len(next))
	copy(out, next)
	return out, nil
}

func (a *AppController) GetAntiBanGuardStatus() AntiBanGuardStatus {
	if a.antiBan == nil {
		return AntiBanGuardStatus{
			RiskLevel:          "ok",
			ActiveApps:         []HighRiskDesktopApp{},
			Reasons:            []string{},
			RecommendedActions: []AntiBanAction{},
		}
	}
	var conflictingAdapters []DeviceEnvVPNAdapter
	var routerEnvAlerts []DeviceEnvAlertNotice
	if a.deviceEnv != nil {
		lastSnap := a.deviceEnv.Snapshot()
		conflictingAdapters = lastSnap.VPNTunAdapters
		routerEnvAlerts = a.deviceEnv.LastAlerts()
	}
	var feedAlerts []DesktopAlertItem
	if a.feed != nil {
		feedAlerts = a.feed.Snapshot().Alerts
	}
	return a.antiBan.Evaluate(conflictingAdapters, routerEnvAlerts, feedAlerts)
}

func (a *AppController) SnoozeAntiBanGuard(minutes int) time.Time {
	if a.antiBan == nil {
		return time.Time{}
	}
	if minutes <= 0 {
		minutes = int(DefaultAntiBanSnoozeDuration / time.Minute)
	} else if minutes > MaxAntiBanSnoozeMinutes {
		minutes = MaxAntiBanSnoozeMinutes
	}
	return a.antiBan.Snooze(time.Duration(minutes) * time.Minute)
}

func (a *AppController) CleanHostsConflicts() (HostsCleanResult, error) {
	if !a.hostsCleanOpBusy.CompareAndSwap(false, true) {
		return HostsCleanResult{}, ErrHostsCleanOpInProgress
	}
	defer a.hostsCleanOpBusy.Store(false)

	if err := cleanHostsConflictsElevatedFn(); err != nil {
		return HostsCleanResult{}, err
	}
	return HostsCleanResult{
		OK:             true,
		DNSFlushed:     true,
		CleanedDomains: []string{},
		Message:        "已备份原 hosts 文件、注释冲突 AI 域名条目并刷新本机 DNS 缓存。",
	}, nil
}

func (a *AppController) SyncEnvMode(ctx context.Context, mode EnvSyncMode) EnvSyncApplyResult {
	return a.SyncEnvModeWithRegion(ctx, mode, "")
}

func (a *AppController) SyncEnvModeWithRegion(ctx context.Context, mode EnvSyncMode, regionOverride string) EnvSyncApplyResult {
	if strings.TrimSpace(regionOverride) != "" {
		if _, err := a.SetTargetRegion(regionOverride); err != nil {
			return EnvSyncApplyResult{
				OK:    false,
				Mode:  mode,
				Error: err.Error(),
			}
		}
	}

	a.mu.RLock()
	ip := a.routerIP
	port := a.routerPort
	useRegion := a.targetRegion
	tray := a.tray
	var creds *PairingCache
	if a.creds != nil {
		cp := *a.creds
		creds = &cp
	}
	a.mu.RUnlock()

	res := ApplyEnvSyncModeWithOptions(ctx, mode, useRegion, ip, port, creds, a.isOnCairnLAN())
	if tray != nil {
		if res.OK {
			body := fmt.Sprintf("%s：时区 %s，区域 %s（不动输入法与 Wi-Fi）", res.ModeLabel, res.Plan.TargetTimezone, res.Plan.TargetCulture)
			if res.SignOutRequired && res.Plan.TargetUILanguage != "" {
				body = fmt.Sprintf("时区 %s 与区域 %s 已即时生效；系统界面语言已设为 %s（注销并重新登录后全局生效）", res.Plan.TargetTimezone, res.Plan.TargetCulture, res.Plan.TargetUILanguage)
			}
			tray.RequestUpdate(AppNameCN+" · 环境已对齐", body)
		} else if res.Cancelled {
			tray.RequestUpdate(AppNameCN+" · 已取消切换", "您取消了管理员权限授权（UAC），系统时区未变更。")
		} else {
			tray.RequestUpdate(AppNameCN+" · 环境对齐未完成", res.Error)
		}
	}
	if res.OK {
		// If environment timezone was aligned, clear any stale timezone preflight warning banner
		a.preflight.DismissActiveAlert()
	}
	return res
}

// DetectUniversalCodeType identifies the protocol scheme of a pasted Cairn code.
func DetectUniversalCodeType(raw string) string {
	parsed := ParseUnifiedConnectInput(raw)
	return parsed.Kind
}

// UniversalCodeResult is returned by POST /api/universal-code/apply for cairn-roam://, .cairn, and 8-char pair codes.
type UniversalCodeResult struct {
	OK            bool                 `json:"ok"`
	CodeType      string               `json:"code_type"` // "roam" | "pair_code" | ""
	TypeLabel     string               `json:"type_label,omitempty"`
	Message       string               `json:"message,omitempty"`
	Error         string               `json:"error,omitempty"`
	RoamingResult *RoamingInviteResult `json:"roaming_result,omitempty"`
	Status        *StatusSnapshot      `json:"status,omitempty"`
}

func (a *AppController) ApplyUniversalCode(ctx context.Context, rawCode string) UniversalCodeResult {
	return a.ApplyUniversalCodeWithRouter(ctx, rawCode, "")
}

func (a *AppController) ApplyUniversalCodeWithRouter(ctx context.Context, rawCode, routerIP string) UniversalCodeResult {
	code := strings.TrimSpace(rawCode)
	if code == "" {
		return UniversalCodeResult{
			OK:    false,
			Error: "请输入 8 位配对码、cairn-roam:// 接入码，或导入 .cairn 连接文件",
		}
	}
	parsed := ParseUnifiedConnectInput(code)
	switch parsed.Kind {
	case "roam":
		res, err := a.ApplyRoamingInviteCode(ctx, parsed.Code)
		snap := a.StatusSnapshot()
		if err != nil {
			return UniversalCodeResult{
				OK:            false,
				CodeType:      "roam",
				TypeLabel:     "跨城漫游接入码",
				Error:         err.Error(),
				RoamingResult: res,
				Status:        &snap,
			}
		}
		msg := "已成功通过跨城漫游接入码连接路由器"
		if res != nil && res.Message != "" {
			msg = res.Message
		}
		return UniversalCodeResult{
			OK:            true,
			CodeType:      "roam",
			TypeLabel:     "跨城漫游接入码",
			Message:       msg,
			RoamingResult: res,
			Status:        &snap,
		}
	case "pair_code":
		targetIP := strings.TrimSpace(routerIP)
		if parsed.RouterIP != "" {
			targetIP = parsed.RouterIP
		}
		snap, viaTunnel, err := a.claimPairCodeInternal(ctx, targetIP, parsed.Code)
		if err != nil {
			typeLabel := "局域网配对码"
			if viaTunnel {
				typeLabel = "异地隧道配对码"
			}
			return UniversalCodeResult{
				OK:        false,
				CodeType:  "pair_code",
				TypeLabel: typeLabel,
				Error:     err.Error(),
				Status:    &snap,
			}
		}
		typeLabel := "局域网配对码"
		msg := fmt.Sprintf("已成功通过配对码绑定路由器 (%s)", snap.RouterIP)
		if viaTunnel {
			typeLabel = "异地隧道配对码"
			msg = fmt.Sprintf("已通过已连通的异地隧道完成配对并绑定路由器 (%s)", snap.RouterIP)
		}
		return UniversalCodeResult{
			OK:        true,
			CodeType:  "pair_code",
			TypeLabel: typeLabel,
			Message:   msg,
			Status:    &snap,
		}
	default:
		return UniversalCodeResult{
			OK:    false,
			Error: DiagnoseConnectInputError(code),
		}
	}
}

// ReportConnectImportError records a secondary-instance startup import failure
// into pairMessage and opens the control panel so the user sees a clear explanation.
func (a *AppController) ReportConnectImportError(errMsg string, openPanel bool) {
	msg := strings.TrimSpace(errMsg)
	if msg == "" {
		msg = "导入连接失败：无法识别连接文件或接入码"
	} else if !strings.HasPrefix(msg, "导入连接失败") {
		msg = "导入连接失败：" + msg
	}
	a.setPairingError(msg)

	a.mu.RLock()
	tray := a.tray
	a.mu.RUnlock()
	if tray != nil {
		tray.RequestUpdate(AppNameCN+" · 导入未完成", msg)
	}
	if openPanel {
		go a.OpenPanel()
	}
}

// ImportConnectCodeAsync handles double-clicked .cairn files or cairn-roam:// protocol links.
// It opens the control panel immediately and runs unified auto-detection connection in the background.
func (a *AppController) ImportConnectCodeAsync(rawCode, source string, openPanel bool) {
	a.mu.Lock()
	a.pairMessage = "正在导入连接配置并自动建立连接..."
	tray := a.tray
	a.mu.Unlock()

	if openPanel {
		go a.OpenPanel()
	}

	a.bgWG.Add(1)
	go func() {
		defer a.bgWG.Done()
		ctx, cancel := context.WithTimeout(context.Background(), 55*time.Second)
		defer cancel()
		res := a.ApplyUniversalCode(ctx, rawCode)
		if tray != nil {
			if res.OK {
				msg := res.Message
				if msg == "" {
					msg = "已成功连接到 AI 路由器"
				}
				tray.RequestUpdate(AppNameCN+" · 连接成功", msg)
			} else {
				errMsg := res.Error
				if errMsg == "" {
					errMsg = "自动导入连接失败，请在控制面板重试"
				}
				tray.RequestUpdate(AppNameCN+" · 连接未完成", errMsg)
			}
		}
	}()
}

func (a *AppController) Shutdown() {
	a.shutdownWithMode(a.selfUpdateHandoff.Load())
}

// ShutdownForSelfUpdate tears down local listeners and background goroutines during self-update
// handoff without sending /svc/stop-tun or /svc/guard/disarm to CairnRoamingSvc.
func (a *AppController) ShutdownForSelfUpdate() {
	a.selfUpdateHandoff.Store(true)
	a.shutdownWithMode(true)
}

func (a *AppController) shutdownWithMode(isSelfUpdateHandoff bool) {
	a.shutdownOnce.Do(func() {
		a.mu.Lock()
		a.shuttingDown = true
		pairCancel := a.pairCancel
		a.pairCancel = nil
		bgCancel := a.bgCancel
		a.bgCancel = nil
		panel := a.panel
		a.panel = nil
		disarmFn := a.disarmRoamingSvcFn
		closePanelFn := a.closePanelWindowsFn
		graceDelay := a.shutdownPanelGraceDelay
		a.mu.Unlock()

		// Two-layer graceful panel close on explicit exit (skipped during self-update handoff
		// so the existing panel window stays open and auto-reloads into the new version).
		if !isSelfUpdateHandoff {
			// Layer 1: Notify connected frontend UI immediately via SSE (/api/lifecycle/events)
			// and /api/status shutting_down=true, giving it a brief window to window.close().
			if panel != nil {
				panel.NotifyShuttingDown()
				if graceDelay <= 0 && !isRunningUnderGoTest() {
					graceDelay = 250 * time.Millisecond
				}
				if graceDelay > 0 {
					time.Sleep(graceDelay)
				}
			}
			// Layer 2: Win32 precise WM_CLOSE fallback for standalone panel windows only.
			if closePanelFn != nil {
				closePanelFn()
			} else if !isRunningUnderGoTest() {
				ClosePanelWindows()
			}
		}

		a.stopTunnelExitProbeTimer()
		if a.resumeHeal != nil {
			a.resumeHeal.Stop()
		}
		if a.rdpBridge != nil {
			a.rdpBridge.CloseAll()
		}
		if pairCancel != nil {
			pairCancel()
		}
		if bgCancel != nil {
			bgCancel()
		}

		if panel != nil {
			panel.Close()
		}

		// Wait for all controller-spawned async tasks (catalog sync, roaming check, policy sync, heartbeats)
		// before stopping child managers so no late task writes to disk or restarts a stopped manager.
		a.bgWG.Wait()

		if a.sentinel != nil {
			a.sentinel.Stop()
		}
		if a.sseClient != nil {
			a.sseClient.Stop()
		}
		if a.handshakeMgr != nil {
			a.handshakeMgr.Stop()
		}
		if a.feed != nil {
			a.feed.Stop()
		}
		if a.compute != nil {
			if !isSelfUpdateHandoff {
				drainCtx, drainCancel := context.WithTimeout(context.Background(), 800*time.Millisecond)
				_ = a.compute.NotifyPowerDraining(drainCtx, "app_exit")
				drainCancel()
			}
			a.compute.Stop()
		}
		if a.computeGateway != nil {
			a.computeGateway.Stop()
		}
		if a.aiFacade != nil {
			a.aiFacade.Stop()
		}
		if a.keepAwake != nil {
			_ = a.keepAwake.SetActive(false)
		}
		if a.preflight != nil {
			a.preflight.Stop()
		}
		if a.deviceEnv != nil {
			a.deviceEnv.Stop()
		}
		if a.procTel != nil {
			a.procTel.Stop()
		}
		if a.purity != nil {
			a.purity.Stop()
		}
		if a.roaming != nil {
			a.roaming.Stop()
		}
		if a.selfUpdate != nil {
			a.selfUpdate.Stop()
		}
		if a.assistantEngine != nil && a.assistantEngine.KB() != nil {
			a.assistantEngine.KB().Stop()
		}
		if a.roamingIngress != nil {
			a.roamingIngress.StopHeartbeat()
			a.roamingIngress.ResetActiveProtectedConns()
		}
		if a.roamingTunnel != nil {
			if isSelfUpdateHandoff {
				a.roamingTunnel.StopForSelfUpdate()
			} else {
				a.roamingTunnel.Stop()
			}
		}
		// Best-effort disarm of any service-side WFP rules when user explicitly exits CairnHelper.
		// During self-update handoff, the newly spawned CairnHelper owns CairnRoamingSvc's tunnel & WFP guard.
		if !isSelfUpdateHandoff {
			ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
			if disarmFn != nil {
				disarmFn(ctx)
			} else {
				_, _ = NewRoamingServiceClient("", "").DisarmGuard(ctx)
			}
			cancel()
		}
		if a.remoteLan != nil {
			a.remoteLan.Stop()
		}
		if a.workspaces != nil {
			a.workspaces.Shutdown()
		}
		a.stopStage3Services()
	})
}

// activeTunnelEntryForCurrentRouter returns the active roaming tunnel unified entry URL
// ONLY when the active roaming profile belongs to the currently paired router (preventing
// Router B's token from ever being routed through Router A's stale EasyTier tunnel).
func (a *AppController) activeTunnelEntryForCurrentRouter() string {
	if a.roamingTunnel == nil {
		return ""
	}
	entry := strings.TrimRight(strings.TrimSpace(a.roamingTunnel.ActiveUnifiedEntryURL()), "/")
	if entry == "" {
		return ""
	}
	a.mu.RLock()
	curIP := strings.TrimSpace(a.routerIP)
	hasCreds := a.creds != nil && strings.TrimSpace(a.creds.McpToken) != ""
	if a.creds != nil && strings.TrimSpace(a.creds.RouterIP) != "" {
		curIP = strings.TrimSpace(a.creds.RouterIP)
	}
	a.mu.RUnlock()

	if !hasCreds || curIP == "" {
		return entry
	}
	if a.roaming == nil {
		return entry
	}
	prof := a.roaming.HomeProfileWithSecret()
	if prof == nil {
		return ""
	}
	homeIP := strings.TrimSpace(prof.HomeLANIP)
	meshIP := ""
	if prof.EasyTierRoaming != nil {
		meshIP = strings.TrimSpace(prof.EasyTierRoaming.RouterMeshIP)
	}
	if (homeIP != "" && strings.EqualFold(curIP, homeIP)) || (meshIP != "" && strings.EqualFold(curIP, meshIP)) {
		return entry
	}
	return ""
}

// reconcileRoamingProfileForRouterChange stops any active EasyTier tunnel and clears
// cached roaming_profile.json whenever the newly paired or switched router differs
// from the cached HomeLANIP, preventing stale MAC (gateway_mac_mismatch) and stale
// tunnel hijacking even when the new router has remote_lan.enabled == false.
func (a *AppController) reconcileRoamingProfileForRouterChange(targetIP string) {
	newIP := strings.TrimSpace(targetIP)
	if newIP == "" || a.roaming == nil {
		return
	}
	prof := a.roaming.HomeProfileWithSecret()
	if prof == nil {
		return
	}
	oldIP := strings.TrimSpace(prof.HomeLANIP)
	meshIP := ""
	if prof.EasyTierRoaming != nil {
		meshIP = strings.TrimSpace(prof.EasyTierRoaming.RouterMeshIP)
	}
	if oldIP != "" && (strings.EqualFold(oldIP, newIP) || (meshIP != "" && strings.EqualFold(meshIP, newIP))) {
		return
	}
	if a.roamingTunnel != nil {
		a.roamingTunnel.ResetForRouterSwitch()
	}
	_ = a.roaming.ClearHomeProfile()
}

// reconnectOrRestartSentinel wakes an active ToolBusSentinel or restarts it when it has
// previously exited on BusStateAuthExpired while valid credentials are present.
func (a *AppController) reconnectOrRestartSentinel() {
	if a.sentinel == nil {
		return
	}
	a.mu.Lock()
	st := a.busState
	var credsCopy *PairingCache
	if a.creds != nil && strings.TrimSpace(a.creds.McpToken) != "" {
		cp := *a.creds
		credsCopy = &cp
	}
	if st == BusStateAuthExpired && credsCopy != nil {
		a.busState = BusStateConnecting
		a.busDetail = fmt.Sprintf("正在重连路由器 (%s)...", credsCopy.RouterIP)
		a.mu.Unlock()
		a.sentinel.Start(*credsCopy, nil)
		return
	}
	a.mu.Unlock()
	a.sentinel.TriggerReconnect()
}

func (a *AppController) TriggerRouterReconnect() StatusSnapshot {
	a.reconnectOrRestartSentinel()
	if a.roaming != nil {
		a.roaming.ProbeNow()
	}
	if a.remoteLan != nil {
		a.remoteLan.ReconnectLastAsync()
	}
	return a.StatusSnapshot()
}

func (a *AppController) GetRemoteLanStatus() RemoteLanStatusSnapshot {
	if a.remoteLan == nil {
		return RemoteLanStatusSnapshot{OK: false, Routers: []RemoteLanRouterView{}, QuickServices: []RemoteLanQuickService{}, TrafficMode: RemoteLanTrafficLAN}
	}
	a.mu.RLock()
	paired := a.creds != nil && strings.TrimSpace(a.creds.McpToken) != ""
	busDisconnected := a.busState == BusStateDisconnected
	a.mu.RUnlock()
	if paired && busDisconnected && a.roaming != nil {
		tunnelLive := false
		if a.roamingTunnel != nil {
			q := a.roamingTunnel.QuickState()
			tunnelLive = q.TunnelConnected || q.TunActive
		}
		if !tunnelLive && a.roaming.Status().State == RoamingStateRoamingExposed {
			a.remoteLan.MarkOfflineIfUnreachable("路由器离线且漫游隧道未连通")
		}
	}
	return a.remoteLan.StatusSnapshot()
}

func (a *AppController) PairRemoteLanRouter(ctx context.Context, routerURL, pairCode string) (RemoteLanStatusSnapshot, error) {
	if a.remoteLan == nil {
		return RemoteLanStatusSnapshot{OK: false}, fmt.Errorf("异地组网模块未初始化")
	}
	snap, err := a.remoteLan.Pair(ctx, routerURL, pairCode)
	a.requestTrayRefresh()
	return snap, err
}

func (a *AppController) ConnectRemoteLanRouter(ctx context.Context, routerID string) (RemoteLanStatusSnapshot, error) {
	if a.remoteLan == nil {
		return RemoteLanStatusSnapshot{OK: false}, fmt.Errorf("异地组网模块未初始化")
	}
	snap, err := a.remoteLan.Connect(ctx, routerID)
	a.requestTrayRefresh()
	return snap, err
}

func (a *AppController) DisconnectRemoteLanRouter() RemoteLanStatusSnapshot {
	if a.remoteLan == nil {
		return RemoteLanStatusSnapshot{OK: false}
	}
	snap := a.remoteLan.Disconnect()
	a.requestTrayRefresh()
	return snap
}

func (a *AppController) UnbindRemoteLanRouter(routerID string) (RemoteLanStatusSnapshot, error) {
	if a.remoteLan == nil {
		return RemoteLanStatusSnapshot{OK: false}, fmt.Errorf("异地组网模块未初始化")
	}
	snap, err := a.remoteLan.Unbind(routerID)
	a.requestTrayRefresh()
	return snap, err
}

func (a *AppController) SetRemoteLanTrafficMode(ctx context.Context, mode string) (RemoteLanStatusSnapshot, error) {
	if a.remoteLan == nil {
		return RemoteLanStatusSnapshot{OK: false}, fmt.Errorf("异地组网模块未初始化")
	}
	snap, err := a.remoteLan.SetTrafficMode(ctx, mode)
	a.requestTrayRefresh()
	return snap, err
}

func (a *AppController) SetRemoteLanAutoConnectLast(enabled bool) RemoteLanStatusSnapshot {
	if a.remoteLan == nil {
		return RemoteLanStatusSnapshot{OK: false}
	}
	return a.remoteLan.SetAutoConnectLast(enabled)
}

func (a *AppController) LaunchRemoteLanQuickService(serviceID, protocol, target string) (string, error) {
	if a.remoteLan == nil {
		return "", fmt.Errorf("异地组网模块未初始化")
	}
	return a.remoteLan.LaunchQuickService(serviceID, protocol, target)
}
