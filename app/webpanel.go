package main

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

//go:embed assets/icon128.png
var embeddedBrandLogoPNG []byte

//go:embed assets/cairn.ico
var embeddedBrandIconICO []byte

const (
	DefaultWebPanelPort              = 18618
	defaultWebPanelListenRetryWindow = 3 * time.Second
	defaultWebPanelListenRetryStep   = 100 * time.Millisecond
)

var (
	webPanelListenRetryTimeout  = defaultWebPanelListenRetryWindow
	webPanelListenRetryInterval = defaultWebPanelListenRetryStep
)

// listenPreferredPanelAddr tries to bind 127.0.0.1:<port> with bounded retries so
// a newly started process after self-update can seamlessly inherit the fixed port
// as soon as the exiting old process releases it. If the preferred port stays
// occupied past retryTimeout, it falls back to 127.0.0.1:0.
func listenPreferredPanelAddr(port int, retryTimeout, retryInterval time.Duration) (net.Listener, error) {
	if port <= 0 {
		return net.Listen("tcp", "127.0.0.1:0")
	}
	if retryInterval <= 0 {
		retryInterval = defaultWebPanelListenRetryStep
	}
	addr := fmt.Sprintf("127.0.0.1:%d", port)
	ln, err := net.Listen("tcp", addr)
	if err == nil {
		return ln, nil
	}
	if retryTimeout > 0 {
		deadline := time.Now().Add(retryTimeout)
		for time.Now().Before(deadline) {
			remaining := time.Until(deadline)
			sleepFor := retryInterval
			if remaining < sleepFor {
				sleepFor = remaining
			}
			if sleepFor > 0 {
				time.Sleep(sleepFor)
			}
			ln, err = net.Listen("tcp", addr)
			if err == nil {
				return ln, nil
			}
		}
	}
	return net.Listen("tcp", "127.0.0.1:0")
}

type WebPanelServer struct {
	app              *AppController
	listener         net.Listener
	server           *http.Server
	url              string
	port             int
	ipcToken         string
	runtimePath      string
	lastActivityUnix atomic.Int64
	onboardEnvFn     func() PathsEnv
	onboardExePath   string
	wizardOnce       sync.Once
	wizard           *OnboardWizardEngine
	tftpOnce         sync.Once
	tftpRecovery     *TFTPRecoveryEngine
	vpsSSHCredCacheOnce sync.Once
	vpsSSHCredCache     *vpsSSHCredCache
	vpsWizardOnce       sync.Once
	vpsWizard           *OnboardVPSWizardEngine
	computeVPSOnce      sync.Once
	computeVPS          *ComputeNodeVPSDeployEngine
	computeVPSAuthOnce  sync.Once
	computeVPSAuth      *ComputeNodeVPSAuthEngine
	telemetryOnce               sync.Once
	telemetry                   *TelemetryFlywheelClient
	routerCookieMu              sync.RWMutex
	routerAdminCookies          map[string][]*http.Cookie
	routerManageBaseURLOverride string
	shutdownCh                  chan struct{}
	shutdownOnce                sync.Once
	closeCh                     chan struct{}
	closeChOnce                 sync.Once
}

func (wp *WebPanelServer) sharedVPSSSHCredCache() *vpsSSHCredCache {
	wp.vpsSSHCredCacheOnce.Do(func() {
		if wp.vpsSSHCredCache == nil {
			wp.vpsSSHCredCache = newVPSSSHCredCache(time.Now)
		}
	})
	return wp.vpsSSHCredCache
}

func resolveWebPanelRuntimePath(app *AppController) string {
	if p := strings.TrimSpace(panelRuntimePathOverride); p != "" {
		return p
	}
	if app != nil && strings.TrimSpace(app.cachePath) != "" {
		defaultCache := filepath.Clean(GetPairingCachePath())
		appCache := filepath.Clean(strings.TrimSpace(app.cachePath))
		if !strings.EqualFold(appCache, defaultCache) {
			return filepath.Join(filepath.Dir(appCache), "panel_runtime.json")
		}
	}
	if isRunningUnderGoTest() {
		return ""
	}
	return GetPanelRuntimePath()
}

func StartWebPanelServer(app *AppController) (*WebPanelServer, error) {
	return StartWebPanelServerOnPort(app, DefaultWebPanelPort)
}

func StartWebPanelServerOnPort(app *AppController, preferredPort int) (*WebPanelServer, error) {
	ln, err := listenPreferredPanelAddr(preferredPort, webPanelListenRetryTimeout, webPanelListenRetryInterval)
	if err != nil {
		return nil, err
	}
	port := 0
	if tcpAddr, ok := ln.Addr().(*net.TCPAddr); ok {
		port = tcpAddr.Port
	}
	wp := &WebPanelServer{
		app:         app,
		listener:    ln,
		url:         fmt.Sprintf("http://%s", ln.Addr().String()),
		port:        port,
		ipcToken:    generatePanelIPCToken(),
		runtimePath: resolveWebPanelRuntimePath(app),
		shutdownCh:  make(chan struct{}),
		closeCh:     make(chan struct{}),
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/", wp.handleIndex)
	mux.HandleFunc("/manual", wp.handleManual)
	mux.HandleFunc("/favicon.png", wp.handleFaviconPNG)
	mux.HandleFunc("/favicon.ico", wp.handleFaviconICO)
	mux.HandleFunc("/api/status", wp.handleStatus)
	mux.HandleFunc("/api/lifecycle/events", wp.handleLifecycleEvents)
	mux.HandleFunc("/api/router/reconnect", wp.handleRouterReconnect)
	mux.HandleFunc("/api/router/open-admin", wp.handleRouterOpenAdmin)
	mux.HandleFunc("/api/pair/start", wp.handlePairStart)
	mux.HandleFunc("/api/pair/silent", wp.handlePairSilent)
	mux.HandleFunc("/api/pair/password", wp.handlePairWithPassword)
	mux.HandleFunc("/api/pair/code", wp.handlePairCode)
	mux.HandleFunc("/api/doctor", wp.handleDoctor)
	mux.HandleFunc("/api/flush-dns", wp.handleFlushDNS)
	mux.HandleFunc("/api/ai-tools", wp.handleAITools)
	mux.HandleFunc("/api/mcp/sync", wp.handleMcpSync)
	mux.HandleFunc("/api/mcp/inject", wp.handleMcpInject)
	mux.HandleFunc("/api/mcp/remove", wp.handleMcpRemove)
	mux.HandleFunc("/api/mcp/snippet", wp.handleMcpSnippet)
	mux.HandleFunc("/api/autostart", wp.handleAutoStart)
	mux.HandleFunc("/api/desktop/feed", wp.handleDesktopFeed)
	mux.HandleFunc("/api/desktop/action", wp.handleDesktopAction)
	mux.HandleFunc("/api/desktop/dnd", wp.handleDesktopDND)
	mux.HandleFunc("/api/desktop/v1/primitives", wp.handleDesktopV1Primitives)
	mux.HandleFunc("/api/desktop/v1/openai-tools", wp.handleDesktopV1OpenAITools)
	mux.HandleFunc("/api/desktop/v1/execute", wp.handleDesktopV1Execute)
	mux.HandleFunc("/api/desktop/v1/workspaces", wp.handleDesktopV1Workspaces)
	mux.HandleFunc("/api/desktop/v1/approvals", wp.handleDesktopV1Approvals)
	mux.HandleFunc("/api/desktop/v1/approvals/decide", wp.handleDesktopV1ApprovalsDecide)
	mux.HandleFunc("/api/desktop/v1/snapshots", wp.handleDesktopV1Snapshots)
	mux.HandleFunc("/api/desktop/v1/snapshots/rollback", wp.handleDesktopV1SnapshotsRollback)
	mux.HandleFunc("/api/desktop/v1/guard/status", wp.handleDesktopV1GuardStatus)
	mux.HandleFunc("/api/desktop/v1/guard/config", wp.handleDesktopV1GuardConfig)
	mux.HandleFunc("/mcp/local", wp.handleMCPLocal)
	mux.HandleFunc("/api/compute/status", wp.handleComputeStatus)
	mux.HandleFunc("/api/compute/config", wp.handleComputeConfig)
	mux.HandleFunc("/api/compute/selftest", wp.handleComputeSelfTest)
	mux.HandleFunc("/api/compute/launch-login", wp.handleComputeLaunchLogin)
	mux.HandleFunc("/api/compute-gateway/status", wp.handleComputeGatewayStatus)
	mux.HandleFunc("/api/compute-gateway/config", wp.handleComputeGatewayConfig)
	mux.HandleFunc("/api/compute-gateway/reset-token", wp.handleComputeGatewayResetToken)
	mux.HandleFunc("/api/ai-pool/status", wp.handleAIPoolStatus)
	mux.HandleFunc("/api/ai-pool/custom-endpoints", wp.handleAIPoolCustomEndpoints)
	mux.HandleFunc("/api/autopilot/status", wp.handleAutopilotStatus)
	mux.HandleFunc("/api/autopilot/diagnose", wp.handleAutopilotDiagnose)
	mux.HandleFunc("/api/autopilot/fix", wp.handleAutopilotFix)
	mux.HandleFunc("/api/preflight/status", wp.handlePreflightStatus)
	mux.HandleFunc("/api/preflight/config", wp.handlePreflightConfig)
	mux.HandleFunc("/api/preflight/check", wp.handlePreflightCheck)
	mux.HandleFunc("/api/preflight/dismiss", wp.handlePreflightDismiss)
	mux.HandleFunc("/api/workspaces/status", wp.handleWorkspacesStatus)
	mux.HandleFunc("/api/workspaces/save", wp.handleWorkspacesSave)
	mux.HandleFunc("/api/workspaces/delete", wp.handleWorkspacesDelete)
	mux.HandleFunc("/api/workspaces/launch", wp.handleWorkspacesLaunch)
	mux.HandleFunc("/api/processes/status", wp.handleProcessesStatus)
	mux.HandleFunc("/api/processes/config", wp.handleProcessesConfig)
	mux.HandleFunc("/api/purity/status", wp.handlePurityStatus)
	mux.HandleFunc("/api/purity/config", wp.handlePurityConfig)
	mux.HandleFunc("/api/purity/run", wp.handlePurityRun)
	mux.HandleFunc("/api/quartet/l7-signal", wp.handleQuartetL7Signal)
	mux.HandleFunc("/api/roaming/status", wp.handleRoamingStatus)
	mux.HandleFunc("/api/roaming/rebind-home", wp.handleRoamingRebindHome)
	mux.HandleFunc("/api/roaming/sync-from-router", wp.handleRoamingSyncFromRouter)
	mux.HandleFunc("/api/roaming/guard/status", wp.handleRoamingGuardStatus)
	mux.HandleFunc("/api/roaming/guard/config", wp.handleRoamingGuardConfig)
	mux.HandleFunc("/api/roaming/away-prompt/dismiss", wp.handleRoamingAwayPromptDismiss)
	mux.HandleFunc("/api/roaming/invite/apply", wp.handleRoamingInviteApply)
	mux.HandleFunc("/api/roaming/tunnel/status", wp.handleRoamingTunnelStatus)
	mux.HandleFunc("/api/roaming/tunnel/config", wp.handleRoamingTunnelConfig)
	mux.HandleFunc("/api/roaming/tunnel/download-engine", wp.handleRoamingTunnelDownloadEngine)
	mux.HandleFunc("/api/roaming/upgrade-full-tunnel", wp.handleRoamingUpgradeFullTunnel)
	mux.HandleFunc("/api/roaming-service/status", wp.handleRoamingTunnelStatus)
	mux.HandleFunc("/api/roaming-service/install", wp.handleRoamingServiceInstall)
	mux.HandleFunc("/api/roaming-service/toggle", wp.handleRoamingServiceToggle)
	mux.HandleFunc("/api/roaming-service/retry", wp.handleRoamingServiceRetry)
	mux.HandleFunc("/api/roaming-service/uninstall", wp.handleRoamingServiceUninstall)
	mux.HandleFunc("/api/roaming-service/diagnose-rdp", wp.handleRoamingServiceDiagnoseRDP)
	mux.HandleFunc("/api/universal-code/apply", wp.handleUniversalCodeApply)
	mux.HandleFunc("/api/connect/import", wp.handleConnectImport)
	mux.HandleFunc("/api/env/status", wp.handleEnvStatus)
	mux.HandleFunc("/api/env/region", wp.handleEnvRegion)
	mux.HandleFunc("/api/env/sync", wp.handleEnvSync)
	mux.HandleFunc("/api/env/open-lang-settings", wp.handleEnvOpenLangSettings)
	mux.HandleFunc("/api/env/signout", wp.handleEnvSignOut)
	mux.HandleFunc("/api/update/status", wp.handleUpdateStatus)
	mux.HandleFunc("/api/update/check", wp.handleUpdateCheck)
	mux.HandleFunc("/api/update/apply", wp.handleUpdateApply)
	mux.HandleFunc("/api/client-sync/overview", wp.handleClientSyncOverview)
	mux.HandleFunc("/api/client-sync/apply", wp.handleClientSyncApply)
	mux.HandleFunc("/api/client-sync/pair-poll", wp.handleClientSyncPairPoll)
	mux.HandleFunc("/api/client-sync/pair-complete", wp.handleClientSyncPairComplete)
	mux.HandleFunc("/api/ai-facade/status", wp.handleAIFacadeStatus)
	mux.HandleFunc("/api/ai-facade/probe", wp.handleAIFacadeProbe)
	mux.HandleFunc("/api/ai-facade/config", wp.handleAIFacadeConfig)
	mux.HandleFunc("/api/ai-tools-switch/status", wp.handleAIToolsSwitchStatus)
	mux.HandleFunc("/api/ai-tools-switch/claude/mode", wp.handleAIToolsSwitchClaudeMode)
	mux.HandleFunc("/api/ai-tools-switch/claude/restore", wp.handleAIToolsSwitchClaudeRestore)
	mux.HandleFunc("/api/ai-tools-switch/workbuddy/connect", wp.handleAIToolsSwitchWorkBuddyConnect)
	mux.HandleFunc("/api/ai-tools-switch/workbuddy/restore", wp.handleAIToolsSwitchWorkBuddyRestore)
	mux.HandleFunc("/api/routers", wp.handleSavedRoutersList)
	mux.HandleFunc("/api/routers/discover", wp.handleRoutersDiscover)
	mux.HandleFunc("/api/routers/probe", wp.handleRoutersProbe)
	mux.HandleFunc("/api/routers/select-best", wp.handleRoutersSelectBest)
	mux.HandleFunc("/api/routers/switch", wp.handleSavedRouterSwitch)
	mux.HandleFunc("/api/routers/delete", wp.handleSavedRouterDelete)
	mux.HandleFunc("/api/plugins/push-local", wp.handlePluginPushLocal)
	mux.HandleFunc("/api/lan/devices", wp.handleLanDevices)
	mux.HandleFunc("/api/tools/launch-rdp", wp.handleLaunchRDP)
	mux.HandleFunc("/api/tools/lan", wp.handleToolsLan)
	mux.HandleFunc("/api/tools/wol", wp.handleToolsWOL)
	mux.HandleFunc("/api/tools/rdp", wp.handleToolsRDP)
	mux.HandleFunc("/api/tools/open-service", wp.handleToolsOpenService)
	mux.HandleFunc("/api/remote-lan/status", wp.handleRemoteLanStatus)
	mux.HandleFunc("/api/remote-lan/pair", wp.handleRemoteLanPair)
	mux.HandleFunc("/api/remote-lan/connect", wp.handleRemoteLanConnect)
	mux.HandleFunc("/api/remote-lan/disconnect", wp.handleRemoteLanDisconnect)
	mux.HandleFunc("/api/remote-lan/unbind", wp.handleRemoteLanUnbind)
	mux.HandleFunc("/api/remote-lan/traffic-mode", wp.handleRemoteLanTrafficMode)
	mux.HandleFunc("/api/remote-lan/auto-connect", wp.handleRemoteLanAutoConnect)
	mux.HandleFunc("/api/remote-lan/quick-service/launch", wp.handleRemoteLanQuickServiceLaunch)
	mux.HandleFunc("/api/repair/status", wp.handleRepairStatus)
	mux.HandleFunc("/api/repair/proxy", wp.handleRepairProxy)
	mux.HandleFunc("/api/repair/env-proxy", wp.handleRepairEnvProxy)
	mux.HandleFunc("/api/repair/dns", wp.handleRepairDNS)
	mux.HandleFunc("/api/repair/restore", wp.handleRepairRestore)
	mux.HandleFunc("/api/repair/open-net-panel", wp.handleRepairOpenNetPanel)
	mux.HandleFunc("/api/repair/open-hosts-dir", wp.handleRepairOpenHostsDir)
	mux.HandleFunc("/api/fix/dns-conflict/status", wp.handleFixDNSConflictStatus)
	mux.HandleFunc("/api/fix/dns-conflict", wp.handleFixDNSConflict)
	mux.HandleFunc("/api/fix/dns-conflict/restore", wp.handleFixDNSConflictRestore)
	mux.HandleFunc("/api/anti-risk/alerts", wp.handleAntiRiskAlerts)
	mux.HandleFunc("/api/anti-risk/snooze", wp.handleAntiRiskSnooze)
	mux.HandleFunc("/api/anti-risk/dismiss", wp.handleAntiRiskDismiss)
	mux.HandleFunc("/api/anti-risk/clean-hosts", wp.handleAntiRiskCleanHosts)
	mux.HandleFunc("/api/settings/trusted-adapters", wp.handleTrustedVirtualAdapters)
	mux.HandleFunc("/api/settings/pinned-lan-devices", wp.handlePinnedLanDevices)
	mux.HandleFunc("/api/settings/router-passcode", wp.handleSettingsRouterPasscode)
	mux.HandleFunc("/api/settings/router-passcode/reveal", wp.handleSettingsRouterPasscodeReveal)
	mux.HandleFunc("/api/antiban/snooze", wp.handleAntiBanSnooze)
	mux.HandleFunc("/api/ai/chat", wp.handleAIChat)
	mux.HandleFunc("/api/ai/capture-screen", wp.handleAICaptureScreen)
	mux.HandleFunc("/api/ai/plan/confirm", wp.handleAIPlanConfirm)
	mux.HandleFunc("/api/ai/rollback", wp.handleAIRollback)
	mux.HandleFunc("/api/diag/full-report", wp.handleDiagFullReport)
	mux.HandleFunc("/api/diag/auto-fix", wp.handleDiagAutoFix)
	mux.HandleFunc("/api/diag/notify-admin", wp.handleDiagNotifyAdmin)
	mux.HandleFunc("/api/joint-diag", wp.handleJointDiag)
	mux.HandleFunc("/api/dev-proxy/status", wp.handleDevProxyStatus)
	mux.HandleFunc("/api/dev-proxy/clean", wp.handleDevProxyClean)
	mux.HandleFunc("/api/dev-proxy/restore", wp.handleDevProxyRestore)
	mux.HandleFunc("/api/isolation/ports", wp.handleIsolationPorts)
	mux.HandleFunc("/api/isolation/launch", wp.handleIsolationLaunch)
	mux.HandleFunc("/api/synergy/plugins", wp.handleSynergyPlugins)
	mux.HandleFunc("/api/synergy/clipboard/push", wp.handleSynergyClipboardPush)
	mux.HandleFunc("/api/synergy/clipboard/pull", wp.handleSynergyClipboardPull)
	mux.HandleFunc("/api/synergy/wol/wake", wp.handleSynergyWolWake)
	mux.HandleFunc("/api/synergy/quickdrop/upload", wp.handleSynergyQuickDropUpload)
	mux.HandleFunc("/api/assistant/query", wp.handleAssistantQuery)
	mux.HandleFunc("/api/assistant/feedback", wp.handleAssistantFeedback)
	mux.HandleFunc("/api/assistant/kb/status", wp.handleAssistantKBStatus)
	mux.HandleFunc("/api/assistant/kb/refresh", wp.handleAssistantKBRefresh)
	mux.HandleFunc("/api/intent/plan", wp.handleIntentPlan)
	mux.HandleFunc("/api/intent/quick-recipes", wp.handleIntentQuickRecipes)
	mux.HandleFunc("/api/intent/quick-recipes/run", wp.handleIntentQuickRecipeRun)
	mux.HandleFunc("/api/sandbox/offload", wp.handleSandboxOffload)
	mux.HandleFunc("/api/sandbox/run", wp.handleSandboxRun)
	mux.HandleFunc("/api/ext/inherit-trust", wp.handleExtInheritTrust)
	mux.HandleFunc("/api/ext/trust/pending", wp.handleExtTrustPending)
	mux.HandleFunc("/api/ext/trust/decide", wp.handleExtTrustDecide)
	mux.HandleFunc("/api/local/status", wp.handleLocalStatus)
	mux.HandleFunc("/api/local/pairing/inherit-ext", wp.handleLocalPairingInheritExt)
	mux.HandleFunc("/api/handoff/local", wp.handleHandoffLocal)
	mux.HandleFunc("/api/handoff/status", wp.handleHandoffStatus)
	mux.HandleFunc("/api/capabilities/recipes", wp.handleCapabilitiesRecipes)
	mux.HandleFunc("/api/capabilities/samples", wp.handleCapabilitiesSamples)
	mux.HandleFunc("/api/capabilities/health", wp.handleCapabilitiesHealth)
	mux.HandleFunc("/api/distiller/rules", wp.handleDistillerRules)
	mux.HandleFunc("/api/hotkey/status", wp.handleHotkeyStatus)
	mux.HandleFunc("/api/hotkey/config", wp.handleHotkeyConfig)
	mux.HandleFunc("/api/onboarding/status", wp.handleOnboardingStatus)
	mux.HandleFunc("/api/onboarding/scan", wp.handleOnboardingScan)
	mux.HandleFunc("/api/onboarding/align", wp.handleOnboardingAlign)
	mux.HandleFunc("/api/onboarding/dismiss", wp.handleOnboardingDismiss)
	mux.HandleFunc("/api/onboard/status", wp.handleOnboardStatus)
	mux.HandleFunc("/api/onboard/bootstrap-workbuddy", wp.handleOnboardBootstrapWorkBuddy)
	mux.HandleFunc("/api/onboard/relaunch-workbuddy", wp.handleOnboardRelaunchWorkBuddy)
	mux.HandleFunc("/api/onboard/notice", wp.handleOnboardNotice)
	mux.HandleFunc("/api/onboard/notice/dismiss", wp.handleOnboardNoticeDismiss)
	mux.HandleFunc("/api/onboard/progress", wp.handleOnboardProgress)
	mux.HandleFunc("/api/onboard/offline/probe", wp.handleOnboardOfflineProbe)
	mux.HandleFunc("/api/onboard/offline/static-ip", wp.handleOnboardOfflineStaticIP)
	mux.HandleFunc("/api/onboard/offline/restore-dhcp", wp.handleOnboardOfflineRestoreDHCP)
	mux.HandleFunc("/api/onboard/env-audit", wp.handleOnboardEnvAudit)
	mux.HandleFunc("/api/onboard/env-audit/clean", wp.handleOnboardEnvAuditClean)
	mux.HandleFunc("/api/onboard/diag-summary", wp.handleOnboardDiagSummary)
	mux.HandleFunc("/api/onboard/cudy-flash", wp.handleOnboardCudyFlash)
	mux.HandleFunc("/api/onboard/wizard/start", wp.handleOnboardWizardStart)
	mux.HandleFunc("/api/onboard/wizard/setup-router", wp.handleOnboardWizardSetupRouter)
	mux.HandleFunc("/api/onboard/wizard/status", wp.handleOnboardWizardStatus)
	mux.HandleFunc("/api/onboard/wizard/cancel", wp.handleOnboardWizardCancel)
	mux.HandleFunc("/api/onboard/wizard/reveal-firmware", wp.handleOnboardWizardRevealFirmware)
	mux.HandleFunc("/api/router/manage/status", wp.handleRouterManageStatus)
	mux.HandleFunc("/api/router/manage/auth", wp.handleRouterManageAuth)
	mux.HandleFunc("/api/router/license/claim", wp.handleRouterLicenseClaim)
	mux.HandleFunc("/api/router/license/activate", wp.handleRouterLicenseActivate)
	mux.HandleFunc("/api/router/update/check", wp.handleRouterUpdateCheck)
	mux.HandleFunc("/api/router/update/apply", wp.handleRouterUpdateApply)
	mux.HandleFunc("/api/onboard/tftp/status", wp.handleOnboardTFTPStatus)
	mux.HandleFunc("/api/onboard/tftp/prepare", wp.handleOnboardTFTPPrepare)
	mux.HandleFunc("/api/onboard/tftp/net-prep", wp.handleOnboardTFTPNetPrep)
	mux.HandleFunc("/api/onboard/tftp/start", wp.handleOnboardTFTPStart)
	mux.HandleFunc("/api/onboard/tftp/stop", wp.handleOnboardTFTPStop)
	mux.HandleFunc("/api/onboard/tftp/net-restore", wp.handleOnboardTFTPNetRestore)
	mux.HandleFunc("/api/onboard/tftp/one-click", wp.handleOnboardTFTPOneClick)
	mux.HandleFunc("/api/onboard/vps/start", wp.handleOnboardVPSStart)
	mux.HandleFunc("/api/onboard/vps/status", wp.handleOnboardVPSStatus)
	mux.HandleFunc("/api/onboard/vps/cancel", wp.handleOnboardVPSCancel)
	mux.HandleFunc("/api/onboard/vps/recommend", wp.handleOnboardVPSRecommend)
	mux.HandleFunc("/api/onboard/vps/existing-lines", wp.handleOnboardVPSExistingLines)
	mux.HandleFunc("/api/onboard/vps/rebind-existing", wp.handleOnboardVPSRebindExisting)
	mux.HandleFunc("/api/compute-node/vps/start", wp.handleComputeNodeVPSStart)
	mux.HandleFunc("/api/compute-node/vps/status", wp.handleComputeNodeVPSStatus)
	mux.HandleFunc("/api/compute-node/vps/cancel", wp.handleComputeNodeVPSCancel)
	mux.HandleFunc("/api/compute-node/vps/auth/start", wp.handleComputeNodeVPSAuthStart)
	mux.HandleFunc("/api/compute-node/vps/auth/status", wp.handleComputeNodeVPSAuthStatus)
	mux.HandleFunc("/api/compute-node/vps/auth/submit-code", wp.handleComputeNodeVPSAuthSubmitCode)
	mux.HandleFunc("/api/compute-node/vps/auth/reopen", wp.handleComputeNodeVPSAuthReopen)
	mux.HandleFunc("/api/compute-node/vps/auth/cancel", wp.handleComputeNodeVPSAuthCancel)
	mux.HandleFunc("/api/wifi/random-mac", wp.handleWiFiRandomMACStatus)
	mux.HandleFunc("/api/wifi/disable-random-mac", wp.handleWiFiDisableRandomMAC)
	mux.HandleFunc("/api/value-stats", wp.handleValueStats)
	mux.HandleFunc("/api/profile/roam/export", wp.handleProfileRoamExport)
	mux.HandleFunc("/api/profile/roam/backup", wp.handleProfileRoamBackup)
	mux.HandleFunc("/api/profile/roam/restore", wp.handleProfileRoamRestore)
	mux.HandleFunc("/api/vaults/status", wp.handleVaultsStatus)
	mux.HandleFunc("/api/vaults/create", wp.handleVaultsCreate)
	mux.HandleFunc("/api/vaults/update", wp.handleVaultsUpdate)
	mux.HandleFunc("/api/vaults/delete", wp.handleVaultsDelete)
	mux.HandleFunc("/api/vaults/rebuild-shortcut", wp.handleVaultsRebuildShortcut)
	mux.HandleFunc("/api/vaults/launch", wp.handleVaultsLaunch)
	mux.HandleFunc("/api/vaults/open-additional-clocks", wp.handleVaultsOpenAdditionalClocks)
	mux.HandleFunc("/api/vaults/self-heal-tz", wp.handleVaultsSelfHealTZ)
	mux.HandleFunc("/api/vaults/prepare-extension", wp.handleVaultsPrepareExtension)
	mux.HandleFunc("/api/telemetry/status", wp.handleTelemetryStatus)
	mux.HandleFunc("/api/telemetry/config", wp.handleTelemetryConfig)
	mux.HandleFunc("/api/telemetry/blackbox/preview", wp.handleTelemetryBlackboxPreview)
	mux.HandleFunc("/api/telemetry/blackbox/submit", wp.handleTelemetryBlackboxSubmit)

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Global write-request guard: enforce loopback RemoteAddr, loopback Host (anti-DNS-rebinding),
		// and exact same-origin check when Origin header is present.
		// For /api/desktop/v1/* and /mcp/local, also allow local loopback clients carrying a valid Bearer token
		// while strictly rejecting non-loopback or cross-site malicious Origin.
		if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodOptions {
			if r.URL.Path == "/api/ext/inherit-trust" || r.URL.Path == "/api/local/pairing/inherit-ext" || r.URL.Path == "/api/handoff/local" {
				// Delegated to strict loopback + official browser extension Origin / Bearer Token
				// guards inside handleExtInheritTrust / handleLocalPairingInheritExt / handleHandoffLocal.
			} else if r.URL.Path == "/api/onboard/bootstrap-workbuddy" ||
				r.URL.Path == "/api/onboard/offline/static-ip" ||
				r.URL.Path == "/api/onboard/offline/restore-dhcp" ||
				r.URL.Path == "/api/onboard/env-audit/clean" ||
				r.URL.Path == "/api/onboard/cudy-flash" ||
				r.URL.Path == "/api/onboard/wizard/start" ||
				r.URL.Path == "/api/onboard/wizard/setup-router" ||
				r.URL.Path == "/api/onboard/wizard/cancel" ||
				r.URL.Path == "/api/onboard/wizard/reveal-firmware" ||
				r.URL.Path == "/api/pair/silent" ||
				r.URL.Path == "/api/pair/password" ||
				r.URL.Path == "/api/router/manage/auth" ||
				r.URL.Path == "/api/router/license/claim" ||
				r.URL.Path == "/api/router/license/activate" ||
				r.URL.Path == "/api/router/update/check" ||
				r.URL.Path == "/api/router/update/apply" ||
				r.URL.Path == "/api/onboard/tftp/prepare" ||
				r.URL.Path == "/api/onboard/tftp/net-prep" ||
				r.URL.Path == "/api/onboard/tftp/start" ||
				r.URL.Path == "/api/onboard/tftp/stop" ||
				r.URL.Path == "/api/onboard/tftp/net-restore" ||
				r.URL.Path == "/api/onboard/tftp/one-click" ||
				r.URL.Path == "/api/settings/router-passcode/reveal" ||
				r.URL.Path == "/api/onboard/vps/start" ||
				r.URL.Path == "/api/onboard/vps/cancel" ||
				r.URL.Path == "/api/onboard/vps/rebind-existing" ||
				r.URL.Path == "/api/compute-node/vps/start" ||
				r.URL.Path == "/api/compute-node/vps/cancel" ||
				r.URL.Path == "/api/compute-node/vps/auth/start" ||
				r.URL.Path == "/api/compute-node/vps/auth/submit-code" ||
				r.URL.Path == "/api/compute-node/vps/auth/reopen" ||
				r.URL.Path == "/api/compute-node/vps/auth/cancel" ||
				r.URL.Path == "/api/wifi/disable-random-mac" {
				// Delegated to stricter loopback + Origin/Referer + Sec-Fetch-Site + JSON Content-Type guard inside onboard handlers.
			} else if isDesktopOpenAPIPath(r.URL.Path) {
				if !wp.requireDesktopAPIAuth(w, r) {
					return
				}
			} else if !wp.requireLocalControlOrigin(w, r) {
				return
			}
		}
		// Track local Web panel foreground/recent activity for X-Cairn-Foreground dedup header.
		if r.URL.Path != "/favicon.png" && r.URL.Path != "/favicon.ico" {
			wp.lastActivityUnix.Store(time.Now().Unix())
		}
		mux.ServeHTTP(w, r)
	})

	wp.server = &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
	}

	go func() {
		_ = wp.server.Serve(ln)
	}()

	if wp.runtimePath != "" && wp.port > 0 {
		_ = WritePanelRuntimeInfoAt(wp.runtimePath, PanelRuntimeInfo{
			PID:       os.Getpid(),
			Port:      wp.port,
			URL:       wp.url,
			IPCToken:  wp.ipcToken,
			UpdatedAt: time.Now().Format(time.RFC3339),
		})
	}

	return wp, nil
}

func (wp *WebPanelServer) URL() string {
	return wp.url
}

func (wp *WebPanelServer) IPCToken() string {
	if wp == nil {
		return ""
	}
	return wp.ipcToken
}

// IsRecentlyActive reports whether the local Web panel received user/UI traffic within window.
func (wp *WebPanelServer) IsRecentlyActive(window time.Duration) bool {
	if wp == nil {
		return false
	}
	ts := wp.lastActivityUnix.Load()
	if ts <= 0 {
		return false
	}
	if window <= 0 {
		window = 45 * time.Second
	}
	return time.Since(time.Unix(ts, 0)) <= window
}

// NotifyShuttingDown broadcasts an explicit app-exit signal to all connected panel SSE clients
// so the standalone panel UI can gracefully close itself before the HTTP server shuts down.
func (wp *WebPanelServer) NotifyShuttingDown() {
	if wp == nil || wp.shutdownCh == nil {
		return
	}
	wp.shutdownOnce.Do(func() {
		close(wp.shutdownCh)
	})
}

func (wp *WebPanelServer) handleLifecycleEvents(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	flusher, _ := w.(http.Flusher)
	sendShutdown := func() {
		_, _ = io.WriteString(w, "event: shutdown\ndata: {\"shutting_down\":true}\n\n")
		if flusher != nil {
			flusher.Flush()
		}
	}

	// Fast-path: if shutdown was already signaled, emit immediately and return.
	if wp.shutdownCh != nil {
		select {
		case <-wp.shutdownCh:
			sendShutdown()
			return
		default:
		}
	}
	if wp.closeCh != nil {
		select {
		case <-wp.closeCh:
			return
		default:
		}
	}

	_, _ = io.WriteString(w, ": connected\n\n")
	if flusher != nil {
		flusher.Flush()
	}

	select {
	case <-wp.shutdownCh:
		sendShutdown()
	case <-wp.closeCh:
	case <-r.Context().Done():
	}
}

func (wp *WebPanelServer) Close() {
	if wp.closeCh != nil {
		wp.closeChOnce.Do(func() {
			close(wp.closeCh)
		})
	}
	if wp.tftpRecovery != nil {
		wp.tftpRecovery.StopServer()
	}
	if wp.runtimePath != "" {
		RemovePanelRuntimeInfoIfOwned(wp.runtimePath, os.Getpid(), wp.ipcToken)
	}
	if wp.server != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = wp.server.Shutdown(ctx)
	}
}

func (wp *WebPanelServer) handleFaviconPNG(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(embeddedBrandLogoPNG)
}

func (wp *WebPanelServer) handleFaviconICO(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "image/x-icon")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(embeddedBrandIconICO)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (wp *WebPanelServer) handleStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, wp.app.StatusSnapshot())
}

func (wp *WebPanelServer) handleRouterReconnect(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	snap := wp.app.TriggerRouterReconnect()
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"status": snap,
	})
}

func (wp *WebPanelServer) handleRouterOpenAdmin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireOnboardSameOrigin(w, r, true) {
		return
	}
	var req struct {
		Hash string  `json:"hash"`
		URL  *string `json:"url"`
	}
	if r.Body != nil {
		if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求参数格式无效"})
			return
		}
	}
	if req.URL != nil {
		targetURL, statusCode, err := wp.app.ResolveExternalOrRouterURL(*req.URL, wp.port)
		if err != nil {
			writeJSON(w, statusCode, map[string]any{
				"ok":    false,
				"code":  "INVALID_BROWSER_URL",
				"error": err.Error(),
			})
			return
		}
		openRouterAdminURLFn(targetURL)
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":  true,
			"url": targetURL,
		})
		return
	}
	targetURL, statusCode, err := wp.app.ResolveRouterAdminURL(req.Hash)
	if err != nil {
		code := "OPEN_ADMIN_FAILED"
		if statusCode == http.StatusForbidden {
			code = "FORBIDDEN_READONLY"
		} else if statusCode == http.StatusBadRequest {
			code = "INVALID_ADMIN_HASH"
		}
		writeJSON(w, statusCode, map[string]any{
			"ok":    false,
			"code":  code,
			"error": err.Error(),
		})
		return
	}
	openRouterAdminURLFn(targetURL)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":  true,
		"url": targetURL,
	})
}

func (wp *WebPanelServer) handlePairStart(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	var req struct {
		RouterIP string `json:"router_ip"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	if err := wp.app.StartWebApprovalPairing(req.RouterIP); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"status": wp.app.StatusSnapshot(),
	})
}

func (wp *WebPanelServer) handlePairSilent(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireOnboardSameOrigin(w, r, true) {
		return
	}
	var req struct {
		RouterIP string `json:"router_ip"`
	}
	if raw, err := io.ReadAll(io.LimitReader(r.Body, 4096)); err == nil && len(bytes.TrimSpace(raw)) > 0 {
		_ = json.Unmarshal(raw, &req)
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	res := wp.app.TrySilentLanPair(ctx, req.RouterIP)
	if res.SilentPaired {
		wp.clearRouterAdminCookies("")
	}
	code := http.StatusOK
	if !res.OK {
		code = http.StatusBadRequest
	}
	writeJSON(w, code, res)
}

func (wp *WebPanelServer) handlePairWithPassword(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireOnboardSameOrigin(w, r, true) {
		return
	}
	var req struct {
		RouterIP string `json:"router_ip"`
		Passcode string `json:"passcode"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求格式错误"})
		return
	}
	if strings.TrimSpace(req.Passcode) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请输入路由器管理密码"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()
	snap, err := wp.app.PairWithRouterPassword(ctx, req.RouterIP, req.Passcode)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"ok":     false,
			"error":  err.Error(),
			"status": snap,
		})
		return
	}
	wp.clearRouterAdminCookies("")
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"message": "已通过管理密码完成 1 秒配对",
		"status":  snap,
	})
}

func (wp *WebPanelServer) handlePairCode(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireLocalControlOrigin(w, r) {
		return
	}
	var req struct {
		RouterIP string `json:"router_ip"`
		Code     string `json:"code"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, MaxConnectFileBytes+4096)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid request body"})
		return
	}
	// If user pasted a cairn-roam:// code or .cairn JSON payload here, auto-route through ApplyUniversalCodeWithRouter.
	if parsed := ParseUnifiedConnectInput(req.Code); parsed.Kind == "roam" {
		ctx, cancel := context.WithTimeout(r.Context(), 55*time.Second)
		defer cancel()
		res := wp.app.ApplyUniversalCodeWithRouter(ctx, req.Code, req.RouterIP)
		statusCode := http.StatusOK
		if !res.OK {
			statusCode = http.StatusBadRequest
		}
		writeJSON(w, statusCode, res)
		return
	}
	snap, err := wp.app.ClaimPairCode(req.RouterIP, req.Code)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error(), "status": snap})
		return
	}
	wp.clearRouterAdminCookies("")
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": snap})
}

func (wp *WebPanelServer) handleDoctor(w http.ResponseWriter, r *http.Request) {
	snap := wp.app.StatusSnapshot()
	routerIP := strings.TrimSpace(r.URL.Query().Get("router_ip"))
	if routerIP == "" {
		routerIP = snap.RouterIP
	}
	report := RunNetworkDoctor(r.Context(), routerIP, snap.RouterPort)
	writeJSON(w, http.StatusOK, report)
}

func (wp *WebPanelServer) handleFlushDNS(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	res := FlushDNS(r.Context())
	writeJSON(w, http.StatusOK, res)
}

func (wp *WebPanelServer) handleAITools(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, ScanAITools())
}

func (wp *WebPanelServer) handleMcpSync(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	res, err := wp.app.SyncMcpNow()
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "clients": res})
}

func (wp *WebPanelServer) handleMcpInject(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	var req struct {
		ClientKey string `json:"client_key"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid request body"})
		return
	}
	key := strings.ToLower(strings.TrimSpace(req.ClientKey))
	if key == "" || key == "all" {
		res, err := wp.app.SyncMcpNow()
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "clients": res})
		return
	}
	res, err := wp.app.InjectMcpClient(key)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error(), "result": res})
		return
	}
	if !res.Applied {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": firstNonEmptyStr(res.Error, "写入配置文件失败"), "result": res})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "result": res})
}

func (wp *WebPanelServer) handleMcpRemove(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	var req struct {
		ClientKey string `json:"client_key"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || strings.TrimSpace(req.ClientKey) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请指定要卸载移除的客户端 client_key"})
		return
	}
	res, err := wp.app.RemoveMcpClient(req.ClientKey)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	if !res.Applied {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": firstNonEmptyStr(res.Error, "移除配置失败"), "result": res})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "result": res})
}

func (wp *WebPanelServer) handleMcpSnippet(w http.ResponseWriter, r *http.Request) {
	mcpURL, mcpJSON, err := wp.app.McpSnippet()
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"mcp_url":  mcpURL,
		"mcp_json": mcpJSON,
	})
}

func (wp *WebPanelServer) handleDesktopFeed(w http.ResponseWriter, r *http.Request) {
	refresh := r.URL.Query().Get("refresh") == "1" || strings.EqualFold(r.URL.Query().Get("refresh"), "true")
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	snap := wp.app.GetDesktopFeed(ctx, refresh)
	writeJSON(w, http.StatusOK, snap)
}

func (wp *WebPanelServer) handleDesktopAction(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	var req struct {
		Action string         `json:"action"`
		Params map[string]any `json:"params"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid request body"})
		return
	}
	if strings.TrimSpace(req.Action) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "action 不能为空"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	res := wp.app.ExecuteDesktopAction(ctx, req.Action, req.Params)
	code := http.StatusOK
	if !res.OK {
		code = http.StatusBadRequest
	}
	writeJSON(w, code, res)
}

func (wp *WebPanelServer) handleDesktopDND(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	var req struct {
		Muted *bool `json:"muted"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	var next bool
	if req.Muted != nil {
		next = wp.app.SetNotificationsMuted(*req.Muted)
	} else {
		next = wp.app.ToggleNotificationsMuted()
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "mute_notifications": next})
}

func (wp *WebPanelServer) handleComputeStatus(w http.ResponseWriter, r *http.Request) {
	rescan := r.URL.Query().Get("rescan") == "1" || strings.EqualFold(r.URL.Query().Get("rescan"), "true")
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	writeJSON(w, http.StatusOK, wp.app.GetComputeStatus(ctx, rescan))
}

func (wp *WebPanelServer) handleComputeLaunchLogin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	var req struct {
		EngineID string `json:"engine_id"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求参数格式无效"})
		return
	}
	engID := strings.ToLower(strings.TrimSpace(req.EngineID))
	label, _, loginCmd, ok := OfficialCLIOnboardingInfo(engID)
	if !ok {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "仅支持官方 CLI 引擎登录引导"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	st := wp.app.GetComputeStatus(ctx, false)
	var target *ComputeEngineInfo
	for i := range st.Engines {
		if strings.EqualFold(st.Engines[i].ID, engID) {
			target = &st.Engines[i]
			break
		}
	}
	if target == nil || !target.Installed {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"ok":    false,
			"error": fmt.Sprintf("%s 尚未安装，请先复制官方安装命令到 PowerShell 运行", label),
		})
		return
	}
	if err := LaunchCLILoginTerminal(*target); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{
			"ok":    false,
			"error": fmt.Sprintf("打开登录终端失败：%v", err),
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":        true,
		"engine_id": engID,
		"login_cmd": loginCmd,
		"message":   fmt.Sprintf("已打开 %s 登录终端，完成登录后点击「刷新」即可就绪", label),
	})
}

func (wp *WebPanelServer) handleComputeConfig(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	var req struct {
		Authorized      *bool   `json:"authorized"`
		PreferredEngine *string `json:"preferred_engine"`
		ShareScope      *string `json:"share_scope"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid request body"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	st := wp.app.SetComputeConfigWithScope(ctx, req.Authorized, req.PreferredEngine, req.ShareScope)
	gwSt := wp.app.GetComputeGatewayStatus(ctx)
	poolSt := wp.app.GetLocalAIPoolStatus(ctx, false)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": st, "gateway_status": gwSt, "pool": poolSt})
}

func (wp *WebPanelServer) handleComputeSelfTest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	var req struct {
		Engine string `json:"engine"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	ctx, cancel := context.WithTimeout(r.Context(), 35*time.Second)
	defer cancel()
	res, st := wp.app.RunComputeSelfTest(ctx, req.Engine)
	code := http.StatusOK
	if !res.OK {
		code = http.StatusBadRequest
	}
	writeJSON(w, code, map[string]any{
		"ok":     res.OK,
		"result": res,
		"status": st,
		"error":  res.Error,
	})
}

func (wp *WebPanelServer) handleComputeGatewayStatus(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	writeJSON(w, http.StatusOK, wp.app.GetComputeGatewayStatus(ctx))
}

func (wp *WebPanelServer) handleComputeGatewayConfig(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	var req struct {
		Enabled      *bool `json:"enabled"`
		Port         *int  `json:"port"`
		DisableTools *bool `json:"disable_tools"`
		SessionCache *bool `json:"session_cache"`
		KeepAwake    *bool `json:"keep_awake"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid request body"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	st, err := wp.app.SetComputeGatewayConfig(ctx, req.Enabled, req.Port, req.DisableTools, req.SessionCache, req.KeepAwake)
	bridgeSt := wp.app.GetComputeStatus(ctx, false)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error(), "status": st, "bridge_status": bridgeSt})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": st, "bridge_status": bridgeSt})
}

func (wp *WebPanelServer) handleComputeGatewayResetToken(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	st, err := wp.app.ResetComputeGatewayToken(ctx)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error(), "status": st})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": st})
}

func (wp *WebPanelServer) handlePreflightStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, wp.app.GetPreflightStatus())
}

func (wp *WebPanelServer) handlePreflightConfig(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	var req struct {
		Enabled *bool `json:"enabled"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Enabled == nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "enabled 参数不能为空"})
		return
	}
	st := wp.app.SetPreflightGuardEnabled(*req.Enabled)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": st})
}

func (wp *WebPanelServer) handlePreflightCheck(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	var req struct {
		App string `json:"app"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	res, st := wp.app.RunPreflightCheckNow(ctx, req.App)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"result": res,
		"status": st,
	})
}

func (wp *WebPanelServer) handlePreflightDismiss(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	st := wp.app.DismissPreflightAlert()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": st})
}

func (wp *WebPanelServer) handleWorkspacesStatus(w http.ResponseWriter, r *http.Request) {
	refresh := r.URL.Query().Get("refresh") == "1" || strings.EqualFold(r.URL.Query().Get("refresh"), "true")
	ctx, cancel := context.WithTimeout(r.Context(), 6*time.Second)
	defer cancel()
	writeJSON(w, http.StatusOK, wp.app.GetWorkspaceStatus(ctx, refresh))
}

func (wp *WebPanelServer) handleWorkspacesSave(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	var req WorkspaceProfile
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid request body"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	saved, st, err := wp.app.SaveWorkspace(ctx, req)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error(), "status": st})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "workspace": saved, "status": st})
}

func (wp *WebPanelServer) handleWorkspacesDelete(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	var req struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || strings.TrimSpace(req.ID) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请指定要删除的工作舱 id"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	st, err := wp.app.DeleteWorkspace(ctx, req.ID)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error(), "status": st})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": st})
}

func (wp *WebPanelServer) handleWorkspacesLaunch(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	var req struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || strings.TrimSpace(req.ID) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请指定要启动的工作舱 id"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	item, st, err := wp.app.LaunchWorkspace(ctx, req.ID)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error(), "status": st})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "launched": item, "status": st})
}

func (wp *WebPanelServer) handleRoutersDiscover(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	routers := DiscoverLanRouters(ctx)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"routers": routers,
	})
}

func (wp *WebPanelServer) handleProcessesStatus(w http.ResponseWriter, r *http.Request) {
	refresh := r.URL.Query().Get("refresh") == "1" || strings.EqualFold(r.URL.Query().Get("refresh"), "true")
	ctx, cancel := context.WithTimeout(r.Context(), 6*time.Second)
	defer cancel()
	writeJSON(w, http.StatusOK, wp.app.GetProcessTelemetryStatus(ctx, refresh))
}

func (wp *WebPanelServer) handleProcessesConfig(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	var req struct {
		Enabled *bool `json:"enabled"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Enabled == nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "enabled 参数不能为空"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 6*time.Second)
	defer cancel()
	st := wp.app.SetProcessTelemetryEnabled(ctx, *req.Enabled)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": st})
}

func (wp *WebPanelServer) handlePurityStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, wp.app.GetSlotPurityStatus())
}

func (wp *WebPanelServer) handlePurityConfig(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	var req struct {
		AutoPatrolEnabled *bool `json:"auto_patrol_enabled"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.AutoPatrolEnabled == nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "auto_patrol_enabled 参数不能为空"})
		return
	}
	st := wp.app.SetAutoPurityPatrolEnabled(*req.AutoPatrolEnabled)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": st})
}

func (wp *WebPanelServer) handlePurityRun(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
	defer cancel()
	st, err := wp.app.RunSlotPurityCheck(ctx)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error(), "status": st})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": st})
}

func isAllowedLocalExtensionOrPanelOrigin(origin, reqHost string) bool {
	if origin == "" {
		return true
	}
	low := strings.ToLower(strings.TrimSpace(origin))
	if strings.HasPrefix(low, "chrome-extension://") ||
		strings.HasPrefix(low, "moz-extension://") ||
		strings.HasPrefix(low, "safari-web-extension://") {
		return true
	}
	if reqHost != "" && (low == "http://"+strings.ToLower(reqHost) || low == "https://"+strings.ToLower(reqHost)) {
		return true
	}
	return false
}

func (wp *WebPanelServer) handleQuartetL7Signal(w http.ResponseWriter, r *http.Request) {
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if !isAllowedLocalExtensionOrPanelOrigin(origin, r.Host) {
		writeJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": "仅允许本机成蹊浏览器扩展或本地控制面板上报 L7 信号"})
		return
	}
	if origin != "" {
		w.Header().Set("Access-Control-Allow-Origin", origin)
		w.Header().Set("Access-Control-Allow-Methods", "POST, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
	}
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	var req QuartetL7SignalInput
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid request body"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	rec, err := wp.app.SubmitQuartetL7Signal(ctx, req)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"record": rec,
		"status": wp.app.GetSlotPurityStatus(),
	})
}

func (wp *WebPanelServer) handleRepairStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	writeJSON(w, http.StatusOK, wp.app.GetRepairStatus())
}

func (wp *WebPanelServer) handleRepairProxy(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	res, err := wp.app.RepairSystemProxy()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error(), "result": res})
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (wp *WebPanelServer) handleRepairEnvProxy(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	res, err := wp.app.RepairEnvProxy()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error(), "result": res})
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (wp *WebPanelServer) handleRepairDNS(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	res, err := wp.app.RepairDNSAuto()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error(), "result": res})
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (wp *WebPanelServer) handleRepairRestore(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	res, err := wp.app.RestoreRepairBackup()
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error(), "result": res})
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (wp *WebPanelServer) handleRepairOpenNetPanel(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if err := wp.app.OpenNetworkConnectionsPanel(); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "message": "已打开 Windows 网络连接面板（ncpa.cpl）"})
}

func (wp *WebPanelServer) handleRepairOpenHostsDir(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if err := wp.app.OpenHostsDirectory(); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "message": "已打开 hosts 文件所在目录"})
}

func (wp *WebPanelServer) handleAntiRiskAlerts(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if r.URL.Query().Get("refresh") == "1" || strings.EqualFold(r.URL.Query().Get("refresh"), "true") {
		ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
		_ = wp.app.GetRoamingStatus(ctx, true)
		cancel()
	}
	writeJSON(w, http.StatusOK, wp.app.GetAntiRiskAlerts())
}

func (wp *WebPanelServer) handleAntiRiskSnooze(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	var req struct {
		ID      string `json:"id"`
		Minutes int    `json:"minutes"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid request body"})
		return
	}
	if strings.TrimSpace(req.ID) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "id is required"})
		return
	}
	until := wp.app.SnoozeAntiRiskAlert(req.ID, req.Minutes)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":            true,
		"id":            strings.TrimSpace(req.ID),
		"snoozed_until": until.Format(time.RFC3339),
		"alerts":        wp.app.GetAntiRiskAlerts(),
	})
}

func (wp *WebPanelServer) handleAntiBanSnooze(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	var req struct {
		Minutes int `json:"minutes"`
	}
	if r.Body != nil {
		if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid request body"})
			return
		}
	}
	if req.Minutes <= 0 {
		req.Minutes = int(DefaultAntiBanSnoozeDuration / time.Minute)
	}
	until := wp.app.SnoozeAntiBanGuard(req.Minutes)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":            true,
		"snoozed_until": until.UTC().Format(time.RFC3339),
		"antiban_guard": wp.app.GetAntiBanGuardStatus(),
	})
}

func (wp *WebPanelServer) handleAntiRiskDismiss(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	var req struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid request body"})
		return
	}
	if strings.TrimSpace(req.ID) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "id is required"})
		return
	}
	wp.app.DismissAntiRiskAlert(req.ID)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"id":     strings.TrimSpace(req.ID),
		"alerts": wp.app.GetAntiRiskAlerts(),
	})
}

func (wp *WebPanelServer) handleTrustedVirtualAdapters(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":                       true,
			"trusted_virtual_adapters": wp.app.GetTrustedVirtualAdapters(),
		})
		return
	case http.MethodPost:
		if !wp.requireLocalControlOrigin(w, r) {
			return
		}
		var req struct {
			Action   string   `json:"action"`
			Adapter  string   `json:"adapter"`
			Adapters []string `json:"adapters"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 16*1024)).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid request body"})
			return
		}
		targets := make([]string, 0, len(req.Adapters)+1)
		if s := strings.TrimSpace(req.Adapter); s != "" {
			targets = append(targets, s)
		}
		targets = append(targets, req.Adapters...)
		updated, err := wp.app.UpdateTrustedVirtualAdapters(req.Action, targets)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":                       true,
			"trusted_virtual_adapters": updated,
			"alerts":                   wp.app.GetAntiRiskAlerts(),
			"status":                   wp.app.StatusSnapshot(),
		})
		return
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
}

func (wp *WebPanelServer) handlePinnedLanDevices(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":                 true,
			"pinned_lan_devices": wp.app.GetPinnedLanDevices(),
		})
		return
	case http.MethodPost:
		if !wp.requireLocalControlOrigin(w, r) {
			return
		}
		var req struct {
			Action string   `json:"action"`
			Key    string   `json:"key"`
			Keys   []string `json:"keys"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 16*1024)).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid request body"})
			return
		}
		updated, err := wp.app.UpdatePinnedLanDevices(req.Action, req.Key, req.Keys)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":                 true,
			"pinned_lan_devices": updated,
		})
		return
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
}

func (wp *WebPanelServer) handleAntiRiskCleanHosts(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireLocalControlOrigin(w, r) {
		return
	}
	res, err := wp.app.CleanHostsConflicts()
	if err != nil {
		code := http.StatusBadRequest
		cancelled := false
		if errors.Is(err, ErrHostsCleanOpInProgress) {
			code = http.StatusConflict
		} else if errors.Is(err, ErrHostsCleanElevationCancelled) {
			cancelled = true
		}
		writeJSON(w, code, map[string]any{
			"ok":        false,
			"cancelled": cancelled,
			"error":     err.Error(),
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"message": res.Message,
		"result":  res,
		"alerts":  wp.app.GetAntiRiskAlerts(),
	})
}

func (wp *WebPanelServer) handleAIPoolStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	rescan := r.URL.Query().Get("rescan") == "1" || r.URL.Query().Get("rescan") == "true"
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	st := wp.app.GetLocalAIPoolStatus(ctx, rescan)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":   true,
		"pool": st,
	})
}

func (wp *WebPanelServer) handleAIPoolCustomEndpoints(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireLocalControlOrigin(w, r) {
		return
	}
	var req struct {
		Action   string `json:"action"` // "upsert" | "delete" | "replace"
		ID       string `json:"id"`
		Endpoint *struct {
			ID      string `json:"id"`
			Name    string `json:"name"`
			BaseURL string `json:"base_url"`
			APIKey  string `json:"api_key,omitempty"`
			Model   string `json:"model,omitempty"`
			Tier    string `json:"tier,omitempty"`
			Enabled *bool  `json:"enabled,omitempty"`
		} `json:"endpoint"`
		Endpoints []CustomLocalAIEndpoint `json:"endpoints"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 256*1024)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid request body"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()

	var (
		st  LocalAIPoolStatus
		err error
	)
	switch strings.ToLower(strings.TrimSpace(req.Action)) {
	case "delete":
		st, err = wp.app.DeleteCustomAIEndpoint(ctx, req.ID)
	case "replace":
		st, err = wp.app.SaveCustomAIEndpoints(ctx, req.Endpoints)
	default:
		if req.Endpoint == nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "endpoint is required"})
			return
		}
		enabled := true
		if req.Endpoint.Enabled != nil {
			enabled = *req.Endpoint.Enabled
		}
		ep := CustomLocalAIEndpoint{
			ID:      req.Endpoint.ID,
			Name:    req.Endpoint.Name,
			BaseURL: req.Endpoint.BaseURL,
			APIKey:  req.Endpoint.APIKey,
			Model:   req.Endpoint.Model,
			Tier:    req.Endpoint.Tier,
			Enabled: enabled,
		}
		st, err = wp.app.UpsertCustomAIEndpoint(ctx, ep)
	}
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error(), "pool": st})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":   true,
		"pool": st,
	})
}

func (wp *WebPanelServer) handleAutopilotStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	st := wp.app.GetAutopilotStatus()
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":        true,
		"autopilot": st,
	})
}

func (wp *WebPanelServer) handleAutopilotDiagnose(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireLocalControlOrigin(w, r) {
		return
	}
	var req struct {
		AutoFix bool   `json:"auto_fix"`
		Trigger string `json:"trigger"`
	}
	if r.Body != nil {
		_ = json.NewDecoder(io.LimitReader(r.Body, 16*1024)).Decode(&req)
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	res := wp.app.RunAutopilotDiagnosis(ctx, firstNonEmptyStr(req.Trigger, "manual"), req.AutoFix)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":        res.OK,
		"result":    res,
		"autopilot": wp.app.GetAutopilotStatus(),
	})
}

func (wp *WebPanelServer) handleAutopilotFix(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireLocalControlOrigin(w, r) {
		return
	}
	var req struct {
		Actions []string `json:"actions"`
	}
	if r.Body != nil {
		_ = json.NewDecoder(io.LimitReader(r.Body, 16*1024)).Decode(&req)
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	res := wp.app.RunAutopilotFix(ctx, req.Actions)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":        res.OK,
		"result":    res,
		"autopilot": wp.app.GetAutopilotStatus(),
	})
}

func (wp *WebPanelServer) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write([]byte(panelHeadCSS + panelBodyHTML + panelScriptHTML))
}
