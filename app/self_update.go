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
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	defaultSelfUpdateInitialDelay      = 5 * time.Second
	defaultSelfUpdateCheckInterval     = 10 * time.Minute
	defaultSelfUpdateAutoTriggerMinGap = 3 * time.Minute
	defaultSelfUpdateMinBytes          = int64(1 << 20) // 1 MB sanity floor to prevent corrupt/HTML downloads
	defaultSelfUpdateMaxBytes          = int64(128 << 20)
	defaultSelfUpdateZipPath           = "/api/client-downloads/CairnHelper-Windows-%E5%AE%8C%E6%95%B4%E7%BB%BF%E8%89%B2%E5%8C%85.zip"
	DefaultGitHubLatestJSONURL         = "https://raw.githubusercontent.com/getcairnos/desktop/main/latest.json"
	DefaultCOSLatestJSONURL            = "https://cairnos-1251061640.cos.ap-guangzhou.myqcloud.com/desktop/latest.json"
	DefaultCOSDesktopBaseURL           = "https://cairnos-1251061640.cos.ap-guangzhou.myqcloud.com/desktop/"
	officialCOSHost                    = "cairnos-1251061640.cos.ap-guangzhou.myqcloud.com"
	officialDownloadDomainHost         = "dl.cairnos.net"
	officialCOSPathPrefix              = "/desktop/"
	officialDesktopReleasePathPrefix   = "/getcairnos/desktop/releases/"
)

var defaultGitHubRawMirrorPrefixes = []string{
	"https://gh-proxy.org/",
	"https://cdn.gh-proxy.com/",
}

// RouterHelperMeta mirrors GET /api/client-downloads/helper-meta on the router
// as well as GitHub official latest.json manifest.
type RouterHelperMeta struct {
	OK             bool   `json:"ok"`
	Available      bool   `json:"available"`
	Filename       string `json:"filename,omitempty"`
	Version        string `json:"version,omitempty"`
	VersionDisplay string `json:"version_display,omitempty"`
	MinCoreVersion string `json:"min_core_version,omitempty"`
	SHA256         string `json:"sha256,omitempty"`
	SizeBytes      int64  `json:"size_bytes,omitempty"`
	ZipFilename    string `json:"zip_filename,omitempty"`
	ZipSHA256      string `json:"zip_sha256,omitempty"`
	ZipSizeBytes   int64  `json:"zip_size_bytes,omitempty"`
	ZipDownloadURL string `json:"zip_download_url,omitempty"`
	UpdatedAt      string `json:"updated_at,omitempty"`
	DownloadURL    string `json:"download_url,omitempty"`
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
	handoffStateFn   func(active bool)

	// Testable hooks
	exePathFn            func() (string, error)
	baseURLOvr           string
	githubMetaURLOvr     string
	githubMetaMirrorsOvr []string
	currentVersionOvr    string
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
	remoteZipSHA     string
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
	lastTriggerAt    time.Time
	lastError        string
	notifiedSHA      string

	started     bool
	stopped     bool
	cancel      context.CancelFunc
	bgCtx       context.Context
	bgCancel    context.CancelFunc
	bgWG        sync.WaitGroup
	lifecycleMu sync.Mutex
}

func NewSelfUpdateManager(
	getRouterConn func() (string, int, *PairingCache),
	getRoamingPort func() int,
	onBalloon func(title, body string),
) *SelfUpdateManager {
	bgCtx, bgCancel := context.WithCancel(context.Background())
	return &SelfUpdateManager{
		getRouterConn:      getRouterConn,
		getRoamingPort:     getRoamingPort,
		onBalloon:          onBalloon,
		exePathFn:          os.Executable,
		githubMetaURLOvr:   strings.TrimSpace(os.Getenv("CAIRN_HELPER_UPDATE_URL")),
		minBinaryBytes:     defaultSelfUpdateMinBytes,
		verifyBinaryFn:     defaultVerifyHelperBinary,
		launchBinaryFn:     defaultLaunchUpdatedHelper,
		reloadRoamingSvcFn: defaultReloadRoamingService,
		initialDelay:       defaultSelfUpdateInitialDelay,
		checkInterval:      defaultSelfUpdateCheckInterval,
		bgCtx:              bgCtx,
		bgCancel:           bgCancel,
	}
}

func (m *SelfUpdateManager) SetLifecycleHooks(releaseSingleFn, requestExitFn func()) {
	m.mu.Lock()
	m.releaseSingleFn = releaseSingleFn
	m.requestExitFn = requestExitFn
	m.mu.Unlock()
}

// SetHandoffStateHook registers an optional hook called immediately before launching the newly
// swapped binary (active=true) and rolled back (active=false) if launching fails, closing the
// 180ms window between spawning the new process and triggering graceful exit.
func (m *SelfUpdateManager) SetHandoffStateHook(fn func(active bool)) {
	m.mu.Lock()
	m.handoffStateFn = fn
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

	m.lifecycleMu.Lock()
	defer m.lifecycleMu.Unlock()

	m.mu.Lock()
	if m.started {
		m.mu.Unlock()
		return
	}
	if m.stopped || m.bgCtx == nil || m.bgCtx.Err() != nil {
		m.bgCtx, m.bgCancel = context.WithCancel(context.Background())
		m.stopped = false
	}
	ctx, cancel := context.WithCancel(m.bgCtx)
	m.started = true
	m.cancel = cancel
	initDelay := m.initialDelay
	interval := m.checkInterval
	m.bgWG.Add(1)
	m.mu.Unlock()

	if initDelay <= 0 {
		initDelay = defaultSelfUpdateInitialDelay
	}
	if interval <= 0 {
		interval = defaultSelfUpdateCheckInterval
	}

	go func() {
		defer m.bgWG.Done()
		timer := time.NewTimer(initDelay)
		defer timer.Stop()

		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			m.MaybeTriggerBackgroundCheck(defaultSelfUpdateAutoTriggerMinGap)
		}

		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				m.MaybeTriggerBackgroundCheck(defaultSelfUpdateAutoTriggerMinGap)
			}
		}
	}()
}

func (m *SelfUpdateManager) Stop() {
	m.lifecycleMu.Lock()
	defer m.lifecycleMu.Unlock()

	m.mu.Lock()
	cancel := m.cancel
	bgCancel := m.bgCancel
	m.cancel = nil
	m.bgCancel = nil
	m.bgCtx = nil
	m.started = false
	m.stopped = true
	m.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if bgCancel != nil {
		bgCancel()
	}
	m.bgWG.Wait()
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

// parseSemver parses a semantic version string such as "v1.3.6", "1.3.6", or "v1.3.6 (1219-1318)".
func parseSemver(raw string) ([3]int, bool) {
	var out [3]int
	s := strings.TrimSpace(raw)
	if s == "" {
		return out, false
	}
	if fields := strings.Fields(s); len(fields) > 0 {
		s = fields[0]
	}
	s = strings.TrimPrefix(strings.TrimPrefix(s, "v"), "V")
	if idx := strings.IndexAny(s, "-+"); idx >= 0 {
		s = s[:idx]
	}
	parts := strings.Split(s, ".")
	if len(parts) < 2 || len(parts) > 3 {
		return out, false
	}
	for i, p := range parts {
		if p == "" {
			return out, false
		}
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return out, false
		}
		out[i] = n
	}
	return out, true
}

// compareSemver compares two semantic versions.
// Returns (1, true) if a > b, (-1, true) if a < b, (0, true) if a == b,
// or (0, false) if either version cannot be parsed as semver.
func compareSemver(a, b string) (int, bool) {
	va, okA := parseSemver(a)
	vb, okB := parseSemver(b)
	if !okA || !okB {
		return 0, false
	}
	for i := 0; i < 3; i++ {
		if va[i] > vb[i] {
			return 1, true
		}
		if va[i] < vb[i] {
			return -1, true
		}
	}
	return 0, true
}

func (m *SelfUpdateManager) currentVersion() string {
	m.mu.RLock()
	ovr := strings.TrimSpace(m.currentVersionOvr)
	m.mu.RUnlock()
	if ovr != "" {
		return ovr
	}
	return AppVersion
}

func (m *SelfUpdateManager) githubMetaURL() string {
	m.mu.RLock()
	ghOvr := strings.TrimSpace(m.githubMetaURLOvr)
	baseOvr := strings.TrimSpace(m.baseURLOvr)
	m.mu.RUnlock()
	if ghOvr != "" {
		if strings.EqualFold(ghOvr, "off") || strings.EqualFold(ghOvr, "disabled") {
			return ""
		}
		return ghOvr
	}
	// When unit tests override baseURLOvr without setting githubMetaURLOvr, stay offline deterministic.
	if baseOvr != "" {
		return ""
	}
	return DefaultGitHubLatestJSONURL
}

func (m *SelfUpdateManager) allowedTestHost() string {
	m.mu.RLock()
	ghOvr := strings.TrimSpace(m.githubMetaURLOvr)
	m.mu.RUnlock()
	if ghOvr == "" || strings.EqualFold(ghOvr, "off") || strings.EqualFold(ghOvr, "disabled") {
		return ""
	}
	u, err := url.Parse(ghOvr)
	if err != nil {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(u.Host))
}

func isTrustedGitHubMetaMirrorHost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	if idx := strings.LastIndex(h, ":"); idx > 0 && !strings.Contains(h, "]") {
		h = h[:idx]
	}
	switch h {
	case "gh-proxy.org", "cdn.gh-proxy.com":
		return true
	default:
		return false
	}
}

func isTrustedCOSHost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	if idx := strings.LastIndex(h, ":"); idx > 0 && !strings.Contains(h, "]") {
		h = h[:idx]
	}
	return h == officialCOSHost || h == officialDownloadDomainHost
}

// validateOfficialDesktopReleaseURL strictly ensures that download URLs returned by latest.json
// (including via domestic GitHub Raw mirrors or Tencent Cloud COS official mirror) point ONLY to
// official getcairnos/desktop releases or official COS /desktop/ paths to prevent mirror poisoning.
func validateOfficialDesktopReleaseURL(dlURL string, allowedTestHost string) error {
	raw := strings.TrimSpace(dlURL)
	if raw == "" {
		return errors.New("官方更新清单缺少下载地址")
	}
	rawLower := strings.ToLower(raw)
	if strings.Contains(raw, "\\") || strings.Contains(raw, "..") ||
		strings.Contains(rawLower, "%2e") || strings.Contains(rawLower, "%5c") || strings.Contains(rawLower, "%2f") {
		return fmt.Errorf("拒绝包含非法路径字符的下载地址: %s", raw)
	}
	u, err := url.Parse(raw)
	if err != nil || u == nil || u.Host == "" {
		return errors.New("官方更新下载地址无效")
	}
	if u.User != nil {
		return errors.New("官方更新下载地址不允许包含认证信息")
	}
	hostLower := strings.ToLower(strings.TrimSpace(u.Host))
	if allowedTestHost != "" && hostLower == strings.ToLower(strings.TrimSpace(allowedTestHost)) {
		return nil
	}
	if !strings.EqualFold(u.Scheme, "https") {
		return errors.New("官方更新源仅允许 HTTPS 下载")
	}
	if strings.Contains(u.Path, "\\") || strings.Contains(u.Path, "..") ||
		strings.Contains(u.RawPath, "\\") || strings.Contains(u.RawPath, "..") {
		return fmt.Errorf("拒绝包含路径穿越的下载地址: %s", u.Path)
	}
	cleaned := path.Clean(u.Path)
	if hostLower == "github.com" {
		if cleaned != u.Path || !strings.HasPrefix(cleaned, officialDesktopReleasePathPrefix) {
			return fmt.Errorf("拒绝非官方发布仓库路径（防镜像投毒）: %s", u.Path)
		}
		return nil
	}
	if isTrustedCOSHost(hostLower) {
		if cleaned != u.Path || !strings.HasPrefix(cleaned, officialCOSPathPrefix) {
			return fmt.Errorf("拒绝非官方 COS 更新路径（防镜像投毒）: %s", u.Path)
		}
		return nil
	}
	return fmt.Errorf("拒绝非官方 GitHub/COS 下载地址（防镜像投毒）: %s", u.Host)
}

func githubMetaCandidateURLsFor(primaryURL string, mirrorsOvr []string) []string {
	primary := strings.TrimSpace(primaryURL)
	if primary == "" {
		return nil
	}
	if len(mirrorsOvr) > 0 {
		out := make([]string, 0, 1+len(mirrorsOvr))
		out = append(out, primary)
		for _, m := range mirrorsOvr {
			if trimmed := strings.TrimSpace(m); trimmed != "" {
				out = append(out, trimmed)
			}
		}
		return out
	}
	if primary != DefaultGitHubLatestJSONURL {
		return []string{primary}
	}
	out := make([]string, 0, 2+len(defaultGitHubRawMirrorPrefixes))
	out = append(out, primary)
	for _, prefix := range defaultGitHubRawMirrorPrefixes {
		out = append(out, prefix+primary)
	}
	out = append(out, DefaultCOSLatestJSONURL)
	return out
}

func (m *SelfUpdateManager) githubMetaCandidateURLs() ([]string, bool) {
	primary := m.githubMetaURL()
	m.mu.RLock()
	mirrors := append([]string(nil), m.githubMetaMirrorsOvr...)
	m.mu.RUnlock()
	return githubMetaCandidateURLsFor(primary, mirrors), len(mirrors) > 0
}

func isTrustedGitHubHost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	if idx := strings.LastIndex(h, ":"); idx > 0 && !strings.Contains(h, "]") {
		h = h[:idx]
	}
	switch h {
	case "github.com",
		"objects.githubusercontent.com",
		"release-assets.githubusercontent.com",
		"raw.githubusercontent.com",
		"codeload.github.com":
		return true
	default:
		return false
	}
}

// validateUpdateDownloadURL enforces strict SSRF protection on download & redirect targets.
func validateUpdateDownloadURL(dlURL string, cand updateEndpointCandidate, allowedTestHost string) error {
	u, err := url.Parse(strings.TrimSpace(dlURL))
	if err != nil || u == nil || u.Host == "" {
		return errors.New("更新下载地址无效")
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return fmt.Errorf("不支持的下载协议: %s", u.Scheme)
	}
	hostLower := strings.ToLower(strings.TrimSpace(u.Host))
	if cand.source == "github" {
		if allowedTestHost != "" && hostLower == strings.ToLower(strings.TrimSpace(allowedTestHost)) {
			return nil
		}
		if scheme != "https" {
			return errors.New("官方更新源仅允许 HTTPS 下载")
		}
		if !isTrustedGitHubHost(hostLower) && !isTrustedCOSHost(hostLower) {
			return fmt.Errorf("拒绝从非受信任主机下载更新: %s", u.Host)
		}
		if isTrustedCOSHost(hostLower) {
			rawLower := strings.ToLower(strings.TrimSpace(dlURL))
			if strings.Contains(dlURL, "\\") || strings.Contains(dlURL, "..") ||
				strings.Contains(rawLower, "%2e") || strings.Contains(rawLower, "%5c") || strings.Contains(rawLower, "%2f") ||
				strings.Contains(u.RawPath, "\\") || strings.Contains(u.RawPath, "..") {
				return fmt.Errorf("拒绝包含非法路径字符的 COS 下载地址: %s", u.Path)
			}
			cleaned := path.Clean(u.Path)
			if cleaned != u.Path || !strings.HasPrefix(cleaned, officialCOSPathPrefix) {
				return fmt.Errorf("拒绝非官方 COS 下载路径: %s", u.Path)
			}
		}
		return nil
	}
	// Router direct / roaming source: must stay on the same scheme & host as cand.baseURL.
	baseU, err := url.Parse(strings.TrimSpace(cand.baseURL))
	if err != nil || baseU == nil || baseU.Host == "" {
		return errors.New("路由器更新源地址无效")
	}
	if !strings.EqualFold(u.Scheme, baseU.Scheme) || !strings.EqualFold(u.Host, baseU.Host) {
		return fmt.Errorf("拒绝从非当前路由器主机下载更新: %s", u.Host)
	}
	return nil
}

func isZipDownloadURL(dlURL string) bool {
	u, err := url.Parse(strings.TrimSpace(dlURL))
	if err != nil || u == nil {
		return strings.HasSuffix(strings.ToLower(strings.TrimSpace(dlURL)), ".zip")
	}
	return strings.HasSuffix(strings.ToLower(u.Path), ".zip")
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

// MaybeTriggerBackgroundCheck triggers a non-blocking background update check if no check/update/restart
// is in progress and both lastCheckedAt and lastTriggerAt are older than minInterval.
// It uses lastTriggerAt under lock to debounce concurrent callers (e.g. multiple panel opens in the same second).
func (m *SelfUpdateManager) MaybeTriggerBackgroundCheck(minInterval time.Duration) bool {
	if minInterval <= 0 {
		minInterval = defaultSelfUpdateAutoTriggerMinGap
	}
	now := time.Now()
	m.mu.Lock()
	if m.stopped || m.checking || m.updating || m.restartScheduled {
		m.mu.Unlock()
		return false
	}
	if !m.lastCheckedAt.IsZero() && now.Sub(m.lastCheckedAt) < minInterval {
		m.mu.Unlock()
		return false
	}
	if !m.lastTriggerAt.IsZero() && now.Sub(m.lastTriggerAt) < minInterval {
		m.mu.Unlock()
		return false
	}
	if m.bgCtx == nil {
		m.bgCtx, m.bgCancel = context.WithCancel(context.Background())
	}
	if m.bgCtx.Err() != nil {
		m.mu.Unlock()
		return false
	}
	parentCtx := m.bgCtx
	m.lastTriggerAt = now
	m.bgWG.Add(1)
	m.mu.Unlock()

	go func() {
		defer m.bgWG.Done()
		ctx, cancel := context.WithTimeout(parentCtx, 18*time.Second)
		defer cancel()
		_, _ = m.CheckForUpdate(ctx, false)
	}()
	return true
}

// TriggerAutoCheckIfStale triggers a non-blocking update check if no check has run in the last 5 minutes.
func (m *SelfUpdateManager) TriggerAutoCheckIfStale() {
	m.MaybeTriggerBackgroundCheck(5 * time.Minute)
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

func (m *SelfUpdateManager) redirectGuard(cand updateEndpointCandidate) func(req *http.Request, via []*http.Request) error {
	testHost := m.allowedTestHost()
	return func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("更新请求重定向次数过多")
		}
		if err := validateUpdateDownloadURL(req.URL.String(), cand, testHost); err != nil {
			return err
		}
		// Never forward router bearer tokens across host changes.
		if len(via) > 0 && !strings.EqualFold(req.URL.Host, via[0].URL.Host) {
			req.Header.Del("Authorization")
		}
		return nil
	}
}

func (m *SelfUpdateManager) metaHTTPClient(cand updateEndpointCandidate) *http.Client {
	m.mu.RLock()
	hc := m.httpClient
	m.mu.RUnlock()
	var transport http.RoundTripper
	timeout := 6 * time.Second
	if hc != nil {
		transport = hc.Transport
		if hc.Timeout > 0 {
			timeout = hc.Timeout
		}
	} else {
		transport = &http.Transport{
			Proxy: nil,
			DialContext: (&net.Dialer{
				Timeout: 3 * time.Second,
			}).DialContext,
		}
	}
	return &http.Client{
		Timeout:       timeout,
		Transport:     transport,
		CheckRedirect: m.redirectGuard(cand),
	}
}

func (m *SelfUpdateManager) githubMetaRedirectGuard(cand updateEndpointCandidate, allowedHosts map[string]bool) func(req *http.Request, via []*http.Request) error {
	testHost := m.allowedTestHost()
	return func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("更新请求重定向次数过多")
		}
		hostLower := strings.ToLower(strings.TrimSpace(req.URL.Host))
		if allowedHosts[hostLower] && (strings.EqualFold(req.URL.Scheme, "https") || (testHost != "" && hostLower == testHost)) {
			return nil
		}
		if isTrustedGitHubMetaMirrorHost(hostLower) && strings.EqualFold(req.URL.Scheme, "https") {
			return nil
		}
		return validateUpdateDownloadURL(req.URL.String(), cand, testHost)
	}
}

func (m *SelfUpdateManager) githubMetaHTTPClient(cand updateEndpointCandidate, allowedHosts map[string]bool) *http.Client {
	m.mu.RLock()
	hc := m.httpClient
	m.mu.RUnlock()
	var transport http.RoundTripper
	timeout := 5 * time.Second
	if hc != nil {
		transport = hc.Transport
		if hc.Timeout > 0 {
			timeout = hc.Timeout
		}
	} else {
		transport = &http.Transport{
			Proxy: resolveSystemProxyURL,
			DialContext: (&net.Dialer{
				Timeout: 4 * time.Second,
			}).DialContext,
		}
	}
	return &http.Client{
		Timeout:       timeout,
		Transport:     transport,
		CheckRedirect: m.githubMetaRedirectGuard(cand, allowedHosts),
	}
}

func (m *SelfUpdateManager) downloadHTTPClient(cand updateEndpointCandidate) *http.Client {
	m.mu.RLock()
	hc := m.httpClient
	m.mu.RUnlock()

	var transport http.RoundTripper
	timeout := 120 * time.Second
	if hc != nil {
		transport = hc.Transport
		if hc.Timeout > 0 {
			timeout = hc.Timeout
		}
	} else {
		proxyFn := resolveSystemProxyURL
		if cand.source != "github" {
			proxyFn = nil
		}
		transport = &http.Transport{
			Proxy: proxyFn,
			DialContext: (&net.Dialer{
				Timeout: 8 * time.Second,
			}).DialContext,
		}
	}
	return &http.Client{
		Timeout:       timeout,
		Transport:     transport,
		CheckRedirect: m.redirectGuard(cand),
	}
}

func (m *SelfUpdateManager) fetchGitHubMeta(ctx context.Context) (RouterHelperMeta, updateEndpointCandidate, error) {
	candidates, hasMirrorsOvr := m.githubMetaCandidateURLs()
	if len(candidates) == 0 {
		return RouterHelperMeta{}, updateEndpointCandidate{}, errors.New("GitHub 官方更新源未启用")
	}
	cand := updateEndpointCandidate{baseURL: "", source: "github"}
	testHost := m.allowedTestHost()

	allowedMetaHosts := make(map[string]bool, len(candidates))
	for _, raw := range candidates {
		if u, err := url.Parse(raw); err == nil && u != nil && u.Host != "" {
			allowedMetaHosts[strings.ToLower(strings.TrimSpace(u.Host))] = true
		}
	}

	var lastErr error
	for _, metaURL := range candidates {
		if ctx.Err() != nil {
			if lastErr != nil {
				return RouterHelperMeta{}, updateEndpointCandidate{}, lastErr
			}
			return RouterHelperMeta{}, updateEndpointCandidate{}, ctx.Err()
		}
		u, parseErr := url.Parse(metaURL)
		if parseErr != nil || u == nil || u.Host == "" {
			lastErr = errors.New("更新清单地址无效")
			continue
		}
		hostLower := strings.ToLower(strings.TrimSpace(u.Host))
		isMirror := isTrustedGitHubMetaMirrorHost(hostLower)
		if !isMirror && !(hasMirrorsOvr && allowedMetaHosts[hostLower]) {
			if err := validateUpdateDownloadURL(metaURL, cand, testHost); err != nil {
				lastErr = err
				continue
			}
		} else if isMirror && !strings.EqualFold(u.Scheme, "https") {
			lastErr = errors.New("官方镜像仅允许 HTTPS")
			continue
		}

		attemptCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		req, err := http.NewRequestWithContext(attemptCtx, http.MethodGet, metaURL, nil)
		if err != nil {
			cancel()
			lastErr = err
			continue
		}
		req.Header.Set("User-Agent", fmt.Sprintf("%s/%s", AppNameEN, m.currentVersion()))
		resp, err := m.githubMetaHTTPClient(cand, allowedMetaHosts).Do(req)
		if err != nil {
			cancel()
			lastErr = fmt.Errorf("连接 GitHub 官方源失败: %w", err)
			continue
		}
		body, rErr := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
		resp.Body.Close()
		cancel()
		if rErr != nil {
			lastErr = fmt.Errorf("读取 GitHub 官方源响应失败: %w", rErr)
			continue
		}
		if resp.StatusCode != http.StatusOK {
			lastErr = fmt.Errorf("GitHub 官方源返回 HTTP %d", resp.StatusCode)
			continue
		}
		var meta RouterHelperMeta
		if err := json.Unmarshal(body, &meta); err != nil {
			lastErr = fmt.Errorf("解析 GitHub 官方清单失败: %w", err)
			continue
		}
		if strings.TrimSpace(meta.DownloadURL) == "" && strings.TrimSpace(meta.ZipDownloadURL) != "" {
			meta.DownloadURL = strings.TrimSpace(meta.ZipDownloadURL)
		}
		if !meta.Available && strings.TrimSpace(meta.Version) != "" && strings.TrimSpace(meta.DownloadURL) != "" {
			meta.Available = true
		}
		if !meta.Available {
			lastErr = errors.New("GitHub 官方源暂无可用安装包")
			continue
		}
		// Anti-poisoning guard: even when latest.json is fetched via a domestic Raw mirror,
		// download_url / zip_download_url MUST strictly point to https://github.com/getcairnos/desktop/releases/...
		if err := validateOfficialDesktopReleaseURL(meta.DownloadURL, testHost); err != nil {
			lastErr = err
			continue
		}
		if strings.TrimSpace(meta.ZipDownloadURL) != "" {
			if err := validateOfficialDesktopReleaseURL(meta.ZipDownloadURL, testHost); err != nil {
				lastErr = err
				continue
			}
		}
		return meta, cand, nil
	}
	if lastErr == nil {
		lastErr = errors.New("连接 GitHub 官方源失败")
	}
	return RouterHelperMeta{}, updateEndpointCandidate{}, lastErr
}

// fetchBestUpdateMeta queries both the router LAN/roaming source and the GitHub official manifest in parallel,
// selecting the higher semantic version (or falling back to whichever source is available).
func (m *SelfUpdateManager) fetchBestUpdateMeta(ctx context.Context) (RouterHelperMeta, updateEndpointCandidate, error) {
	ghEnabled := m.githubMetaURL() != ""

	var (
		routerMeta RouterHelperMeta
		routerCand updateEndpointCandidate
		routerErr  error

		ghMeta RouterHelperMeta
		ghCand updateEndpointCandidate
		ghErr  error
	)

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		routerMeta, routerCand, routerErr = m.fetchRouterMeta(ctx)
	}()
	if ghEnabled {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ghMeta, ghCand, ghErr = m.fetchGitHubMeta(ctx)
		}()
	} else {
		ghErr = errors.New("GitHub 官方源未启用")
	}
	wg.Wait()

	routerReady := routerErr == nil && routerMeta.Available
	ghReady := ghErr == nil && ghMeta.Available

	switch {
	case routerReady && ghReady:
		if cmp, ok := compareSemver(ghMeta.Version, routerMeta.Version); ok {
			if cmp > 0 {
				return ghMeta, ghCand, nil
			}
			return routerMeta, routerCand, nil
		}
		// Router version is non-semver (e.g., build timestamp); prefer GitHub if it is strictly newer than current.
		if cmpCur, okCur := compareSemver(ghMeta.Version, m.currentVersion()); okCur && cmpCur > 0 {
			return ghMeta, ghCand, nil
		}
		return routerMeta, routerCand, nil
	case ghReady:
		return ghMeta, ghCand, nil
	case routerReady:
		return routerMeta, routerCand, nil
	case routerErr == nil:
		// Router responded OK with Available=false. Never swallow a real official-source error
		// behind routerMeta{Available:false}, which caused misleading "更新源尚未提供" errors.
		if ghEnabled && ghErr != nil {
			return RouterHelperMeta{}, updateEndpointCandidate{}, ghErr
		}
		return routerMeta, routerCand, nil
	default:
		if ghEnabled && ghErr != nil {
			return RouterHelperMeta{}, updateEndpointCandidate{}, fmt.Errorf("检查更新失败（内网源：%v；官方源：%v）", routerErr, ghErr)
		}
		return RouterHelperMeta{}, updateEndpointCandidate{}, routerErr
	}
}

func (m *SelfUpdateManager) fetchRouterMeta(ctx context.Context) (RouterHelperMeta, updateEndpointCandidate, error) {
	cands := m.candidateEndpoints()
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
		resp, err := m.metaHTTPClient(cand).Do(req)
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

// CheckForUpdate queries both router and GitHub official manifest and determines whether an update is available.
func (m *SelfUpdateManager) CheckForUpdate(ctx context.Context, manual bool) (SelfUpdateStatus, error) {
	m.mu.Lock()
	if m.checking {
		m.mu.Unlock()
		return m.StatusSnapshot(), nil
	}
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
	meta, cand, err := m.fetchBestUpdateMeta(ctx)
	now := time.Now()
	if err != nil {
		m.mu.Lock()
		m.lastCheckedAt = now
		m.lastError = err.Error()
		m.mu.Unlock()
		return m.StatusSnapshot(), err
	}

	curVer := m.currentVersion()
	remoteSHA := strings.ToLower(strings.TrimSpace(meta.SHA256))
	remoteZipSHA := strings.ToLower(strings.TrimSpace(meta.ZipSHA256))
	var hasUpdate bool
	if meta.Available {
		if cand.source == "github" {
			// Strict semver comparison for GitHub official source to prevent rebuild-SHA update loops.
			if cmp, ok := compareSemver(meta.Version, curVer); ok && cmp > 0 {
				hasUpdate = true
			}
		} else {
			if cmp, ok := compareSemver(meta.Version, curVer); ok {
				if cmp > 0 {
					hasUpdate = shaErr != nil || remoteSHA == "" || CompareHelperSHA256(localSHA, remoteSHA)
				} else if cmp == 0 {
					hasUpdate = shaErr == nil && CompareHelperSHA256(localSHA, remoteSHA)
				} else {
					// Never downgrade when router holds an older version.
					hasUpdate = false
				}
			} else {
				hasUpdate = shaErr == nil && CompareHelperSHA256(localSHA, remoteSHA)
			}
		}
	}

	var shouldNotify bool
	var balloonFn func(string, string)

	m.mu.Lock()
	m.lastCheckedAt = now
	m.lastError = ""
	m.remoteAvailable = meta.Available
	m.remoteVersion = strings.TrimSpace(meta.Version)
	m.remoteSHA = remoteSHA
	m.remoteZipSHA = remoteZipSHA
	m.remoteSize = meta.SizeBytes
	m.remoteUpdatedAt = strings.TrimSpace(meta.UpdatedAt)
	m.remoteDownload = strings.TrimSpace(meta.DownloadURL)
	m.remoteBaseURL = cand.baseURL
	m.remoteSource = cand.source
	m.updateAvailable = hasUpdate
	notifyKey := remoteSHA
	if notifyKey == "" {
		notifyKey = strings.TrimSpace(meta.Version)
	}
	if hasUpdate && notifyKey != "" && m.notifiedSHA != notifyKey {
		m.notifiedSHA = notifyKey
		shouldNotify = true
		balloonFn = m.onBalloon
	}
	m.mu.Unlock()

	if shouldNotify && balloonFn != nil {
		balloonFn(AppNameCN+"发现新版", "发现 AI 电脑助手新版，打开面板可一键更新并重启")
	}
	return m.StatusSnapshot(), nil
}

// ApplySelfUpdate downloads the latest CairnHelper (direct exe or zip bundle from router/GitHub),
// verifies URL trust, zip SHA-256 (if applicable), ZipSlip safety, exe size/SHA-256/--version,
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

	meta, cand, err := m.fetchBestUpdateMeta(ctx)
	if err != nil {
		return m.failUpdate(fmt.Errorf("获取最新版本信息失败: %w", err))
	}
	if !meta.Available || strings.TrimSpace(meta.SHA256) == "" {
		return m.failUpdate(errors.New("更新源尚未提供可下载的 CairnHelper.exe"))
	}

	var dlURL string
	if cand.source == "github" {
		dlURL = strings.TrimSpace(meta.DownloadURL)
		if dlURL == "" {
			dlURL = strings.TrimSpace(meta.ZipDownloadURL)
		}
		if err := validateOfficialDesktopReleaseURL(dlURL, m.allowedTestHost()); err != nil {
			return m.failUpdate(err)
		}
	} else {
		dlURL = resolveSelfUpdateDownloadURL(cand, meta.DownloadURL)
	}
	if err := validateUpdateDownloadURL(dlURL, cand, m.allowedTestHost()); err != nil {
		return m.failUpdate(err)
	}

	newPath := exePath + ".new"
	zipTmpPath := exePath + ".bundle.zip.tmp"
	_ = os.Remove(newPath)
	_ = os.Remove(zipTmpPath)
	defer os.Remove(zipTmpPath)

	var downloadedSize int64
	var downloadedSHA string
	usedZipBundle := false

	if cand.source == "github" {
		// Build ordered download candidates: primary official URL + Tencent Cloud COS fallback (same filename)
		// so domestic users upgrade reliably even when GitHub release-assets are throttled/blocked.
		dlCandidates := []string{dlURL}
		if m.allowedTestHost() == "" {
			if u, parseErr := url.Parse(dlURL); parseErr == nil && u != nil && !isTrustedCOSHost(u.Host) {
				if baseFile := path.Base(u.Path); baseFile != "" && baseFile != "." && baseFile != "/" &&
					(strings.HasSuffix(strings.ToLower(baseFile), ".zip") || strings.HasSuffix(strings.ToLower(baseFile), ".exe")) {
					cosFallback := DefaultCOSDesktopBaseURL + baseFile
					if validateOfficialDesktopReleaseURL(cosFallback, "") == nil {
						dlCandidates = append(dlCandidates, cosFallback)
					}
				}
			}
		}
		var lastOfficialErr error
		for _, tryURL := range dlCandidates {
			if isZipDownloadURL(tryURL) {
				zipSize, zipSHA, zErr := m.downloadUpdateBinary(ctx, cand, tryURL, "", zipTmpPath)
				if zErr != nil {
					lastOfficialErr = zErr
					continue
				}
				if zipSize <= 0 {
					lastOfficialErr = errors.New("下载的更新压缩包为空")
					continue
				}
				if wantZipSHA := strings.TrimSpace(meta.ZipSHA256); wantZipSHA != "" && !strings.EqualFold(zipSHA, wantZipSHA) {
					lastOfficialErr = fmt.Errorf("更新压缩包 SHA-256 校验不匹配（期望 %s，实际 %s），已中止替换", wantZipSHA, zipSHA)
					continue
				}
				exeSz, exeSHA, exErr := extractExeFromBundleZip(zipTmpPath, newPath)
				if exErr != nil {
					_ = os.Remove(newPath)
					lastOfficialErr = fmt.Errorf("解压更新包失败: %w", exErr)
					continue
				}
				downloadedSize = exeSz
				downloadedSHA = exeSHA
				usedZipBundle = true
				lastOfficialErr = nil
				break
			}
			sz, sum, dlErr := m.downloadUpdateBinary(ctx, cand, tryURL, "", newPath)
			if dlErr != nil {
				_ = os.Remove(newPath)
				lastOfficialErr = dlErr
				continue
			}
			downloadedSize = sz
			downloadedSHA = sum
			lastOfficialErr = nil
			break
		}
		if lastOfficialErr != nil {
			return m.failUpdate(lastOfficialErr)
		}
	} else {
		zipURL := cand.baseURL + defaultSelfUpdateZipPath
		if isZipDownloadURL(dlURL) {
			zipURL = dlURL
		}
		if zipSize, zipSHA, zErr := m.downloadUpdateBinary(ctx, cand, zipURL, cand.token, zipTmpPath); zErr == nil && zipSize > 0 {
			wantZipSHA := strings.TrimSpace(meta.ZipSHA256)
			if wantZipSHA != "" && !strings.EqualFold(zipSHA, wantZipSHA) {
				return m.failUpdate(fmt.Errorf("更新压缩包 SHA-256 校验不匹配（期望 %s，实际 %s），已中止替换", wantZipSHA, zipSHA))
			}
			if exeSz, exeSHA, exErr := extractExeFromBundleZip(zipTmpPath, newPath); exErr == nil {
				downloadedSize = exeSz
				downloadedSHA = exeSHA
				usedZipBundle = true
			} else {
				_ = os.Remove(newPath)
			}
		}

		if !usedZipBundle {
			if isZipDownloadURL(dlURL) {
				return m.failUpdate(errors.New("下载或解压更新压缩包失败"))
			}
			var dlErr error
			downloadedSize, downloadedSHA, dlErr = m.downloadUpdateBinary(ctx, cand, dlURL, cand.token, newPath)
			if dlErr != nil {
				_ = os.Remove(newPath)
				return m.failUpdate(dlErr)
			}
		}
	}

	m.mu.RLock()
	minBytes := m.minBinaryBytes
	verifyFn := m.verifyBinaryFn
	launchFn := m.launchBinaryFn
	reloadSvcFn := m.reloadRoamingSvcFn
	releaseFn := m.releaseSingleFn
	exitFn := m.requestExitFn
	handoffFn := m.handoffStateFn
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
	refreshInstalledShortcutsAfterSelfUpdate(exePath)

	// Best-effort hot-reload CairnRoamingSvc so Windows SCM restarts it on the new CairnHelper.exe
	// without UAC and releases any file handle held on old .old* backups.
	if reloadSvcFn != nil {
		rCtx, rCancel := context.WithTimeout(ctx, 2*time.Second)
		_ = reloadSvcFn(rCtx)
		rCancel()
	}

	// Release single-instance mutex and mark self-update handoff BEFORE spawning the new binary
	// so any concurrent exit during the 180ms flush window preserves CairnRoamingSvc's TUN & WFP guard.
	if handoffFn != nil {
		handoffFn(true)
	}
	if releaseFn != nil {
		releaseFn()
	}

	if launchFn != nil {
		if err := launchFn(exePath); err != nil {
			if handoffFn != nil {
				handoffFn(false)
			}
			return m.failUpdate(fmt.Errorf("新版已就位，但拉起新进程失败，请手动双击打开: %w", err))
		}
	}

	succeeded = true
	if exitFn != nil {
		go func() {
			// Give the HTTP 200 response a brief window to flush over loopback, then exit
			// promptly so the newly launched process can inherit 127.0.0.1:18618 cleanly.
			time.Sleep(180 * time.Millisecond)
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

func (m *SelfUpdateManager) downloadUpdateBinary(ctx context.Context, cand updateEndpointCandidate, dlURL, token, destPath string) (int64, string, error) {
	if err := validateUpdateDownloadURL(dlURL, cand, m.allowedTestHost()); err != nil {
		return 0, "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, dlURL, nil)
	if err != nil {
		return 0, "", fmt.Errorf("构造下载请求失败: %w", err)
	}
	req.Header.Set("User-Agent", fmt.Sprintf("%s/%s", AppNameEN, m.currentVersion()))
	if token != "" && cand.source != "github" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := m.downloadHTTPClient(cand).Do(req)
	if err != nil {
		return 0, "", fmt.Errorf("下载新版失败: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0, "", fmt.Errorf("下载新版失败：更新源返回 HTTP %d", resp.StatusCode)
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

// isZipEntryPathSafe guards against ZipSlip path traversal and absolute/drive paths.
func isZipEntryPathSafe(entryName string) bool {
	if strings.TrimSpace(entryName) == "" {
		return false
	}
	if strings.Contains(entryName, ":") || strings.HasPrefix(entryName, "/") || strings.HasPrefix(entryName, "\\") {
		return false
	}
	norm := strings.ReplaceAll(entryName, "\\", "/")
	for _, seg := range strings.Split(norm, "/") {
		if seg == ".." {
			return false
		}
	}
	cleaned := path.Clean(norm)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") || strings.HasPrefix(cleaned, "/") {
		return false
	}
	return true
}

// extractExeFromBundleZip locates CairnHelper.exe inside the downloaded green bundle zip,
// validates ZipSlip safety, extracts it to destPath, and returns its byte size and lowercase SHA-256 hex digest.
func extractExeFromBundleZip(zipPath, destPath string) (int64, string, error) {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return 0, "", err
	}
	defer zr.Close()

	for _, f := range zr.File {
		if !isZipEntryPathSafe(f.Name) {
			return 0, "", fmt.Errorf("zip 包含非法路径条目，已拒绝解压: %q", f.Name)
		}
	}

	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		base := path.Base(strings.ReplaceAll(f.Name, "\\", "/"))
		if !strings.EqualFold(base, "CairnHelper.exe") {
			continue
		}
		if f.UncompressedSize64 > uint64(defaultSelfUpdateMaxBytes) {
			return 0, "", errors.New("zip 内 CairnHelper.exe 声明体积超过安全上限")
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
		if f.FileInfo().IsDir() || !isZipEntryPathSafe(f.Name) {
			continue
		}
		base := path.Base(strings.ReplaceAll(f.Name, "\\", "/"))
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
		} else if strings.EqualFold(destName, easyTierBinaryName) {
			_ = writeSHA256Sidecar(destPath)
		}
	}
	return nil
}
