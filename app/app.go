package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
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
	preferredEngine         string
	computeGwEnabled       bool
	computeGwPort          int
	computeGwToken         string
	computeGwDisableTools  bool
	computeGwSessionCache  bool
	computeGwKeepAwake     bool
	computeGwMaxConcurrent int
	preflightEnabled      bool
	procTelEnabled   bool
	autoPurityPatrol  bool
	roamingAutoTunnel bool
	roamingTunMode    bool
	roamingProxyPort  int
	workspacesCfg    []WorkspaceProfile
	savedRouters     []SavedRouterProfile
	creds            *PairingCache
	busState         BusState
	busDetail        string
	pairing          bool
	pairMessage      string
	pairCancel       context.CancelFunc
	lastSync         []McpClientSyncResult
	lastToolCall     string
	panelURL         string

	sentinel       *ToolBusSentinel
	feed           *DesktopFeedManager
	deviceEnv      *DeviceEnvReporter
	compute        *ComputeBridgeManager
	computeGateway *ComputeGatewayServer
	keepAwake      *KeepAwakeGuard
	preflight      *PreflightGuardManager
	workspaces *WorkspaceManager
	procTel    *ProcessTelemetryManager
	purity     *SlotPurityManager
	roaming       *RoamingGuardManager
	roamingTunnel *RoamingTunnelManager
	remoteLan     *RemoteLanManager
	remoteAssist  *RemoteAssistManager
	exitShare     *ExitShareManager
	selfUpdate    *SelfUpdateManager
	clientSync    *ClientConfigSyncManager
	tray          *TrayManager
	panel         *WebPanelServer
	releaseSingle func()

	// Optional test hooks for ApplyRoamingInviteCode / finishPairing
	roamingInviteDirectClientOvr *RouterClient
	roamingInviteWaitTimeout     time.Duration
	syncMcpClientsFn             func(mcpURL, token, serverName string) []McpClientSyncResult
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
		preferredEngine:         savedSettings.PreferredComputeEngine,
		computeGwEnabled:       savedSettings.ComputeGatewayEnabled,
		computeGwPort:          NormalizeComputeGatewayPort(savedSettings.ComputeGatewayPort),
		computeGwToken:         savedSettings.ComputeGatewayToken,
		computeGwDisableTools:  savedSettings.ComputeGatewayDisableTools,
		computeGwSessionCache:  savedSettings.ComputeGatewaySessionCache,
		computeGwKeepAwake:     savedSettings.ComputeGatewayKeepAwake,
		computeGwMaxConcurrent: NormalizeComputeGatewayMaxConcurrent(savedSettings.ComputeGatewayMaxConcurrent),
		preflightEnabled:      savedSettings.PreflightGuardEnabled,
		procTelEnabled:        savedSettings.ProcessTelemetryEnabled,
		autoPurityPatrol:      savedSettings.AutoPurityPatrolEnabled,
		roamingAutoTunnel:     savedSettings.RoamingAutoTunnelEnabled,
		roamingTunMode:        savedSettings.RoamingTunMode,
		roamingProxyPort:      NormalizeRoamingLocalProxyPort(savedSettings.RoamingLocalProxyPort),
		workspacesCfg:         savedSettings.Workspaces,
		savedRouters:          savedSettings.SavedRouters,
		busState:              BusStateDisconnected,
		busDetail:             "未连接成蹊路由器",
	}
	if tokenGenerated && strings.TrimSpace(sPath) != "" {
		_ = SaveHelperSettingsAt(sPath, a.currentSettingsLocked())
	}
	a.sentinel = NewToolBusSentinel(a.clientID, a.clientName, a.onBusStateChanged, a.onBusInvocation)
	a.sentinel.SetDispatcher(a.dispatchBusTool)
	a.feed = NewDesktopFeedManager(a.IsNotificationsMuted, a.onFeedBalloon)
	a.compute = NewComputeBridgeManager(a.clientID, a.clientName, a.GetComputeConfig)
	a.computeGateway = NewComputeGatewayServer(a.compute.EnginesSnapshot, a.compute.RecordExternalAudit)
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
	a.roamingTunnel = NewRoamingTunnelManager(
		a.roamingAutoTunnel,
		a.roamingProxyPort,
		a.getRouterConnSnapshot,
	)
	a.roamingTunnel.SetTunMode(a.roamingTunMode)
	a.roaming.preProbeStopTunnelFn = a.roamingTunnel.StopTunnelForHomeLAN
	a.roaming.onStateEvaluated = a.roamingTunnel.OnRoamingStateChanged
	a.roaming.onHomeLANEntered = func(st RoamingStatus) {
		a.requestTrayRefresh()
		if a.deviceEnv != nil {
			a.deviceEnv.TriggerReport()
		}
		if a.sentinel != nil {
			a.sentinel.TriggerReconnect()
		}
		if a.feed != nil {
			a.feed.TriggerRefresh()
		}
	}
	a.roaming.localTunnelCheckFn = a.roamingTunnel.TunnelReachability
	a.roamingTunnel.SetOnTunnelConnected(func(endpoint string, latencyMs int64) {
		a.roaming.NotifyZeroDriverTunnelConnected(endpoint, latencyMs)
		a.requestTrayRefresh()
		if a.sentinel != nil {
			a.sentinel.TriggerReconnect()
		}
		if a.feed != nil {
			a.feed.TriggerRefresh()
		}
		if a.deviceEnv != nil {
			a.deviceEnv.TriggerReport()
		}
	})
	a.roamingTunnel.SetOnTunnelExited(func() {
		time.AfterFunc(2*time.Second, func() {
			if a.roaming != nil {
				a.roaming.ProbeNow()
			}
		})
	})
	a.roamingTunnel.SetOnStateChanged(a.requestTrayRefresh)
	a.feed.SetActiveEntryResolver(a.roamingTunnel.ActiveUnifiedEntryURL)
	a.sentinel.SetBusBaseResolver(func() string {
		if a.roamingTunnel == nil {
			return ""
		}
		if entry := a.roamingTunnel.ActiveUnifiedEntryURL(); entry != "" {
			return entry + "/api/ai-butler/bus"
		}
		return ""
	})
	a.preflight = NewPreflightGuardManager(
		a.IsPreflightGuardEnabled,
		a.IsNotificationsMuted,
		a.getRouterConnSnapshot,
		a.GetEnvStatus,
		a.onFeedBalloon,
	)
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
		a.IsNotificationsMuted,
		a.onFeedBalloon,
		func() []string { return a.preflight.Status().RunningApps },
		func() bool { return a.roamingTunnel != nil && a.roamingTunnel.Status().TunActive },
	)
	a.deviceEnv.SetActiveEntryResolver(a.roamingTunnel.ActiveUnifiedEntryURL)
	a.selfUpdate = NewSelfUpdateManager(
		a.getRouterConnSnapshot,
		a.getRoamingProxyPort,
		a.onFeedBalloon,
	)
	a.selfUpdate.SetActiveEntryResolver(a.roamingTunnel.ActiveUnifiedEntryURL)
	a.selfUpdate.SetLifecycleHooks(a.releaseSingleInstance, a.RequestAppExit)
	a.clientSync = NewClientConfigSyncManager(
		a.getRouterConnSnapshot,
		a.getRoamingProxyPort,
	)
	a.remoteAssist = NewRemoteAssistManager()
	a.remoteAssist.SetOnStateChanged(a.requestTrayRefresh)
	a.remoteLan = NewRemoteLanManager("", a.clientName, a.onFeedBalloon)
	a.exitShare = NewExitShareManager()
	a.exitShare.SetOnClientStateChanged(a.requestTrayRefresh)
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
	return HelperSettings{
		TargetRegion:               a.targetRegion,
		MuteNotifications:          a.muteNotif,
		ComputeShareAuthorized:     a.computeAuth,
		ComputeShareUserToggled:    a.computeShareUserToggled,
		PreferredComputeEngine:     a.preferredEngine,
		ComputeGatewayEnabled:       a.computeGwEnabled,
		ComputeGatewayPort:          NormalizeComputeGatewayPort(a.computeGwPort),
		ComputeGatewayToken:         a.computeGwToken,
		ComputeGatewayDisableTools:  a.computeGwDisableTools,
		ComputeGatewaySessionCache:  a.computeGwSessionCache,
		ComputeGatewayKeepAwake:     a.computeGwKeepAwake,
		ComputeGatewayMaxConcurrent: NormalizeComputeGatewayMaxConcurrent(a.computeGwMaxConcurrent),
		PreflightGuardEnabled:      a.preflightEnabled,
		ProcessTelemetryEnabled:    a.procTelEnabled,
		AutoPurityPatrolEnabled:    a.autoPurityPatrol,
		RoamingAutoTunnelEnabled:   a.roamingAutoTunnel,
		RoamingTunMode:             a.roamingTunMode,
		RoamingLocalProxyPort:      NormalizeRoamingLocalProxyPort(a.roamingProxyPort),
		Workspaces:                 wsCopy,
		SavedRouters:               srCopy,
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
	a.mu.RLock()
	tray := a.tray
	a.mu.RUnlock()
	if tray != nil {
		tray.RequestQuit()
		return
	}
	a.Shutdown()
}

func (a *AppController) SelfUpdateStatus() SelfUpdateStatus {
	if a.selfUpdate == nil {
		return SelfUpdateStatus{
			CurrentVersion:  AppVersion,
			CurrentBuildTag: AppBuildTag,
			VersionDisplay:  FormatAppVersionDisplay(),
		}
	}
	a.selfUpdate.TriggerAutoCheckIfStale()
	return a.selfUpdate.StatusSnapshot()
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

func (a *AppController) LoadCacheAndConnect() bool {
	go func() {
		if exePath, err := os.Executable(); err == nil && strings.TrimSpace(exePath) != "" {
			CleanupStaleUpdateBackups(exePath)
		}
	}()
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
	if a.remoteLan != nil {
		a.remoteLan.Start()
	}
	a.roaming.Start()
	a.procTel.Start()
	a.purity.Start()

	a.mu.RLock()
	gwCfg := a.buildComputeGatewayConfigLocked(a.computeGwEnabled)
	a.mu.RUnlock()
	_ = a.computeGateway.ApplyConfig(gwCfg)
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
	go a.maybeAutoEnableComputeShareAfterPairing()
	a.compute.Start(*cached, nil)
	go a.workspaces.FetchRouterSlots(context.Background())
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
	if st == BusStateConnected && !a.pairing {
		a.pairMessage = ""
	}
	tray := a.tray
	a.mu.Unlock()

	if tray == nil {
		return
	}

	var bTitle, bBody string
	switch {
	case st == BusStateConnected && prev != BusStateConnected:
		bTitle = AppNameCN + " · 已上线"
		bBody = "三端协同绿灯已点亮，本机已与成蹊路由器安全连接。"
	case st == BusStateAuthExpired && prev != BusStateAuthExpired:
		bTitle = AppNameCN + " · 凭证已失效"
		bBody = "路由器凭证已更新（401），请右键托盘或打开面板点击「一键连接成蹊路由器」重新配对。"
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
	a.mu.RUnlock()

	autoOn, _ := IsAutoStartEnabled()

	in := TrayVisualStateInput{
		BusState:          st,
		Pairing:           pairing,
		PairMessage:       pairMsg,
		RouterIP:          ip,
		AutoStart:         autoOn,
		MuteNotifications: mute,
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
	if a.remoteAssist != nil {
		ra := a.remoteAssist.Status()
		in.RemoteAssistState = ra.State
		in.RemoteAssistRouterName = ra.RouterName
	}
	if a.exitShare != nil {
		ex := a.exitShare.Status().Client
		in.ExitShareClientState = ex.State
		in.ExitShareClientLabel = ex.Label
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
	SavedRouters      []SavedRouterSummary  `json:"saved_routers,omitempty"`
	MaskedToken       string                `json:"masked_token"`
	PairedAt          string                `json:"paired_at"`
	AutoStart         bool                  `json:"auto_start"`
	MuteNotifications bool                  `json:"mute_notifications"`
	AlertCount        int                   `json:"alert_count"`
	ApprovalCount     int                   `json:"approval_count"`
	LastToolCall      string                `json:"last_tool_call"`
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
	ltc := a.lastToolCall
	lsync := a.lastSync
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
		RouterIP:          ip,
		RouterPort:        port,
		RouterURL:         RouterBaseURL(ip, port),
		ClientID:          cid,
		ClientName:        cname,
		BusState:          bst,
		BusDetail:         bdet,
		Pairing:           pairing,
		PairMessage:       pmsg,
		AutoStart:         autoOn,
		MuteNotifications: mute,
		AlertCount:        len(feedSnap.Alerts),
		ApprovalCount:     len(feedSnap.PendingApprovals),
		LastToolCall:      ltc,
		LastSync:          lsync,
	}
	if creds != nil && creds.McpToken != "" {
		snap.HasCreds = true
		snap.Paired = true
		snap.MaskedToken = FormatMaskedToken(creds.McpToken)
		snap.PairedAt = creds.PairedAt
	}
	snap.SavedRouters = a.ListSavedRouters()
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
		out = append(out, SavedRouterSummary{
			ID:         norm.ID,
			Name:       norm.Name,
			RouterIP:   norm.RouterIP,
			RouterPort: norm.RouterPort,
			RouterURL:  RouterBaseURL(norm.RouterIP, norm.RouterPort),
			PairedAt:   norm.PairedAt,
			LastUsedAt: norm.LastUsedAt,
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

	a.sentinel.Start(creds, nil)
	a.feed.Start(creds, nil)
	a.compute.Start(creds, nil)
	go a.workspaces.FetchRouterSlots(context.Background())
	go a.procTel.SyncOnce(context.Background(), true)
	go a.roaming.CheckOnce(context.Background())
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
		OpenURLInBrowser(strings.TrimRight(u, "/") + "/")
	}
}

func (a *AppController) OpenRouterAdmin() {
	a.mu.RLock()
	u := RouterBaseURL(a.routerIP, a.routerPort)
	a.mu.RUnlock()
	OpenURLInBrowser(u)
}

func (a *AppController) StartWebApprovalPairing(targetIP string) error {
	a.mu.Lock()
	if strings.TrimSpace(targetIP) != "" {
		a.routerIP = strings.TrimSpace(targetIP)
	}
	if a.pairCancel != nil {
		a.pairCancel()
	}
	ctx, cancel := context.WithCancel(context.Background())
	a.pairCancel = cancel
	a.pairing = true
	a.pairMessage = "正在向成蹊路由器发起一键配对请求..."
	ip := a.routerIP
	port := a.routerPort
	cid := a.clientID
	cname := a.clientName
	tray := a.tray
	a.mu.Unlock()

	rc := NewRouterClient(ip, port)
	reqID, imm, err := rc.CreatePairRequest(ctx, cid, cname)
	if err != nil {
		cancel()
		a.mu.Lock()
		a.pairing = false
		a.pairMessage = err.Error()
		a.mu.Unlock()
		if tray != nil {
			tray.RequestUpdate(AppNameCN+" · 发起配对失败", err.Error())
		}
		return err
	}
	if imm != nil {
		cancel()
		a.finishPairing(*imm)
		return nil
	}

	a.mu.Lock()
	a.pairMessage = fmt.Sprintf("已发送配对请求（编号 %s），请在路由器网页顶部点击「允许连接」...", reqID)
	a.mu.Unlock()

	if tray != nil {
		tray.RequestUpdate(AppNameCN+" · 等待网页允许", fmt.Sprintf("请在路由器网页 (%s) 顶部点击「允许连接」完成授权。", RouterBaseURL(ip, port)))
	}

	go func() {
		defer cancel()
		creds, waitErr := rc.WaitWebApproval(ctx, reqID, 2*time.Second, time.Duration(DefaultPairSec)*time.Second, func(id, st string) {
			a.mu.Lock()
			a.pairMessage = fmt.Sprintf("等待路由器网页顶部点击「允许连接」（编号 %s）...", id)
			a.mu.Unlock()
			if tray != nil {
				tray.RequestUpdate("", "")
			}
		})
		if waitErr != nil {
			a.mu.Lock()
			a.pairing = false
			a.pairMessage = waitErr.Error()
			a.mu.Unlock()
			if tray != nil {
				tray.RequestUpdate(AppNameCN+" · 配对未完成", waitErr.Error())
			}
			return
		}
		a.finishPairing(creds)
	}()

	return nil
}

func (a *AppController) ClaimPairCode(targetIP, code string) (StatusSnapshot, error) {
	a.mu.Lock()
	if strings.TrimSpace(targetIP) != "" {
		a.routerIP = strings.TrimSpace(targetIP)
	}
	ip := a.routerIP
	port := a.routerPort
	cid := a.clientID
	cname := a.clientName
	a.pairing = true
	a.pairMessage = "正在校验 8 位配对码..."
	a.mu.Unlock()

	rc := NewRouterClient(ip, port)
	creds, err := rc.ClaimPairCode(context.Background(), code, cid, cname)
	if err != nil {
		a.mu.Lock()
		a.pairing = false
		a.pairMessage = err.Error()
		a.mu.Unlock()
		return a.StatusSnapshot(), err
	}
	a.finishPairing(creds)
	return a.StatusSnapshot(), nil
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
	a.lastSync = syncResults
	a.savedRouters = UpsertSavedRouter(a.savedRouters, SavedRouterProfile{
		RouterIP:   creds.RouterIP,
		RouterPort: creds.RouterPort,
		McpToken:   creds.McpToken,
		McpURL:     creds.McpURL,
		BusURL:     creds.BusURL,
		PairedAt:   creds.PairedAt,
		LastUsedAt: time.Now().Format(time.RFC3339),
	})
	sPath := a.settingsPath
	settings := a.currentSettingsLocked()
	tray := a.tray
	a.mu.Unlock()

	if strings.TrimSpace(sPath) != "" {
		_ = SaveHelperSettingsAt(sPath, settings)
	}

	_ = a.maybeAutoEnableComputeShareAfterPairing()

	a.sentinel.Start(creds, nil)
	a.feed.Start(creds, nil)
	a.compute.Start(creds, nil)
	go a.workspaces.FetchRouterSlots(context.Background())
	go a.procTel.SyncOnce(context.Background(), true)
	go a.roaming.CheckOnce(context.Background())

	if tray != nil {
		updatedCnt := 0
		for _, r := range syncResults {
			if r.Applied {
				updatedCnt++
			}
		}
		tray.RequestUpdate(
			AppNameCN+" · 连接成功",
			fmt.Sprintf("已配对成蹊路由器（%s），自动同步 %d 个本机 AI 客户端 MCP。", creds.RouterIP, updatedCnt),
		)
	}
}

func (a *AppController) SyncMcpNow() ([]McpClientSyncResult, error) {
	a.mu.RLock()
	creds := a.creds
	tray := a.tray
	a.mu.RUnlock()

	if creds == nil || strings.TrimSpace(creds.McpToken) == "" {
		return nil, fmt.Errorf("尚未配对成蹊路由器，请先点击「一键连接成蹊路由器」或输入 8 位配对码")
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
		return "", "", fmt.Errorf("尚未配对成蹊路由器，请先点击「一键连接成蹊路由器」或输入 8 位配对码")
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

func (a *AppController) SetComputeConfig(ctx context.Context, authorized *bool, preferredEngine *string) ComputeBridgeStatus {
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
		_ = a.computeGateway.ApplyConfig(gwCfg)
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

func (a *AppController) syncKeepAwake() {
	a.mu.RLock()
	shouldAwake := a.computeGwEnabled && a.computeGwKeepAwake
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
func (a *AppController) maybeAutoEnableComputeShareAfterPairing() bool {
	a.mu.RLock()
	if a.computeShareUserToggled || a.computeAuth || a.computeGwEnabled {
		a.mu.RUnlock()
		return false
	}
	a.mu.RUnlock()

	scanCtx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	engines := a.compute.RefreshEngines(scanCtx)
	cancel()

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
	if a.computeShareUserToggled || a.computeAuth || a.computeGwEnabled {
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
	_ = a.computeGateway.ApplyConfig(gwCfg)
	a.syncKeepAwake()
	if creds != nil && strings.TrimSpace(creds.McpToken) != "" {
		go func(c PairingCache) {
			hbCtx, hbCancel := context.WithTimeout(context.Background(), 6*time.Second)
			defer hbCancel()
			_ = a.compute.SendHeartbeatOnce(hbCtx, c, nil)
		}(*creds)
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
	applyErr := a.computeGateway.ApplyConfig(gwCfg)
	a.syncKeepAwake()
	if creds != nil && strings.TrimSpace(creds.McpToken) != "" {
		go func(c PairingCache) {
			hbCtx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
			defer cancel()
			_ = a.compute.SendHeartbeatOnce(hbCtx, c, nil)
		}(*creds)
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
	applyErr := a.computeGateway.ApplyConfig(gwCfg)
	if creds != nil && strings.TrimSpace(creds.McpToken) != "" {
		go func(c PairingCache) {
			hbCtx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
			defer cancel()
			_ = a.compute.SendHeartbeatOnce(hbCtx, c, nil)
		}(*creds)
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

func (a *AppController) RunVisualDiagnose(ctx context.Context, in VisualDiagnoseInput) VisualDiagnoseResult {
	ip, port, creds := a.getRouterConnSnapshot()
	defaultWS := ""
	if list := a.getWorkspacesSnapshot(); len(list) > 0 {
		defaultWS = list[0].ID
	}
	return RunVisualDiagnose(ctx, in, ip, port, creds, nil, defaultWS)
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

func (a *AppController) GetRoamingTunnelStatus() RoamingTunnelStatus {
	if a.roamingTunnel == nil {
		return RoamingTunnelStatus{}
	}
	return a.roamingTunnel.Status()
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

func (a *AppController) InstallRoamingService() (RoamingTunnelStatus, error) {
	if err := InstallRoamingServiceElevated(); err != nil {
		return a.GetRoamingTunnelStatus(), err
	}
	// Clicking "一键安装并开启原 IP 透明直连" ensures TUN mode and auto-tunnel are enabled immediately,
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

func (a *AppController) UninstallRoamingService() (RoamingTunnelStatus, error) {
	if a.roamingTunnel != nil {
		a.roamingTunnel.ensureServiceTunStoppedIfActive()
	}
	if err := UninstallRoamingServiceElevated(); err != nil {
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
		return McpClientSyncResult{}, fmt.Errorf("尚未配对成蹊路由器，请先点击「一键连接成蹊路由器」或输入 8 位配对码")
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
	return GetEnvSyncStatusWithRegion(ctx, ip, port, creds, useRegion)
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

	res := ApplyEnvSyncModeWithRegion(ctx, mode, useRegion, ip, port, creds)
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

func (a *AppController) GetRemoteAssistStatus() RemoteAssistStatus {
	if a.remoteAssist == nil {
		return RemoteAssistStatus{State: RemoteAssistStateIdle}
	}
	return a.remoteAssist.Status()
}

func (a *AppController) ConnectRemoteAssist(code string) (RemoteAssistStatus, error) {
	if a.remoteAssist == nil {
		return RemoteAssistStatus{State: RemoteAssistStateIdle}, fmt.Errorf("远程协助模块未初始化")
	}
	return a.remoteAssist.Connect(code)
}

func (a *AppController) DisconnectRemoteAssist() RemoteAssistStatus {
	if a.remoteAssist == nil {
		return RemoteAssistStatus{State: RemoteAssistStateIdle}
	}
	return a.remoteAssist.Disconnect()
}

func (a *AppController) GetExitShareStatus() ExitShareCombinedStatus {
	if a.exitShare == nil {
		return ExitShareCombinedStatus{
			Client: ExitShareClientStatus{State: ExitClientStateIdle},
		}
	}
	return a.exitShare.Status()
}

func (a *AppController) StartExitShareServer(cfg ExitShareStartConfig) (ExitShareServerStatus, error) {
	if a.exitShare == nil {
		return ExitShareServerStatus{}, fmt.Errorf("宽带出口共享模块未初始化")
	}
	return a.exitShare.StartServer(cfg)
}

func (a *AppController) StopExitShareServer() ExitShareServerStatus {
	if a.exitShare == nil {
		return ExitShareServerStatus{}
	}
	return a.exitShare.StopServer()
}

func (a *AppController) ConnectExitShare(code string) (ExitShareClientStatus, error) {
	if a.exitShare == nil {
		return ExitShareClientStatus{State: ExitClientStateIdle}, fmt.Errorf("宽带出口借用模块未初始化")
	}
	return a.exitShare.ConnectClient(code)
}

func (a *AppController) DisconnectExitShare() ExitShareClientStatus {
	if a.exitShare == nil {
		return ExitShareClientStatus{State: ExitClientStateIdle}
	}
	return a.exitShare.DisconnectClient()
}

// UniversalCodeResult is returned by POST /api/universal-code/apply for any of
// cairn-roam://, cairn-assist://, or cairn-exit:// codes.
type UniversalCodeResult struct {
	OK               bool                   `json:"ok"`
	CodeType         string                 `json:"code_type"` // "roam" | "assist" | "exit" | ""
	TypeLabel        string                 `json:"type_label,omitempty"`
	Message          string                 `json:"message,omitempty"`
	Error            string                 `json:"error,omitempty"`
	RoamingResult    *RoamingInviteResult   `json:"roaming_result,omitempty"`
	AssistStatus     *RemoteAssistStatus    `json:"assist_status,omitempty"`
	ExitClientStatus *ExitShareClientStatus `json:"exit_client_status,omitempty"`
}

func (a *AppController) ApplyUniversalCode(ctx context.Context, rawCode string) UniversalCodeResult {
	code := strings.TrimSpace(rawCode)
	if code == "" {
		return UniversalCodeResult{
			OK:    false,
			Error: "请粘贴 cairn-roam://（回家漫游）、cairn-assist://（远程帮配）或 cairn-exit://（宽带共享）接入码",
		}
	}
	kind := DetectUniversalCodeType(code)
	switch kind {
	case "roam":
		res, err := a.ApplyRoamingInviteCode(ctx, code)
		if err != nil {
			return UniversalCodeResult{
				OK:            false,
				CodeType:      "roam",
				TypeLabel:     "回家漫游接入码",
				Error:         err.Error(),
				RoamingResult: res,
			}
		}
		msg := "已成功通过回家漫游接入码连接公司路由器"
		if res != nil && res.Message != "" {
			msg = res.Message
		}
		return UniversalCodeResult{
			OK:            true,
			CodeType:      "roam",
			TypeLabel:     "回家漫游接入码",
			Message:       msg,
			RoamingResult: res,
		}
	case "assist":
		st, err := a.ConnectRemoteAssist(code)
		if err != nil {
			return UniversalCodeResult{
				OK:           false,
				CodeType:     "assist",
				TypeLabel:    "远程帮配协助码",
				Error:        err.Error(),
				AssistStatus: &st,
			}
		}
		return UniversalCodeResult{
			OK:           true,
			CodeType:     "assist",
			TypeLabel:    "远程帮配协助码",
			Message:      fmt.Sprintf("已识别为远程帮配协助码，正在连入 %s 管理后台（就绪后自动免密打开）...", st.RouterName),
			AssistStatus: &st,
		}
	case "exit":
		st, err := a.ConnectExitShare(code)
		if err != nil {
			return UniversalCodeResult{
				OK:               false,
				CodeType:         "exit",
				TypeLabel:        "宽带出口共享码",
				Error:            err.Error(),
				ExitClientStatus: &st,
			}
		}
		return UniversalCodeResult{
			OK:               true,
			CodeType:         "exit",
			TypeLabel:        "宽带出口共享码",
			Message:          fmt.Sprintf("已识别为宽带共享码，正在建立「%s」零驱动出口通道（本地 SOCKS5 端口 %d）...", st.Label, st.LocalPort),
			ExitClientStatus: &st,
		}
	default:
		return UniversalCodeResult{
			OK:    false,
			Error: "无法识别该接入码格式：请确认以 cairn-roam://、cairn-assist:// 或 cairn-exit:// 开头",
		}
	}
}

func (a *AppController) Shutdown() {
	a.mu.Lock()
	if a.pairCancel != nil {
		a.pairCancel()
	}
	panel := a.panel
	a.mu.Unlock()

	a.sentinel.Stop()
	a.feed.Stop()
	a.compute.Stop()
	if a.computeGateway != nil {
		a.computeGateway.Stop()
	}
	if a.keepAwake != nil {
		_ = a.keepAwake.SetActive(false)
	}
	a.preflight.Stop()
	if a.deviceEnv != nil {
		a.deviceEnv.Stop()
	}
	a.procTel.Stop()
	a.purity.Stop()
	a.roaming.Stop()
	if a.selfUpdate != nil {
		a.selfUpdate.Stop()
	}
	if a.roamingTunnel != nil {
		a.roamingTunnel.Stop()
	}
	if a.remoteAssist != nil {
		a.remoteAssist.Stop()
	}
	if a.remoteLan != nil {
		a.remoteLan.Stop()
	}
	if a.exitShare != nil {
		a.exitShare.Stop()
	}
	a.workspaces.Shutdown()
	if panel != nil {
		panel.Close()
	}
}

func (a *AppController) GetRemoteLanStatus() RemoteLanStatusSnapshot {
	if a.remoteLan == nil {
		return RemoteLanStatusSnapshot{OK: false, Routers: []RemoteLanRouterView{}, QuickServices: []RemoteLanQuickService{}, TrafficMode: RemoteLanTrafficLAN}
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
