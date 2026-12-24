package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

const cudyStockPasswordCacheTTL = 15 * time.Minute

var cudyStockPwCache struct {
	mu        sync.Mutex
	password  string
	expiresAt time.Time
}

// CacheCudyStockPassword stores a user-provided Cudy stock router password in process memory only
// (NEVER written to disk) so WorkBuddy can call onboard_flash_cudy_stock without passing 8-digit
// passwords through WorkBuddy's chat privacy redactor.
func CacheCudyStockPassword(pw string) error {
	if len(pw) < 8 || len(pw) > 64 {
		return fmt.Errorf("Cudy 原厂管理密码长度必须在 8~64 位之间")
	}
	cudyStockPwCache.mu.Lock()
	cudyStockPwCache.password = pw
	cudyStockPwCache.expiresAt = time.Now().Add(cudyStockPasswordCacheTTL)
	cudyStockPwCache.mu.Unlock()
	return nil
}

// GetCachedCudyStockPassword returns the in-memory cached Cudy stock password if unexpired.
func GetCachedCudyStockPassword() (string, bool) {
	cudyStockPwCache.mu.Lock()
	defer cudyStockPwCache.mu.Unlock()
	if cudyStockPwCache.password == "" || time.Now().After(cudyStockPwCache.expiresAt) {
		cudyStockPwCache.password = ""
		return "", false
	}
	return cudyStockPwCache.password, true
}

// ClearCachedCudyStockPassword wipes the in-memory cached Cudy stock password.
func ClearCachedCudyStockPassword() {
	cudyStockPwCache.mu.Lock()
	cudyStockPwCache.password = ""
	cudyStockPwCache.expiresAt = time.Time{}
	cudyStockPwCache.mu.Unlock()
}

func looksLikeRedactedPassword(pw string) bool {
	s := strings.TrimSpace(pw)
	if s == "" {
		return true
	}
	if strings.Contains(strings.ToLower(s), "redact") || strings.Contains(s, "脱敏") || strings.Contains(s, "***") {
		return true
	}
	allMask := true
	for _, r := range s {
		if r != '*' && r != '•' && r != 'x' && r != 'X' {
			allMask = false
			break
		}
	}
	return allMask
}

const (
	defaultCudyStockGatewayIP   = "192.168.10.1"
	defaultCudyStockPassword    = "12345678"
	cudyProtectedProdGatewayIP  = "192.168.101.1"
	cudyLuciLoginPath           = "/cgi-bin/luci/"
	cudyLuciGetTokenPath        = "/cgi-bin/luci/admin/get_token"
	cudyLuciUpgradePath         = "/cgi-bin/luci/admin/system/upgrade"
	cudyDefaultFileFieldID      = "cbid.upgrade.1.firmware"
	cudyMaxHTMLResponseBytes    = 512 * 1024
	onboardInternalCacheSubdir  = "firmware-cache"
	onboardManifestSidecarName  = "manifest-meta.json"
)

type OnboardFlashCudyStockResult struct {
	OK              bool   `json:"ok"`
	GatewayIP       string `json:"gateway_ip"`
	Port            int    `json:"port"`
	DeviceModel     string `json:"device_model"`
	HardwareModel   string `json:"hardware_model,omitempty"`
	FirmwareVersion string `json:"firmware_version,omitempty"`
	FirmwarePath    string `json:"firmware_path,omitempty"`
	FirmwareSHA256  string `json:"firmware_sha256,omitempty"`
	FirstTimeSetup  bool   `json:"first_time_setup,omitempty"`
	AuthRequired    bool   `json:"auth_required,omitempty"`
	FlashingStarted bool   `json:"flashing_started"`
	Status          string `json:"status"` // "flashing_started" | "auth_required" | "locked_out" | "hardware_mismatch" | "sha256_mismatch" | "upload_rejected" | "confirm_form_missing" | "flash_not_started" | "error"
	NextStep        string `json:"next_step,omitempty"`
	Message         string `json:"message,omitempty"`
	Error           string `json:"error,omitempty"`
}

type onboardManifestSidecar struct {
	DeviceModel  string                           `json:"device_model"`
	UpdatedAt    string                           `json:"updated_at"`
	Intermediate *OnboardFirmwareArtifactManifest `json:"intermediate,omitempty"`
	CairnOS      *OnboardFirmwareArtifactManifest `json:"cairnos,omitempty"`
}

func defaultInternalFirmwareCacheBaseDir(env PathsEnv) string {
	if la := strings.TrimSpace(env.LocalAppData); la != "" {
		return filepath.Join(la, "Cairn", onboardInternalCacheSubdir)
	}
	return filepath.Join(os.TempDir(), "cairn-"+onboardInternalCacheSubdir)
}

func (d *onboardToolDeps) resolvedInternalFirmwareCacheBaseDir() string {
	if d.internalCacheDir != nil {
		if p := strings.TrimSpace(d.internalCacheDir()); p != "" {
			return p
		}
	}
	var env PathsEnv
	if d.pathsEnv != nil {
		env = d.pathsEnv()
	} else {
		env = DefaultPathsEnv()
	}
	return defaultInternalFirmwareCacheBaseDir(env)
}

func (d *onboardToolDeps) saveOnboardManifestSidecar(model string, dev OnboardDeviceManifest) {
	dir := filepath.Join(d.resolvedInternalFirmwareCacheBaseDir(), model)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return
	}
	meta := onboardManifestSidecar{
		DeviceModel:  model,
		UpdatedAt:    time.Now().UTC().Format(time.RFC3339),
		Intermediate: dev.Intermediate,
		CairnOS:      dev.CairnOS,
	}
	raw, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return
	}
	target := filepath.Join(dir, onboardManifestSidecarName)
	tmp := target + ".tmp"
	if err := os.WriteFile(tmp, raw, 0600); err == nil {
		_ = atomicReplaceFile(tmp, target)
	}
}

func (d *onboardToolDeps) loadOnboardManifestSidecar(model string) (*onboardManifestSidecar, error) {
	p := filepath.Join(d.resolvedInternalFirmwareCacheBaseDir(), model, onboardManifestSidecarName)
	raw, err := os.ReadFile(p)
	if err != nil {
		return nil, err
	}
	var meta onboardManifestSidecar
	if err := json.Unmarshal(stripUTF8BOM(raw), &meta); err != nil {
		return nil, err
	}
	return &meta, nil
}

// Tool 11: onboard_flash_cudy_stock
// Zero-popup, zero-browser automatic intermediate firmware flasher for Cudy stock firmware (e.g. TR3600 2.5.19 CN).
func (d *onboardToolDeps) runFlashCudyStock(ctx context.Context, gatewayIP string, port int, deviceModel, firmwarePath, password, manifestURL string) OnboardFlashCudyStockResult {
	rawIP := strings.TrimSpace(gatewayIP)
	if rawIP == "" {
		rawIP = defaultCudyStockGatewayIP
	}
	cleanIP, err := validateRFC1918IP(rawIP)
	if err != nil {
		return OnboardFlashCudyStockResult{
			OK:        false,
			GatewayIP: rawIP,
			Status:    "error",
			Error:     err.Error(),
		}
	}
	if cleanIP == cudyProtectedProdGatewayIP {
		return OnboardFlashCudyStockResult{
			OK:        false,
			GatewayIP: cleanIP,
			Status:    "error",
			Error:     "安全红线：禁止对生产主力路由 192.168.101.1 执行原厂刷写操作",
		}
	}
	cleanPort, err := validateOnboardPort(port)
	if err != nil {
		return OnboardFlashCudyStockResult{
			OK:        false,
			GatewayIP: cleanIP,
			Port:      port,
			Status:    "error",
			Error:     err.Error(),
		}
	}

	model := strings.ToLower(strings.TrimSpace(deviceModel))
	if model == "" {
		model = "cudy_tr3600_v1"
	}
	if !onboardDeviceModelRegex.MatchString(model) {
		return OnboardFlashCudyStockResult{
			OK:          false,
			GatewayIP:   cleanIP,
			Port:        cleanPort,
			DeviceModel: model,
			Status:      "error",
			Error:       fmt.Sprintf("非法的 device_model %q", deviceModel),
		}
	}
	if !strings.HasPrefix(model, "cudy_") {
		return OnboardFlashCudyStockResult{
			OK:          false,
			GatewayIP:   cleanIP,
			Port:        cleanPort,
			DeviceModel: model,
			Status:      "error",
			Error:       fmt.Sprintf("onboard_flash_cudy_stock 仅支持 Cudy 原厂机型，当前传入 %q", model),
		}
	}

	pw := password
	usedCachedPw := false
	if pw == "" || looksLikeRedactedPassword(pw) {
		if cachedPw, ok := GetCachedCudyStockPassword(); ok {
			pw = cachedPw
			usedCachedPw = true
		} else if pw == "" {
			pw = defaultCudyStockPassword
		} else {
			return OnboardFlashCudyStockResult{
				OK:           false,
				GatewayIP:    cleanIP,
				Port:         cleanPort,
				DeviceModel:  model,
				AuthRequired: true,
				Status:       "auth_required",
				Error:        "检测到传入的原厂密码已被对话隐私脱敏（未在电脑助手暂存真实密码），为避免触发原厂路由器 10 次锁定，已拦截本次登录；请先在「AI 电脑助手 → 离线急救 / 原厂 Cudy 密码安全输入」填入密码点「暂存供 AI」后再重试。",
			}
		}
	}
	if len(pw) < 8 || len(pw) > 64 {
		return OnboardFlashCudyStockResult{
			OK:           false,
			GatewayIP:    cleanIP,
			Port:         cleanPort,
			DeviceModel:  model,
			AuthRequired: true,
			Status:       "auth_required",
			Error:        "Cudy 原厂管理密码长度必须在 8~64 位之间，请在「AI 电脑助手」原厂密码安全输入框中填入密码后重试 1 次。",
		}
	}
	_ = usedCachedPw

	// Step 0: Resolve expected intermediate artifact metadata (for SHA-256 hard gate + auto path resolution)
	interArt, artErr := d.resolveIntermediateManifest(ctx, model, manifestURL)
	if artErr != nil {
		return OnboardFlashCudyStockResult{
			OK:          false,
			GatewayIP:   cleanIP,
			Port:        cleanPort,
			DeviceModel: model,
			Status:      "error",
			Error:       artErr.Error(),
		}
	}
	expectedSHA256 := strings.ToLower(strings.TrimSpace(interArt.SHA256))
	if decoded, decErr := hex.DecodeString(expectedSHA256); decErr != nil || len(decoded) != sha256.Size {
		return OnboardFlashCudyStockResult{
			OK:          false,
			GatewayIP:   cleanIP,
			Port:        cleanPort,
			DeviceModel: model,
			Status:      "error",
			Error:       "固件清单缺少合法的 64 位 intermediate.sha256，已拒绝刷写",
		}
	}

	resolvedFWPath := strings.TrimSpace(firmwarePath)
	if resolvedFWPath == "" {
		safeName := strings.TrimSpace(interArt.Filename)
		if safeName == "" || strings.ContainsAny(safeName, `/\`) || filepath.Base(safeName) != safeName {
			return OnboardFlashCudyStockResult{
				OK:          false,
				GatewayIP:   cleanIP,
				Port:        cleanPort,
				DeviceModel: model,
				Status:      "error",
				Error:       "清单中缺少合法的过渡包文件名，请先调用 onboard_firmware_fetch 下载过渡包",
			}
		}
		resolvedFWPath = filepath.Join(d.resolvedFlashBaseDir(), model, safeName)
	}

	validFWPath, pathErr := validateFirmwareBinPathInDirs(d.allowedFlashBaseDirs(), resolvedFWPath)
	if pathErr != nil {
		return OnboardFlashCudyStockResult{
			OK:           false,
			GatewayIP:    cleanIP,
			Port:         cleanPort,
			DeviceModel:  model,
			FirmwarePath: resolvedFWPath,
			Status:       "error",
			Error:        fmt.Sprintf("过渡固件路径校验失败（请先调用 onboard_firmware_fetch 下载）: %v", pathErr),
		}
	}

	// Mandatory pre-flash SHA-256 verification before touching the router
	actualSHA256, fwSize, hashErr := onboardComputeFileSHA256(validFWPath)
	if hashErr != nil {
		return OnboardFlashCudyStockResult{
			OK:           false,
			GatewayIP:    cleanIP,
			Port:         cleanPort,
			DeviceModel:  model,
			FirmwarePath: validFWPath,
			Status:       "error",
			Error:        fmt.Sprintf("读取过渡固件失败: %v", hashErr),
		}
	}
	if fwSize <= 0 || fwSize > onboardMaxFirmwareBytes {
		return OnboardFlashCudyStockResult{
			OK:           false,
			GatewayIP:    cleanIP,
			Port:         cleanPort,
			DeviceModel:  model,
			FirmwarePath: validFWPath,
			Status:       "error",
			Error:        fmt.Sprintf("过渡固件大小异常 (%d bytes)，已拒绝刷写", fwSize),
		}
	}
	if !strings.EqualFold(actualSHA256, expectedSHA256) {
		return OnboardFlashCudyStockResult{
			OK:             false,
			GatewayIP:      cleanIP,
			Port:           cleanPort,
			DeviceModel:    model,
			FirmwarePath:   validFWPath,
			FirmwareSHA256: actualSHA256,
			Status:         "sha256_mismatch",
			Error:          fmt.Sprintf("刷前 SHA-256 强校验不匹配（已安全中止）：期望 %s，实际 %s", expectedSHA256, actualSHA256),
		}
	}

	// Strict direct LAN client (Proxy: nil, no auto-redirect)
	baseURL := RouterBaseURL(cleanIP, cleanPort)
	baseParsed, _ := url.Parse(baseURL)
	client := d.newDirectLANClient(20 * time.Second)
	client.CheckRedirect = func(_ *http.Request, _ []*http.Request) error {
		return http.ErrUseLastResponse
	}

	// Step 1: Unauthenticated GET /cgi-bin/luci/ — verify hardware model & anti-bruteforce lock state
	loginURL := baseURL + cudyLuciLoginPath
	loginHTML, loginGetStatus, err := cudyHTTPGetText(ctx, client, loginURL, "")
	if err != nil {
		return OnboardFlashCudyStockResult{
			OK:             false,
			GatewayIP:      cleanIP,
			Port:           cleanPort,
			DeviceModel:    model,
			FirmwarePath:   validFWPath,
			FirmwareSHA256: actualSHA256,
			Status:         "error",
			Error:          fmt.Sprintf("无法连接 Cudy 原厂管理页 %s: %v", loginURL, err),
		}
	}

	detectedHW, detectedFW := extractCudyHardwareAndFW(loginHTML)
	if !cudyHardwareMatchesModel(model, detectedHW, loginHTML) {
		return OnboardFlashCudyStockResult{
			OK:              false,
			GatewayIP:       cleanIP,
			Port:            cleanPort,
			DeviceModel:     model,
			HardwareModel:   detectedHW,
			FirmwareVersion: detectedFW,
			FirmwarePath:    validFWPath,
			FirmwareSHA256:  actualSHA256,
			Status:          "hardware_mismatch",
			Error:           fmt.Sprintf("目标路由器硬件型号校验不通过（已安全中止，未尝试登录）：期望机型 %s，页面识别 HW=%q（HTTP %d）", model, detectedHW, loginGetStatus),
		}
	}

	if cudyIsLockedOut(loginHTML) {
		return OnboardFlashCudyStockResult{
			OK:              false,
			GatewayIP:       cleanIP,
			Port:            cleanPort,
			DeviceModel:     model,
			HardwareModel:   detectedHW,
			FirmwareVersion: detectedFW,
			FirmwarePath:    validFWPath,
			FirmwareSHA256:  actualSHA256,
			AuthRequired:    true,
			Status:          "locked_out",
			Error:           "Cudy 原厂管理页当前处于防爆破锁定状态（#cbi-flock），已立即停止未发起登录，请等待 60 秒后确认正确密码再重试 1 次。",
		}
	}

	loginForm := parseHTMLForm(loginHTML, cudyLuciLoginPath)
	csrfVal := loginForm.value("_csrf")
	saltVal := strings.TrimSpace(loginForm.value("salt"))
	hasTokenField := loginForm.hasField("token")
	origToken := loginForm.value("token")
	isFirstTimeSetup := strings.Contains(loginHTML, "luci_password_create") ||
		strings.Contains(loginHTML, "cbi-create-password") ||
		(!hasTokenField && !strings.Contains(loginHTML, "luci_password_login"))

	// Step 2: Fetch fresh token + single login (or first-time password creation) — NEVER RETRY ON FAILURE
	tokenURL := baseURL + cudyLuciGetTokenPath
	freshTokenRaw, tokStatus, tokErr := cudyHTTPPostEmpty(ctx, client, tokenURL, "")
	freshToken := ""
	if hasTokenField {
		freshToken = strings.TrimSpace(origToken)
		if tokErr == nil && tokStatus == http.StatusOK && isValidCudyToken(freshTokenRaw) {
			freshToken = strings.TrimSpace(freshTokenRaw)
		}
	}

	// Exact Cudy sysauth.js L22-29 password hashing rule:
	//   - If input[name='salt'] exists and non-empty: sha256(pw + salt)
	//   - ONLY if input[name='token'] ALSO exists in the form (and non-empty): sha256(sha256(pw + salt) + token)
	//   - Otherwise (no salt): plaintext pw
	luciPassword := pw
	if saltVal != "" {
		luciPassword = sha256HexLower(pw + saltVal)
		if hasTokenField && freshToken != "" {
			luciPassword = sha256HexLower(luciPassword + freshToken)
		}
	}

	loginActionURL, err := resolveSameOriginURL(baseParsed, loginForm.Action, cudyLuciLoginPath)
	if err != nil {
		return OnboardFlashCudyStockResult{
			OK:             false,
			GatewayIP:      cleanIP,
			Port:           cleanPort,
			DeviceModel:    model,
			HardwareModel:  detectedHW,
			FirmwarePath:   validFWPath,
			FirmwareSHA256: actualSHA256,
			Status:         "error",
			Error:          fmt.Sprintf("登录表单 action 越界: %v", err),
		}
	}

	formVals := url.Values{}
	for _, f := range loginForm.Fields {
		if f.Name == "" || f.Disabled || f.Type == "file" || f.Type == "submit" || f.Type == "button" {
			continue
		}
		if (f.Type == "checkbox" || f.Type == "radio") && !f.Checked {
			continue
		}
		formVals.Set(f.Name, f.Value)
	}
	if csrfVal != "" {
		formVals.Set("_csrf", csrfVal)
	}
	if hasTokenField && freshToken != "" {
		formVals.Set("token", freshToken)
	}
	if saltVal != "" {
		formVals.Set("salt", saltVal)
	}
	formVals.Set("zonename", "Asia/Shanghai")
	formVals.Set("timeclock", strconv.FormatInt(time.Now().Unix(), 10))
	if loginForm.hasField("luci_language") && formVals.Get("luci_language") == "" {
		formVals.Set("luci_language", "auto")
	}
	if formVals.Get("luci_username") == "" {
		formVals.Set("luci_username", "admin")
	}
	formVals.Set("luci_password", luciPassword)

	loginReq, err := http.NewRequestWithContext(ctx, http.MethodPost, loginActionURL, strings.NewReader(formVals.Encode()))
	if err != nil {
		return OnboardFlashCudyStockResult{OK: false, GatewayIP: cleanIP, Port: cleanPort, DeviceModel: model, Status: "error", Error: err.Error()}
	}
	loginReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	loginReq.Header.Set("Origin", baseURL)
	loginReq.Header.Set("Referer", loginURL)
	loginResp, err := client.Do(loginReq)
	if err != nil {
		return OnboardFlashCudyStockResult{
			OK:             false,
			GatewayIP:      cleanIP,
			Port:           cleanPort,
			DeviceModel:    model,
			HardwareModel:  detectedHW,
			FirmwarePath:   validFWPath,
			FirmwareSHA256: actualSHA256,
			Status:         "error",
			Error:          fmt.Sprintf("提交原厂登录请求失败: %v", err),
		}
	}
	loginRespRaw, _ := io.ReadAll(io.LimitReader(loginResp.Body, cudyMaxHTMLResponseBytes))
	loginResp.Body.Close()
	loginRespBody := string(loginRespRaw)

	sysauthCookie := extractCookieHeader(loginResp.Cookies(), "sysauth")
	if sysauthCookie == "" {
		sysauthCookie = extractCookieHeader(loginResp.Cookies(), "sysauth_http")
	}
	if sysauthCookie == "" || loginResp.StatusCode == http.StatusForbidden || loginResp.StatusCode == http.StatusUnauthorized ||
		strings.Contains(strings.ToLower(loginRespBody), "invalid password") || cudyIsLockedOut(loginRespBody) {
		status := "auth_required"
		msg := "Cudy 原厂管理密码不匹配（已严格单次即停，未重试防防爆破锁定）。请向用户询问当前原厂管理密码后，携带 password 参数再调用 1 次。"
		if cudyIsLockedOut(loginRespBody) {
			status = "locked_out"
			msg = "Cudy 原厂管理页触发防爆破锁定（60 秒），已立即停止，请稍候核对密码后再试。"
		}
		return OnboardFlashCudyStockResult{
			OK:              false,
			GatewayIP:       cleanIP,
			Port:            cleanPort,
			DeviceModel:     model,
			HardwareModel:   detectedHW,
			FirmwareVersion: detectedFW,
			FirmwarePath:    validFWPath,
			FirmwareSHA256:  actualSHA256,
			FirstTimeSetup:  isFirstTimeSetup,
			AuthRequired:    true,
			Status:          status,
			Error:           msg,
		}
	}

	// Step 3: Authenticated GET /cgi-bin/luci/admin/system/upgrade
	upgradeURL := baseURL + cudyLuciUpgradePath
	upgradeHTML, upgStatus, err := cudyHTTPGetText(ctx, client, upgradeURL, sysauthCookie)
	if err != nil {
		return OnboardFlashCudyStockResult{
			OK:              false,
			GatewayIP:       cleanIP,
			Port:            cleanPort,
			DeviceModel:     model,
			HardwareModel:   detectedHW,
			FirmwareVersion: detectedFW,
			FirmwarePath:    validFWPath,
			FirmwareSHA256:  actualSHA256,
			Status:          "error",
			Error:           fmt.Sprintf("拉取原厂固件升级页失败: %v", err),
		}
	}
	if upgStatus != http.StatusOK || !strings.Contains(strings.ToLower(upgradeHTML), "<form") {
		return OnboardFlashCudyStockResult{
			OK:              false,
			GatewayIP:       cleanIP,
			Port:            cleanPort,
			DeviceModel:     model,
			HardwareModel:   detectedHW,
			FirmwareVersion: detectedFW,
			FirmwarePath:    validFWPath,
			FirmwareSHA256:  actualSHA256,
			Status:          "error",
			Error:           fmt.Sprintf("原厂固件升级页返回异常（HTTP %d），当前固件版本可能不兼容自动刷写，可降级引导用户手动上传 copy_paste_path", upgStatus),
		}
	}

	// Double-check hardware anchor inside upgrade page if present
	if upgHW := extractCudyUpgradePageHardware(upgradeHTML); upgHW != "" {
		if !cudyHardwareMatchesModel(model, upgHW, upgHW) {
			return OnboardFlashCudyStockResult{
				OK:              false,
				GatewayIP:       cleanIP,
				Port:            cleanPort,
				DeviceModel:     model,
				HardwareModel:   upgHW,
				FirmwareVersion: detectedFW,
				FirmwarePath:    validFWPath,
				FirmwareSHA256:  actualSHA256,
				Status:          "hardware_mismatch",
				Error:           fmt.Sprintf("升级页硬件型号二次校验不通过（已安全中止）：期望 %s，实际 %q", model, upgHW),
			}
		}
		if detectedHW == "" {
			detectedHW = upgHW
		}
	}

	upgradeForm := parseHTMLForm(upgradeHTML, cudyLuciUpgradePath)
	uploadActionURL, err := resolveSameOriginURL(baseParsed, upgradeForm.Action, cudyLuciUpgradePath)
	if err != nil {
		return OnboardFlashCudyStockResult{
			OK:             false,
			GatewayIP:      cleanIP,
			Port:           cleanPort,
			DeviceModel:    model,
			HardwareModel:  detectedHW,
			FirmwarePath:   validFWPath,
			FirmwareSHA256: actualSHA256,
			Status:         "error",
			Error:          fmt.Sprintf("升级表单 action 越界: %v", err),
		}
	}

	fileFieldID := cudyDefaultFileFieldID
	for _, f := range upgradeForm.Fields {
		if f.Type == "file" {
			if f.ID != "" {
				fileFieldID = f.ID
			} else if f.Name != "" {
				fileFieldID = f.Name
			}
			break
		}
	}

	// Step 4: Upload intermediate .bin via multipart/form-data (exact replica of cbi.js upload_file)
	uploadClient := d.newDirectLANClient(90 * time.Second)
	uploadClient.CheckRedirect = func(_ *http.Request, _ []*http.Request) error {
		return http.ErrUseLastResponse
	}

	confirmHTML, uploadStatus, err := cudyUploadFirmwareMultipart(ctx, uploadClient, uploadActionURL, sysauthCookie, fileFieldID, validFWPath, upgradeForm.Fields)
	if err != nil {
		return OnboardFlashCudyStockResult{
			OK:              false,
			GatewayIP:       cleanIP,
			Port:            cleanPort,
			DeviceModel:     model,
			HardwareModel:   detectedHW,
			FirmwareVersion: detectedFW,
			FirmwarePath:    validFWPath,
			FirmwareSHA256:  actualSHA256,
			Status:          "error",
			Error:           fmt.Sprintf("上传过渡固件失败: %v", err),
		}
	}
	if uploadStatus != http.StatusOK {
		errMsg := fmt.Sprintf("上传过渡固件被路由器拒绝（HTTP %d）", uploadStatus)
		if snippet := cudyResponseSnippet(confirmHTML, 200); snippet != "" {
			errMsg += ": " + snippet
		}
		return OnboardFlashCudyStockResult{
			OK:              false,
			GatewayIP:       cleanIP,
			Port:            cleanPort,
			DeviceModel:     model,
			HardwareModel:   detectedHW,
			FirmwareVersion: detectedFW,
			FirmwarePath:    validFWPath,
			FirmwareSHA256:  actualSHA256,
			Status:          "upload_rejected",
			Error:           errMsg,
		}
	}
	if errReason := detectCudyFormError(confirmHTML); errReason != "" {
		return OnboardFlashCudyStockResult{
			OK:              false,
			GatewayIP:       cleanIP,
			Port:            cleanPort,
			DeviceModel:     model,
			HardwareModel:   detectedHW,
			FirmwareVersion: detectedFW,
			FirmwarePath:    validFWPath,
			FirmwareSHA256:  actualSHA256,
			Status:          "upload_rejected",
			Error:           fmt.Sprintf("路由器固件校验未通过（已中止刷写）：%s", errReason),
		}
	}

	// Step 5: Parse confirmation form returned by upload_file & submit confirmation POST (cbi_load_callback submitHandler)
	confirmForm := parseHTMLForm(confirmHTML, cudyLuciUpgradePath)
	confirmFields := buildCudyConfirmFields(confirmForm)
	if len(confirmFields) == 0 {
		errMsg := "上传过渡包后未解析到有效的二次确认刷写表单，已安全中止；可降级引导用户在原厂网页完成确认。"
		if snippet := cudyResponseSnippet(confirmHTML, 200); snippet != "" {
			errMsg += " 响应摘要: " + snippet
		}
		return OnboardFlashCudyStockResult{
			OK:              false,
			GatewayIP:       cleanIP,
			Port:            cleanPort,
			DeviceModel:     model,
			HardwareModel:   detectedHW,
			FirmwareVersion: detectedFW,
			FirmwarePath:    validFWPath,
			FirmwareSHA256:  actualSHA256,
			Status:          "confirm_form_missing",
			Error:           errMsg,
		}
	}

	confirmActionURL, err := resolveSameOriginURL(baseParsed, confirmForm.Action, cudyLuciUpgradePath)
	if err != nil {
		return OnboardFlashCudyStockResult{
			OK:             false,
			GatewayIP:      cleanIP,
			Port:           cleanPort,
			DeviceModel:    model,
			HardwareModel:  detectedHW,
			FirmwarePath:   validFWPath,
			FirmwareSHA256: actualSHA256,
			Status:         "error",
			Error:          fmt.Sprintf("确认表单 action 越界: %v", err),
		}
	}

	flashRespHTML, flashStatus, flashLocation, err := cudySubmitMultipartFields(ctx, uploadClient, confirmActionURL, sysauthCookie, confirmFields)
	if err != nil {
		return OnboardFlashCudyStockResult{
			OK:              false,
			GatewayIP:       cleanIP,
			Port:            cleanPort,
			DeviceModel:     model,
			HardwareModel:   detectedHW,
			FirmwareVersion: detectedFW,
			FirmwarePath:    validFWPath,
			FirmwareSHA256:  actualSHA256,
			Status:          "error",
			Error:           fmt.Sprintf("提交二次确认刷写失败: %v", err),
		}
	}
	if flashStatus != http.StatusOK && flashStatus != http.StatusFound && flashStatus != http.StatusSeeOther && flashStatus != http.StatusTemporaryRedirect {
		errMsg := fmt.Sprintf("二次确认刷写返回异常 HTTP %d", flashStatus)
		if snippet := cudyResponseSnippet(flashRespHTML, 200); snippet != "" {
			errMsg += ": " + snippet
		}
		return OnboardFlashCudyStockResult{
			OK:              false,
			GatewayIP:       cleanIP,
			Port:            cleanPort,
			DeviceModel:     model,
			HardwareModel:   detectedHW,
			FirmwareVersion: detectedFW,
			FirmwarePath:    validFWPath,
			FirmwareSHA256:  actualSHA256,
			Status:          "upload_rejected",
			Error:           errMsg,
		}
	}
	if errReason := detectCudyFormError(flashRespHTML); errReason != "" {
		return OnboardFlashCudyStockResult{
			OK:              false,
			GatewayIP:       cleanIP,
			Port:            cleanPort,
			DeviceModel:     model,
			HardwareModel:   detectedHW,
			FirmwareVersion: detectedFW,
			FirmwarePath:    validFWPath,
			FirmwareSHA256:  actualSHA256,
			Status:          "upload_rejected",
			Error:           fmt.Sprintf("二次确认刷写被路由器拒绝：%s", errReason),
		}
	}

	// Step 5b: Follow same-origin 302 redirect (real Cudy TR3600 returns 302 Location: /cgi-bin/luci/admin/system/reboot?upgrade=)
	// Because uploadClient disables auto-redirect, failing to follow this Location leaves the router un-flashed.
	redirectFollowed := false
	rebootDisconnected := false
	resolvedRedirectPath := ""
	if flashStatus == http.StatusFound || flashStatus == http.StatusSeeOther || flashStatus == http.StatusTemporaryRedirect {
		loc := strings.TrimSpace(flashLocation)
		if loc == "" {
			return OnboardFlashCudyStockResult{
				OK:              false,
				GatewayIP:       cleanIP,
				Port:            cleanPort,
				DeviceModel:     model,
				HardwareModel:   detectedHW,
				FirmwareVersion: detectedFW,
				FirmwarePath:    validFWPath,
				FirmwareSHA256:  actualSHA256,
				Status:          "flash_not_started",
				Error:           fmt.Sprintf("二次确认刷写返回 HTTP %d 但缺少 Location 跳转头，已拒绝假报成功", flashStatus),
			}
		}
		redirectURL, rErr := resolveSameOriginURL(baseParsed, loc, "")
		if rErr != nil {
			return OnboardFlashCudyStockResult{
				OK:              false,
				GatewayIP:       cleanIP,
				Port:            cleanPort,
				DeviceModel:     model,
				HardwareModel:   detectedHW,
				FirmwareVersion: detectedFW,
				FirmwarePath:    validFWPath,
				FirmwareSHA256:  actualSHA256,
				Status:          "error",
				Error:           fmt.Sprintf("二次确认刷写跳转地址越界: %v", rErr),
			}
		}
		parsedRedir, _ := url.Parse(redirectURL)
		if parsedRedir != nil {
			resolvedRedirectPath = parsedRedir.RequestURI()
		}
		lowLoc := strings.ToLower(resolvedRedirectPath)
		// Reject redirect back to login page (session expired)
		if (lowLoc == "/cgi-bin/luci/" || lowLoc == "/cgi-bin/luci") && !strings.Contains(lowLoc, "upgrade") && !strings.Contains(lowLoc, "reboot") {
			return OnboardFlashCudyStockResult{
				OK:              false,
				GatewayIP:       cleanIP,
				Port:            cleanPort,
				DeviceModel:     model,
				HardwareModel:   detectedHW,
				FirmwareVersion: detectedFW,
				FirmwarePath:    validFWPath,
				FirmwareSHA256:  actualSHA256,
				AuthRequired:    true,
				Status:          "auth_required",
				Error:           "二次确认提交后会话已跳转回登录页，未触发刷写，请重试 1 次。",
			}
		}

		redirHTML, redirStatus, redirErr := cudyHTTPGetText(ctx, uploadClient, redirectURL, sysauthCookie)
		if redirErr != nil {
			if cudyIsFlashRedirectPath(resolvedRedirectPath) && isLikelyRebootDisconnect(redirErr) {
				redirectFollowed = true
				rebootDisconnected = true
			} else {
				return OnboardFlashCudyStockResult{
					OK:              false,
					GatewayIP:       cleanIP,
					Port:            cleanPort,
					DeviceModel:     model,
					HardwareModel:   detectedHW,
					FirmwareVersion: detectedFW,
					FirmwarePath:    validFWPath,
					FirmwareSHA256:  actualSHA256,
					Status:          "error",
					Error:           fmt.Sprintf("跟随刷写跳转 %s 失败: %v", resolvedRedirectPath, redirErr),
				}
			}
		} else {
			if redirStatus != http.StatusOK && redirStatus != http.StatusFound {
				errMsg := fmt.Sprintf("跟随刷写跳转 %s 返回异常 HTTP %d", resolvedRedirectPath, redirStatus)
				if snippet := cudyResponseSnippet(redirHTML, 200); snippet != "" {
					errMsg += ": " + snippet
				}
				return OnboardFlashCudyStockResult{
					OK:              false,
					GatewayIP:       cleanIP,
					Port:            cleanPort,
					DeviceModel:     model,
					HardwareModel:   detectedHW,
					FirmwareVersion: detectedFW,
					FirmwarePath:    validFWPath,
					FirmwareSHA256:  actualSHA256,
					Status:          "flash_not_started",
					Error:           errMsg,
				}
			}
			if errReason := detectCudyFormError(redirHTML); errReason != "" {
				return OnboardFlashCudyStockResult{
					OK:              false,
					GatewayIP:       cleanIP,
					Port:            cleanPort,
					DeviceModel:     model,
					HardwareModel:   detectedHW,
					FirmwareVersion: detectedFW,
					FirmwarePath:    validFWPath,
					FirmwareSHA256:  actualSHA256,
					Status:          "upload_rejected",
					Error:           fmt.Sprintf("刷写跳转页报错：%s", errReason),
				}
			}
			redirectFollowed = true
			flashRespHTML = redirHTML
		}
	}

	// Step 5c: Real Cudy TR3600 /cgi-bin/luci/admin/system/reboot?upgrade= renders a modal whose inline JS runs:
	//   $.get('/cgi-bin/luci/admin/system/reboot/apply', { upgrade: true }, ...)
	// Without invoking that follow-up endpoint (with its query params), the router NEVER starts sysupgrade!
	followupTriggered := false
	followupPath := ""
	if !rebootDisconnected {
		if fMethod, fPath := extractCudyFollowupAJAXCall(flashRespHTML); fPath != "" {
			followupPath = fPath
			fURL, fErr := resolveSameOriginURL(baseParsed, fPath, "")
			if fErr != nil {
				return OnboardFlashCudyStockResult{
					OK:              false,
					GatewayIP:       cleanIP,
					Port:            cleanPort,
					DeviceModel:     model,
					HardwareModel:   detectedHW,
					FirmwareVersion: detectedFW,
					FirmwarePath:    validFWPath,
					FirmwareSHA256:  actualSHA256,
					Status:          "error",
					Error:           fmt.Sprintf("刷写执行接口地址越界: %v", fErr),
				}
			}
			var fResp string
			var fStatus int
			var callErr error
			if fMethod == http.MethodPost {
				fResp, fStatus, callErr = cudyHTTPPostEmpty(ctx, uploadClient, fURL, sysauthCookie)
			} else {
				fResp, fStatus, callErr = cudyHTTPGetText(ctx, uploadClient, fURL, sysauthCookie)
			}
			if callErr != nil {
				if isLikelyRebootDisconnect(callErr) {
					followupTriggered = true
					rebootDisconnected = true
				} else {
					return OnboardFlashCudyStockResult{
						OK:              false,
						GatewayIP:       cleanIP,
						Port:            cleanPort,
						DeviceModel:     model,
						HardwareModel:   detectedHW,
						FirmwareVersion: detectedFW,
						FirmwarePath:    validFWPath,
						FirmwareSHA256:  actualSHA256,
						Status:          "flash_not_started",
						Error:           fmt.Sprintf("调用最终刷写触发接口 %s 失败: %v", fPath, callErr),
					}
				}
			} else if fStatus == http.StatusOK || fStatus == http.StatusFound || fStatus == http.StatusNoContent {
				followupTriggered = true
				if strings.TrimSpace(fResp) != "" {
					flashRespHTML = flashRespHTML + "\n" + fResp
				}
			} else {
				return OnboardFlashCudyStockResult{
					OK:              false,
					GatewayIP:       cleanIP,
					Port:            cleanPort,
					DeviceModel:     model,
					HardwareModel:   detectedHW,
					FirmwareVersion: detectedFW,
					FirmwarePath:    validFWPath,
					FirmwareSHA256:  actualSHA256,
					Status:          "flash_not_started",
					Error:           fmt.Sprintf("调用最终刷写触发接口 %s 返回异常 HTTP %d", fPath, fStatus),
				}
			}
		}
	}

	// Positive verification gate: never claim flashing_started=true on an arbitrary HTTP 200!
	started, startEvidence := cudyConfirmFlashStarted(resolvedRedirectPath, redirectFollowed, rebootDisconnected, followupTriggered, followupPath, flashRespHTML)
	if !started {
		errMsg := "二次确认请求已发送，但未检测到刷写/重启启动确认锚点，路由器可能未开始刷写（已拒绝假报成功）"
		if startEvidence != "" {
			errMsg += "：" + startEvidence
		}
		if snippet := cudyResponseSnippet(flashRespHTML, 200); snippet != "" {
			errMsg += " | 响应摘要: " + snippet
		}
		return OnboardFlashCudyStockResult{
			OK:              false,
			GatewayIP:       cleanIP,
			Port:            cleanPort,
			DeviceModel:     model,
			HardwareModel:   detectedHW,
			FirmwareVersion: detectedFW,
			FirmwarePath:    validFWPath,
			FirmwareSHA256:  actualSHA256,
			FirstTimeSetup:  isFirstTimeSetup,
			FlashingStarted: false,
			Status:          "flash_not_started",
			Error:           errMsg,
		}
	}

	if usedCachedPw {
		ClearCachedCudyStockPassword()
	}
	return OnboardFlashCudyStockResult{
		OK:              true,
		GatewayIP:       cleanIP,
		Port:            cleanPort,
		DeviceModel:     model,
		HardwareModel:   detectedHW,
		FirmwareVersion: detectedFW,
		FirmwarePath:    validFWPath,
		FirmwareSHA256:  actualSHA256,
		FirstTimeSetup:  isFirstTimeSetup,
		FlashingStarted: true,
		Status:          "flashing_started",
		NextStep:        "onboard_flash_watch",
		Message:         fmt.Sprintf("过渡固件已校验并触发全自动刷写（0 浏览器、0 弹窗；确认锚点：%s），路由器正在刷写并重启至纯净 OpenWrt（约 70~120 秒）；请立即调用 onboard_flash_watch(gateway_ip=\"192.168.1.1\", refresh_dhcp=true) 监听上线。", startEvidence),
	}
}

// tryCudyFirstBootAutoSetPassword attempts a single-shot, zero-browser initial password creation
// on a brand-new Cudy stock router showing the first-boot password creation page.
// Safety invariants:
//   - Strict RFC1918 + never 192.168.101.1.
//   - Single-shot ONLY: sends at most 1 POST if and only if a valid same-origin <form> with
//     recognized password input field(s) is found; NEVER retries or brute-forces.
//   - On any unrecognized form, lockout, or HTTP/verification failure, returns (false, reason)
//     so the caller gracefully falls back to the guided need_first_boot_password flow.
func tryCudyFirstBootAutoSetPassword(ctx context.Context, td *onboardToolDeps, gatewayIP string, port int, newPassword string) (bool, string) {
	cleanIP, err := validateRFC1918IP(gatewayIP)
	if err != nil {
		return false, err.Error()
	}
	if cleanIP == cudyProtectedProdGatewayIP {
		return false, "安全红线：禁止操作生产主力路由 192.168.101.1"
	}
	cleanPort, err := validateOnboardPort(port)
	if err != nil {
		return false, err.Error()
	}
	pw := newPassword
	if pw == "" {
		pw = defaultCudyStockPassword
	}
	if len(pw) < 8 || len(pw) > 64 {
		return false, "首次设密密码长度必须在 8~64 位之间"
	}

	baseURL := RouterBaseURL(cleanIP, cleanPort)
	baseParsed, err := url.Parse(baseURL)
	if err != nil {
		return false, err.Error()
	}
	client := td.newDirectLANClient(10 * time.Second)
	if jar, jErr := cookiejar.New(nil); jErr == nil {
		client.Jar = jar
	}
	client.CheckRedirect = func(_ *http.Request, _ []*http.Request) error {
		return http.ErrUseLastResponse
	}

	// Step 1: Read-only GET /cgi-bin/luci/ (follow at most 1 same-origin meta-refresh hop)
	pageURL := baseURL + cudyLuciLoginPath
	fallbackAction := cudyLuciLoginPath
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, pageURL, nil)
	if err != nil {
		return false, err.Error()
	}
	resp, err := client.Do(req)
	if err != nil {
		return false, fmt.Sprintf("读取原厂首次设密页失败: %v", err)
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, cudyMaxHTMLResponseBytes))
	resp.Body.Close()
	body := string(raw)

	if !isCudyFirstBootHTML(body) {
		if hopURL := extractMetaRefreshSameOriginURL(resp.Request, baseURL, body); hopURL != "" {
			hopReq, hErr := http.NewRequestWithContext(ctx, http.MethodGet, hopURL, nil)
			if hErr == nil {
				if hopResp, dErr := client.Do(hopReq); dErr == nil {
					hopRaw, _ := io.ReadAll(io.LimitReader(hopResp.Body, cudyMaxHTMLResponseBytes))
					hopResp.Body.Close()
					body = string(hopRaw)
					if parsedHop, pErr := url.Parse(hopURL); pErr == nil && strings.TrimSpace(parsedHop.Path) != "" {
						fallbackAction = parsedHop.RequestURI()
						pageURL = baseURL + fallbackAction
					} else {
						pageURL = hopURL
					}
				}
			}
		}
	}
	if !isCudyFirstBootHTML(body) {
		return false, "页面未处于首次未设密状态"
	}
	if cudyIsLockedOut(body) {
		return false, "原厂管理页处于防爆破锁定状态，已中止"
	}

	// Step 2: Must contain a recognizable <form> with at least one password field
	if !strings.Contains(strings.ToLower(body), "<form") {
		return false, "未识别到标准首次设密表单（已安全降级为手动设密引导）"
	}
	form := parseHTMLForm(body, fallbackAction)
	actionURL, err := resolveSameOriginURL(baseParsed, form.Action, fallbackAction)
	if err != nil {
		return false, fmt.Sprintf("首次设密表单 action 越界: %v", err)
	}

	// Locate recognized password & optional confirm fields
	primaryPwField := ""
	confirmPwField := ""
	for _, f := range form.Fields {
		if f.Disabled {
			continue
		}
		lowName := strings.ToLower(strings.TrimSpace(f.Name))
		if lowName == "" {
			continue
		}
		switch lowName {
		case "luci_password", "luci_password_create", "password", "new_password":
			if primaryPwField == "" {
				primaryPwField = f.Name
			}
		case "luci_password_confirm", "confirm_password", "password_confirm", "password2", "luci_password2":
			if confirmPwField == "" {
				confirmPwField = f.Name
			}
		}
	}
	if primaryPwField == "" {
		return false, "未识别到标准首次设密密码字段（已安全降级为手动设密引导）"
	}

	hasTokenField := form.hasField("token")
	saltVal := strings.TrimSpace(form.value("salt"))

	// Fetch fresh token if available (same as sysauth.js; strictly require HTTP 200 + valid hex token format; never adopt 403 HTML!)
	// Only populate/use token when the form actually declares <input name="token"> (Cudy 2.5.19 defpasswd=='1' omits it).
	freshTokenRaw, tokStatus, tokErr := cudyHTTPPostEmpty(ctx, client, baseURL+cudyLuciGetTokenPath, "")
	freshToken := ""
	if hasTokenField {
		freshToken = strings.TrimSpace(form.value("token"))
		if tokErr == nil && tokStatus == http.StatusOK && isValidCudyToken(freshTokenRaw) {
			freshToken = strings.TrimSpace(freshTokenRaw)
		}
	}

	// Exact Cudy sysauth.js L22-29 password hashing rule:
	//   - If input[name='salt'] exists and non-empty: sha256(pw + salt)
	//   - ONLY if input[name='token'] ALSO exists in the form (and non-empty): sha256(sha256(pw + salt) + token)
	//   - Otherwise (no salt): plaintext pw
	submittedPw := pw
	if saltVal != "" {
		submittedPw = sha256HexLower(pw + saltVal)
		if hasTokenField && freshToken != "" {
			submittedPw = sha256HexLower(submittedPw + freshToken)
		}
	}

	formVals := url.Values{}
	for _, f := range form.Fields {
		if f.Name == "" || f.Disabled || f.Type == "file" || f.Type == "submit" || f.Type == "button" {
			continue
		}
		if (f.Type == "checkbox" || f.Type == "radio") && !f.Checked {
			continue
		}
		formVals.Set(f.Name, f.Value)
	}
	if csrfVal := form.value("_csrf"); csrfVal != "" {
		formVals.Set("_csrf", csrfVal)
	}
	if hasTokenField && freshToken != "" {
		formVals.Set("token", freshToken)
	}
	if saltVal != "" {
		formVals.Set("salt", saltVal)
	}
	formVals.Set("zonename", "Asia/Shanghai")
	formVals.Set("timeclock", strconv.FormatInt(time.Now().Unix(), 10))
	if form.hasField("luci_language") && formVals.Get("luci_language") == "" {
		formVals.Set("luci_language", "auto")
	}
	if formVals.Get("luci_username") == "" {
		formVals.Set("luci_username", "admin")
	}
	formVals.Set(primaryPwField, submittedPw)
	if confirmPwField != "" {
		formVals.Set(confirmPwField, submittedPw)
	}

	// Step 3: Strictly single-shot POST — NEVER retry
	postReq, err := http.NewRequestWithContext(ctx, http.MethodPost, actionURL, strings.NewReader(formVals.Encode()))
	if err != nil {
		return false, err.Error()
	}
	postReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	postReq.Header.Set("Origin", baseURL)
	postReq.Header.Set("Referer", pageURL)
	postResp, err := client.Do(postReq)
	if err != nil {
		return false, fmt.Sprintf("提交首次设密表单失败: %v", err)
	}
	postRaw, _ := io.ReadAll(io.LimitReader(postResp.Body, cudyMaxHTMLResponseBytes))
	postResp.Body.Close()
	postBody := string(postRaw)

	if postResp.StatusCode == http.StatusForbidden || postResp.StatusCode == http.StatusUnauthorized || cudyIsLockedOut(postBody) {
		errSummary := detectCudyFormError(postBody)
		if errSummary == "" {
			errSummary = cudyResponseSnippet(postBody, 120)
		}
		errSummary = redactWizardSecrets(errSummary, pw)
		if errSummary != "" {
			return false, fmt.Sprintf("首次设密表单被原厂页面拒绝（HTTP %d：%s）", postResp.StatusCode, errSummary)
		}
		return false, fmt.Sprintf("首次设密表单被原厂页面拒绝（HTTP %d）", postResp.StatusCode)
	}

	// Positive verification 1: sysauth cookie issued
	if extractCookieHeader(postResp.Cookies(), "sysauth") != "" || extractCookieHeader(postResp.Cookies(), "sysauth_http") != "" {
		return true, "已自动完成原厂首次设密（检测到 sysauth 会话）"
	}
	// Positive verification 2: same-origin redirect to /cgi-bin/luci/admin
	if loc := strings.TrimSpace(postResp.Header.Get("Location")); loc != "" && (postResp.StatusCode == http.StatusFound || postResp.StatusCode == http.StatusSeeOther) {
		if resolvedLoc, rErr := resolveSameOriginURL(baseParsed, loc, ""); rErr == nil && strings.Contains(strings.ToLower(resolvedLoc), "/cgi-bin/luci/admin") {
			return true, "已自动完成原厂首次设密（已跳转管理页）"
		}
	}
	// Positive verification 3: single read-only GET confirms first-boot screen is gone
	afterHTML, afterStatus, afterErr := cudyHTTPGetText(ctx, client, baseURL+cudyLuciLoginPath, "")
	if afterErr == nil && afterStatus == http.StatusOK && !isCudyFirstBootHTML(afterHTML) && !cudyIsLockedOut(afterHTML) {
		return true, "已自动完成原厂首次设密（已切换至标准登录页）"
	}
	return false, "提交后页面仍停留在首次设密态，已安全降级为手动设密引导"
}

func (d *onboardToolDeps) resolveIntermediateManifest(ctx context.Context, model, manifestURL string) (*OnboardFirmwareArtifactManifest, error) {
	explicitURL := strings.TrimSpace(manifestURL)
	if explicitURL == "" {
		// Prefer locally verified sidecar written by onboard_firmware_fetch (works even when offline during Stage 2)
		if sidecar, err := d.loadOnboardManifestSidecar(model); err == nil && sidecar != nil && sidecar.Intermediate != nil {
			return sidecar.Intermediate, nil
		}
		explicitURL = DefaultOnboardFirmwareManifestURL
	}
	mURL, err := validateHTTPSURL(explicitURL)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, mURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", fmt.Sprintf("%s/%s", AppNameEN, AppVersion))
	resp, err := d.getCOSClient().Do(req)
	if err != nil {
		return nil, fmt.Errorf("无法读取本地固件元数据且拉取在线清单失败（请先在联网阶段调用 onboard_firmware_fetch）: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("拉取固件清单返回 HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, onboardMaxManifestBytes))
	if err != nil {
		return nil, err
	}
	var manifest OnboardFirmwareManifest
	if err := json.Unmarshal(stripUTF8BOM(raw), &manifest); err != nil {
		return nil, fmt.Errorf("固件清单 JSON 解析失败: %w", err)
	}
	dev, ok := manifest.Devices[model]
	if !ok {
		return nil, fmt.Errorf("固件清单中未找到机型 %q", model)
	}
	if dev.Intermediate == nil {
		return nil, fmt.Errorf("机型 %q 未配置原厂过渡固件（intermediate）", model)
	}
	return dev.Intermediate, nil
}

func sha256HexLower(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func validateFirmwareBinPathInDirs(baseDirs []string, rawPath string) (string, error) {
	p := strings.TrimSpace(rawPath)
	if p == "" || strings.ContainsRune(p, 0) {
		return "", fmt.Errorf("firmware_path 不能为空")
	}
	if !strings.HasSuffix(strings.ToLower(p), ".bin") {
		return "", fmt.Errorf("firmware_path 必须为 .bin 过渡固件文件")
	}
	absTarget, err := filepath.Abs(p)
	if err != nil {
		return "", fmt.Errorf("解析固件路径失败: %w", err)
	}
	st, err := os.Stat(absTarget)
	if err != nil {
		return "", fmt.Errorf("目标过渡固件文件不存在: %w", err)
	}
	if st.IsDir() {
		return "", fmt.Errorf("firmware_path 不能是目录")
	}
	realTarget, err := filepath.EvalSymlinks(absTarget)
	if err != nil {
		return "", fmt.Errorf("解析目标文件真实路径失败: %w", err)
	}
	if !strings.HasSuffix(strings.ToLower(realTarget), ".bin") {
		return "", fmt.Errorf("firmware_path 真实目标文件必须为 .bin 过渡固件")
	}
	for _, baseDir := range baseDirs {
		b := strings.TrimSpace(baseDir)
		if b == "" {
			continue
		}
		absBase, bErr := filepath.Abs(b)
		if bErr != nil {
			continue
		}
		realBase, errBase := filepath.EvalSymlinks(absBase)
		if errBase != nil {
			realBase = absBase
		}
		if isPathWithinBaseDir(realBase, realTarget) {
			return realTarget, nil
		}
	}
	return "", fmt.Errorf("安全限制：过渡固件路径必须位于允许的固件目录内（Downloads\\CairnOS-Firmware 或内部缓存目录）")
}

func cudyHTTPGetText(ctx context.Context, client *http.Client, targetURL, cookie string) (string, int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return "", 0, err
	}
	if cookie != "" {
		req.Header.Set("Cookie", cookie)
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", 0, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, cudyMaxHTMLResponseBytes))
	if err != nil {
		return "", resp.StatusCode, err
	}
	return string(raw), resp.StatusCode, nil
}

func cudyHTTPPostEmpty(ctx context.Context, client *http.Client, targetURL, cookie string) (string, int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, nil)
	if err != nil {
		return "", 0, err
	}
	if cookie != "" {
		req.Header.Set("Cookie", cookie)
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", 0, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if err != nil {
		return "", resp.StatusCode, err
	}
	return string(raw), resp.StatusCode, nil
}

func extractCookieHeader(cookies []*http.Cookie, name string) string {
	for _, c := range cookies {
		if c != nil && strings.EqualFold(c.Name, name) && strings.TrimSpace(c.Value) != "" {
			return c.Name + "=" + c.Value
		}
	}
	return ""
}

func resolveSameOriginURL(base *url.URL, rawAction, fallbackPath string) (string, error) {
	act := strings.TrimSpace(rawAction)
	if act == "" {
		act = fallbackPath
	}
	rel, err := url.Parse(act)
	if err != nil {
		return "", err
	}
	resolved := base.ResolveReference(rel)
	if !strings.EqualFold(resolved.Scheme, base.Scheme) || !strings.EqualFold(resolved.Host, base.Host) {
		return "", fmt.Errorf("拒绝跨源跳转至 %s", resolved.String())
	}
	return resolved.String(), nil
}

var (
	cudyHWRegex          = regexp.MustCompile(`(?i)\bHW:\s*([A-Z0-9][A-Z0-9 ._-]{1,32})`)
	cudyFWRegex          = regexp.MustCompile(`(?i)\bFW:\s*([0-9A-Za-z._-]{2,64})`)
	cudyTokenFormatRe    = regexp.MustCompile(`^[0-9a-fA-F]{16,64}$`)
	cudyUpgradeHWBlockRe = regexp.MustCompile(`(?is)id\s*=\s*["']cbi-upgrade-1-hardware["'].*?<p[^>]*>([^<]+)</p>`)
	htmlFormTagRe        = regexp.MustCompile(`(?is)<form\b([^>]*)>(.*?)</form>`)
	htmlSelectBlockRe    = regexp.MustCompile(`(?is)<select\b([^>]*)>(.*?)</select>`)
	htmlOptionTagRe      = regexp.MustCompile(`(?is)<option\b([^>]*)>(.*?)</option>`)
	htmlInputTagRe       = regexp.MustCompile(`(?is)<(input|button)\b([^>]*)>`)
	htmlAttrRe           = regexp.MustCompile(`(?is)([a-zA-Z0-9_.:-]+)(?:\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s"'=<>` + "`" + `]+)))?`)
	cudyDangerOpenTagRe  = regexp.MustCompile(`(?is)<(p|div|span)\b([^>]*)>`)
	htmlTagStripRe       = regexp.MustCompile(`(?is)<[^>]+>`)
)

// isValidCudyToken verifies that a get_token response is a clean 16..64-char hex token
// (never an HTML error page, 403 body, or whitespace-polluted payload).
func isValidCudyToken(raw string) bool {
	s := strings.TrimSpace(raw)
	if s == "" || strings.ContainsAny(s, "<> \t\r\n") {
		return false
	}
	return cudyTokenFormatRe.MatchString(s)
}

func extractCudyHardwareAndFW(pageHTML string) (hw string, fw string) {
	if m := cudyHWRegex.FindStringSubmatch(pageHTML); len(m) >= 2 {
		hw = strings.TrimSpace(m[1])
	}
	if m := cudyFWRegex.FindStringSubmatch(pageHTML); len(m) >= 2 {
		fw = strings.TrimSpace(m[1])
	}
	return hw, fw
}

func extractCudyUpgradePageHardware(pageHTML string) string {
	if m := cudyUpgradeHWBlockRe.FindStringSubmatch(pageHTML); len(m) >= 2 {
		return strings.TrimSpace(html.UnescapeString(m[1]))
	}
	return ""
}

func cudyHardwareMatchesModel(deviceModel, hw, fullHTML string) bool {
	lowHW := strings.ToLower(strings.TrimSpace(hw))
	lowAll := strings.ToLower(fullHTML)
	switch deviceModel {
	case "cudy_tr3600_v1":
		if strings.Contains(lowHW, "tr3000") || (!strings.Contains(lowHW, "tr3600") && strings.Contains(lowAll, "hw: tr3000")) {
			return false
		}
		if strings.Contains(lowHW, "tr3600") {
			return true
		}
		return strings.Contains(lowAll, "<title>tr3600</title>") || strings.Contains(lowAll, "hw: tr3600")
	case "cudy_tr3000_256mb_v1":
		if strings.Contains(lowHW, "tr3600") || (!strings.Contains(lowHW, "tr3000") && strings.Contains(lowAll, "hw: tr3600")) {
			return false
		}
		if strings.Contains(lowHW, "tr3000") {
			return true
		}
		return strings.Contains(lowAll, "<title>tr3000</title>") || strings.Contains(lowAll, "hw: tr3000")
	default:
		// Generic cudy_<short> match
		short := strings.TrimPrefix(deviceModel, "cudy_")
		if idx := strings.IndexByte(short, '_'); idx > 0 {
			short = short[:idx]
		}
		return short != "" && (strings.Contains(lowHW, short) || strings.Contains(lowAll, "hw: "+short))
	}
}

func cudyIsLockedOut(pageHTML string) bool {
	low := strings.ToLower(pageHTML)
	return strings.Contains(low, `id="cbi-flock"`) || strings.Contains(low, `id='cbi-flock'`)
}

type parsedFormField struct {
	Tag      string
	Type     string
	ID       string
	Name     string
	Value    string
	Checked  bool
	Disabled bool
}

type parsedHTMLForm struct {
	Action string
	Fields []parsedFormField
}

func (f parsedHTMLForm) value(name string) string {
	val := ""
	for _, item := range f.Fields {
		if !item.Disabled && item.Name == name {
			val = item.Value
		}
	}
	return val
}

func (f parsedHTMLForm) hasField(name string) bool {
	for _, item := range f.Fields {
		if !item.Disabled && item.Name == name {
			return true
		}
	}
	return false
}

func parseHTMLAttrs(raw string) map[string]string {
	attrs := make(map[string]string)
	for _, m := range htmlAttrRe.FindAllStringSubmatch(raw, -1) {
		k := strings.ToLower(strings.TrimSpace(m[1]))
		if k == "" {
			continue
		}
		v := m[2]
		if v == "" && m[3] != "" {
			v = m[3]
		} else if v == "" && m[4] != "" {
			v = m[4]
		}
		attrs[k] = html.UnescapeString(v)
	}
	return attrs
}

func parseHTMLFormFields(body string) []parsedFormField {
	var fields []parsedFormField
	for _, m := range htmlInputTagRe.FindAllStringSubmatch(body, -1) {
		tag := strings.ToLower(m[1])
		attrs := parseHTMLAttrs(m[2])
		_, hasChecked := attrs["checked"]
		_, hasDisabled := attrs["disabled"]
		typ := strings.ToLower(strings.TrimSpace(attrs["type"]))
		if tag == "button" && typ == "" {
			typ = "submit"
		}
		if tag == "input" && typ == "" {
			typ = "text"
		}
		fields = append(fields, parsedFormField{
			Tag:      tag,
			Type:     typ,
			ID:       strings.TrimSpace(attrs["id"]),
			Name:     strings.TrimSpace(attrs["name"]),
			Value:    attrs["value"],
			Checked:  hasChecked,
			Disabled: hasDisabled,
		})
	}
	for _, sm := range htmlSelectBlockRe.FindAllStringSubmatch(body, -1) {
		attrs := parseHTMLAttrs(sm[1])
		_, hasDisabled := attrs["disabled"]
		selectedVal := ""
		firstEnabledVal := ""
		hasFirstEnabled := false
		hasSelected := false
		for _, om := range htmlOptionTagRe.FindAllStringSubmatch(sm[2], -1) {
			oAttrs := parseHTMLAttrs(om[1])
			if _, optDisabled := oAttrs["disabled"]; optDisabled {
				continue
			}
			val, hasValAttr := oAttrs["value"]
			if !hasValAttr {
				val = strings.TrimSpace(html.UnescapeString(htmlTagStripRe.ReplaceAllString(om[2], "")))
			}
			if !hasFirstEnabled {
				firstEnabledVal = val
				hasFirstEnabled = true
			}
			if _, isSel := oAttrs["selected"]; isSel && !hasSelected {
				selectedVal = val
				hasSelected = true
			}
		}
		if !hasSelected {
			selectedVal = firstEnabledVal
		}
		fields = append(fields, parsedFormField{
			Tag:      "select",
			Type:     "select",
			ID:       strings.TrimSpace(attrs["id"]),
			Name:     strings.TrimSpace(attrs["name"]),
			Value:    selectedVal,
			Disabled: hasDisabled,
		})
	}
	return fields
}

func scoreParsedHTMLForm(f parsedHTMLForm, defaultAction string) int {
	score := 0
	for _, field := range f.Fields {
		if field.Disabled {
			continue
		}
		lowName := strings.ToLower(field.Name)
		lowID := strings.ToLower(field.ID)
		if field.Type == "password" || strings.Contains(lowName, "password") || strings.Contains(lowID, "password") {
			score += 100
		}
		if field.Type == "file" || strings.Contains(lowName, "upgrade") {
			score += 50
		}
		if lowName == "_csrf" || lowName == "token" || lowName == "cbi.submit" {
			score += 15
		}
	}
	act := strings.TrimSpace(f.Action)
	def := strings.TrimSpace(defaultAction)
	if act != "" && def != "" {
		if strings.EqualFold(act, def) {
			score += 30
		} else if strings.Contains(strings.ToLower(act), strings.ToLower(def)) {
			score += 15
		}
	}
	return score
}

func parseHTMLForm(pageHTML, defaultAction string) parsedHTMLForm {
	allForms := htmlFormTagRe.FindAllStringSubmatch(pageHTML, -1)
	if len(allForms) == 0 {
		return parsedHTMLForm{
			Action: defaultAction,
			Fields: parseHTMLFormFields(pageHTML),
		}
	}
	best := parsedHTMLForm{Action: defaultAction}
	bestScore := -1
	for _, m := range allForms {
		formAttrs := parseHTMLAttrs(m[1])
		cand := parsedHTMLForm{
			Action: defaultAction,
			Fields: parseHTMLFormFields(m[2]),
		}
		if act := strings.TrimSpace(formAttrs["action"]); act != "" {
			cand.Action = act
		}
		sc := scoreParsedHTMLForm(cand, defaultAction)
		if sc > bestScore {
			bestScore = sc
			best = cand
		}
	}
	return best
}

func cudyResponseSnippet(raw string, maxRunes int) string {
	s := strings.TrimSpace(html.UnescapeString(htmlTagStripRe.ReplaceAllString(raw, " ")))
	s = strings.Join(strings.Fields(s), " ")
	if s == "" {
		s = strings.Join(strings.Fields(strings.TrimSpace(raw)), " ")
	}
	r := []rune(s)
	if len(r) > maxRunes {
		return string(r[:maxRunes]) + "..."
	}
	return s
}

func cudyUploadFirmwareMultipart(ctx context.Context, client *http.Client, targetURL, cookie, fileFieldID, firmwarePath string, formFields []parsedFormField) (string, int, error) {
	f, err := os.Open(firmwarePath)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()

	fi, err := f.Stat()
	if err != nil {
		return "", 0, err
	}
	fwSize := fi.Size()

	// Build multipart prefix + file + suffix with a shared boundary and explicit Content-Length.
	// Cudy stock uhttpd rejects Transfer-Encoding: chunked uploads (closing the connection immediately),
	// so we stream directly via io.MultiReader without io.Pipe() and without copying the firmware into RAM.
	var prefixBuf bytes.Buffer
	prefixWriter := multipart.NewWriter(&prefixBuf)
	boundary := prefixWriter.Boundary()
	contentType := prefixWriter.FormDataContentType()

	// Per cbi.js L702-731:
	// 1. <fileFieldID>.upload = "true"
	// 2. <fileFieldID> = <file>
	// 3. All other named inputs except <fileFieldID> and cbi.apply
	if err := prefixWriter.WriteField(fileFieldID+".upload", "true"); err != nil {
		return "", 0, err
	}
	if _, err := prefixWriter.CreateFormFile(fileFieldID, filepath.Base(firmwarePath)); err != nil {
		return "", 0, err
	}

	var suffixBuf bytes.Buffer
	suffixWriter := multipart.NewWriter(&suffixBuf)
	if err := suffixWriter.SetBoundary(boundary); err != nil {
		return "", 0, err
	}
	seen := map[string]bool{
		fileFieldID:             true,
		fileFieldID + ".upload": true,
		"cbi.apply":             true,
	}
	wroteExtra := false
	for _, field := range formFields {
		if field.Name == "" || field.Disabled || field.Type == "file" || field.ID == fileFieldID || seen[field.Name] {
			continue
		}
		if (field.Type == "checkbox" || field.Type == "radio") && !field.Checked {
			continue
		}
		val := field.Value
		if field.Name == "timeclock" && val == "" {
			val = strconv.FormatInt(time.Now().Unix(), 10)
		}
		if !wroteExtra {
			// Terminate the preceding file part body before the next boundary header.
			suffixBuf.WriteString("\r\n")
			wroteExtra = true
		}
		if err := suffixWriter.WriteField(field.Name, val); err != nil {
			return "", 0, err
		}
		seen[field.Name] = true
	}
	if err := suffixWriter.Close(); err != nil {
		return "", 0, err
	}

	bodyReader := io.MultiReader(
		bytes.NewReader(prefixBuf.Bytes()),
		io.LimitReader(f, fwSize),
		bytes.NewReader(suffixBuf.Bytes()),
	)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bodyReader)
	if err != nil {
		return "", 0, err
	}
	req.ContentLength = int64(prefixBuf.Len()) + fwSize + int64(suffixBuf.Len())
	req.Header.Set("Content-Type", contentType)
	if cookie != "" {
		req.Header.Set("Cookie", cookie)
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", 0, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, cudyMaxHTMLResponseBytes))
	if err != nil {
		return "", resp.StatusCode, err
	}
	return string(raw), resp.StatusCode, nil
}

type kvField struct {
	Name  string
	Value string
}

func buildCudyConfirmFields(form parsedHTMLForm) []kvField {
	var out []kvField
	seen := make(map[string]bool)
	hasTimeclock := false
	var submitCandidate *parsedFormField

	for i := range form.Fields {
		f := form.Fields[i]
		if f.Name == "" || f.Disabled || f.Type == "file" {
			continue
		}
		if f.Type == "submit" || f.Type == "button" {
			if f.Name == "cbid.upgrade.1.proceed" || f.Name == "cbi.apply" {
				cp := f
				submitCandidate = &cp
			} else if submitCandidate == nil && f.Type == "submit" {
				cp := f
				submitCandidate = &cp
			}
			continue
		}
		if (f.Type == "checkbox" || f.Type == "radio") && !f.Checked {
			continue
		}
		val := f.Value
		if f.Name == "timeclock" {
			val = strconv.FormatInt(time.Now().Unix(), 10)
			hasTimeclock = true
		}
		out = append(out, kvField{Name: f.Name, Value: val})
		seen[f.Name] = true
	}

	if submitCandidate == nil && !seen["cbi.apply"] {
		// Require an explicit submit trigger (e.g. cbi.apply or <button/input type="submit">)
		// so re-rendered initial upload forms without a confirmation button never trigger a blind POST.
		return nil
	}
	if submitCandidate != nil && !seen[submitCandidate.Name] {
		val := submitCandidate.Value
		if val == "" {
			val = "1"
		}
		out = append(out, kvField{Name: submitCandidate.Name, Value: val})
		seen[submitCandidate.Name] = true
	}
	if !hasTimeclock && len(out) > 0 {
		out = append(out, kvField{Name: "timeclock", Value: strconv.FormatInt(time.Now().Unix(), 10)})
	}
	return out
}

func cudySubmitMultipartFields(ctx context.Context, client *http.Client, targetURL, cookie string, fields []kvField) (string, int, string, error) {
	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)
	for _, f := range fields {
		if err := writer.WriteField(f.Name, f.Value); err != nil {
			return "", 0, "", err
		}
	}
	if err := writer.Close(); err != nil {
		return "", 0, "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, &buf)
	if err != nil {
		return "", 0, "", err
	}
	req.Header.Set("Content-Type", writer.FormDataContentType())
	if cookie != "" {
		req.Header.Set("Cookie", cookie)
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", 0, "", err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, cudyMaxHTMLResponseBytes))
	if err != nil {
		return "", resp.StatusCode, resp.Header.Get("Location"), err
	}
	return string(raw), resp.StatusCode, resp.Header.Get("Location"), nil
}

var (
	cudyAJAXPostRe = regexp.MustCompile(`(?is)(?:\$\.post|XHR\.post)\s*\(\s*['"](/cgi-bin/luci/[^'"\s]+)['"](?:\s*,\s*\{([^}]*)\})?`)
	cudyAJAXGetRe  = regexp.MustCompile(`(?is)(?:\$\.get|XHR\.get)\s*\(\s*['"](/cgi-bin/luci/[^'"\s]+)['"](?:\s*,\s*\{([^}]*)\})?`)
	cudyAJAXObjRe  = regexp.MustCompile(`(?is)url\s*:\s*['"](/cgi-bin/luci/[^'"\s]+)['"]`)
	cudyJSKVRe     = regexp.MustCompile(`(?is)([a-zA-Z0-9_.-]+)\s*:\s*(?:'([^']*)'|"([^"]*)"|(true|false|[0-9]+))`)
)

func cudyIsFlashRedirectPath(p string) bool {
	low := strings.ToLower(strings.TrimSpace(p))
	return strings.Contains(low, "reboot") || strings.Contains(low, "upgrade") || strings.Contains(low, "flash") || strings.Contains(low, "sysupgrade")
}

func isLikelyRebootDisconnect(err error) bool {
	if err == nil {
		return false
	}
	low := strings.ToLower(err.Error())
	return strings.Contains(low, "eof") ||
		strings.Contains(low, "connection reset") ||
		strings.Contains(low, "forcibly closed") ||
		strings.Contains(low, "broken pipe") ||
		strings.Contains(low, "connection aborted")
}

func appendJSObjectParamsToPath(rawPath, jsObjBody string) string {
	obj := strings.TrimSpace(jsObjBody)
	if obj == "" {
		return rawPath
	}
	u, err := url.Parse(rawPath)
	if err != nil {
		return rawPath
	}
	q := u.Query()
	for _, m := range cudyJSKVRe.FindAllStringSubmatch(obj, -1) {
		k := strings.TrimSpace(m[1])
		v := m[2]
		if v == "" && m[3] != "" {
			v = m[3]
		} else if v == "" && m[4] != "" {
			v = m[4]
		}
		if k != "" {
			q.Set(k, v)
		}
	}
	u.RawQuery = q.Encode()
	return u.String()
}

func extractCudyFollowupAJAXCall(pageHTML string) (method string, path string) {
	isActionEndpoint := func(p string) bool {
		low := strings.ToLower(p)
		if !strings.HasPrefix(low, "/cgi-bin/luci/admin/system/") {
			return false
		}
		// Exclude passive polling / status / logout endpoints
		for _, skip := range []string{"logout", "status", "check", "ping", "get_token", "version"} {
			if strings.Contains(low, skip) {
				return false
			}
		}
		return strings.Contains(low, "reboot/apply") ||
			strings.Contains(low, "reboot/call") ||
			strings.Contains(low, "do_upgrade") ||
			strings.Contains(low, "sysupgrade") ||
			strings.Contains(low, "upgrade/call") ||
			strings.Contains(low, "upgrade/apply") ||
			strings.Contains(low, "do_reboot") ||
			strings.Contains(low, "flash")
	}
	for _, m := range cudyAJAXGetRe.FindAllStringSubmatch(pageHTML, -1) {
		if isActionEndpoint(m[1]) {
			return http.MethodGet, appendJSObjectParamsToPath(m[1], m[2])
		}
	}
	for _, m := range cudyAJAXPostRe.FindAllStringSubmatch(pageHTML, -1) {
		if isActionEndpoint(m[1]) {
			return http.MethodPost, appendJSObjectParamsToPath(m[1], m[2])
		}
	}
	for _, m := range cudyAJAXObjRe.FindAllStringSubmatch(pageHTML, -1) {
		if isActionEndpoint(m[1]) {
			return http.MethodPost, m[1]
		}
	}
	return "", ""
}

func cudyConfirmFlashStarted(redirectPath string, redirectFollowed, rebootDisconnected, followupTriggered bool, followupPath, respHTML string) (bool, string) {
	low := strings.ToLower(respHTML)
	// Hard reject if router echoed back the initial file-upload form or confirmation button
	if strings.Contains(low, `type="file"`) || strings.Contains(low, `type='file'`) || strings.Contains(low, `cbid.upgrade.1.firmware`) {
		return false, "路由器回退到了固件上传表单"
	}
	if strings.Contains(low, `cbid.upgrade.1.proceed`) {
		return false, "路由器仍停留在二次确认页（Proceed 表单未推进）"
	}
	// If the page contains a reboot/apply JS trigger that failed to fire, never report success
	if strings.Contains(low, "reboot/apply") && !followupTriggered && !rebootDisconnected {
		return false, "检测到 reboot/apply 触发脚本但未能执行"
	}
	if rebootDisconnected {
		if followupPath != "" {
			return true, fmt.Sprintf("触发 %s 后路由器已断连进入刷写重启", followupPath)
		}
		if redirectPath != "" {
			return true, fmt.Sprintf("跟随 %s 后路由器已断连进入刷写重启", redirectPath)
		}
		return true, "触发刷写后路由器已断连进入重启"
	}
	if followupTriggered {
		return true, fmt.Sprintf("已触发最终刷写接口 %s", followupPath)
	}
	if redirectFollowed && cudyIsFlashRedirectPath(redirectPath) {
		return true, fmt.Sprintf("已跟随 302 跳转至 %s", redirectPath)
	}
	for _, anchor := range []string{
		"upgrading",
		"flashing",
		"rebooting",
		"do not power off",
		"don't power off",
		"system is rebooting",
		"sysupgrade",
		"modal-label-reboot",
		"cbi-modal-reboot",
	} {
		if strings.Contains(low, anchor) {
			return true, fmt.Sprintf("页面命中正向刷写锚点 %q", anchor)
		}
	}
	return false, "响应未包含 302 reboot/upgrade 跳转或刷写进度锚点"
}

func detectCudyFormError(pageHTML string) string {
	// Scan every <p>, <div>, <span> opening tag independently so outer containers like
	// <div class="form-group"> never swallow inner <p class="text-danger"> elements.
	// Also build a visible-only copy (with hidden elements stripped) for fallback keyword checks.
	var hiddenSpans [][2]int
	matches := cudyDangerOpenTagRe.FindAllStringSubmatchIndex(pageHTML, -1)
	for _, idx := range matches {
		tagName := strings.ToLower(pageHTML[idx[2]:idx[3]])
		attrs := parseHTMLAttrs(pageHTML[idx[4]:idx[5]])
		cls := " " + strings.ToLower(attrs["class"]) + " "
		closeEnd := findMatchingCloseTagEnd(pageHTML, idx[1], tagName)
		if closeEnd < 0 {
			continue
		}
		if strings.Contains(cls, " hidden ") {
			hiddenSpans = append(hiddenSpans, [2]int{idx[0], closeEnd})
			continue
		}
		// Only treat alert-danger and visible text-danger as errors (never alert-warning,
		// which LuCI uses for normal "Do not power off" flashing notices).
		if strings.Contains(cls, " alert-danger ") || strings.Contains(cls, " text-danger ") {
			closeTagLen := len("</" + tagName + ">")
			innerEnd := closeEnd - closeTagLen
			if innerEnd < idx[1] {
				innerEnd = idx[1]
			}
			txt := strings.TrimSpace(html.UnescapeString(htmlTagStripRe.ReplaceAllString(pageHTML[idx[1]:innerEnd], " ")))
			txt = strings.Join(strings.Fields(txt), " ")
			if txt != "" {
				return txt
			}
		}
	}

	// Strip all hidden <p>/<div>/<span> blocks before fallback keyword matching
	visibleHTML := stripSpans(pageHTML, hiddenSpans)
	low := strings.ToLower(visibleHTML)
	for _, kw := range []string{"image check failed", "verification failed", "unsupported image", "invalid firmware", "file is invalid"} {
		if strings.Contains(low, kw) {
			return kw
		}
	}
	return ""
}

func findMatchingCloseTagEnd(s string, contentStart int, tagName string) int {
	low := strings.ToLower(s[contentStart:])
	openPrefix := "<" + tagName
	closeTok := "</" + tagName + ">"
	depth := 1
	pos := 0
	for pos < len(low) {
		nextOpen := strings.Index(low[pos:], openPrefix)
		nextClose := strings.Index(low[pos:], closeTok)
		if nextClose < 0 {
			return -1
		}
		if nextOpen >= 0 && nextOpen < nextClose {
			// Verify tag boundary after "<tagName"
			afterIdx := pos + nextOpen + len(openPrefix)
			if afterIdx < len(low) {
				ch := low[afterIdx]
				if ch == '>' || ch == ' ' || ch == '\t' || ch == '\r' || ch == '\n' || ch == '/' {
					depth++
				}
			}
			pos += nextOpen + len(openPrefix)
			continue
		}
		depth--
		pos += nextClose + len(closeTok)
		if depth == 0 {
			return contentStart + pos
		}
	}
	return -1
}

func stripSpans(s string, spans [][2]int) string {
	if len(spans) == 0 {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	cursor := 0
	for _, sp := range spans {
		if sp[0] < cursor {
			if sp[1] > cursor {
				cursor = sp[1]
			}
			continue
		}
		if sp[0] > len(s) {
			break
		}
		b.WriteString(s[cursor:sp[0]])
		cursor = sp[1]
		if cursor > len(s) {
			cursor = len(s)
		}
	}
	if cursor < len(s) {
		b.WriteString(s[cursor:])
	}
	return b.String()
}
