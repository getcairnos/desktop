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
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

const (
	DefaultExtensionCOSManifestURL    = "https://cairn-test-1251061640.cos.ap-guangzhou.myqcloud.com/extension/latest.json"
	DefaultExtensionCOSZipBaseURL     = "https://cairn-test-1251061640.cos.ap-guangzhou.myqcloud.com/extension/"
	DefaultExtensionGitHubManifestURL = "https://raw.githubusercontent.com/getcairnos/extension/main/latest.json"
	DefaultExtensionPureSubdir        = "extension-pure"
	maxExtensionManifestBytes         = 512 * 1024       // 512 KiB
	maxExtensionZipBytes              = 32 * 1024 * 1024 // 32 MiB
	maxExtensionExtractedBytes        = 64 * 1024 * 1024 // 64 MiB
	maxExtensionZipFiles              = 512
)

// ExtensionReleaseManifest mirrors getcairnos/extension/main/latest.json.
type ExtensionReleaseManifest struct {
	Version        string `json:"version"`
	MinCoreVersion string `json:"min_core_version,omitempty"`
	DownloadURL    string `json:"download_url"`
	SHA256      string `json:"sha256"`
	SizeBytes   int64  `json:"size_bytes,omitempty"`
	UpdatedAt   string `json:"updated_at,omitempty"`
	ReleaseURL  string `json:"release_url,omitempty"`
	Notes       string `json:"notes,omitempty"`
}

// VaultExtensionDetectResult is the read-only detection result for Cairn Browser Assistant inside a vault Chrome Profile.
type VaultExtensionDetectResult struct {
	Installed   bool   `json:"installed"`
	Version     string `json:"version,omitempty"`
	ExtensionID string `json:"extension_id,omitempty"`
	Source      string `json:"source,omitempty"` // "preferences" | "extensions_dir" | "none"
}

// VaultPrepareExtensionResult is returned by POST /api/vaults/prepare-extension.
type VaultPrepareExtensionResult struct {
	OK                 bool   `json:"ok"`
	Version            string `json:"version,omitempty"`
	SHA256             string `json:"sha256,omitempty"`
	Source             string `json:"source,omitempty"` // "cos" | "github_mirror" | "github" | "custom"
	ExtractDir         string `json:"extract_dir,omitempty"`
	ExtensionsPageURL  string `json:"extensions_page_url,omitempty"`
	RevealedInExplorer bool   `json:"revealed_in_explorer,omitempty"`
	Message            string `json:"message,omitempty"`
	Error              string `json:"error,omitempty"`
}

// VaultQuickTZSummary is a lightweight, non-blocking timezone status summary used by tray Tooltip & UI.
type VaultQuickTZSummary struct {
	VaultRunning bool   `json:"vault_running"`
	TZSwitched   bool   `json:"tz_switched"`
	ActiveIANA   string `json:"active_iana,omitempty"`
	ActiveWinTZ  string `json:"active_win_tz,omitempty"`
	DisplayLabel string `json:"display_label"`
}

// FormatFriendlyTimezoneLabel renders a user-friendly timezone badge label such as:
// "北京时间 (Asia/Shanghai)" or "America/Chicago".
func FormatFriendlyTimezoneLabel(iana, winTZ string) string {
	iana = strings.TrimSpace(iana)
	winTZ = strings.TrimSpace(winTZ)
	if iana == "" && winTZ != "" {
		if mapped, ok := MapWindowsTimezoneToIANA(winTZ); ok {
			iana = mapped
		}
	}
	switch iana {
	case "Asia/Shanghai", "Asia/Chongqing", "Asia/Harbin", "Asia/Urumqi":
		return "北京时间 (Asia/Shanghai)"
	case "Asia/Hong_Kong":
		return "香港时间 (Asia/Hong_Kong)"
	case "Asia/Taipei":
		return "台北时间 (Asia/Taipei)"
	case "Asia/Tokyo":
		return "东京时间 (Asia/Tokyo)"
	case "Asia/Singapore":
		return "新加坡时间 (Asia/Singapore)"
	}
	if iana != "" {
		return iana
	}
	if winTZ != "" {
		if strings.EqualFold(winTZ, "China Standard Time") {
			return "北京时间 (Asia/Shanghai)"
		}
		return winTZ
	}
	return "系统默认时区"
}

func isCairnExtensionNameOrPath(name, extPath string) bool {
	lowName := strings.ToLower(strings.TrimSpace(name))
	lowPath := strings.ToLower(strings.TrimSpace(extPath))
	if strings.Contains(lowName, "成蹊") || strings.Contains(lowName, "cairn") {
		return true
	}
	if strings.Contains(lowPath, "cairn-browser-assistant") ||
		strings.Contains(lowPath, DefaultExtensionPureSubdir) ||
		strings.Contains(lowPath, "cairn-extension") {
		return true
	}
	return false
}

// DetectVaultExtensionInstalled performs a strict read-only scan of the vault's isolated Chrome Profile
// (Default/Preferences and Default/Extensions) to determine whether Cairn Browser Assistant is installed.
// Never writes to or injects into Chrome files or binaries.
func DetectVaultExtensionInstalled(profileDir string) VaultExtensionDetectResult {
	cleanDir := filepath.Clean(strings.TrimSpace(profileDir))
	if cleanDir == "" || cleanDir == "." {
		return VaultExtensionDetectResult{Installed: false, Source: "none"}
	}
	defaultDir := filepath.Join(cleanDir, "Default")

	// 1. Read-only scan of Default/Preferences -> extensions.settings
	disabledIDs := make(map[string]bool)
	prefPath := filepath.Join(defaultDir, "Preferences")
	if raw, err := os.ReadFile(prefPath); err == nil && len(raw) > 0 && len(raw) <= 8*1024*1024 {
		var prefs map[string]any
		if err := json.Unmarshal(raw, &prefs); err == nil {
			if extObj, ok := prefs["extensions"].(map[string]any); ok {
				if settings, ok := extObj["settings"].(map[string]any); ok {
					for extID, itemAny := range settings {
						item, ok := itemAny.(map[string]any)
						if !ok || item == nil {
							continue
						}
						// Skip explicitly disabled/uninstalled entries when state is present and 0,
						// and remember ID so Default/Extensions fallback won't misreport it as installed.
						if stVal, hasState := item["state"].(float64); hasState && int(stVal) == 0 {
							disabledIDs[strings.TrimSpace(extID)] = true
							continue
						}
						extPath, _ := item["path"].(string)
						manifestName := ""
						manifestVer := ""
						if mf, ok := item["manifest"].(map[string]any); ok && mf != nil {
							manifestName, _ = mf["name"].(string)
							manifestVer, _ = mf["version"].(string)
						}
						if isCairnExtensionNameOrPath(manifestName, extPath) {
							return VaultExtensionDetectResult{
								Installed:   true,
								Version:     strings.TrimSpace(manifestVer),
								ExtensionID: strings.TrimSpace(extID),
								Source:      "preferences",
							}
						}
					}
				}
			}
		}
	}

	// 2. Read-only fallback scan of Default/Extensions/<id>/<version>/manifest.json
	extDir := filepath.Join(defaultDir, "Extensions")
	idEntries, err := os.ReadDir(extDir)
	if err == nil {
		for _, idEnt := range idEntries {
			if !idEnt.IsDir() || disabledIDs[strings.TrimSpace(idEnt.Name())] {
				continue
			}
			verEntries, err := os.ReadDir(filepath.Join(extDir, idEnt.Name()))
			if err != nil {
				continue
			}
			for _, verEnt := range verEntries {
				if !verEnt.IsDir() {
					continue
				}
				mfPath := filepath.Join(extDir, idEnt.Name(), verEnt.Name(), "manifest.json")
				raw, err := os.ReadFile(mfPath)
				if err != nil || len(raw) == 0 || len(raw) > 512*1024 {
					continue
				}
				var mf struct {
					Name    string `json:"name"`
					Version string `json:"version"`
				}
				if err := json.Unmarshal(raw, &mf); err == nil {
					if isCairnExtensionNameOrPath(mf.Name, mfPath) {
						return VaultExtensionDetectResult{
							Installed:   true,
							Version:     strings.TrimSpace(mf.Version),
							ExtensionID: strings.TrimSpace(idEnt.Name()),
							Source:      "extensions_dir",
						}
					}
				}
			}
		}
	}

	return VaultExtensionDetectResult{Installed: false, Source: "none"}
}

// InspectPreparedPureExtensionDir checks whether the local pure-white extension directory
// already contains a valid unpacked Chrome extension (manifest.json).
func InspectPreparedPureExtensionDir(dir string) (bool, string) {
	cleanDir := filepath.Clean(strings.TrimSpace(dir))
	if cleanDir == "" || cleanDir == "." {
		return false, ""
	}
	raw, err := os.ReadFile(filepath.Join(cleanDir, "manifest.json"))
	if err != nil || len(raw) == 0 || len(raw) > 512*1024 {
		return false, ""
	}
	var mf struct {
		Name    string `json:"name"`
		Version string `json:"version"`
	}
	if err := json.Unmarshal(raw, &mf); err != nil {
		return false, ""
	}
	return true, strings.TrimSpace(mf.Version)
}

func isAllowedExtensionDownloadURL(raw string, allowHTTPForTest bool) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return fmt.Errorf("无效的扩展下载地址: %q", raw)
	}
	if u.User != nil {
		return errors.New("拒绝包含认证信息的扩展下载地址")
	}
	scheme := strings.ToLower(strings.TrimSpace(u.Scheme))
	if scheme == "https" {
		return nil
	}
	if allowHTTPForTest && scheme == "http" && isLoopbackRemoteAddr(u.Host) {
		return nil
	}
	return fmt.Errorf("仅允许通过 HTTPS 下载官方纯白扩展包，已拒绝 %q", u.Scheme)
}

func isValidHexSHA256(s string) bool {
	s = strings.TrimSpace(s)
	if len(s) != 64 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

// safeExtractExtensionZip extracts a verified extension .zip into targetDir safely:
// - Strict Zip Slip check (no .., no absolute path, no symlink)
// - Bounded file count and total extracted bytes
// - If archive contains a single top-level directory holding manifest.json, hoists it so targetDir/manifest.json exists directly.
func safeExtractExtensionZip(zipPath, targetDir string) error {
	cleanTarget := filepath.Clean(strings.TrimSpace(targetDir))
	if cleanTarget == "" || cleanTarget == "." || cleanTarget == string(filepath.Separator) {
		return errors.New("目标纯白扩展目录无效")
	}
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return fmt.Errorf("打开扩展压缩包失败: %w", err)
	}
	defer zr.Close()

	if len(zr.File) == 0 {
		return errors.New("扩展压缩包为空")
	}
	if len(zr.File) > maxExtensionZipFiles {
		return fmt.Errorf("扩展压缩包文件数量超限（%d > %d）", len(zr.File), maxExtensionZipFiles)
	}

	parentDir := filepath.Dir(cleanTarget)
	if err := os.MkdirAll(parentDir, 0o755); err != nil {
		return fmt.Errorf("创建父目录失败: %w", err)
	}
	stageDir, err := os.MkdirTemp(parentDir, "extension-pure-stage-*")
	if err != nil {
		return fmt.Errorf("创建临时解压目录失败: %w", err)
	}
	defer os.RemoveAll(stageDir)

	var totalWritten int64
	for _, f := range zr.File {
		// Reject symlinks to prevent symlink escape attacks.
		if f.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("安全拦截：扩展压缩包包含非法符号链接 %q", f.Name)
		}
		cleanEntry := filepath.Clean(filepath.FromSlash(strings.TrimSpace(f.Name)))
		if cleanEntry == "" || cleanEntry == "." || filepath.IsAbs(cleanEntry) ||
			cleanEntry == ".." || strings.HasPrefix(cleanEntry, ".."+string(filepath.Separator)) ||
			strings.Contains(cleanEntry, ":") {
			return fmt.Errorf("安全拦截：扩展压缩包包含越界路径 %q", f.Name)
		}
		destPath := filepath.Join(stageDir, cleanEntry)
		rel, err := filepath.Rel(stageDir, destPath)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
			return fmt.Errorf("安全拦截：解压路径越界 %q", f.Name)
		}

		if f.FileInfo().IsDir() {
			if err := os.MkdirAll(destPath, 0o755); err != nil {
				return err
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(destPath), 0o755); err != nil {
			return err
		}
		rc, err := f.Open()
		if err != nil {
			return err
		}
		out, err := os.OpenFile(destPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
		if err != nil {
			_ = rc.Close()
			return err
		}
		limit := maxExtensionExtractedBytes - totalWritten + 1
		n, copyErr := io.Copy(out, io.LimitReader(rc, limit))
		closeOutErr := out.Close()
		_ = rc.Close()
		if copyErr != nil {
			return copyErr
		}
		if closeOutErr != nil {
			return closeOutErr
		}
		totalWritten += n
		if totalWritten > maxExtensionExtractedBytes {
			return errors.New("安全拦截：扩展解压总大小超过上限（64 MiB）")
		}
	}

	// Locate manifest.json either at stageDir root or in a single top-level subdirectory.
	sourceRoot := stageDir
	if !fileExists(filepath.Join(stageDir, "manifest.json")) {
		entries, err := os.ReadDir(stageDir)
		if err == nil && len(entries) == 1 && entries[0].IsDir() {
			cand := filepath.Join(stageDir, entries[0].Name())
			if fileExists(filepath.Join(cand, "manifest.json")) {
				sourceRoot = cand
			}
		}
	}
	if !fileExists(filepath.Join(sourceRoot, "manifest.json")) {
		return errors.New("扩展压缩包缺少有效的 manifest.json")
	}

	// Replace targetDir cleanly using a sibling backup so failure leaves previous copy intact.
	backupDir := cleanTarget + ".bak"
	_ = os.RemoveAll(backupDir)
	hadOld := false
	if _, err := os.Stat(cleanTarget); err == nil {
		if err := os.Rename(cleanTarget, backupDir); err != nil {
			return fmt.Errorf("替换旧扩展目录失败: %w", err)
		}
		hadOld = true
	}
	if err := os.Rename(sourceRoot, cleanTarget); err != nil {
		if hadOld {
			_ = os.Rename(backupDir, cleanTarget)
		}
		return fmt.Errorf("落盘纯白扩展目录失败: %w", err)
	}
	if hadOld {
		_ = os.RemoveAll(backupDir)
	}
	return nil
}

// VaultExtensionPrepConfig holds testable URL/client overrides for PreparePureBrowserExtension.
type VaultExtensionPrepConfig struct {
	TargetDir           string
	ManifestURLs        []string
	COSZipBaseURL       string
	GitHubMirrorPrefix  []string
	HTTPClient          *http.Client
	RevealInExplorerFn  func(path string) error
	AllowLoopbackHTTP   bool
}

func (vm *VaultManager) PureExtensionDir() string {
	vm.mu.RLock()
	base := filepath.Dir(vm.storePath)
	vm.mu.RUnlock()
	if strings.TrimSpace(base) == "" || base == "." {
		base = filepath.Dir(GetPairingCachePath())
	}
	return filepath.Join(base, DefaultExtensionPureSubdir)
}

func (vm *VaultManager) PreparePureBrowserExtension(ctx context.Context) VaultPrepareExtensionResult {
	cfg := VaultExtensionPrepConfig{
		TargetDir:          vm.PureExtensionDir(),
		COSZipBaseURL:      DefaultExtensionCOSZipBaseURL,
		GitHubMirrorPrefix: defaultGitHubRawMirrorPrefixes,
		RevealInExplorerFn: revealInExplorerPlatform,
	}
	if vm.extPrepCfg != nil {
		cfg = *vm.extPrepCfg
		if strings.TrimSpace(cfg.TargetDir) == "" {
			cfg.TargetDir = vm.PureExtensionDir()
		}
	}
	return PreparePureBrowserExtensionWithConfig(ctx, cfg)
}

// PreparePureBrowserExtensionWithConfig downloads the official pure-white getcairnos/extension
// release (preferring domestic Tencent COS mirror, falling back to GitHub mirrors & direct GitHub),
// verifies SHA-256 strictly, safely extracts to %LOCALAPPDATA%\CairnHelper\extension-pure\,
// and opens Explorer selecting the folder so beginners can load it in Chrome in 10 seconds.
func PreparePureBrowserExtensionWithConfig(ctx context.Context, cfg VaultExtensionPrepConfig) VaultPrepareExtensionResult {
	targetDir := filepath.Clean(strings.TrimSpace(cfg.TargetDir))
	if targetDir == "" || targetDir == "." {
		return VaultPrepareExtensionResult{OK: false, Error: "纯白扩展目标目录无效"}
	}

	manifestCandidates := cfg.ManifestURLs
	if len(manifestCandidates) == 0 {
		manifestCandidates = append(manifestCandidates, DefaultExtensionCOSManifestURL)
		mirrors := cfg.GitHubMirrorPrefix
		if len(mirrors) == 0 {
			mirrors = defaultGitHubRawMirrorPrefixes
		}
		for _, pfx := range mirrors {
			if p := strings.TrimSpace(pfx); p != "" {
				manifestCandidates = append(manifestCandidates, strings.TrimRight(p, "/")+"/"+DefaultExtensionGitHubManifestURL)
			}
		}
		manifestCandidates = append(manifestCandidates, DefaultExtensionGitHubManifestURL)
	}

	client := cfg.HTTPClient
	if client == nil {
		client = &http.Client{
			Timeout: 30 * time.Second,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				if len(via) >= 5 {
					return errors.New("重定向次数过多")
				}
				return isAllowedExtensionDownloadURL(req.URL.String(), cfg.AllowLoopbackHTTP)
			},
		}
	}

	// Step 1: Fetch official latest.json (COS first, GitHub fallback)
	var manifest ExtensionReleaseManifest
	var manifestSource string
	var lastManifestErr error
	for _, mURL := range manifestCandidates {
		if err := isAllowedExtensionDownloadURL(mURL, cfg.AllowLoopbackHTTP); err != nil {
			lastManifestErr = err
			continue
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, mURL, nil)
		if err != nil {
			lastManifestErr = err
			continue
		}
		req.Header.Set("Accept", "application/json")
		req.Header.Set("User-Agent", fmt.Sprintf("%s/%s", AppNameEN, AppVersion))
		resp, err := client.Do(req)
		if err != nil {
			lastManifestErr = err
			continue
		}
		raw, rErr := io.ReadAll(io.LimitReader(resp.Body, maxExtensionManifestBytes))
		_ = resp.Body.Close()
		if rErr != nil || resp.StatusCode != http.StatusOK {
			lastManifestErr = fmt.Errorf("HTTP %d", resp.StatusCode)
			continue
		}
		var parsed ExtensionReleaseManifest
		if err := json.Unmarshal(raw, &parsed); err != nil {
			lastManifestErr = err
			continue
		}
		parsed.Version = strings.TrimSpace(parsed.Version)
		parsed.DownloadURL = strings.TrimSpace(parsed.DownloadURL)
		parsed.SHA256 = strings.ToLower(strings.TrimSpace(parsed.SHA256))
		if parsed.Version == "" || parsed.DownloadURL == "" || !isValidHexSHA256(parsed.SHA256) {
			lastManifestErr = errors.New("扩展清单缺少有效 version / download_url / sha256")
			continue
		}
		manifest = parsed
		switch {
		case strings.Contains(mURL, "myqcloud.com"):
			manifestSource = "cos"
		case strings.Contains(mURL, "raw.githubusercontent.com") && !strings.HasPrefix(mURL, "https://raw.githubusercontent.com/"):
			manifestSource = "github_mirror"
		case strings.HasPrefix(mURL, "https://raw.githubusercontent.com/"):
			manifestSource = "github"
		default:
			manifestSource = "custom"
		}
		break
	}
	if manifest.Version == "" {
		return VaultPrepareExtensionResult{
			OK:    false,
			Error: fmt.Sprintf("获取官方浏览器插件清单失败：%v", lastManifestErr),
		}
	}

	// Step 2: Build zip download candidates (COS first -> GitHub mirrors -> GitHub direct)
	var zipCandidates []struct {
		url    string
		source string
	}
	if u, err := url.Parse(manifest.DownloadURL); err == nil {
		zipFile := path.Base(u.Path)
		if zipFile != "" && zipFile != "." && zipFile != "/" && strings.HasSuffix(strings.ToLower(zipFile), ".zip") && strings.TrimSpace(cfg.COSZipBaseURL) != "" {
			zipCandidates = append(zipCandidates, struct {
				url    string
				source string
			}{
				url:    strings.TrimRight(strings.TrimSpace(cfg.COSZipBaseURL), "/") + "/" + zipFile,
				source: "cos",
			})
		}
	}
	if strings.HasPrefix(manifest.DownloadURL, "https://github.com/") {
		mirrors := cfg.GitHubMirrorPrefix
		if len(mirrors) == 0 {
			mirrors = defaultGitHubRawMirrorPrefixes
		}
		for _, pfx := range mirrors {
			if p := strings.TrimSpace(pfx); p != "" {
				zipCandidates = append(zipCandidates, struct {
					url    string
					source string
				}{
					url:    strings.TrimRight(p, "/") + "/" + manifest.DownloadURL,
					source: "github_mirror",
				})
			}
		}
	}
	zipCandidates = append(zipCandidates, struct {
		url    string
		source string
	}{
		url:    manifest.DownloadURL,
		source: firstNonEmptyStr(manifestSource, "github"),
	})

	// Step 3: Download and strictly verify SHA-256
	if err := os.MkdirAll(filepath.Dir(targetDir), 0o755); err != nil {
		return VaultPrepareExtensionResult{OK: false, Error: "创建插件缓存目录失败：" + err.Error()}
	}
	tmpZipFile, err := os.CreateTemp(filepath.Dir(targetDir), "cairn-ext-*.zip")
	if err != nil {
		return VaultPrepareExtensionResult{OK: false, Error: "创建临时下载文件失败：" + err.Error()}
	}
	tmpZipPath := tmpZipFile.Name()
	_ = tmpZipFile.Close()
	defer os.Remove(tmpZipPath)

	downloadedSource := ""
	var lastZipErr error
	for _, cand := range zipCandidates {
		if err := isAllowedExtensionDownloadURL(cand.url, cfg.AllowLoopbackHTTP); err != nil {
			lastZipErr = err
			continue
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, cand.url, nil)
		if err != nil {
			lastZipErr = err
			continue
		}
		req.Header.Set("User-Agent", fmt.Sprintf("%s/%s", AppNameEN, AppVersion))
		resp, err := client.Do(req)
		if err != nil {
			lastZipErr = err
			continue
		}
		if resp.StatusCode != http.StatusOK {
			_ = resp.Body.Close()
			lastZipErr = fmt.Errorf("HTTP %d", resp.StatusCode)
			continue
		}
		out, err := os.OpenFile(tmpZipPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if err != nil {
			_ = resp.Body.Close()
			lastZipErr = err
			continue
		}
		hasher := sha256.New()
		n, copyErr := io.Copy(io.MultiWriter(out, hasher), io.LimitReader(resp.Body, maxExtensionZipBytes+1))
		closeErr := out.Close()
		_ = resp.Body.Close()
		if copyErr != nil || closeErr != nil {
			lastZipErr = firstNonNilErr(copyErr, closeErr)
			continue
		}
		if n > maxExtensionZipBytes {
			lastZipErr = errors.New("插件包体积超过 32 MiB 安全上限")
			continue
		}
		gotSHA := strings.ToLower(hex.EncodeToString(hasher.Sum(nil)))
		if gotSHA != manifest.SHA256 {
			lastZipErr = fmt.Errorf("SHA-256 校验失败（期望 %s，实际 %s）", manifest.SHA256[:12], gotSHA[:12])
			continue
		}
		downloadedSource = cand.source
		break
	}
	if downloadedSource == "" {
		return VaultPrepareExtensionResult{
			OK:    false,
			Error: fmt.Sprintf("下载或校验官方浏览器插件失败：%v", lastZipErr),
		}
	}

	// Step 4: Safe extract into fixed pure-white directory
	if err := safeExtractExtensionZip(tmpZipPath, targetDir); err != nil {
		return VaultPrepareExtensionResult{
			OK:    false,
			Error: err.Error(),
		}
	}

	// Step 5: Highlight folder in Windows Explorer (explorer /select)
	revealed := false
	if cfg.RevealInExplorerFn != nil {
		revealTarget := filepath.Join(targetDir, "manifest.json")
		if !fileExists(revealTarget) {
			revealTarget = targetDir
		}
		if err := cfg.RevealInExplorerFn(revealTarget); err == nil {
			revealed = true
		}
	}

	return VaultPrepareExtensionResult{
		OK:                 true,
		Version:            manifest.Version,
		SHA256:             manifest.SHA256,
		Source:             downloadedSource,
		ExtractDir:         targetDir,
		ExtensionsPageURL:  "chrome://extensions",
		RevealedInExplorer: revealed,
		Message:            fmt.Sprintf("已下载并校验 AI 浏览器插件 v%s，已打开插件目录；在安全舱地址栏粘贴 chrome://extensions 开启「开发者模式」并加载该文件夹即可", manifest.Version),
	}
}

func firstNonNilErr(errs ...error) error {
	for _, e := range errs {
		if e != nil {
			return e
		}
	}
	return nil
}
