package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

const (
	tftpRecoveryFirewallRuleName = "CairnHelper-TFTP-Recovery"
	tftpDefaultServerIP          = "192.168.1.88"
	tftpDefaultClientIP          = "192.168.1.112"
	tftpDefaultSubnetMask        = "255.255.255.0"
	tftpDefaultFilename          = "recovery.bin"
	tftpFlashCountdownTotalSec   = 150
	tftpMaxLocalFirmwareBytes    = 128 * 1024 * 1024

	TFTPNetPrepFlag    = "--tftp-net-prep"
	TFTPNetRestoreFlag = "--tftp-net-restore"
)

// ErrTFTPElevationCancelled indicates the user clicked "No" on the Windows UAC prompt.
var ErrTFTPElevationCancelled = errors.New("用户取消了管理员授权弹窗")

// TFTPRecoveryPrepareRequest is accepted by POST /api/onboard/tftp/prepare.
type TFTPRecoveryPrepareRequest struct {
	Model          string `json:"model,omitempty"`
	LocalPath      string `json:"local_path,omitempty"`
	ExpectedSHA256 string `json:"expected_sha256,omitempty"`
}

// TFTPRecoveryNetRequest is accepted by POST /api/onboard/tftp/net-prep and /net-restore.
type TFTPRecoveryNetRequest struct {
	AdapterName string `json:"adapter_name,omitempty"`
}

// TFTPRecoveryOneClickRequest is accepted by POST /api/onboard/tftp/one-click.
type TFTPRecoveryOneClickRequest struct {
	Model       string `json:"model,omitempty"`
	AdapterName string `json:"adapter_name,omitempty"`
}

// TFTPRecoveryStatus is returned by GET /api/onboard/tftp/status and action endpoints.
type TFTPRecoveryStatus struct {
	OK                   bool             `json:"ok"`
	Platform             string           `json:"platform"`
	Supported            bool             `json:"supported"`
	Phase                string           `json:"phase"` // "idle" | "firmware_ready" | "net_ready" | "serving" | "transferring" | "flashing_wait" | "restored" | "error"
	DeviceModel          string           `json:"device_model,omitempty"`
	FirmwareReady        bool             `json:"firmware_ready"`
	FirmwareFilename     string           `json:"firmware_filename,omitempty"`
	FirmwareLocalPath    string           `json:"firmware_local_path,omitempty"`
	FirmwareSHA256       string           `json:"firmware_sha256,omitempty"`
	FirmwareSizeBytes    int64            `json:"firmware_size_bytes,omitempty"`
	TFTPFilename         string           `json:"tftp_filename"`
	TFTPServerIP         string           `json:"tftp_server_ip"`
	TFTPClientIP         string           `json:"tftp_client_ip"`
	SelectedAdapter      string           `json:"selected_adapter,omitempty"`
	NetworkPrepared      bool             `json:"network_prepared"`
	HasNICBackup         bool             `json:"has_nic_backup"`
	BackedUpAdapters     []string         `json:"backed_up_adapters,omitempty"`
	ManualFallback       bool             `json:"manual_fallback,omitempty"`
	ManualFallbackHint   string           `json:"manual_fallback_hint,omitempty"`
	ServerRunning        bool             `json:"server_running"`
	Telemetry            TFTPTelemetry    `json:"telemetry"`
	FlashCountdownSec    int              `json:"flash_countdown_sec"`
	FlashCountdownTotal  int              `json:"flash_countdown_total"`
	FlashElapsedSec      int              `json:"flash_elapsed_sec"`
	AutoRestoring        bool             `json:"auto_restoring,omitempty"`
	AutoRestoreDone      bool             `json:"auto_restore_done,omitempty"`
	AutoProbeTimeout     bool             `json:"auto_probe_timeout,omitempty"`
	RedLEDReassurance    string           `json:"red_led_reassurance,omitempty"`
	StockVerified        bool             `json:"stock_verified"`
	StockVerifyDetail    string           `json:"stock_verify_detail,omitempty"`
	EthernetAdapters     []OnboardNICInfo `json:"ethernet_adapters,omitempty"`
	Message              string           `json:"message,omitempty"`
	Error                string           `json:"error,omitempty"`
	UpdatedAt            string           `json:"updated_at,omitempty"`
}

type tftpRecoveryDeps struct {
	toolDeps             *onboardToolDeps
	netPrepFn            func(adapterName string) error
	netRestoreFn         func(adapterName string) error
	backupPathFn         func() string
	listenAddr           string
	countdownSec         int
	tickInterval         time.Duration
	postTransferSettle   time.Duration
	probeInterval        time.Duration
	probeManualHintAfter time.Duration
	platformStr          string
	nowFn                func() time.Time
	onStockRestored      func()
}

// TFTPRecoveryEngine orchestrates the zero-tftpd64 built-in TFTP stock firmware recovery flow.
type TFTPRecoveryEngine struct {
	mu              sync.Mutex
	deps            tftpRecoveryDeps
	status          TFTPRecoveryStatus
	firmwareBytes   []byte
	server          *TFTPServer
	countdownCancel context.CancelFunc
	autoRestored    bool
}

func NewTFTPRecoveryEngine() *TFTPRecoveryEngine {
	return newTFTPRecoveryEngineWithDeps(tftpRecoveryDeps{
		toolDeps:     defaultOnboardToolDeps(),
		netPrepFn:    RunTFTPNetPrepElevated,
		netRestoreFn: RunTFTPNetRestoreElevated,
		backupPathFn: GetOnboardNICBackupPath,
		listenAddr:   "0.0.0.0:69",
		countdownSec: tftpFlashCountdownTotalSec,
		tickInterval: time.Second,
		platformStr:  runtime.GOOS,
		nowFn:        time.Now,
	})
}

func newTFTPRecoveryEngineWithDeps(deps tftpRecoveryDeps) *TFTPRecoveryEngine {
	if deps.toolDeps == nil {
		deps.toolDeps = defaultOnboardToolDeps()
	}
	if deps.backupPathFn == nil {
		deps.backupPathFn = GetOnboardNICBackupPath
	}
	if strings.TrimSpace(deps.listenAddr) == "" {
		deps.listenAddr = "0.0.0.0:69"
	}
	if deps.countdownSec <= 0 {
		deps.countdownSec = tftpFlashCountdownTotalSec
	}
	if deps.tickInterval <= 0 {
		deps.tickInterval = time.Second
	}
	if deps.postTransferSettle <= 0 {
		deps.postTransferSettle = 5 * time.Second
	}
	if deps.probeInterval <= 0 {
		deps.probeInterval = 2500 * time.Millisecond
	}
	if deps.probeManualHintAfter <= 0 {
		deps.probeManualHintAfter = 90 * time.Second
	}
	if deps.platformStr == "" {
		deps.platformStr = runtime.GOOS
	}
	if deps.nowFn == nil {
		deps.nowFn = time.Now
	}
	e := &TFTPRecoveryEngine{
		deps: deps,
		status: TFTPRecoveryStatus{
			OK:                  true,
			Platform:            deps.platformStr,
			Supported:           deps.platformStr == "windows",
			Phase:               "idle",
			DeviceModel:         "cudy_tr3600_v1",
			TFTPFilename:        tftpDefaultFilename,
			TFTPServerIP:        tftpDefaultServerIP,
			TFTPClientIP:        tftpDefaultClientIP,
			FlashCountdownTotal: deps.countdownSec,
			Message:             "",
			UpdatedAt:           deps.nowFn().Format(time.RFC3339),
		},
	}
	return e
}

// SetOnStockRestored registers an optional callback invoked (without holding internal locks)
// whenever TFTP recovery verifies or transitions into the "restored" stock firmware phase.
func (e *TFTPRecoveryEngine) SetOnStockRestored(fn func()) {
	e.mu.Lock()
	e.deps.onStockRestored = fn
	e.mu.Unlock()
}

func (e *TFTPRecoveryEngine) Status(ctx context.Context) TFTPRecoveryStatus {
	var ethAdapters []OnboardNICInfo
	if e.deps.toolDeps != nil && e.deps.toolDeps.collectNICs != nil {
		for _, nic := range e.deps.toolDeps.collectNICs(ctx) {
			if nic.Type == "ethernet" {
				ethAdapters = append(ethAdapters, nic)
			}
		}
	}
	hasBackup, backedUp, _ := e.readBackupSummary()

	e.mu.Lock()
	defer e.mu.Unlock()
	if e.server != nil {
		tel := e.server.Telemetry()
		e.status.Telemetry = tel
		e.status.ServerRunning = (tel.State == "listening" || tel.State == "transferring" || tel.State == "completed")
		if tel.State == "transferring" && (e.status.Phase != "flashing_wait" || e.status.FlashCountdownSec <= 0) {
			e.status.Phase = "transferring"
			e.status.Message = fmt.Sprintf("正在向路由器 %s 传输原厂固件（%d%%）...", firstNonEmptyStr(tel.PeerIP, e.status.TFTPClientIP), tel.Percent)
		}
	}
	e.status.HasNICBackup = hasBackup
	e.status.BackedUpAdapters = backedUp
	e.status.EthernetAdapters = ethAdapters
	e.status.UpdatedAt = e.deps.nowFn().Format(time.RFC3339)
	return cloneTFTPStatus(e.status)
}

func cloneTFTPStatus(s TFTPRecoveryStatus) TFTPRecoveryStatus {
	out := s
	if s.BackedUpAdapters != nil {
		out.BackedUpAdapters = append([]string(nil), s.BackedUpAdapters...)
	}
	if s.EthernetAdapters != nil {
		out.EthernetAdapters = append([]OnboardNICInfo(nil), s.EthernetAdapters...)
	}
	return out
}

func (e *TFTPRecoveryEngine) readBackupSummary() (bool, []string, string) {
	store, err := loadOnboardNICBackupStore(e.deps.backupPathFn())
	if err != nil {
		return false, nil, ""
	}
	return summarizeOnboardNICBackup(store)
}

// PrepareFirmware downloads and SHA-256 verifies stock_recovery from manifest.json,
// or verifies a user-specified local .bin firmware file.
func (e *TFTPRecoveryEngine) PrepareFirmware(ctx context.Context, req TFTPRecoveryPrepareRequest) TFTPRecoveryStatus {
	model := strings.ToLower(strings.TrimSpace(req.Model))
	if model == "" {
		model = "cudy_tr3600_v1"
	}
	if !onboardDeviceModelRegex.MatchString(model) {
		return e.failStatus("非法的机型标识 " + model)
	}

	localPath := strings.TrimSpace(req.LocalPath)
	if localPath != "" {
		return e.prepareLocalFirmware(model, localPath, strings.TrimSpace(req.ExpectedSHA256))
	}

	// Fetch manifest.json and locate stock_recovery
	manifestURL := DefaultOnboardFirmwareManifestURL
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, manifestURL, nil)
	if err != nil {
		return e.failStatus("构造固件清单请求失败: " + err.Error())
	}
	httpReq.Header.Set("Accept", "application/json")
	httpReq.Header.Set("User-Agent", fmt.Sprintf("%s/%s", AppNameEN, AppVersion))
	resp, err := e.deps.toolDeps.getCOSClient().Do(httpReq)
	if err != nil {
		return e.failStatus("拉取固件清单失败（请检查联网状态）: " + err.Error())
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return e.failStatus(fmt.Sprintf("拉取固件清单返回 HTTP %d", resp.StatusCode))
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, onboardMaxManifestBytes))
	if err != nil {
		return e.failStatus("读取固件清单失败: " + err.Error())
	}
	var manifest OnboardFirmwareManifest
	if err := json.Unmarshal(stripUTF8BOM(raw), &manifest); err != nil {
		return e.failStatus("解析固件清单 JSON 失败: " + err.Error())
	}
	dev, ok := manifest.Devices[model]
	if !ok || dev.StockRecovery == nil {
		return e.failStatus(fmt.Sprintf("固件清单中未找到机型 %s 的原厂恢复固件条目", model))
	}
	sr := dev.StockRecovery
	destDir := filepath.Join(e.deps.toolDeps.resolvedInternalFirmwareCacheBaseDir(), model, "stock")
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return e.failStatus("创建原厂固件缓存目录失败: " + err.Error())
	}

	art := &OnboardFirmwareArtifactManifest{
		Version:     sr.Version,
		Type:        sr.Type,
		Filename:    sr.Filename,
		URL:         sr.URL,
		FallbackURL: sr.FallbackURL,
		SHA256:      sr.SHA256,
		SizeBytes:   sr.SizeBytes,
	}
	dl, dlErr := e.deps.toolDeps.downloadAndVerifyArtifact(ctx, destDir, "stock_recovery", art)
	if dlErr != nil {
		return e.failStatus("下载或校验原厂固件失败: " + dlErr.Error())
	}
	data, err := os.ReadFile(dl.LocalPath)
	if err != nil {
		return e.failStatus("读取已校验原厂固件失败: " + err.Error())
	}

	tftpName := firstNonEmptyStr(normalizeTFTPFilename(sr.TFTPFilename), tftpDefaultFilename)
	srvIP := firstNonEmptyStr(strings.TrimSpace(sr.TFTPServerIP), tftpDefaultServerIP)
	cliIP := firstNonEmptyStr(strings.TrimSpace(sr.TFTPClientIP), tftpDefaultClientIP)

	e.mu.Lock()
	e.firmwareBytes = data
	e.status.OK = true
	e.status.Error = ""
	e.status.Phase = "firmware_ready"
	e.status.DeviceModel = model
	e.status.FirmwareReady = true
	e.status.FirmwareFilename = dl.Filename
	e.status.FirmwareLocalPath = dl.LocalPath
	e.status.FirmwareSHA256 = dl.SHA256
	e.status.FirmwareSizeBytes = int64(len(data))
	e.status.TFTPFilename = tftpName
	e.status.TFTPServerIP = srvIP
	e.status.TFTPClientIP = cliIP
	e.status.Message = fmt.Sprintf("原厂恢复固件已就绪并校验通过（%s，%.1f MB，SHA-256 一致）。", dl.Filename, float64(len(data))/(1024*1024))
	e.status.UpdatedAt = e.deps.nowFn().Format(time.RFC3339)
	snap := cloneTFTPStatus(e.status)
	e.mu.Unlock()
	return snap
}

func (e *TFTPRecoveryEngine) prepareLocalFirmware(model, rawPath, expectedSHA string) TFTPRecoveryStatus {
	if strings.ContainsRune(rawPath, 0) {
		return e.failStatus("本地固件路径非法")
	}
	absPath, err := filepath.Abs(rawPath)
	if err != nil {
		return e.failStatus("解析本地固件路径失败: " + err.Error())
	}
	if !strings.HasSuffix(strings.ToLower(absPath), ".bin") {
		return e.failStatus("本地原厂恢复固件必须为 .bin 文件")
	}
	st, err := os.Stat(absPath)
	if err != nil || st.IsDir() {
		return e.failStatus("指定的本地固件文件不存在或为目录")
	}
	if st.Size() <= 0 || st.Size() > tftpMaxLocalFirmwareBytes {
		return e.failStatus("本地固件文件体积异常（需在 1B ~ 128MB 之间）")
	}
	data, err := os.ReadFile(absPath)
	if err != nil {
		return e.failStatus("读取本地固件失败: " + err.Error())
	}
	sum := sha256.Sum256(data)
	gotHash := hex.EncodeToString(sum[:])
	if expectedSHA != "" {
		want := strings.ToLower(strings.TrimSpace(expectedSHA))
		if !strings.EqualFold(gotHash, want) {
			return e.failStatus(fmt.Sprintf("本地固件 SHA-256 校验失败：期望 %s，实际 %s", want, gotHash))
		}
	}

	e.mu.Lock()
	e.firmwareBytes = data
	e.status.OK = true
	e.status.Error = ""
	e.status.Phase = "firmware_ready"
	e.status.DeviceModel = model
	e.status.FirmwareReady = true
	e.status.FirmwareFilename = filepath.Base(absPath)
	e.status.FirmwareLocalPath = absPath
	e.status.FirmwareSHA256 = gotHash
	e.status.FirmwareSizeBytes = int64(len(data))
	e.status.TFTPFilename = tftpDefaultFilename
	e.status.TFTPServerIP = tftpDefaultServerIP
	e.status.TFTPClientIP = tftpDefaultClientIP
	e.status.Message = fmt.Sprintf("本地原厂固件已加载并完成 SHA-256 计算（%s，%.1f MB）。", filepath.Base(absPath), float64(len(data))/(1024*1024))
	e.status.UpdatedAt = e.deps.nowFn().Format(time.RFC3339)
	snap := cloneTFTPStatus(e.status)
	e.mu.Unlock()
	return snap
}

// PrepNetwork backs up the chosen wired NIC, sets 192.168.1.88/24 with blank gateway (leaving Wi-Fi untouched),
// and adds temporary Windows Firewall rule CairnHelper-TFTP-Recovery for UDP 69.
func (e *TFTPRecoveryEngine) PrepNetwork(ctx context.Context, adapterName string) TFTPRecoveryStatus {
	cleanAdapter, err := validateEthernetAdapterName(adapterName)
	if err != nil {
		return e.failStatus(err.Error())
	}
	if e.deps.platformStr != "windows" {
		return e.failStatus("当前系统暂不支持一键配置有线网卡，请手动将有线网卡设为 192.168.1.88 / 255.255.255.0（网关留空）并放行 UDP 69。")
	}
	if err := e.deps.netPrepFn(cleanAdapter); err != nil {
		if errors.Is(err, ErrTFTPElevationCancelled) {
			e.mu.Lock()
			e.status.OK = false
			e.status.SelectedAdapter = cleanAdapter
			e.status.ManualFallback = true
			e.status.ManualFallbackHint = fmt.Sprintf("你取消了管理员授权弹窗。可手动配置有线网卡「%s」：IP 设为 192.168.1.88、子网掩码 255.255.255.0、默认网关留空（切勿填网关以免影响 Wi-Fi），并放行 Windows 防火墙 UDP 69 入站，然后直接点击「启动本地刷机服务」。", cleanAdapter)
			e.status.Error = err.Error()
			e.status.UpdatedAt = e.deps.nowFn().Format(time.RFC3339)
			snap := cloneTFTPStatus(e.status)
			e.mu.Unlock()
			return snap
		}
		return e.failStatus("配置有线网卡与防火墙失败: " + err.Error())
	}

	hasBackup, backedUp, _ := e.readBackupSummary()
	ethAdapters := e.collectEthernetAdapters(ctx)
	e.mu.Lock()
	e.autoRestored = false
	e.status.OK = true
	e.status.Error = ""
	e.status.ManualFallback = false
	e.status.ManualFallbackHint = ""
	e.status.SelectedAdapter = cleanAdapter
	e.status.NetworkPrepared = true
	e.status.HasNICBackup = hasBackup
	e.status.BackedUpAdapters = backedUp
	e.status.EthernetAdapters = ethAdapters
	e.status.Phase = "net_ready"
	e.status.Message = fmt.Sprintf("有线网卡「%s」已设为 192.168.1.88/24（网关留空，Wi-Fi 不受影响）并临时放行 UDP 69。", cleanAdapter)
	e.status.UpdatedAt = e.deps.nowFn().Format(time.RFC3339)
	snap := cloneTFTPStatus(e.status)
	e.mu.Unlock()
	return snap
}

func (e *TFTPRecoveryEngine) collectEthernetAdapters(ctx context.Context) []OnboardNICInfo {
	var ethAdapters []OnboardNICInfo
	if e.deps.toolDeps != nil && e.deps.toolDeps.collectNICs != nil {
		for _, nic := range e.deps.toolDeps.collectNICs(ctx) {
			if nic.Type == "ethernet" {
				ethAdapters = append(ethAdapters, nic)
			}
		}
	}
	return ethAdapters
}

// OneClickStart executes the 3-step setup serially:
// 1. Prepare stock firmware (if not ready) -> 2. Prep wired NIC 192.168.1.88 + UDP 69 firewall (if not ready) -> 3. Start built-in TFTP :69.
func (e *TFTPRecoveryEngine) OneClickStart(ctx context.Context, req TFTPRecoveryOneClickRequest) TFTPRecoveryStatus {
	e.mu.Lock()
	fwReady := e.status.FirmwareReady && len(e.firmwareBytes) > 0
	netReady := e.status.NetworkPrepared
	selAdapter := e.status.SelectedAdapter
	e.mu.Unlock()

	if !fwReady {
		st := e.PrepareFirmware(ctx, TFTPRecoveryPrepareRequest{Model: req.Model})
		if !st.OK {
			return st
		}
	}

	adapter := strings.TrimSpace(req.AdapterName)
	if adapter == "" {
		adapter = strings.TrimSpace(selAdapter)
	}
	if adapter == "" {
		eths := e.collectEthernetAdapters(ctx)
		for _, nic := range eths {
			if nic.Status == "up" {
				adapter = nic.Name
				break
			}
		}
		if adapter == "" && len(eths) > 0 {
			adapter = eths[0].Name
		}
	}
	if !netReady {
		if adapter == "" {
			return e.failStatus("未检测到物理有线以太网网卡，请先插好网线并在下方手动选择网卡")
		}
		st := e.PrepNetwork(ctx, adapter)
		if !st.OK {
			return st
		}
	}

	st := e.StartServer(ctx)
	if !st.OK {
		return st
	}
	e.mu.Lock()
	if e.server != nil {
		e.status.Message = fmt.Sprintf("一键就绪！本地刷机服务已监听 %s。现在请给路由器断电 → 按住 Reset 键插电 5~8 秒松手，传输完成后将自动恢复网络并检测原厂上线。", e.server.Addr())
		e.status.UpdatedAt = e.deps.nowFn().Format(time.RFC3339)
	}
	snap := cloneTFTPStatus(e.status)
	e.mu.Unlock()
	return snap
}

// StartServer starts the built-in pure-Go TFTP server on 0.0.0.0:69 serving recovery.bin.
func (e *TFTPRecoveryEngine) StartServer(ctx context.Context) TFTPRecoveryStatus {
	e.mu.Lock()
	if len(e.firmwareBytes) == 0 {
		e.mu.Unlock()
		return e.failStatus("请先点击「1. 准备原厂固件」下载并校验恢复镜像")
	}
	if e.server != nil {
		old := e.server
		e.server = nil
		e.mu.Unlock()
		old.Stop()
		e.mu.Lock()
	}
	if e.countdownCancel != nil {
		e.countdownCancel()
		e.countdownCancel = nil
	}
	srv := NewTFTPServer(e.deps.listenAddr, e.status.TFTPFilename, e.firmwareBytes)
	srv.SetOnTransferComplete(func(tel TFTPTelemetry) {
		e.startFlashCountdown(tel)
	})
	if err := srv.Start(); err != nil {
		e.status.OK = false
		e.status.Phase = "error"
		e.status.ServerRunning = false
		e.status.Error = err.Error()
		e.status.UpdatedAt = e.deps.nowFn().Format(time.RFC3339)
		snap := cloneTFTPStatus(e.status)
		e.mu.Unlock()
		return snap
	}
	e.server = srv
	e.autoRestored = false
	e.status.OK = true
	e.status.Error = ""
	e.status.Phase = "serving"
	e.status.ServerRunning = true
	e.status.Telemetry = srv.Telemetry()
	e.status.FlashCountdownSec = 0
	e.status.FlashElapsedSec = 0
	e.status.AutoRestoring = false
	e.status.AutoRestoreDone = false
	e.status.AutoProbeTimeout = false
	e.status.StockVerified = false
	e.status.StockVerifyDetail = ""
	e.status.RedLEDReassurance = ""
	e.status.Message = fmt.Sprintf("本地刷机服务已监听 %s（等待路由器 %s 拉取 %s）。现在请路由器断电→按住 Reset 通电 5~8 秒松手。", srv.Addr(), e.status.TFTPClientIP, e.status.TFTPFilename)
	e.status.UpdatedAt = e.deps.nowFn().Format(time.RFC3339)
	snap := cloneTFTPStatus(e.status)
	e.mu.Unlock()
	return snap
}

func (e *TFTPRecoveryEngine) probeStockReady(ctx context.Context) (bool, string, string) {
	if e.deps.toolDeps == nil {
		return false, "", ""
	}
	for _, ip := range []string{"192.168.10.1", "192.168.1.1"} {
		if ctx.Err() != nil {
			return false, "", ""
		}
		probeCtx, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
		fp := e.deps.toolDeps.runRouterFingerprint(probeCtx, ip, 80)
		cancel()
		if fp.OK && fp.Stage == "cudy_stock" {
			return true, ip, fp.Stage
		}
	}
	return false, "", ""
}

func (e *TFTPRecoveryEngine) startFlashCountdown(tel TFTPTelemetry) {
	e.mu.Lock()
	if e.countdownCancel != nil {
		e.countdownCancel()
	}
	cdCtx, cancel := context.WithCancel(context.Background())
	e.countdownCancel = cancel
	total := e.deps.countdownSec
	tick := e.deps.tickInterval
	settle := e.deps.postTransferSettle
	probeEvery := e.deps.probeInterval
	manualHintAfter := e.deps.probeManualHintAfter
	startedAt := e.deps.nowFn()
	e.status.Phase = "flashing_wait"
	e.status.Telemetry = tel
	e.status.FlashCountdownSec = total
	e.status.FlashCountdownTotal = total
	e.status.FlashElapsedSec = 0
	e.status.AutoRestoring = false
	e.status.AutoRestoreDone = false
	e.status.AutoProbeTimeout = false
	e.status.StockVerified = false
	e.status.RedLEDReassurance = "切勿断电！传输已 100% 完成，助手将自动停止本地刷机服务、恢复有线网卡 DHCP 并持续探测原厂后台上线（通常 45~90 秒，无需手动操作）。写入完成后红灯常亮 = 原厂系统已正常启动（仅因 WAN 口未插网线）。若刚才借用主路由/交换机 LAN 口保链，红灯常亮后请立即拔下连接主路由的网线（防 DHCP 冲突），改用电脑直连路由器 LAN 口（WAN 口接宽带）。"
	e.status.Message = fmt.Sprintf("固件传输 100%% 完成（来自 %s），约 5 秒后将自动停止本地刷机服务、恢复网卡 DHCP 并自动检测原厂上线…", firstNonEmptyStr(tel.PeerIP, e.status.TFTPClientIP))
	e.status.UpdatedAt = startedAt.Format(time.RFC3339)
	e.mu.Unlock()

	go func() {
		// Phase A: brief settle wait (~5s) before stopping TFTP & restoring DHCP
		settleTimer := time.NewTimer(settle)
		select {
		case <-cdCtx.Done():
			settleTimer.Stop()
			return
		case <-settleTimer.C:
		}

		// Phase B: Auto-stop TFTP server (without cancelling this auto-probe goroutine) & idempotently restore wired NIC DHCP
		e.mu.Lock()
		srv := e.server
		e.server = nil
		adapter := strings.TrimSpace(e.status.SelectedAdapter)
		alreadyRestored := e.autoRestored
		needRestore := !alreadyRestored && e.deps.platformStr == "windows" && e.deps.netRestoreFn != nil && (e.status.NetworkPrepared || adapter != "")
		if needRestore {
			e.status.AutoRestoring = true
			e.status.Message = "已自动停止本地刷机服务，正在自动恢复有线网卡 DHCP 与清理防火墙规则…"
		} else {
			e.status.Message = "已自动停止本地刷机服务，正在边重启边自动检测原厂后台上线…"
		}
		e.status.ServerRunning = false
		e.status.UpdatedAt = e.deps.nowFn().Format(time.RFC3339)
		e.mu.Unlock()

		if srv != nil {
			srv.Stop()
		}

		if needRestore {
			restoreErr := e.deps.netRestoreFn(adapter)
			eths := e.collectEthernetAdapters(cdCtx)
			hasBackup, backedUp, _ := e.readBackupSummary()
			e.mu.Lock()
			if cdCtx.Err() != nil {
				e.mu.Unlock()
				return
			}
			e.status.AutoRestoring = false
			e.status.EthernetAdapters = eths
			e.status.HasNICBackup = hasBackup
			e.status.BackedUpAdapters = backedUp
			if restoreErr == nil {
				e.autoRestored = true
				e.status.AutoRestoreDone = true
				e.status.NetworkPrepared = false
			} else {
				e.status.AutoProbeTimeout = true
				e.status.ManualFallback = true
				e.status.ManualFallbackHint = fmt.Sprintf("自动恢复有线网卡 DHCP 未完成（%v），可展开下方「手动单步」点击「4. 恢复网络并验证原厂」或手动改回自动获取 IP。", restoreErr)
			}
			e.status.UpdatedAt = e.deps.nowFn().Format(time.RFC3339)
			e.mu.Unlock()
		}

		// Phase C: Live probe http://192.168.10.1 (and 192.168.1.1) every 2~3s while updating elapsed seconds
		ticker := time.NewTicker(tick)
		defer ticker.Stop()
		lastProbeAt := time.Time{}

		for {
			select {
			case <-cdCtx.Done():
				return
			case <-ticker.C:
				now := e.deps.nowFn()
				elapsed := int(now.Sub(startedAt).Seconds())
				if elapsed < 1 {
					elapsed = 1
				}

				shouldProbe := lastProbeAt.IsZero() || now.Sub(lastProbeAt) >= probeEvery
				if shouldProbe {
					lastProbeAt = now
					if ok, hitIP, _ := e.probeStockReady(cdCtx); ok {
						eths := e.collectEthernetAdapters(cdCtx)
						e.mu.Lock()
						if cdCtx.Err() != nil {
							e.mu.Unlock()
							return
						}
						e.status.OK = true
						e.status.Error = ""
						e.status.Phase = "restored"
						e.status.ServerRunning = false
						e.status.FlashCountdownSec = 0
						e.status.FlashElapsedSec = elapsed
						e.status.AutoProbeTimeout = false
						e.status.StockVerified = true
						e.status.EthernetAdapters = eths
						e.status.StockVerifyDetail = fmt.Sprintf("刷回原厂成功！已自动检测到 Cudy 原厂管理后台（http://%s，总耗时 %d 秒），现在可直接打开原厂页或开始一键装机。", hitIP, elapsed)
						e.status.Message = e.status.StockVerifyDetail
						e.status.UpdatedAt = e.deps.nowFn().Format(time.RFC3339)
						onRestored := e.deps.onStockRestored
						e.mu.Unlock()
						if onRestored != nil {
							onRestored()
						}
						return
					}
				}

				timedOutManual := now.Sub(startedAt) >= manualHintAfter
				e.mu.Lock()
				if cdCtx.Err() != nil {
					e.mu.Unlock()
					return
				}
				if e.status.FlashCountdownSec > 0 {
					e.status.FlashCountdownSec--
				}
				rem := e.status.FlashCountdownSec
				e.status.FlashElapsedSec = elapsed
				if timedOutManual {
					e.status.AutoProbeTimeout = true
					e.status.Message = fmt.Sprintf("路由器正在写入固件并重启，已自动检测 %d 秒仍未连通原厂后台。请确认网线直连路由器 LAN 口（若曾借用交换机/主路由请拔掉上级网线），可展开下方「手动单步」点击「4. 恢复网络并验证原厂」或直接访问 http://192.168.10.1。", elapsed)
				} else {
					e.status.Message = fmt.Sprintf("路由器正在写入固件并重启，已自动检测中（已用 %d 秒，通常 45~90 秒，无需手动操作）…", elapsed)
				}
				e.status.UpdatedAt = now.Format(time.RFC3339)
				if rem <= 0 {
					e.status.AutoProbeTimeout = true
					e.mu.Unlock()
					return
				}
				e.mu.Unlock()
			}
		}
	}()
}

// StopServer stops the built-in TFTP server cleanly.
func (e *TFTPRecoveryEngine) StopServer() TFTPRecoveryStatus {
	e.mu.Lock()
	srv := e.server
	e.server = nil
	if e.countdownCancel != nil {
		e.countdownCancel()
		e.countdownCancel = nil
	}
	e.mu.Unlock()

	if srv != nil {
		srv.Stop()
	}

	e.mu.Lock()
	e.status.ServerRunning = false
	if srv != nil {
		e.status.Telemetry = srv.Telemetry()
	}
	if e.status.Phase == "serving" || e.status.Phase == "transferring" {
		if e.status.NetworkPrepared {
			e.status.Phase = "net_ready"
		} else if e.status.FirmwareReady {
			e.status.Phase = "firmware_ready"
		} else {
			e.status.Phase = "idle"
		}
	}
	e.status.Message = "本地刷机服务已停止。"
	e.status.UpdatedAt = e.deps.nowFn().Format(time.RFC3339)
	snap := cloneTFTPStatus(e.status)
	e.mu.Unlock()
	return snap
}

// RestoreNetwork stops TFTP, restores backed-up NICs to DHCP, deletes the temporary firewall rule,
// and probes http://192.168.10.1 to confirm Cudy stock firmware is back.
func (e *TFTPRecoveryEngine) RestoreNetwork(ctx context.Context, adapterName string) TFTPRecoveryStatus {
	e.StopServer()

	cleanAdapter := strings.TrimSpace(adapterName)
	if cleanAdapter == "" {
		e.mu.Lock()
		cleanAdapter = e.status.SelectedAdapter
		e.mu.Unlock()
	}
	if cleanAdapter != "" {
		var err error
		cleanAdapter, err = validateEthernetAdapterName(cleanAdapter)
		if err != nil {
			return e.failStatus(err.Error())
		}
	}

	if e.deps.platformStr == "windows" {
		if err := e.deps.netRestoreFn(cleanAdapter); err != nil {
			if errors.Is(err, ErrTFTPElevationCancelled) {
				return e.failStatus("你取消了管理员授权弹窗；请重新点击恢复，或手动将有线网卡改回自动获取 IP (DHCP) 并删除防火墙规则 CairnHelper-TFTP-Recovery。")
			}
			return e.failStatus("恢复网卡 DHCP 或清理防火墙规则失败: " + err.Error())
		}
	}

	// Probe http://192.168.10.1 (compatible with 192.168.1.1) to confirm Cudy stock is back
	stockOK := false
	stockDetail := "已恢复有线网卡 DHCP 并清理临时防火墙规则；暂未探测到 192.168.10.1（路由器可能仍在重启最后几秒，可稍后打开 http://192.168.10.1 确认）。"
	if ok, hitIP, _ := e.probeStockReady(ctx); ok {
		stockOK = true
		stockDetail = fmt.Sprintf("验证通过！已探测到 Cudy 原厂管理页（http://%s），路由器已成功刷回原厂系统。", hitIP)
	} else if e.deps.toolDeps != nil {
		probeCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		fp := e.deps.toolDeps.runRouterFingerprint(probeCtx, "192.168.10.1", 80)
		cancel()
		if fp.OK && fp.Stage != "unreachable" && fp.Stage != "error" {
			stockDetail = fmt.Sprintf("192.168.10.1 已响应（阶段：%s），请打开 http://192.168.10.1 查看。", fp.Stage)
		}
	}

	ethAdapters := e.collectEthernetAdapters(ctx)

	hasBackup, backedUp, _ := e.readBackupSummary()
	e.mu.Lock()
	e.autoRestored = true
	e.status.OK = true
	e.status.Error = ""
	e.status.Phase = "restored"
	e.status.NetworkPrepared = false
	e.status.ServerRunning = false
	e.status.FlashCountdownSec = 0
	e.status.AutoRestoring = false
	e.status.AutoRestoreDone = true
	e.status.AutoProbeTimeout = false
	e.status.HasNICBackup = hasBackup
	e.status.BackedUpAdapters = backedUp
	e.status.EthernetAdapters = ethAdapters
	e.status.StockVerified = stockOK
	e.status.StockVerifyDetail = stockDetail
	e.status.Message = stockDetail
	e.status.UpdatedAt = e.deps.nowFn().Format(time.RFC3339)
	onRestored := e.deps.onStockRestored
	snap := cloneTFTPStatus(e.status)
	e.mu.Unlock()
	if onRestored != nil {
		onRestored()
	}
	return snap
}

func (e *TFTPRecoveryEngine) failStatus(msg string) TFTPRecoveryStatus {
	e.mu.Lock()
	e.status.OK = false
	e.status.Error = msg
	e.status.UpdatedAt = e.deps.nowFn().Format(time.RFC3339)
	snap := cloneTFTPStatus(e.status)
	e.mu.Unlock()
	return snap
}
