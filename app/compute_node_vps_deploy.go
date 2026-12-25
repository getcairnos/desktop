package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	computeVPSStateIdle    = "idle"
	computeVPSStateRunning = "running"
	computeVPSStateDone    = "done"
	computeVPSStateError   = "error"

	computeVPSTotalSteps = 4
	computeVPSMaxLogs    = 80

	computeVPSAuthCacheTTL = vpsSSHCredCacheTTL

	computeVPSSessionProbeMarker = "__CAIRN_HTTP_CODE__="
	computeVPSMaxEasyTierPeers   = 16

	computeVPSDefaultInstallScriptURL         = "https://raw.githubusercontent.com/getcairnos/desktop/main/scripts/install-compute-agent.sh"
	computeVPSDefaultInstallScriptFallbackURL = "https://cairnos-1251061640.cos.ap-guangzhou.myqcloud.com/apps/install-compute-agent.sh"
	computeVPSRemoteScriptTemplate            = "/tmp/cairn-compute-install.XXXXXX.sh"

	computeVPSLowMemThresholdMB = 900
	computeVPSStatusPollMax     = 6
	computeVPSStatusPollStep    = 1500 * time.Millisecond
)

var (
	computeVPSPairCodeRe = regexp.MustCompile(`^[A-Za-z0-9_-]{4,64}$`)
	computeVPSMeshPeerRe = regexp.MustCompile(`^(tcp|udp|wg|ws|wss|quic)://(\[[0-9A-Fa-f:]+\]|[A-Za-z0-9._-]+)(:[0-9]{1,5})?(/[A-Za-z0-9._~:/?#@!$&()*+,;=-]*)?$`)
)

// ComputeNodeVPSStartRequest is the JSON payload for POST /api/compute-node/vps/start.
// Password is kept strictly in memory, wiped immediately after SSH dial, never logged or persisted.
type ComputeNodeVPSStartRequest struct {
	Host        string   `json:"host"`
	Port        int      `json:"port,omitempty"`
	Username    string   `json:"username,omitempty"`
	Password    string   `json:"password"`
	NodeName    string   `json:"node_name,omitempty"`
	InstallCLIs []string `json:"install_clis,omitempty"`
}

type computeCLISpec struct {
	ID         string
	Label      string
	NPMPackage string
	BinaryName string
}

var computeCLIAllowlist = map[string]computeCLISpec{
	"claude": {ID: "claude", Label: "Claude Code CLI", NPMPackage: "@anthropic-ai/claude-code", BinaryName: "claude"},
	"codex":  {ID: "codex", Label: "Codex CLI", NPMPackage: "@openai/codex", BinaryName: "codex"},
	"gemini": {ID: "gemini", Label: "Gemini CLI", NPMPackage: "@google/gemini-cli", BinaryName: "gemini"},
}

// ComputeNodeVPSPreflight holds the read-only host preflight summary from Step 2.
type ComputeNodeVPSPreflight struct {
	OS                  string `json:"os,omitempty"`
	Arch                string `json:"arch,omitempty"`
	RAMTotalMB          int    `json:"ram_total_mb,omitempty"`
	SwapTotalMB         int    `json:"swap_total_mb,omitempty"`
	LowMemSwapProtected bool   `json:"low_mem_swap_protected"`
}

// ComputeNodeVPSResult holds the strictly redacted completion summary.
type ComputeNodeVPSResult struct {
	Host             string   `json:"host,omitempty"`
	Port             int      `json:"port,omitempty"`
	NodeName         string   `json:"node_name,omitempty"`
	RouterURL        string   `json:"router_url,omitempty"`
	Arch             string   `json:"arch,omitempty"`
	RAMTotalMB       int      `json:"ram_total_mb,omitempty"`
	LowMemWarning    string   `json:"low_mem_warning,omitempty"`
	NodeOnline       bool     `json:"node_online"`
	RegisteredNodeID string   `json:"registered_node_id,omitempty"`
	RegisteredName   string   `json:"registered_name,omitempty"`
	MeshEnabled      bool     `json:"mesh_enabled"`
	InstalledCLIs    []string `json:"installed_clis,omitempty"`
}

// ComputeNodeVPSStatus is returned by GET /api/compute-node/vps/status.
type ComputeNodeVPSStatus struct {
	OK          bool                     `json:"ok"`
	State       string                   `json:"state"`
	Step        int                      `json:"step"`
	TotalSteps  int                      `json:"total_steps"`
	StepTitle   string                   `json:"step_title"`
	ProgressPct int                      `json:"progress_pct"`
	Message     string                   `json:"message"`
	Logs        []string                 `json:"logs"`
	Preflight   *ComputeNodeVPSPreflight `json:"preflight,omitempty"`
	Result      *ComputeNodeVPSResult    `json:"result,omitempty"`
	ErrorCode   string                   `json:"error_code,omitempty"`
	ErrorDetail string                   `json:"error_detail,omitempty"`
	CachedSSHTargets []VPSSSHCachedTarget     `json:"cached_ssh_targets,omitempty"`
	UpdatedAt        string                   `json:"updated_at,omitempty"`
}

type validatedComputeVPSRequest struct {
	Host        string
	Port        int
	Username    string
	NodeName    string
	InstallCLIs []string
}

type routerLinuxOnboardingResp struct {
	OK                       bool     `json:"ok"`
	Error                    string   `json:"error"`
	PairCode                 string   `json:"pair_code"`
	RouterURL                string   `json:"router_url"`
	RouterLANURL             string   `json:"router_lan_url"`
	MeshEnabled              bool     `json:"mesh_enabled"`
	MeshNetworkName          string   `json:"mesh_network_name"`
	MeshNetworkSecret        string   `json:"mesh_network_secret"`
	MeshPeers                []string `json:"mesh_peers"`
	InstallScriptURL         string   `json:"install_script_url"`
	InstallScriptFallbackURL string   `json:"install_script_fallback_url"`
}

type routerAIBusStatusResp struct {
	OK    bool `json:"ok"`
	Nodes []struct {
		NodeID     string `json:"node_id"`
		DeviceName string `json:"device_name"`
		OS         string `json:"os"`
		Online     bool   `json:"online"`
	} `json:"nodes"`
}

type computeNodeVPSDeployDeps struct {
	dialSSH                 func(ctx context.Context, host string, port int, username, authType string, password, privateKey []byte) (vpsSSHRunner, error)
	getRouterConn           func() (vpsRouterConnInfo, error)
	httpClient              *http.Client
	sshDialTimeout          time.Duration
	step1Timeout            time.Duration
	aiServiceInstallTimeout time.Duration
	step2Timeout            time.Duration
	step3Timeout            time.Duration
	stepCLITimeout          time.Duration
	statusPollStep          time.Duration
	statusPollMax           int
	nowFn                   func() time.Time
	allowLoopbackHTTP       bool
}

// ComputeNodeVPSDeployEngine orchestrates the 4-step official pure-white cairn-compute-agent VPS deployment.
type ComputeNodeVPSDeployEngine struct {
	mu        sync.Mutex
	deps      computeNodeVPSDeployDeps
	status    ComputeNodeVPSStatus
	cancel    context.CancelFunc
	runSeq    uint64
	credCache *vpsSSHCredCache
}

func (e *ComputeNodeVPSDeployEngine) SetCredCache(cache *vpsSSHCredCache) {
	if e == nil || cache == nil {
		return
	}
	e.mu.Lock()
	e.credCache = cache
	e.mu.Unlock()
}

func (e *ComputeNodeVPSDeployEngine) getCredCache() *vpsSSHCredCache {
	if e == nil {
		return nil
	}
	e.mu.Lock()
	if e.credCache == nil {
		e.credCache = newVPSSSHCredCache(e.deps.nowFn)
	}
	c := e.credCache
	e.mu.Unlock()
	return c
}

func NewComputeNodeVPSDeployEngine(app *AppController) *ComputeNodeVPSDeployEngine {
	deps := computeNodeVPSDeployDeps{
		getRouterConn: func() (vpsRouterConnInfo, error) {
			return resolveVPSRouterConn(app, "")
		},
		sshDialTimeout:          15 * time.Second,
		step1Timeout:            20 * time.Second,
		aiServiceInstallTimeout: 90 * time.Second,
		step2Timeout:            30 * time.Second,
		step3Timeout:   180 * time.Second,
		stepCLITimeout: 300 * time.Second,
		statusPollStep: computeVPSStatusPollStep,
		statusPollMax:  computeVPSStatusPollMax,
		nowFn:          time.Now,
	}
	return newComputeNodeVPSDeployEngineWithDeps(deps)
}

func newComputeNodeVPSDeployEngineWithDeps(deps computeNodeVPSDeployDeps) *ComputeNodeVPSDeployEngine {
	if deps.sshDialTimeout <= 0 {
		deps.sshDialTimeout = 15 * time.Second
	}
	if deps.step1Timeout <= 0 {
		deps.step1Timeout = 20 * time.Second
	}
	if deps.aiServiceInstallTimeout <= 0 {
		deps.aiServiceInstallTimeout = 90 * time.Second
	}
	if deps.step2Timeout <= 0 {
		deps.step2Timeout = 30 * time.Second
	}
	if deps.step3Timeout <= 0 {
		deps.step3Timeout = 180 * time.Second
	}
	if deps.stepCLITimeout <= 0 {
		deps.stepCLITimeout = 300 * time.Second
	}
	if deps.statusPollStep <= 0 {
		deps.statusPollStep = computeVPSStatusPollStep
	}
	if deps.statusPollMax <= 0 {
		deps.statusPollMax = computeVPSStatusPollMax
	}
	if deps.nowFn == nil {
		deps.nowFn = time.Now
	}
	if deps.httpClient == nil {
		deps.httpClient = &http.Client{
			Timeout: 20 * time.Second,
			Transport: &http.Transport{
				Proxy: nil, // LAN direct connection to paired Cairn router
			},
		}
	}
	if deps.dialSSH == nil {
		dialTimeout := deps.sshDialTimeout
		deps.dialSSH = func(ctx context.Context, host string, port int, username, authType string, password, privateKey []byte) (vpsSSHRunner, error) {
			return defaultDialVPSSSH(ctx, host, port, username, authType, password, privateKey, dialTimeout)
		}
	}
	e := &ComputeNodeVPSDeployEngine{
		deps:      deps,
		credCache: newVPSSSHCredCache(deps.nowFn),
	}
	e.status = e.initialIdleStatus()
	return e
}

func (e *ComputeNodeVPSDeployEngine) now() time.Time {
	if e.deps.nowFn != nil {
		return e.deps.nowFn()
	}
	return time.Now()
}

func (e *ComputeNodeVPSDeployEngine) initialIdleStatus() ComputeNodeVPSStatus {
	return ComputeNodeVPSStatus{
		OK:          true,
		State:       computeVPSStateIdle,
		Step:        0,
		TotalSteps:  computeVPSTotalSteps,
		StepTitle:   "待开始",
		ProgressPct: 0,
		Message:     "填写云主机 SSH 登录信息，一键安装纯白 cairn-compute-agent 并接入路由器 AI 共享总线。",
		Logs:        []string{},
		UpdatedAt:   e.now().Format(time.RFC3339),
	}
}

func cloneComputeVPSStatus(s ComputeNodeVPSStatus) ComputeNodeVPSStatus {
	out := s
	if s.Logs != nil {
		out.Logs = append([]string(nil), s.Logs...)
	} else {
		out.Logs = []string{}
	}
	if s.Preflight != nil {
		cp := *s.Preflight
		out.Preflight = &cp
	}
	if s.Result != nil {
		cp := *s.Result
		if s.Result.InstalledCLIs != nil {
			cp.InstalledCLIs = append([]string(nil), s.Result.InstalledCLIs...)
		}
		out.Result = &cp
	}
	return out
}

func (e *ComputeNodeVPSDeployEngine) Status() ComputeNodeVPSStatus {
	targets := e.getCredCache().ListTargets()
	e.mu.Lock()
	defer e.mu.Unlock()
	st := cloneComputeVPSStatus(e.status)
	st.CachedSSHTargets = targets
	return st
}

func (e *ComputeNodeVPSDeployEngine) Cancel() ComputeNodeVPSStatus {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.cancel != nil {
		e.cancel()
		e.cancel = nil
	}
	if e.status.State == computeVPSStateRunning {
		e.status.OK = false
		e.status.State = computeVPSStateError
		e.status.StepTitle = "已取消"
		e.status.Message = "已取消远程算力节点部署任务。"
		e.status.ErrorCode = "CANCELLED"
		e.status.ErrorDetail = "用户主动取消"
		e.status.UpdatedAt = e.now().Format(time.RFC3339)
		e.appendLogLocked("任务已由用户取消")
	}
	return cloneComputeVPSStatus(e.status)
}

func sanitizeComputeNodeName(raw string) (string, error) {
	s := trimVPSField(raw)
	if s == "" {
		return "", nil
	}
	if utf8.RuneCountInString(s) > 48 {
		return "", errors.New("节点备注名不能超过 48 个字符")
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return "", errors.New("节点备注名包含非法控制字符")
		}
		if strings.ContainsRune(`;|&$\`+"`"+`'"<>(){}[]!*?~#/\@:`, r) {
			return "", errors.New("节点备注名包含非法特殊字符")
		}
	}
	return s, nil
}

func validateComputeInstallCLIs(raw []string) ([]string, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	if len(raw) > 8 {
		return nil, errors.New("可选 AI CLI 数量超出限制")
	}
	seen := make(map[string]bool, len(raw))
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		id := strings.ToLower(trimVPSField(item))
		if _, ok := computeCLIAllowlist[id]; !ok {
			return nil, fmt.Errorf("不支持的 AI CLI 选项：%q（仅允许 claude、codex、gemini）", strings.TrimSpace(item))
		}
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out, nil
}

func validateComputeNodeVPSRequest(req ComputeNodeVPSStartRequest) (validatedComputeVPSRequest, []byte, error) {
	host, err := validateVPSHost(req.Host)
	if err != nil {
		return validatedComputeVPSRequest{}, nil, err
	}
	port := req.Port
	if port == 0 {
		port = vpsDefaultSSHPort
	}
	if port < 1 || port > 65535 {
		return validatedComputeVPSRequest{}, nil, errors.New("SSH 端口必须在 1-65535 之间")
	}
	username := trimVPSField(req.Username)
	if username == "" {
		username = vpsDefaultSSHUser
	}
	if !vpsUsernameRe.MatchString(username) {
		return validatedComputeVPSRequest{}, nil, errors.New("SSH 用户名格式不合法")
	}
	pwCleaned := cleanVPSPassword(req.Password)
	if pwCleaned == "" {
		return validatedComputeVPSRequest{}, nil, errors.New("请填写服务器 SSH 登录密码")
	}
	pwBytes := []byte(pwCleaned)
	nodeName, err := sanitizeComputeNodeName(req.NodeName)
	if err != nil {
		zeroBytes(pwBytes)
		return validatedComputeVPSRequest{}, nil, err
	}
	installCLIs, err := validateComputeInstallCLIs(req.InstallCLIs)
	if err != nil {
		zeroBytes(pwBytes)
		return validatedComputeVPSRequest{}, nil, err
	}
	return validatedComputeVPSRequest{
		Host:        host,
		Port:        port,
		Username:    username,
		NodeName:    nodeName,
		InstallCLIs: installCLIs,
	}, pwBytes, nil
}

func computePOSIXSingleQuote(val string) string {
	return "'" + strings.ReplaceAll(val, "'", `'\''`) + "'"
}

func validateComputeRouterURL(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", errors.New("路由器未返回有效的接入地址")
	}
	if strings.ContainsAny(s, "\r\n\t ;|&$`'\"<>(){}[]!*?~\\") {
		return "", errors.New("路由器接入地址包含非法字符")
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" || u.User != nil {
		return "", errors.New("路由器接入地址格式无效")
	}
	if !strings.EqualFold(u.Scheme, "http") && !strings.EqualFold(u.Scheme, "https") {
		return "", errors.New("路由器接入地址协议无效")
	}
	if _, err := validateVPSHost(u.Hostname()); err != nil {
		return "", errors.New("路由器接入地址主机名无效")
	}
	return strings.TrimRight(s, "/"), nil
}

func validateComputeScriptURL(raw string, allowLoopbackHTTP bool) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", nil
	}
	if strings.ContainsAny(s, "\r\n\t ;|&$`'\"<>(){}[]!*?~\\") {
		return "", errors.New("安装脚本地址包含非法字符")
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" || u.User != nil {
		return "", errors.New("安装脚本地址格式无效")
	}
	if _, err := validateVPSHost(u.Hostname()); err != nil {
		return "", errors.New("安装脚本地址主机名无效")
	}
	if strings.EqualFold(u.Scheme, "https") {
		return s, nil
	}
	if allowLoopbackHTTP && strings.EqualFold(u.Scheme, "http") && isLoopbackRemoteAddr(u.Host) {
		return s, nil
	}
	return "", errors.New("安装脚本地址必须使用 HTTPS")
}

func validateComputeNoControlChars(label, val string) error {
	for _, r := range val {
		if r < 0x20 || r == 0x7f {
			return fmt.Errorf("%s 包含非法控制字符", label)
		}
	}
	return nil
}

func buildComputeAgentInstallCommand(
	username string,
	primaryScriptURL string,
	fallbackScriptURL string,
	routerURL string,
	pairCode string,
	nodeName string,
	meshEnabled bool,
	meshName string,
	meshSecret string,
	meshPeers []string,
	allowLoopbackHTTP bool,
) (string, error) {
	cleanRouterURL, err := validateComputeRouterURL(routerURL)
	if err != nil {
		return "", err
	}
	cleanPairCode := strings.TrimSpace(pairCode)
	if !computeVPSPairCodeRe.MatchString(cleanPairCode) {
		return "", errors.New("路由器返回的配对码格式无效")
	}
	cleanNodeName, err := sanitizeComputeNodeName(nodeName)
	if err != nil {
		return "", err
	}
	cleanPrimary, err := validateComputeScriptURL(primaryScriptURL, allowLoopbackHTTP)
	if err != nil {
		return "", err
	}
	cleanFallback, err := validateComputeScriptURL(fallbackScriptURL, allowLoopbackHTTP)
	if err != nil {
		return "", err
	}
	if cleanPrimary == "" && cleanFallback == "" {
		cleanPrimary = computeVPSDefaultInstallScriptFallbackURL
		cleanFallback = computeVPSDefaultInstallScriptURL
	} else if cleanPrimary == "" {
		cleanPrimary = cleanFallback
		cleanFallback = ""
	}

	var cleanMeshName, cleanMeshSecret string
	var cleanMeshPeers []string
	if meshEnabled {
		cleanMeshName = strings.TrimSpace(meshName)
		cleanMeshSecret = strings.TrimSpace(meshSecret)
		if cleanMeshName != "" {
			if err := validateComputeNoControlChars("mesh_network_name", cleanMeshName); err != nil {
				return "", err
			}
		}
		if cleanMeshSecret != "" {
			if err := validateComputeNoControlChars("mesh_network_secret", cleanMeshSecret); err != nil {
				return "", err
			}
		}
		for _, peer := range meshPeers {
			p := strings.TrimSpace(peer)
			if p == "" {
				continue
			}
			if !computeVPSMeshPeerRe.MatchString(p) {
				return "", fmt.Errorf("无效的组网对端地址：%s", p)
			}
			cleanMeshPeers = append(cleanMeshPeers, p)
		}
	}

	args := []string{
		"--router", computePOSIXSingleQuote(cleanRouterURL),
		"--pair-code", computePOSIXSingleQuote(cleanPairCode),
	}
	if cleanNodeName != "" {
		args = append(args, "--node-name", computePOSIXSingleQuote(cleanNodeName))
	}
	if meshEnabled && cleanMeshName != "" && cleanMeshSecret != "" {
		args = append(args, "--mesh-name", computePOSIXSingleQuote(cleanMeshName))
		args = append(args, "--mesh-secret", computePOSIXSingleQuote(cleanMeshSecret))
		if len(cleanMeshPeers) > 0 {
			args = append(args, "--mesh-peers", computePOSIXSingleQuote(strings.Join(cleanMeshPeers, ",")))
		}
	}

	var fetchLines string
	if cleanFallback != "" && cleanFallback != cleanPrimary {
		fetchLines = fmt.Sprintf(
			`_dl %s || _dl %s || { echo "[ERROR] 无法下载官方安装脚本（COS 与 GitHub 均不可达）" >&2; exit 1; }`,
			computePOSIXSingleQuote(cleanPrimary),
			computePOSIXSingleQuote(cleanFallback),
		)
	} else {
		fetchLines = fmt.Sprintf(
			`_dl %s || { echo "[ERROR] 无法下载官方安装脚本" >&2; exit 1; }`,
			computePOSIXSingleQuote(cleanPrimary),
		)
	}

	runPrefix := "bash"
	if strings.TrimSpace(username) != "" && strings.TrimSpace(username) != "root" {
		runPrefix = "sudo -n bash"
	}

	script := fmt.Sprintf(
		`set -euo pipefail
_s="$(mktemp %s)"
trap 'rm -f -- "$_s"' EXIT
_dl() {
  curl -fsSL --connect-timeout 8 --max-time 30 "$1" -o "$_s" && head -n 1 "$_s" | grep -q '^#!/'
}
%s
chmod 0700 "$_s"
%s "$_s" %s`,
		computePOSIXSingleQuote(computeVPSRemoteScriptTemplate),
		fetchLines,
		runPrefix,
		strings.Join(args, " "),
	)
	return script, nil
}

// buildComputeCLIInstallCommand constructs a strictly allowlisted shell script to ensure Node.js >= 20 LTS
// and install the user-selected official AI CLI packages globally via npm.
// Every package name and binary name comes exclusively from the hardcoded computeCLIAllowlist map.
func buildComputeCLIInstallCommand(username string, cliIDs []string) (string, error) {
	cleanIDs, err := validateComputeInstallCLIs(cliIDs)
	if err != nil {
		return "", err
	}
	if len(cleanIDs) == 0 {
		return "", nil
	}

	sudoPrefix := ""
	if strings.TrimSpace(username) != "" && strings.TrimSpace(username) != "root" {
		sudoPrefix = "sudo -n "
	}

	var b strings.Builder
	b.WriteString("set -euo pipefail\n")
	b.WriteString("export PATH=\"/usr/local/bin:/usr/bin:/bin:$PATH\"\n")
	b.WriteString("_need_node=1\n")
	b.WriteString("if command -v node >/dev/null 2>&1 && command -v npm >/dev/null 2>&1; then\n")
	b.WriteString("  _nv=\"$(node -v 2>/dev/null || true)\"\n")
	b.WriteString("  _maj=\"$(printf '%s' \"$_nv\" | sed -E 's/^v([0-9]+).*/\\1/' || echo 0)\"\n")
	b.WriteString("  if [ -n \"$_maj\" ] && [ \"$_maj\" -ge 20 ] 2>/dev/null; then\n")
	b.WriteString("    echo \"[CLI] 检测到 Node.js $_nv，已满足 >= 20 要求\"\n")
	b.WriteString("    _need_node=0\n")
	b.WriteString("  else\n")
	b.WriteString("    echo \"[CLI] 当前 Node.js 版本为 ${_nv:-未知}（低于 20），准备升级到 Node.js 20 LTS\"\n")
	b.WriteString("  fi\n")
	b.WriteString("else\n")
	b.WriteString("  echo \"[CLI] 未检测到 Node.js / npm，准备安装官方 Node.js 20 LTS\"\n")
	b.WriteString("fi\n")
	b.WriteString("if [ \"$_need_node\" -eq 1 ]; then\n")
	b.WriteString("  _ns=\"$(mktemp '/tmp/cairn-nodesource-20.XXXXXX.sh')\"\n")
	b.WriteString("  trap 'rm -f -- \"$_ns\"' EXIT\n")
	b.WriteString("  if command -v apt-get >/dev/null 2>&1; then\n")
	b.WriteString("    curl -fsSL --connect-timeout 10 --max-time 45 'https://deb.nodesource.com/setup_20.x' -o \"$_ns\"\n")
	b.WriteString("    " + sudoPrefix + "bash \"$_ns\"\n")
	b.WriteString("    " + sudoPrefix + "env DEBIAN_FRONTEND=noninteractive apt-get install -y nodejs\n")
	b.WriteString("  elif command -v dnf >/dev/null 2>&1; then\n")
	b.WriteString("    curl -fsSL --connect-timeout 10 --max-time 45 'https://rpm.nodesource.com/setup_20.x' -o \"$_ns\"\n")
	b.WriteString("    " + sudoPrefix + "bash \"$_ns\"\n")
	b.WriteString("    " + sudoPrefix + "dnf install -y nodejs\n")
	b.WriteString("  elif command -v yum >/dev/null 2>&1; then\n")
	b.WriteString("    curl -fsSL --connect-timeout 10 --max-time 45 'https://rpm.nodesource.com/setup_20.x' -o \"$_ns\"\n")
	b.WriteString("    " + sudoPrefix + "bash \"$_ns\"\n")
	b.WriteString("    " + sudoPrefix + "yum install -y nodejs\n")
	b.WriteString("  else\n")
	b.WriteString("    echo '[ERROR] 未检测到 apt-get/dnf/yum，请手动安装 Node.js >= 20 后重试' >&2\n")
	b.WriteString("    exit 1\n")
	b.WriteString("  fi\n")
	b.WriteString("  echo \"[CLI] Node.js 20 LTS 安装完成：$(node -v 2>/dev/null || echo unknown)\"\n")
	b.WriteString("fi\n")

	for _, id := range cleanIDs {
		spec := computeCLIAllowlist[id]
		b.WriteString(fmt.Sprintf("echo '[CLI] 正在安装 %s (%s)…'\n", spec.Label, spec.NPMPackage))
		b.WriteString(fmt.Sprintf("%snpm install -g --no-audit --no-fund %s\n", sudoPrefix, computePOSIXSingleQuote(spec.NPMPackage)))
		b.WriteString(fmt.Sprintf("if ! command -v %s >/dev/null 2>&1; then\n", computePOSIXSingleQuote(spec.BinaryName)))
		b.WriteString(fmt.Sprintf("  echo '[ERROR] %s 安装后未在 PATH 中找到可执行文件 %s' >&2\n", spec.Label, spec.BinaryName))
		b.WriteString("  exit 1\n")
		b.WriteString("fi\n")
		b.WriteString(fmt.Sprintf("echo \"[CLI_OK] %s $(command -v %s)\"\n", spec.ID, computePOSIXSingleQuote(spec.BinaryName)))
	}
	b.WriteString("if command -v systemctl >/dev/null 2>&1 && " + sudoPrefix + "systemctl restart cairn-compute-agent >/dev/null 2>&1; then\n")
	b.WriteString("  echo '[CLI] 已重启 cairn-compute-agent 服务以立即上报新安装的 AI CLI 引擎'\n")
	b.WriteString("fi\n")
	return b.String(), nil
}

func parseComputeVPSPreflightOutput(stdout string) ComputeNodeVPSPreflight {
	var pf ComputeNodeVPSPreflight
	for _, rawLine := range strings.Split(stdout, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		v = strings.TrimSpace(v)
		switch k {
		case "OS":
			pf.OS = strings.ToLower(v)
		case "ARCH":
			switch strings.ToLower(v) {
			case "x86_64", "amd64":
				pf.Arch = "amd64"
			case "aarch64", "arm64":
				pf.Arch = "arm64"
			default:
				pf.Arch = strings.ToLower(v)
			}
		case "MEM_KB":
			if kb, err := strconv.Atoi(v); err == nil && kb > 0 {
				pf.RAMTotalMB = kb / 1024
			}
		case "SWAP_KB":
			if kb, err := strconv.Atoi(v); err == nil && kb > 0 {
				pf.SwapTotalMB = kb / 1024
			}
		}
	}
	if pf.RAMTotalMB > 0 && pf.RAMTotalMB < computeVPSLowMemThresholdMB {
		pf.LowMemSwapProtected = true
	}
	return pf
}

// isValidEasyTierPrivateIPv4 strictly validates a canonical private IPv4 address
// (RFC1918 or RFC6598 CGNAT 100.64.0.0/10) to prevent SSRF and command injection.
func isValidEasyTierPrivateIPv4(raw string) bool {
	s := strings.TrimSpace(raw)
	if s == "" || strings.ContainsAny(s, " \t\r\n/;:|&$`'\"\\") {
		return false
	}
	ip := net.ParseIP(s)
	if ip == nil {
		return false
	}
	ip4 := ip.To4()
	if ip4 == nil || ip4.String() != s {
		return false
	}
	if ip4[0] == 10 {
		return true
	}
	if ip4[0] == 172 && ip4[1] >= 16 && ip4[1] <= 31 {
		return true
	}
	if ip4[0] == 192 && ip4[1] == 168 {
		return true
	}
	if ip4[0] == 100 && ip4[1] >= 64 && ip4[1] <= 127 {
		return true
	}
	return false
}

// parseEasyTierPeerIPv4sFromRoute parses `easytier-cli -p 127.0.0.1:15888 route` table output
// and extracts unique, non-local, strictly validated private IPv4 peer addresses.
func parseEasyTierPeerIPv4sFromRoute(routeOut string, excludeIP string) []string {
	ipv4Col := -1
	costCol := -1
	nextHopIPCol := -1
	nextHopHostCol := -1

	seen := make(map[string]bool)
	if ex := strings.TrimSpace(excludeIP); ex != "" {
		seen[ex] = true
	}
	var peers []string

	for _, rawLine := range strings.Split(routeOut, "\n") {
		line := strings.TrimSpace(rawLine)
		if !strings.HasPrefix(line, "|") {
			continue
		}
		cols := strings.Split(line, "|")
		if ipv4Col < 0 {
			for i, col := range cols {
				h := strings.ToLower(strings.TrimSpace(col))
				switch h {
				case "ipv4":
					ipv4Col = i
				case "cost":
					costCol = i
				case "next_hop_ipv4":
					nextHopIPCol = i
				case "next_hop_hostname":
					nextHopHostCol = i
				}
			}
			continue
		}
		if ipv4Col >= len(cols) {
			continue
		}
		if costCol >= 0 && costCol < len(cols) && strings.EqualFold(strings.TrimSpace(cols[costCol]), "local") {
			continue
		}
		if nextHopIPCol >= 0 && nextHopIPCol < len(cols) && strings.EqualFold(strings.TrimSpace(cols[nextHopIPCol]), "local") {
			continue
		}
		if nextHopHostCol >= 0 && nextHopHostCol < len(cols) && strings.EqualFold(strings.TrimSpace(cols[nextHopHostCol]), "local") {
			continue
		}

		ipCell := strings.TrimSpace(cols[ipv4Col])
		if ipCell == "" || ipCell == "-" {
			continue
		}
		ipOnly, _, _ := strings.Cut(ipCell, "/")
		ipOnly = strings.TrimSpace(ipOnly)
		if !isValidEasyTierPrivateIPv4(ipOnly) || seen[ipOnly] {
			continue
		}
		seen[ipOnly] = true
		peers = append(peers, ipOnly)
		if len(peers) >= computeVPSMaxEasyTierPeers {
			break
		}
	}
	return peers
}

func buildPeerRouterCandidateURL(origRouterURL, peerIP string) (string, bool) {
	if !isValidEasyTierPrivateIPv4(peerIP) {
		return "", false
	}
	u, err := url.Parse(strings.TrimSpace(origRouterURL))
	if err != nil {
		return "", false
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", false
	}
	port := u.Port()
	if port != "" && !((scheme == "http" && port == "80") || (scheme == "https" && port == "443")) {
		return fmt.Sprintf("%s://%s:%s", scheme, peerIP, port), true
	}
	return fmt.Sprintf("%s://%s", scheme, peerIP), true
}

func parseRemoteSessionProbeOutput(stdout string) (int, string) {
	idx := strings.LastIndex(stdout, computeVPSSessionProbeMarker)
	if idx < 0 {
		return 0, ""
	}
	body := strings.TrimSpace(stdout[:idx])
	codeRaw := strings.TrimSpace(stdout[idx+len(computeVPSSessionProbeMarker):])
	if nl := strings.IndexAny(codeRaw, "\r\n "); nl >= 0 {
		codeRaw = codeRaw[:nl]
	}
	code, err := strconv.Atoi(codeRaw)
	if err != nil {
		return 0, body
	}
	return code, body
}

// isValidCairnOSSessionJSON verifies that a /api/session HTTP 200 body belongs to a genuine
// CairnOS router, preventing SSRF and preventing sending pair_code to unrelated services.
func isValidCairnOSSessionJSON(body string) bool {
	trimmed := strings.TrimSpace(body)
	if !strings.HasPrefix(trimmed, "{") {
		return false
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(trimmed), &obj); err != nil || len(obj) == 0 {
		return false
	}
	for _, strongKey := range []string{"needs_onboarding", "setup_required", "capabilities", "auth_enabled", "brand"} {
		if _, ok := obj[strongKey]; ok {
			return true
		}
	}
	matched := 0
	for _, key := range []string{"authenticated", "version", "model"} {
		if _, ok := obj[key]; ok {
			matched++
		}
	}
	return matched >= 2
}

func probeRemoteRouterSession(ctx context.Context, runner vpsSSHRunner, baseURL string) bool {
	cleanURL, err := validateComputeRouterURL(baseURL)
	if err != nil {
		return false
	}
	probeCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	// Deliberately omit -L (no redirects) and enforce tight timeouts.
	cmd := fmt.Sprintf(
		"curl -sS --connect-timeout 3 --max-time 4 -w '\\n%s%%{http_code}\\n' %s 2>/dev/null || true",
		computeVPSSessionProbeMarker,
		computePOSIXSingleQuote(cleanURL+"/api/session"),
	)
	out, _, runErr := runner.Run(probeCtx, cmd)
	if runErr != nil {
		return false
	}
	code, body := parseRemoteSessionProbeOutput(out)
	return code == http.StatusOK && isValidCairnOSSessionJSON(body)
}

const computeVPSEasyTierRouteCmd = `_et=""
if [ -x /opt/easytier/easytier-cli ]; then
  _et="/opt/easytier/easytier-cli"
elif command -v easytier-cli >/dev/null 2>&1; then
  _et="$(command -v easytier-cli)"
fi
if [ -n "$_et" ]; then
  "$_et" -p 127.0.0.1:15888 route 2>/dev/null || true
fi`

// resolveReachableRouterURLOnVPS checks if origRouterURL is directly reachable from the VPS.
// If not (e.g., router in running_egress_only mode returned its LAN IP), it inspects the VPS's
// local EasyTier route table for online non-local private IPv4 peers and verifies CairnOS
// /api/session before switching --router to the verified tunnel peer address.
func resolveReachableRouterURLOnVPS(ctx context.Context, runner vpsSSHRunner, origRouterURL string) (string, bool) {
	probeCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()

	if probeRemoteRouterSession(probeCtx, runner, origRouterURL) {
		return origRouterURL, false
	}
	if probeCtx.Err() != nil {
		return origRouterURL, false
	}

	routeCtx, routeCancel := context.WithTimeout(probeCtx, 5*time.Second)
	routeOut, _, routeErr := runner.Run(routeCtx, computeVPSEasyTierRouteCmd)
	routeCancel()
	if routeErr != nil || strings.TrimSpace(routeOut) == "" {
		return origRouterURL, false
	}

	origHost := ""
	if u, err := url.Parse(strings.TrimSpace(origRouterURL)); err == nil {
		origHost = u.Hostname()
	}
	peers := parseEasyTierPeerIPv4sFromRoute(routeOut, origHost)
	for _, peerIP := range peers {
		if probeCtx.Err() != nil {
			break
		}
		candURL, ok := buildPeerRouterCandidateURL(origRouterURL, peerIP)
		if !ok {
			continue
		}
		if probeRemoteRouterSession(probeCtx, runner, candURL) {
			return candURL, true
		}
	}
	return origRouterURL, false
}

func (e *ComputeNodeVPSDeployEngine) Start(req ComputeNodeVPSStartRequest) (ComputeNodeVPSStatus, bool, error) {
	// If password is omitted, attempt to reuse in-memory session cache for host:port:user (2h sliding TTL).
	var cachedPW []byte
	if cleanVPSPassword(req.Password) == "" {
		if cleanHost, hErr := validateVPSHost(req.Host); hErr == nil {
			p := req.Port
			if p == 0 {
				p = vpsDefaultSSHPort
			}
			u := trimVPSField(req.Username)
			if u == "" {
				u = vpsDefaultSSHUser
			}
			if _, _, _, pw, ok := e.getCredCache().Peek(cleanHost, p, u); ok {
				cachedPW = pw
				req.Password = string(pw)
			}
		}
	}
	validated, pwBytes, err := validateComputeNodeVPSRequest(req)
	zeroBytes(cachedPW)
	if err != nil {
		return ComputeNodeVPSStatus{}, false, err
	}

	e.mu.Lock()
	if e.status.State == computeVPSStateRunning {
		st := cloneComputeVPSStatus(e.status)
		e.mu.Unlock()
		zeroBytes(pwBytes)
		return st, true, nil
	}
	e.runSeq++
	seq := e.runSeq
	ctx, cancel := context.WithCancel(context.Background())
	e.cancel = cancel
	totalSteps := computeVPSTotalSteps
	if len(validated.InstallCLIs) > 0 {
		totalSteps = computeVPSTotalSteps + 1
	}
	e.status = ComputeNodeVPSStatus{
		OK:          true,
		State:       computeVPSStateRunning,
		Step:        1,
		TotalSteps:  totalSteps,
		StepTitle:   "校验路由器与申请接入凭证",
		ProgressPct: 12,
		Message:     "正在向路由器申请一次性算力节点接入凭证…",
		Logs:        []string{},
		UpdatedAt:   e.now().Format(time.RFC3339),
	}
	e.appendLogLocked(fmt.Sprintf("开始将云主机 %s:%d（用户 %s）升级为 24h 远程算力节点", validated.Host, validated.Port, validated.Username))
	st := cloneComputeVPSStatus(e.status)
	e.mu.Unlock()

	go e.runPipeline(ctx, seq, validated, pwBytes)
	return st, false, nil
}

func (e *ComputeNodeVPSDeployEngine) appendLogLocked(line string) {
	clean := strings.TrimSpace(line)
	if clean == "" {
		return
	}
	ts := e.now().Format("15:04:05")
	e.status.Logs = append(e.status.Logs, fmt.Sprintf("[%s] %s", ts, clean))
	if len(e.status.Logs) > computeVPSMaxLogs {
		e.status.Logs = append([]string(nil), e.status.Logs[len(e.status.Logs)-computeVPSMaxLogs:]...)
	}
}

func (e *ComputeNodeVPSDeployEngine) updateStep(seq uint64, step int, title string, pct int, msg string, logLine string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.runSeq != seq || e.status.State != computeVPSStateRunning {
		return false
	}
	e.status.Step = step
	e.status.StepTitle = title
	e.status.ProgressPct = pct
	e.status.Message = msg
	if logLine != "" {
		e.appendLogLocked(logLine)
	}
	e.status.UpdatedAt = e.now().Format(time.RFC3339)
	return true
}

func (e *ComputeNodeVPSDeployEngine) setPreflight(seq uint64, pf ComputeNodeVPSPreflight) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.runSeq != seq || e.status.State != computeVPSStateRunning {
		return
	}
	cp := pf
	e.status.Preflight = &cp
	e.status.UpdatedAt = e.now().Format(time.RFC3339)
}

func (e *ComputeNodeVPSDeployEngine) appendSanitizedLog(seq uint64, line string, secrets ...string) {
	clean := sanitizeVPSText(strings.TrimSpace(line), secrets...)
	if clean == "" {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.runSeq != seq || e.status.State != computeVPSStateRunning {
		return
	}
	e.appendLogLocked(clean)
	e.status.UpdatedAt = e.now().Format(time.RFC3339)
}

func (e *ComputeNodeVPSDeployEngine) fail(seq uint64, code, msg, detail string, secrets ...string) {
	cleanMsg := sanitizeVPSText(msg, secrets...)
	cleanDetail := sanitizeVPSText(detail, secrets...)
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.runSeq != seq || e.status.State != computeVPSStateRunning {
		return
	}
	if e.cancel != nil {
		e.cancel()
		e.cancel = nil
	}
	e.status.OK = false
	e.status.State = computeVPSStateError
	e.status.StepTitle = "部署未完成"
	e.status.Message = cleanMsg
	e.status.ErrorCode = code
	e.status.ErrorDetail = cleanDetail
	e.appendLogLocked("失败：" + cleanMsg)
	e.status.UpdatedAt = e.now().Format(time.RFC3339)
}

func (e *ComputeNodeVPSDeployEngine) succeed(seq uint64, msg string, res ComputeNodeVPSResult) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.runSeq != seq || e.status.State != computeVPSStateRunning {
		return
	}
	if e.cancel != nil {
		e.cancel()
		e.cancel = nil
	}
	cp := res
	if res.InstalledCLIs != nil {
		cp.InstalledCLIs = append([]string(nil), res.InstalledCLIs...)
	}
	e.status.OK = true
	e.status.State = computeVPSStateDone
	if e.status.TotalSteps < computeVPSTotalSteps {
		e.status.TotalSteps = computeVPSTotalSteps
	}
	e.status.Step = e.status.TotalSteps
	e.status.StepTitle = "部署完成"
	e.status.ProgressPct = 100
	e.status.Message = msg
	e.status.Result = &cp
	e.appendLogLocked(msg)
	e.status.UpdatedAt = e.now().Format(time.RFC3339)
}

func (e *ComputeNodeVPSDeployEngine) requestRouterOnboarding(ctx context.Context, conn vpsRouterConnInfo) (*routerLinuxOnboardingResp, error) {
	reqCtx, cancel := context.WithTimeout(ctx, e.deps.step1Timeout)
	defer cancel()

	body := []byte(`{"mode":"compute_only"}`)
	endpoint := strings.TrimRight(conn.BaseURL, "/") + "/api/ai-bus/compute-node/linux-onboarding"
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+conn.Token)
	req.Header.Set("Origin", strings.TrimRight(conn.BaseURL, "/"))
	req.Header.Set("User-Agent", fmt.Sprintf("%s/%s", AppNameEN, AppVersion))

	resp, err := e.deps.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("无法连接路由器接口：%w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
	if err != nil {
		return nil, fmt.Errorf("读取路由器响应失败：%w", err)
	}
	defer zeroBytes(raw)

	var parsed routerLinuxOnboardingResp
	_ = json.Unmarshal(raw, &parsed)

	if resp.StatusCode == http.StatusForbidden {
		if strings.TrimSpace(parsed.Error) != "" {
			return nil, errors.New(parsed.Error)
		}
		return nil, errors.New("当前账号为只读成员权限，无权生成算力节点接入凭证")
	}
	if resp.StatusCode == http.StatusUnauthorized {
		return nil, errors.New("路由器配对凭证已失效，请重新配对后再试")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 || !parsed.OK {
		errMsg := strings.TrimSpace(parsed.Error)
		if errMsg == "" {
			errMsg = fmt.Sprintf("路由器返回异常状态码 HTTP %d", resp.StatusCode)
		}
		return nil, errors.New(errMsg)
	}
	if strings.TrimSpace(parsed.PairCode) == "" || strings.TrimSpace(parsed.RouterURL) == "" {
		return nil, errors.New("路由器返回的算力节点接入凭证不完整")
	}
	return &parsed, nil
}

func (e *ComputeNodeVPSDeployEngine) fetchRouterAIBusStatus(ctx context.Context, conn vpsRouterConnInfo) (*routerAIBusStatusResp, error) {
	reqCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()

	endpoint := strings.TrimRight(conn.BaseURL, "/") + "/api/ai-bus/status"
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+conn.Token)
	req.Header.Set("User-Agent", fmt.Sprintf("%s/%s", AppNameEN, AppVersion))

	resp, err := e.deps.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 512*1024))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	var parsed routerAIBusStatusResp
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, err
	}
	return &parsed, nil
}

func (e *ComputeNodeVPSDeployEngine) callRouterMCPTool(ctx context.Context, conn vpsRouterConnInfo, toolName string, args map[string]any) (map[string]any, error) {
	if args == nil {
		args = map[string]any{}
	}
	mcpURL := strings.TrimSpace(conn.McpURL)
	if mcpURL == "" {
		mcpURL = strings.TrimRight(conn.BaseURL, "/") + "/mcp"
	}
	payload := map[string]any{
		"jsonrpc": "2.0",
		"id":      time.Now().UnixNano(),
		"method":  "tools/call",
		"params": map[string]any{
			"name":      toolName,
			"arguments": args,
		},
	}
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	defer zeroBytes(bodyBytes)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, mcpURL, bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+conn.Token)
	req.Header.Set("User-Agent", fmt.Sprintf("%s/%s", AppNameEN, AppVersion))

	resp, err := e.deps.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	respRaw, err := io.ReadAll(io.LimitReader(resp.Body, 1024*1024))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("路由器 MCP %s 返回 HTTP %d", toolName, resp.StatusCode)
	}

	var rpcResp struct {
		Result map[string]any `json:"result"`
		Error  *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(respRaw, &rpcResp); err != nil {
		return nil, fmt.Errorf("解析路由器 MCP %s 响应失败", toolName)
	}
	if rpcResp.Error != nil {
		return nil, fmt.Errorf("路由器 MCP %s 错误：%s", toolName, rpcResp.Error.Message)
	}
	if isErr, _ := rpcResp.Result["isError"].(bool); isErr {
		return nil, fmt.Errorf("路由器 MCP %s 执行失败：%s", toolName, extractMCPTextMessage(rpcResp.Result))
	}
	return rpcResp.Result, nil
}

func extractAIServicePluginState(listRes map[string]any) (installed bool, running bool) {
	payload := parseMCPStructuredPayload(listRes)
	if payload == nil {
		return false, false
	}
	rawPlugins, ok := payload["plugins"].([]any)
	if !ok {
		return false, false
	}
	for _, item := range rawPlugins {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		id, _ := m["id"].(string)
		if strings.TrimSpace(id) == "" {
			id, _ = m["plugin_id"].(string)
		}
		if strings.TrimSpace(id) == "ai-service" {
			runVal, _ := m["running"].(bool)
			return true, runVal
		}
	}
	return false, false
}

// ensureRouterAIServicePluginReady checks whether the core "ai-service" plugin is installed and
// running on the paired router. On clean Day-0 routers where ai-service is not pre-installed, it
// best-effort triggers official catalog install + start so the user can open "AI 服务 → 算力源与 Key"
// immediately after deployment without manual setup. Any failure is logged gently and never blocks
// compute-node deployment.
func (e *ComputeNodeVPSDeployEngine) ensureRouterAIServicePluginReady(ctx context.Context, seq uint64, conn vpsRouterConnInfo, secrets ...string) {
	if ctx.Err() != nil {
		return
	}
	listCtx, listCancel := context.WithTimeout(ctx, 10*time.Second)
	listRes, listErr := e.callRouterMCPTool(listCtx, conn, "list_plugins", map[string]any{})
	listCancel()
	if listErr != nil {
		if ctx.Err() != nil {
			return
		}
		e.appendSanitizedLog(seq, "提示：检查路由器 AI 服务核心插件状态未完成（"+listErr.Error()+"），将继续部署算力节点", secrets...)
		return
	}

	installed, running := extractAIServicePluginState(listRes)
	if installed && running {
		e.appendSanitizedLog(seq, "路由器 AI 服务核心插件已就绪（运行中）", secrets...)
		e.ensureRouterAIServiceMasterEnabled(ctx, seq, conn, secrets...)
		return
	}

	if installed && !running {
		e.updateStep(seq, 1, "检查路由器环境并申请接入凭证", 14,
			"检测到路由器已安装 AI 服务核心插件但尚未启用，正在自动启动…",
			"检测到路由器已安装 AI 服务核心插件但尚未启用，正在自动启动…")
		startCtx, startCancel := context.WithTimeout(ctx, 20*time.Second)
		_, startErr := e.callRouterMCPTool(startCtx, conn, "set_plugin_state", map[string]any{
			"plugin_id": "ai-service",
			"action":    "start",
		})
		startCancel()
		if ctx.Err() != nil {
			return
		}
		if startErr != nil {
			e.appendSanitizedLog(seq, "提示：自动启动 AI 服务核心插件未完成（"+startErr.Error()+"），不影响本次算力节点部署；稍后可在路由器后台「AI 服务」页手动启动。", secrets...)
			return
		}
		e.appendSanitizedLog(seq, "AI 服务核心插件已自动启用", secrets...)
		e.ensureRouterAIServiceMasterEnabled(ctx, seq, conn, secrets...)
		return
	}

	// Not installed: best-effort official catalog install via /api/plugins/catalog/install
	// (omitting Authorization header so Day-0 lan_open routers accept local LAN admin requests).
	e.updateStep(seq, 1, "检查路由器环境并申请接入凭证", 14,
		"检测到路由器尚未安装 AI 服务核心插件，正在自动安装并启用…",
		"检测到路由器尚未安装 AI 服务核心插件，正在自动安装并启用…")

	installTimeout := e.deps.aiServiceInstallTimeout
	if installTimeout <= 0 {
		installTimeout = 90 * time.Second
	}
	instCtx, instCancel := context.WithTimeout(ctx, installTimeout)
	defer instCancel()

	endpoint := strings.TrimRight(conn.BaseURL, "/") + "/api/plugins/catalog/install"
	reqBody := []byte(`{"app_id":"ai-service","source_id":"official"}`)
	httpReq, err := http.NewRequestWithContext(instCtx, http.MethodPost, endpoint, bytes.NewReader(reqBody))
	if err != nil {
		e.appendSanitizedLog(seq, "提示：构造 AI 服务核心插件安装请求失败，不影响本次算力节点部署；稍后可在路由器后台「AI 服务」页手动安装。", secrets...)
		return
	}
	httpReq.Header.Set("Content-Type", "application/json; charset=utf-8")
	httpReq.Header.Set("Accept", "application/json")
	httpReq.Header.Set("Origin", strings.TrimRight(conn.BaseURL, "/"))
	httpReq.Header.Set("User-Agent", fmt.Sprintf("%s/%s", AppNameEN, AppVersion))

	installClient := &http.Client{
		Transport: e.deps.httpClient.Transport,
		Timeout:   installTimeout,
	}
	resp, err := installClient.Do(httpReq)
	if err != nil {
		if ctx.Err() != nil {
			return
		}
		e.appendSanitizedLog(seq, "提示：自动安装 AI 服务核心插件未完成（"+err.Error()+"），不影响本次算力节点部署；稍后可在路由器后台「AI 服务」页手动点击安装。", secrets...)
		return
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 256*1024))

	var instResp struct {
		OK      bool   `json:"ok"`
		Status  string `json:"status"`
		Error   string `json:"error"`
		Message string `json:"message"`
		Plugin  *struct {
			Running bool `json:"running"`
		} `json:"plugin"`
	}
	_ = json.Unmarshal(raw, &instResp)

	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		e.appendSanitizedLog(seq, "提示：路由器已开启管理登录保护，无法静默安装 AI 服务核心插件（不影响本次算力节点部署）；部署完成后打开路由器后台「AI 服务」页点击「安装并启用」即可。", secrets...)
		return
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 || !instResp.OK || (instResp.Status != "" && instResp.Status != "installed") {
		reason := strings.TrimSpace(instResp.Error)
		if reason == "" {
			reason = strings.TrimSpace(instResp.Message)
		}
		if reason == "" {
			reason = fmt.Sprintf("HTTP %d", resp.StatusCode)
		}
		e.appendSanitizedLog(seq, "提示：自动安装 AI 服务核心插件未完成（"+reason+"），不影响本次算力节点部署；稍后可在路由器后台「AI 服务」页手动点击安装。", secrets...)
		return
	}

	// Ensure the freshly installed ai-service plugin is started if not already running.
	alreadyRunning := instResp.Plugin != nil && instResp.Plugin.Running
	if !alreadyRunning && ctx.Err() == nil {
		startCtx, startCancel := context.WithTimeout(ctx, 20*time.Second)
		_, startErr := e.callRouterMCPTool(startCtx, conn, "set_plugin_state", map[string]any{
			"plugin_id": "ai-service",
			"action":    "start",
		})
		startCancel()
		if startErr != nil && ctx.Err() == nil {
			e.appendSanitizedLog(seq, "AI 服务核心插件已安装，但自动启动未完成（"+startErr.Error()+"）；稍后可在路由器后台「AI 服务」页手动启动。", secrets...)
			return
		}
	}
	if ctx.Err() == nil {
		e.appendSanitizedLog(seq, "AI 服务核心插件已自动安装并启用", secrets...)
		e.ensureRouterAIServiceMasterEnabled(ctx, seq, conn, secrets...)
	}
}

func extractAIServiceMasterEnabled(schemaRes map[string]any) (enabled bool, known bool) {
	payload := parseMCPStructuredPayload(schemaRes)
	if payload == nil {
		return false, false
	}
	for _, cfgKey := range []string{"config", "current_config"} {
		if cfgMap, ok := payload[cfgKey].(map[string]any); ok {
			if val, exists := cfgMap["enabled"]; exists {
				if b, ok := val.(bool); ok {
					return b, true
				}
			}
		}
	}
	return false, false
}

// ensureRouterAIServiceMasterEnabled checks and enables the business master switch ("enabled": true)
// of the router's ai-service core plugin via MCP get_plugin_config_schema + configure_plugin.
// Best-effort: never blocks compute-node deployment on older routers or restricted tokens.
func (e *ComputeNodeVPSDeployEngine) ensureRouterAIServiceMasterEnabled(ctx context.Context, seq uint64, conn vpsRouterConnInfo, secrets ...string) {
	if ctx.Err() != nil {
		return
	}
	checkCtx, checkCancel := context.WithTimeout(ctx, 8*time.Second)
	schemaRes, schemaErr := e.callRouterMCPTool(checkCtx, conn, "get_plugin_config_schema", map[string]any{
		"plugin_id": "ai-service",
	})
	checkCancel()
	if ctx.Err() != nil {
		return
	}
	if schemaErr == nil {
		if enabled, known := extractAIServiceMasterEnabled(schemaRes); known && enabled {
			e.appendSanitizedLog(seq, "路由器「AI 服务核心」业务总开关已处于开启状态", secrets...)
			return
		}
	}

	cfgCtx, cfgCancel := context.WithTimeout(ctx, 15*time.Second)
	_, cfgErr := e.callRouterMCPTool(cfgCtx, conn, "configure_plugin", map[string]any{
		"plugin_id":    "ai-service",
		"config":       map[string]any{"enabled": true},
		"auto_restart": true,
	})
	cfgCancel()
	if ctx.Err() != nil {
		return
	}
	if cfgErr != nil {
		e.appendSanitizedLog(seq, "提示：自动开启路由器「AI 服务核心」总开关未完成（"+cfgErr.Error()+"），不影响本次算力节点部署；稍后可在路由器后台「AI 服务」页手动开启。", secrets...)
		return
	}
	e.appendSanitizedLog(seq, "已自动开启路由器「AI 服务核心」业务总开关", secrets...)
}

func (e *ComputeNodeVPSDeployEngine) storeAuthConnCache(host string, port int, username string, password []byte) {
	e.getCredCache().Put(host, port, username, password)
}

// PeekAuthConn returns a fresh in-memory copy of the last successfully cached VPS SSH credentials
// if present and not expired, auto-renewing the 2-hour TTL. Caller MUST call zeroBytes after use.
func (e *ComputeNodeVPSDeployEngine) PeekAuthConn() (host string, port int, username string, pwCopy []byte, ok bool) {
	if e == nil {
		return "", 0, "", nil, false
	}
	return e.getCredCache().Peek("", 0, "")
}

// PeekAuthConnFor returns a fresh in-memory copy of cached SSH credentials matching host:port:user
// (or the latest cached target when host is empty), auto-renewing the 2-hour TTL on hit.
func (e *ComputeNodeVPSDeployEngine) PeekAuthConnFor(host string, port int, username string) (string, int, string, []byte, bool) {
	if e == nil {
		return "", 0, "", nil, false
	}
	return e.getCredCache().Peek(host, port, username)
}

// HasCachedAuthConn reports whether non-expired in-memory SSH credentials are available.
func (e *ComputeNodeVPSDeployEngine) HasCachedAuthConn() bool {
	if e == nil {
		return false
	}
	return e.getCredCache().HasAny()
}

// ClearAuthConnCache zeroes and drops all cached in-memory VPS SSH credentials.
func (e *ComputeNodeVPSDeployEngine) ClearAuthConnCache() {
	if e == nil {
		return
	}
	e.getCredCache().Clear()
}

func (e *ComputeNodeVPSDeployEngine) runPipeline(ctx context.Context, seq uint64, req validatedComputeVPSRequest, pwBytes []byte) {
	pwCleared := false
	clearPW := func() {
		if !pwCleared {
			zeroBytes(pwBytes)
			pwCleared = true
		}
	}
	defer clearPW()

	// Separate ephemeral copy strictly kept in memory until pipeline completes so we can cache it
	// ONLY if deployment succeeds; wiped unconditionally via defer zeroBytes(cachePW).
	cachePW := append([]byte(nil), pwBytes...)
	defer zeroBytes(cachePW)

	secrets := []string{string(pwBytes)}

	// Step 1/4: Resolve router connection, ensure ai-service plugin ready (best-effort),
	// and request onboarding credentials.
	if e.deps.getRouterConn == nil {
		e.fail(seq, "ROUTER_NOT_PAIRED", "未检测到已配对的路由器，请先完成配对", "", secrets...)
		return
	}
	conn, err := e.deps.getRouterConn()
	if err != nil {
		e.fail(seq, "ROUTER_NOT_PAIRED", "未检测到已配对的路由器，请先完成配对后再部署", err.Error(), secrets...)
		return
	}
	secrets = append(secrets, conn.Token)

	e.ensureRouterAIServicePluginReady(ctx, seq, conn, secrets...)
	if ctx.Err() != nil {
		return
	}

	// Take a best-effort baseline of existing compute nodes before deployment.
	baselineNodeIDs := map[string]bool{}
	if preStatus, preErr := e.fetchRouterAIBusStatus(ctx, conn); preErr == nil && preStatus != nil {
		for _, n := range preStatus.Nodes {
			if n.NodeID != "" {
				baselineNodeIDs[n.NodeID] = true
			}
		}
	}

	onboardResp, err := e.requestRouterOnboarding(ctx, conn)
	if err != nil {
		if ctx.Err() != nil {
			return
		}
		e.fail(seq, "ROUTER_ONBOARD_FAILED", "向路由器申请接入凭证失败："+err.Error(), err.Error(), secrets...)
		return
	}
	if onboardResp.PairCode != "" {
		secrets = append(secrets, onboardResp.PairCode)
	}
	if onboardResp.MeshNetworkSecret != "" {
		secrets = append(secrets, onboardResp.MeshNetworkSecret)
	}

	primaryScriptURL := strings.TrimSpace(onboardResp.InstallScriptFallbackURL)
	fallbackScriptURL := strings.TrimSpace(onboardResp.InstallScriptURL)
	if primaryScriptURL == "" {
		primaryScriptURL = fallbackScriptURL
		fallbackScriptURL = ""
	}
	installCmd, err := buildComputeAgentInstallCommand(
		req.Username,
		primaryScriptURL,
		fallbackScriptURL,
		onboardResp.RouterURL,
		onboardResp.PairCode,
		req.NodeName,
		onboardResp.MeshEnabled,
		onboardResp.MeshNetworkName,
		onboardResp.MeshNetworkSecret,
		onboardResp.MeshPeers,
		e.deps.allowLoopbackHTTP,
	)
	if err != nil {
		e.fail(seq, "INVALID_ONBOARD_PARAMS", "路由器返回的接入参数未通过安全校验："+err.Error(), err.Error(), secrets...)
		return
	}

	if !e.updateStep(seq, 2, "SSH 连接云主机与环境预检", 35,
		fmt.Sprintf("正在连接云主机 %s:%d 并检测架构与内存…", req.Host, req.Port),
		fmt.Sprintf("已获取路由器一次性配对凭证（目标总线 %s）", onboardResp.RouterURL)) {
		return
	}

	// Step 2/4: Connect via SSH and run read-only preflight check.
	dialCtx, dialCancel := context.WithTimeout(ctx, e.deps.sshDialTimeout)
	runner, err := e.deps.dialSSH(dialCtx, req.Host, req.Port, req.Username, vpsDefaultAuthType, pwBytes, nil)
	dialCancel()
	clearPW() // Wipe password bytes from memory immediately after dial attempt.
	if err != nil {
		if ctx.Err() != nil {
			return
		}
		e.fail(seq, "SSH_CONNECT_FAILED", "SSH 连接云主机失败，请检查公网 IP、端口、用户名或密码是否正确", err.Error(), secrets...)
		return
	}
	defer runner.Close()

	// Refresh in-memory SSH credential cache as soon as SSH auth succeeds (2h sliding TTL).
	e.storeAuthConnCache(req.Host, req.Port, req.Username, cachePW)

	pfCtx, pfCancel := context.WithTimeout(ctx, e.deps.step2Timeout)
	pfCmd := `printf 'OS=%s\nARCH=%s\nMEM_KB=%s\nSWAP_KB=%s\n' "$(uname -s 2>/dev/null || echo unknown)" "$(uname -m 2>/dev/null || echo unknown)" "$(awk '/^MemTotal:/ {print $2; exit}' /proc/meminfo 2>/dev/null || echo 0)" "$(awk '/^SwapTotal:/ {print $2; exit}' /proc/meminfo 2>/dev/null || echo 0)"`
	pfOut, pfErrOut, pfErr := runner.Run(pfCtx, pfCmd)
	pfCancel()
	if pfErr != nil {
		if ctx.Err() != nil {
			return
		}
		e.fail(seq, "PREFLIGHT_FAILED", "云主机环境预检失败，请确认目标主机为标准 Linux 系统", pfErr.Error()+" "+pfErrOut, secrets...)
		return
	}
	pf := parseComputeVPSPreflightOutput(pfOut)
	if pf.OS != "" && pf.OS != "linux" {
		e.fail(seq, "UNSUPPORTED_OS", fmt.Sprintf("当前目标主机系统为 %s，远程算力节点仅支持 Linux（amd64/arm64）", pf.OS), pf.OS, secrets...)
		return
	}
	if pf.Arch != "amd64" && pf.Arch != "arm64" {
		e.fail(seq, "UNSUPPORTED_ARCH", fmt.Sprintf("当前目标主机架构为 %s，仅支持 amd64 或 arm64", pf.Arch), pf.Arch, secrets...)
		return
	}
	e.setPreflight(seq, pf)

	lowMemWarning := ""
	pfLog := fmt.Sprintf("环境预检通过：Linux/%s，物理内存 %d MB，Swap %d MB", pf.Arch, pf.RAMTotalMB, pf.SwapTotalMB)
	if pf.LowMemSwapProtected {
		lowMemWarning = "检测到物理内存偏紧（<900MB），已自动启用 2G Swap 保护；建议 ≥1G 内存以获得更稳体验"
		pfLog += "（" + lowMemWarning + "）"
	}

	effectiveRouterURL := onboardResp.RouterURL
	if resolvedURL, switched := resolveReachableRouterURLOnVPS(ctx, runner, effectiveRouterURL); switched {
		rebuiltCmd, rebuildErr := buildComputeAgentInstallCommand(
			req.Username,
			primaryScriptURL,
			fallbackScriptURL,
			resolvedURL,
			onboardResp.PairCode,
			req.NodeName,
			onboardResp.MeshEnabled,
			onboardResp.MeshNetworkName,
			onboardResp.MeshNetworkSecret,
			onboardResp.MeshPeers,
			e.deps.allowLoopbackHTTP,
		)
		if rebuildErr == nil {
			effectiveRouterURL = resolvedURL
			installCmd = rebuiltCmd
			e.appendSanitizedLog(seq, fmt.Sprintf("检测到路由器加密直连隧道地址 %s 可达，自动切换为隧道直连配对", effectiveRouterURL), secrets...)
		}
	}
	if ctx.Err() != nil {
		return
	}

	// Step 3/4: Execute official pure-white install-compute-agent.sh with real-time streaming logs.
	step3Msg := "正在下载并安装官方纯白 cairn-compute-agent 与 systemd 守护服务…"
	if lowMemWarning != "" {
		step3Msg = lowMemWarning + "；正在部署 cairn-compute-agent…"
	}
	if !e.updateStep(seq, 3, "一键部署 cairn-compute-agent", 65, step3Msg, pfLog) {
		return
	}

	installCtx, installCancel := context.WithTimeout(ctx, e.deps.step3Timeout)
	_, instErrOut, instErr := runVPSSSHStreaming(installCtx, runner, installCmd, func(line string) {
		e.appendSanitizedLog(seq, line, secrets...)
	})
	installCancel()

	if instErr != nil {
		if ctx.Err() != nil {
			return
		}
		friendly := "安装 cairn-compute-agent 失败，请展开脱敏日志查看详情"
		if errors.Is(instErr, context.DeadlineExceeded) {
			friendly = "安装 cairn-compute-agent 超时，请检查云主机网络连通性或展开日志查看停滞位置"
		} else {
			combinedErr := strings.ToLower(instErrOut + " " + instErr.Error())
			if strings.Contains(combinedErr, "sudo: a password is required") || strings.Contains(combinedErr, "sudo: no tty") {
				friendly = "非 root 用户缺少免密 sudo 权限，请在高级选项中使用 root 登录或为该用户配置免密 sudo"
			}
		}
		e.fail(seq, "INSTALL_FAILED", friendly, instErr.Error(), secrets...)
		return
	}

	// Optional Step 4/5: Install user-selected official AI CLIs (only when explicitly requested).
	var installedCLIs []string
	if len(req.InstallCLIs) > 0 {
		cliLabels := make([]string, 0, len(req.InstallCLIs))
		for _, id := range req.InstallCLIs {
			if spec, ok := computeCLIAllowlist[id]; ok {
				cliLabels = append(cliLabels, spec.Label)
			}
		}
		cliCmd, cliBuildErr := buildComputeCLIInstallCommand(req.Username, req.InstallCLIs)
		if cliBuildErr != nil {
			e.fail(seq, "INVALID_CLI_SELECTION", "可选 AI CLI 参数校验失败："+cliBuildErr.Error(), cliBuildErr.Error(), secrets...)
			return
		}
		if !e.updateStep(seq, 4, "安装已选 AI CLI", 80,
			fmt.Sprintf("正在检测 Node.js >= 20 并安装已选工具：%s…", strings.Join(cliLabels, "、")),
			fmt.Sprintf("cairn-compute-agent 已部署完成，开始按需安装 AI CLI：%s", strings.Join(cliLabels, "、"))) {
			return
		}
		cliCtx, cliCancel := context.WithTimeout(ctx, e.deps.stepCLITimeout)
		_, cliErrOut, cliErr := runVPSSSHStreaming(cliCtx, runner, cliCmd, func(line string) {
			e.appendSanitizedLog(seq, line, secrets...)
		})
		cliCancel()
		if cliErr != nil {
			if ctx.Err() != nil {
				return
			}
			friendly := "cairn-compute-agent 已部署完成，但安装已选 AI CLI 失败，请展开脱敏日志查看详情"
			if errors.Is(cliErr, context.DeadlineExceeded) {
				friendly = "cairn-compute-agent 已部署完成，但安装已选 AI CLI 超时，请检查云主机网络连通性或展开日志查看详情"
			} else {
				combinedErr := strings.ToLower(cliErrOut + " " + cliErr.Error())
				if strings.Contains(combinedErr, "sudo: a password is required") || strings.Contains(combinedErr, "sudo: no tty") {
					friendly = "非 root 用户缺少免密 sudo 权限，无法安装 Node.js 20 或全局 AI CLI，请使用 root 登录或配置免密 sudo"
				}
			}
			e.fail(seq, "CLI_INSTALL_FAILED", friendly, cliErr.Error(), secrets...)
			return
		}
		installedCLIs = append([]string(nil), req.InstallCLIs...)
		e.appendSanitizedLog(seq, fmt.Sprintf("已就绪 AI CLI：%s", strings.Join(cliLabels, "、")), secrets...)
	}

	// Final Step (4/4 or 5/5): Poll router GET /api/ai-bus/status to confirm node online registration.
	verifyStep := 4
	if len(req.InstallCLIs) > 0 {
		verifyStep = 5
	}
	if !e.updateStep(seq, verifyStep, "验证节点上线", 92,
		"安装完成，正在向路由器确认算力节点上线状态…",
		"远程算力节点部署与服务注册完成，开始核验路由器总线注册态") {
		return
	}

	nodeOnline := false
	regNodeID := ""
	regNodeName := ""
	for attempt := 0; attempt < e.deps.statusPollMax; attempt++ {
		if ctx.Err() != nil {
			return
		}
		stResp, stErr := e.fetchRouterAIBusStatus(ctx, conn)
		if stErr == nil && stResp != nil {
			for _, n := range stResp.Nodes {
				if !n.Online {
					continue
				}
				nameMatch := req.NodeName != "" && strings.EqualFold(strings.TrimSpace(n.DeviceName), req.NodeName)
				isNewNode := n.NodeID != "" && !baselineNodeIDs[n.NodeID]
				isLinux := strings.EqualFold(strings.TrimSpace(n.OS), "linux")
				if nameMatch || isNewNode || (len(baselineNodeIDs) == 0 && isLinux) {
					nodeOnline = true
					regNodeID = n.NodeID
					regNodeName = n.DeviceName
					break
				}
			}
		}
		if nodeOnline {
			break
		}
		if attempt+1 < e.deps.statusPollMax {
			select {
			case <-ctx.Done():
				return
			case <-time.After(e.deps.statusPollStep):
			}
		}
	}

	doneMsg := "云主机已成功升级为 24h 远程算力节点并上线注册到路由器 AI 共享总线！"
	if !nodeOnline {
		doneMsg = "cairn-compute-agent 已安装并启动；节点首条心跳可能稍有延迟，请点击下方按钮前往路由器后台「远程算力节点」核验。"
	}
	e.storeAuthConnCache(req.Host, req.Port, req.Username, cachePW)
	e.succeed(seq, doneMsg, ComputeNodeVPSResult{
		Host:             req.Host,
		Port:             req.Port,
		NodeName:         req.NodeName,
		RouterURL:        effectiveRouterURL,
		Arch:             pf.Arch,
		RAMTotalMB:       pf.RAMTotalMB,
		LowMemWarning:    lowMemWarning,
		NodeOnline:       nodeOnline,
		RegisteredNodeID: regNodeID,
		RegisteredName:   regNodeName,
		MeshEnabled:      onboardResp.MeshEnabled,
		InstalledCLIs:    installedCLIs,
	})
}

// -----------------------------------------------------------------------------
// WebPanel HTTP Handlers (strict 127.0.0.1 same-origin + Admin RBAC protected)
// -----------------------------------------------------------------------------

func (wp *WebPanelServer) computeNodeVPSEngine() *ComputeNodeVPSDeployEngine {
	wp.computeVPSOnce.Do(func() {
		if wp.computeVPS == nil {
			wp.computeVPS = NewComputeNodeVPSDeployEngine(wp.app)
		}
		wp.computeVPS.SetCredCache(wp.sharedVPSSSHCredCache())
	})
	return wp.computeVPS
}

func (wp *WebPanelServer) requireComputeNodeVPSAdmin(w http.ResponseWriter) bool {
	if wp == nil || wp.app == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]any{
			"ok":    false,
			"error": "尚未配对路由器，请先完成配对后再部署远程算力节点",
		})
		return false
	}
	_, _, creds := wp.app.getRouterConnSnapshot()
	if creds == nil || strings.TrimSpace(creds.McpToken) == "" {
		writeJSON(w, http.StatusUnauthorized, map[string]any{
			"ok":    false,
			"error": "尚未配对路由器，请先完成配对后再部署远程算力节点",
		})
		return false
	}
	if !creds.EffectiveCanWrite() {
		writeJSON(w, http.StatusForbidden, map[string]any{
			"ok":    false,
			"code":  "FORBIDDEN_READONLY",
			"error": readOnlyForbiddenMsg,
		})
		return false
	}
	return true
}

func (wp *WebPanelServer) handleComputeNodeVPSStart(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireOnboardSameOrigin(w, r, true) {
		return
	}
	if !wp.requireComputeNodeVPSAdmin(w) {
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 32*1024))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "读取请求失败"})
		return
	}
	defer zeroBytes(raw)

	var req ComputeNodeVPSStartRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求 JSON 格式不正确"})
		return
	}

	st, alreadyRunning, valErr := wp.computeNodeVPSEngine().Start(req)
	req.Password = ""
	if valErr != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": valErr.Error()})
		return
	}
	if alreadyRunning {
		writeJSON(w, http.StatusConflict, st)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (wp *WebPanelServer) handleComputeNodeVPSStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireOnboardSameOrigin(w, r, false) {
		return
	}
	writeJSON(w, http.StatusOK, wp.computeNodeVPSEngine().Status())
}

func (wp *WebPanelServer) handleComputeNodeVPSCancel(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireOnboardSameOrigin(w, r, true) {
		return
	}
	if !wp.requireComputeNodeVPSAdmin(w) {
		return
	}
	writeJSON(w, http.StatusOK, wp.computeNodeVPSEngine().Cancel())
}
