package main

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	defaultSelfUpdateInitialDelay  = 15 * time.Second
	defaultSelfUpdateCheckInterval = 30 * time.Minute
	defaultSelfUpdateMinBytes      = int64(1 << 20) // 1 MB sanity floor to prevent corrupt/HTML downloads
	defaultSelfUpdateMaxBytes      = int64(128 << 20)
	defaultSelfUpdateZipPath       = "/api/client-downloads/CairnHelper-Windows-%E5%AE%8C%E6%95%B4%E7%BB%BF%E8%89%B2%E5%8C%85.zip"
)

// RouterHelperMeta mirrors GET /api/client-downloads/helper-meta on the router.
type RouterHelperMeta struct {
	OK          bool   `json:"ok"`
	Available   bool   `json:"available"`
	Filename    string `json:"filename,omitempty"`
	Version     string `json:"version,omitempty"`
	SHA256      string `json:"sha256,omitempty"`
	SizeBytes   int64  `json:"size_bytes,omitempty"`
	UpdatedAt   string `json:"updated_at,omitempty"`
	DownloadURL string `json:"download_url,omitempty"`
}

// SelfUpdateStatus is the white-box status snapshot returned to the Web panel.
type SelfUpdateStatus struct {
	CurrentVersion   string `json:"current_version"`
	CurrentBuildTag  string `json:"current_build_tag"`
	VersionDisplay   string `json:"version_display"`
	LocalSHA256      string `json:"local_sha256,omitempty"`
	RemoteAvailable  bool   `json:"remote_available"`
	RemoteVersion    string `json:"remote_version,omitempty"`
	RemoteSHA256     string `json:"remote_sha256,omitempty"`
	RemoteSizeBytes  int64  `json:"remote_size_bytes,omitempty"`
	RemoteUpdatedAt  string `json:"remote_updated_at,omitempty"`
	RemoteSource     string `json:"remote_source,omitempty"`
	UpdateAvailable  bool   `json:"update_available"`
	Checking         bool   `json:"checking"`
	Updating         bool   `json:"updating"`
	LastCheckedAt    string `json:"last_checked_at,omitempty"`
	LastError        string `json:"last_error,omitempty"`
	RestartScheduled bool   `json:"restart_scheduled,omitempty"`
}

// SelfUpdateManager checks the router's /api/client-downloads/helper-meta endpoint
// and performs safe in-place Windows self-update (download -> SHA-256 + >1MB + --version verify -> atomic rename -> relaunch).
type SelfUpdateManager struct {
	mu               sync.RWMutex
	applyMu          sync.Mutex
	getRouterConn    func() (string, int, *PairingCache)
	getRoamingPort   func() int
	getActiveEntry   func() string
	onBalloon        func(title, body string)
	releaseSingleFn  func()
	requestExitFn    func()

	// Testable hooks
	exePathFn          func() (string, error)
	baseURLOvr         string
	httpClient         *http.Client
	minBinaryBytes     int64
	verifyBinaryFn     func(ctx context.Context, binPath string) error
	launchBinaryFn     func(binPath string) error
	reloadRoamingSvcFn func(ctx context.Context) error
	initialDelay       time.Duration
	checkInterval      time.Duration

	localSHAOnce sync.Once
	localSHA     string
	localSHAErr  error

	remoteAvailable  bool
	remoteVersion    string
	remoteSHA        string
	remoteSize       int64
	remoteUpdatedAt  string
	remoteDownload   string
	remoteBaseURL    string
	remoteSource     string
	updateAvailable  bool
	checking         bool
	updating         bool
	restartScheduled bool
	lastCheckedAt    time.Time
	lastError        string
	notifiedSHA      string

	started bool
	cancel  context.CancelFunc
}

func NewSelfUpdateManager(
	getRouterConn func() (string, int, *PairingCache),
	getRoamingPort func() int,
	onBalloon func(title, body string),
) *SelfUpdateManager {
	return &SelfUpdateManager{
		getRouterConn:      getRouterConn,
		getRoamingPort:     getRoamingPort,
		onBalloon:          onBalloon,
		exePathFn:          os.Executable,
		minBinaryBytes:     defaultSelfUpdateMinBytes,
		verifyBinaryFn:     defaultVerifyHelperBinary,
		launchBinaryFn:     defaultLaunchUpdatedHelper,
		reloadRoamingSvcFn: defaultReloadRoamingService,
		initialDelay:       defaultSelfUpdateInitialDelay,
		checkInterval:      defaultSelfUpdateCheckInterval,
	}
}

func (m *SelfUpdateManager) SetLifecycleHooks(releaseSingleFn, requestExitFn func()) {
	m.mu.Lock()
	m.releaseSingleFn = releaseSingleFn
	m.requestExitFn = requestExitFn
	m.mu.Unlock()
}

// SetActiveEntryResolver injects RoamingTunnelManager.ActiveUnifiedEntryURL so away-from-home
// self-update automatically prioritizes http://127.0.0.1:<port> when the roaming tunnel is active.
func (m *SelfUpdateManager) SetActiveEntryResolver(fn func() string) {
	m.mu.Lock()
	m.getActiveEntry = fn
	m.mu.Unlock()
}

// CleanupStaleUpdateBackups best-effort removes leftover <exe>.old and <exe>.old.*
// backup binaries in the same directory. Locked/in-use files are silently ignored.
func CleanupStaleUpdateBackups(exePath string) {
	trimmed := strings.TrimSpace(exePath)
	if trimmed == "" {
		return
	}
	dir := filepath.Dir(trimmed)
	baseLower := strings.ToLower(filepath.Base(trimmed))
	exactOld := baseLower + ".old"
	prefixOld := exactOld + "."

	entries, err := os.ReadDir(dir)
	if err != nil {
		_ = os.Remove(trimmed + ".old")
		return
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		nameLower := strings.ToLower(entry.Name())
		if nameLower == exactOld || strings.HasPrefix(nameLower, prefixOld) {
			_ = os.Remove(filepath.Join(dir, entry.Name()))
		}
	}
}

// CleanupOldBinary best-effort removes leftover <exe>.old* backups and stale <exe>.new temp files on startup.
func CleanupOldBinary(exePath string) {
	if strings.TrimSpace(exePath) == "" {
		return
	}
	CleanupStaleUpdateBackups(exePath)
	_ = os.Remove(exePath + ".new")
}

// Start cleans up any leftover .old executable and launches background update checks.
func (m *SelfUpdateManager) Start() {
	if exePath, err := m.currentExePath(); err == nil && exePath != "" {
		CleanupOldBinary(exePath)
	}

	m.mu.Lock()
	if m.started {
		m.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	m.started = true
	m.cancel = cancel
	initDelay := m.initialDelay
	interval := m.checkInterval
	m.mu.Unlock()

	if initDelay <= 0 {
		initDelay = defaultSelfUpdateInitialDelay
	}
	if interval <= 0 {
		interval = defaultSelfUpdateCheckInterval
	}

	go func() {
		timer := time.NewTimer(initDelay)
		defer timer.Stop()

		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			checkCtx, checkCancel := context.WithTimeout(ctx, 10*time.Second)
			_, _ = m.CheckForUpdate(checkCtx, false)
			checkCancel()
		}

		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				checkCtx, checkCancel := context.WithTimeout(ctx, 10*time.Second)
				_, _ = m.CheckForUpdate(checkCtx, false)
				checkCancel()
			}
		}
	}()
}

func (m *SelfUpdateManager) Stop() {
	m.mu.Lock()
	cancel := m.cancel
	m.cancel = nil
	m.started = false
	m.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (m *SelfUpdateManager) currentExePath() (string, error) {
	m.mu.RLock()
	fn := m.exePathFn
	m.mu.RUnlock()
	if fn == nil {
		fn = os.Executable
	}
	p, err := fn()
	if err != nil {
		return "", err
	}
	if resolved, rErr := filepath.EvalSymlinks(p); rErr == nil && resolved != "" {
		return resolved, nil
	}
	return p, nil
}

// LocalSHA256 computes and caches the SHA-256 hex digest of the currently running executable.
func (m *SelfUpdateManager) LocalSHA256() (string, error) {
	m.localSHAOnce.Do(func() {
		p, err := m.currentExePath()
		if err != nil {
			m.localSHAErr = err
			return
		}
		sum, err := computeFileSHA256(p)
		if err != nil {
			m.localSHAErr = err
			return
		}
		m.localSHA = sum
	})
	return m.localSHA, m.localSHAErr
}

func computeFileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// CompareHelperSHA256 returns true when both digests are valid 64-hex SHA-256 strings and differ (case-insensitive).
func CompareHelperSHA256(localSHA, remoteSHA string) bool {
	l := strings.ToLower(strings.TrimSpace(localSHA))
	r := strings.ToLower(strings.TrimSpace(remoteSHA))
	if len(l) != 64 || len(r) != 64 {
		return false
	}
	return l != r
}

func (m *SelfUpdateManager) StatusSnapshot() SelfUpdateStatus {
	localSHA, _ := m.LocalSHA256()
	m.mu.RLock()
	defer m.mu.RUnlock()
	var checkedAt string
	if !m.lastCheckedAt.IsZero() {
		checkedAt = m.lastCheckedAt.Format("15:04:05")
	}
	return SelfUpdateStatus{
		CurrentVersion:   AppVersion,
		CurrentBuildTag:  AppBuildTag,
		VersionDisplay:   FormatAppVersionDisplay(),
		LocalSHA256:      localSHA,
		RemoteAvailable:  m.remoteAvailable,
		RemoteVersion:    m.remoteVersion,
		RemoteSHA256:     m.remoteSHA,
		RemoteSizeBytes:  m.remoteSize,
		RemoteUpdatedAt:  m.remoteUpdatedAt,
		RemoteSource:     m.remoteSource,
		UpdateAvailable:  m.updateAvailable,
		Checking:         m.checking,
		Updating:         m.updating,
		LastCheckedAt:    checkedAt,
		LastError:        m.lastError,
		RestartScheduled: m.restartScheduled,
	}
}

// TriggerAutoCheckIfStale triggers a non-blocking update check if no check has run in the last 5 minutes.
func (m *SelfUpdateManager) TriggerAutoCheckIfStale() {
	m.mu.RLock()
	last := m.lastCheckedAt
	checking := m.checking
	updating := m.updating
	m.mu.RUnlock()
	if checking || updating {
		return
	}
	if !last.IsZero() && time.Since(last) < 5*time.Minute {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, _ = m.CheckForUpdate(ctx, false)
	}()
}

type updateEndpointCandidate struct {
	baseURL string
	source  string
	token   string
}

func (m *SelfUpdateManager) candidateEndpoints() []updateEndpointCandidate {
	m.mu.RLock()
	ovr := strings.TrimRight(strings.TrimSpace(m.baseURLOvr), "/")
	getConn := m.getRouterConn
	getRoam := m.getRoamingPort
	getActive := m.getActiveEntry
	m.mu.RUnlock()

	if ovr != "" {
		return []updateEndpointCandidate{{baseURL: ovr, source: "direct"}}
	}

	routerIP := DefaultRouterIP
	routerPort := DefaultRouterPort
	var token string
	if getConn != nil {
		ip, port, creds := getConn()
		if strings.TrimSpace(ip) != "" {
			routerIP = strings.TrimSpace(ip)
		}
		if port > 0 {
			routerPort = port
		}
		if creds != nil {
			token = strings.TrimSpace(creds.McpToken)
		}
	}
	directCand := updateEndpointCandidate{
		baseURL: RouterBaseURL(routerIP, routerPort),
		source:  "direct",
		token:   token,
	}

	activeEntry := ""
	if getActive != nil {
		activeEntry = strings.TrimRight(strings.TrimSpace(getActive()), "/")
	}

	roamPort := DefaultRoamingLocalProxyPort
	if getRoam != nil {
		if p := getRoam(); p > 0 {
			roamPort = p
		}
	}
	roamFallbackURL := fmt.Sprintf("http://127.0.0.1:%d", roamPort)

	var cands []updateEndpointCandidate
	if activeEntry != "" {
		// Away-from-home roaming tunnel unified entry is active: prioritize http://127.0.0.1:<port> first
		// so we never stall on an unreachable LAN IP or hit an unrelated local hotel/cafe router.
		cands = append(cands, updateEndpointCandidate{
			baseURL: activeEntry,
			source:  "roaming",
			token:   token,
		})
		cands = append(cands, directCand)
		if !strings.EqualFold(activeEntry, roamFallbackURL) {
			cands = append(cands, updateEndpointCandidate{
				baseURL: roamFallbackURL,
				source:  "roaming",
				token:   token,
			})
		}
		return cands
	}

	cands = append(cands, directCand)
	cands = append(cands, updateEndpointCandidate{
		baseURL: roamFallbackURL,
		source:  "roaming",
		token:   token,
	})
	return cands
}

func resolveSelfUpdateDownloadURL(cand updateEndpointCandidate, rawDownloadURL string) string {
	dlURL := strings.TrimSpace(rawDownloadURL)
	if dlURL == "" {
		return cand.baseURL + "/api/client-downloads/CairnHelper.exe"
	}
	if strings.HasPrefix(dlURL, "/") {
		return cand.baseURL + dlURL
	}
	if cand.source == "roaming" {
		if u, err := url.Parse(dlURL); err == nil && strings.HasPrefix(u.Path, "/api/client-downloads/") {
			return cand.baseURL + u.RequestURI()
		}
	}
	return dlURL
}

func (m *SelfUpdateManager) metaHTTPClient() *http.Client {
	m.mu.RLock()
	hc := m.httpClient
	m.mu.RUnlock()
	if hc != nil {
		return hc
	}
	return &http.Client{
		Timeout: 6 * time.Second,
		Transport: &http.Transport{
			Proxy: nil,
			DialContext: (&net.Dialer{
				Timeout: 3 * time.Second,
			}).DialContext,
		},
	}
}

func (m *SelfUpdateManager) downloadHTTPClient() *http.Client {
	m.mu.RLock()
	hc := m.httpClient
	m.mu.RUnlock()
	if hc != nil {
		return hc
	}
	return &http.Client{
		Timeout: 120 * time.Second,
		Transport: &http.Transport{
			Proxy: nil,
			DialContext: (&net.Dialer{
				Timeout: 8 * time.Second,
			}).DialContext,
		},
	}
}

func (m *SelfUpdateManager) fetchRouterMeta(ctx context.Context) (RouterHelperMeta, updateEndpointCandidate, error) {
	cands := m.candidateEndpoints()
	client := m.metaHTTPClient()
	var lastErr error
	for _, cand := range cands {
		metaURL := cand.baseURL + "/api/client-downloads/helper-meta"
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, metaURL, nil)
		if err != nil {
			lastErr = err
			continue
		}
		if cand.token != "" {
			req.Header.Set("Authorization", "Bearer "+cand.token)
		}
		resp, err := client.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		body, rErr := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
		resp.Body.Close()
		if rErr != nil {
			lastErr = rErr
			continue
		}
		if resp.StatusCode != http.StatusOK {
			lastErr = fmt.Errorf("路由器返回 HTTP %d", resp.StatusCode)
			continue
		}
		var meta RouterHelperMeta
		if err := json.Unmarshal(body, &meta); err != nil {
			lastErr = fmt.Errorf("解析版本元数据失败: %w", err)
			continue
		}
		if !meta.OK {
			lastErr = errors.New("路由器返回未就绪状态")
			continue
		}
		return meta, cand, nil
	}
	if lastErr == nil {
		lastErr = errors.New("无法连接路由器获取版本信息")
	}
	return RouterHelperMeta{}, updateEndpointCandidate{}, lastErr
}

// CheckForUpdate queries the router for helper-meta and compares SHA-256 with the running binary.
func (m *SelfUpdateManager) CheckForUpdate(ctx context.Context, manual bool) (SelfUpdateStatus, error) {
	m.mu.Lock()
	m.checking = true
	if manual {
		m.lastError = ""
	}
	m.mu.Unlock()

	defer func() {
		m.mu.Lock()
		m.checking = false
		m.mu.Unlock()
	}()

	localSHA, shaErr := m.LocalSHA256()
	meta, cand, err := m.fetchRouterMeta(ctx)
	now := time.Now()
	if err != nil {
		m.mu.Lock()
		m.lastCheckedAt = now
		m.lastError = err.Error()
		m.mu.Unlock()
		return m.StatusSnapshot(), err
	}

	hasUpdate := meta.Available && shaErr == nil && CompareHelperSHA256(localSHA, meta.SHA256)
	remoteSHA := strings.ToLower(strings.TrimSpace(meta.SHA256))

	var shouldNotify bool
	var balloonFn func(string, string)

	m.mu.Lock()
	m.lastCheckedAt = now
	m.lastError = ""
	m.remoteAvailable = meta.Available
	m.remoteVersion = strings.TrimSpace(meta.Version)
	m.remoteSHA = remoteSHA
	m.remoteSize = meta.SizeBytes
	m.remoteUpdatedAt = strings.TrimSpace(meta.UpdatedAt)
	m.remoteDownload = strings.TrimSpace(meta.DownloadURL)
	m.remoteBaseURL = cand.baseURL
	m.remoteSource = cand.source
	m.updateAvailable = hasUpdate
	if hasUpdate && remoteSHA != "" && m.notifiedSHA != remoteSHA {
		m.notifiedSHA = remoteSHA
		shouldNotify = true
		balloonFn = m.onBalloon
	}
	m.mu.Unlock()

	if shouldNotify && balloonFn != nil {
		balloonFn(AppNameCN+"发现新版", "发现成蹊电脑助手新版，打开面板可一键更新并重启")
	}
	return m.StatusSnapshot(), nil
}

// ApplySelfUpdate downloads the router's CairnHelper.exe, verifies its size/SHA-256/--version,
// atomically swaps the running binary, releases the single-instance lock, launches the new binary,
// and requests graceful shutdown of the old process.
func (m *SelfUpdateManager) ApplySelfUpdate(ctx context.Context) error {
	m.applyMu.Lock()
	defer m.applyMu.Unlock()

	m.mu.Lock()
	if m.updating {
		m.mu.Unlock()
		return errors.New("正在执行更新，请稍候")
	}
	m.updating = true
	m.lastError = ""
	m.mu.Unlock()

	succeeded := false
	defer func() {
		m.mu.Lock()
		m.updating = false
		if succeeded {
			m.restartScheduled = true
		}
		m.mu.Unlock()
	}()

	exePath, err := m.currentExePath()
	if err != nil || strings.TrimSpace(exePath) == "" {
		return m.failUpdate(fmt.Errorf("无法定位当前程序路径: %w", err))
	}

	meta, cand, err := m.fetchRouterMeta(ctx)
	if err != nil {
		return m.failUpdate(fmt.Errorf("获取路由器最新版本信息失败: %w", err))
	}
	if !meta.Available || strings.TrimSpace(meta.SHA256) == "" {
		return m.failUpdate(errors.New("路由器尚未放置可下载的 CairnHelper.exe"))
	}

	dlURL := resolveSelfUpdateDownloadURL(cand, meta.DownloadURL)

	newPath := exePath + ".new"
	zipTmpPath := exePath + ".bundle.zip.tmp"
	_ = os.Remove(newPath)
	_ = os.Remove(zipTmpPath)
	defer os.Remove(zipTmpPath)

	var downloadedSize int64
	var downloadedSHA string
	usedZipBundle := false

	zipURL := cand.baseURL + defaultSelfUpdateZipPath
	if zipSize, _, zErr := m.downloadUpdateBinary(ctx, zipURL, cand.token, zipTmpPath); zErr == nil && zipSize > 0 {
		if exeSz, exeSHA, exErr := extractExeFromBundleZip(zipTmpPath, newPath); exErr == nil {
			downloadedSize = exeSz
			downloadedSHA = exeSHA
			usedZipBundle = true
		} else {
			_ = os.Remove(newPath)
		}
	}

	if !usedZipBundle {
		var dlErr error
		downloadedSize, downloadedSHA, dlErr = m.downloadUpdateBinary(ctx, dlURL, cand.token, newPath)
		if dlErr != nil {
			_ = os.Remove(newPath)
			return m.failUpdate(dlErr)
		}
	}

	m.mu.RLock()
	minBytes := m.minBinaryBytes
	verifyFn := m.verifyBinaryFn
	launchFn := m.launchBinaryFn
	reloadSvcFn := m.reloadRoamingSvcFn
	releaseFn := m.releaseSingleFn
	exitFn := m.requestExitFn
	m.mu.RUnlock()

	if minBytes <= 0 {
		minBytes = defaultSelfUpdateMinBytes
	}
	if downloadedSize < minBytes {
		_ = os.Remove(newPath)
		return m.failUpdate(fmt.Errorf("下载文件体积异常 (%d 字节，低于安全下限 %d 字节)，已中止替换", downloadedSize, minBytes))
	}
	if !strings.EqualFold(downloadedSHA, strings.TrimSpace(meta.SHA256)) {
		_ = os.Remove(newPath)
		return m.failUpdate(fmt.Errorf("下载文件 SHA-256 校验不匹配（期望 %s，实际 %s），已中止替换", meta.SHA256, downloadedSHA))
	}

	if verifyFn != nil {
		vCtx, vCancel := context.WithTimeout(ctx, 8*time.Second)
		vErr := verifyFn(vCtx, newPath)
		vCancel()
		if vErr != nil {
			_ = os.Remove(newPath)
			return m.failUpdate(fmt.Errorf("新版程序自检 (--version) 未通过，已中止替换: %w", vErr))
		}
	}

	// If downloaded from the full green zip bundle, atomically sync 使用说明.html (always)
	// and missing easytier-core.exe / Packet.dll into the same directory as CairnHelper.exe.
	if usedZipBundle {
		_ = syncCompanionFilesFromBundleZip(zipTmpPath, filepath.Dir(exePath))
	}

	if err := replaceExecutableAtomically(exePath, newPath); err != nil {
		_ = os.Remove(newPath)
		return m.failUpdate(fmt.Errorf("原地替换程序失败: %w", err))
	}

	// Best-effort hot-reload CairnRoamingSvc so Windows SCM restarts it on the new CairnHelper.exe
	// without UAC and releases any file handle held on old .old* backups.
	if reloadSvcFn != nil {
		rCtx, rCancel := context.WithTimeout(ctx, 2*time.Second)
		_ = reloadSvcFn(rCtx)
		rCancel()
	}

	// Release single-instance mutex before spawning the new executable so it starts cleanly.
	if releaseFn != nil {
		releaseFn()
	}

	if launchFn != nil {
		if err := launchFn(exePath); err != nil {
			return m.failUpdate(fmt.Errorf("新版已就位，但拉起新进程失败，请手动双击打开: %w", err))
		}
	}

	succeeded = true
	if exitFn != nil {
		go func() {
			time.Sleep(350 * time.Millisecond)
			exitFn()
		}()
	}
	return nil
}

func (m *SelfUpdateManager) failUpdate(err error) error {
	m.mu.Lock()
	m.lastError = err.Error()
	m.mu.Unlock()
	return err
}

func (m *SelfUpdateManager) downloadUpdateBinary(ctx context.Context, dlURL, token, destPath string) (int64, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, dlURL, nil)
	if err != nil {
		return 0, "", fmt.Errorf("构造下载请求失败: %w", err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := m.downloadHTTPClient().Do(req)
	if err != nil {
		return 0, "", fmt.Errorf("下载新版失败: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0, "", fmt.Errorf("下载新版失败：路由器返回 HTTP %d", resp.StatusCode)
	}

	f, err := os.OpenFile(destPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0755)
	if err != nil {
		return 0, "", fmt.Errorf("创建临时更新文件失败: %w", err)
	}
	h := sha256.New()
	limited := io.LimitReader(resp.Body, defaultSelfUpdateMaxBytes+1)
	n, copyErr := io.Copy(io.MultiWriter(f, h), limited)
	closeErr := f.Close()
	if copyErr != nil {
		return 0, "", fmt.Errorf("写入新版文件失败: %w", copyErr)
	}
	if closeErr != nil {
		return 0, "", fmt.Errorf("关闭新版文件失败: %w", closeErr)
	}
	if n > defaultSelfUpdateMaxBytes {
		return 0, "", errors.New("下载文件超过安全大小上限")
	}
	return n, hex.EncodeToString(h.Sum(nil)), nil
}

// replaceExecutableAtomically performs the Windows-safe rename dance:
// best-effort cleanup of unlocked stale .old* backups -> rename <exe> to <exe>.old.<unix_nano> ->
// rename <exe>.new to <exe> (rollback on failure). Locked legacy backups never block updates.
func replaceExecutableAtomically(exePath, newPath string) error {
	CleanupStaleUpdateBackups(exePath)

	oldPath := fmt.Sprintf("%s.old.%d", exePath, time.Now().UnixNano())
	for i := 0; i < 8; i++ {
		if _, err := os.Stat(oldPath); os.IsNotExist(err) {
			break
		}
		oldPath = fmt.Sprintf("%s.old.%d.%d", exePath, time.Now().UnixNano(), i+1)
	}

	if err := os.Rename(exePath, oldPath); err != nil {
		return fmt.Errorf("重命名运行中程序失败: %w", err)
	}
	if err := os.Rename(newPath, exePath); err != nil {
		// Best-effort rollback so the user is never left without CairnHelper.exe.
		_ = os.Rename(oldPath, exePath)
		return fmt.Errorf("替换新版程序失败: %w", err)
	}
	return nil
}

func defaultReloadRoamingService(ctx context.Context) error {
	client := NewRoamingServiceClient("", "")
	return client.ReloadSelf(ctx)
}

func defaultVerifyHelperBinary(ctx context.Context, binPath string) error {
	cmd := exec.CommandContext(ctx, binPath, "--version")
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: 0x08000000, // CREATE_NO_WINDOW
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%v (output=%q)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func defaultLaunchUpdatedHelper(exePath string) error {
	// Launch without --silent so the upgraded helper immediately opens the control panel.
	cmd := exec.Command(exePath)
	cmd.Dir = filepath.Dir(exePath)
	if err := cmd.Start(); err != nil {
		return err
	}
	if cmd.Process != nil {
		_ = cmd.Process.Release()
	}
	return nil
}

// extractExeFromBundleZip locates CairnHelper.exe inside the downloaded green bundle zip,
// extracts it to destPath, and returns its byte size and lowercase SHA-256 hex digest.
func extractExeFromBundleZip(zipPath, destPath string) (int64, string, error) {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return 0, "", err
	}
	defer zr.Close()

	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		base := filepath.Base(strings.ReplaceAll(f.Name, "\\", "/"))
		if !strings.EqualFold(base, "CairnHelper.exe") {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return 0, "", err
		}
		out, err := os.OpenFile(destPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0755)
		if err != nil {
			rc.Close()
			return 0, "", err
		}
		h := sha256.New()
		n, copyErr := io.Copy(io.MultiWriter(out, h), io.LimitReader(rc, defaultSelfUpdateMaxBytes+1))
		closeOutErr := out.Close()
		rc.Close()
		if copyErr != nil {
			return 0, "", copyErr
		}
		if closeOutErr != nil {
			return 0, "", closeOutErr
		}
		if n > defaultSelfUpdateMaxBytes {
			return 0, "", errors.New("zip 内 CairnHelper.exe 体积超过安全上限")
		}
		return n, hex.EncodeToString(h.Sum(nil)), nil
	}
	return 0, "", errors.New("zip 压缩包中未找到 CairnHelper.exe")
}

// syncCompanionFilesFromBundleZip atomically syncs 使用说明.html (always updated) and missing
// easytier-core.exe / Packet.dll / wintun.dll from the downloaded bundle zip into targetDir.
func syncCompanionFilesFromBundleZip(zipPath, targetDir string) error {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return err
	}
	defer zr.Close()

	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		base := filepath.Base(strings.ReplaceAll(f.Name, "\\", "/"))
		var destName string
		var overwrite bool
		var perm os.FileMode = 0644

		switch {
		case base == "使用说明.html":
			destName = "使用说明.html"
			overwrite = true
		case strings.EqualFold(base, "easytier-core.exe"):
			destName = "easytier-core.exe"
			overwrite = false
			perm = 0755
		case strings.EqualFold(base, "Packet.dll"):
			destName = "Packet.dll"
			overwrite = false
			perm = 0644
		case strings.EqualFold(base, "wintun.dll"):
			destName = "wintun.dll"
			overwrite = false
			perm = 0644
		default:
			continue
		}

		destPath := filepath.Join(targetDir, destName)
		if !overwrite {
			if st, statErr := os.Stat(destPath); statErr == nil && st.Size() > 0 {
				continue
			}
		}

		tmpPath := destPath + ".sync.tmp"
		_ = os.Remove(tmpPath)
		rc, err := f.Open()
		if err != nil {
			continue
		}
		out, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, perm)
		if err != nil {
			rc.Close()
			continue
		}
		n, copyErr := io.Copy(out, io.LimitReader(rc, defaultSelfUpdateMaxBytes+1))
		closeErr := out.Close()
		rc.Close()
		if copyErr != nil || closeErr != nil || n == 0 || n > defaultSelfUpdateMaxBytes {
			_ = os.Remove(tmpPath)
			continue
		}
		if err := atomicReplaceFile(tmpPath, destPath); err != nil {
			_ = os.Remove(tmpPath)
		}
	}
	return nil
}
